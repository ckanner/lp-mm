package postgres

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Receipt digests identify conflicting normalized evidence without writing
// arbitrary venue text, credentials or an unverified payload to the audit.
func hedgeProof(r hedge.Report) []byte {
	h := sha256.New()
	e := r.Evidence
	fields := []string{e.Order.Key.Venue, e.Order.Key.Account, e.Order.Key.Pair, e.Order.Key.ClientID, string(e.Order.Side),
		e.Order.Quantity.String(), e.Order.Limit.String(), e.OrderID, string(e.State), e.Filled.String(), e.Reason}
	_, _ = fmt.Fprintf(h, "%q/%d", fields, e.At.UnixNano())
	for _, f := range r.Fills {
		fields = []string{f.Key.Venue, f.Key.Account, f.Key.Pair, f.Key.ClientID, f.OrderID, f.TradeID,
			f.Quantity.String(), f.Price.String(), f.Fee.String(), f.FeeAsset}
		_, _ = fmt.Fprintf(h, "/%q/%d", fields, f.At.UnixNano())
	}
	return h.Sum(nil)
}

func (f *Facts) orderHistory(ctx context.Context, p hedge.Plan, id int64) (int64, hedge.Prior, error) {
	var prev hedge.Prior
	row, err := f.q.LockDispatch(ctx, db.LockDispatchParams{EntityID: p.Entity, Plan: id})
	if err != nil {
		return 0, prev, err
	}
	announced, e1 := amount.Parse(row.Announced, amount.MaxScale)
	booked, e2 := amount.Parse(row.Booked, amount.MaxScale)
	if e1 != nil || e2 != nil || booked.Cmp(announced) > 0 {
		return 0, prev, ErrInvalid
	}
	prev.Progress = hedge.Progress{Version: row.Version, Remote: row.Remote, Sequence: row.Seq, Announced: announced, Terminal: venue.State(row.Terminal), Review: row.Review}
	prev.State, prev.Filled = venue.State(row.Applied), booked
	trades, err := f.q.BookedTrades(ctx, db.BookedTradesParams{EntityID: p.Entity, OrderID: row.OrderID})
	if err != nil {
		return 0, prev, err
	}
	for _, t := range trades {
		q, e1 := amount.ParsePositive(t.Qty, amount.MaxScale)
		price, e2 := amount.ParsePositive(t.Price, amount.MaxScale)
		fee, e3 := amount.Parse(t.Fee, amount.MaxScale)
		if e1 != nil || e2 != nil || e3 != nil {
			return 0, prev, ErrInvalid
		}
		prev.Fills = append(prev.Fills, venue.Fill{Key: p.Order.Key, OrderID: row.Remote, TradeID: t.TradeID, Quantity: q, Price: price, Fee: fee, FeeAsset: t.Asset, At: t.ExecutedAt.Time.UTC()})
	}
	return row.OrderID, prev, nil
}

// Apply the risk leg, inventory-side journal, optional fee and original
// position/task audit to the same stable external fill. No implicit rounding.
func (f *Facts) bookHedgeFill(ctx context.Context, p hedge.Plan, order int64, actor string, x venue.Fill) error {
	return f.bookVenueFill(ctx, p, order, actor, "spot", x)
}

func (f *Facts) bookVenueFill(ctx context.Context, p hedge.Plan, order int64, actor, purpose string, x venue.Fill) error {
	added, err := changed(f.q.ClaimVenueFill(ctx, db.ClaimVenueFillParams{EntityID: p.Entity, OrderID: order, TradeID: x.TradeID,
		Qty: x.Quantity.String(), PriceText: x.Price.String(), ExecutedAt: pgtype.Timestamptz{Time: x.At, Valid: true}}))
	if err != nil {
		return err
	}
	signed := x.Quantity
	if p.Order.Side == venue.Sell {
		signed = signed.Neg()
	}
	movement := risk.Fill{Key: p.Key, ID: added.ID, At: x.At, Quantity: signed, Price: x.Price, Fee: x.Fee, FeeCurrency: x.FeeAsset}
	event, err := f.ApplyExecution(ctx, movement)
	if err != nil {
		return err
	}
	if event.Replay {
		return ErrConflict
	}
	if err = f.q.PostHedgeCost(ctx, db.PostHedgeCostParams{EntityID: p.Entity, FillID: added.ID, RiskEventID: event.ID, FeeText: x.Fee.String(), Asset: x.FeeAsset}); err != nil {
		return err
	}
	var fees []Entry
	if x.Fee.Sign() > 0 {
		fees = []Entry{{p.Expense, x.FeeAsset, "D", x.Fee.String()}, {p.Inventory, x.FeeAsset, "C", x.Fee.String()}}
	}
	j := Journal{Entity: p.Entity, Kind: "VENUE_FILL", Reference: "venue:" + strconv.FormatInt(added.ID, 10), Purpose: purpose, Actor: actor}
	row := db.PositionAndTaskParams{EntityID: p.Entity, FillID: added.ID, DeltaText: movement.NetBase().String()}
	return f.postSpot(ctx, row, j, p.Instrument, p.Trading, p.Inventory, p.Order.Side == venue.Sell, x.Quantity, x.Price, fees...)
}

func (f *Facts) applyHedge(ctx context.Context, p hedge.Plan, planID, orderID int64, actor string, prior venue.State, a hedge.Assessment) error {
	for _, fill := range a.Fresh {
		if err := f.bookHedgeFill(ctx, p, orderID, actor, fill); err != nil {
			return err
		}
	}
	_, err := changed(f.q.ConfirmVenueOrder(ctx, db.ConfirmVenueOrderParams{EntityID: p.Entity, OrderID: orderID,
		NextState: string(a.State), Total: a.Filled.String(), ExternalID: a.Remote}))
	if err != nil {
		return err
	}
	for _, u := range a.Usage {
		_, err = changed(f.q.DebitHedgeStock(ctx, db.DebitHedgeStockParams{Entity: p.Entity, Plan: planID, Asset: u.Asset, Held: u.Held.String(), Spent: u.Spent.String()}))
		if err != nil {
			return err
		}
	}
	// An order leaves its rest once. Fills added later stop business again, and
	// the confirmation that follows wakes the position.
	if !prior.Terminal() && (a.State == venue.Canceled || a.State == venue.Rejected) {
		base, _, _ := strings.Cut(p.Instrument, "/")
		if err = f.q.RecomputeResidual(ctx, db.RecomputeResidualParams{EntityID: p.Entity, Asset: base, OrderID: orderID}); err != nil {
			return err
		}
		_, err = f.q.WakeHedgePosition(ctx, db.WakeHedgePositionParams{EntityID: p.Entity, Instrument: p.Instrument})
	}
	return err
}

func (f *Facts) assessHedge(ctx context.Context, p hedge.Plan, order int64, prior hedge.Prior, r hedge.Report) (hedge.Assessment, error) {
	a := hedge.Assess(p, prior, r)
	if len(a.Fresh) == 0 {
		return a, nil
	}
	ids := make([]string, len(a.Fresh))
	for j, x := range a.Fresh {
		ids[j] = x.TradeID
	}
	conflict, err := f.q.OtherTradeOwner(ctx, db.OtherTradeOwnerParams{EntityID: p.Entity, Venue: p.Order.Key.Venue,
		VenueAccount: p.Order.Key.Account, Pair: p.Instrument, OrderID: order, Trades: ids})
	if err != nil {
		return hedge.Assessment{}, err
	}
	if conflict {
		// Whoever owns the trade, the venue did name this total for the order.
		prior.Announced, prior.Review = a.Announced, true
		a = hedge.Assessment{Progress: prior.Progress, Outcome: hedge.Alert, Reason: "TRADE_OWNER", State: prior.State, Filled: prior.Filled}
	}
	return a, nil
}

// RecordHedgeReport serializes every origin on the same plan and order.
// VERIFY and ALERT are durable non-booking outcomes, not transaction errors.
// Manual reports are assembled by the verified proof workflow under the order lock.
func (s *Store) RecordHedgeReport(ctx context.Context, r hedge.Report) (hedge.Assessment, error) {
	var out hedge.Assessment
	if !r.Valid() || r.Channel == hedge.Manual {
		return out, ErrInvalid
	}
	err := s.WithinFacts(ctx, func(f *Facts) error {
		return f.saveHedgeReport(ctx, r, &out)
	})
	if err != nil {
		return hedge.Assessment{}, err
	}
	return out, nil
}

// Recovery completes the lease in the same transaction as this report.
func (f *Facts) saveHedgeReport(ctx context.Context, r hedge.Report, out *hedge.Assessment) error {
	id, p, err := f.lockHedge(ctx, r.Intent)
	if err != nil {
		return err
	}
	order, prior, err := f.orderHistory(ctx, p, id)
	if err != nil {
		return err
	}
	if r.Channel == hedge.Manual && r.ExpectedVersion != prior.Version {
		return ErrConflict
	}
	if _, err = f.lockPosition(ctx, p.Key, true); err != nil {
		return err
	}
	if err = f.lockHedgeInventory(ctx, p); err != nil {
		return err
	}
	a, err := f.assessHedge(ctx, p, order, prior, r)
	if err != nil {
		return err
	}
	if a.Outcome == hedge.Applied {
		if err = f.applyHedge(ctx, p, id, order, r.Actor, prior.State, a); err != nil {
			return err
		}
	}
	a.Version, err = f.q.RecordHedgeReport(ctx, db.RecordHedgeReportParams{EntityID: p.Entity, OrderID: order,
		Actor: r.Actor, EvidenceRef: r.Reference, Channel: string(r.Channel), InputSeq: r.Sequence, ProofHash: hedgeProof(r),
		Outcome: string(a.Outcome), Reason: a.Reason, TrustedSeq: a.Sequence, RemoteID: a.Remote, AnnouncedText: a.Announced.String(),
		Terminal: string(a.Terminal), Review: a.Review, AppliedState: string(a.State), BookedText: a.Filled.String()})
	*out = a
	return err
}
