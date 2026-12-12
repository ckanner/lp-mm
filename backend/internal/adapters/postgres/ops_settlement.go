package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/settlement"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// A display reference can be shared by different principals. The domain key
// also binds the stable actor, including when a request is replayed later.
func opRef(actor, id string) string         { return cashReference("ops", actor)[:36] + "-" + id }
func opDisplayRef(actor, ref string) string { return strings.TrimPrefix(ref, opRef(actor, "")) }

func (f *Facts) opCapacity(ctx context.Context, s ops.Operator, id string) (ops.PartyCapacity, error) {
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
		// Every amount is in the policy currency. Reuse the same per-lot
		// conversion and rounding as admission to avoid summing unlike assets.
		d := ops.Deposit{Multiple: p.Multiplier, Principal: state.Eligible.String()}
		for i, l := range lots {
			lots[i].Frozen = "0"
			d.Proof = "J-" + l.Reference
		}
		unblocked, _ := p.Assess(row.Used, lots, at)
		for i := range lots {
			lots[i].Paid = "0"
		}
		original, _ := p.Assess(row.Used, lots, at)
		frozen, _ := unblocked.Eligible.Sub(state.Eligible)
		offset, _ := original.Eligible.Sub(unblocked.Eligible)
		d.Verified, d.Withdrawal, d.Offset = original.Eligible.String(), frozen.String(), offset.String()
		c.Deposit = &d
	}
	return ops.PartyCapacity{Party: id, PolicyVersion: opNumber(row.Revision), CashVersion: opNumber(row.CashVersion), AsOf: opStamp(row.AtUs), Mode: p.Mode, Asset: p.Currency, Capacity: c}, nil
}

func opSide(asset, requested, settled string) ops.Side {
	return ops.Side{Asset: asset, Requested: requested, Settled: settled, Scale: opScale(asset)}
}
func opTerms(r db.OpsObligationRow) (ops.Obligation, error) {
	o := ops.Obligation{Party: r.InstitutionID, UsageID: "U-" + opNumber(r.HoldID), Reserve: r.Reserve, Version: opNumber(r.Revision + 1),
		CashVersion: opNumber(r.CashVersion), PolicyVersion: opNumber(r.PolicyVersion), AsOf: opStamp(r.AtUs), Sources: []ops.Source{}, Allocations: []ops.Assigned{},
		Incoming: opSide(r.ReceiveCurrency, r.Receivable, r.Received), Outgoing: opSide(r.PayCurrency, r.Payable, r.Delivered)}
	state := settlement.State{Released: r.Released, Review: r.Review, Deadline: time.UnixMicro(r.DueUs)}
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
	if e != nil {
		return ops.Obligation{}, ErrInvalid
	}
	o.Incoming.Open, o.Outgoing.Open = status.Uncollected.String(), status.Undelivered.String()
	o.State = map[string]string{"SETTLED": "CLOSED", "REVIEW": "REVIEW", "WAIT_RECEIPT": "RECEIVABLE", "PART_RECEIVED": "PARTIAL", "WAIT_DELIVERY": "DELIVERY", "PART_DELIVERED": "DELIVERING"}[status.Stage]
	return o, nil
}
func opAvailable(s ops.Operator, t opCashState, o ops.Obligation) ops.Source {
	v := t.evidence()
	x := ops.Source{ID: v.ID, Direction: v.Direction, Asset: v.Asset, Scale: v.Scale, Proof: v.Proof, Journal: v.Related, Correction: opCashID(t.Correction), Amount: v.Amount, Remaining: t.Remaining, Maximum: "0"}
	side := o.Incoming
	if v.Direction == "OUT" {
		side = o.Outgoing
	}
	if x.Correction == "" && t.Reversal == "" && v.Asset == side.Asset && (v.Purpose != "DEPOSIT" || s.Has("DEPOSIT_ALLOCATE")) {
		rem, _ := amount.Parse(t.Remaining, amount.MaxScale)
		open, _ := amount.Parse(side.Open, amount.MaxScale)
		x.Maximum = rem.Min(open).String()
	}
	return x
}
func (f *Facts) opObligation(ctx context.Context, s ops.Operator, id string, c opCursor, size int32) (ops.Obligation, error) {
	return f.opObligationFor(ctx, s, id, c, size, "")
}
func (f *Facts) opObligationFor(ctx context.Context, s ops.Operator, id string, c opCursor, size int32, target string) (ops.Obligation, error) {
	r, e := f.q.OpsObligation(ctx, db.OpsObligationParams{Entity: s.Entity, Obligation: opID(id, "S-"), AllParties: s.AllParties, Parties: s.Parties,
		AllAccounts: s.AllAccounts, Accounts: s.Accounts, AfterID: c.Last, MaxRows: size + 1, Target: target})
	if e != nil {
		return ops.Obligation{}, e
	}
	o, e := opTerms(r)
	var src []opCashState
	var allocations []struct {
		Actor string
		ops.Assigned
	}
	if e != nil || json.Unmarshal(r.Sources, &src) != nil || json.Unmarshal(r.Assigned, &allocations) != nil {
		return ops.Obligation{}, ErrInvalid
	}
	o.ID = id
	shown := make(map[string]bool)
	for i, t := range src {
		if i == int(size) {
			o.NextCursor = c.encode()
			break
		}
		o.Sources = append(o.Sources, opAvailable(s, t, o))
		c.Last = t.Source.EventID
		shown[c.Last] = true
	}
	for _, a := range allocations {
		if shown[a.Source] {
			a.OperationID = opDisplayRef(a.Actor, a.OperationID)
			o.Allocations = append(o.Allocations, a.Assigned)
		}
	}
	return o, nil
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
	o, e := f.opObligationFor(ctx, s, x.ObligationID, opCursor{}, 1, x.Source)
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
	n, e := amount.ParsePositive(x.Amount, o.Sources[0].Scale)
	maxQty, _ := amount.Parse(o.Sources[0].Maximum, amount.MaxScale)
	if e != nil || n.Cmp(maxQty) > 0 {
		return opResult{}, opError("ALLOCATION_EXCEEDED")
	}
	cmd := settlement.Command{Key: settlement.Key{Entity: s.Entity, Institution: owner, ObligationID: opID(o.ID, "S-")}, Actor: s.Actor, Operation: opRef(s.Actor, x.OperationID), Expected: revision - 1}
	_, e = f.Allocate(ctx, settlement.Allocation{Command: cmd, EvidenceID: t.Evidence, Quantity: n, DepositApproved: s.Has("DEPOSIT_ALLOCATE")})
	if e != nil {
		return opResult{}, e
	}
	page := ops.Query{Resource: "obligations", ID: o.ID}
	c, size, _ := pageFor(s, page)
	current, e := f.opObligation(ctx, s, o.ID, c, size)
	if e != nil {
		return opResult{}, e
	}
	a := ops.Audit{Section: "settlement", Kind: "SETTLEMENT_ALLOCATE", Version: current.Version, ResourceID: o.ID, Currency: t.Source.Asset, OldValue: o.State, NewValue: current.State}
	return opResult{party: owner, account: t.Source.Account, Receipt: ops.Receipt{Audit: &a, Current: current}}, nil
}
