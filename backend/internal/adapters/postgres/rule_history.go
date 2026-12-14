package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"time"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// The write lock still covers both the profile and the underlying source.
// describe projected the options in v.Options order and editBoard verified
// membership. Do not resolve these names again after releasing the lock.
func (v boardField) appliedRule(value string, boardAfter, sourceAfter int64) *board.AppliedRule {
	if v.Detail == nil {
		return nil
	}
	d := &board.AppliedRule{
		Kind: v.Kind, ResourceID: v.ResourceID, Party: v.Party, Subject: v.Subject, Pair: v.Pair,
		Venue: v.Venue, Instrument: v.Instrument, Account: v.Account,
		BoardBefore: v.Version, BoardAfter: opNumber(boardAfter),
		DetailFingerprint: v.Detail.Fingerprint, Current: v.Detail.Current,
		Selected: v.Detail.Options[slices.Index(v.Options, value)],
	}
	if namedChoice(v.Kind) || v.Kind == setupKind {
		d.SourceBefore, d.SourceAfter = opNumber(v.original.Version), opNumber(sourceAfter)
	}
	return d
}

// Only ops_receipts contains these private fields. Both POST and ordinary
// lookup/replay return ops.Receipt, which has no way to serialize them.
type ruleRecord struct {
	SetupGrants []string `json:"_setupGrants,omitempty"`
	ops.Receipt
	History json.RawMessage `json:"_ruleHistory,omitempty"`
	Digest  json.RawMessage `json:"_ruleDigest,omitempty"`
}

func ruleKind(resource string) string {
	kind, suffix, _ := strings.Cut(resource, "-")
	if (namedChoice(kind) || kind == "SCHEDULE" || kind == setupKind) && len(suffix) == 24 && strings.Trim(suffix, "0123456789abcdef") == "" {
		return kind
	}
	return ""
}

func ruleAdvanced(before, after string) bool {
	n := opID(before, "")
	return n > 0 && opID(after, "") == n+1
}

// Bind both source and board revisions, the exact customer or venue and
// the operator's reviewed intent. Schedules have no independent revision.
func (r opResult) matchesRule(entity string, m opCommand) bool {
	a, d := r.Audit, r.history
	if m.action != "RULE_MANAGE" || a.Kind != m.action || d.Kind != ruleKind(a.ResourceID) || d.ResourceID != a.ResourceID ||
		r.party != d.Party || r.subject != d.Subject || r.account != d.Account || r.global != (d.Party == "") ||
		!ruleAdvanced(d.BoardBefore, d.BoardAfter) || d.BoardAfter != a.Version ||
		d.Current.Value != a.OldValue || d.Selected.Value != a.NewValue || !orders.ValidID(d.Selected.Value) || d.DetailFingerprint == "" {
		return false
	}
	key := d.Pair
	if d.Current.Setup != nil || d.Kind != setupKind && (d.Selected.Setup != nil || len(r.setupGrants) != 0) {
		return false
	}
	if d.Kind == setupKind {
		x := d.Selected.Setup
		_, currency, _ := strings.Cut(d.Pair, "/")
		if a.Section != "pairs" || a.Currency != "模板" || d.SourceBefore != "0" || d.SourceAfter != "1" ||
			d.Current.Value != setupInitial || d.Subject != "" || d.Account != "" || d.Venue != "" || d.Instrument != "" ||
			!(catalog.Key{Entity: entity, Institution: d.Party, Pair: d.Pair}).Valid() || x == nil || x.Currency != currency ||
			!slices.Contains(r.setupGrants, d.ResourceID) || !slices.ContainsFunc(x.Subjects, func(v board.SetupSubject) bool { return v.Subject == d.Party }) {
			return false
		}
		// Check the original effective time, not today's authorization window.
		until, err := time.Parse(time.RFC3339Nano, x.Until)
		effective := auditBoundary(a.EffectiveAt, 0)
		if err != nil || boardTime(until.UnixMicro()) != x.Until || effective <= 0 || until.UnixMicro() <= effective {
			return false
		}
	} else if namedChoice(d.Kind) {
		if !ruleAdvanced(d.SourceBefore, d.SourceAfter) || d.Venue != "" || d.Instrument != "" || d.Account != "" || a.Currency != "" ||
			!catalog.ValidSubject(d.Party) {
			return false
		}
		if d.Kind == "RATING" {
			if a.Section != "parties" || d.Subject != "" || d.Pair != "" || d.Current.Multiplier == "" || d.Selected.Multiplier == "" {
				return false
			}
		} else if a.Section != "prices" || !catalog.ValidSubject(d.Subject) || !(catalog.Key{Entity: entity, Institution: d.Party, Pair: d.Pair}).Valid() ||
			len(d.Current.Tiers) < 1 || len(d.Current.Tiers) > 5 || len(d.Selected.Tiers) < 1 || len(d.Selected.Tiers) > 4 {
			return false
		}
	} else {
		if a.Section != "venues" || a.Currency != "模板" || d.SourceBefore != "" || d.SourceAfter != "" || d.Party != "" || d.Subject != "" || d.Pair != "" ||
			!catalog.ValidSubject(d.Account) || !(market.Source{Venue: d.Venue, Pair: d.Instrument}).Valid() ||
			d.Current.Schedule == nil || d.Selected.Schedule == nil {
			return false
		}
		key = d.Instrument + "@" + d.Venue + "@" + d.Account
	}
	return d.ResourceID == ops.ResourceID(entity, d.Kind, d.Party, d.Subject, key)
}

func (r opResult) encode(entity string, m opCommand) ([]byte, error) {
	if r.history == nil {
		if m.action == "RULE_MANAGE" && ruleKind(r.Audit.ResourceID) != "" {
			return nil, ErrInvalid
		}
		return json.Marshal(r.Receipt)
	}
	// Only a fresh command must satisfy today's policy input rules. Auditors
	// may still read a previously confirmed choice after those rules change.
	a, d := r.Audit, r.history
	p, err := board.Prepare(entity, board.Change{OperationID: r.OperationID, ResourceID: d.ResourceID, ExpectedVersion: d.BoardBefore, OldValue: a.OldValue, Value: a.NewValue, Reason: a.Reason, DetailFingerprint: d.DetailFingerprint})
	if err != nil {
		return nil, ErrInvalid
	}
	expected, err := opAction(ops.Operator{Entity: entity, Actor: a.Actor}, preparedCommand{protectedIntent: p})
	if err != nil || expected.digest != m.digest {
		return nil, ErrInvalid
	}
	return r.archiveRule(entity, m)
}

func (r opResult) archiveRule(entity string, m opCommand) ([]byte, error) {
	if !r.matchesRule(entity, m) {
		return nil, ErrInvalid
	}
	response, _ := json.Marshal(ops.RuleHistory{Audit: *r.Audit, Status: "RECORDED", Detail: r.history})
	if len(response) > boardByteLimit {
		return nil, &ops.Failure{Code: "REPORT_TOO_LARGE", OperationID: r.OperationID}
	}
	// The immutable command binds the reviewed options via its fingerprint.
	// This separate checksum covers the exact projection and audit fields,
	// including old values that may no longer be in today's approval list.
	parts := []any{"rule-history/v1", entity, m.digest, r.Receipt, r.history}
	if len(r.setupGrants) != 0 {
		parts = append(parts, r.setupGrants)
	}
	data, _ := json.Marshal(parts)
	sum := sha256.Sum256(data)
	detail, _ := json.Marshal(r.history)
	fingerprint, _ := json.Marshal(hex.EncodeToString(sum[:]))
	return json.Marshal(ruleRecord{SetupGrants: r.setupGrants, Receipt: r.Receipt, History: detail, Digest: fingerprint})
}

// JSONB changes member order. Compare the full structure, including explicit
// zero-valued fields, without converting decimal inputs to floating point.
func equalRecord(a, b []byte) bool {
	decode := func(raw []byte) any {
		var value any
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		_ = d.Decode(&value) // both inputs came from a successful marshal or unmarshal
		return value
	}
	return reflect.DeepEqual(decode(a), decode(b))
}

func (f *Facts) ruleHistory(ctx context.Context, s ops.Operator, q ops.Query) (ops.RuleHistory, error) {
	if !canReadBoard(s) || !s.Has("AUDIT_READ") {
		return ops.RuleHistory{}, opForbidden()
	}
	if !id.ValidID(q.Actor) || !orders.ValidID(q.ID) || !orders.ValidID(q.ResourceID) {
		return ops.RuleHistory{}, opInvalid()
	}
	kind := ruleKind(q.ResourceID)
	if kind == setupKind && !s.Has("REGISTRY_READ") {
		return ops.RuleHistory{}, opForbidden()
	}
	if kind == "" {
		return ops.RuleHistory{}, opMissing()
	}
	row, err := f.q.ReadOperation(ctx, db.ReadOperationParams{EntityID: s.Entity, Actor: q.Actor, OperationID: q.ID})
	if err != nil {
		return ops.RuleHistory{}, err
	}
	var v ruleRecord
	if json.Unmarshal(row.Receipt, &v) != nil || v.Audit == nil || v.OperationID != q.ID || v.Audit.OperationID != q.ID || v.Audit.Actor != q.Actor {
		return ops.RuleHistory{}, ErrInvalid
	}
	if v.Audit.ResourceID != q.ResourceID {
		return ops.RuleHistory{}, opMissing()
	}
	managed := row.Action == "RULE_MANAGE" && v.Audit.Kind == row.Action
	legacy := namedChoice(kind) && row.Action == q.ResourceID && v.Audit.Kind == kind
	if (!managed && !legacy) || v.Status != "APPLIED" || opID(v.Revision, "") == 0 || opID(v.Audit.Version, "") == 0 || auditBoundary(v.Audit.EffectiveAt, 0) <= 0 || !opReason(v.Audit.Reason) {
		return ops.RuleHistory{}, ErrInvalid
	}
	if kind != setupKind && len(v.History) == 0 && len(v.Digest) == 0 {
		// Originals predating snapshots cannot be reconstructed from current IDs.
		return ops.RuleHistory{Audit: *v.Audit, Status: "LEGACY_UNAVAILABLE"}, nil
	}
	record, e := restoreRule(s.Entity, row)
	if e != nil {
		return ops.RuleHistory{}, e
	}
	return ops.RuleHistory{Audit: *v.Audit, Status: "RECORDED", Detail: record.history}, nil
}

// Check the original immutable scope and projection, even when the import
// has since been replaced or withdrawn. Never replay from the current group.
func restoreRule(entity string, row db.ReadOperationRow) (opResult, error) {
	var v ruleRecord
	var d board.AppliedRule
	if json.Unmarshal(row.Receipt, &v) != nil || json.Unmarshal(v.History, &d) != nil {
		return opResult{}, ErrInvalid
	}
	result := opResult{Receipt: v.Receipt, party: row.Party, subject: row.SubjectID, account: row.AccountKey, global: row.GlobalAccess, history: &d, setupGrants: v.SetupGrants}
	raw, err := result.archiveRule(entity, opCommand{action: row.Action, digest: row.Fingerprint})
	if err != nil || !equalRecord(raw, row.Receipt) {
		return opResult{}, ErrInvalid
	}
	return result, nil
}
