package postgres

import (
	"io"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	"github.com/jackc/pgx/v5"
)

func untilStep(steps []sqlStep, key string) []sqlStep {
	i := slices.IndexFunc(steps, func(x sqlStep) bool { return x.name == key })
	return slices.Clone(steps[:i])
}

// A successful policy append must re-read the active clearing path after
// any wait on the registry guard. Other board edits use a single write.
func policyWrite(steps []sqlStep, name string) []sqlStep {
	steps = append(steps, countOf(name, 1))
	if name == "AddTradingPolicy" {
		steps = append(steps, rowOf("TradingPolicy", int64(2), []byte("{}")))
	}
	return steps
}

func TestOrderUnitGate(t *testing.T) {
	ctx := t.Context()
	m := orderFixture(t)
	k := catalog.Key{Entity: m.scope.Entity, Institution: m.scope.Institution, Pair: m.req.Pair}
	p := m.policy
	write := func(f *Facts) error {
		_, e := f.PutTradingPolicy(ctx, k, m.scope.Subject, p, 1, m.scope.Actor)
		return e
	}
	runSQL(t, policyWrite(nil, "AddTradingPolicy"), write, nil)
	runSQL(t, []sqlStep{countOf("AddTradingPolicy", 0)}, write, ErrConflict)
	runSQL(t, []sqlStep{sqlError("AddTradingPolicy", io.EOF)}, write, io.EOF)
	runSQL(t, []sqlStep{countOf("AddTradingPolicy", 1), sqlError("TradingPolicy", pgx.ErrNoRows)}, write, ErrConflict)
	runSQL(t, []sqlStep{countOf("AddTradingPolicy", 1), sqlError("TradingPolicy", io.EOF)}, write, io.EOF)
	p.TTL = 0
	runSQL(t, nil, write, orders.ErrInvalid)
	m.scope.Actor = ""
	runSQL(t, nil, write, ErrInvalid)
	quote := func(f *Facts) error { _, e := f.RequestQuote(ctx, m.scope, m.req); return e }
	runSQL(t, nil, quote, orders.ErrForbidden)
	m = orderFixture(t)
	steps := m.gates()
	bad := func(step sqlStep, want error) {
		t.Helper()
		orderRun(t, append(untilStep(steps, step.name), step), quote, want)
	}
	bad(rowOf("TradingPolicy", int64(1), []byte("{}")), orders.ErrInvalid)
	bad(rowOf("TradingPolicy", int64(1), []byte("!")), ErrInvalid)
	bad(rowOf("CurrentInstrument", int64(1), []byte("!"), int64(0), false, orderUS), ErrInvalid)
	bad(stateStep(2, true), orders.ErrUnavailable)
	bad(rowOf("SettlementHeld", int64(1)), orders.ErrLimit)
	m.req.Pair = "xxx"
	runSQL(t, nil, quote, orders.ErrInvalid)
	m.req.Pair = k.Pair
	m.req.Quantity = "-1"
	orderRun(t, steps, quote, orders.ErrInvalid)
	m.req.Quantity = "1"
	expired := slices.Clone(steps)
	i := len(steps) - 6
	if expired[i].name != "ReadBusinessDay" {
		t.Fatal(expired[i])
	}
	obs := m.scope.Observations["USDT"]
	obs.Until = sampleTime.Add(time.Second)
	m.scope.Observations["USDT"] = obs
	expired[i] = rowOf("ReadBusinessDay", obs.Until.UnixMicro(), "2026-12-12", "0")
	orderRun(t, expired[:i+2], quote, orders.ErrUnavailable)
	obs.At = obs.Until
	m.scope.Observations["USDT"] = obs
	orderRun(t, untilStep(steps, riskEnsure), quote, orders.ErrUnavailable)
	m = orderFixture(t)
	m.scope.Controls = nil
	orderRun(t, steps[:len(steps)-1], quote, orders.ErrUnavailable)
	m = orderFixture(t)
	for _, missing := range []string{"LockHedgeSource", "LockTradingStock", "ReadMarketBook", "HedgeFreeStock"} {
		i := slices.IndexFunc(steps, func(x sqlStep) bool { return x.name == missing })
		j := slices.IndexFunc(steps, func(x sqlStep) bool { return x.name == "ReadMarketBook" })
		var tail []sqlStep
		if i < j {
			tail = steps[j-3 : j]
		}
		run := slices.Concat(steps[:i], []sqlStep{sqlError(missing, pgx.ErrNoRows)}, tail, steps[len(steps)-1:])
		orderRun(t, run, quote, orders.ErrUnavailable)
	}
	m.policy.Routes = append(m.policy.Routes, orders.Route{Venue: "offline", Pair: k.Pair, Account: "demo", Inventory: "stock"})
	orderRun(t, append(m.gates(), rowOf("CreateQuote", "Q2"), countOf("OrderAudit", 1)), quote, nil)
	m.req.Pair = "BTC/USD"
	m.product.Settlement.PermitAnchor = true
	m.product.Settlement.Rate, m.product.Settlement.Lower, m.product.Settlement.Upper = "1", "0.98", "1.02"
	m.policy.Valuation.From = "USD"
	steps = m.gates()
	steps[2].values[2] = int64(1)
	steps[2].values[3] = true
	leading := untilStep(steps, "ReadMarketBook")
	orderRun(t, append(leading, sqlError("CurrentUSD", io.EOF)), quote, io.EOF)
	orderRun(t, append(leading, rowOf("CurrentUSD", "-NaN")), quote, ErrInvalid)
	orderRun(t, slices.Concat(leading, []sqlStep{rowOf("CurrentUSD", "0")}, steps[len(leading):], []sqlStep{rowOf("CreateQuote", "Q3"), countOf("OrderAudit", 1)}), quote, nil)
	if orderError(catalog.ErrClosed) != orders.ErrClosed || orderError(ErrExpired) != orders.ErrExpired || orderError(ErrCapacity) != orders.ErrLimit {
		t.Fatal("public reason mapping")
	}
}
func TestOrderUnitBroker(t *testing.T) {
	m := orderFixture(t)
	src := market.Source{Venue: "broker", Pair: "EUR/USD"}
	r := liveRoute{source: src, session: 7}
	var b []market.Snapshot
	read := func(f *Facts) error {
		var e error
		b, e = f.readBooks(t.Context(), m.scope, []liveRoute{r}, sampleTime)
		return e
	}
	runSQL(t, []sqlStep{orderBook()}, read, nil)
	if len(b) > 0 {
		t.Fatal("missing margin")
	}
	m.scope.BrokerLimits = map[market.Source]orders.BrokerLimit{src: {At: sampleTime, Until: sampleTime.Add(time.Minute), Base: decimalValue(t, "2"), Quote: decimalValue(t, "100")}}
	runSQL(t, []sqlStep{orderBook()}, read, nil)
	if len(b) != 1 || b[0].Bids[0].Quantity.String() != "2" {
		t.Fatal(b)
	}
	r.quote = true
	runSQL(t, []sqlStep{orderBook()}, read, nil)
	if len(b) != 1 || b[0].Asks[0].Quantity.String() != "1" {
		t.Fatal(b)
	}
}
func TestOrderUnitAdjust(t *testing.T) {
	m := orderFixture(t)
	x := orders.Override{QuoteID: "Q1", Price: "100.05", Quantity: "1", Reason: "reviewed"}
	var q orders.Quote
	apply := func(f *Facts) error { var e error; q, e = f.AdjustQuote(t.Context(), m.scope, x); return e }
	runSQL(t, nil, apply, orders.ErrForbidden)
	m.scope.Channel, m.scope.CanAdjust = orders.Trader, true
	x.Reason = "\n"
	runSQL(t, nil, apply, orders.ErrInvalid)
	x.Reason = "reviewed"
	runSQL(t, []sqlStep{sqlError("LockQuoteUsage", pgx.ErrNoRows)}, apply, orders.ErrMissing)
	steps := slices.Concat(m.terms(), m.gates())
	orderRun(t, append(steps, rowOf("CreateQuote", "Q2"), countOf("OrderAudit", 1)), apply, nil)
	if q.QuoteID != "Q2" || q.Levels[0].Price != "100.05" || q.ExpiresAt.UnixMicro() != orderUS+10000000 {
		t.Fatal(q)
	}
	x.Price = "99.99"
	orderRun(t, steps, apply, orders.ErrLimit)
	x.Price = "100.05"
	x.Quantity = "0"
	orderRun(t, steps, apply, orders.ErrInvalid)
	x.Quantity = "1"
	steps[1].values[9] = "0.1"
	orderRun(t, steps, apply, orders.ErrLimit)
	steps[1].values[8] = true
	orderRun(t, steps, apply, orders.ErrForbidden)
	m.level.UnitCost = "99"
	x.Price = "99.99"
	orderRun(t, slices.Concat(m.terms(), m.gates()), apply, orders.ErrLimit)
	m.req.Side = pricing.Sell
	m.level.Price, m.level.Amount, m.level.UnitCost = decimalValue(t, "98.9"), decimalValue(t, "98.9"), "99"
	x.Price, x.Quantity = "98.7", "0.0001012"
	orderRun(t, slices.Concat(m.terms(), m.gates()), apply, orders.ErrInvalid)
}
func TestOrderUnitCommitGuards(t *testing.T) {
	before := lockedTerms{Terms: orders.Terms{ExpiresAt: sampleTime}}
	after := orderGate{Gate: orders.Gate{At: sampleTime}}
	if e := before.matches(after); e != orders.ErrExpired {
		t.Fatalf("spent entire lifetime waiting for the lock: %v", e)
	}
	m := orderFixture(t)
	place := func(f *Facts) error { _, e := f.PlaceOrder(t.Context(), m.scope, m.intent); return e }
	steps := m.steps()
	gate := untilStep(steps, "ClaimCustomerTrade")
	gate[2].values[12] = orderUS + 10000000
	orderRun(t, gate[:3], place, orders.ErrExpired)
	gate[2].values[12] = orderUS - 1
	gate[2].values[6] = orderUS
	orderRun(t, gate, place, orders.ErrExpired)
	gate[2].values[6] = orderUS + 10000000
	gate[2].values[3] = int64(2)
	orderRun(t, gate, place, orders.ErrUnavailable)
	gate[2].values[3] = int64(1)
	gate[2].values[8] = true
	orderRun(t, gate, place, orders.ErrForbidden)
	gate[2].values[8] = false
	m.intent.Quantity = "0"
	orderRun(t, gate, place, orders.ErrInvalid)
	m.intent.Quantity = "1"
	old := m.scope.Controls[m.req.Pair]
	blocked := old
	blocked.Config.Short.MaxQuantity = decimalValue(t, "0.5")
	m.scope.Controls[m.req.Pair] = blocked
	orderRun(t, gate, place, orders.ErrLimit)
	m.scope.Controls[m.req.Pair] = old
	for _, pair := range [][2]string{{"BeginBudget", "ExistingBudget"}, {"AddRiskEvent", "ReplayRiskEvent"}, {"ClaimJournal", "MatchJournal"}} {
		orderRun(t, append(untilStep(steps, pair[0]), sqlError(pair[0], pgx.ErrNoRows), rowOf(pair[1], int64(1))), place, ErrConflict)
	}
	orderRun(t, append(untilStep(steps, "DecisionHold"), rowOf("DecisionHold", int64(4), orderUS-1)), place, orders.ErrUnavailable)
	orderRun(t, append(untilStep(steps, "DecisionHold"), rowOf("DecisionHold", int64(4), orderUS+1000000)), place, orders.ErrUnavailable)
	orderRun(t, append(untilStep(steps, "ConsumeQuote"), sqlError("ConsumeQuote", pgx.ErrNoRows)), place, orders.ErrExpired)
	orderRun(t, append(steps[:len(steps)-3:len(steps)-3], stateStep(3, false)), place, orders.ErrUnavailable)
	old.Until = sampleTime.Add(time.Microsecond)
	m.scope.Controls[m.req.Pair] = old
	orderRun(t, append(untilStep(steps, "DecisionHold"), rowOf("DecisionHold", int64(4), orderUS+1), rowOf("ConsumeQuote", int64(2))), place, orders.ErrUnavailable)
}

func TestOrderDecisionClock(t *testing.T) {
	m := orderFixture(t)
	place := func(f *Facts) error { _, e := f.PlaceOrder(t.Context(), m.scope, m.intent); return e }
	m.product.Hours = catalog.Calendar{Sessions: []catalog.Window{{Start: orderUS, End: orderUS + 1}}}
	steps := m.steps()
	orderRun(t, append(untilStep(steps, "DecisionHold"), rowOf("DecisionHold", int64(4), orderUS+1)), place, orders.ErrClosed)
	orderRun(t, m.steps(), place, nil)
	m = orderFixture(t)
	steps = m.steps()
	steps[slices.IndexFunc(steps, func(s sqlStep) bool { return s.name == "HedgeFreeStock" })].values[1] = orderUS + 1
	orderRun(t, append(untilStep(steps, "DecisionHold"), rowOf("DecisionHold", int64(4), orderUS+1)), place, orders.ErrUnavailable)
}

func TestOrderBrokerDepthExpiry(t *testing.T) {
	m := orderFixture(t)
	r := liveRoute{source: market.Source{Venue: "broker", Pair: "EUR/USD"}, session: 7}
	until := sampleTime.Add(time.Microsecond)
	m.scope.BrokerLimits = map[market.Source]orders.BrokerLimit{r.source: {At: sampleTime, Until: until, Base: decimalValue(t, "2")}}
	runSQL(t, []sqlStep{orderBook()}, func(f *Facts) error {
		b, e := f.readBooks(t.Context(), m.scope, []liveRoute{r}, sampleTime)
		if len(b) != 1 || !b[0].ValidUntil.Equal(until) {
			t.Fatal("broker limit must expire even while the book remains valid", b)
		}
		return e
	}, nil)
}
