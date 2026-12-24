package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/legs"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/jackc/pgx/v5"
)

type orderTx struct{ *scriptTx }

func (tx *orderTx) BeginTx(ctx context.Context, o pgx.TxOptions) (pgx.Tx, error) {
	_, err := tx.fakeTx.BeginTx(ctx, o)
	return tx, err
}
func (tx *orderTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	s := tx.next(sql, args)
	rows := &riskRows{}
	if len(s.values) != 0 {
		rows.data = s.values[0].([][]any)
	}
	return rows, s.err
}
func orderRun(t *testing.T, steps []sqlStep, fn transactionCase, want error) {
	t.Helper()
	tx := &orderTx{&scriptTx{fakeTx: &fakeTx{t: t}, script: steps}}
	for _, k := range steps {
		tx.steps = append(tx.steps, k.step)
	}
	err := New(tx).WithinFacts(t.Context(), fn)
	if !errors.Is(err, want) || len(tx.script) != 0 || tx.begin != 1 || tx.commit+tx.rollback != 1 || (tx.commit == 1) != (want == nil) {
		t.Fatalf("want %v, got %v, SQL left %d (%v), commit %d rollback %d", want, err, len(tx.script), tx.steps, tx.commit, tx.rollback)
	}
}
func orderInterrupt(t *testing.T, steps []sqlStep, fn transactionCase) {
	t.Helper()
	for i, k := range steps {
		t.Run(fmt.Sprintf("%d-%s", i, k.name), func(t *testing.T) {
			orderRun(t, append(slices.Clone(steps[:i]), sqlError(k.name, io.EOF)), fn, io.EOF)
		})
	}
}

type orderMock struct {
	scope   orders.Scope
	policy  orders.Policy
	product catalog.Product
	req     orders.Request
	intent  orders.Intent
	source  market.Source
	level   pricing.Level
}

var orderUS = sampleTime.UnixMicro()
var nextHour = sampleTime.Add(time.Hour).UnixMicro()

func orderFixture(t *testing.T) orderMock {
	t.Helper()
	b, _, _ := marketExample()
	k := b.Source
	p := catalog.Product{Enabled: true, PrecisionSet: true, Spot: k.Pair, QuantityScale: 8, PriceScale: 2, AmountScale: 2, Hours: catalog.Calendar{Always: true},
		Settlement: catalog.Stable{Asset: "USDT", Approved: true, SettlementApproved: true, Source: "observed", HoldingLimit: "300000"}}
	in := riskInput(t)
	c := orders.Control{At: sampleTime, Until: sampleTime.Add(time.Hour), Config: in.Config, USDPerBase: in.USDPerBase, USDPerQuote: in.USDPerQuote,
		Window: risk.Window{Key: in.Position.Key, Revision: 1, ShortWait: time.Minute, LongWait: time.Minute}}
	s := orders.Scope{Entity: "desk", Institution: "client", Subject: "client", Actor: "user", Channel: orders.Customer, AuthorizationRevision: 1,
		CanQuote: true, CanTrade: true, CanRead: true, CanExport: true, Live: map[market.Source]int64{k: 7}, Controls: map[string]orders.Control{k.Pair: c},
		Observations: map[string]catalog.Observation{"USDT": {Entity: "desk", Asset: "USDT", Source: "observed", At: sampleTime, Until: c.Until,
			InventoryKnown: true, Inventory: decimalValue(t, "200000"), Price: decimalValue(t, "1"), High: decimalValue(t, "1"), Origin: "kraken", Version: 1}}}
	policy := orders.Policy{ClientAccount: "settle", TradingAccount: "trading", GlobalBPS: "10", ManualBPS: "30", LongUSD: "200000", ShortUSD: "200000",
		TTL: 30 * time.Second, SettleWithin: 24 * time.Hour, Tiers: []orders.Tier{{Through: "1", ExtraBPS: "0"}},
		Routes:    []orders.Route{{Venue: k.Venue, Pair: k.Pair, Account: "demo", Inventory: "inventory"}},
		Valuation: capacity.Valuation{From: "USDT", Into: "USD", Rate: "1", Revision: 1, FromUS: 1, UntilUS: nextHour}}
	level := pricing.Level{Quantity: decimalValue(t, "1"), Price: decimalValue(t, "100.1"), Amount: decimalValue(t, "100.1"), BaseBPS: decimalValue(t, "10"), UnitCost: "100",
		Spot: pricing.Reference{Source: k, Origin: "kraken", Session: 7, Version: 30, PolicyRevision: 10, At: sampleTime, ValidUntil: sampleTime.Add(time.Second), Rate: "100"}}
	return orderMock{s, policy, p, orders.Request{Pair: k.Pair, Side: "BUY", Quantity: "1"}, orders.Intent{ClientOrderID: "C1", QuoteID: "Q1", Quantity: "1", SeenPrice: "100.1"}, k, level}
}
func orderBudget() []sqlStep {
	cfg := capacity.Policy{Mode: capacity.Credit, Currency: "USD", CreditLine: "1000", Absolute: "1000", Near: "900", FromUS: 1, UntilUS: nextHour}
	return []sqlStep{
		rowOf("LockBudget", int64(1), asJSON(cfg), "0"), rowOf("LockCapacity", "0", "USD", "0"),
		rowOf("LockBudget", int64(2), asJSON(capacity.Direction{Asset: "BTC", Long: "3", Short: "3", Threshold: "1"}), "0"),
		rowOf("LockBudget", int64(3), asJSON(capacity.Global{Currency: "USD", Zone: "UTC", Single: "500", Day: "1000"}), "0"),
		rowOf("ReadBusinessDay", orderUS, "2026-12-12", "0"),
	}
}
func orderDecision(at int64) sqlStep {
	return rowOf("RecordLimit", int64(2), "desk", "client", int64(4), at)
}
func orderPosition() []sqlStep {
	return []sqlStep{rowOf(riskLock, int64(1)), rowOf("LockRiskPosition", mockRiskForOrder()...)}
}
func mockRiskForOrder() []any {
	return []any{int64(0), "0", "0", "0", "0", []byte("[]"), false, int64(0), int64(0), int64(0), false, ""}
}
func stateStep(rev int64, halt bool) sqlStep {
	return rowOf("ExecutionState", "start", rev, "writer", halt, orderUS)
}
func orderBook() sqlStep {
	_, _, cfg := marketExample()
	data := asJSON(storedLevels{Origin: "kraken", Bids: []priceLevel{{"99", "3"}}, Asks: []priceLevel{{"100", "3"}}})
	return rowOf("ReadMarketBook", int64(10), int64(7), int64(30), orderUS, orderUS, cfg, data, orderUS)
}
func (m orderMock) gates() []sqlStep {
	return slices.Concat([]sqlStep{rowOf("LockQuoteGuard", ""), rowOf("TradingPolicy", int64(1), asJSON(m.policy)),
		rowOf("CurrentInstrument", int64(1), asJSON(m.product), int64(0), false, orderUS)}, orderBudget(), orderPosition(),
		[]sqlStep{rowOf("PendingHedges", "0", "0"), rowOf("LockHedgeSource", int64(7)), rowOf("LockTradingStock", int64(1))}, orderBudget()[4:],
		[]sqlStep{stateStep(1, false), rowOf("SettlementHeld", int64(0)), orderBook(), rowOf("HedgeFreeStock", "10000", nextHour), rowOf("OtherRiskPositions")})
}
func (m orderMock) terms() []sqlStep {
	data := orderGate{}.evidence([]pricing.Level{m.level}, "")
	return []sqlStep{rowOf("LockQuoteUsage", int64(1)), rowOf("ReadQuote", m.req.Pair, m.req.Side, data, int64(1), int64(1), int64(0), orderUS+10000000, false, false, "0", int64(1), false, orderUS)}
}
func (m orderMock) steps() []sqlStep {
	pos := orderPosition()
	return slices.Concat([]sqlStep{rowOf("ClaimOrderIntent", int64(1))}, m.terms(), m.gates(),
		[]sqlStep{rowOf("ClaimCustomerTrade", int64(3)), rowOf("BeginBudget", int64(2))}, orderBudget()[4:],
		[]sqlStep{countOf("UpdateCeiling", 1), rowOf("ClaimHold", int64(4)), countOf("AuditHold", 1), orderDecision(orderUS), rowOf("ConsumeQuote", int64(2))},
		[]sqlStep{rowOf("AddRiskEvent", int64(5)), rowOf("SaveRiskLeg", int64(1))}, pos[len(pos)-1:],
		[]sqlStep{rowOf("OtherRiskPositions"), rowOf("RecordRiskAction", int64(6)), rowOf("ClaimJournal", int64(7)),
			countOf("WriteEntries", 4), countOf("AuditJournal", 1),
			countOf("PositionAndTask", 1), rowOf("OpenObligation", int64(8)), stateStep(1, false), countOf("WriteReceipt", 1)})
}
func TestOrderUnitAtomic(t *testing.T) {
	m := orderFixture(t)
	var q orders.Quote
	var r orders.Receipt
	quote := func(f *Facts) error { var e error; q, e = f.RequestQuote(t.Context(), m.scope, m.req); return e }
	place := func(f *Facts) error { var e error; r, e = f.PlaceOrder(t.Context(), m.scope, m.intent); return e }
	steps := append(m.gates(), rowOf("CreateQuote", "Q1"), countOf("OrderAudit", 1))
	orderRun(t, steps, quote, nil)
	if q.QuoteID != "Q1" || q.MaxQuantity != "1" || q.Levels[0].Price != "100.1" {
		t.Fatal(q)
	}
	orderInterrupt(t, steps, quote)
	orderRun(t, m.steps(), place, nil)
	if r.OrderID != "O3" || r.FillID != "F5" || r.Amount != "100.1" || r.RemainingQuantity != "0" || r.Replay || r.Mismatch {
		t.Fatal(r)
	}
	orderInterrupt(t, m.steps(), place)
}

func TestOrderStoredFacts(t *testing.T) {
	m := orderFixture(t)
	place := func(f *Facts) error { _, e := f.PlaceOrder(t.Context(), m.scope, m.intent); return e }
	steps := m.steps()
	// The canonical ceiling is unchanged. The hold, risk, ledger, receipt
	// and audit writes still happen and any failure poisons the order.
	capacityIndex := len(untilStep(steps, "LockCapacity"))
	steps[capacityIndex].values[2] = "1000"
	update := len(untilStep(steps, "UpdateCeiling"))
	steps = slices.Delete(steps, update, update+1)
	orderRun(t, steps, place, nil)
	for i, other := range []any{int64(20), "other", "another", int64(41)} {
		bad := orderDecision(orderUS)
		bad.values[i] = other
		orderRun(t, append(untilStep(steps, "RecordLimit"), bad), place, ErrConflict)
	}
	orderRun(t, append(untilStep(steps, "WriteReceipt"), countOf("WriteReceipt", 0)), place, ErrConflict)
	orderRun(t, append(untilStep(steps, "SaveRiskLeg"), rowOf("SaveRiskLeg", int64(1)),
		sqlError("LockRiskPosition", pgx.ErrNoRows)), place, pgx.ErrNoRows)
}

func TestQuoteSourceSwitch(t *testing.T) {
	b, _, _ := marketExample()
	b.Origin = "alpha"
	terms := lockedTerms{Terms: orders.Terms{ExpiresAt: b.At.Add(time.Minute), Levels: []pricing.Level{{Spot: pricing.Reference{Source: b.Source, Origin: b.Origin, Session: b.Session, Version: b.Version}}}}}
	g := orderGate{}
	g.At = b.At
	g.Books = []market.Snapshot{b}
	if err := terms.matches(g); err != nil {
		t.Fatal(err)
	}
	g.Books[0].Origin = "binance"
	if terms.matches(g) != orders.ErrUnavailable {
		t.Fatal("quote survived a switch from another source")
	}
	terms.Levels[0].Spot = pricing.Reference{Source: b.Source, Origin: "binance", Session: b.Session, Version: b.Version}
	g.Books[0].Session++
	if terms.matches(g) != orders.ErrUnavailable {
		t.Fatal("old quote survived reconnect")
	}
	g.Books[0].Session--
	g.Books[0].Version += 2
	g.Books[0].OriginSince = b.Version + 2
	if terms.matches(g) != orders.ErrUnavailable {
		t.Fatal("old quote survived A-B-A")
	}
	g.Books[0].OriginSince = b.Version
	if err := terms.matches(g); err != nil {
		t.Fatal(err)
	}
	for _, next := range []string{"bitstamp", "kraken"} {
		g.Books[0].Origin = next
		if terms.matches(g) != orders.ErrUnavailable {
			t.Fatal("old quote survived source change", next)
		}
		terms.Levels[0].Spot.Origin = next
		if err := terms.matches(g); err != nil {
			t.Fatal(err)
		}
	}
	g.Books[0].Origin, terms.Levels[0].Spot.Origin = "", ""
	if terms.matches(g) != orders.ErrUnavailable {
		t.Fatal("accepted a book without a source")
	}
}

func TestTestnetTradeWake(t *testing.T) {
	m := orderFixture(t)
	m.level.Spot.Origin = "testnet"
	place := func(f *Facts) error { _, err := f.PlaceOrder(t.Context(), m.scope, m.intent); return err }
	steps := m.steps()
	for i := range steps {
		if steps[i].name == "ReadMarketBook" {
			steps[i].values[6] = asJSON(storedLevels{Origin: "testnet", SandboxUntil: orderUS + 5000000, Bids: []priceLevel{{"99", "3"}}, Asks: []priceLevel{{"100", "3"}}})
		}
	}
	orderRun(t, append(steps, countOf("NotifyTestnetRisk", 1)), place, nil)
	orderRun(t, append(steps, sqlError("NotifyTestnetRisk", ErrInvalid)), place, ErrInvalid)
}

func TestOrderCreditIsolation(t *testing.T) {
	m := orderFixture(t)
	var prior orderGate
	ctx := t.Context()
	orderRun(t, m.gates(), func(f *Facts) error {
		var err error
		prior, err = f.tradingGate(ctx, m.scope, m.req.Pair, m.req.Side)
		if err != nil {
			return err
		}
		for _, bad := range [][3]string{{"other", "client", "BTC"}, {"desk", "other", "BTC"}, {"desk", "client", "ETH"}} {
			if _, e := f.recheckBudget(ctx, bad[0], bad[1], bad[2], &prior); !errors.Is(e, ErrInvalid) {
				t.Fatal(bad, e)
			}
		}
		return nil
	}, nil)
	runSQL(t, nil, func(f *Facts) error {
		_, e := f.recheckBudget(ctx, "desk", "client", "BTC", &prior)
		return e
	}, ErrInvalid)
	// Collateral is live data, not a locked credit line.
	prior.budget.Policy = policySample()
	runSQL(t, budgets(), func(f *Facts) error {
		b, e := f.recheckBudget(ctx, "issuer", "client", "BTC", &prior)
		if b.State.Used.String() != "79" || b.State.Eligible.String() != "25" {
			t.Fatal(b)
		}
		return e
	}, nil)
}

func TestOrderFreshDecision(t *testing.T) {
	m := orderFixture(t)
	place := func(f *Facts) error { _, err := f.PlaceOrder(t.Context(), m.scope, m.intent); return err }
	start := untilStep(m.steps(), "UpdateCeiling")
	i := len(start) - 1
	if start[i].name != "ReadBusinessDay" {
		t.Fatal(start[i])
	}
	// The first two reads are unchanged. Final admission must use the
	// new day's consumption and reject even though the old day was empty.
	start[i] = rowOf("ReadBusinessDay", orderUS+1, "2026-12-13", "999")
	orderRun(t, start, place, orders.ErrLimit)
	start[i] = rowOf("ReadBusinessDay", orderUS+1, "2026-12-13", "0")
	j := slices.IndexFunc(start, func(s sqlStep) bool { return s.name == "LockBudget" })
	var policy capacity.Policy
	if err := json.Unmarshal(start[j].values[1].([]byte), &policy); err != nil {
		t.Fatal(err)
	}
	policy.UntilUS = orderUS + 1
	start[j].values[1] = asJSON(policy)
	orderRun(t, start, place, orders.ErrLimit)
}

func TestOrderPositionIsolation(t *testing.T) {
	m := orderFixture(t)
	ctx := t.Context()
	for _, mode := range []string{"issuer", "owner", "pair", "transaction", "instrument"} {
		t.Run(mode, func(t *testing.T) {
			steps := m.gates()
			if mode == "instrument" {
				steps = append(steps, rowOf("AddRiskEvent", int64(1)))
			}
			orderRun(t, steps, func(f *Facts) error {
				g, err := f.tradingGate(ctx, m.scope, m.req.Pair, m.req.Side)
				if err != nil {
					t.Fatal(err)
				}
				a, err := legs.Split(g.Plan, m.req.Side, m.level, m.level.Quantity)
				if err != nil {
					t.Fatal(err)
				}
				switch mode {
				case "issuer":
					g.Plan.Entity = "other"
				case "owner":
					g.Plan.Institution = "other"
				case "pair":
					g.Plan.Pair = "ETH/USDT"
				case "transaction":
					g.lockedBy = &Facts{}
				case "instrument":
					delete(g.Controls, g.Plan.Spot)
				}
				_, _ = f.applyRisk(ctx, "1", a, g.At, nil, &g)
				return nil // An ignored error must still roll back.
			}, ErrInvalid)
		})
	}
	steps := untilStep(m.steps(), "SaveRiskLeg")
	orderRun(t, append(steps, sqlError("SaveRiskLeg", pgx.ErrNoRows)), func(f *Facts) error {
		r, e := f.PlaceOrder(ctx, m.scope, m.intent)
		if r.OrderID != "" {
			t.Fatal("receipt for stale position", r)
		}
		return e
	}, ErrConflict)
}

func TestAnchorOrderRetainsBookLock(t *testing.T) {
	// No spot or FX leg means tradingGate has not locked the portfolio.
	runSQL(t, []sqlStep{rowOf(riskLock, int64(1)), rowOf("AddRiskEvent", int64(5))}, func(f *Facts) error {
		g := orderGate{lockedBy: f}
		g.Plan.Key = catalog.Key{Entity: "desk", Institution: "client", Pair: "USDT/USD"}
		b := bookedRisk{Institution: "client", Pair: "USDT/USD"}
		_, err := f.book(t.Context(), "desk", "CLIENT", "1", sampleTime, b, &g)
		return err
	}, nil)
}
