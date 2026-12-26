package bootstrap

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

type routingStub struct {
	routingStore
	hedge.ControlStore
	order                          venue.Order
	book                           venue.Book
	wallet                         []venue.Balance
	writes, claims, checks, closed int
	stock                          [2]postgres.Stock
	at                             time.Time
	stage                          string
}

func (s *routingStub) Key(id string) venue.Key                           { k := s.order.Key; k.ClientID = id; return k }
func (s *routingStub) Depth(context.Context, string) (venue.Book, error) { return s.book, nil }
func (s *routingStub) Lookup(context.Context, venue.Key) (venue.Evidence, error) {
	return venue.Evidence{Order: s.order, State: venue.Accepted, At: s.at, OrderID: "remote"}, nil
}
func (s *routingStub) Fills(context.Context, venue.Key) ([]venue.Fill, error) { return nil, nil }
func (s *routingStub) Balances(context.Context) ([]venue.Balance, error) {
	if s.stage == "balance" {
		return nil, io.EOF
	}
	return s.wallet, nil
}
func (s *routingStub) SendOnce(ctx context.Context, o venue.Order) (venue.Evidence, error) {
	s.writes++
	if s.stage == "lost" {
		return venue.Evidence{Order: o}, io.EOF
	}
	return s.Lookup(ctx, o.Key)
}
func (s *routingStub) OriginalOrder(string) func(context.Context, venue.Key) (venue.Order, error) {
	return func(context.Context, venue.Key) (venue.Order, error) { return s.order, nil }
}
func (s *routingStub) HasOpenProbes(_ context.Context, scope hedge.Scope) (bool, error) {
	if s.stage == "check" {
		return false, io.EOF
	}
	if scope.Entity != issuer || scope.Desk != risk.TradingDesk || !slices.Contains(scope.Accounts, hedge.Account{Venue: s.order.Key.Venue, Name: s.order.Key.Account}) {
		return false, io.ErrUnexpectedEOF
	}
	return s.stage == "pending", nil
}
func (s *routingStub) ObserveRouteStock(_ context.Context, pair [2]postgres.Stock, rev int64) error {
	if rev != 8 || s.stage == "stock" {
		return io.EOF
	}
	s.stock = pair
	return nil
}
func (s *routingStub) OpenFeed(context.Context, market.Source) (int64, error) {
	if s.stage == "open" {
		return 0, io.EOF
	}
	return 4, nil
}
func (s *routingStub) CloseFeed(context.Context, market.Source, int64) error { s.closed++; return nil }
func (s *routingStub) PublishBook(_ context.Context, b market.Snapshot) error {
	if b.Session != 4 || b.Version != int64(s.book.Version) || s.stage == "book" {
		return io.EOF
	}
	return nil
}
func (s *routingStub) ReserveRoute(_ context.Context, req postgres.HedgeRequest) (postgres.HedgeResult, error) {
	if s.stage == "commit" || len(req.Routes) != 1 || req.Routes[0].Session != 4 {
		return postgres.HedgeResult{}, postgres.ErrCommitUnknown
	}
	if s.stage == "blocked" {
		return postgres.HedgeResult{}, nil
	}
	return postgres.HedgeResult{Order: s.order, Result: postgres.Result{ID: 1, Replay: s.stage == "replay"}}, nil
}
func (s *routingStub) AcquireHedge(_ context.Context, req postgres.HedgeRequest) (hedge.Permit, error) {
	s.claims++
	return hedge.Permit{Intent: req.Intent, Order: s.order, OrderID: 1, ControlID: 1, RouteRevision: 1, Claimed: s.at, Deadline: s.at.Add(time.Minute)}, nil
}
func (s *routingStub) CheckHedgeWrite(context.Context, hedge.Control, string, hedge.Permit) error {
	s.checks++
	if s.stage == "halt" && s.checks == 2 {
		return venue.ErrUnavailable
	}
	return nil
}
func (s *routingStub) ExecutionState(context.Context, string) (hedge.Control, error) {
	return hedge.Control{Entity: issuer, ID: "started", Revision: 1, ChangedAt: s.at, Writer: "w"}, nil
}

func routingIntent() hedge.Intent { return hedge.Intent{Key: wheelKey(), Trigger: "routing"} }

func routingSource(name string) ReplaySource {
	rules := spot.Rules{Pair: symbol, Quantity: spot.Grid{Min: fixed("0.05"), Max: fixed("0.05"), Step: fixed("0.00000001")},
		Price: spot.Grid{Min: fixed("70000"), Max: fixed("70000"), Step: fixed("0.01")}, MinNotional: fixed("3500")}
	r := hedge.Route{Route: spot.Route{Rules: rules, Enabled: true, AuthoritativeHistory: true, Now: time.Now, MaxAge: time.Minute},
		Revision: 1, Trading: "desk", Expense: "expense", FeeBasis: hedge.QuoteFee, SendInterval: time.Millisecond}
	r.Venue, r.Account, r.Inventory = name+"-fixture", "loopback:paper:"+name, name+"-stock"
	r.Starts, r.Ends = time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	return ReplaySource{Origin: "http://127.0.0.1:7", Batch: "paper", Alias: name, Route: r}
}

func TestRoutingBindings(t *testing.T) {
	s := new(routingStub)
	key := routingIntent().Key
	factory := func(sources ...ReplaySource) (*ManagedRouting, error) {
		return NewManagedRouting(key, s, sources, cex.NewKrakenSequence(0), time.Now)
	}
	a, b, c := routingSource("binance"), routingSource("bitstamp"), routingSource("kraken")
	if r, e := factory(a, b, c); e != nil || len(r.lanes) != 3 {
		t.Fatal(e)
	}
	if _, e := factory(); !errors.Is(e, venue.ErrInvalid) {
		t.Fatal(e)
	}
	if _, e := factory(a, a); !errors.Is(e, venue.ErrConflict) {
		t.Fatal(e)
	}
	c.Route.Inventory = a.Route.Inventory
	if _, e := factory(a, c); !errors.Is(e, venue.ErrConflict) {
		t.Fatal(e)
	}
	for _, mutate := range []func(*ReplaySource){
		func(s *ReplaySource) { s.Origin = "https://example.invalid" },
		func(s *ReplaySource) { s.Route.Venue = "wrong" },
		func(s *ReplaySource) { s.Route.FeeBasis = hedge.ReceiptFee },
		func(s *ReplaySource) { s.Route.Account = "loopback:other:bitstamp" },
		func(s *ReplaySource) { s.Route.AuthoritativeHistory = false },
		func(s *ReplaySource) { s.Route.MaxAge = time.Nanosecond },
	} {
		bad := b
		mutate(&bad)
		if _, e := factory(bad); !errors.Is(e, venue.ErrInvalid) {
			t.Fatal("invalid binding accepted", bad, e)
		}
	}
}

func stubReplay(t *testing.T) (*routingStub, *ManagedRouting, *hedge.Gate) {
	t.Helper()
	cfg := routingSource("binance")
	key := routingIntent()
	s := &routingStub{at: time.Now().UTC().Truncate(time.Microsecond)}
	s.order = venue.Order{Key: venue.Key{Venue: cfg.Route.Venue, Account: cfg.Route.Account, Pair: symbol, ClientID: key.ClientID()}, Side: venue.Buy, Quantity: fixed("0.05"), Limit: fixed("70000")}
	s.book = venue.Book{Pair: symbol, Session: 84, Version: 7, At: s.at, Bids: []venue.Level{{Price: fixed("69990"), Quantity: fixed("1")}}, Asks: []venue.Level{{Price: fixed("70000"), Quantity: fixed("1")}}}
	s.wallet = []venue.Balance{{Asset: "USDT", Available: fixed("10000"), Frozen: fixed("1")}, {Asset: "BTC", Available: fixed("1")}}
	router, e := NewManagedRouting(key.Key, s, []ReplaySource{cfg}, nil, func() time.Time { return s.at })
	if e != nil {
		t.Fatal(e)
	}
	router.lanes[0].api = s
	g := hedge.NewGate(issuer, "node", "w")
	if e = g.Sync(t.Context(), s); e != nil {
		t.Fatal(e)
	}
	return s, router, g
}

func TestRoutingLocks(t *testing.T) {
	for _, tc := range []struct {
		stage                  string
		want                   error
		closed, claims, writes int
	}{
		{"open", io.EOF, 0, 0, 0}, {"balance", io.EOF, 1, 0, 0}, {"stock", io.EOF, 1, 0, 0}, {"book", io.EOF, 1, 0, 0},
		{"check", io.EOF, 0, 0, 0}, {"pending", venue.ErrUnavailable, 0, 0, 0}, {"commit", postgres.ErrCommitUnknown, 0, 0, 0},
		{"halt", venue.ErrUnknown, 0, 1, 0}, {"lost", venue.ErrUnknown, 0, 1, 1}, {"submitted", nil, 0, 1, 1},
		{"replay", nil, 0, 0, 0}, {"blocked", nil, 0, 0, 0}, {"disabled", venue.ErrUnavailable, 0, 0, 0},
		{"stale", venue.ErrUnavailable, 1, 0, 0}, {"duplicate", venue.ErrConflict, 1, 0, 0},
		{"missing", venue.ErrUnknown, 1, 0, 0}, {"invalid", venue.ErrInvalid, 0, 0, 0}, {"revision", venue.ErrInvalid, 0, 0, 0},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			s, x, g := stubReplay(t)
			s.stage = tc.stage
			req := postgres.HedgeRequest{Intent: routingIntent()}
			revs := map[string]int64{"binance-fixture": 8}
			switch tc.stage {
			case "stale":
				s.book.At = s.book.At.Add(-time.Minute)
			case "duplicate":
				s.wallet = append(s.wallet, s.wallet[0])
			case "missing":
				s.wallet = s.wallet[:1]
			case "disabled":
				x.lanes[0].route.Enabled = false
			case "invalid":
				req.Intent.Entity = "other"
			case "revision":
				revs = nil
			}
			got, e := x.Run(t.Context(), g, req, revs)
			if !errors.Is(e, tc.want) || s.closed != tc.closed || s.claims != tc.claims || s.writes != tc.writes || s.checks != tc.claims*2 {
				t.Fatal(e, s.closed, s.claims, s.writes, s.checks)
			}
			if tc.stage == "submitted" {
				a, b := s.stock[0], s.stock[1]
				if got.Reply.Order != s.order || got.Reply.State != venue.Accepted || a.Asset != "BTC" || a.Available != fixed("1") || b.Asset != "USDT" || b.Available != fixed("10000") || b.LedgerKey != "binance-stock" || b.Account != s.order.Key.Account || b.Venue != s.order.Key.Venue || b.Expires.Sub(b.Observed) != time.Minute {
					t.Fatal("incorrect stock or claim", got, s.stock)
				}
			}
		})
	}
}

func TestRoutingRecoveryBindings(t *testing.T) {
	ctx := t.Context()
	s, x, _ := stubReplay(t)
	k := s.order.Key
	if got, e := x.Wallet(ctx, k); e != nil || len(got) != 2 {
		t.Fatal(got, e)
	}
	_, reader, e := x.resolve(k)
	if _, sender := reader.(venue.Sender); sender || e != nil {
		t.Fatal("writer exposed to recovery")
	}
	if got, _, e := x.History(ctx, k); e != nil || got.Order != s.order {
		t.Fatal(got, e)
	}
	if _, e = x.Recover(ctx, "worker", hedge.ProbePolicy{}); !errors.Is(e, venue.ErrInvalid) {
		t.Fatal(e)
	}
	for _, change := range []func(*venue.Key){
		func(k *venue.Key) { k.Venue = "bitstamp-fixture" },
		func(k *venue.Key) { k.Account = "loopback:old:binance" },
		func(k *venue.Key) { k.Pair = "ETH/USDT" },
	} {
		bad := k
		change(&bad)
		if _, e := x.Wallet(ctx, bad); !errors.Is(e, venue.ErrConflict) {
			t.Fatal("foreign wallet", e)
		}
		if _, _, e := x.History(ctx, bad); !errors.Is(e, venue.ErrConflict) {
			t.Fatal("foreign read", e)
		}
		o := s.order
		o.Key = bad
		if _, e := (routedWrite{x}).SendOnce(ctx, o); !errors.Is(e, venue.ErrConflict) || s.writes != 0 {
			t.Fatal("foreign write", e)
		}
	}
	k.ClientID = "another"
	if _, _, e := x.History(ctx, k); !errors.Is(e, venue.ErrConflict) {
		t.Fatal("wrong original order", e)
	}
}
