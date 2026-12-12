package postgres

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/funding"
	"github.com/ckanner/lp-mm/backend/internal/domain/legs"
	"github.com/ckanner/lp-mm/backend/internal/domain/settlement"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

type Obligation struct {
	Entity, Institution, ClientOrderID, Actor string
	Receivable, Payable                       legs.Cash
	ReceivableAccount, PayableAccount         string
	JournalID                                 int64 // optional cross-check, resolved through the confirmed trade
	DueAt                                     time.Time
}

// OpenObligation requires the admission, customer trade, journal, position and
// recalculation linkage in this transaction. No amount comes from a cash form.
func (f *Facts) OpenObligation(ctx context.Context, o Obligation) (Result, error) {
	return f.record(func() (Result, error) {
		if !validKeys(o.Entity, o.ClientOrderID, o.Actor) || !catalog.ValidSubject(o.Institution) || o.JournalID < 0 ||
			!funding.ValidFact(o.Receivable.Currency, o.Receivable.Amount) || !funding.ValidFact(o.Payable.Currency, o.Payable.Amount) ||
			o.Receivable.Currency == o.Payable.Currency || o.DueAt.UnixMicro() <= 0 || o.DueAt.Year() > 9999 || o.DueAt.Nanosecond()%1000 != 0 {
			return Result{}, ErrInvalid
		}
		a := db.OpenObligationParams{Entity: o.Entity, Institution: o.Institution, OrderRef: o.ClientOrderID, Actor: o.Actor, DueUs: o.DueAt.UnixMicro(),
			ReceiveAccount: o.ReceivableAccount, ReceiveCurrency: o.Receivable.Currency, Receivable: o.Receivable.Amount.String(),
			PayAccount: o.PayableAccount, PayCurrency: o.Payable.Currency, Payable: o.Payable.Amount.String(), JournalID: o.JournalID}
		id, err := f.q.OpenObligation(ctx, a)
		if errors.Is(err, pgx.ErrNoRows) {
			return replay(f.q.MatchObligation(ctx, db.MatchObligationParams{
				Entity: a.Entity, Institution: a.Institution, OrderRef: a.OrderRef, DueUs: a.DueUs, JournalID: a.JournalID,
				ReceiveAccount: a.ReceiveAccount, ReceiveCurrency: a.ReceiveCurrency, Receivable: a.Receivable,
				PayAccount: a.PayAccount, PayCurrency: a.PayCurrency, Payable: a.Payable,
			}))
		}
		return Result{ID: id}, err
	})
}
func (f *Facts) SettlementHeld(ctx context.Context, entity, owner string) (bool, error) {
	n, err := f.q.SettlementHeld(ctx, db.SettlementHeldParams{EntityID: entity, InstitutionID: owner})
	return n > 0, err
}

type obligationSnapshot struct {
	settlement.Status
	receiveAccount, payAccount string
	at                         time.Time
}

func (f *Facts) readObligation(ctx context.Context, k settlement.Key) (obligationSnapshot, error) {
	r, err := f.q.ReadSettlement(ctx, db.ReadSettlementParams{EntityID: k.Entity, InstitutionID: k.Institution, ID: k.ObligationID})
	if err != nil {
		return obligationSnapshot{}, err
	}
	state := settlement.State{Deadline: time.UnixMicro(r.DueUs).UTC(), Review: r.Review, Released: r.Released}
	for _, v := range []struct {
		text string
		dst  *amount.Decimal
	}{
		{r.Owed, &state.Receivable}, {r.Due, &state.Payable}, {r.Collected, &state.Received}, {r.Delivered, &state.Delivered},
	} {
		if *v.dst, err = amount.Parse(v.text, amount.MaxScale); err != nil {
			return obligationSnapshot{}, ErrInvalid
		}
	}
	at := time.UnixMicro(r.NowUs).UTC()
	s, err := state.Project(at)
	if err != nil {
		return obligationSnapshot{}, err
	}
	s.Key, s.Revision = k, r.Revision
	s.ReceiveCurrency, s.PayCurrency, s.OriginalNotional, s.CapacityCurrency = r.ReceiveCurrency, r.PayCurrency, r.Notional, r.CapacityCurrency
	return obligationSnapshot{Status: s, receiveAccount: r.ReceiveAccount, payAccount: r.PayAccount, at: at}, nil
}

func (f *Facts) ReadObligation(ctx context.Context, k settlement.Key) (settlement.Status, error) {
	s, err := f.readObligation(ctx, k)
	return s.Status, err
}

type settlementAction struct {
	settlement.Command
	change           settlement.Change
	source, corrects int64
	reason           string
	approved         bool
}

func (a settlementAction) fingerprint() string {
	return cashReference("allocation", a.Institution, strconv.FormatInt(a.ObligationID, 10), a.change.Action, a.change.Delta.String(),
		strconv.FormatInt(a.source, 10), strconv.FormatInt(a.corrects, 10), a.reason, strconv.FormatBool(a.approved))
}

func (f *Facts) Allocate(ctx context.Context, x settlement.Allocation) (Result, error) {
	return f.record(func() (Result, error) {
		if x.EvidenceID <= 0 || x.Quantity.Sign() <= 0 {
			return Result{}, ErrInvalid
		}
		return f.allocate(ctx, settlementAction{Command: x.Command, change: settlement.Change{Delta: x.Quantity}, source: x.EvidenceID, approved: x.DepositApproved}, false)
	})
}
func (f *Facts) CorrectAllocation(ctx context.Context, x settlement.Correction) (Result, error) {
	return f.record(func() (Result, error) {
		if x.EvidenceID <= 0 || x.AllocationID <= 0 || !identifier.MatchString(x.Reason) {
			return Result{}, ErrInvalid
		}
		return f.allocate(ctx, settlementAction{Command: x.Command, source: x.EvidenceID, corrects: x.AllocationID, reason: x.Reason}, false)
	})
}
func (f *Facts) ReviewObligation(ctx context.Context, x settlement.Review) (Result, error) {
	return f.record(func() (Result, error) {
		if !x.Authorized || !identifier.MatchString(x.Reason) {
			return Result{}, ErrInvalid
		}
		change := settlement.Change{Action: settlement.Dispute}
		if x.Resolve {
			change.Action = settlement.Resolve
		}
		return f.allocate(ctx, settlementAction{Command: x.Command, change: change, reason: x.Reason}, false)
	})
}

// CorrectPayment reverses all active allocations before the source itself.
// No external delivery is ever repeated. The journal lock and institution
// lock prevent the affected set from growing while it is enumerated.
func (f *Facts) CorrectPayment(ctx context.Context, c funding.Correction) (Result, error) {
	return f.record(func() (Result, error) {
		if _, err := f.cashLock(ctx, c.Entity, c.Institution, c.EvidenceID); err != nil {
			return Result{}, err
		}
		if err := f.lockSettlement(ctx, c.Entity, c.Institution); err != nil {
			return Result{}, err
		}
		rows, err := f.q.ActiveAllocations(ctx, db.ActiveAllocationsParams{EntityID: c.Entity, InstitutionID: c.Institution, Source: c.EvidenceID})
		if err != nil {
			return Result{}, err
		}
		for _, r := range rows {
			key := settlement.Key{Entity: c.Entity, Institution: c.Institution, ObligationID: r.ObligationID}
			cmd := settlement.Command{Key: key, Actor: c.Actor, Operation: cashReference("return", c.Operation, strconv.FormatInt(r.ID, 10))}
			a := settlementAction{Command: cmd, source: c.EvidenceID, corrects: r.ID, reason: c.Reason}
			if _, err = f.allocate(ctx, a, true); err != nil {
				return Result{}, err
			}
		}
		return f.CorrectCash(ctx, c)
	})
}

func (f *Facts) movement(ctx context.Context, a settlementAction, p db.LockCashEvidenceRow, s obligationSnapshot) (settlement.Change, int64, error) {
	if a.source == 0 {
		return a.change, 0, nil
	}
	if a.corrects != 0 {
		row, err := f.q.AllocationOriginal(ctx, db.AllocationOriginalParams{EntityID: a.Entity, InstitutionID: a.Institution, ObligationID: a.ObligationID, Source: a.source, Allocation: a.corrects})
		if err != nil {
			return settlement.Change{}, 0, err
		}
		q, err := amount.ParsePositive(row.Quantity, amount.MaxScale)
		return settlement.Change{Action: row.Action, Delta: q.Neg()}, row.JournalID, err
	}
	action, unit, open := settlement.Receive, s.ReceiveCurrency, s.Uncollected
	switch funding.Kind(p.Kind) {
	case funding.Delivery:
		action, unit, open = settlement.Deliver, s.PayCurrency, s.Undelivered
	case funding.Deposit:
		if !a.approved {
			return settlement.Change{}, 0, ErrInvalid
		}
	case funding.Receipt:
	default:
		return settlement.Change{}, 0, ErrInvalid
	}
	if unit != p.Currency {
		return settlement.Change{}, 0, ErrInvalid
	}
	available, err := f.q.AvailablePayment(ctx, db.AvailablePaymentParams{EntityID: a.Entity, ID: a.source})
	if err != nil {
		return settlement.Change{}, 0, err
	}
	rem, err := amount.Parse(available, amount.MaxScale)
	if err != nil || rem.Cmp(a.change.Delta) < 0 {
		return settlement.Change{}, 0, ErrConflict
	}
	if !funding.ValidCash(unit, a.change.Delta) && !funding.ExactRemainder(unit, a.change.Delta.String(), rem.Min(open)) {
		return settlement.Change{}, 0, ErrInvalid
	}
	return settlement.Change{Action: action, Delta: a.change.Delta}, 0, nil
}
func (f *Facts) allocationJournal(ctx context.Context, a settlementAction, p db.LockCashEvidenceRow, s obligationSnapshot, origin int64) (int64, error) {
	if a.source == 0 {
		return 0, nil
	}
	if p.Kind == string(funding.Deposit) {
		if _, err := changed(f.q.UseDeposit(ctx, db.UseDepositParams{EntityID: a.Entity, InstitutionID: a.Institution, JournalID: p.JournalID, Change: a.change.Delta.String()})); err != nil {
			return 0, err
		}
		if _, err := f.RevalueCapacity(ctx, a.Entity, a.Institution); err != nil {
			return 0, err
		}
	}
	ref := cashReference("allocation", a.Operation)
	var j Result
	var err error
	if origin > 0 {
		j, err = f.Reverse(ctx, Reversal{Entity: a.Entity, Actor: a.Actor, Reference: ref, OriginalID: origin})
	} else {
		debit, credit := p.CounterKey, s.receiveAccount
		if a.change.Action == settlement.Deliver {
			debit, credit = s.payAccount, p.CounterKey
		}
		q := a.change.Delta.String()
		j, err = f.Post(ctx, Journal{Entity: a.Entity, Kind: "ALLOCATION", Reference: ref, Purpose: a.change.Action, Actor: a.Actor,
			Lines: []Entry{{Account: debit, Currency: p.Currency, Side: "D", Amount: q}, {Account: credit, Currency: p.Currency, Side: "C", Amount: q}}})
	}
	if j.Replay {
		return 0, ErrConflict
	}
	return j.ID, err
}

func (f *Facts) allocate(ctx context.Context, a settlementAction, batch bool) (Result, error) {
	if !validKeys(a.Entity, a.Operation, a.Actor) || !catalog.ValidSubject(a.Institution) || a.ObligationID <= 0 || a.Expected < 0 {
		return Result{}, ErrInvalid
	}
	var source db.LockCashEvidenceRow
	var err error
	if a.source != 0 {
		source, err = f.cashLock(ctx, a.Entity, a.Institution, a.source)
		if err != nil {
			return Result{}, err
		}
	}
	if err = f.lockSettlement(ctx, a.Entity, a.Institution); err != nil {
		return Result{}, err
	}
	fingerprint := a.fingerprint()
	prior, err := f.q.ExistingAllocation(ctx, db.ExistingAllocationParams{EntityID: a.Entity, OperationID: a.Operation})
	if err == nil {
		if prior.Fingerprint != fingerprint {
			return Result{}, ErrConflict
		}
		return Result{ID: prior.ID, Replay: true}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Result{}, err
	}
	if _, err = changed(f.q.LockObligation(ctx, db.LockObligationParams{EntityID: a.Entity, InstitutionID: a.Institution, ID: a.ObligationID})); err != nil {
		return Result{}, err
	}
	s, err := f.readObligation(ctx, a.Key)
	if err != nil {
		return Result{}, err
	}
	if !batch && a.Expected != s.Revision {
		return Result{}, ErrConflict
	}
	change, origin, err := f.movement(ctx, a, source, s)
	if err != nil {
		return Result{}, err
	}
	next, err := s.Apply(change, s.at)
	if err != nil {
		return Result{}, err
	}
	a.change = change
	journal, err := f.allocationJournal(ctx, a, source, s, origin)
	if err != nil {
		return Result{}, err
	}
	return changed(f.q.RecordAllocation(ctx, db.RecordAllocationParams{
		EntityID: a.Entity, InstitutionID: a.Institution, ObligationID: a.ObligationID, Revision: s.Revision + 1, OperationID: a.Operation, Actor: a.Actor, Fingerprint: fingerprint,
		Action: change.Action, Source: a.source, Change: change.Delta.String(), JournalID: journal, CorrectsID: a.corrects, Reason: a.reason,
		Review: next.Review, Effect: next.Effect, Released: next.Released,
	}))
}
