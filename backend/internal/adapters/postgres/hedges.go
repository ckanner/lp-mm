package postgres

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
	"github.com/jackc/pgx/v5"
)

// Stock carries externally observed free funds only. Frozen funds and
// expected incoming transfers are never part of the spendable figure.
type Stock struct {
	Entity, Venue, Account, LedgerKey, Asset string
	Available                                amount.Decimal
	Observed, Expires                        time.Time
}

func (s Stock) valid(expected int64) bool {
	_, err := amount.Parse(s.Available.String(), amount.MaxScale)
	return validKeys(s.Entity, s.Venue, s.Account) && validRevision(expected, s.LedgerKey) &&
		currency.MatchString(s.Asset) && err == nil && s.Observed.UnixMicro() > 0 && s.Expires.After(s.Observed) &&
		s.Observed.Nanosecond()%1000 == 0 && s.Expires.Nanosecond()%1000 == 0
}

func (f *Facts) ObserveStock(ctx context.Context, s Stock, expected int64) (Result, error) {
	return f.record(func() (Result, error) {
		if !s.valid(expected) {
			return Result{}, ErrInvalid
		}
		return changed(f.q.StockObservation(ctx, db.StockObservationParams{Entity: s.Entity, Venue: s.Venue, Account: s.Account,
			LedgerKey: s.LedgerKey, Asset: s.Asset, Expected: expected, Free: s.Available.String(), Observed: s.Observed.UnixMicro(), Expires: s.Expires.UnixMicro()}))
	})
}

// ConfirmStockPair resolves a lost commit acknowledgement at one primary cut.
// True confirms the exact next CAS, false with nil means the original CAS can
// still be attempted. Neither result makes the observed funds spendable.
func (s *Store) ConfirmStockPair(ctx context.Context, pair [2]Stock, expected int64) (bool, error) {
	a, b := pair[0], pair[1]
	if !a.valid(expected) || !b.valid(expected) || a.Entity != b.Entity || a.Venue != b.Venue ||
		a.Account != b.Account || a.LedgerKey != b.LedgerKey || a.Asset == b.Asset ||
		!a.Observed.Equal(b.Observed) || !a.Expires.Equal(b.Expires) {
		return false, ErrInvalid
	}
	applied := false
	err := s.WithinFacts(ctx, func(f *Facts) error {
		rows, err := f.q.ReadStockPair(ctx, db.ReadStockPairParams{Entity: a.Entity, Venue: a.Venue, Account: a.Account, FirstAsset: a.Asset, SecondAsset: b.Asset})
		if err != nil || (expected == 0 && len(rows) == 0) {
			return err
		}
		if len(rows) != len(pair) || rows[0].Revision != rows[1].Revision ||
			rows[0].ObservedUs != rows[1].ObservedUs || rows[0].ExpiresUs != rows[1].ExpiresUs {
			return ErrConflict
		}
		applied = rows[0].Revision == expected+1
		for i, r := range rows {
			x := pair[i]
			if r.EntityID != x.Entity || r.Venue != x.Venue || r.VenueAccount != x.Account || r.LedgerKey != x.LedgerKey || r.Asset != x.Asset || r.RefreshRequired {
				return ErrConflict
			}
			if applied {
				if r.ObservedAmount != x.Available.String() || r.ObservedUs != x.Observed.UnixMicro() || r.ExpiresUs != x.Expires.UnixMicro() || r.ChangedUs != r.ObservedUs {
					return ErrConflict
				}
			} else if r.Revision != expected || r.ChangedUs >= x.Observed.UnixMicro() {
				// An intervening debit may have changed the prior free amount.
				// Only a later fresh observation may replace that older cut.
				return ErrConflict
			}
		}
		return nil
	})
	return applied && err == nil, err
}

// PendingHedges must follow LockPosition in the same transaction. A reserved
// plan and its later submitted order are two stages of one pending quantity.
func (f *Facts) PendingHedges(ctx context.Context, k risk.Key) (risk.Pending, error) {
	var pending risk.Pending
	_, err := f.record(func() (Result, error) {
		var err error
		pending, err = f.pendingHedges(ctx, k, 0)
		return Result{}, err
	})
	return pending, err
}
func (f *Facts) pendingHedges(ctx context.Context, k risk.Key, excluding int64) (risk.Pending, error) {
	if !k.Valid() {
		return risk.Pending{}, ErrInvalid
	}
	row, err := f.q.PendingHedges(ctx, db.PendingHedgesParams{Entity: k.Entity, Instrument: k.Instrument, Excluding: excluding})
	if err != nil {
		return risk.Pending{}, err
	}
	buy, e1 := amount.Parse(row.Buys, amount.MaxScale)
	sell, e2 := amount.Parse(row.Sells, amount.MaxScale)
	if e1 != nil || e2 != nil {
		return risk.Pending{}, ErrInvalid
	}
	return risk.Pending{Buy: buy, Sell: sell}, nil
}

// HedgeRequest is a trusted server-side policy snapshot. At, Position,
// OtherUSD, and Pending are always read from the primary after locking.
type HedgeRequest struct {
	Intent hedge.Intent
	Risk   risk.Input
	Marks  map[string]risk.Mark
	Routes []hedge.Route
	// PricedUntil ends the USDT/USD range behind Risk and Marks. From then on
	// the request has no price at all.
	PricedUntil time.Time
}
type HedgeResult struct {
	// Only fresh reservations expose the exact immutable order for venue preflight.
	Order venue.Order
	Result
	Decision risk.Decision
	Reason   string
}

func assetOrder(pair string) [2]string {
	a, b, _ := strings.Cut(pair, "/")
	return [2]string{min(a, b), max(a, b)}
}

func (f *Facts) lockHedgeRoutes(ctx context.Context, k risk.Key, routes []hedge.Route) ([]hedge.Route, error) {
	ordered := slices.Clone(routes)
	slices.SortFunc(ordered, func(a, b hedge.Route) int {
		if a.Venue != b.Venue {
			return strings.Compare(a.Venue, b.Venue)
		}
		return strings.Compare(a.Account, b.Account)
	})
	var live []hedge.Route
nextRoute:
	for j, r := range ordered {
		if !r.Valid(k) || j > 0 && ordered[j-1].Venue == r.Venue && ordered[j-1].Account == r.Account {
			return nil, ErrInvalid
		}
		_, err := f.q.LockHedgeSource(ctx, db.LockHedgeSourceParams{Venue: r.Venue, Pair: k.Instrument, Generation: r.Session})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, asset := range assetOrder(k.Instrument) {
			_, err = f.q.LockHedgeStock(ctx, db.LockHedgeStockParams{EntityID: k.Entity, Venue: r.Venue, VenueAccount: r.Account, Asset: asset, Trading: r.Trading, Expense: r.Expense})
			if errors.Is(err, pgx.ErrNoRows) {
				continue nextRoute
			}
			if err != nil {
				return nil, err
			}
		}
		live = append(live, r)
	}
	return live, nil
}

func (f *Facts) offers(ctx context.Context, k risk.Key, routes []hedge.Route, at int64, excluding int64) ([]hedge.Offer, error) {
	var offers []hedge.Offer
nextRoute:
	for _, r := range routes {
		b, err := f.loadBook(ctx, market.Source{Venue: r.Venue, Pair: k.Instrument}, r.Session)
		if errors.Is(err, market.ErrStale) || errors.Is(err, market.ErrUnavailable) {
			continue
		}
		if err != nil {
			return nil, err
		}
		x := hedge.Offer{Route: r, Book: b}
		for _, asset := range assetOrder(k.Instrument) {
			value, err := f.q.HedgeFreeStock(ctx, db.HedgeFreeStockParams{Entity: k.Entity, Venue: r.Venue, Account: r.Account,
				Asset: asset, AtUs: at, Excluding: excluding, LedgerKey: r.Inventory})
			if errors.Is(err, pgx.ErrNoRows) {
				continue nextRoute
			}
			if err != nil {
				return nil, err
			}
			free, err := amount.Parse(value.Free, amount.MaxScale)
			if err != nil {
				continue nextRoute
			}
			if x.StockUntil.IsZero() || value.ExpiresUs < x.StockUntil.UnixMicro() {
				x.StockUntil = time.UnixMicro(value.ExpiresUs).UTC()
			}
			x.Balances = append(x.Balances, venue.Balance{Asset: asset, Available: free})
		}
		offers = append(offers, x)
	}
	return offers, nil
}

func (f *Facts) hedgeInputs(ctx context.Context, r *HedgeRequest, p risk.Position, excluding int64, check func(risk.Decision, []hedge.Offer) bool) (risk.Decision, error) {
	var zero risk.Decision
	pending, err := f.pendingHedges(ctx, p.Key, excluding)
	if err != nil {
		return zero, err
	}
	routes, err := f.lockHedgeRoutes(ctx, p.Key, r.Routes)
	if err != nil {
		return zero, err
	}
	us, err := f.q.HedgeClock(ctx)
	if err != nil {
		return zero, err
	}
	if !time.UnixMicro(us).Before(r.PricedUntil) {
		return zero, risk.ErrUnpriced
	}
	offers, err := f.offers(ctx, p.Key, routes, us, excluding)
	if err != nil {
		return zero, err
	}
	offers, err = guardOffers(f.profile, r, offers, us)
	if err != nil {
		return zero, err
	}
	in := r.Risk
	in.Position, in.Pending, in.At = p, pending, time.UnixMicro(us).UTC()
	in.VenueAvailable = in.VenueAvailable && len(offers) > 0
	return f.evaluateRisk(ctx, in, r.Marks, func(d risk.Decision) bool { return check(d, offers) })
}

func (f *Facts) saveHedge(ctx context.Context, p hedge.Plan, action int64) (Result, error) {
	o := p.Order
	row, err := changed(f.q.SaveHedgePlan(ctx, db.SaveHedgePlanParams{
		Entity: p.Entity, Instrument: p.Instrument, ActionID: action, TriggerRef: p.Trigger, RouteRevision: p.RouteRevision,
		Venue: o.Key.Venue, Account: o.Key.Account, ClientID: o.Key.ClientID, Side: string(o.Side), Qty: o.Quantity.String(), Price: o.Limit.String(),
		Rate: p.FeeRate.String(), Fee: p.FeeCap.String(), Trading: p.Trading, Inventory: p.Inventory, Expense: p.Expense,
		Mode: string(p.Mode), FeeBasis: string(p.FeeBasis), Generation: p.Session, Seq: p.Version, PolicyRevision: p.PolicyRevision}))
	if err != nil {
		return Result{}, err
	}
	for _, c := range p.Charges(o.Quantity, p.FeeCap) {
		_, err = f.q.ReserveHedgeStock(ctx, db.ReserveHedgeStockParams{Entity: p.Entity, PlanID: row.ID, Venue: o.Key.Venue,
			Account: o.Key.Account, Asset: c.Asset, LedgerKey: p.Inventory, Required: c.Amount.String()})
		if err != nil {
			return Result{}, err
		}
	}
	return row, nil
}

// ReserveHedge never transmits. A blocked policy result persists the risk
// action but creates no plan and consumes no trigger ID.
func (f *Facts) ReserveHedge(ctx context.Context, r HedgeRequest) (HedgeResult, error) {
	var out HedgeResult
	row, err := f.record(func() (Result, error) {
		i := r.Intent
		if !i.Valid() {
			return Result{}, ErrInvalid
		}
		p, err := f.lockPosition(ctx, i.Key, true)
		if err != nil {
			return Result{}, err
		}
		id, err := f.q.ExistingHedge(ctx, db.ExistingHedgeParams{EntityID: i.Entity, Instrument: i.Instrument, TriggerRef: i.Trigger})
		if !errors.Is(err, pgx.ErrNoRows) {
			return replay(id, err)
		}
		var plan hedge.Plan
		d, err := f.hedgeInputs(ctx, &r, p, 0, func(d risk.Decision, offers []hedge.Offer) bool {
			candidate, err := hedge.Pick(i, d, r.Risk.Config.Minimum, offers)
			plan = candidate
			return err == nil
		})
		if err != nil {
			return Result{}, err
		}
		out.Decision, out.Reason = d, d.Reason
		if d.Reason == "NO_EXECUTABLE_ROUTE" {
			return Result{}, f.q.SaveHedgeBlock(ctx, db.SaveHedgeBlockParams{ActionID: d.ControlID, EntityID: i.Entity, Instrument: i.Instrument, TriggerRef: i.Trigger, Reason: out.Reason})
		}
		if d.Sendable.Sign() == 0 {
			return Result{}, nil
		}
		out.Order = plan.Order
		return f.saveHedge(ctx, plan, d.ControlID)
	})
	if err != nil {
		return HedgeResult{}, err
	}
	out.Result = row
	return out, nil
}
