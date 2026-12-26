package httpapi

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/server"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

type OpsConsole struct {
	Browser
	Run func(context.Context, id.Request, id.Rules, authn.Ticket, ops.Request) (any, error)
}

// scripts/operations.py compares this single registration table, the DTOs
// and the shared browser examples with contracts/operations.openapi.json.
type opsRoute struct {
	method, path, resource, parameters, body, response string
}

var consoleRoutes = []opsRoute{
	{"GET", "/ops/v1/movements", "movements", "kind party currency from until limit cursor", "", "MovementPage"},
	{"GET", "/ops/v1/movements/pending", "pending-movements", "kind party currency from until limit cursor", "", "MovementPendingPage"},
	{"POST", "/ops/v1/movements/preview", "", "", "PreviewMovement", "MovementPreview"},
	{"POST", "/ops/v1/movements", "", "", "RegisterMovement", "Receipt"},
	{"GET", "/ops/v1/journals", "journals", "kind from until currency ledgerKey party referenceType reference limit cursor", "", "JournalPage"},
	{"GET", "/ops/v1/journals/:id", "journal", "cursor", "", "BookJournal"},
	{"GET", "/ops/v1/balances", "balances", "tab! category currency party venue from until limit cursor", "", "BalancePage"},
	{"GET", "/ops/v1/reconciliations/:id/board", "recon-board", "view layer asset limit cursor", "", "ReconPage"},
	{"POST", "/ops/v1/balances/export", "", "", "BalanceExport", "ExportReceipt"},
	{"POST", "/ops/v1/reconciliations/:id/banks", "", "", "BankEntry", "Receipt"},
	{"POST", "/ops/v1/reconciliations/:id/verifications", "", "", "Verification", "Receipt"},
	{"GET", "/ops/v1/checkup", "checkup", "section currency limit cursor", "", "CheckupReport"},
	{"GET", "/ops/v1/rules", "rules", "id section limit cursor", "", "RulePage"},
	{"GET", "/ops/v1/active-pairs", "active-pairs", "id limit cursor", "", "ActivePairPage"},
	{"GET", "/ops/v1/venue-status", "venue-status", "id limit cursor", "", "VenuePage"},
	{"POST", "/ops/v1/rules", "", "", "RuleChange", "Receipt"},
	{"POST", "/ops/v1/halt", "", "", "Halt", "Receipt"},
	{"POST", "/ops/v1/resume", "", "", "Resume", "Receipt"},
	{"POST", "/ops/v1/restore-risk", "", "", "Restore", "Receipt"},
	{"GET", "/ops/v1/dictionaries", "dictionaries", "id kind status limit cursor", "", "DictionaryPage"},
	{"GET", "/ops/v1/externals", "externals", "id kind status search limit cursor", "", "ExternalPage"},
	{"GET", "/ops/v1/accounts", "accounts", "id kind status currency limit cursor", "", "AccountPage"},
	{"GET", "/ops/v1/accounts/preview", "account-preview", "role! owner! subaccount! currency!", "", "Account"},
	{"GET", "/ops/v1/recipients", "recipients", "id ownerKind party currency channel status limit cursor", "", "RecipientPage"},
	{"POST", "/ops/v1/dictionaries", "", "", "DictionaryChange", "Receipt"},
	{"POST", "/ops/v1/externals", "", "", "ExternalChange", "Receipt"},
	{"POST", "/ops/v1/accounts", "", "", "AccountChange", "Receipt"},
	{"POST", "/ops/v1/recipients", "", "", "RecipientChange", "Receipt"},
	{"POST", "/ops/v1/bank-reveals", "", "", "Reveal", "RevealReceipt"},
	{"GET", "/ops/v1/context", "context", "", "", "DeskContext"},
	{"GET", "/ops/v1/staff", "staff", "limit cursor", "", "StaffPage"},
	{"GET", "/ops/v1/audit-log", "audit-log", "scope! actor action resourceId party from until limit cursor", "", "AuditLog"},
	{"GET", "/ops/v1/rule-history", "rule-history", "operationId! actor! resourceId!", "", "RuleHistory"},
	{"GET", "/ops/v1/health", "health", "", "", "HealthSnapshot"},
	{"POST", "/ops/v1/staff", "", "", "StaffChange", "Receipt"},
	{"GET", "/ops/v1/catalogue", "catalogue", "section! limit cursor", "", "Catalogue"},
	{"GET", "/ops/v1/audit", "audit", "operationId!", "", "Audit"},
	{"GET", "/ops/v1/operations/:id", "operations", "cursor", "", "Receipt"},
	{"GET", "/ops/v1/risk", "risk", "", "", "Risk"},
	{"GET", "/ops/v1/traces", "traces", "reference! cursor", "", "Trace"},
	{"GET", "/ops/v1/traces/:id", "traces", "cursor", "", "Trace"},
	{"GET", "/ops/v1/cash-events", "cash-events", "party limit cursor", "", "CashPage"},
	{"GET", "/ops/v1/reconciliations", "reconciliations", "limit cursor", "", "BatchPage"},
	{"GET", "/ops/v1/reconciliations/:id", "reconciliations", "findingId limit cursor", "", "Batch"},
	{"GET", "/ops/v1/counterparties/:id/capacity", "capacity", "limit cursor", "", "PartyCapacity"},
	{"GET", "/ops/v1/obligations/:id", "obligations", "limit cursor", "", "Obligation"},
	{"GET", "/ops/v1/external-orders/:id/review", "review", "cursor", "", "ReviewCase"},
	{"GET", "/ops/v1/customer-users", "customer-users", "party! limit cursor", "", "CustomerPage"},
	{"GET", "/ops/v1/wallet/customers", "wallet-customers", "status kind search from until limit cursor", "", "WalletCustomerPage"},
	{"GET", "/ops/v1/wallet/applications/:id", "wallet-application", "version", "", "WalletApplication"},
	{"POST", "/ops/v1/wallet/applications/:id/decisions", "", "", "WalletDecision", "Receipt"},
	{"POST", "/ops/v1/wallet/field-views", "", "", "FieldView", "FieldLook"},
	{"POST", "/ops/v1/wallet/attachment-views", "", "", "PaperView", "PaperPage"},
	{"GET", "/ops/v1/wallet/recoveries", "wallet-recoveries", "status kind search from until limit cursor", "", "WalletRecoveryPage"},
	{"GET", "/ops/v1/wallet/recoveries/:id", "wallet-recovery", "", "", "WalletRecovery"},
	{"POST", "/ops/v1/wallet/recoveries/:id/decisions", "", "", "RecoveryDecision", "Receipt"},
	{"GET", "/ops/v1/wallet/policies", "wallet-policies", "", "", "WalletPolicyPage"},
	{"GET", "/ops/v1/wallet/policy-proposals", "wallet-proposals", "status kind key limit cursor", "", "WalletProposalPage"},
	{"POST", "/ops/v1/wallet/policy-proposals", "", "", "PolicyProposal", "Receipt"},
	{"POST", "/ops/v1/wallet/policy-proposals/:id/decisions", "", "", "PolicyDecision", "Receipt"},
	{"POST", "/ops/v1/wallet/policy-stops", "", "", "PolicyStop", "Receipt"},
	{"POST", "/ops/v1/customer-users", "", "", "UserChange", "Receipt"},
	{"POST", "/ops/v1/configuration/changes", "", "", "Change", "Receipt"},
	{"POST", "/ops/v1/cash-events", "", "", "CashEvent", "Receipt"},
	{"POST", "/ops/v1/reversals", "", "", "Reversal", "Receipt"},
	{"POST", "/ops/v1/reconciliations/:id/findings/:findingId/notes", "", "", "Followup", "Receipt"},
	{"POST", "/ops/v1/external-orders/:id/review", "", "", "Review", "Receipt"},
	{"POST", "/ops/v1/external-orders/:id/resume", "", "", "HedgeResume", "Receipt"},
	{"POST", "/ops/v1/allocations", "", "", "Allocation", "Receipt"},
}

func (o OpsConsole) Bind(h *server.Hertz) error {
	if !o.valid() || o.Site != id.Operations || o.Run == nil {
		return id.ErrInvalid
	}
	internal := false
	for _, registered := range h.Routes() {
		if !strings.HasPrefix(registered.Path, "/ops/") {
			return id.ErrInvalid
		}
		if registered.Path == "/ops/healthz" {
			internal = true
		}
	}
	if !internal {
		return id.ErrInvalid
	}
	for _, route := range consoleRoutes {
		h.Handle(route.method, route.path, o.handleConsole(route))
	}
	return nil
}
func (o OpsConsole) handleConsole(route opsRoute) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		req, err := o.begin(c)
		if err != nil {
			failure(c, req, err)
			return
		}
		ticket, err := o.ticket(c, false)
		if err != nil {
			failure(c, req, err)
			return
		}
		input, err := route.decode(c)
		if err != nil {
			failure(c, req, err)
			return
		}
		data, err := o.Run(ctx, req, o.Rules, ticket, input)
		if err = timely(ctx, err); err != nil {
			opsProblem(c, req, err)
			return
		}
		// A quarantined fact is committed. It must not be turned into a failed
		// transaction. Subsequent GET by operationId returns its durable receipt.
		if v, ok := data.(ops.Receipt); ok && c.IsPost() && v.Status == "EXECUTION_MISMATCH" {
			opsProblem(c, req, &ops.Failure{Code: v.Status, CurrentVersion: v.Audit.Version})
			return
		}
		switch v := data.(type) {
		case ops.PaperPage:
			c.Header("X-Page-Count", strconv.Itoa(v.Pages))
			c.Header("X-Page-Plain", strconv.FormatBool(v.Plain))
			c.Header("X-Page-Expires", v.ExpiresAt)
			c.Data(200, "image/png", v.PNG)
			return
		case ops.PaperLook: // The number was used before. There is no second picture.
			data = v.Receipt
		}
		body, err := json.Marshal(data)
		if err != nil || data == nil {
			failure(c, req, err)
			return
		}
		c.Data(200, "application/json", body)
	}
}
func opsProblem(c *app.RequestContext, r id.Request, err error) {
	var cause *ops.Failure
	if !errors.As(err, &cause) {
		failure(c, r, err)
		return
	}
	status := 422
	switch cause.Code {
	case "NOT_FOUND":
		status = 404
	case "FORBIDDEN":
		status = 403
	case "VERSION_CONFLICT", "OPERATION_MISMATCH", "DUPLICATE_CASH_EVENT", "ALREADY_REVERSED", "ALREADY_RESUMED", "EXECUTION_MISMATCH",
		kyc.Stale, kyc.RequestOpen, kyc.BankOpen, kyc.Disputed, kyc.Lost, kyc.Awaited, kyc.Conflict, kyc.NoPreview, kyc.PreviewFailed, kyc.DocumentAway, kyc.Lapsed, kyc.HalfReviewed, kyc.SamePerson,
		ops.RecoveryStale, ops.RecoveryUnchecked, ops.RecoveryUnmatched, ops.RecoveryUnseen,
		ops.PolicyDecided, ops.PolicyLate:
		status = 409
	case kyc.ManyViews, kyc.PreviewBusy:
		status = 429
	case ops.PolicyHeld:
		status = 503
	}
	body, _ := json.Marshal(struct {
		ops.Failure
		RequestID string `json:"requestId"`
	}{*cause, r.RequestID})
	c.Data(status, "application/json", body)
}

func (route opsRoute) decode(c *app.RequestContext) (ops.Request, error) {
	if len(c.Request.Header.PeekAll("X-Account-ID")) != 0 || len(c.Request.Header.PeekAll("Authorization")) != 0 {
		return ops.Request{}, id.ErrInvalid
	}
	raw := string(c.URI().QueryString())
	ref := c.Param("id")
	if len(raw) > 1536 || ref != "" && !id.ValidID(ref) && (route.resource != "traces" || !recon.ValidRef(ref)) {
		return ops.Request{}, id.ErrInvalid
	}
	if route.method == "POST" {
		if raw != "" {
			return ops.Request{}, id.ErrInvalid
		}
		cmd, e := opsBody(route.body, c.Request.Body(), ref, c.Param("findingId"))
		return ops.Request{Command: cmd}, e
	}
	q := ops.Query{Resource: route.resource, ID: ref}
	values, e := url.ParseQuery(raw)
	if e != nil {
		return ops.Request{}, id.ErrInvalid
	}
	allowed := strings.Fields(route.parameters)
	for _, rule := range allowed {
		if param, mandatory := strings.CutSuffix(rule, "!"); mandatory && !values.Has(param) {
			return ops.Request{}, id.ErrInvalid
		}
	}
	for k, list := range values {
		if strings.HasSuffix(k, "!") || len(list) != 1 || list[0] == "" || !slices.Contains(allowed, k) && !slices.Contains(allowed, k+"!") {
			return ops.Request{}, id.ErrInvalid
		}
		v := list[0]
		switch k {
		case "id":
			q.ID = v
		case "findingId":
			q.FindingID = v
		case "tab":
			q.Tab = v
		case "category":
			q.BookCategory = v
		case "ledgerKey":
			q.LedgerKey = v
		case "referenceType":
			q.ReferenceType = v
		case "reference":
			// A venue trade ID can contain '/' and is never a trusted
			// segment of a URL. Decode the query exactly once.
			if route.resource == "traces" {
				if !recon.ValidRef(v) {
					return ops.Request{}, id.ErrInvalid
				}
				q.ID = v
			} else {
				q.Reference = v
			}
		case "venue":
			q.Venue = v
		case "asset":
			q.Asset = v
		case "view":
			q.View = v
		case "layer":
			q.Layer = v
		case "ownerKind":
			q.OwnerKind = v
		case "status":
			q.Status = v
		case "version":
			q.Version = v
		case "channel":
			q.Channel = v
		case "currency":
			q.Currency = v
		case "kind":
			q.Kind = v
		case "search":
			q.Search = v
		case "role":
			q.Role = v
		case "owner":
			q.Owner = v
		case "subaccount":
			q.Subaccount = v
		case "party", "operationId":
			if route.resource == "recipients" || route.resource == "journals" || route.resource == "balances" || route.resource == "movements" || route.resource == "pending-movements" {
				q.Party = v
				continue
			}
			// Query keys are iterated in no particular order. Select the
			// historical trading grammar from the full parsed request.
			validID := id.ValidID
			if route.resource == "audit-log" && k == "party" && values.Get("scope") == "trading" {
				validID = catalog.ValidSubject
			}
			if !validID(v) {
				return ops.Request{}, id.ErrInvalid
			}
			q.ID = v
		case "scope":
			q.Scope = v
		case "actor":
			q.Actor = v
		case "action":
			q.Action = v
		case "resourceId", "key":
			q.ResourceID = v
		case "from":
			q.From = v
		case "until":
			q.Until = v
		case "section":
			q.Section = v
		case "cursor":
			q.Cursor = v
		case "limit":
			n, err := strconv.ParseInt(v, 10, 32)
			if err != nil || n < 1 || n > 200 || n > 100 && route.resource != "journals" && route.resource != "balances" && route.resource != "movements" && route.resource != "pending-movements" || strconv.FormatInt(n, 10) != v {
				return ops.Request{}, id.ErrInvalid
			}
			q.Limit = int32(n)
		}
	}
	return ops.Request{Query: q}, nil
}

// Console commands are closed records. Checking presence before
// decoding distinguishes an omitted bool from an explicit false.
func decodeOps[T ops.Command](raw []byte) (T, error) {
	var x T
	var fields map[string]jsontext.Value
	if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(raw, &x, json.RejectUnknownMembers(true)) != nil {
		return x, id.ErrInvalid
	}
	for _, f := range reflect.VisibleFields(reflect.TypeFor[T]()) {
		if f.Anonymous {
			continue
		}
		name, tag, _ := strings.Cut(f.Tag.Get("json"), ",")
		v, exists := fields[name]
		// Only omission can replay a command predating rule-detail proofs.
		if name == "detailFingerprint" && string(v) == `""` {
			return x, id.ErrInvalid
		}
		if name != "-" && ((!exists && tag != "omitempty") || exists && v.Kind() == 'n') {
			return x, id.ErrInvalid
		}
	}
	return x, nil
}
func opsBody(kind string, raw []byte, ref, finding string) (ops.Command, error) {
	switch kind {
	case "PreviewMovement", "RegisterMovement":
		return decodeMovement(raw, kind == "PreviewMovement")
	case "BalanceExport":
		return decodeOps[ops.BalanceExport](raw)
	case "BankEntry":
		x, e := decodeOps[reconboard.BankEntry](raw)
		if e != nil || ref == "" || ref != x.Batch {
			return nil, id.ErrInvalid
		}
		return x, nil
	case "Verification":
		x, e := decodeOps[reconboard.Verification](raw)
		if e != nil || ref == "" || ref != x.Batch {
			return nil, id.ErrInvalid
		}
		return x, nil
	case "RuleChange":
		return decodeOps[policyboard.Change](raw)
	case "Halt":
		return decodeOps[policyboard.Halt](raw)
	case "Resume":
		return decodeOps[policyboard.Resume](raw)
	case "Restore":
		return decodeOps[policyboard.Restore](raw)
	case "DictionaryChange":
		return decodeOps[registry.DictionaryChange](raw)
	case "ExternalChange":
		return decodeOps[registry.ExternalChange](raw)
	case "AccountChange":
		return decodeOps[registry.AccountChange](raw)
	case "RecipientChange":
		return decodeOps[registry.RecipientChange](raw)
	case "Reveal":
		return decodeOps[registry.Reveal](raw)
	case "StaffChange":
		return decodeOps[ops.StaffChange](raw)
	case "UserChange":
		return decodeOps[ops.UserChange](raw)
	case "Change":
		return decodeOps[ops.Change](raw)
	case "CashEvent":
		return decodeOps[ops.CashEvent](raw)
	case "Reversal":
		return decodeOps[ops.Reversal](raw)
	case "Allocation":
		return decodeOps[ops.Allocation](raw)
	case "Followup":
		x, e := decodeOps[ops.Followup](raw)
		if e != nil || !id.ValidID(finding) || x.FindingID != finding {
			return nil, id.ErrInvalid
		}
		x.Batch = ref
		return x, nil
	case "Review":
		x, e := decodeOps[ops.Review](raw)
		x.ExternalID = ref
		return x, e
	case "HedgeResume":
		x, e := decodeOps[ops.HedgeResume](raw)
		x.ExternalID = ref
		return x, e
	case "WalletDecision":
		x, e := decodeOps[ops.WalletDecision](raw)
		x.ApplicationID = ref
		return x, e
	case "FieldView":
		return decodeOps[ops.FieldView](raw)
	case "PaperView":
		return decodeOps[ops.PaperView](raw)
	case "RecoveryDecision":
		x, e := decodeOps[ops.RecoveryDecision](raw)
		x.RecoveryID = ref
		return x, e
	case "PolicyProposal":
		return decodeOps[ops.PolicyProposal](raw)
	case "PolicyDecision":
		x, e := decodeOps[ops.PolicyDecision](raw)
		x.ProposalID = ref
		return x, e
	case "PolicyStop":
		return decodeOps[ops.PolicyStop](raw)
	}
	return nil, id.ErrInvalid
}

// Require every leg field, including intentionally empty strings (e.g. a
// network on bank transfers). Round-trip the closed string-only record to
// distinguish absent/null nested members from explicit empty values.
func decodeMovement(raw []byte, preview bool) (ops.Command, error) {
	x, e := decodeOps[movements.Command](raw)
	if e != nil || x.PreviewOnly() != preview {
		return nil, id.ErrInvalid
	}
	var before, after any
	normalized, _ := json.Marshal(x)
	_ = json.Unmarshal(raw, &before)
	_ = json.Unmarshal(normalized, &after)
	if !reflect.DeepEqual(before, after) {
		return nil, id.ErrInvalid
	}
	return x, nil
}
