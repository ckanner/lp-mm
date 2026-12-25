package postgres

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

func opError(code string) error { return &ops.Failure{Code: code} }
func opInvalid() error          { return opError("INVALID_CONFIG") }
func opForbidden() error        { return opError("FORBIDDEN") }
func opMissing() error          { return opError("NOT_FOUND") }
func opVersion(version int64) error {
	return &ops.Failure{Code: "VERSION_CONFLICT", CurrentVersion: opNumber(version)}
}
func opID(raw, prefix string) int64 {
	if !strings.HasPrefix(raw, prefix) {
		return 0
	}
	n, e := strconv.ParseInt(strings.TrimPrefix(raw, prefix), 10, 64)
	if e != nil || n <= 0 || n == math.MaxInt64 || raw != prefix+opNumber(n) {
		return 0
	}
	return n
}
func opReason(raw string) bool {
	return utf8.ValidString(raw) && strings.TrimSpace(raw) != "" && utf8.RuneCountInString(raw) <= 120 && strings.IndexFunc(raw, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}) < 0
}

type opCursor struct {
	Scope    string
	Last     string
	At       int64
	Cut      int64  `json:",omitempty"`
	ActionAt int64  `json:"t,omitempty"`
	ActionID int64  `json:"i,omitempty"`
	Mark     string `json:"m,omitempty"`
}

func (c opCursor) encode() string {
	raw, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(raw)
}
func pageFor(s ops.Operator, q ops.Query) (opCursor, int32, error) {
	size, e := q.PageSize()
	binding := cashReference("ops", s.Entity, s.Actor, opNumber(s.Revision), q.Resource, q.Section, q.ID, q.Scope, q.Actor, q.Action, q.ResourceID, q.From, q.Until)
	if e != nil {
		return opCursor{}, 0, e
	}
	c := opCursor{Scope: binding, At: math.MaxInt64}
	if q.Cursor != "" {
		data, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		c = opCursor{}
		if err != nil || json.Unmarshal(data, &c) != nil || c.Scope != binding || !orders.ValidID(c.Last) || c.At <= 0 {
			return opCursor{}, 0, opInvalid()
		}
	}
	return c, size, nil
}

type opCommand struct {
	action, read, reason, path, digest string
	// The grant is the action itself, except where two actions share one.
	grant string
}

func opAction(s ops.Operator, c ops.Command) (opCommand, error) {
	var m opCommand
	switch x := c.(type) {
	case preparedCommand:
		m.action, m.read, m.reason, m.path = x.Action(), x.ReadGrant(), x.Reason(), x.Fingerprint()
	case ops.StaffChange:
		m.action, m.read, m.reason, m.path = "STAFF_ADMIN", "STAFF_READ", x.Reason, x.Principal
	case ops.UserCommand:
		m.path, m.reason = x.UserAction()
		if !catalog.ValidSubject(m.path) {
			return m, opInvalid()
		}
		m.action, m.read = "USER_ADMIN", "USER_ADMIN"
	case ops.Change:
		if !orders.ValidID(x.ResourceID) {
			return m, opInvalid()
		}
		m.action, m.read, m.reason = x.ResourceID, "CONFIG_READ", x.Reason
	case ops.CashEvent:
		m.action, m.read, m.reason = "CASH_REGISTER", "CASH_READ", x.Reason
	case ops.Reversal:
		m.action, m.read, m.reason = "CASH_REVERSE", "CASH_READ", x.Reason
	case ops.Followup:
		m.action, m.read, m.reason, m.path = "RECON_FOLLOWUP", "RECON_READ", x.Reason, x.Batch
	case ops.Review:
		m.action, m.read, m.reason, m.path = "EXTERNAL_REVIEW", "EXTERNAL_READ", x.Reason, x.ExternalID
	case ops.HedgeResume:
		m.action, m.read, m.reason, m.path = hedgeResume, "EXTERNAL_READ", x.Reason, x.ExternalID
	case ops.Allocation:
		m.action, m.read, m.reason = "SETTLEMENT_ALLOCATE", "SETTLEMENT_READ", x.Reason
	default:
		return m, opInvalid()
	}
	if !orders.ValidID(c.CommandID()) || !opReason(m.reason) {
		return m, opInvalid()
	}
	payload, err := json.Marshal([]any{s.Entity, s.Actor, m.action, m.path, c})
	if err != nil {
		return m, opInvalid()
	}
	sum := sha256.Sum256(payload)
	m.digest, m.grant = hex.EncodeToString(sum[:]), actionGrant(m.action)
	return m, nil
}

type opResult struct {
	setupGrants []string
	ops.Receipt
	changedUS               int64
	history                 *board.AppliedRule
	party, subject, account string
	global                  bool
}

func (f *Facts) priorOperation(ctx context.Context, s ops.Operator, id, digest string) (ops.Receipt, error) {
	row, e := f.q.ReadOperation(ctx, db.ReadOperationParams{EntityID: s.Entity, Actor: s.Actor, OperationID: id})
	if e != nil {
		return ops.Receipt{}, e
	}
	read := "CONFIG_READ"
	switch row.Action {
	case "DICTIONARY_MANAGE", "ACCOUNT_MANAGE", "EXTERNAL_MANAGE", "RECIPIENT_MANAGE", "BANK_REVEAL":
		if row.AuthRevision != s.Revision || !s.Has("OPS_CONTEXT") || row.GlobalAccess && !s.EntityWide() {
			return ops.Receipt{}, opForbidden()
		}
		read = "REGISTRY_READ"
		if row.Action == "RECIPIENT_MANAGE" || row.Action == "BANK_REVEAL" && row.AccountKey != "" {
			read = "BENEFICIARY_READ"
		}
	case "BALANCE_EXPORT", "RECON_BANK", "RECON_VERIFY":
		if !financeScope(s) || row.AuthRevision != s.Revision {
			return ops.Receipt{}, opForbidden()
		}
		read = "RECON_READ"
		if row.Action == "BALANCE_EXPORT" {
			read = "BALANCE_READ"
		}
	case "STAFF_ADMIN":
		if !s.EntityWide() || !s.Has("OPS_CONTEXT") {
			return ops.Receipt{}, opForbidden()
		}
		read = "STAFF_READ"
	case "USER_ADMIN":
		read = "USER_ADMIN"
	case "CASH_REGISTER", "CASH_REVERSE":
		read = "CASH_READ"
	case "RECON_FOLLOWUP":
		read = "RECON_READ"
	case "EXTERNAL_REVIEW":
		read = "EXTERNAL_READ"
	case hedgeResume:
		if !s.TradingLead {
			return ops.Receipt{}, opForbidden()
		}
		read = "EXTERNAL_READ"
	case "SETTLEMENT_ALLOCATE":
		read = "SETTLEMENT_READ"
	}
	if strings.HasPrefix(row.Action, ops.ReviewPrefix) {
		read = actionGrant(row.Action)
	}
	if row.Action == "USER_ADMIN" && !s.Manages(row.Party) || !s.Has(read) || !s.CanWrite(actionGrant(row.Action)) || !s.Within(row.Party, row.AccountKey) || !s.Within(row.SubjectID, "") || row.GlobalAccess && !s.AllParties || (read == "RECON_READ" || read == "EXTERNAL_READ") && !s.AllAccounts || read == "SETTLEMENT_READ" && row.AuthRevision != s.Revision {
		return ops.Receipt{}, opForbidden()
	}
	if digest != "" && row.Fingerprint != digest {
		return ops.Receipt{}, opError("OPERATION_MISMATCH")
	}
	var r ops.Receipt
	if json.Unmarshal(row.Receipt, &r) != nil || r.OperationID != id || r.Audit == nil {
		return ops.Receipt{}, ErrInvalid
	}
	if read == "REGISTRY_READ" || read == "BENEFICIARY_READ" {
		// Redact the reply copy only, leaving the saved evidence and the
		// original fingerprint used above for idempotency untouched.
		view := auditEvent{Section: r.Audit.Section, Reason: r.Audit.Reason}
		r.Audit.Reason = view.publicReason()
		r.Audit.OldValue = view.publicValue(r.Audit.OldValue)
		r.Audit.NewValue = view.publicValue(r.Audit.NewValue)
	}
	if read == "EXTERNAL_READ" && r.Current != nil {
		// Do not reconstruct old receipts from a later, different proof.
		current, ok := r.Current.(map[string]any)
		_, client := current["clientId"]
		_, preview := current["preview"]
		if !ok || client != preview {
			return ops.Receipt{}, ErrInvalid
		}
	}
	if row.Action == "SETTLEMENT_ALLOCATE" {
		if err := f.fitAllocationReceipt(ctx, s, row, &r); err != nil {
			return ops.Receipt{}, err
		}
	}
	if row.Action == "RECON_FOLLOWUP" {
		if err := fitNoteReceipt(&r); err != nil {
			return ops.Receipt{}, err
		}
		if err := f.projectFollowup(ctx, s, &r); err != nil {
			return ops.Receipt{}, err
		}
	}
	if read == "CASH_READ" && (row.PaymentBook || r.Current != nil) {
		if err := f.checkMovementReplay(ctx, s, row, r.Current != nil); err != nil {
			return ops.Receipt{}, err
		}
	}
	if read == "CONFIG_READ" && !canReplayBoard(s, row.Action, row.AuthRevision, r.Audit.ResourceID) {
		return ops.Receipt{}, opForbidden()
	}
	if ruleKind(r.Audit.ResourceID) == setupKind {
		stored, err := restoreRule(s.Entity, row)
		if err != nil || !setupGranted(s, stored.setupGrants) {
			return ops.Receipt{}, opForbidden()
		}
	}
	return r, nil
}

// Invoke only from the transaction that verified the session and locked the
// authorization version. A failed business write poisons the entire callback.
func (f *Facts) WriteOperations(ctx context.Context, s ops.Operator, c ops.Command) (ops.Receipt, error) {
	return f.writeCommand(ctx, s, c, nil)
}

// WriteUserOperation shares the business transaction, durable retry identity
// and review trail with the console. The callback uses this same Facts handle.
func (f *Facts) WriteUserOperation(ctx context.Context, s ops.Operator, c ops.UserCommand, apply func(context.Context) (ops.Audit, error)) (ops.Receipt, error) {
	return f.writeCommand(ctx, s, c, apply)
}
func (f *Facts) writeCommand(ctx context.Context, s ops.Operator, c ops.Command, apply func(context.Context) (ops.Audit, error)) (ops.Receipt, error) {
	var r ops.Receipt
	_, err := f.record(func() (Result, error) {
		m, e := opAction(s, c)
		if e != nil {
			return Result{}, e
		}
		if !s.CanWrite(m.grant) || !s.Has(m.read) || m.action == "STAFF_ADMIN" && (apply == nil || !s.Has("OPS_CONTEXT") || !s.EntityWide()) || m.action == "USER_ADMIN" && (apply == nil || !s.Manages(m.path)) {
			return Result{}, opForbidden()
		}
		id := c.CommandID()
		v, e := f.q.ClaimOperation(ctx, db.ClaimOperationParams{EntityID: s.Entity, Actor: s.Actor, OperationID: id, AuthRevision: s.Revision, Action: m.action, Fingerprint: m.digest, RequestID: s.RequestID, Peer: s.Peer})
		if errors.Is(e, pgx.ErrNoRows) {
			r, e = f.priorOperation(ctx, s, id, m.digest)
			// An intent won by another actor is never a receipt lookup.
			// A fresh GET remains indistinguishable from a missing key.
			if errors.Is(e, pgx.ErrNoRows) {
				return Result{}, opError("OPERATION_MISMATCH")
			}
			if p, ok := c.(preparedCommand); ok && e == nil && p.verify != nil {
				e = p.verify(ctx)
			}
			return Result{Replay: true}, e
		}
		if e != nil {
			return Result{}, e
		}
		var result opResult
		switch x := c.(type) {
		case preparedCommand:
			result, e = x.apply(ctx)
		case ops.StaffChange:
			var a ops.Audit
			a, e = apply(ctx)
			result = opResult{global: true, Receipt: ops.Receipt{Audit: &a}}
		case ops.UserCommand:
			var a ops.Audit
			a, e = apply(ctx)
			if e == nil && (a.Section != "users" || a.Kind != "USER_ADMIN" || a.ResourceID == "" || opID(a.Version, "") == 0) {
				return Result{}, opInvalid()
			}
			result = opResult{party: m.path, Receipt: ops.Receipt{Audit: &a}}
		case ops.Change:
			result, e = f.opChange(ctx, s, x)
		case ops.CashEvent:
			// New registrations require the sealed proof and recipient path. This
			// gate is after ClaimOperation so pre-upgrade receipts remain replayable.
			if v.PaymentBook {
				return Result{}, opError("MOVEMENT_REQUIRED")
			}
			result, e = f.opRegister(ctx, s, x)
		case ops.Reversal:
			result, e = f.reverseRegistration(ctx, s, x, v.PaymentBook)
		case ops.Followup:
			result, e = f.opFollow(ctx, s, x)
		case ops.Review:
			result, e = f.opReview(ctx, s, x)
		case ops.HedgeResume:
			result, e = f.opResume(ctx, s, x)
		case ops.Allocation:
			result, e = f.opAllocate(ctx, s, x)
		}
		if e != nil {
			return Result{}, e
		}
		a := result.Audit
		// Admission precedes the policy lock. Record the board's own clock
		// whenever the operation published a new configuration.
		a.Actor, a.Reason, a.OperationID, a.EffectiveAt = s.Actor, m.reason, id, opStamp(cmp.Or(result.changedUS, v.StartedUs))
		result.OperationID = id
		if result.Status == "" {
			result.Status = "APPLIED"
		}
		if result.Revision == "" {
			result.Revision = opNumber(v.ID)
		}
		if m.action == "RECON_FOLLOWUP" {
			if err := fitNoteReceipt(&result.Receipt); err != nil {
				return Result{}, err
			}
		}
		payload, e := result.encode(s.Entity, m)
		if e != nil {
			return Result{}, e
		}
		e = f.q.SaveOperation(ctx, db.SaveOperationParams{EntityID: s.Entity, CommandID: v.ID, Party: result.party, SubjectID: result.subject, AccountKey: result.account, GlobalAccess: result.global, Receipt: payload})
		r = result.Receipt
		return Result{ID: v.ID}, e
	})
	if err != nil {
		return ops.Receipt{}, opPublicError(err)
	}
	return r, nil
}
func opPublicError(e error) error {
	switch {
	case errors.Is(e, pgx.ErrNoRows):
		return opMissing()
	case errors.Is(e, ErrConflict):
		return opError("VERSION_CONFLICT")
	default:
		return e
	}
}
func (f *Facts) ReadOperations(ctx context.Context, s ops.Operator, q ops.Query) (any, error) {
	if !s.Valid() {
		return nil, opForbidden()
	}
	// Directory pages bind every filter in their own scope digest. Do not
	// reinterpret that cursor as a generic console cursor on page two.
	if q.Resource == "reconciliations" && q.ID != "" {
		return f.opReportPage(ctx, s, q)
	}
	switch q.Resource {
	case "movements", "pending-movements":
		if !s.Has("OPS_CONTEXT") {
			return nil, opForbidden()
		}
		if q.Resource == "pending-movements" {
			return f.ReadPendingMovements(ctx, s, q)
		}
		return f.ReadMovements(ctx, s, q)
	case "journals", "journal", "balances", "recon-board":
		return f.financePage(ctx, s, q)
	case "checkup":
		return f.ReadCheckup(ctx, s, q)
	case "rules", "active-pairs", "venue-status":
		return f.ReadPolicyBoard(ctx, s, q)
	case "dictionaries", "accounts", "externals", "recipients", "account-preview":
		return f.registryPage(ctx, s, q)
	}
	list := q
	// Trace cursors are bound to complete, authorized facts. They must
	// never be decoded as generic directory cursors.
	if q.Resource == "traces" {
		list.Cursor = ""
	}
	c, size, e := pageFor(s, list)
	if e != nil {
		return nil, e
	}
	var data any
	switch q.Resource {
	case "rule-history":
		data, e = f.ruleHistory(ctx, s, q)
	case "context", "health", "staff", "audit-log":
		data, e = f.readSystem(ctx, s, q, c, size)
	case "operations", "audit":
		var r ops.Receipt
		r, e = f.priorOperation(ctx, s, q.ID, "")
		data = r
		if q.Resource == "audit" {
			data = r.Audit
		}
	case "catalogue":
		if !s.Has("CONFIG_READ") || q.Section == "positions" && (!s.Has("RISK_READ") || !s.EntityWide()) {
			return nil, opForbidden()
		}
		data, e = f.opCatalogue(ctx, s, q, c, size)
	case "reconciliations":
		if !s.Has("RECON_READ") || !s.EntityWide() {
			return nil, opForbidden()
		}
		data, e = f.opReports(ctx, s, c, size)
	case "risk", "traces":
		if !s.Has("RISK_READ") || !s.EntityWide() {
			return nil, opForbidden()
		}
		if q.Resource == "risk" {
			data, e = f.opRisk(ctx, s)
		} else {
			data, e = f.opTrace(ctx, s, q)
		}
	case "review":
		if !s.Has("EXTERNAL_READ") || !s.EntityWide() {
			return nil, opForbidden()
		}
		data, e = f.opExternal(ctx, s, q.ID)
	case "cash-events":
		if !s.Has("CASH_READ") || !s.Within(q.ID, "") {
			return nil, opForbidden()
		}
		data, e = f.opCashPage(ctx, s, q.ID, c, size)
	case "capacity", "obligations":
		if !s.Has("SETTLEMENT_READ") {
			return nil, opForbidden()
		}
		if q.Resource == "capacity" {
			data, e = f.opCapacity(ctx, s, q.ID, c, size)
		} else {
			data, e = f.opObligation(ctx, s, q.ID, c, size)
		}
	default:
		return nil, opMissing()
	}
	if e != nil {
		return nil, opPublicError(e)
	}
	return data, nil
}
