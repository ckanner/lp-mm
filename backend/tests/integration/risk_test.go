//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/legs"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/jackc/pgx/v5"
)

var riskAt = time.Unix(2000, 0).UTC()
var btcRisk = risk.Key{Entity: "issuer", Instrument: "BTC/USDT"}

func riskSchema(t *testing.T) (*database, string, string) {
	t.Helper()
	d, _, _ := marketSchema(t)
	up, down := extendSchema(t, d, "00008_risk")
	return d, up, down
}
func riskWindow(k risk.Key) risk.Window {
	return risk.Window{Key: k, Revision: 5, LongWait: 30 * time.Second, ShortWait: 45 * time.Second}
}
func riskUnits(t *testing.T, text string) amount.Decimal {
	t.Helper()
	d, err := amount.ParseSigned(text, amount.MaxScale)
	requireOK(t, err)
	return d
}
func riskFill(t *testing.T, k risk.Key, id int64, q, price string, sec int) risk.Fill {
	return risk.Fill{Key: k, ID: id, Quantity: riskUnits(t, q), Price: units(t, price), Window: riskWindow(k), At: riskAt.Add(time.Duration(sec) * time.Second)}
}
func riskPost(x risk.Fill) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.ApplyExecution(ctx, x)
	}
}
func riskCase(t *testing.T, k risk.Key, sec int) risk.Input {
	return risk.Input{Position: risk.Position{Key: k}, Config: risk.Config{Revision: 4, BandsSet: true,
		Long:    risk.Limit{Band: units(t, "0.1"), MaxQuantity: units(t, "5"), MaxUSD: units(t, "100")},
		Short:   risk.Limit{Band: units(t, "0.1"), MaxQuantity: units(t, "5"), MaxUSD: units(t, "100")},
		Minimum: units(t, "0.01"), MaxGrossUSD: units(t, "150"), MaxLossUSD: units(t, "1"),
		NormalTolerance: units(t, "0.01"), ForcedTolerance: units(t, "0.04"), MaxExcess: 10 * time.Second},
		At: riskAt.Add(time.Duration(sec) * time.Second), Bid: units(t, "99"), Ask: units(t, "101"), VenueAvailable: true,
		USDPerBase: flat(t, "100"), USDPerQuote: units(t, "1")}
}

// flat is a market without a spread.
func flat(t *testing.T, v string) risk.Mark {
	t.Helper()
	return risk.Mark{Long: units(t, v), Short: units(t, v), Source: "fixture", Version: 1, At: time.Unix(1, 0)}
}
func riskRun(in risk.Input, marks map[string]risk.Mark, out *risk.Decision) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		p, err := f.LockPosition(ctx, in.Position.Key)
		if err != nil {
			return postgres.Result{}, err
		}
		in.Position = p
		d, err := f.EvaluateRisk(ctx, in, marks)
		*out = d
		return postgres.Result{ID: d.ControlID}, err
	}
}
func riskCheck(t *testing.T, conn *pgx.Conn, k risk.Key, net, average, realized string) risk.Position {
	t.Helper()
	c, err := postgres.New(conn).RebuildRisk(t.Context(), k)
	if err != nil || !c.Matches || c.Rebuilt.Net != riskUnits(t, net) || c.Stored.Average != riskUnits(t, average) || c.Rebuilt.Realized != riskUnits(t, realized) {
		t.Fatal(c, err)
	}
	return c.Stored
}

func TestRiskCrossReplayAndRebuild(t *testing.T) {
	d, up, down := riskSchema(t)
	ctx := t.Context()
	requireOK(t, d.migrate(ctx, down))
	expect(t, d.b, "to_regclass('positions') IS NULL AND to_regclass('ledger_accounts') IS NOT NULL")
	requireOK(t, d.migrate(ctx, up))
	x := riskFill(t, btcRisk, 1, "0.3", "100", 0)
	x.Fee, x.FeeCurrency = units(t, "0.01"), "USDT"
	y := riskFill(t, btcRisk, 2, "-0.5", "110", 1)
	y.Fee, y.FeeCurrency = units(t, "0.000000000000000001"), "BTC"
	apply(ctx, d.a, riskPost(x)).check(t, nil, false)
	id, waiter := d.contend(t, riskPost(y), riskPost(y), false)
	if waiter.check(t, nil, true) != id {
		t.Fatal("second realization")
	}
	p := riskCheck(t, d.a, btcRisk, "-0.2", "110", "3")
	if len(p.Lots) != 1 || p.Lots[0].EventID != id || p.Lots[0].Quantity != units(t, "0.2") || !p.Lots[0].DueAt.Equal(riskAt.Add(46*time.Second)) {
		t.Fatal(p)
	}
	expect(t, d.b, `(SELECT count(*) FROM risk_events)=2 AND (SELECT count(*) FROM risk_legs)=2 AND
 (SELECT total FROM position_fees WHERE fee_currency='BTC')=0.000000000000000001 AND
 (SELECT total FROM position_fees WHERE fee_currency='USDT')=0.01`)
	y.FeeCurrency = "ETH"
	apply(ctx, d.a, riskPost(y)).check(t, postgres.ErrConflict, false)
	y.Entity, y.Window = "neighbor", risk.Window{}
	apply(ctx, d.a, riskPost(y)).check(t, nil, false)
	riskCheck(t, d.a, y.Key, "-0.5", "110", "0")
	for _, sql := range []string{"UPDATE risk_events SET reference='fake'", "DELETE FROM risk_legs"} {
		_, err := d.a.Exec(ctx, sql)
		code(t, err, "LP003")
	}
	code(t, d.migrate(ctx, down), "LP007")
	execute(t, d.a, "UPDATE positions SET realized=4 WHERE entity_id='issuer'")
	bad, err := postgres.New(d.b).RebuildRisk(ctx, btcRisk)
	if err != nil || bad.Matches || bad.Rebuilt.Realized != units(t, "3") || bad.Stored.Realized != units(t, "4") {
		t.Fatal(bad, err)
	}
}

// The band was approved at an older price. Now it is worth more than its dollar
// limit: the desk hears about it and keeps the hedge that reduces the position.
func TestRiskBandAboveDollarLimit(t *testing.T) {
	d, _ := opsSchema(t)
	in, fill := riskCase(t, btcRisk, 1), riskFill(t, btcRisk, 1, "0.35", "100", 0)
	in.At = orderClock(t, d)
	fill.At = in.At
	apply(t.Context(), d.a, riskPost(fill)).check(t, nil, false)
	in.Config.Long.MaxUSD = units(t, "7")
	var got risk.Decision
	apply(t.Context(), d.a, riskRun(in, nil, &got)).check(t, nil, false)
	if !got.BandTightened || !got.Alarm || !got.BlockBuy || got.BlockSell || got.Target != riskUnits(t, "-0.28") || got.Sendable != riskUnits(t, "-0.28") {
		t.Fatal(got)
	}
	expect(t, d.b, `(SELECT detail @> '{"band_tightened":true,"alarm":true,"long_band":"0.07","short_band":"0.1","long_usd":"7"}' FROM risk_actions ORDER BY id DESC LIMIT 1)`)
	view := opsGet(t, d, netReader(btcRisk.Entity), ops.Query{Resource: "risk"}, "").(ops.Risk)
	if len(view.Positions) != 1 || view.Positions[0].Band == nil || *view.Positions[0].Band != "0.07" || len(view.Alerts) != 1 || view.Alerts[0].Text != "ELIGIBLE，持仓带已按美元上限收紧" {
		t.Fatal("operations do not see the tightened band", view.Positions, view.Alerts)
	}
}

func riskCustomer(t *testing.T, side string, fx bool) legs.Allocation {
	t.Helper()
	p := catalog.Plan{Key: catalog.Key{Entity: btcRisk.Entity, Institution: "A", Pair: btcRisk.Instrument}, Revision: 2, Spot: btcRisk.Instrument,
		QuantityScale: 2, PriceScale: 2, AmountScale: 2}
	ref := func(symbol, rate string) pricing.Reference {
		return pricing.Reference{Source: market.Source{Pair: symbol, Venue: "fixture"}, Session: 1, Version: 1, PolicyRevision: 3, Rate: pricing.Ratio(rate)}
	}
	tier := pricing.Level{Price: units(t, "100"), Quantity: units(t, "0.2"), Amount: units(t, "20"), Spot: ref(p.Spot, "100")}
	if fx {
		p.Pair, p.FX, p.FXOp, p.AnchorAsset, p.AnchorRate, p.FiatRevision = "BTC/EUR", "EUR/USD", catalog.Divide, "USDT", units(t, "1"), 4
		tier.Price, tier.Amount, tier.Spot, tier.FX = units(t, "62562.5"), units(t, "12512.5"), ref(p.Spot, "70000"), ref(p.FX, "28/25")
	}
	a, err := legs.Split(p, side, tier, tier.Quantity)
	requireOK(t, err)
	return a
}
func riskTrade(ref string, a legs.Allocation, w ...risk.Window) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.ApplyRisk(ctx, ref, a, riskAt, w...)
	}
}

func TestRiskNetCustomerAndIndependentLegs(t *testing.T) {
	d, _, _ := riskSchema(t)
	ctx := t.Context()
	a, b := riskCustomer(t, pricing.Buy, false), riskCustomer(t, pricing.Sell, false)
	b.Plan.Institution = "B"
	apply(ctx, d.a, riskTrade("1", a)).check(t, nil, false)
	apply(ctx, d.a, riskTrade("2", b)).check(t, nil, false)
	riskCheck(t, d.a, btcRisk, "0", "0", "0")
	var got risk.Decision
	apply(ctx, d.b, riskRun(riskCase(t, btcRisk, 1), nil, &got)).check(t, nil, false)
	if got.Sendable.Sign() != 0 || got.Reason != "FLAT" {
		t.Fatal(got)
	}
	expect(t, d.a, "(SELECT count(*) FROM risk_events)=2 AND (SELECT count(*) FROM venue_orders)=0")
	eur := risk.Key{Entity: btcRisk.Entity, Instrument: "EUR/USD"}
	fx := riskCustomer(t, pricing.Buy, true)
	first := riskTrade("3", fx, riskWindow(eur), riskWindow(btcRisk))
	id := apply(ctx, d.a, first).check(t, nil, false)
	if apply(ctx, d.b, riskTrade("3", fx, riskWindow(btcRisk), riskWindow(eur))).check(t, nil, true) != id {
		t.Fatal("window order affected replay")
	}
	apply(ctx, d.a, riskTrade("3", fx)).check(t, postgres.ErrConflict, false)
	riskCheck(t, d.b, btcRisk, "-0.2", "70000", "0")
	apply(ctx, d.a, riskPost(riskFill(t, eur, 3, "-12512.5", "1.12", 2))).check(t, nil, false)
	riskCheck(t, d.b, eur, "0", "0", "14")
	riskCheck(t, d.b, btcRisk, "-0.2", "70000", "0")
	expect(t, d.a, "(SELECT count(*) FROM risk_legs WHERE event_id=$1)=2 AND (SELECT count(*) FROM positions WHERE net<>0)=1", id)
	execute(t, d.a, `CREATE FUNCTION fail_fx() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.instrument='EUR/USD' THEN RAISE EXCEPTION 'fail after first leg' USING ERRCODE='LP005'; END IF; RETURN NEW; END $$;
 CREATE TRIGGER fail_fx BEFORE INSERT ON risk_legs FOR EACH ROW EXECUTE FUNCTION fail_fx();`)
	apply(ctx, d.a, riskTrade("4", fx)).check(t, postgres.ErrConflict, false)
	expect(t, d.b, "NOT EXISTS(SELECT FROM risk_events WHERE reference='4')")
	riskCheck(t, d.b, btcRisk, "-0.2", "70000", "0")
}

func TestRiskPortfolioSerialization(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		d, _, _ := riskSchema(t)
		eth := risk.Key{Entity: btcRisk.Entity, Instrument: "ETH/USDT"}
		x := riskFill(t, btcRisk, 1, "0.8", "100", 0)
		y := riskFill(t, eth, 2, "-0.7", "100", 0)
		var decision risk.Decision
		marks := map[string]risk.Mark{btcRisk.Instrument: flat(t, "100")}
		second := func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
			if _, err := f.ApplyExecution(ctx, y); err != nil {
				return postgres.Result{}, err
			}
			return riskRun(riskCase(t, eth, 1), marks, &decision)(ctx, f)
		}
		_, out := d.contend(t, riskPost(x), second, rollback)
		out.check(t, nil, false)
		if decision.BlockSell == rollback || decision.BlockBuy || decision.Alarm == rollback {
			t.Fatal(rollback, decision)
		}
		riskCheck(t, d.a, eth, "-0.7", "100", "0")
		if !rollback {
			in := riskCase(t, btcRisk, 2)
			apply(t.Context(), d.a, riskRun(in, nil, &decision)).check(t, risk.ErrUnpriced, false)
			apply(t.Context(), d.a, riskRun(in, map[string]risk.Mark{eth.Instrument: flat(t, "100")}, &decision)).check(t, nil, false)
			if !decision.BlockBuy || decision.BlockSell || !decision.Alarm {
				t.Fatal(decision)
			}
			expect(t, d.a, "(SELECT count(*) FROM risk_actions WHERE detail->>'other_usd' IN ('70','80'))=2")
		}
	}
}
func TestRiskStopAndApproval(t *testing.T) {
	d, _, _ := riskSchema(t)
	ctx := t.Context()
	apply(ctx, d.a, riskPost(riskFill(t, btcRisk, 1, "0.5", "100", 0))).check(t, nil, false)
	in := riskCase(t, btcRisk, 1)
	in.Bid = units(t, "98")
	var got risk.Decision
	apply(ctx, d.a, riskRun(in, nil, &got)).check(t, nil, false)
	if !got.StopLatched || got.Mode != risk.Stop || got.Sendable != riskUnits(t, "-0.5") {
		t.Fatal(got)
	}
	p := riskCheck(t, d.a, btcRisk, "0.5", "100", "0")
	restore := func(expected risk.Position, authorized bool) operation {
		return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
			return f.RestoreRisk(ctx, expected, "lead", authorized, riskAt.Add(3*time.Second))
		}
	}
	apply(ctx, d.a, restore(p, false)).check(t, postgres.ErrInvalid, false)
	in = riskCase(t, btcRisk, 2)
	apply(ctx, d.a, riskRun(in, nil, &got)).check(t, nil, false)
	if !got.StopLatched || got.Mode != risk.Stop {
		t.Fatal("self-cleared stop", got)
	}
	apply(ctx, d.a, restore(p, true)).check(t, postgres.ErrConflict, false)
	p = riskCheck(t, d.b, btcRisk, "0.5", "100", "0")
	_, waiter := d.contend(t, restore(p, true), restore(p, true), false)
	waiter.check(t, postgres.ErrConflict, false)
	apply(ctx, d.a, riskRun(in, nil, &got)).check(t, postgres.ErrConflict, false)
	in.At = riskAt.Add(4 * time.Second)
	stale := in
	stale.Config.Revision--
	apply(ctx, d.b, riskRun(stale, nil, &got)).check(t, postgres.ErrConflict, false)
	expect(t, d.b, "(SELECT config_revision=4 FROM risk_actions WHERE reason='STOP_RESTORED') AND NOT EXISTS(SELECT FROM risk_actions WHERE config_revision=3)")
	apply(ctx, d.a, riskRun(in, nil, &got)).check(t, nil, false)
	if got.StopLatched || got.Mode != risk.Normal || got.Sendable != riskUnits(t, "-0.4") {
		t.Fatal(got)
	}
	expect(t, d.b, "(SELECT count(*) FROM risk_actions WHERE reason='STOP_RESTORED' AND actor='lead')=1")
	_, err := d.a.Exec(ctx, "DELETE FROM risk_actions")
	code(t, err, "LP003")
}

func riskBeforeCrash(t *testing.T, d *database) {
	t.Helper()
	ctx := t.Context()
	extendSchema(t, d, "00008_risk")
	apply(ctx, d.a, riskPost(riskFill(t, btcRisk, 1, "0.08", "100", 0))).check(t, nil, false)
	apply(ctx, d.a, riskPost(riskFill(t, btcRisk, 2, "-0.03", "100", 20))).check(t, nil, false)
	var got risk.Decision
	in := riskCase(t, btcRisk, 29)
	in.Pending.Sell = units(t, "0.02")
	apply(ctx, d.a, riskRun(in, nil, &got)).check(t, nil, false)
	if !got.DueAt.Equal(riskAt.Add(30*time.Second)) || got.Sendable.Sign() != 0 {
		t.Fatal(got)
	}
}
func riskAfterCrash(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	ctx := t.Context()
	due := riskAt.Add(30 * time.Second)
	s := postgres.New(conn)
	page, err := s.DueRisk(ctx, btcRisk.Entity, risk.TradingDesk, due.Add(-time.Microsecond), postgres.RiskWake{}, 2)
	if err != nil || len(page) != 0 {
		t.Fatal(page, err)
	}
	page, err = s.DueRisk(ctx, btcRisk.Entity, risk.TradingDesk, due, postgres.RiskWake{}, 2)
	if err != nil || len(page) != 1 || page[0].Key != btcRisk || !page[0].At.Equal(due) {
		t.Fatal(page, err)
	}
	more, err := s.DueRisk(ctx, btcRisk.Entity, risk.TradingDesk, due, page[0], 2)
	if err != nil || len(more) != 0 {
		t.Fatal(more, err)
	}
	p := riskCheck(t, conn, btcRisk, "0.05", "100", "0")
	if len(p.Lots) != 1 || !p.Lots[0].OpenedAt.Equal(riskAt) || !p.Lots[0].DueAt.Equal(due) {
		t.Fatal(p)
	}
	var got risk.Decision
	in := riskCase(t, btcRisk, 30)
	in.Pending.Sell = units(t, "0.02")
	apply(ctx, conn, riskRun(in, nil, &got)).check(t, nil, false)
	if got.Sendable != riskUnits(t, "-0.03") || got.Mode != risk.Expired || !got.DueAt.Equal(due) {
		t.Fatal(got)
	}
	in.VenueAvailable = false
	in.At = due.Add(time.Second)
	apply(ctx, conn, riskRun(in, nil, &got)).check(t, nil, false)
	if got.Sendable.Sign() != 0 || got.Reason != "NO_MARKET" || !got.Alarm || !got.BlockBuy || !got.DueAt.Equal(due) {
		t.Fatal(got)
	}
	expect(t, conn, "(SELECT count(*) FROM risk_actions WHERE reason='NO_MARKET' AND detail->>'sendable'='0' AND (detail->>'due_us')::bigint=$1 AND at_us=$2)=1", due.UnixMicro(), in.At.UnixMicro())
}
func TestRiskWakeRecovery(t *testing.T) {
	d, _, _ := marketSchema(t)
	riskBeforeCrash(t, d)
	riskAfterCrash(t, d.b)
}
