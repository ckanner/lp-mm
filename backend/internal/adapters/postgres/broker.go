package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/broker"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func brokerKey(a broker.Account) []byte {
	data, _ := json.Marshal(a)
	h := sha256.Sum256(data)
	return h[:]
}

// An explicit policy change is the only operation that can enable sending.
// Reconnects and independent verification cannot overwrite operator settings.
func (f *Facts) ConfigureBroker(ctx context.Context, a broker.Account, enabled bool, expected int64, actor string) (Result, error) {
	return f.record(func() (Result, error) {
		if !a.Valid() || !validRevision(expected, actor) {
			return Result{}, ErrInvalid
		}
		return changed(f.q.ConfigureBroker(ctx, db.ConfigureBrokerParams{
			Actor: actor, Entity: a.Entity, Venue: a.Venue, Account: a.Alias, Pair: a.Pair, Sender: a.Sender, Target: a.Target,
			Trading: a.Trading, PositionKey: a.Position, Collateral: a.Collateral, Expense: a.Expense, Binding: brokerKey(a), Expected: expected, Enabled: enabled}))
	})
}

// ObserveBroker persists mismatches too. A mismatching checkpoint blocks
// fresh orders. It never rewrites a broker position or a collateral balance.
func (s *Store) ObserveBroker(ctx context.Context, x broker.Statement) (bool, error) {
	if !x.Valid() {
		return false, ErrInvalid
	}
	var matched bool
	err := s.WithinFacts(ctx, func(f *Facts) error {
		row, err := f.q.ObserveBroker(ctx, db.ObserveBrokerParams{Proof: x.Proof, CutUs: x.At.UnixMicro(), UntilUs: x.Until.UnixMicro(),
			Base: x.Base.String(), Counter: x.Quote.String(), Deposit: x.Deposit.String(), Used: x.Used.String(), Credit: x.Credit.String(), Binding: brokerKey(x.Account)})
		matched = row.Matched.Valid && row.Matched.Bool
		return err
	})
	return matched && err == nil, err
}

func (f *Facts) brokerOutput(ctx context.Context, id, order int64, x broker.Outbound) (broker.Outbound, error) {
	row, err := f.q.BrokerOutput(ctx, db.BrokerOutputParams{Kind: x.Kind, HeadID: id, Generation: x.Generation, OrderID: order, FirstNo: x.First, LastNo: x.Last})
	if err != nil {
		return broker.Outbound{}, err
	}
	x.Sequence, x.SentAt = row.Seq, time.UnixMicro(row.SentUs).UTC()
	if !x.Valid() {
		return broker.Outbound{}, ErrInvalid
	}
	return x, nil
}

func (s *Store) OpenBroker(ctx context.Context, a broker.Account) (broker.Outbound, error) {
	if !a.Valid() {
		return broker.Outbound{}, ErrInvalid
	}
	var out broker.Outbound
	err := s.WithinFacts(ctx, func(f *Facts) error {
		row, err := f.q.OpenBroker(ctx, brokerKey(a))
		if err != nil {
			return err
		}
		out, err = f.brokerOutput(ctx, row.ID, 0, broker.Outbound{Kind: broker.Admin, Session: broker.Session{Account: a, Generation: row.Generation}})
		return err
	})
	if err != nil {
		return broker.Outbound{}, err
	}
	return out, nil
}

func (f *Facts) lockBroker(ctx context.Context, x broker.Session) (db.LockBrokerRow, error) {
	return f.q.LockBroker(ctx, db.LockBrokerParams{Binding: brokerKey(x.Account), Generation: x.Generation})
}

func (f *Facts) brokerOrder(ctx context.Context, a broker.Account, id int64, clientID string) (int64, broker.Prior, bool, error) {
	row, err := f.q.BrokerOrder(ctx, db.BrokerOrderParams{HeadID: id, ClientID: clientID})
	if err != nil {
		return 0, broker.Prior{}, false, err
	}
	p := broker.Prior{Order: venue.Order{Key: venue.Key{Venue: a.Venue, Account: a.Alias, Pair: a.Pair, ClientID: clientID}, Side: venue.Side(row.Side)},
		Claimed: time.UnixMicro(row.ClaimedUs).UTC(), Remote: row.Remote, State: venue.State(row.State)}
	if row.State == "SENDING" {
		p.State = venue.Unknown
		if row.Remote != "" {
			p.State = venue.Accepted
		}
	}
	for _, v := range []struct {
		raw string
		dst *amount.Decimal
	}{
		{row.Qty, &p.Order.Quantity}, {row.Price, &p.Order.Limit}, {row.Filled, &p.Filled}, {row.Costs, &p.Fees}, {row.Cash, &p.Value}, {row.Fee, &p.FeeCap},
	} {
		if *v.dst, err = amount.Parse(v.raw, amount.MaxScale); err != nil {
			return 0, broker.Prior{}, false, ErrInvalid
		}
	}
	return row.ID, p, row.Queried, nil
}

// LookupBroker can only request the original order. It takes no submit slot,
// even while the venue is halted, manually disabled or under investigation.
func (s *Store) LookupBroker(ctx context.Context, x broker.Session, clientID string) (broker.Outbound, error) {
	if !x.Valid() || !identifier.MatchString(clientID) {
		return broker.Outbound{}, ErrInvalid
	}
	var out broker.Outbound
	err := s.WithinFacts(ctx, func(f *Facts) error {
		h, err := f.lockBroker(ctx, x)
		if err != nil {
			return err
		}
		if h.LogonSeq == 0 || h.NextIn <= h.LogonSeq {
			return venue.ErrUnavailable
		}
		order, p, _, err := f.brokerOrder(ctx, x.Account, h.ID, clientID)
		if err != nil {
			return err
		}
		out, err = f.brokerOutput(ctx, h.ID, order, broker.Outbound{Kind: broker.Status, Session: x, Order: p.Order})
		return err
	})
	if err != nil {
		return broker.Outbound{}, err
	}
	return out, nil
}

func (s *Store) CheckBrokerWrite(ctx context.Context, c hedge.Control, node string, p hedge.Permit) error {
	if c.Halted || c.Entity != p.Entity || !p.Valid() || !validKeys(c.ID, c.Writer, node) || c.Revision < 1 || p.OrderID < 0 {
		return ErrInvalid
	}
	o := p.Order
	return s.WithinFacts(ctx, func(f *Facts) error {
		_, err := f.q.BrokerWriteGate(ctx, db.BrokerWriteGateParams{
			Entity: c.Entity, Command: c.ID, Revision: c.Revision, Writer: c.Writer, NodeID: node, Instrument: p.Instrument, TriggerRef: p.Trigger,
			OrderID: p.OrderID, ActionID: p.ControlID, Deadline: p.Deadline.UnixMicro(), Claimed: p.Claimed.UnixMicro(), RouteRevision: p.RouteRevision,
			Venue: o.Key.Venue, Account: o.Key.Account, ClientID: o.Key.ClientID, Side: string(o.Side), Qty: o.Quantity.String(), Price: o.Limit.String()})
		if errors.Is(err, pgx.ErrNoRows) {
			return venue.ErrUnavailable
		}
		return err
	})
}

// AcquireBroker commits a unique SENDING, the outgoing FIX sequence, credit
// and margin reservation under one lock. A lost commit grants no packet.
func (s *Store) AcquireBroker(ctx context.Context, x broker.Session, r broker.Request) (hedge.Permit, broker.Outbound, error) {
	if !r.Valid(x) {
		return hedge.Permit{}, broker.Outbound{}, ErrInvalid
	}
	var permit hedge.Permit
	var out broker.Outbound
	err := s.WithinFacts(ctx, func(f *Facts) error {
		p, err := f.lockPosition(ctx, r.Intent.Key, true)
		if err != nil {
			return err
		}
		h, err := f.lockBroker(ctx, x)
		if err != nil {
			return err
		}
		if !h.Enabled || h.Revision != r.Revision || h.Review || h.LogonSeq == 0 || h.NextIn <= h.LogonSeq {
			return venue.ErrUnavailable
		}
		_, err = f.q.LockBrokerMarket(ctx, db.LockBrokerMarketParams{Venue: x.Venue, Pair: x.Pair, Generation: r.MarketSession, Sender: x.Sender, Target: x.Target})
		if err != nil {
			return err
		}
		b, err := f.loadBook(ctx, x.Source, r.MarketSession)
		if err != nil {
			return err
		}
		pending, err := f.pendingHedges(ctx, p.Key, 0)
		if err != nil {
			return err
		}
		at, err := f.q.HedgeClock(ctx)
		if err != nil {
			return err
		}
		if !guardBroker(f.profile, x, &r, &b, at) {
			return venue.ErrUnavailable
		}
		in := r.Risk
		in.Position, in.Pending, in.At = p, pending, time.UnixMicro(at).UTC()
		in.Bid, _ = b.Bids[0].Price.Sub(r.FeePerBase)
		in.Ask, _ = b.Asks[0].Price.Add(r.FeePerBase)
		funds, err := f.q.BrokerFunds(ctx, db.BrokerFundsParams{HeadID: h.ID, AtUs: at})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var plan broker.Plan
		d, err := f.evaluateRisk(ctx, in, r.Marks, func(d risk.Decision) bool {
			var ok bool
			plan, ok = r.Select(x.Account, d, b)
			return ok && plan.Covered(funds.Credit, funds.Available)
		})
		if err != nil {
			return err
		}
		if d.Sendable.Sign() == 0 {
			return nil
		}
		permit, out, err = f.dispatchBroker(ctx, x, h.ID, r, d, b, plan, funds)
		return err
	})
	if err != nil {
		return hedge.Permit{}, broker.Outbound{}, err
	}
	if permit.OrderID == 0 {
		return hedge.Permit{}, broker.Outbound{}, venue.ErrUnavailable
	}
	return permit, out, nil
}

func (f *Facts) dispatchBroker(ctx context.Context, x broker.Session, id int64, r broker.Request, d risk.Decision, b market.Snapshot, p broker.Plan, funds db.BrokerFundsRow) (hedge.Permit, broker.Outbound, error) {
	var none hedge.Permit
	var empty broker.Outbound
	_, err := f.q.TakeHedgeSlot(ctx, db.TakeHedgeSlotParams{Entity: x.Entity, Venue: x.Venue, Account: x.Alias, AtUs: d.At.UnixMicro(), IntervalUs: r.Interval.Microseconds()})
	if errors.Is(err, pgx.ErrNoRows) {
		return none, empty, venue.ErrUnavailable
	}
	if err != nil {
		return none, empty, err
	}
	o := p.Order
	row, err := changed(f.q.EnqueueBroker(ctx, db.EnqueueBrokerParams{HeadID: id, TriggerRef: r.Intent.Trigger, ClientID: o.Key.ClientID, Side: string(o.Side), Qty: o.Quantity.String(), Price: o.Limit.String()}))
	if err != nil {
		return none, empty, err
	}
	sent, err := f.ClaimVenueSend(ctx, x.Entity, o)
	if err != nil {
		return none, empty, err
	}
	if sent.ID != row.ID {
		return none, empty, ErrConflict
	}
	deadline := min(b.ValidUntil.UnixMicro(), funds.UntilUs)
	_, err = changed(f.q.DispatchBroker(ctx, db.DispatchBrokerParams{HeadID: id, OrderID: row.ID, CheckID: funds.ID, MarketSession: b.Session, MarketVersion: b.Version,
		Deadline: deadline, Margin: r.MarginPerBase.String(), Fee: p.Fee.String(), ActionID: d.ControlID}))
	if err != nil {
		return none, empty, err
	}
	out, err := f.brokerOutput(ctx, id, row.ID, broker.Outbound{Kind: broker.Submit, Session: x, Order: o})
	return hedge.Permit{Intent: r.Intent, Order: o, OrderID: row.ID, ControlID: d.ControlID, RouteRevision: r.Revision, Claimed: d.At, Deadline: time.UnixMicro(deadline).UTC()}, out, err
}
