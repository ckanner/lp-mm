package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/reportpage"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/funding"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

// VerifiedCash comes only from an authenticated, independent importer.
// No ledger movement occurs until an authorized operator matches the source.
type VerifiedCash struct {
	Entity, Verifier, Counter, AssetClass string
	Event                                 ops.CashEvent
}

// An archived source or its remainder may predate tighter input rules.
// Its wire precision must keep the original exact value readable. Never
// pass this read scale to ParsePositive on a new operator command.
func opReadScale(asset string, values ...string) int {
	n := amount.CashScale(asset)
	for _, v := range values {
		if v != "" {
			if _, err := amount.Parse(v, n); err != nil {
				return amount.MaxScale
			}
		}
	}
	return n
}
func (v VerifiedCash) proof(actor, operation string) (funding.Proof, error) {
	x := v.Event
	at, e := time.Parse(time.RFC3339Nano, x.At)
	n, parse := amount.ParsePositive(x.Amount, amount.CashScale(x.Asset))
	if e != nil || parse != nil || x.At != opTime(at) || !orders.ValidID(x.EventID) || !recon.ValidRef(x.Proof) || !x.DirectionValid() || x.Party == "" ||
		x.OperationID != "" || x.Reason != "" || !catalog.ValidSubject(v.Verifier) {
		return funding.Proof{}, ErrInvalid
	}
	p := funding.Proof{Entity: v.Entity, Institution: x.Party, Operation: operation, Actor: actor, Kind: funding.Kind(x.Purpose),
		Statement: x.Statement, Detail: x.Line, At: at, Verified: true, Leg: funding.Leg{Account: x.Account, Counter: v.Counter, AssetClass: v.AssetClass, Currency: x.Asset, Amount: n}}
	if _, e = p.Plan(); e != nil {
		return funding.Proof{}, ErrInvalid
	}
	return p, nil
}
func (f *Facts) VerifyCash(ctx context.Context, v VerifiedCash) (Result, error) {
	return f.record(func() (Result, error) {
		if v.AssetClass == "" {
			v.AssetClass = "BANK"
		}
		x := v.Event
		p, e := v.proof(v.Verifier, x.EventID)
		if e != nil {
			return Result{}, e
		}
		source, _ := json.Marshal(x)
		id, e := f.q.TrustCash(ctx, db.TrustCashParams{EntityID: v.Entity, Verifier: v.Verifier, EventID: x.EventID, InstitutionID: x.Party,
			AccountKey: x.Account, CounterKey: v.Counter, AssetClass: v.AssetClass, StatementID: x.Statement, DetailID: x.Line, Proof: x.Proof, ObservedUs: p.At.UnixMicro(), Source: source})
		if errors.Is(e, pgx.ErrNoRows) {
			return replay(f.q.SameTrustCash(ctx, db.SameTrustCashParams{EntityID: v.Entity, Verifier: v.Verifier, CounterKey: v.Counter, AssetClass: v.AssetClass, EventID: x.EventID, Source: source}))
		}
		return Result{ID: id}, e
	})
}
func (f *Facts) VerifyCorrection(ctx context.Context, entity, verifier, journalID, proof string) (Result, error) {
	return f.record(func() (Result, error) {
		original := opID(journalID, "J-CASH-")
		if original == 0 || !catalog.ValidSubject(entity) || !catalog.ValidSubject(verifier) || !recon.ValidRef(proof) {
			return Result{}, ErrInvalid
		}
		// The source lock also serializes a pending chargeback with allocation.
		if _, e := f.q.LockOpsCash(ctx, db.LockOpsCashParams{Entity: entity, Original: original}); e != nil {
			return Result{}, e
		}
		id, e := f.q.TrustCorrection(ctx, db.TrustCorrectionParams{Entity: entity, Verifier: verifier, Original: original, Proof: proof})
		if errors.Is(e, pgx.ErrNoRows) {
			return replay(f.q.SameTrustCorrection(ctx, db.SameTrustCorrectionParams{EntityID: entity, Verifier: verifier, OriginalID: original, Proof: proof}))
		}
		return Result{ID: id}, e
	})
}

type opCashState struct {
	Observed                                int64 `json:"observed_us"`
	Source                                  ops.CashEvent
	Verifier, Reviewer, Reversal, Remaining string
	Counter                                 string `json:"counter_key"`
	AssetClass                              string `json:"asset_class"`
	Evidence, Original, Correction          int64
	Booked, Corrected                       *ops.Journal
}

func opCashID(id int64) string {
	if id == 0 {
		return ""
	}
	return "J-CASH-" + opNumber(id)
}
func (t opCashState) evidence() ops.Evidence {
	x := t.Source
	return ops.Evidence{ID: x.EventID, Entity: "", Party: x.Party, Account: x.Account, Statement: x.Statement, Line: x.Line, Proof: x.Proof, Asset: x.Asset,
		Scale: opReadScale(x.Asset, x.Amount), Amount: x.Amount, Direction: x.Direction, Purpose: x.Purpose, At: x.At, Related: opCashID(t.Original), Correction: t.Reversal}
}

// Include the observed timestamp, stable event and any in-source continuation
// in the version check. A cursor never substitutes for current grants.
func (c opCursor) fundsMark(size int32, version string) string {
	return cashReference("funds", c.Scope, opNumber(c.Cut), opNumber(c.At), c.Last,
		opNumber(c.ActionAt), opNumber(c.ActionID), opNumber(int64(size)), version)
}
func (c *opCursor) checkFundsPage(now int64, size int32, version string) error {
	if c.Last == "" {
		c.Cut = now
	} else if c.Cut <= 0 || c.Cut > now || c.Mark != c.fundsMark(size, version) {
		return opError("VERSION_CONFLICT")
	}
	return nil
}
func (c opCursor) nextFundsPage(last opCashState, size int32, version string) string {
	c.Last, c.At = last.Source.EventID, last.Observed
	c.Mark = c.fundsMark(size, version)
	return c.encode()
}

func (f *Facts) opCashPage(ctx context.Context, s ops.Operator, party string, c opCursor, size int32) (ops.CashPage, error) {
	row, e := f.q.ListOpsCash(ctx, db.ListOpsCashParams{Entity: s.Entity, Party: party, AllParties: s.AllParties, Parties: s.Parties, AllAccounts: s.AllAccounts, Accounts: s.Accounts, BeforeUs: c.At, BeforeID: c.Last, MaxRows: size + 1})
	if e != nil {
		return ops.CashPage{}, e
	}
	version := opNumber(row.Watermark)
	if e = c.checkFundsPage(row.AtUs, size, version); e != nil {
		return ops.CashPage{}, e
	}
	var data []opCashState
	if json.Unmarshal(row.Items, &data) != nil {
		return ops.CashPage{}, ErrInvalid
	}
	// Measure whole source groups after JSON escaping. The original and its
	// possible reversal must remain together, including on a shortened page.
	type group struct {
		Source   ops.Evidence
		Journals []ops.Journal
	}
	groups := make([]group, min(len(data), int(size)))
	for i := range groups {
		g := &groups[i]
		g.Source = data[i].evidence()
		g.Source.Entity = s.Entity
		for _, j := range []*ops.Journal{data[i].Booked, data[i].Corrected} {
			if j != nil {
				g.Journals = append(g.Journals, *j)
			}
		}
	}
	n, ok := reportpage.Fit(groups)
	if !ok {
		return ops.CashPage{}, opError("REPORT_TOO_LARGE")
	}
	page := ops.CashPage{Revision: opNumber(c.Cut), AsOf: opStamp(c.Cut), Sources: []ops.Evidence{}, Journal: []ops.Journal{}}
	for _, g := range groups[:n] {
		page.Sources = append(page.Sources, g.Source)
		page.Journal = append(page.Journal, g.Journals...)
	}
	if n < len(data) {
		page.NextCursor = c.nextFundsPage(data[n-1], size, version)
	}
	return page, nil
}

// The row lock and subsequent snapshot must be separate statements. A second
// caller that waited for registration must observe its committed journal.
func (f *Facts) opSource(ctx context.Context, s ops.Operator, event string, original int64) (opCashState, error) {
	key, e := f.q.LockOpsCash(ctx, db.LockOpsCashParams{Entity: s.Entity, Event: event, Original: original})
	if e != nil {
		return opCashState{}, e
	}
	raw, e := f.q.OpsCash(ctx, db.OpsCashParams{EntityID: s.Entity, EventID: key})
	if e != nil {
		return opCashState{}, e
	}
	var t opCashState
	if json.Unmarshal(raw, &t) != nil || t.Source.EventID != key {
		return opCashState{}, ErrInvalid
	}
	if !s.Within(t.Source.Party, t.Source.Account) {
		return opCashState{}, opForbidden()
	}
	return t, nil
}
func (f *Facts) opJournal(ctx context.Context, s ops.Operator, t opCashState, id, reason string, reverse bool) (opResult, error) {
	row, e := f.q.OpsJournal(ctx, db.OpsJournalParams{EntityID: s.Entity, ID: t.Evidence})
	if e != nil {
		return opResult{}, e
	}
	x := t.Source
	j := ops.Journal{ID: opCashID(row.JournalID), OperationID: id, Source: x.EventID, Actor: s.Actor, Reason: reason, At: opStamp(row.AtUs), Version: "1", Amount: x.Amount, Asset: x.Asset, Debit: x.Account, Credit: t.Counter, Proof: x.Proof}
	a := ops.Audit{Section: "cash", Kind: "CASH_REGISTER", Version: "1", ResourceID: x.EventID, Currency: x.Asset, OldValue: "0", NewValue: x.Amount}
	if x.Direction == "OUT" {
		j.Debit, j.Credit = j.Credit, j.Debit
	}
	if reverse {
		j.Reverses, j.ID, j.Proof = j.ID, opCashID(row.Correction), t.Reversal
		j.Debit, j.Credit = j.Credit, j.Debit
		a.Kind, a.Version, a.OldValue, a.NewValue, a.ResourceID = "CASH_REVERSE", "2", x.Amount, "0", j.Reverses
	}
	return opResult{party: x.Party, account: x.Account, Receipt: ops.Receipt{Audit: &a, Journal: &j}}, nil
}
func (f *Facts) opRegister(ctx context.Context, s ops.Operator, x ops.CashEvent) (opResult, error) {
	t, e := f.opSource(ctx, s, x.EventID, 0)
	if e != nil {
		return opResult{}, e
	}
	if t.Verifier == s.Actor {
		return opResult{}, opForbidden()
	}
	v := VerifiedCash{Entity: s.Entity, Verifier: t.Verifier, Counter: t.Counter, AssetClass: t.AssetClass, Event: t.Source}
	p, e := v.proof(s.Actor, cashReference("ops", s.Actor, x.OperationID))
	n, parse := amount.ParsePositive(x.Amount, amount.CashScale(x.Asset))
	id, reason := x.OperationID, x.Reason
	x.OperationID, x.Reason, x.Amount = "", "", t.Source.Amount
	if e != nil || parse != nil || p.Amount.Cmp(n) != 0 || x != t.Source {
		return opResult{}, opError("EVIDENCE_MISMATCH")
	}
	if t.Evidence != 0 {
		return opResult{}, opError("DUPLICATE_CASH_EVENT")
	}
	res, e := f.RecordCash(ctx, p)
	if e != nil {
		return opResult{}, e
	}
	if res.Replay {
		return opResult{}, opError("DUPLICATE_CASH_EVENT")
	}
	t.Evidence = res.ID
	return f.opJournal(ctx, s, t, id, reason, false)
}
func (f *Facts) opReverse(ctx context.Context, s ops.Operator, x ops.Reversal) (opResult, error) {
	original := opID(x.JournalID, "J-CASH-")
	if original == 0 || !recon.ValidRef(x.Proof) {
		return opResult{}, opInvalid()
	}
	t, e := f.opSource(ctx, s, "", original)
	if e != nil {
		return opResult{}, e
	}
	if t.Correction != 0 {
		return opResult{}, opError("ALREADY_REVERSED")
	}
	if x.ExpectedVersion != "1" {
		return opResult{}, opVersion(1)
	}
	if t.Reversal != x.Proof || t.Original != original {
		return opResult{}, opError("EVIDENCE_MISMATCH")
	}
	if s.Actor == t.Reviewer {
		return opResult{}, opForbidden()
	}
	_, e = f.CorrectPayment(ctx, funding.Correction{Entity: s.Entity, Institution: t.Source.Party, Operation: cashReference("ops", s.Actor, x.OperationID), Actor: s.Actor, Reason: x.Proof, EvidenceID: t.Evidence})
	if e != nil {
		return opResult{}, e
	}
	return f.opJournal(ctx, s, t, x.OperationID, x.Reason, true)
}
