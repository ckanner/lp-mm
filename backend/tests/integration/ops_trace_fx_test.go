//go:build integration

package integration

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/broker"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/fx"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Use the actual managed broker bindings and market feed. The EUR position
// must come from an authorized customer trade, not from a seeded risk entry.
func traceBroker(t *testing.T, d *boardBench, provider string, p *orders.Policy) *brokerTrial {
	t.Helper()
	ctx := t.Context()
	d.save(t, registry.DictionaryChange{Edit: regEdit("add-" + provider), Kind: "VENUE", Code: provider, Name: "Local FX"})
	x := registry.ExternalChange{Edit: regEdit("open-" + provider), ID: "broker-" + provider, Kind: "BROKER", Name: "Broker", Provider: provider, AccountAlias: "paper-" + provider, Assets: []string{"EUR", "USD"}}
	d.save(t, x)
	a := broker.Account{Binding: fx.Binding{Source: market.Source{Venue: x.Provider, Pair: "EUR/USD"}, Sender: "TRADES", Target: "DESK"}, Entity: d.op.Entity, Alias: x.AccountAlias, Trading: "desk", Expense: "expense"}
	requireOK(t, d.a.QueryRow(ctx, `SELECT max(account_key) FILTER (WHERE role='BROKER_POSITION'),
        max(account_key) FILTER (WHERE role='BROKER_MARGIN') FROM registry_bindings
        WHERE entity_id='issuer' AND external_id=$1`, x.ID).Scan(&a.Position, &a.Collateral))
	apply(ctx, d.a, post(postgres.Journal{Entity: a.Entity, Kind: "OPENING", Reference: "capital-" + provider, Purpose: "fixture", Actor: "operator",
		Lines: []postgres.Entry{{Account: a.Collateral, Currency: "USD", Side: "D", Amount: "200"}, {Account: "capital", Currency: "USD", Side: "C", Amount: "200"}}})).check(t, nil, false)
	b := &brokerTrial{t: t, d: d.database, db: postgres.New(d.a), a: a, control: hedge.NewGate(a.Entity, "spot-1", "session-1"), side: "2", price: "1.119"}
	b.policy(true, 0)
	b.x = broker.Statement{Account: a, Deposit: units(t, "200"), Used: units(t, "50"), Credit: units(t, "100000")}
	b.observe("day-start", true)
	key := risk.Key{Entity: a.Entity, Instrument: a.Pair}
	in := riskCase(t, key, 0)
	in.USDPerBase = units(t, "1.12")
	b.r = broker.Request{Intent: hedge.Intent{Key: key, Trigger: "independent-" + provider}, Risk: in, Marks: map[string]amount.Decimal{btcRisk.Instrument: units(t, "55945")}, Revision: 1, Interval: time.Microsecond,
		MarginPerBase: units(t, "0.02"), FeePerBase: units(t, "0.0001"),
		Rules: spot.Rules{Pair: a.Pair, Quantity: spot.Grid{Min: units(t, "1000"), Step: units(t, "1000"), Max: units(t, "50000")},
			Price: spot.Grid{Min: units(t, "0.5"), Step: units(t, "0.0001"), Max: units(t, "2")}, MinNotional: units(t, "1000")}}
	pol := feedPolicy()
	pol.TTL = time.Minute
	pol.Hours = catalog.Calendar{Sessions: []catalog.Window{{Start: brokerNow().Add(-time.Hour).UnixMicro(), End: brokerNow().Add(time.Hour).UnixMicro()}}}
	apply(ctx, d.a, configureMarket(a.Source, pol, 0)).check(t, nil, false)
	b.feed("100000")
	b.connect(1)

	d.scope.Live[a.Source] = b.r.MarketSession
	p.Routes = append(p.Routes, orders.Route{Venue: a.Venue, Pair: a.Pair, Account: a.Alias, Inventory: a.Position})
	other := d.approval.Sources[0]
	other.Venue, other.Instrument, other.Account, other.ExternalID, other.Inventory, other.Collateral, other.FeeBasis, other.FeePerBase = a.Venue, a.Pair, a.Alias, x.ID, a.Position, a.Collateral, "PER_BASE", "0.0001"
	other.Schedules = map[string]market.Policy{"normal": pol}
	d.approval.Sources = append(d.approval.Sources, other)
	requireOK(t, b.control.Sync(ctx, b.db))
	return b
}

type fxTraceCase struct {
	brokers []*brokerTrial
	place   func(string, string, string) orders.Receipt
	trace   func(string) ops.Trace
	client  *obTLS
}

// Prepare the authorized customer and broker without claiming the operations
// identity. Each caller provisions its own console users on this same schema.
func prepareFXTrace(t *testing.T, providers ...string) (fxTraceCase, postgres.Desk) {
	t.Helper()
	d := boardSetup(t)
	for _, name := range []string{"00031_ops_recon", "00032_ops_ledger", "00033_ops_payments"} {
		extendSchema(t, d.database, name)
	}
	ctx := t.Context()
	d.save(t, registry.DictionaryChange{Edit: regEdit("add-EUR"), Kind: "CURRENCY", Code: "EUR", Name: "EUR"})
	d.save(t, regBank())
	for key, category := range map[string]string{"expense": "FEE", "capital": "EQUITY"} {
		apply(ctx, d.a, openAccount(postgres.Account{Entity: d.op.Entity, Key: key, Category: category, Owner: d.op.Entity, Subaccount: "main", Currency: "USD"})).check(t, nil, false)
	}
	k, product, _ := catalogFixture(t)
	product.Settlement.Source = "observed"
	product.Settlement.HoldingLimit = "300000"
	apply(ctx, d.a, instrumentWrite(k, product, 0, "operator")).check(t, nil, false)
	apply(ctx, d.a, fiatWrite(d.op.Entity, true, 0, "operator")).check(t, nil, false)
	src := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	publishOrderBook(t, d.database, src, d.scope.Live[src], 2, "55940", [2]string{"55945", "1"})
	c := d.scope.Controls[src.Pair]
	c.USDPerBase = units(t, "1.12")
	d.scope.Controls[product.FX] = c

	d.scope.BrokerLimits = make(map[market.Source]orders.BrokerLimit)
	p := d.storedTradingPolicy(t)
	p.GlobalBPS = "0"
	p.Valuation.From, p.Valuation.Rate = "EUR", "1.12"
	var brokers []*brokerTrial
	for _, provider := range providers {
		brokers = append(brokers, traceBroker(t, d, provider, &p))
	}
	apply(ctx, d.a, tradingRule(d.scope, k.Pair, p, 0)).check(t, nil, false)
	l := d.approval.Limits[0]
	l.Instrument, l.USDPerBase, l.LongLimit, l.ShortLimit = product.FX, "1.12", "50000", "50000"
	d.approval.Limits = append(d.approval.Limits, l)
	d.approval.Marks = append(d.approval.Marks, board.Mark{Pair: k.Pair, Ceiling: "80000"})
	requireOK(t, d.importPolicy(t, d.approval))
	b := brokers[0]
	s := d.scope
	trading := postgres.Desk{Trading: b.db, Snapshot: func(entity string) desk.Inputs {
		if entity != s.Entity {
			return desk.Inputs{}
		}
		return desk.Inputs{Live: s.Live, Observations: s.Observations, Controls: s.Controls, BrokerLimits: s.BrokerLimits}
	}}
	buyer := consoleClient()
	buyer.Role = id.Customer
	customer := consoleSubject(t, d.database, buyer, true)
	ticket := customer.login(t)
	run := func(in desk.Input) desk.Output {
		t.Helper()
		in.Target = buyer.Account
		req := customer.request
		req.RequestID = rand.Text()
		out, e := trading.Run(t.Context(), req, customer.Rules, ticket, in)
		requireOK(t, e)
		return out
	}
	place := func(clientID, qty, want string) orders.Receipt {
		t.Helper()
		for _, broker := range brokers {
			v := broker.x
			s.BrokerLimits[v.Source] = orders.BrokerLimit{Base: v.Credit, Quote: v.Credit, At: v.At, Until: v.Until}
		}
		q := run(desk.Input{Task: desk.Quote, Quote: orders.Request{Pair: "BTC/EUR", Side: "BUY", Quantity: qty}}).Quote
		// BTC ask 55945 / (EUR bid 1.119 minus 0.0001 per base).
		if len(q.Levels) == 0 || q.Levels[0].Price != "50000" {
			t.Fatal("unexpected EUR quote price")
		}
		order := run(desk.Input{Task: desk.Place, Intent: orders.Intent{ClientOrderID: clientID, QuoteID: q.QuoteID, Quantity: qty, SeenPrice: q.Levels[0].Price}}).Receipt
		if order.Amount != want || order.Replay || order.Mismatch {
			t.Fatal("expected original EUR trade")
		}
		return order
	}
	return fxTraceCase{brokers: brokers, place: place}, trading
}

func newFXTrace(t *testing.T, providers ...string) fxTraceCase {
	t.Helper()
	x, _ := prepareFXTrace(t, providers...)
	b := x.brokers[0]
	profile := consoleAdmin()
	profile.Role, profile.TradingLead = id.OpsReader, false
	profile.Grants = []string{"RISK_READ", "CASH_READ", "EXTERNAL_READ", "OPS_ALL_ACCOUNTS", "OPS_ALL_PARTIES", "REGISTRY_READ", "OPS_CONTEXT"}
	client := obStart(t, consoleSubject(t, b.d, profile, true), b.db, obVectors(t))
	trace := func(ref string) ops.Trace {
		t.Helper()
		path := "/ops/v1/traces/" + ref
		if strings.Contains(ref, ".") {
			path = "/ops/v1/traces?reference=" + url.QueryEscape(ref)
		}
		raw, _ := client.call(t, "GET", path, nil, 200)
		var tr ops.Trace
		requireOK(t, json.Unmarshal(raw, &tr))
		return tr
	}

	x.trace, x.client = trace, client
	return x
}

func TestOpsTraceFX(t *testing.T) {
	test := newFXTrace(t, "fx")
	b := test.brokers[0]
	d, trace := b.d, test.trace
	one := test.place("customer-a", "0.02", "1000")
	expect(t, d.a, `(SELECT net=1000 AND revision=1 FROM positions WHERE instrument='EUR/USD')`)
	b.submit()
	order := externalID(t, d)
	read := func(ref string) ops.Trace {
		t.Helper()
		tr := trace(ref)
		if tr.OrderID != one.OrderID || tr.QuoteID != one.QuoteID || tr.Amount != "1000" || tr.Pair != "BTC/EUR" || tr.Party != "client" ||
			len(tr.Legs) != 3 || tr.Legs[0].Type != "ANCHOR" || tr.Legs[1].Type != "FX" || tr.Legs[1].Pair != b.a.Pair || tr.Legs[1].Quantity != "1000" || tr.Legs[2].Type != "SPOT" ||
			len(tr.Legs[0].External)+len(tr.Legs[2].External) != 0 || len(tr.Legs[1].External) != 1 {
			t.Fatalf("wrong customer or FIX linkage: legs=%d entries=%d evidence=%d", len(tr.Legs), len(tr.Entries), len(tr.Evidence))
		}
		h := tr.Legs[1].External[0]
		if h.ID != order || h.Venue != b.a.Venue || h.Side != "SELL" || h.Requested != "1000" || len(tr.Evidence) != len(h.Fills) || len(tr.Entries) != 2+3*len(h.Fills) {
			t.Fatal("incomplete or repeated FX order, journals or vouchers")
		}
		return tr
	}
	pending := read(one.OrderID).Legs[1].External[0]
	if pending.State != "UNVERIFIED" || pending.Held != "1000" || pending.Confirmed != "0" || pending.LastEvent != nil || pending.Revision != "1" || len(pending.Fills) != 0 {
		t.Fatal("no FIX acknowledgement yet")
	}
	// Same account, pair and amount. Only the original risk revision can
	// justify attributing a dispatch, even if the fill arrives after O2.
	two := test.place("customer-b", "0.02", "1000")
	b.apply(b.exec(2, "ACK", "0", "0", "1000", "0", "", "", brokerNow(), false))
	ack := read(order).Legs[1].External[0]
	if ack.State != "OPEN" || ack.Held != "1000" || ack.LastEvent == nil || len(ack.Fills) != 0 {
		t.Fatal("accepted order is still fully reserved")
	}
	first := brokerNow()
	b.apply(b.exec(3, "F.01", "F", "1", "600", "400", "400", "0.04", first, false))
	expect(t, d.a, `(SELECT filled=400 AND in_flight=600 AND fx_reference IS NOT NULL FROM venue_orders) AND (SELECT count(*)=1 FROM venue_fills)`)
	partial := read(one.OrderID).Legs[1].External[0]
	if partial.State != "OPEN" || partial.Confirmed != "400" || partial.Held != "600" || partial.LastEvent == nil || len(partial.Fills) != 1 {
		t.Fatal("partial FX confirmation lost")
	}

	requireOK(t, b.peer.Close())
	if b.link.Read(t.Context()) == nil {
		t.Fatal("expected a real disconnect")
	}
	late := brokerNow()
	b.connect(5)
	b.expect("2", map[string]string{"7": "4", "16": "4"})
	b.apply(b.exec(4, "F.02", "F", "2", "0", "1000", "600", "0.06", late, true))
	done := read(order)
	h := done.Legs[1].External[0]
	if h.State != "FILLED" || h.Confirmed != "1000" || h.Held != "0" || len(h.Fills) != 2 || h.Fills[0] != partial.Fills[0] {
		t.Fatal("gap fill or original fill lost after reconnect")
	}
	b.apply(b.exec(3, "F.01", "F", "1", "600", "400", "400", "0.04", first, true))
	if got := read(order); !reflect.DeepEqual(got.Legs, done.Legs) {
		t.Fatal("duplicate FIX replay changed the trace")
	}
	b.lookup()
	b.apply(b.exec(6, "0", "I", "2", "0", "1000", "", "", brokerNow(), false))
	done = read(one.OrderID)
	checked := done.Legs[1].External[0]
	if checked.Revision == h.Revision || !reflect.DeepEqual(checked.Fills, h.Fills) || checked.State != "FILLED" || checked.Held != "0" {
		t.Fatal("status lookup changed attribution")
	}
	checkFIXTrace(t, b, done, first, late)
	for _, ref := range []string{done.Legs[1].ID, h.Fills[0].FillID, h.Fills[1].FillID, done.Evidence[1].ID, done.Entries[len(done.Entries)-1].ID} {
		if got := read(ref); !reflect.DeepEqual(got.Legs, done.Legs) || !reflect.DeepEqual(got.Entries, done.Entries) || !reflect.DeepEqual(got.Evidence, done.Evidence) {
			t.Fatal("reverse trace did not reconstruct the same facts")
		}
	}
	second := trace(two.OrderID)
	if second.OrderID != two.OrderID || len(second.Legs) != 3 || len(second.Legs[1].External) != 0 || len(second.Entries) != 2 || len(second.Evidence) != 0 {
		t.Fatal("a later trade inherited an earlier position revision")
	}
	checkFIXScope(t, b, done)

	// An inconsistent replay is retained for investigation, never as an
	// alternative proof for the first execution.
	b.send(b.exec(7, "F.01", "F", "1", "500", "500", "500", "0.05", first, false))
	if !errors.Is(b.link.Read(t.Context()), venue.ErrConflict) {
		t.Fatal("expected conflict")
	}
	blocked := read(order)
	conflict := blocked.Legs[1].External[0]
	if conflict.State != "UNVERIFIED" || conflict.Revision == checked.Revision ||
		!reflect.DeepEqual(conflict.Fills, checked.Fills) || !reflect.DeepEqual(blocked.Entries, done.Entries) || !reflect.DeepEqual(blocked.Evidence, done.Evidence) {
		t.Fatal("conflict replaced the prior facts or remained green")
	}
	expect(t, d.a, `(SELECT count(*)=1 FROM fx_trade_sent WHERE kind='D') AND (SELECT count(*)=2 FROM venue_fills)
        AND (SELECT count(*)=1 FROM fx_trade_received WHERE outcome='DUPLICATE') AND (SELECT review FROM fx_trade_heads)
        AND (SELECT count(*)=2 FROM journals WHERE purpose='broker') AND (SELECT net=1000 FROM positions WHERE instrument='EUR/USD')`)
}

func checkFIXTrace(t *testing.T, b *brokerTrial, tr ops.Trace, first, late time.Time) {
	t.Helper()
	h := tr.Legs[1].External[0]
	var stamp, version string
	requireOK(t, b.d.b.QueryRow(t.Context(), `SELECT to_char(recorded_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'),(id+1)::text
        FROM fx_trade_received WHERE outcome='STATUS'`).Scan(&stamp, &version))
	if h.LastEvent == nil || *h.LastEvent != stamp || h.Revision != version {
		t.Fatal("wrong receipt time or revision")
	}
	for i, v := range []struct {
		at                  time.Time
		exec, qty, usd, fee string
	}{{first, "F.01", "400", "447.6", "0.04"}, {late, "F.02", "600", "671.4", "0.06"}} {
		fillID := v.at.Format("20060102") + "-" + v.exec
		var proof string
		requireOK(t, b.d.b.QueryRow(t.Context(), `SELECT 'FIX-'||id FROM fx_trade_received WHERE execution_key=$1 AND outcome='APPLIED' AND event_type='F'`, fillID).Scan(&proof))
		if h.Fills[i] != (ops.Fill{FillID: fillID, Quantity: v.qty, Price: b.price, Proof: proof, At: v.at.Format("2006-01-02T15:04:05.000Z")}) ||
			tr.Evidence[i].Source != fillID || tr.Evidence[i].Amount != v.qty || tr.Evidence[i].Asset != "EUR" || !strings.HasPrefix(tr.Evidence[i].ID, "V-") {
			t.Fatal("missing or misattributed execution and voucher")
		}
		want := map[string][3]string{v.qty: {"EUR", b.a.Trading, b.a.Position}, v.usd: {"USD", b.a.Position, b.a.Trading}, v.fee: {"USD", b.a.Expense, b.a.Position}}
		for _, entry := range tr.Entries {
			if entry.Source == fillID {
				if want[entry.Amount] != [3]string{entry.Asset, entry.Debit, entry.Credit} {
					t.Fatal("wrong FX posting")
				}
				delete(want, entry.Amount)
			}
		}
		if len(want) != 0 {
			t.Fatal("incomplete broker journal")
		}
	}
}

func checkFIXScope(t *testing.T, b *brokerTrial, tr ops.Trace) {
	t.Helper()
	h := tr.Legs[1].External[0]
	s := opsAdmin()
	query := func(ref, code string) any { return opsGet(t, b.d, s, ops.Query{Resource: "traces", ID: ref}, code) }
	s.Grants = []string{"RISK_READ", "CASH_READ"}
	if got := query(tr.OrderID, "").(ops.Trace); len(got.Legs[1].External)+len(got.Evidence) != 0 || len(got.Entries) != 2 {
		t.Fatal("cash access exposed external facts")
	}
	journal := ""
	for _, e := range tr.Entries {
		if e.Source == h.Fills[1].FillID {
			journal = e.ID
		}
	}
	if journal == "" {
		t.Fatal("missing external journal")
	}
	for _, ref := range []string{h.ID, h.Fills[1].FillID, tr.Evidence[1].ID, journal} {
		query(ref, "NOT_FOUND")
	}
	s.Grants = []string{"RISK_READ", "EXTERNAL_READ"}
	if got := query(h.ID, "").(ops.Trace); len(got.Entries) != 0 || len(got.Legs[1].External) != 1 || len(got.Evidence) != 2 {
		t.Fatal("external read exposed cash or lost fills")
	}
	query(journal, "NOT_FOUND")
	s.AllAccounts = false
	query(h.ID, "FORBIDDEN")
	s = opsAdmin()
	s.Entity = "other"
	query(h.ID, "NOT_FOUND")
}

// A net order is associated with the decision's position revision. It is
// not an allocation of the whole execution to every contributing client.
func TestOpsTraceFXNetting(t *testing.T) {
	// FIX execution keys include the UTC day. Rebuild on a midnight
	// boundary rather than forging a pre-claim execution timestamp.
	for range 2 {
		if traceSameExecID(t) {
			return
		}
	}
	t.Fatal("could not sample two executions on the same UTC day")
}

func traceSameExecID(t *testing.T) bool {
	t.Helper()
	test := newFXTrace(t, "fx", "other")
	a, b := test.brokers[0], test.brokers[1]
	first := test.place("combined-first", "0.008", "400")
	second := test.place("combined-last", "0.012", "600")
	a.submit()
	at := brokerNow()
	a.apply(a.exec(2, "E.1", "F", "2", "0", "1000", "1000", "0.10", at, false))
	third := test.place("next", "0.02", "1000")
	b.submit()
	next := brokerNow()
	b.apply(b.exec(2, "E.1", "F", "2", "0", "1000", "1000", "0.10", next, false))
	expect(t, a.d.a, `(SELECT count(*)=2 AND bool_and(o.quantity=1000) AND min(r.revision)=2 AND max(r.revision)=4
        FROM fx_dispatches d JOIN venue_orders o ON o.id=d.order_id JOIN risk_actions r ON r.id=d.action_id)`)
	if at.Format("20060102") != next.Format("20060102") {
		return false
	}
	key := at.Format("20060102") + "-E.1"
	expect(t, a.d.a, `(SELECT count(*)=2 AND count(DISTINCT venue_account)=2 AND bool_and(trade_id=$1) FROM venue_fills)
        AND (SELECT net=0 FROM positions WHERE instrument='EUR/USD')`, key)
	before := test.trace(first.OrderID)
	if before.Amount != "400" || len(before.Legs) != 3 || len(before.Legs[1].External) != 0 || len(before.Evidence) != 0 || len(before.Entries) != 2 {
		t.Fatal("net order duplicated on an earlier position revision")
	}
	// Identical trade ids are legal on separate authenticated accounts.
	// A bare id is ambiguous; never choose the most recent matching row.
	test.client.call(t, "GET", "/ops/v1/traces/"+key, nil, 409)
	test.client.call(t, "GET", "/ops/v1/traces?reference="+url.QueryEscape(key), nil, 409)
	var prior ops.External
	for i, order := range []orders.Receipt{second, third} {
		broker := test.brokers[i]
		tr := test.trace(order.OrderID)
		if len(tr.Legs) != 3 || len(tr.Legs[1].External) != 1 || tr.Legs[1].Quantity != order.Amount || len(tr.Entries) != 5 || len(tr.Evidence) != 1 {
			t.Fatal("net-order linkage did not preserve the customer leg and the full broker execution")
		}
		h := tr.Legs[1].External[0]
		var proof string
		requireOK(t, a.d.b.QueryRow(t.Context(), `SELECT 'FIX-'||m.id FROM fx_trade_received m
            JOIN fx_trade_heads f ON f.id=m.head_id WHERE f.venue=$1 AND f.venue_account=$2 AND m.outcome='APPLIED'`, broker.a.Venue, broker.a.Alias).Scan(&proof))
		if h.Venue != broker.a.Venue || h.ID == prior.ID || h.Confirmed != "1000" || len(h.Fills) != 1 || h.Fills[0].FillID != key || h.Fills[0].Proof != proof ||
			test.trace(h.ID).OrderID != order.OrderID || test.trace(tr.Evidence[0].ID).OrderID != order.OrderID {
			t.Fatal("a repeated execution key crossed accounts or orders")
		}
		prior = h
	}
	return true
}

// A rejected event closes this FIX connection. A new Logon can authorize
// a status request, but it cannot clear the account's review latch.
func TestOpsTraceFXHold(t *testing.T) {
	test := newFXTrace(t, "fx")
	b := test.brokers[0]
	order := test.place("hold", "0.02", "1000")
	b.submit()
	at := brokerNow()
	b.apply(b.exec(2, "F.01", "F", "1", "600", "400", "400", "0.04", at, false))
	prior := test.trace(order.OrderID)
	check := func() {
		t.Helper()
		tr := test.trace(order.OrderID)
		if len(tr.Legs) != 3 || len(tr.Legs[1].External) != 1 {
			t.Fatal("missing unresolved order")
		}
		h := tr.Legs[1].External[0]
		if h.State != "UNVERIFIED" || h.Held != "600" || h.Confirmed != "400" || len(h.Fills) != 1 ||
			!reflect.DeepEqual(h.Fills, prior.Legs[1].External[0].Fills) || !reflect.DeepEqual(tr.Entries, prior.Entries) || !reflect.DeepEqual(tr.Evidence, prior.Evidence) {
			t.Fatal("conflict was cleared or a disputed fill changed the books")
		}
	}
	reject := func(frame string) {
		t.Helper()
		b.send(frame)
		if !errors.Is(b.link.Read(t.Context()), venue.ErrConflict) {
			t.Fatal("unexpected acceptance during review")
		}
		check()
	}
	reject(b.exec(3, "F.01", "F", "1", "600", "400", "400", "0.03", at, true))
	b.connect(4)
	b.lookup()
	reject(b.exec(5, "0", "I", "1", "600", "400", "", "", brokerNow(), false))
	b.connect(6)
	reject(b.exec(7, "F.02", "F", "2", "0", "1000", "600", "0.06", brokerNow(), false))
	b.connect(8)
	b.apply(b.exec(2, "F.01", "F", "1", "600", "400", "400", "0.04", at, true))
	check()
	expect(t, b.d.b, `(SELECT review FROM fx_trade_heads) AND (SELECT credit=600 AND margin=12 FROM fx_broker_holds)
        AND (SELECT count(*)=3 FROM fx_trade_received WHERE outcome='CONFLICT')
        AND (SELECT count(*)=1 FROM fx_trade_received WHERE outcome='DUPLICATE')
        AND (SELECT count(*)=1 FROM fx_trade_sent WHERE kind='D') AND (SELECT count(*)=1 FROM fx_trade_sent WHERE kind='H')
        AND (SELECT count(*)=1 FROM venue_fills) AND (SELECT count(*)=1 FROM journals WHERE purpose='broker')`)
}

// A sequence gap or an unassignable message can block the account without
// being evidence for any specific order. Only in-flight work is affected.
func TestOpsTraceFXAccount(t *testing.T) {
	test := newFXTrace(t, "fx")
	b := test.brokers[0]
	old := test.place("settled", "0.02", "1000")
	b.submit()
	b.apply(b.exec(2, "settled", "F", "2", "0", "1000", "1000", "0.10", brokerNow(), false))
	closed := test.trace(old.OrderID)
	b.x.Base, b.x.Quote = riskUnits(t, "-1000"), units(t, "1118.9")
	b.observe("after-fill", true)
	current := test.place("unfinished", "0.02", "1000")
	b.r.Intent.Trigger = "follow-on"
	b.submit()
	at := brokerNow()
	b.apply(b.exec(3, "part", "F", "1", "600", "400", "400", "0.04", at, false))
	partial := test.trace(current.OrderID)
	order := partial.Legs[1].External[0]
	if order.State != "OPEN" || order.Held != "600" || order.Confirmed != "400" || len(order.Fills) != 1 || closed.Legs[1].External[0].State != "FILLED" {
		t.Fatal("missing closed and partially filled control orders")
	}
	check := func(stage, state string) {
		t.Helper()
		tr := test.trace(current.OrderID)
		want := order
		want.State = state
		got := tr.Legs[1].External
		if len(got) != 1 || !reflect.DeepEqual(got[0], want) || !reflect.DeepEqual(tr.Entries, partial.Entries) || !reflect.DeepEqual(tr.Evidence, partial.Evidence) {
			t.Errorf("%s: expected %s with the original order time, revision, fill and hold", stage, state)
		}
		if !reflect.DeepEqual(test.trace(old.OrderID).Legs, closed.Legs) {
			t.Errorf("%s affected a historical terminal order", stage)
		}
	}
	// The previous peer drops. Opening a fresh generation persists the
	// outbound Logon sequence even if the new socket fails before writing.
	requireOK(t, b.peer.Close())
	if b.link.Read(t.Context()) == nil {
		t.Fatal("expected disconnect")
	}
	hello, err := b.db.OpenBroker(t.Context(), b.a)
	requireOK(t, err)
	if hello.Kind != broker.Admin || hello.Sequence != int64(b.out+1) {
		t.Fatal("wrong logon sequence")
	}
	b.out = int(hello.Sequence)
	check("waiting for logon", "UNVERIFIED")
	b.connect(5)
	b.expect("2", map[string]string{"7": "4", "16": "4"})
	if !errors.Is(b.link.Lookup(t.Context(), b.r.Intent.ClientID()), venue.ErrUnavailable) {
		t.Fatal("lookup available during a gap")
	}
	check("missing sequence", "UNVERIFIED")
	// A genuine duplicate closes the sequence gap without a new fill.
	b.apply(b.exec(4, "part", "F", "1", "600", "400", "400", "0.04", at, true))
	check("recovered", "OPEN")

	unmatchedFIX(t, b, 6)
	expect(t, b.d.b, `(SELECT review FROM fx_trade_heads) AND (SELECT order_id IS NULL FROM fx_trade_received WHERE outcome='CONFLICT')
        AND (SELECT credit=600 AND margin=12 FROM fx_broker_holds) AND (SELECT count(*)=2 FROM venue_fills)`)
	check("account under review", "UNVERIFIED")
}

func unmatchedFIX(t *testing.T, b *brokerTrial, seq int) {
	t.Helper()
	trigger := b.r.Intent.Trigger
	b.r.Intent.Trigger = "never-submitted"
	raw := b.exec(seq, "unmatched", "0", "0", "1000", "0", "", "", brokerNow(), false)
	b.r.Intent.Trigger = trigger
	b.send(raw)
	if !errors.Is(b.link.Read(t.Context()), venue.ErrConflict) {
		t.Fatal("expected an unassignable acknowledgement")
	}
}

// An account-wide block is not a contradictory report on a closed order.
func TestOpsTraceFXTerminal(t *testing.T) {
	for _, reason := range []string{"reject", "cancel remainder"} {
		t.Run(reason, func(t *testing.T) {
			test := newFXTrace(t, "fx")
			b := test.brokers[0]
			order := test.place("terminal", "0.02", "1000")
			b.submit()
			confirmed, fills := "0", 0
			if reason == "reject" {
				b.apply(b.exec(2, "R", "8", "8", "0", "0", "", "", brokerNow(), false))
			} else {
				b.apply(b.exec(2, "P", "F", "1", "600", "400", "400", "0.04", brokerNow(), false))
				b.apply(b.exec(3, "C", "C", "C", "0", "400", "", "", brokerNow(), false))
				confirmed, fills = "400", 1
			}
			before := test.trace(order.OrderID)
			h := before.Legs[1].External[0]
			if h.State != "CANCELLED" || h.Held != "0" || h.Confirmed != confirmed || len(h.Fills) != fills || len(before.Entries) != 2+3*fills || len(before.Evidence) != fills {
				t.Fatal("incorrect rejection or canceled remainder")
			}
			unmatchedFIX(t, b, 3+fills)
			after := test.trace(h.ID)
			if !reflect.DeepEqual(before.Legs, after.Legs) || !reflect.DeepEqual(before.Entries, after.Entries) || !reflect.DeepEqual(before.Evidence, after.Evidence) {
				t.Fatal("an unassignable message changed terminal history")
			}
			expect(t, b.d.b, `(SELECT review FROM fx_trade_heads) AND NOT EXISTS(SELECT FROM fx_broker_holds)`)
		})
	}
}
