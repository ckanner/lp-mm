package postgres

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// CustomerTrade is one already-authorized spot leg. The caller supplies the
// independently valued credit usage. No price, FX or credit policy lives here.
type CustomerTrade struct {
	Entity, Institution, ClientOrderID, QuoteID, Pair, Actor string
	TradingAccount, ClientAccount, CapacityCurrency          string
	Side                                                     venue.Side
	Quantity, Price, CreditUsage                             amount.Decimal
}

// VenuePlan is the single-leg G0 reservation, before any attempt to send.
// It deliberately does not model shared collateral across different assets.
type VenuePlan struct {
	Entity, TradingAccount, InventoryAccount string
	TaskID                                   int64
	Order                                    venue.Order
}

// VenueReport binds cumulative order evidence to the individual trades.
// A missing reply is never a report. Leave the entire unknown quantity held.
type VenueReport struct {
	Entity, Actor, TradingAccount, InventoryAccount string
	Evidence                                        venue.Evidence
	Fills                                           []venue.Fill
}

func validCash(code string, value amount.Decimal) bool {
	if !currency.MatchString(code) || !validAmount(value.String()) {
		return false
	}
	if scale, err := amount.FiatScale(code); err == nil {
		_, err = value.Fixed(scale)
		return err == nil
	}
	return true
}

func validLeg(pair string, side venue.Side, qty, price amount.Decimal) bool {
	base, quote, _ := strings.Cut(pair, "/")
	return (side == venue.Buy || side == venue.Sell) && base != quote &&
		validCash(base, qty) && currency.MatchString(quote) && validAmount(price.String())
}

func validOrder(entity string, o venue.Order) bool {
	key := o.Key
	_, quote, _ := strings.Cut(key.Pair, "/")
	cash, err := o.Quantity.Mul(o.Limit)
	return validKeys(entity, key.ClientID, key.Account) && identifier.MatchString(key.Venue) &&
		validLeg(key.Pair, o.Side, o.Quantity, o.Limit) && err == nil && validCash(quote, cash)
}

func validAccounts(a, b string) bool {
	return a != b && identifier.MatchString(a) && identifier.MatchString(b)
}

// RecordCustomerTrade atomically records the identity, usage, posting,
// position movement and recalculation task. On Replay only the original ID
// is authoritative. A failed transaction consumes no client order ID.
func (f *Facts) RecordCustomerTrade(ctx context.Context, t CustomerTrade) (Result, error) {
	return f.record(func() (Result, error) {
		if !validKeys(t.Entity, t.ClientOrderID, t.Actor) || !identifier.MatchString(t.Institution) ||
			!identifier.MatchString(t.QuoteID) || !validAccounts(t.TradingAccount, t.ClientAccount) ||
			!validLeg(t.Pair, t.Side, t.Quantity, t.Price) || !validCash(t.CapacityCurrency, t.CreditUsage) {
			return Result{}, ErrInvalid
		}
		id, err := f.q.ClaimCustomerTrade(ctx, db.ClaimCustomerTradeParams{
			EntityID: t.Entity, InstitutionID: t.Institution, ClientOrderID: t.ClientOrderID, QuoteID: t.QuoteID,
			Pair: t.Pair, Side: string(t.Side), Qty: t.Quantity.String(), PriceText: t.Price.String(),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return replay(f.q.ExistingCustomerTrade(ctx, db.ExistingCustomerTradeParams{
				EntityID: t.Entity, InstitutionID: t.Institution, ClientOrderID: t.ClientOrderID,
			}))
		}
		if err != nil {
			return Result{}, err
		}
		ref := "customer:" + strconv.FormatInt(id, 10)
		h, err := f.Reserve(ctx, Hold{Entity: t.Entity, Institution: t.Institution, Reference: ref,
			Currency: t.CapacityCurrency, Amount: t.CreditUsage.String(), Actor: t.Actor})
		if err != nil {
			return Result{}, err
		}
		if h.Replay {
			return Result{}, ErrConflict
		}
		j := Journal{Entity: t.Entity, Kind: "CUSTOMER_FILL", Reference: ref, Purpose: "spot", Actor: t.Actor}
		position := db.PositionAndTaskParams{EntityID: t.Entity, TradeID: id, HoldID: h.ID}
		return Result{ID: id}, f.postSpot(ctx, position, j, t.Pair, t.TradingAccount, t.ClientAccount, t.Side == venue.Buy, t.Quantity, t.Price)
	})
}

// The desk sells to a buying client and buys from a selling venue. Positions
// are desk-signed. A debit increases the balance of the corresponding account.
func (f *Facts) postSpot(ctx context.Context, p db.PositionAndTaskParams, j Journal, pair, desk, other string, deskSells bool, qty, price amount.Decimal, feeLines ...Entry) error {
	base, quote, _ := strings.Cut(pair, "/")
	cash, err := qty.Mul(price)
	if err != nil || !validCash(quote, cash) {
		return ErrInvalid // No implicit rounding of a payable amount.
	}
	debit, credit := desk, other
	delta := qty.Neg()
	if !deskSells {
		debit, credit = other, desk
		delta = qty
	}
	j.Lines = []Entry{
		{debit, base, "D", qty.String()}, {credit, base, "C", qty.String()},
		{credit, quote, "D", cash.String()}, {debit, quote, "C", cash.String()},
	}
	j.Lines = append(j.Lines, feeLines...)
	posted, err := f.Post(ctx, j)
	if err != nil {
		return err
	}
	if posted.Replay {
		return ErrConflict
	}
	// Managed fills may carry a validated net base amount after a
	// fee from receipts. Gross notionals still drive the journal lines.
	if p.DeltaText == "" {
		p.DeltaText = delta.String()
	}
	p.Asset, p.JournalID = base, posted.ID
	return f.q.PositionAndTask(ctx, p)
}

func changed(id int64, err error) (Result, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return Result{}, ErrConflict
	}
	return Result{ID: id}, err
}

// QueueVenueOrder inserts PENDING_SEND once per task, bounded by the
// outstanding position. G0 serializes active orders by legal entity and asset.
func (f *Facts) QueueVenueOrder(ctx context.Context, plan VenuePlan) (Result, error) {
	return f.record(func() (Result, error) {
		o := plan.Order
		if !validOrder(plan.Entity, o) || plan.TaskID <= 0 || !validAccounts(plan.TradingAccount, plan.InventoryAccount) {
			return Result{}, ErrInvalid
		}
		key := o.Key
		base, _, _ := strings.Cut(key.Pair, "/")
		return changed(f.q.QueueVenueOrder(ctx, db.QueueVenueOrderParams{
			Venue: key.Venue, VenueAccount: key.Account, ClientOrderID: key.ClientID, Pair: key.Pair,
			Side: string(o.Side), Qty: o.Quantity.String(), PriceText: o.Limit.String(),
			TradingAccount: plan.TradingAccount, InventoryAccount: plan.InventoryAccount,
			EntityID: plan.Entity, TaskID: plan.TaskID, Asset: base,
		}))
	})
}

// ClaimVenueSend grants one attempt on the exact saved payload only after
// WithinFacts returns nil. Never send on an uncertain commit or after restart.
func (f *Facts) ClaimVenueSend(ctx context.Context, entity string, o venue.Order) (Result, error) {
	return f.record(func() (Result, error) {
		if !validOrder(entity, o) {
			return Result{}, ErrInvalid
		}
		key := o.Key
		return changed(f.q.ClaimVenueSend(ctx, db.ClaimVenueSendParams{
			EntityID: entity, Venue: key.Venue, VenueAccount: key.Account, ClientOrderID: key.ClientID, Pair: key.Pair,
			Side: string(o.Side), Qty: o.Quantity.String(), PriceText: o.Limit.String(),
		}))
	})
}

// ConfirmVenueOrder serializes reports on the local order. The cumulative
// quantity must equal all committed and newly appended fills, even on replay.
func (f *Facts) ConfirmVenueOrder(ctx context.Context, r VenueReport) (Result, error) {
	return f.record(func() (Result, error) {
		e := r.Evidence
		o := e.Order
		key := o.Key
		if !validOrder(r.Entity, o) || !validAccounts(r.TradingAccount, r.InventoryAccount) ||
			!identifier.MatchString(r.Actor) || !identifier.MatchString(e.OrderID) ||
			(e.State != venue.Partial && !e.State.Terminal()) || e.At.IsZero() ||
			(e.Filled.Sign() != 0 && !validAmount(e.Filled.String())) || e.Filled.Cmp(o.Quantity) > 0 {
			return Result{}, ErrInvalid
		}
		order, err := changed(f.q.LockVenueOrder(ctx, db.LockVenueOrderParams{
			EntityID: r.Entity, Venue: key.Venue, VenueAccount: key.Account, ClientOrderID: key.ClientID, Pair: key.Pair,
			Side: string(o.Side), Qty: o.Quantity.String(), PriceText: o.Limit.String(), ExternalID: e.OrderID,
			TradingAccount: r.TradingAccount, InventoryAccount: r.InventoryAccount,
		}))
		if err != nil {
			return Result{}, err
		}
		for _, fill := range r.Fills {
			if err := f.appendFill(ctx, r, order.ID, fill); err != nil {
				return Result{}, err
			}
		}
		change := db.ConfirmVenueOrderParams{
			EntityID: r.Entity, OrderID: order.ID, NextState: string(e.State), Total: e.Filled.String(), ExternalID: e.OrderID,
		}
		_, err = f.q.ConfirmVenueOrder(ctx, change)
		if errors.Is(err, pgx.ErrNoRows) {
			return replay(f.q.MatchVenueOrder(ctx, db.MatchVenueOrderParams{
				EntityID: r.Entity, OrderID: order.ID, NextState: change.NextState, Total: change.Total, ExternalID: e.OrderID,
			}))
		}
		if err == nil && (e.State == venue.Canceled || e.State == venue.Rejected) {
			base, _, _ := strings.Cut(key.Pair, "/")
			err = f.q.RecomputeResidual(ctx, db.RecomputeResidualParams{EntityID: r.Entity, OrderID: order.ID, Asset: base})
		}
		return order, err
	})
}

// G0 only admits the zero-fee fixture. Reject evidence that would require
// additional fee entries or timestamp precision beyond PostgreSQL microseconds.
func (f *Facts) appendFill(ctx context.Context, r VenueReport, id int64, fill venue.Fill) error {
	o := r.Evidence.Order
	if fill.Key != o.Key || fill.OrderID != r.Evidence.OrderID || !identifier.MatchString(fill.TradeID) ||
		fill.At.IsZero() || fill.At.Nanosecond()%1000 != 0 || fill.Fee.Sign() != 0 ||
		!validLeg(o.Key.Pair, o.Side, fill.Quantity, fill.Price) ||
		(o.Side == venue.Buy && fill.Price.Cmp(o.Limit) > 0) || (o.Side == venue.Sell && fill.Price.Cmp(o.Limit) < 0) {
		return ErrInvalid
	}
	a := db.ClaimVenueFillParams{EntityID: r.Entity, OrderID: id, TradeID: fill.TradeID, Qty: fill.Quantity.String(),
		PriceText: fill.Price.String(), ExecutedAt: pgtype.Timestamptz{Time: fill.At, Valid: true}}
	fillID, err := f.q.ClaimVenueFill(ctx, a)
	if errors.Is(err, pgx.ErrNoRows) {
		_, err = replay(f.q.MatchVenueFill(ctx, db.MatchVenueFillParams{
			EntityID: r.Entity, OrderID: id, TradeID: a.TradeID, Qty: a.Qty, PriceText: a.PriceText, ExecutedAt: a.ExecutedAt,
		}))
		return err
	}
	if err != nil {
		return err
	}
	j := Journal{Entity: r.Entity, Kind: "VENUE_FILL", Reference: "venue:" + strconv.FormatInt(fillID, 10), Purpose: "spot", Actor: r.Actor}
	position := db.PositionAndTaskParams{EntityID: r.Entity, FillID: fillID}
	return f.postSpot(ctx, position, j, o.Key.Pair, r.TradingAccount, r.InventoryAccount, o.Side == venue.Sell, fill.Quantity, fill.Price)
}
