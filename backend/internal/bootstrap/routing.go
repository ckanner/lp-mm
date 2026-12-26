package bootstrap

import (
	"context"
	"errors"
	"maps"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/marketdata"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// ReplaySource is server configuration for one independently funded account.
// The route must agree with its managed alias. No credential or external
// transport is configurable. A fresh DB generation replaces Route.Session.
type ReplaySource struct {
	Origin, Batch, Alias string
	Route                hedge.Route
}

type routingStore interface {
	marketdata.Repository
	hedge.ProbeStore
	OriginalOrder(string) func(context.Context, venue.Key) (venue.Order, error)
	HasOpenProbes(context.Context, hedge.Scope) (bool, error)
	ObserveRouteStock(context.Context, [2]postgres.Stock, int64) error
	ReserveRoute(context.Context, postgres.HedgeRequest) (postgres.HedgeResult, error)
	AcquireHedge(context.Context, postgres.HedgeRequest) (hedge.Permit, error)
	CheckHedgeWrite(context.Context, hedge.Control, string, hedge.Permit) error
	RecordDecline(context.Context, hedge.Permit, venue.Evidence) error
}

type routedAPI interface {
	venue.MarketData
	venue.OrderLookup
	venue.AccountReader
	venue.Sender
	Key(string) venue.Key
}
type replayLane struct {
	route hedge.Route
	api   routedAPI
}

// ManagedRouting owns a single instrument in an isolated replay entity.
// Dispatch and recovery share binding checks but never a write capability.
type ManagedRouting struct {
	key   risk.Key
	db    routingStore
	now   func() time.Time
	lanes []replayLane
}

func replayAPI(name string, cfg cex.ReplayAccount, seq *cex.KrakenSequence) (routedAPI, error) {
	switch name {
	case "binance-fixture":
		return cex.NewManagedLoopback(cfg.Origin, cfg.Batch, cfg.Alias, cfg.Rules, cfg.Now)
	case "bitstamp-fixture":
		return cex.NewManagedBitstamp(cfg)
	case "kraken-fixture":
		return cex.NewManagedKraken(cfg, seq)
	}
	return nil, venue.ErrInvalid
}

func NewManagedRouting(key risk.Key, db routingStore, sources []ReplaySource, seq *cex.KrakenSequence, now func() time.Time) (*ManagedRouting, error) {
	if !key.Valid() || db == nil || now == nil || len(sources) == 0 {
		return nil, venue.ErrInvalid
	}
	out := &ManagedRouting{key: key, db: db, now: now}
	_, quote, _ := strings.Cut(key.Instrument, "/")
	for _, s := range sources {
		r := s.Route
		r.Now = now
		// Validate non-session fields here. An actual session is obtained
		// on each observation before passing the route to ReserveRoute.
		r.Session = 1
		if !r.Valid(key) || r.MaxAge < time.Microsecond || r.MaxAge%time.Microsecond != 0 ||
			!r.AuthoritativeHistory || r.FeeBasis != hedge.QuoteFee && r.Venue != "binance-fixture" {
			return nil, venue.ErrInvalid
		}
		for _, l := range out.lanes {
			if l.route.Venue == r.Venue || l.route.Inventory == r.Inventory {
				return nil, venue.ErrConflict
			}
		}
		api, err := replayAPI(r.Venue, cex.ReplayAccount{Origin: s.Origin, Batch: s.Batch, Alias: s.Alias,
			Rules: r.Rules, FeeAsset: quote, Now: now, Enabled: r.Enabled, Original: db.OriginalOrder(key.Entity)}, seq)
		if err != nil || api.Key("") != (venue.Key{Venue: r.Venue, Account: r.Account, Pair: key.Instrument}) {
			return nil, venue.ErrInvalid
		}
		r.Session = 0
		out.lanes = append(out.lanes, replayLane{r, api})
	}
	return out, nil
}

// scope covers the lanes that are switched off too. They can still have an order
// from before.
func (x *ManagedRouting) scope() hedge.Scope {
	s := hedge.Scope{Entity: x.key.Entity, Desk: risk.DeskOf(x.key.Instrument)}
	for _, l := range x.lanes {
		s.Accounts = append(s.Accounts, hedge.Account{Venue: l.route.Venue, Name: l.route.Account})
	}
	return s
}

func (x *ManagedRouting) find(k venue.Key) (replayLane, error) {
	for _, l := range x.lanes {
		if l.api.Key(k.ClientID) == k {
			return l, nil
		}
	}
	return replayLane{}, venue.ErrConflict
}

// Wallet is an independent account read for reconciliation. It does not
// advance stock or release a hold, even after a terminal confirmation.
func (x *ManagedRouting) Wallet(ctx context.Context, k venue.Key) ([]venue.Balance, error) {
	l, err := x.find(k)
	if err != nil {
		return nil, err
	}
	return l.api.Balances(ctx)
}

func (x *ManagedRouting) observe(ctx context.Context, l replayLane, rev int64) (hedge.Route, error) {
	r := l.route
	pair := x.key.Instrument
	s, err := marketdata.Open(ctx, x.db, market.Source{Venue: r.Venue, Pair: pair})
	if err != nil {
		return hedge.Route{}, err
	}
	book, err := r.Depth(ctx, l.api)
	if err != nil {
		return hedge.Route{}, errors.Join(err, s.Close(ctx))
	}
	start := x.now().UTC().Truncate(time.Microsecond)
	balances, err := l.api.Balances(ctx)
	if err != nil {
		return hedge.Route{}, errors.Join(err, s.Close(ctx))
	}
	base, quote, _ := strings.Cut(pair, "/")
	var stock [2]postgres.Stock
	for i, asset := range []string{min(base, quote), max(base, quote)} {
		for _, b := range balances {
			if b.Asset != asset {
				continue
			}
			if stock[i].Asset != "" {
				return hedge.Route{}, errors.Join(venue.ErrConflict, s.Close(ctx))
			}
			stock[i] = postgres.Stock{Entity: x.key.Entity, Venue: r.Venue, Account: r.Account, LedgerKey: r.Inventory,
				Asset: asset, Available: b.Available, Observed: start, Expires: start.Add(r.MaxAge)}
		}
		if stock[i].Asset == "" {
			return hedge.Route{}, errors.Join(venue.ErrUnknown, s.Close(ctx))
		}
	}
	if err = x.db.ObserveRouteStock(ctx, stock, rev); err != nil {
		return hedge.Route{}, errors.Join(err, s.Close(ctx))
	}
	// Each new connection contributes exactly one complete image. The
	// exchange sequence is retained, the local connection ID is not a fence.
	book.Session = s.ID()
	if err = s.Receive(ctx, book); err != nil {
		return hedge.Route{}, err
	}
	r.Session = int64(s.ID())
	return r, nil
}

type routedWrite struct{ x *ManagedRouting }

func (w routedWrite) SendOnce(ctx context.Context, o venue.Order) (venue.Evidence, error) {
	l, err := w.x.find(o.Key)
	if err != nil {
		return venue.Evidence{Order: o}, err
	}
	return l.route.SendOnce(ctx, l.api, o)
}

type RoutingResult struct {
	Plan  postgres.HedgeResult
	Reply venue.Evidence
}

// Run performs one bounded pass, driven by a durable risk wake. Server-side
// risk marks are separate from the alternative venues under evaluation.
// Require every configured active account to be observed successfully.
// The locked primary then filters funding, depth, cost and policy per route.
func (x *ManagedRouting) Run(ctx context.Context, gate *hedge.Gate, req postgres.HedgeRequest, revisions map[string]int64) (RoutingResult, error) {
	var result RoutingResult
	if gate == nil || !req.Intent.Valid() || req.Intent.Key != x.key || len(req.Routes) != 0 {
		return result, venue.ErrInvalid
	}
	open, err := x.db.HasOpenProbes(ctx, x.scope())
	if err != nil || open {
		return result, errors.Join(venue.ErrUnavailable, err)
	}
	req.Marks = maps.Clone(req.Marks)
	for _, l := range x.lanes {
		if !l.route.Enabled {
			continue
		}
		rev, ok := revisions[l.route.Venue]
		if !ok || rev < 0 {
			return result, venue.ErrInvalid
		}
		r, err := x.observe(ctx, l, rev)
		if err != nil {
			return result, err
		}
		req.Routes = append(req.Routes, r)
	}
	if len(req.Routes) == 0 {
		return result, venue.ErrUnavailable
	}
	plan, err := x.db.ReserveRoute(ctx, req)
	if err != nil {
		return result, err
	}
	result.Plan = plan
	if plan.ID == 0 || plan.Replay {
		return result, nil
	}
	claim := func(ctx context.Context, _ hedge.Intent) (hedge.Permit, error) { return x.db.AcquireHedge(ctx, req) }
	d := gate.Bind(x.db.CheckHedgeWrite, claim, routedWrite{x}, x.now)
	d.Decline = x.db.RecordDecline
	result.Reply, err = d.Dispatch(ctx, req.Intent)
	return result, err
}

func (x *ManagedRouting) resolve(k venue.Key) (spot.Route, venue.OrderLookup, error) {
	l, err := x.find(k)
	if err != nil {
		return spot.Route{}, nil, err
	}
	return l.route.Route, struct{ venue.OrderLookup }{l.api}, nil
}

// Recover consults the original venue and client ID only. No candidates,
// market or replacement orders are evaluated, even on an empty lookup.
func (x *ManagedRouting) Recover(ctx context.Context, worker string, policy hedge.ProbePolicy) (hedge.ProbeResult, error) {
	r := hedge.Recovery{Store: x.db, Policy: policy, Resolve: x.resolve}
	return r.RunOne(ctx, x.scope(), worker)
}

// History re-reads a committed order and its independent trades, including
// after recovery has closed. It cannot book or refresh inventory.
func (x *ManagedRouting) History(ctx context.Context, k venue.Key) (venue.Evidence, []venue.Fill, error) {
	r, reader, err := x.resolve(k)
	if err != nil {
		return venue.Evidence{}, nil, err
	}
	o, err := x.db.OriginalOrder(x.key.Entity)(ctx, k)
	if err != nil || o.Key != k {
		return venue.Evidence{}, nil, errors.Join(venue.ErrConflict, err)
	}
	return r.Recover(ctx, reader, o)
}
