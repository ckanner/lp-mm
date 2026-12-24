package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

func (f *Facts) PutTradingPolicy(ctx context.Context, k catalog.Key, subject string, p orders.Policy, expected int64, actor string) (Result, error) {
	return f.record(func() (Result, error) {
		if !validRevision(expected, actor) || !catalog.ValidSubject(subject) {
			return Result{}, ErrInvalid
		}
		if _, err := p.Rules(k, expected+1); err != nil {
			return Result{}, err
		}
		data, _ := json.Marshal(p)
		n, err := f.q.AddTradingPolicy(ctx, db.AddTradingPolicyParams{Entity: k.Entity, Owner: k.Institution, Subject: subject, Symbol: k.Pair, Expected: expected, Payload: data, Actor: actor})
		// The registry trigger may have waited behind a concurrent close.
		// Re-read on a fresh READ COMMITTED snapshot while its shared lock
		// is still held. Roll back the entire edit on a disabled cash path.
		if err == nil && n == 1 {
			_, err = f.q.TradingPolicy(ctx, db.TradingPolicyParams{EntityID: k.Entity, InstitutionID: k.Institution, SubjectID: subject, Pair: k.Pair})
			if errors.Is(err, pgx.ErrNoRows) {
				return Result{}, ErrConflict
			}
		}
		return appended(expected, n, err)
	})
}

type orderGate struct {
	orders.Gate
	product         catalog.Version
	controlRevision int64
	profile         string
	boardRevision   int64
	boardUntil      time.Time
	rules           pricing.Rules
	budget          BudgetSnapshot
	lockedBy        *Facts
	controls        map[string]orders.Control
	stable          catalog.Observation
	marks           map[string]risk.Mark
	observations    map[string]catalog.Observation
	authority       *board.Runtime
}

// The deepest tier has to stay inside the single limit at the price of this
// very moment. The caller has already refused a missing or expired price.
func (g orderGate) withinSingle() bool {
	price := g.stable.High
	if g.Plan.Spot != "" {
		price = g.controls[g.Plan.Spot].USDPerBase.Short
	}
	return g.authority == nil || g.authority.WithinSingle(g.Policy, g.Plan.Pair, price, g.Limits.Single, g.Limits.Currency)
}

func (f *Facts) policyFor(ctx context.Context, k catalog.Key, subject string) (orderGate, catalog.Version, error) {
	var g orderGate
	product := catalog.Version{Key: k}
	var err error
	g.profile, err = f.q.LockQuoteGuard(ctx, k.Entity)
	if err != nil {
		return g, product, err
	}
	row, err := f.q.TradingPolicy(ctx, db.TradingPolicyParams{
		EntityID: k.Entity, InstitutionID: k.Institution, SubjectID: subject, Pair: k.Pair,
		RequireClearing: g.profile != "",
	})
	if err != nil {
		return g, product, err
	}
	if json.Unmarshal(row.Definition, &g.Policy) != nil {
		return g, product, ErrInvalid
	}
	g.rules, err = g.Policy.Rules(k, row.Revision)
	if err != nil {
		return g, product, err
	}
	a, err := f.q.CurrentInstrument(ctx, db.CurrentInstrumentParams{Entity: k.Entity, Institution: k.Institution, Symbol: k.Pair})
	if err != nil {
		return g, product, err
	}
	product.Revision, product.FiatRevision, product.FiatEnabled = a.Revision, a.FiatRevision, a.FiatEnabled
	if json.Unmarshal(a.Definition, &product.Product) != nil {
		return g, product, ErrInvalid
	}
	return g, product, nil
}

type liveRoute struct {
	authority                    *board.Runtime
	source                       market.Source
	session                      int64
	spending, account, inventory string
	quote, expired               bool
}

func (f *Facts) lockBooks(ctx context.Context, s orders.Scope, g orderGate, side string) ([]liveRoute, error) {
	routes := slices.Clone(g.Policy.Routes)
	slices.SortFunc(routes, func(a, b orders.Route) int { return strings.Compare(a.Venue+"|"+a.Pair, b.Venue+"|"+b.Pair) })
	var active []liveRoute
	for _, r := range routes {
		source := market.Source{Venue: r.Venue, Pair: r.Pair}
		gen := s.Live[source]
		if r.Disabled || gen <= 0 || r.Pair != g.Plan.Spot && r.Pair != g.Plan.FX {
			continue
		}
		_, err := f.q.LockHedgeSource(ctx, db.LockHedgeSourceParams{Venue: r.Venue, Pair: r.Pair, Generation: gen})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		live := liveRoute{source: source, session: gen, quote: orders.SpendsQuote(g.Plan, side, r.Pair), account: r.Account, inventory: r.Inventory}
		if r.Pair == g.Plan.Spot {
			base, counter, _ := strings.Cut(r.Pair, "/")
			live.spending = base
			if live.quote {
				live.spending = counter
			}
			_, err = f.q.LockTradingStock(ctx, db.LockTradingStockParams{EntityID: s.Entity, Venue: r.Venue, VenueAccount: r.Account, Asset: live.spending, LedgerKey: r.Inventory})
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
		}
		active = append(active, live)
	}
	return active, nil
}
func (f *Facts) readBooks(ctx context.Context, s orders.Scope, routes []liveRoute, at time.Time) ([]market.Snapshot, error) {
	var books []market.Snapshot
	for i := range routes {
		r := &routes[i]
		r.expired = false
		b, err := f.loadBook(ctx, r.source, r.session)
		if errors.Is(err, market.ErrStale) || errors.Is(err, market.ErrUnavailable) {
			// A generation without a first frame also returns ErrStale.
			r.expired = errors.Is(err, market.ErrStale) && !b.ValidUntil.IsZero() && !at.Before(b.ValidUntil)
			continue
		}
		if err != nil {
			return nil, err
		}
		if r.authority != nil {
			src, ok := r.authority.Source(r.source.Venue, r.source.Pair, r.account, r.inventory)
			if !ok || !prepareQuoteBook(r.authority, src, &b, at.UnixMicro()) {
				r.expired = ok && !at.Before(b.ValidUntil)
				continue
			}
		}
		var available amount.Decimal
		var fundsUntil time.Time
		if r.spending != "" {
			free, err := f.q.HedgeFreeStock(ctx, db.HedgeFreeStockParams{Entity: s.Entity, Venue: r.source.Venue, Account: r.account, Asset: r.spending, LedgerKey: r.inventory, AtUs: at.UnixMicro()})
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return nil, err
			}
			available, _ = amount.Parse(free.Free, 18)
			fundsUntil = time.UnixMicro(free.ExpiresUs).UTC()
		} else {
			limit := s.BrokerLimits[r.source]
			if limit.At.IsZero() || limit.At.After(at) || !at.Before(limit.Until) {
				continue
			}
			available = limit.Base
			fundsUntil = limit.Until
			if r.quote {
				available = limit.Quote
			}
		}
		// A live market alone does not establish spendable depth. Carry
		// the earlier deadline into Gate.covered at the final decision.
		if fundsUntil.Before(b.ValidUntil) {
			b.ValidUntil = fundsUntil
		}
		if book, ok := orders.LimitBook(b, available, r.quote); ok {
			books = append(books, book)
		}
	}
	return books, nil
}

func (f *Facts) lockPositions(ctx context.Context, p catalog.Plan) (map[string]risk.Input, error) {
	controls := map[string]risk.Input{}
	keys := []string{p.Spot, p.FX}
	slices.Sort(keys)
	for _, pair := range keys {
		if pair == "" {
			continue
		}
		k := risk.Key{Entity: p.Entity, Instrument: pair}
		position, err := f.lockPosition(ctx, k, true)
		if err != nil {
			return nil, err
		}
		pending, err := f.PendingHedges(ctx, k)
		if err != nil {
			return nil, err
		}
		controls[pair] = risk.Input{Position: position, Pending: pending}
	}
	return controls, nil
}

// Report expiry only if every locked candidate for the missing leg has a
// confirmed expired frame. Mixed failures establish only lack of a route.
func missingRoute(symbol string, routes []liveRoute) error {
	code := quoteNoRoute
	for _, r := range routes {
		if r.source.Pair != symbol {
			continue
		}
		if !r.expired {
			return quoteRefusal{orders.ErrUnavailable, quoteNoRoute}
		}
		code = quoteBookStale
	}
	return quoteRefusal{orders.ErrUnavailable, code}
}

func (f *Facts) prepareControls(ctx context.Context, g *orderGate, routes []liveRoute) error {
	g.marks = map[string]risk.Mark{}
	for symbol, c := range g.controls {
		if !c.At.IsZero() && !c.At.After(g.At) && g.At.Before(c.Until) {
			g.marks[symbol] = c.USDPerBase
		}
	}
	// The same observation that settles a stable coin also prices a position in it.
	for asset, o := range g.observations {
		if !o.At.After(g.At) && g.At.Before(o.Until) {
			g.marks[asset+"/USD"] = risk.Mark{Long: o.Price, Short: o.High, Source: o.Origin, Version: o.Version, At: o.At}
		}
	}
	// A stale second leg must not become the first leg's unpriced
	// portfolio position. Check all required marks before any such read.
	symbols := slices.Sorted(maps.Keys(g.Controls))
	for _, symbol := range symbols {
		c := g.controls[symbol]
		if !c.Valid(g.Controls[symbol].Position.Key, g.At) {
			if !g.marks[symbol].Valid() || c.USDPerQuote.Sign() <= 0 {
				return quoteRefusal{orders.ErrUnavailable, quoteValuation}
			}
			return orders.ErrUnavailable
		}
	}
	for _, symbol := range symbols {
		in, c := g.Controls[symbol], g.controls[symbol]
		gross, _, err := f.portfolio(ctx, in.Position.Key, g.marks)
		if errors.Is(err, risk.ErrUnpriced) {
			return quoteRefusal{orders.ErrUnavailable, quoteValuation}
		}
		if err != nil {
			return err
		}
		in.Config, in.USDPerBase, in.USDPerQuote, in.At, in.OtherUSD = c.Config, c.USDPerBase, c.USDPerQuote, g.At, gross
		for _, b := range g.Books {
			if b.Pair == symbol {
				if !in.VenueAvailable || in.Position.Net.Sign() >= 0 && in.Bid.Cmp(b.Bids[0].Price) < 0 || in.Position.Net.Sign() < 0 && in.Ask.Cmp(b.Asks[0].Price) > 0 {
					in.Bid, in.Ask = b.Bids[0].Price, b.Asks[0].Price
				}
				in.VenueAvailable = true
			}
		}
		if !in.VenueAvailable {
			return missingRoute(symbol, routes)
		}
		g.Controls[symbol] = in
	}
	return nil
}

// The second budget snapshot is intentional. Initial reads acquire the lock
// set; policy validity, day boundary and the execution clock are rechecked
// after any wait on portfolio, market or inventory rows.
func (f *Facts) tradingGate(ctx context.Context, s orders.Scope, pair, side string) (orderGate, error) {
	k := catalog.Key{Entity: s.Entity, Institution: s.Institution, Pair: pair}
	if !k.Valid() {
		return orderGate{}, orders.ErrInvalid
	}
	g, v, err := f.policyFor(ctx, k, s.Subject)
	if err != nil {
		return orderGate{}, err
	}
	if !orders.SettlementSupported(pair, v.Product.Settlement.Asset) {
		return orderGate{}, orders.ErrUnavailable
	}
	g.product = v
	g.observations = s.Observations
	g.stable = g.observations[v.Product.Settlement.Asset]
	g.controls = s.Controls
	base, _, _ := strings.Cut(pair, "/")
	b, err := f.QuoteBudget(ctx, s.Entity, s.Institution, base)
	if err != nil {
		return orderGate{}, err
	}
	if s.DepositOnly && b.Policy.Mode == capacity.Credit {
		return orderGate{}, orders.ErrLimit
	}
	if s.InventoryUnknown {
		return orderGate{}, orders.ErrInventory
	}
	g.Plan, err = v.Resolve(b.At, g.stable)
	if err != nil {
		return orderGate{}, err
	}
	f.band = pegBand{g.Plan.PegLower.String(), g.Plan.PegUpper.String()}
	g.Controls, err = f.lockPositions(ctx, g.Plan)
	if err != nil {
		return orderGate{}, err
	}
	// A direct stable/fiat quote can have no position legs. It still
	// requires a fresh configuration read after the quote guard waits.
	if len(g.Controls) == 0 && g.profile != "" {
		if g.profile, err = f.q.AnchorOnlyPolicy(ctx, s.Entity); err != nil {
			return orderGate{}, err
		}
	}
	routes, err := f.lockBooks(ctx, s, g, side)
	if err != nil {
		return orderGate{}, err
	}
	g.budget, g.lockedBy = b, f
	g.budget, err = f.recheckBudget(ctx, s.Entity, s.Institution, base, &g)
	if err != nil {
		return orderGate{}, err
	}
	g.At, g.Limits, g.Capacity = g.budget.At, g.budget.Limits, g.budget.State
	control, err := f.ExecutionState(ctx, s.Entity)
	if err != nil {
		return orderGate{}, err
	}
	if control.Halted {
		return orderGate{}, orders.ErrUnavailable
	}
	g.controlRevision = control.Revision
	if _, err = v.Resolve(g.At, g.stable); err != nil {
		return orderGate{}, err
	}
	g.Valuation = orders.CounterRate(g.Plan, g.stable, g.controls)
	if !g.Valuation.Live(g.At) {
		return orderGate{}, quoteRefusal{orders.ErrUnavailable, quoteValuation}
	}
	blocked, err := f.SettlementHeld(ctx, s.Entity, s.Institution)
	if err != nil {
		return orderGate{}, err
	}
	if blocked {
		return orderGate{}, orders.ErrLimit
	}
	if g.Plan.AnchorAsset != "" {
		raw, err := f.q.CurrentUSD(ctx, s.Entity)
		if err != nil {
			return orderGate{}, err
		}
		g.NetUSD, err = amount.ParseSigned(raw, amount.MaxScale)
		if err != nil {
			return orderGate{}, ErrInvalid
		}
	}
	if !f.guardQuote(&g, routes) {
		return orderGate{}, orders.ErrUnavailable
	}
	g.Books, err = f.readBooks(ctx, s, routes, g.At)
	if err != nil {
		return orderGate{}, err
	}
	if err = f.prepareControls(ctx, &g, routes); err != nil {
		return orderGate{}, err
	}
	if !g.withinSingle() {
		return orderGate{}, orders.ErrUnavailable
	}
	return g, nil
}
