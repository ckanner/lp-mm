//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
	"github.com/jackc/pgx/v5"
)

func hedgeSchema(t *testing.T) (*database, string) {
	d, down := planningSchema(t)
	extendSchema(t, d, "00010_hedge_execution")
	extendSchema(t, d, "00018_spot_fees")
	return d, down
}

func planningSchema(t *testing.T) (*database, string) {
	d, _, _ := riskSchema(t)
	up, down := extendSchema(t, d, "00009_hedges")
	requireOK(t, d.migrate(t.Context(), down))
	expect(t, d.b, "to_regclass('hedge_plans') IS NULL AND to_regclass('venue_orders') IS NOT NULL")
	requireOK(t, d.migrate(t.Context(), up))
	return d, down
}

func stockChange(s postgres.Stock, revision int64) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.ObserveStock(ctx, s, revision)
	}
}

func stockFixture(t *testing.T, d *database, cash string) postgres.Stock {
	ctx := t.Context()
	execute(t, d.a, `INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency)
 SELECT 'issuer',k,category,owner,sub,asset FROM
 (VALUES ('inventory','VENUE','alpha','demo'),('desk','TRADING','issuer','main'),
 ('expense','FEE','issuer','main'),('capital','EQUITY','issuer','main')) a(k,category,owner,sub)
 CROSS JOIN (VALUES ('BTC'),('ETH'),('USDT')) b(asset)`)
	var now time.Time
	requireOK(t, d.b.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now))
	s := postgres.Stock{Entity: "issuer", Venue: "alpha", Account: "demo", LedgerKey: "inventory", Observed: now, Expires: now.Add(time.Minute)}
	for _, asset := range []string{"BTC", "ETH", "USDT"} {
		q := "2"
		if asset == "USDT" {
			q = cash
		}
		j := postgres.Journal{Entity: "issuer", Kind: "OPENING", Reference: "initial-" + asset, Purpose: "fixture", Actor: "operator", Lines: []postgres.Entry{
			{Account: "inventory", Currency: asset, Side: "D", Amount: q}, {Account: "capital", Currency: asset, Side: "C", Amount: q}}}
		apply(ctx, d.a, post(j)).check(t, nil, false)
		s.Asset, s.Available = asset, units(t, q)
		apply(ctx, d.a, stockChange(s, 0)).check(t, nil, false)
	}
	return s
}

func hedgePosition(t *testing.T, d *database, k risk.Key, id int64, q string) {
	ctx := t.Context()
	x := riskFill(t, k, 10000+id, q, "100", 0)
	requireOK(t, d.b.QueryRow(ctx, "SELECT clock_timestamp()-interval '1 second'").Scan(&x.At))
	x.At = x.At.UTC()
	x.Window.LongWait, x.Window.ShortWait = time.Hour, time.Hour
	apply(ctx, d.a, riskPost(x)).check(t, nil, false)
}

func hedgeBook(t *testing.T, d *database, k risk.Key, gen, version int64, ask string) {
	var now time.Time
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT clock_timestamp()").Scan(&now))
	snap := market.Snapshot{Origin: market.SyntheticOrigin, Source: market.Source{Venue: "alpha", Pair: k.Instrument}, Session: gen, Version: version, At: now.UTC(),
		Bids: []market.Level{{Price: units(t, "99.9"), Quantity: units(t, "1")}}, Asks: []market.Level{{Price: units(t, ask), Quantity: units(t, "1")}}}
	requireOK(t, postgres.New(d.a).PublishBook(t.Context(), snap))
}

func hedgeRequest(t *testing.T, d *database, k risk.Key) postgres.HedgeRequest {
	ctx := t.Context()
	key := market.Source{Venue: "alpha", Pair: k.Instrument}
	p := feedPolicy()
	p.TTL = time.Minute
	apply(ctx, d.a, configureMarket(key, p, 0)).check(t, nil, false)
	gen, err := postgres.New(d.a).OpenFeed(ctx, key)
	requireOK(t, err)
	hedgeBook(t, d, k, gen, 1, "100.1")
	return hedgeContract(t, k, gen)
}
func hedgeContract(t *testing.T, k risk.Key, gen int64) postgres.HedgeRequest {
	rules := spot.Rules{Pair: k.Instrument, Price: spot.Grid{Min: units(t, "0.01"), Max: units(t, "200"), Step: units(t, "0.01")},
		Quantity: spot.Grid{Min: units(t, "0.01"), Max: units(t, "1"), Step: units(t, "0.01")}, MinNotional: units(t, "0.1")}
	route := spot.Route{Venue: "alpha", Account: "demo", Rules: rules, Enabled: true, AuthoritativeHistory: true, Starts: time.Now().Add(-time.Hour), Ends: time.Now().Add(time.Hour), MaxAge: time.Minute}
	return postgres.HedgeRequest{Intent: hedge.Intent{Key: k, Trigger: "initial"}, Risk: riskCase(t, k, 0), PricedUntil: time.Now().Add(time.Hour), Marks: map[string]risk.Mark{"ETH/USDT": flat(t, "100"), "BTC/USDT": flat(t, "100")},
		Routes: []hedge.Route{{Route: route, Revision: 7, Session: gen, Trading: "desk", Inventory: "inventory", Expense: "expense", FeeBasis: hedge.QuoteFee, FeeRate: units(t, "0.001"), SendInterval: time.Millisecond}}}
}

// demoDesk is the one account that hedges in these tests.
func demoDesk(entity string) hedge.Scope {
	return hedge.Scope{Entity: entity, Desk: risk.TradingDesk, Accounts: []hedge.Account{{Venue: "alpha", Name: "demo"}}}
}

func reserveHedge(r postgres.HedgeRequest, out *postgres.HedgeResult) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		x, err := f.ReserveHedge(ctx, r)
		*out = x
		return x.Result, err
	}
}

func assertPending(t *testing.T, c *pgx.Conn, k risk.Key, buy, sell string) {
	ctx := t.Context()
	requireOK(t, postgres.New(c).WithinFacts(ctx, func(f *postgres.Facts) error {
		if _, e := f.LockPosition(ctx, k); e != nil {
			return e
		}
		p, e := f.PendingHedges(ctx, k)
		if e == nil && (p.Buy.String() != buy || p.Sell.String() != sell) {
			t.Fatal(p, buy, sell)
		}
		return e
	}))
}

// Long 0.35 with a limit of 7 dollars. The band is 0.07 at 100 and a hair wider
// at 99.9, so the order for 0.28 is 0.00007 more than what is due at the claim.
func TestHedgeClaimAfterSmallMove(t *testing.T) {
	d, _ := hedgeSchema(t)
	ctx := t.Context()
	stockFixture(t, d, "100")
	hedgePosition(t, d, btcRisk, 1, "0.35")
	r := hedgeRequest(t, d, btcRisk)
	r.Risk.Config.Long.MaxUSD = units(t, "7")
	r.Risk.Bid = units(t, "99.9")
	var got postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(r, &got)).check(t, nil, false)
	if got.Order.Quantity != units(t, "0.28") || got.Order.Side != venue.Sell || !got.Decision.BandTightened {
		t.Fatal(got)
	}
	r.Risk.USDPerBase = flat(t, "99.9")
	r.Marks[btcRisk.Instrument] = r.Risk.USDPerBase
	permit, err := postgres.New(d.b).AcquireHedge(ctx, r)
	requireOK(t, err)
	if permit.Order != got.Order {
		t.Fatal("the reserved order changed", permit.Order)
	}
	expect(t, d.a, `(SELECT state='SENDING' AND quantity=0.28 FROM venue_orders)
 AND (SELECT (detail->>'sendable')::numeric BETWEEN -0.27995 AND -0.2799 FROM risk_actions ORDER BY id DESC LIMIT 1)`)
}

func TestHedgeDuplicateAndReversal(t *testing.T) {
	d, down := hedgeSchema(t)
	ctx := t.Context()
	s := stockFixture(t, d, "100")
	apply(ctx, d.a, stockChange(s, 0)).check(t, postgres.ErrConflict, false)
	apply(ctx, d.a, stockChange(s, 1)).check(t, postgres.ErrConflict, false)
	s.Account = "other"
	apply(ctx, d.a, stockChange(s, 0)).check(t, postgres.ErrConflict, false)
	hedgePosition(t, d, btcRisk, 1, "0.18")
	req := hedgeRequest(t, d, btcRisk)
	var a, b postgres.HedgeResult
	id, wait := d.contend(t, reserveHedge(req, &a), reserveHedge(req, &b), false)
	if wait.check(t, nil, true) != id || a.Decision.Sendable.String() != "-0.08" || !b.Replay {
		t.Fatal(a, b)
	}
	assertPending(t, d.b, btcRisk, "0", "0.08")
	hedgePosition(t, d, btcRisk, 2, "0.17")
	req.Intent.Trigger = "new-lot"
	apply(ctx, d.a, reserveHedge(req, &a)).check(t, nil, false)
	if a.Decision.Target.String() != "-0.25" || a.Decision.Sendable.String() != "-0.17" {
		t.Fatal(a)
	}
	assertPending(t, d.b, btcRisk, "0", "0.25")
	hedgePosition(t, d, btcRisk, 3, "-0.6")
	req.Intent.Trigger = "flip"
	if out := apply(ctx, d.a, reserveHedge(req, &a)); out.err != nil || a.ID != 0 || a.Decision.Mode != risk.Reconcile || !a.Decision.Alarm {
		t.Fatal(out, a)
	}
	expect(t, d.b, `(SELECT count(*)=2 FROM hedge_plans) AND NOT EXISTS(SELECT FROM venue_orders)
 AND (SELECT sum(held)=0.25 FROM hedge_holds WHERE asset='BTC')
 AND (SELECT sum(held)=0.024975 FROM hedge_holds WHERE asset='USDT')
 AND (SELECT net=-0.25 FROM positions)`)
	_, e := d.a.Exec(ctx, "DELETE FROM hedge_plans")
	code(t, e, "LP003")
	code(t, d.migrate(ctx, down), "LP007")
	t.Log("P03/F14 net +0.35, target -0.25, reserved -0.08, new -0.17 once; flip to -0.25 blocks opposite while unresolved")
}

func TestHedgeSharedStockAndRollback(t *testing.T) {
	for _, abort := range []bool{false, true} {
		d, _ := hedgeSchema(t)
		stockFixture(t, d, "30")
		eth := risk.Key{Entity: btcRisk.Entity, Instrument: "ETH/USDT"}
		hedgePosition(t, d, btcRisk, 4, "-0.3")
		hedgePosition(t, d, eth, 5, "-0.3")
		btc, second := hedgeRequest(t, d, btcRisk), hedgeRequest(t, d, eth)
		var a, b postgres.HedgeResult
		_, wait := d.contend(t, reserveHedge(btc, &a), reserveHedge(second, &b), abort)
		winner := btcRisk
		if abort {
			winner = eth
			wait.check(t, nil, false)
		} else if wait.err != nil || b.ID != 0 || b.Reason != "NO_EXECUTABLE_ROUTE" {
			t.Fatal(wait, b)
		}
		assertPending(t, d.b, winner, "0.2", "0")
		expect(t, d.a, `(SELECT count(*)=1 FROM hedge_plans) AND (SELECT instrument=$1 AND limit_price=100.1 FROM hedge_plans)
 AND (SELECT count(*)=1 AND sum(held)=20.04002 FROM hedge_holds)
 AND (SELECT available=30 FROM hedge_inventory WHERE asset='USDT')`, winner.Instrument)
		t.Logf("F14 shared USDT 30, each asks 20.04002 incl fee, first rolled back=%v, winner=%s", abort, winner.Instrument)
	}
}

func TestHedgeNoPartialReservation(t *testing.T) {
	d, _ := hedgeSchema(t)
	ctx := t.Context()
	stockFixture(t, d, "30")
	hedgePosition(t, d, btcRisk, 1, "0.3")
	r := hedgeRequest(t, d, btcRisk)
	execute(t, d.b, `CREATE FUNCTION fail_fee_hold() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.asset='USDT' THEN RAISE EXCEPTION 'injected hold failure' USING ERRCODE='LP009';END IF; RETURN NEW; END $$;
 CREATE TRIGGER block_fee BEFORE INSERT ON hedge_holds FOR EACH ROW EXECUTE FUNCTION fail_fee_hold()`)
	var a postgres.HedgeResult
	code(t, apply(ctx, d.a, reserveHedge(r, &a)).err, "LP009")
	expect(t, d.b, "NOT EXISTS(SELECT FROM hedge_holds) AND NOT EXISTS(SELECT FROM hedge_plans) AND NOT EXISTS(SELECT FROM risk_actions)")
	execute(t, d.b, "DROP TRIGGER block_fee ON hedge_holds")
	apply(ctx, d.a, reserveHedge(r, &a)).check(t, nil, false)
	if a.ID <= 0 || a.Reason != "ELIGIBLE" {
		t.Fatal(a)
	}
}

func testStockConfirmation(t *testing.T) {
	d, _ := hedgeSchema(t)
	cash := stockFixture(t, d, "100")
	other := cash
	other.Asset, other.Available = "BTC", units(t, "2")
	// Request reverse lexical order. The ETH row must stay out of the cut.
	pair := [2]postgres.Stock{cash, other}
	ctx := t.Context()
	primary := postgres.New(d.b)
	verify := func(p [2]postgres.Stock, expected int64, applied bool, want error) {
		t.Helper()
		got, err := primary.ConfirmStockPair(ctx, p, expected)
		if got != applied || !errors.Is(err, want) {
			t.Fatal("wrong pair confirmation", got, err)
		}
	}
	verify(pair, 0, true, nil)
	var at time.Time
	requireOK(t, d.b.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&at))
	for i := range pair {
		pair[i].Observed = at
		pair[i].Expires = at.Add(time.Minute)
	}
	pair[0].Available = units(t, "95")
	// A read which still sees revision 1 must not claim that revision 2
	// committed. Use the existing post-COMMIT reply-loss fault for both rows.
	verify(pair, 1, false, nil)
	err := postgres.New(orderDropReply{d.a}).WithinFacts(ctx, func(f *postgres.Facts) error {
		for _, v := range pair {
			if _, err := f.ObserveStock(ctx, v, 1); err != nil {
				return err
			}
		}
		return nil
	})
	if !errors.Is(err, postgres.ErrCommitUnknown) {
		t.Fatal("expected lost commit acknowledgement", err)
	}
	verify(pair, 1, true, nil)
	wrong := pair
	wrong[0].Available = units(t, "96")
	verify(wrong, 1, false, postgres.ErrConflict)
	for _, field := range []func(*postgres.Stock){
		func(s *postgres.Stock) { s.Entity = "other" }, func(s *postgres.Stock) { s.Venue = "other" },
		func(s *postgres.Stock) { s.Account = "other" }, func(s *postgres.Stock) { s.LedgerKey = "other" },
		func(s *postgres.Stock) { s.Observed = s.Observed.Add(time.Microsecond) }, func(s *postgres.Stock) { s.Expires = s.Expires.Add(time.Microsecond) },
	} {
		bad := pair
		field(&bad[0])
		field(&bad[1])
		verify(bad, 1, false, postgres.ErrConflict)
	}
	newer := pair[1]
	requireOK(t, d.b.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&newer.Observed))
	apply(ctx, d.a, stockChange(newer, 2)).check(t, nil, false)
	verify(pair, 1, false, postgres.ErrConflict)
	expect(t, d.b, "(SELECT sum(revision)=6 FROM hedge_inventory) AND NOT EXISTS(SELECT FROM hedge_holds)")
}

func TestHedgeLedgerAuthority(t *testing.T) {
	t.Run("stock_confirmation", testStockConfirmation)
	d, _ := hedgeSchema(t)
	ctx := t.Context()
	stock := stockFixture(t, d, "15")
	requireOK(t, d.b.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&stock.Observed))
	stock.Available = units(t, "50")
	apply(ctx, d.a, stockChange(stock, 1)).check(t, nil, false)
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	r := hedgeRequest(t, d, btcRisk)
	var got postgres.HedgeResult
	if out := apply(ctx, d.a, reserveHedge(r, &got)); out.err != nil || got.ID > 0 || got.Reason != "NO_EXECUTABLE_ROUTE" {
		t.Fatal(out, got)
	}
	expect(t, d.b, "NOT EXISTS(SELECT FROM hedge_plans) AND (SELECT count(*)=1 FROM hedge_blocks WHERE reason='NO_EXECUTABLE_ROUTE')")
	r.Routes[0].Trading = "capital"
	if out := apply(ctx, d.a, reserveHedge(r, &got)); out.err != nil || got.ID > 0 || got.Reason != "NO_MARKET" {
		t.Fatal(out, got)
	}
	r.Routes[0].Trading = "desk"
	r.Routes[0].Expense = "capital"
	if out := apply(ctx, d.a, reserveHedge(r, &got)); out.err != nil || got.ID > 0 || got.Reason != "NO_MARKET" {
		t.Fatal(out, got)
	}
}

func TestHedgeBlockedAtDeadline(t *testing.T) {
	d, _ := hedgeSchema(t)
	ctx := t.Context()
	stockFixture(t, d, "5")
	x := riskFill(t, btcRisk, 923, "-0.08", "100", 0)
	apply(ctx, d.a, riskPost(x)).check(t, nil, false)
	r := hedgeRequest(t, d, btcRisk)
	var out postgres.HedgeResult
	requireOK(t, apply(ctx, d.a, reserveHedge(r, &out)).err)
	got := out.Decision
	if out.ID != 0 || got.Mode != risk.Expired || got.Reason != "NO_EXECUTABLE_ROUTE" || !got.Alarm || got.Sendable.Sign() != 0 || got.Allows(units(t, "0.01").Neg()) || !got.Allows(units(t, "0.01")) {
		t.Fatalf("expired short must reject added exposure when stock is insufficient: %+v", got)
	}
	expect(t, d.b, `(SELECT count(*)=1 FROM hedge_blocks b JOIN risk_actions a ON a.id=b.action_id
 JOIN positions p ON p.control_id=a.id WHERE a.reason=b.reason AND p.reason=a.reason
 AND a.detail->>'sendable'='0' AND a.detail @> '{"alarm":true,"block_buy":false,"block_sell":true}'::jsonb)
 AND NOT EXISTS(SELECT FROM hedge_plans) AND NOT EXISTS(SELECT FROM hedge_holds)`)
	p := riskCheck(t, d.b, btcRisk, "-0.08", "100", "0")
	in := r.Risk
	in.Position, in.At = p, got.At
	if again, err := risk.Decide(in); err != nil || again.Allows(units(t, "0.01").Neg()) {
		t.Fatal("a quote check alone cleared the execution block", again, err)
	}
	// New verified inventory allows a real plan to replace the failed attempt.
	j := postgres.Journal{Entity: "issuer", Kind: "CAPITAL", Reference: "refill", Purpose: "fixture", Actor: "operator", Lines: []postgres.Entry{
		{Account: "inventory", Currency: "USDT", Side: "D", Amount: "25"}, {Account: "capital", Currency: "USDT", Side: "C", Amount: "25"}}}
	apply(ctx, d.b, post(j)).check(t, nil, false)
	var now time.Time
	requireOK(t, d.b.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now))
	s := postgres.Stock{Entity: "issuer", Venue: "alpha", Account: "demo", LedgerKey: "inventory", Asset: "USDT", Available: units(t, "30"), Observed: now, Expires: now.Add(time.Minute)}
	apply(ctx, d.b, stockChange(s, 1)).check(t, nil, false)
	apply(ctx, d.b, reserveHedge(r, &out)).check(t, nil, false)
	if out.ID == 0 || out.Reason != "ELIGIBLE" || out.Decision.BlockSell || out.Decision.Alarm {
		t.Fatal("replan", out)
	}
	expect(t, d.a, "(SELECT count(*)=1 FROM hedge_plans) AND (SELECT count(*)=1 FROM hedge_blocks)")
}
