package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/reportpage"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/funding"
	"github.com/ckanner/lp-mm/backend/internal/domain/settlement"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// A display reference can be shared by different principals. The domain key
// also binds the stable actor, including when a request is replayed later.
func opRef(actor, id string) string         { return cashReference("ops", actor)[:36] + "-" + id }
func opDisplayRef(actor, ref string) string { return strings.TrimPrefix(ref, opRef(actor, "")) }

// projectDeposit keeps exact, independently verified facts even when the
// supplementary valuation cannot be represented. Deductions use differences
// of per-lot rounded valuations so they add back to the verified total.
func projectDeposit(p capacity.Policy, used string, lots []capacity.Lot, at time.Time, net amount.Decimal) *ops.Deposit {
	d := &ops.Deposit{Count: opNumber(int64(len(lots))), Multiple: p.Multiplier, Principal: net.String()}
	unlocked := slices.Clone(lots)
	for i := range unlocked {
		unlocked[i].Frozen = "0"
	}
	unblocked, err := p.Assess(used, unlocked, at)
	if err != nil && !errors.Is(err, capacity.ErrFrozen) {
		return d
	}
	for i := range unlocked {
		unlocked[i].Paid = "0"
	}
	original, err := p.Assess(used, unlocked, at)
	if err != nil && !errors.Is(err, capacity.ErrFrozen) {
		return d
	}
	// Both operands passed Assess. Their difference can still require an
	// extra digit if the operands have different fractional scales.
	frozen, _ := unblocked.Eligible.Sub(net)
	offset, _ := original.Eligible.Sub(unblocked.Eligible)
	scale, _ := amount.FiatScale(p.Currency)
	_, freezeErr := amount.Parse(frozen.String(), scale)
	_, offsetErr := amount.Parse(offset.String(), scale)
	if freezeErr != nil || offsetErr != nil {
		return d
	}
	d.Verified, d.Withdrawal, d.Offset = new(original.Eligible.String()), new(frozen.String()), new(offset.String())
	return d
}

func (f *Facts) opCapacity(ctx context.Context, s ops.Operator, id string, page opCursor, size int32) (ops.PartyCapacity, error) {
	if !s.Within(id, "") {
		return ops.PartyCapacity{}, opForbidden()
	}
	row, e := f.q.OpsCapacity(ctx, db.OpsCapacityParams{EntityID: s.Entity, InstitutionID: id})
	if e != nil {
		return ops.PartyCapacity{}, e
	}
	var p capacity.Policy
	var lots []capacity.Lot
	if json.Unmarshal(row.Policy, &p) != nil || json.Unmarshal(row.Lots, &lots) != nil {
		return ops.PartyCapacity{}, ErrInvalid
	}
	at := time.UnixMicro(row.AtUs)
	state, e := p.Assess(row.Used, lots, at)
	c := ops.Capacity{Limit: state.Ceiling.String(), Line: state.Near.String(), Used: row.Used, Available: state.Available.String(), Gap: state.Deficit.String(), Daily: row.Daily, Status: "READY"}
	switch {
	case errors.Is(e, capacity.ErrPolicy):
		c.Status = "MISSING"
	case state.Deficit.Sign() > 0:
		c.Status = "GAP"
	case e != nil || row.Blocked:
		c.Status = "FROZEN"
		c.Available = "0"
	case state.Used.Cmp(state.Ceiling) >= 0:
		c.Status = "LIMIT"
	case state.Available.Sign() == 0:
		c.Status = "NEAR"
	}
	if p.Mode == capacity.Deposit && c.Status != "MISSING" {
		c.Deposit = projectDeposit(p, row.Used, lots, at, state.Eligible)
	}
	// A page is valid only for the same actor, scope and financial snapshot.
	// Revalue on every read. Freezes, reversals and changes which leave the
	// aggregate unchanged must also invalidate an outstanding cursor.
	version := cashReference("collateral", opNumber(row.Revision), opNumber(row.CashVersion), c.Used, c.Daily, c.Status, string(row.Lots))
	if e = page.checkFundsPage(row.AtUs, size, version); e != nil {
		return ops.PartyCapacity{}, e
	}
	details := c.Deposit != nil && s.Has("CASH_READ") && s.AllAccounts
	start := opID(page.Last, "")
	if page.Last != "" && (!details || start == 0 || start >= int64(len(lots))) {
		return ops.PartyCapacity{}, opError("VERSION_CONFLICT")
	}
	if details {
		end := min(start+int64(size), int64(len(lots)))
		// OpsCapacity orders by immutable journal ID. No aliases, statement
		// references or unrestricted customer account data are projected.
		for _, l := range lots[start:end] {
			c.Deposit.Items = append(c.Deposit.Items, ops.DepositLot{Journal: "J-" + l.Reference, Asset: l.Currency, Amount: l.Principal, Paid: l.Paid, Frozen: l.Frozen})
		}
		if len(lots) == 1 {
			c.Deposit.Proof = c.Deposit.Items[0].Journal
		}
		if end < int64(len(lots)) {
			page.Last = opNumber(end)
			page.Mark = page.fundsMark(size, version)
			c.Deposit.NextCursor = page.encode()
		}
	}
	return ops.PartyCapacity{Party: id, PolicyVersion: opNumber(row.Revision), CashVersion: opNumber(row.CashVersion), AsOf: opStamp(page.Cut), Mode: p.Mode, Asset: p.Currency, Capacity: c}, nil
}

func opSide(asset, requested, settled string) ops.Side {
	return ops.Side{Asset: asset, Requested: requested, Settled: settled, Scale: opReadScale(asset, requested, settled)}
}
func opTerms(r db.OpsObligationRow) (ops.Obligation, error) {
	o := ops.Obligation{Party: r.InstitutionID, UsageID: "U-" + opNumber(r.HoldID), Reserve: r.Reserve, Version: opNumber(r.Revision + 1),
		CashVersion: opNumber(r.CashVersion), PolicyVersion: opNumber(r.PolicyVersion), AsOf: opStamp(r.AtUs), Sources: []ops.Source{}, Allocations: []ops.Assigned{},
		Incoming: opSide(r.ReceiveCurrency, r.Receivable, r.Received), Outgoing: opSide(r.PayCurrency, r.Payable, r.Delivered)}
	state := settlement.State{Released: r.Released, Review: r.Review, Deadline: time.UnixMicro(r.DueUs).UTC()}
	for _, v := range []struct {
		text string
		n    *amount.Decimal
	}{{r.Receivable, &state.Receivable}, {r.Received, &state.Received}, {r.Payable, &state.Payable}, {r.Delivered, &state.Delivered}} {
		x, e := amount.Parse(v.text, amount.MaxScale)
		if e != nil {
			return ops.Obligation{}, ErrInvalid
		}
		*v.n = x
	}
	status, e := state.Project(time.UnixMicro(r.AtUs))
	if e != nil || r.DueUs <= 0 || status.Deadline.Year() > 9999 {
		return ops.Obligation{}, ErrInvalid
	}
	// The deadline can pass without a write. Only expose the projected
	// reason code, never a verifier's note or the last stored flag alone.
	o.DueAt = status.Deadline.Format("2006-01-02T15:04:05.000000Z")
	switch status.Review {
	case "", "OVERDUE", "EARLY_DELIVERY", "REVERSED", "DISPUTED":
		o.ReviewReason = status.Review
	default:
		return ops.Obligation{}, ErrInvalid
	}
	o.Incoming.Open, o.Outgoing.Open = status.Uncollected.String(), status.Undelivered.String()
	o.State = map[string]string{"SETTLED": "CLOSED", "REVIEW": "REVIEW", "WAIT_RECEIPT": "RECEIVABLE", "PART_RECEIVED": "PARTIAL", "WAIT_DELIVERY": "DELIVERY", "PART_DELIVERED": "DELIVERING"}[status.Stage]
	return o, nil
}
func opAvailable(s ops.Operator, t opCashState, o ops.Obligation) ops.Source {
	v := t.evidence()
	x := ops.Source{ID: v.ID, Purpose: v.Purpose, Account: v.Account, Direction: v.Direction, Asset: v.Asset, Scale: v.Scale, Proof: v.Proof, Journal: v.Related, Correction: opCashID(t.Correction), Amount: v.Amount, Remaining: t.Remaining, Maximum: "0"}
	side := o.Incoming
	if v.Direction == "OUT" {
		side = o.Outgoing
	}
	if x.Correction == "" && t.Reversal == "" && v.Asset == side.Asset && (v.Purpose != "DEPOSIT" || s.Has("DEPOSIT_ALLOCATE")) {
		rem, _ := amount.Parse(t.Remaining, amount.MaxScale)
		open, _ := amount.Parse(side.Open, amount.MaxScale)
		x.Maximum = rem.Min(open).String()
	}
	// Older crypto allocations may carry finer fractions even when their
	// sum and the remaining balance happen to have a short representation.
	// Use one stable read scale for the source across all history pages.
	if _, err := amount.FiatScale(v.Asset); err != nil {
		x.Scale = amount.MaxScale
	}
	return x
}

type opAllocationRow struct {
	Cash   opCashState
	Action *opAssignment
}
type opAssignment struct {
	Actor  string
	ID, At int64
	ops.Assigned
}

func (f *Facts) opObligation(ctx context.Context, s ops.Operator, id string, c opCursor, size int32) (ops.Obligation, error) {
	return f.opObligationFor(ctx, s, id, c, size, "", 0)
}
func (f *Facts) opObligationFor(ctx context.Context, s ops.Operator, id string, c opCursor, size int32, target string, assignment int64) (ops.Obligation, error) {
	r, e := f.q.OpsObligation(ctx, db.OpsObligationParams{Entity: s.Entity, Obligation: opID(id, "S-"), AllParties: s.AllParties, Parties: s.Parties,
		AllAccounts: s.AllAccounts, Accounts: s.Accounts, BeforeUs: c.At, BeforeID: c.Last, BeforeAction: c.ActionID, ActionUs: c.ActionAt, MaxRows: size + 1, Target: target, Assignment: assignment})
	if e != nil {
		return ops.Obligation{}, e
	}
	o, e := opTerms(r)
	var history []opAllocationRow
	if e != nil || json.Unmarshal(r.History, &history) != nil {
		return ops.Obligation{}, ErrInvalid
	}
	version := cashReference("history", o.CashVersion, o.PolicyVersion, o.Version, o.State)
	if e = c.checkFundsPage(r.AtUs, size, version); e != nil {
		return ops.Obligation{}, e
	}
	o.ID, o.AsOf = id, opStamp(c.Cut)
	// Bound the number of assignments as well as the number of sources.
	// Keep only the first copy of each source on a page, but repeat it on
	// continuation pages so a single page is always self-contained.
	type part struct {
		Source   ops.Source
		Assigned *ops.Assigned
	}
	rows := make([]part, min(len(history), int(size)))
	for i := range rows {
		rows[i].Source = opAvailable(s, history[i].Cash, o)
		if a := history[i].Action; a != nil {
			a.OperationID = opDisplayRef(a.Actor, a.OperationID)
			rows[i].Assigned = &a.Assigned
		}
	}
	n, ok := reportpage.Fit(rows)
	if !ok {
		return ops.Obligation{}, opError("REPORT_TOO_LARGE")
	}
	for i, r := range rows[:n] {
		if i == 0 || r.Source.ID != rows[i-1].Source.ID {
			o.Sources = append(o.Sources, r.Source)
		}
		if r.Assigned != nil {
			o.Allocations = append(o.Allocations, *r.Assigned)
		}
	}
	if n < len(history) {
		last := history[n-1]
		c.ActionAt, c.ActionID = 0, 0
		if last.Action != nil && history[n].Cash.Source.EventID == last.Cash.Source.EventID {
			c.ActionAt, c.ActionID = last.Action.At, last.Action.ID
		}
		o.NextCursor = c.nextFundsPage(last.Cash, size, version)
	}
	return o, nil
}

// A legacy acknowledgement could store only the first 50 sources and
// silently omit this very action. An obsolete page cursor cannot resume on
// the new history projection. Preserve complete, deliverable replies.
func (f *Facts) fitAllocationReceipt(ctx context.Context, s ops.Operator, row db.ReadOperationRow, r *ops.Receipt) error {
	var saved struct{ Current ops.Obligation }
	if json.Unmarshal(row.Receipt, &saved) != nil {
		return ErrInvalid
	}
	o := saved.Current
	revision := opID(o.Version, "")
	if o.Party == "" || o.Party != row.Party || o.ID != r.Audit.ResourceID || revision < 2 ||
		o.Version != r.Audit.Version || r.Audit.OperationID != r.OperationID || r.Audit.Actor != s.Actor || r.Audit.Kind != row.Action {
		return ErrInvalid
	}
	raw, _ := json.Marshal(r)
	if len(raw) <= 64<<10 && o.NextCursor == "" {
		// Display IDs were scoped by actor in older receipts. Never select
		// one of several homonyms based on presentation order.
		matches, linked := 0, false
		for _, a := range o.Allocations {
			if a.OperationID == r.OperationID {
				matches++
				linked = slices.ContainsFunc(o.Sources, func(src ops.Source) bool { return src.ID == a.Source })
			}
		}
		if matches == 1 && linked {
			return nil
		}
	}
	// Restore just the immutable assignment under the original authorization
	// scope and version. Never substitute a present-day source balance.
	entry, e := f.q.ArchivedAllocation(ctx, db.ArchivedAllocationParams{EntityID: s.Entity, Actor: s.Actor,
		OperationID: opRef(s.Actor, r.OperationID), ObligationID: opID(o.ID, "S-"), InstitutionID: row.Party,
		Revision: revision - 1, AccountKey: row.AccountKey})
	if e != nil {
		return e
	}
	src := o.Sources
	o.Sources = []ops.Source{}
	for _, x := range src {
		if x.ID == entry.EventID {
			o.Sources = append(o.Sources, x)
			break
		}
	}
	o.Allocations = []ops.Assigned{{OperationID: r.OperationID, Source: entry.EventID, Journal: entry.Journal, Amount: entry.Amount}}
	o.NextCursor, o.AllocationOnly = "", true
	r.Current = o
	return nil
}
func (f *Facts) opAllocate(ctx context.Context, s ops.Operator, x ops.Allocation) (opResult, error) {
	t, e := f.opSource(ctx, s, x.Source, 0)
	if e != nil {
		return opResult{}, e
	}
	owner := t.Source.Party
	if t.Evidence == 0 || t.Correction != 0 || t.Reversal != "" || opCashID(t.Original) != x.Journal {
		return opResult{}, opError("EVIDENCE_MISMATCH")
	}
	if t.Source.Purpose == "DEPOSIT" && !s.Has("DEPOSIT_ALLOCATE") {
		return opResult{}, opForbidden()
	}
	if _, e = f.cashLock(ctx, s.Entity, owner, t.Evidence); e != nil {
		return opResult{}, e
	}
	if e = f.lockSettlement(ctx, s.Entity, owner); e != nil {
		return opResult{}, e
	}
	o, e := f.opObligationFor(ctx, s, x.ObligationID, opCursor{At: math.MaxInt64}, 1, x.Source, 0)
	if e != nil {
		return opResult{}, e
	}
	if o.Party != owner || len(o.Sources) != 1 || o.Sources[0].Correction != "" {
		return opResult{}, opError("EVIDENCE_MISMATCH")
	}
	revision := opID(o.Version, "")
	if o.Version != x.ExpectedVersion || o.PolicyVersion != x.PolicyVersion || o.CashVersion != x.CashVersion {
		return opResult{}, opVersion(revision)
	}
	n, e := amount.ParsePositive(x.Amount, amount.CashScale(t.Source.Asset))
	maxQty, _ := amount.Parse(o.Sources[0].Maximum, amount.MaxScale)
	if e != nil && funding.ExactRemainder(t.Source.Asset, x.Amount, maxQty) {
		n, e = maxQty, nil
	}
	if e != nil || n.Cmp(maxQty) > 0 {
		return opResult{}, opError("ALLOCATION_EXCEEDED")
	}
	cmd := settlement.Command{Key: settlement.Key{Entity: s.Entity, Institution: owner, ObligationID: opID(o.ID, "S-")}, Actor: s.Actor, Operation: opRef(s.Actor, x.OperationID), Expected: revision - 1}
	applied, e := f.Allocate(ctx, settlement.Allocation{Command: cmd, EvidenceID: t.Evidence, Quantity: n, DepositApproved: s.Has("DEPOSIT_ALLOCATE")})
	if e != nil {
		return opResult{}, e
	}
	current, e := f.opObligationFor(ctx, s, o.ID, opCursor{At: math.MaxInt64}, 1, x.Source, applied.ID)
	if e != nil {
		return opResult{}, e
	}
	if len(current.Sources) != 1 || current.Sources[0].ID != x.Source || len(current.Allocations) != 1 ||
		current.Allocations[0].Source != x.Source || current.Allocations[0].OperationID != x.OperationID || current.Allocations[0].Amount != n.String() || current.NextCursor != "" {
		return opResult{}, ErrInvalid
	}
	current.AllocationOnly = true
	a := ops.Audit{Section: "settlement", Kind: "SETTLEMENT_ALLOCATE", Version: current.Version, ResourceID: o.ID, Currency: t.Source.Asset, OldValue: o.State, NewValue: current.State}
	return opResult{party: owner, account: t.Source.Account, Receipt: ops.Receipt{Audit: &a, Current: current}}, nil
}
