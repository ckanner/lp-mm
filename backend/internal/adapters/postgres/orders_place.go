package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/legs"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

func (f *Facts) replayOrder(ctx context.Context, s orders.Scope, x orders.Intent) (orders.Receipt, error) {
	r, err := f.receipt(ctx, s, x.ClientOrderID, true)
	if err != nil {
		return orders.Receipt{}, err
	}
	qty, e1 := amount.ParsePositive(x.Quantity, 18)
	price, e2 := amount.ParsePositive(x.SeenPrice, 18)
	r.Replay = true
	r.Mismatch = e1 != nil || e2 != nil || r.QuoteID != x.QuoteID || r.Quantity != qty.String() || r.Price != price.String()
	if r.Mismatch {
		if err = f.auditOrder(ctx, s, x.ClientOrderID, "REPLAY_MISMATCH"); err != nil {
			return orders.Receipt{}, err
		}
	}
	return r, nil
}

// PlaceOrder is called only within the authenticated transaction. A receipt
// remains provisional until the outer WithinFacts reports successful COMMIT.
func (f *Facts) PlaceOrder(ctx context.Context, s orders.Scope, x orders.Intent) (orders.Receipt, error) {
	return f.placeOrder(ctx, s, x, nil)
}

func (f *Facts) placeOrder(ctx context.Context, s orders.Scope, x orders.Intent, observe func() desk.Inputs) (orders.Receipt, error) {
	var receipt orders.Receipt
	_, err := f.record(func() (Result, error) {
		if !s.Valid() || !s.CanTrade {
			return Result{}, orders.ErrForbidden
		}
		if !orders.ValidID(x.ClientOrderID) {
			return Result{}, orders.ErrInvalid
		}
		id, err := f.q.ClaimOrderIntent(ctx, db.ClaimOrderIntentParams{EntityID: s.Entity, InstitutionID: s.Institution, SubjectID: s.Subject,
			ClientOrderID: x.ClientOrderID, Actor: s.Actor, Channel: s.Channel, AuthRevision: s.AuthorizationRevision})
		if errors.Is(err, pgx.ErrNoRows) {
			receipt, err = f.replayOrder(ctx, s, x)
			return Result{}, err
		}
		if err != nil {
			return Result{}, err
		}
		// Only the winner of the unique intent claim needs market authority.
		// Conflict/replay still uses the original subject and mismatch audit.
		if observe != nil {
			s = observe().WithMarket(s)
		}
		q, g, err := f.liveTerms(ctx, s, x.QuoteID)
		if err != nil {
			return Result{}, err
		}
		if q.manual && !s.CanAdjust {
			return Result{}, orders.ErrForbidden
		}
		a, next, err := q.Select(g.Plan, x, g.At)
		if err != nil {
			return Result{}, err
		}
		if err = g.Enabled(a); err != nil {
			return Result{}, err
		}
		receipt, err = f.bookOrder(ctx, s, orderPlan{id, x.ClientOrderID, q, g, a, next})
		// NOTIFY is delivered only on commit. Replays return above, and
		// rollback (including a failed lease check) discards the hint.
		if err == nil {
			for _, leg := range a.Legs {
				if leg.Source.Origin == "testnet" {
					return Result{}, f.q.NotifyTestnetRisk(ctx)
				}
			}
		}
		return Result{}, err
	})
	if err != nil {
		return orders.Receipt{}, err
	}
	return receipt, nil
}

type orderPlan struct {
	intent   int64
	clientID string
	quote    lockedTerms
	gate     orderGate
	a        legs.Allocation
	next     orders.Terms
}

func (o orderPlan) journal(s orders.Scope, id int64) Journal {
	r, p := o.a.Receivable, o.a.Payable
	client, desk := o.gate.Policy.ClientAccount, o.gate.Policy.TradingAccount
	return Journal{Entity: s.Entity, Kind: "CLIENT_TRADE", Purpose: "exchange", Reference: strconv.FormatInt(id, 10), Actor: s.Actor,
		Lines: []Entry{
			{Account: client, Side: "D", Currency: r.Currency, Amount: r.Amount.String()},
			{Account: desk, Side: "C", Currency: r.Currency, Amount: r.Amount.String()},
			{Account: desk, Side: "D", Currency: p.Currency, Amount: p.Amount.String()},
			{Account: client, Side: "C", Currency: p.Currency, Amount: p.Amount.String()},
		}}
}
func (o orderPlan) receipt(tradeID, fillID int64, at time.Time) orders.Receipt {
	q := o.next.Project(at)
	return orders.Receipt{ClientOrderID: o.clientID, QuoteID: o.quote.ID, OrderID: "O" + strconv.FormatInt(tradeID, 10), FillID: "F" + strconv.FormatInt(fillID, 10),
		Pair: q.Pair, Side: q.Side, Quantity: o.a.Quantity.String(), Price: o.a.Price.String(), Amount: o.a.Amount.String(), UsedQuantity: q.UsedQuantity,
		RemainingQuantity: q.RemainingQuantity, RemainingLevels: q.Levels, Revision: q.Revision, FilledAt: at}
}

func (f *Facts) admitOrder(ctx context.Context, s orders.Scope, o orderPlan) (int64, int64, time.Time, error) {
	a := o.a
	trade, err := changed(f.q.ClaimCustomerTrade(ctx, db.ClaimCustomerTradeParams{EntityID: s.Entity, InstitutionID: s.Institution, ClientOrderID: o.clientID,
		QuoteID: o.quote.ID, Pair: a.Plan.Pair, Side: a.Side, Qty: a.Quantity.String(), PriceText: a.Price.String()}))
	if err != nil {
		return 0, 0, time.Time{}, err
	}
	b, row, err := f.admit(ctx, Admission{Entity: s.Entity, Institution: s.Institution, Actor: s.Actor, ClientOrderID: o.clientID, ExpiresAt: o.quote.ExpiresAt, Demand: o.gate.Demand(a)}, &o.gate)
	if err != nil {
		return 0, 0, time.Time{}, orderError(err)
	}
	if b.Replay {
		return 0, 0, time.Time{}, ErrConflict
	}
	at := time.UnixMicro(row.FilledUs).UTC()
	if at.Before(o.gate.At) {
		return 0, 0, time.Time{}, orders.ErrUnavailable
	}
	// Admit can cross the half-open session boundary while waiting for a
	// lock. Use the same product revision and the primary's booking clock.
	if _, err = o.gate.product.Resolve(at, o.gate.stable); err != nil {
		return 0, 0, time.Time{}, orderError(err)
	}
	g := o.gate.Gate
	g.At = at
	if err = g.Check(a); err != nil {
		return 0, 0, time.Time{}, err
	}
	_, err = f.q.ConsumeQuote(ctx, db.ConsumeQuoteParams{QuoteID: o.quote.ID, Expected: o.quote.Revision, NextUsed: o.next.Used.String(), CloseIt: o.next.Closed})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, time.Time{}, orders.ErrExpired
	}
	return trade.ID, row.HoldID, at, err
}

func (f *Facts) postOrderRisk(ctx context.Context, o orderPlan, id int64, at time.Time) (int64, error) {
	g := o.gate
	var windows []risk.Window
	for _, l := range o.a.Legs {
		c := g.controls[l.Instrument]
		if !c.Valid(risk.Key{Entity: g.Plan.Entity, Instrument: l.Instrument}, at) {
			return 0, orders.ErrUnavailable
		}
		if c.Window.Revision > 0 {
			windows = append(windows, c.Window)
		}
	}
	event, err := f.applyRisk(ctx, strconv.FormatInt(id, 10), o.a, at, windows, &g)
	if err != nil {
		return 0, err
	}
	if event.Replay {
		return 0, ErrConflict
	}
	// Every leg has already been booked. Re-evaluation now sees the final
	// portfolio including both sides of an FX allocation.
	for _, l := range o.a.Legs {
		in := g.Controls[l.Instrument]
		// tradingGate already holds the book and instrument locks. Re-read
		// the stored revision and deadlines exactly once after all legs.
		in.Position, err = f.readPosition(ctx, in.Position.Key, true)
		if err != nil {
			return 0, err
		}
		in.At = at
		if _, err = f.evaluateLocked(ctx, in, in.Position, g.marks, nil); err != nil {
			return 0, err
		}
	}
	return event.ID, nil
}

func (f *Facts) bookOrder(ctx context.Context, s orders.Scope, o orderPlan) (orders.Receipt, error) {
	trade, hold, at, err := f.admitOrder(ctx, s, o)
	if err != nil {
		return orders.Receipt{}, err
	}
	event, err := f.postOrderRisk(ctx, o, trade, at)
	if err != nil {
		return orders.Receipt{}, err
	}
	journal, err := f.Post(ctx, o.journal(s, trade))
	if err != nil {
		return orders.Receipt{}, err
	}
	if journal.Replay {
		return orders.Receipt{}, ErrConflict
	}
	base, _, _ := strings.Cut(o.a.Plan.Pair, "/")
	delta := o.a.Quantity
	if o.a.Side == pricing.Buy {
		delta = delta.Neg()
	}
	// G0 linkage is retained for compatibility. Only actual risk_legs are
	// actionable; the bridge itself is never an external order.
	err = f.q.PositionAndTask(ctx, db.PositionAndTaskParams{EntityID: s.Entity, Asset: base, TradeID: trade, DeltaText: delta.String(), HoldID: hold, JournalID: journal.ID})
	if err != nil {
		return orders.Receipt{}, err
	}
	client := o.gate.Policy.ClientAccount
	_, err = f.OpenObligation(ctx, Obligation{Entity: s.Entity, Institution: s.Institution, Actor: s.Actor, ClientOrderID: o.clientID,
		Receivable: o.a.Receivable, Payable: o.a.Payable, ReceivableAccount: client, PayableAccount: client, JournalID: journal.ID, DueAt: at.Add(o.gate.Policy.SettleWithin)})
	if err != nil {
		return orders.Receipt{}, err
	}
	control, err := f.ExecutionState(ctx, s.Entity)
	if err != nil {
		return orders.Receipt{}, err
	}
	if control.Halted || control.Revision != o.gate.controlRevision {
		return orders.Receipt{}, orders.ErrUnavailable
	}
	r := o.receipt(trade, event, at)
	data, _ := json.Marshal(r)
	n, err := f.q.WriteReceipt(ctx, db.WriteReceiptParams{IntentID: o.intent, EntityID: s.Entity, InstitutionID: s.Institution, SubjectID: s.Subject,
		QuoteID: r.QuoteID, TradeID: trade, FillID: event, FilledUs: at.UnixMicro(), Revision: r.Revision, Pair: r.Pair, Receipt: data,
		Actor: s.Actor, Channel: s.Channel, AuthRevision: s.AuthorizationRevision, Reference: r.OrderID})
	// The final INSERT consumes only the saved receipt's RETURNING row.
	// Suppressing either insert must abort the entire transaction.
	_, err = appended(0, n, err)
	if err != nil {
		return orders.Receipt{}, err
	}
	return r, nil
}
