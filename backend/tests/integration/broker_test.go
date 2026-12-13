//go:build integration

package integration

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	localfx "github.com/ckanner/lp-mm/backend/internal/adapters/fx"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/broker"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/fx"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const brokerStamp = "20060102-15:04:05.000000"

type brokerTrial struct {
	t           *testing.T
	d           *database
	db          *postgres.Store
	control     *hedge.Gate
	a           broker.Account
	r           broker.Request
	x           broker.Statement
	side, price string
	link        *localfx.Link
	peer        net.Conn
	rd          *bufio.Reader
	out         int
	down        string
}

func brokerNow() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

func newBroker(t *testing.T, side string) *brokerTrial {
	t.Helper()
	ctx := t.Context()
	d, _ := recoverySchema(t)
	extendSchema(t, d, "00007_fx")
	up, down := extendSchema(t, d, "00025_fix_execution")
	requireOK(t, d.migrate(ctx, down))
	expect(t, d.b, "to_regclass('fx_trade_heads') IS NULL AND to_regclass('fx_receive_heads') IS NOT NULL")
	requireOK(t, d.migrate(ctx, up))
	b := &brokerTrial{t: t, d: d, db: postgres.New(d.a), down: down, side: side}
	start := startExecution()
	_, err := b.db.ChangeExecution(ctx, start)
	requireOK(t, err)
	b.control = hedge.NewGate(start.Entity, "fx-1", start.Writer)
	requireOK(t, b.control.Sync(ctx, b.db))
	b.a = broker.Account{Binding: fx.Binding{Source: market.Source{Venue: "fx", Pair: "EUR/USD"}, Sender: "TRADES", Target: "DESK"},
		Entity: start.Entity, Alias: "paper1", Trading: "desk", Position: "broker-pos", Collateral: "broker-margin", Expense: "expense"}
	execute(t, d.a, `INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency)
 SELECT 'issuer',k,category,owner,sub,asset FROM
 (VALUES ('broker-pos','BROKER','fx','paper1.position'),('broker-margin','BROKER','fx','paper1.margin'),
 ('desk','TRADING','issuer','main'),('expense','FEE','issuer','main'),('capital','EQUITY','issuer','main')) a(k,category,owner,sub)
 CROSS JOIN (VALUES ('EUR'),('USD')) u(asset) WHERE NOT (k='broker-margin' AND asset='EUR')`)
	j := postgres.Journal{Entity: "issuer", Kind: "OPENING", Reference: "broker-collateral", Purpose: "fixture", Actor: "operator",
		Lines: []postgres.Entry{{Account: "broker-margin", Currency: "USD", Side: "D", Amount: "200"}, {Account: "capital", Currency: "USD", Side: "C", Amount: "200"}}}
	apply(ctx, d.a, post(j)).check(t, nil, false)
	b.policy(true, 0)
	b.x = broker.Statement{Account: b.a, Deposit: units(t, "200"), Used: units(t, "50"), Credit: units(t, "1000")}
	b.observe("day-start", true)
	k := risk.Key{Entity: start.Entity, Instrument: b.a.Pair}
	initial := "-1000"
	b.price = "1.121"
	if side == "2" {
		initial, b.price = "1000", "1.119"
	}
	opening := riskFill(t, k, 10002, initial, "1.12", 0)
	opening.At = brokerNow().Add(-time.Second)
	apply(ctx, d.a, riskPost(opening)).check(t, nil, false)
	in := riskCase(t, k, 0)
	in.Config.Long = risk.Limit{MaxQuantity: units(t, "50000"), MaxUSD: units(t, "70000")}
	in.Config.Short = in.Config.Long
	in.Config.MaxGrossUSD = units(t, "100000")
	in.Config.MaxLossUSD = units(t, "100")
	in.USDPerBase = units(t, "1.12")
	b.r = broker.Request{Intent: hedge.Intent{Key: k, Trigger: "hedge-one"}, Risk: in, Revision: 1, Interval: time.Microsecond,
		MarginPerBase: units(t, "0.02"), FeePerBase: units(t, "0.0001"),
		Rules: spot.Rules{Pair: k.Instrument, Quantity: spot.Grid{Min: units(t, "1000"), Step: units(t, "1000"), Max: units(t, "50000")},
			Price: spot.Grid{Min: units(t, "0.5"), Step: units(t, "0.0001"), Max: units(t, "2")}, MinNotional: units(t, "1000")}}
	pol := feedPolicy()
	pol.TTL = time.Minute
	pol.Hours = catalog.Calendar{Sessions: []catalog.Window{{Start: brokerNow().Add(-time.Hour).UnixMicro(), End: brokerNow().Add(time.Hour).UnixMicro()}}}
	apply(ctx, d.a, configureMarket(b.a.Source, pol, 0)).check(t, nil, false)
	b.feed("1000")
	b.connect(1)
	return b
}

func (b *brokerTrial) policy(enabled bool, expected int64) {
	b.t.Helper()
	apply(b.t.Context(), b.d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.ConfigureBroker(ctx, b.a, enabled, expected, "manager")
	}).check(b.t, nil, false)
}
func (b *brokerTrial) observe(proof string, want bool) {
	b.t.Helper()
	b.x.Proof, b.x.At, b.x.Until = proof, brokerNow(), brokerNow().Add(time.Minute)
	ok, err := b.db.ObserveBroker(b.t.Context(), b.x)
	if err != nil || ok != want {
		b.t.Fatal("broker statement", ok, err)
	}
}
func (b *brokerTrial) feed(q string) {
	b.t.Helper()
	ctx := b.t.Context()
	gen, err := b.db.OpenFeed(ctx, b.a.Source)
	requireOK(b.t, err)
	bind := b.a.Binding
	bind.Sender = "PRICES"
	seq, err := b.db.BindFX(ctx, bind, gen)
	requireOK(b.t, err)
	requireOK(b.t, b.db.RecordFX(ctx, fx.Event{Binding: bind, Generation: gen, Sequence: seq, Next: seq + 1, Kind: fx.Logon, SentAt: brokerNow()}))
	b.r.MarketSession = gen
	b.book(seq+1, q)
}
func (b *brokerTrial) book(seq int64, q string) {
	b.t.Helper()
	bind := b.a.Binding
	bind.Sender = "PRICES"
	requireOK(b.t, b.db.RecordFX(b.t.Context(), fx.Event{Binding: bind, Generation: b.r.MarketSession, Sequence: seq, Next: seq + 1, Kind: fx.Snapshot, SentAt: brokerNow(),
		Bids: []market.Level{{Price: units(b.t, "1.119"), Quantity: units(b.t, q)}}, Asks: []market.Level{{Price: units(b.t, "1.121"), Quantity: units(b.t, q)}}}))
}

// Independent loopback peer checks framing, checksum, sender, recipient,
// account, identifiers and order parameters on every actual received write.
func (b *brokerTrial) connect(seq int) {
	t := b.t
	t.Helper()
	if b.link != nil {
		b.link.Close()
		_ = b.peer.Close()
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	requireOK(t, err)
	defer func() { _ = ln.Close() }()
	d, err := localfx.LocalTrading44()
	requireOK(t, err)
	replay := localfx.TradeReplay{Port: uint16(ln.Addr().(*net.TCPAddr).Port), Timeout: 2 * time.Second, Dictionary: d}
	link, err := replay.Connect(t.Context(), b.db, b.a)
	requireOK(t, err)
	t.Cleanup(link.Close)
	peer, err := ln.Accept()
	requireOK(t, err)
	t.Cleanup(func() { _ = peer.Close() })
	b.link, b.peer, b.rd = link, peer, bufio.NewReader(peer)
	b.expect("A", map[string]string{"98": "0", "108": "30"})
	b.send(fxFrame{kind: "A", seq: seq, body: fxLogin}.wire(b.a.Binding, brokerNow()))
	requireOK(t, link.Read(t.Context()))
}
func (b *brokerTrial) expect(kind string, want map[string]string) {
	b.t.Helper()
	b.expectTerms(kind, want, "1000", "EUR")
}
func (b *brokerTrial) expectTerms(kind string, want map[string]string, quantity, currency string) {
	t := b.t
	t.Helper()
	requireOK(t, b.peer.SetReadDeadline(time.Now().Add(time.Second)))
	prefix, err := b.rd.ReadString(1)
	requireOK(t, err)
	length, err := b.rd.ReadString(1)
	requireOK(t, err)
	if prefix != "8=FIX.4.4\x01" || !strings.HasPrefix(length, "9=") {
		t.Fatal("FIX envelope")
	}
	n, err := strconv.Atoi(length[2 : len(length)-1])
	requireOK(t, err)
	if n > 2048 || n <= 0 {
		t.Fatal("length")
	}
	buf := make([]byte, n+7)
	_, err = io.ReadFull(b.rd, buf)
	requireOK(t, err)
	var sum byte
	for _, c := range []byte(prefix + length + string(buf[:n])) {
		sum += c
	}
	if string(buf[n:]) != fmt.Sprintf("10=%03d\x01", sum) {
		t.Fatal("checksum")
	}
	b.out++
	want["35"], want["34"], want["49"], want["56"] = kind, strconv.Itoa(b.out), b.a.Target, b.a.Sender
	if kind == "D" || kind == "H" {
		want["1"], want["55"], want["460"], want["11"], want["54"] = b.a.Alias, b.a.Pair, "4", b.r.Intent.ClientID(), b.side
	}
	if kind == "D" {
		want["38"], want["44"], want["15"], want["40"], want["59"] = quantity, b.price, currency, "2", "3"
	}
	fields := map[string]string{}
	for _, field := range strings.Split(string(buf[:n-1]), "\x01") {
		tag, v, _ := strings.Cut(field, "=")
		if fields[tag] != "" {
			t.Fatal("duplicate", tag)
		}
		fields[tag] = v
	}
	for k, v := range want {
		if fields[k] != v {
			t.Fatal(kind, k, v, fields[k])
		}
	}
	if _, err := time.Parse(brokerStamp, fields["52"]); err != nil || kind == "D" && fields["52"] != fields["60"] || fields["43"] != "" {
		t.Fatal("timestamp or retry")
	}
}
func (b *brokerTrial) send(frame string) {
	b.t.Helper()
	requireOK(b.t, b.peer.SetWriteDeadline(time.Now().Add(time.Second)))
	_, err := io.WriteString(b.peer, frame)
	requireOK(b.t, err)
}
func (b *brokerTrial) submit() {
	b.t.Helper()
	requireOK(b.t, b.link.Submit(b.t.Context(), b.control, b.r))
	b.expect("D", map[string]string{})
}
func (b *brokerTrial) exec(seq int, id, typ, state, leaves, cum, last, fee string, at time.Time, replay bool) string {
	b.t.Helper()
	return b.fillPrice(seq, id, typ, state, leaves, cum, last, fee, at, replay, b.price, b.price)
}
func (b *brokerTrial) fillPrice(seq int, id, typ, state, leaves, cum, last, fee string, at time.Time, replay bool, price, avg string) string {
	b.t.Helper()
	stamp := at.Format(brokerStamp)
	if cum == "0" {
		avg = "0"
	}
	side := fmt.Sprintf("37=BR-%s|11=%s|17=%s|150=%s|39=%s|", b.r.Intent.Trigger, b.r.Intent.ClientID(), id, typ, state)
	if state == "8" {
		side += "103=3|"
	}
	side += fmt.Sprintf("1=%s|55=%s|460=4|54=%s|38=1000|40=2|44=%s|15=EUR|59=3|", b.a.Alias, b.a.Pair, b.side, b.price)
	if typ == "F" {
		side += "32=" + last + "|31=" + price + "|"
	}
	side += fmt.Sprintf("151=%s|14=%s|6=%s|75=%s|60=%s|", leaves, cum, avg, at.Format("20060102"), stamp)
	if typ == "F" {
		side += "12=" + fee + "|13=3|479=USD|"
	}
	if !replay {
		return fxFrame{kind: "8", seq: seq, body: side}.wire(b.a.Binding, at)
	}
	raw := fmt.Sprintf("35=8|49=%s|56=%s|34=%d|43=Y|52=%s|122=%s|", b.a.Sender, b.a.Target, seq, brokerNow().Format(brokerStamp), stamp) + side
	raw = strings.ReplaceAll(raw, "|", "\x01")
	wire := fmt.Sprintf("8=FIX.4.4\x019=%d\x01%s", len(raw), raw)
	var check byte
	for _, c := range []byte(wire) {
		check += c
	}
	return wire + fmt.Sprintf("10=%03d\x01", check)
}
func (b *brokerTrial) apply(raw string) {
	b.t.Helper()
	b.send(raw)
	requireOK(b.t, b.link.Read(b.t.Context()))
}
func (b *brokerTrial) refused() {
	b.t.Helper()
	if err := b.link.Submit(b.t.Context(), b.control, b.r); err == nil {
		b.t.Fatal("unexpected write")
	}
}
func (b *brokerTrial) lookup() {
	b.t.Helper()
	requireOK(b.t, b.link.Lookup(b.t.Context(), b.r.Intent.ClientID()))
	b.expect("H", map[string]string{})
}

func TestBrokerDisconnectReplay(t *testing.T) {
	b := newBroker(t, "1")
	b.submit()
	ctx := t.Context()
	first := brokerNow()
	b.apply(b.exec(2, "F1", "F", "1", "600", "400", "400", "0.04", first, false))
	expect(t, b.d.b, `(SELECT credit=600 AND margin=12 FROM fx_broker_holds) AND (SELECT count(*)=1 FROM venue_fills)`)
	requireOK(t, b.peer.Close())
	if err := b.link.Read(ctx); err == nil {
		t.Fatal("no disconnect")
	}
	late := brokerNow()
	b.db = postgres.New(b.d.b)
	b.connect(4)
	b.expect("2", map[string]string{"7": "3", "16": "3"})
	b.refused()
	if err := b.link.Lookup(ctx, b.r.Intent.ClientID()); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	b.apply(b.exec(3, "F2", "F", "2", "0", "1000", "600", "0.06", late, true))
	b.apply(b.exec(2, "F1", "F", "1", "600", "400", "400", "0.04", first, true))
	b.lookup()
	b.apply(b.exec(5, "0", "I", "2", "0", "1000", "", "", brokerNow(), false))
	expect(t, b.d.a, `(SELECT next_in=6 AND next_out=6 AND NOT review FROM fx_trade_heads) AND
 (SELECT count(*)=1 FROM fx_trade_sent WHERE kind='D') AND (SELECT count(*)=2 FROM venue_fills) AND
 (SELECT count(*)=1 FROM fx_trade_received WHERE outcome='DUPLICATE') AND (SELECT sum(fee)=0.10 FROM hedge_fill_costs) AND
 (SELECT count(*)=2 FROM journals WHERE purpose='broker') AND (SELECT net=0 FROM positions) AND
 (SELECT state='FILLED' AND filled=1000 FROM venue_orders) AND NOT EXISTS(SELECT FROM fx_broker_holds)`)
	t.Log("FIX 4.4 loopback: A1 D2 | reconnect A3 ResendRequest4 H5 | 1 order, 400+600 filled, 1 duplicate, 2 postings, 0.10 USD fees")
}

// Each V case gets a new isolated PostgreSQL schema and its own loopback
// session. The synthetic account cannot attest to C2 broker certification.
func TestBrokerContract(t *testing.T) {
	t.Run("V01", func(t *testing.T) {
		b := newBroker(t, "1")
		b.submit()
		b.refused()
		expect(t, b.d.b, `(SELECT count(*)=1 AND bool_and(state='SENDING' AND client_order_id=$1 AND side='BUY' AND quantity=1000 AND limit_price=1.121) FROM venue_orders)
   AND (SELECT count(*)=1 FROM fx_trade_sent WHERE kind='D') AND (SELECT credit=1000 AND margin=20 AND fee_cap=0.10 FROM fx_broker_holds)`, b.r.Intent.ClientID())
		code(t, b.d.migrate(t.Context(), b.down), "LP007")
	})
	t.Run("V02", func(t *testing.T) {
		b := newBroker(t, "1")
		b.submit()
		at := brokerNow()
		b.apply(b.exec(2, "F1", "F", "2", "0", "1000", "1000", "0.10", at, false))
		if err := b.link.Lookup(t.Context(), "other-client"); err == nil {
			t.Fatal("unknown lookup")
		}
		b.lookup()
		b.apply(b.exec(3, "0", "I", "2", "0", "1000", "", "", brokerNow(), false))
		expect(t, b.d.b, `(SELECT trade_id=$1 AND quantity=1000 AND price=1.121 AND executed_at=$2 FROM venue_fills) AND
   (SELECT fee=0.10 AND asset='USD' FROM hedge_fill_costs) AND (SELECT count(*)=1 FROM fx_trade_received WHERE outcome='STATUS')`, at.Format("20060102")+"-F1", at)
	})
	t.Run("V03", func(t *testing.T) {
		b := newBroker(t, "1")
		b.submit()
		b.apply(b.exec(2, "F1", "F", "1", "600", "400", "400", "0.04", brokerNow(), false))
		assertPending(t, b.d.b, b.r.Intent.Key, "600", "0")
		at := brokerNow()
		b.apply(b.exec(3, "X1", "C", "C", "0", "400", "", "", at, false))
		b.apply(b.exec(3, "X1", "C", "C", "0", "400", "", "", at, true))
		assertPending(t, b.d.b, b.r.Intent.Key, "0", "0")
		expect(t, b.d.b, `(SELECT state='CANCELED' AND filled=400 AND in_flight=0 FROM venue_orders)
    AND NOT EXISTS(SELECT FROM fx_broker_holds) AND (SELECT count(*)=1 FROM venue_fills)
    AND (SELECT net=-600 FROM positions) AND (SELECT count(*)=1 FROM hedge_tasks WHERE terminal_order_id IS NOT NULL)`)
	})
	t.Run("V04", func(t *testing.T) {
		b := newBroker(t, "1")
		b.submit()
		b.apply(b.exec(2, "R1", "8", "8", "0", "0", "", "", brokerNow(), false))
		expect(t, b.d.b, `(SELECT state='REJECTED' AND in_flight=0 FROM venue_orders) AND
    (SELECT reason='LIMIT' FROM fx_trade_received WHERE outcome='APPLIED') AND NOT EXISTS(SELECT FROM venue_fills)
    AND NOT EXISTS(SELECT FROM fx_broker_holds) AND (SELECT net=-1000 FROM positions)`)
	})
	t.Run("V05", func(t *testing.T) {
		b := newBroker(t, "2")
		old := b.r.Rules
		for _, change := range []func(*spot.Rules){
			func(r *spot.Rules) { r.Quantity.Min = units(t, "1001") }, func(r *spot.Rules) { r.Quantity.Step = units(t, "600") },
			func(r *spot.Rules) { r.Price.Step = units(t, "0.01") }, func(r *spot.Rules) { r.MinNotional = units(t, "1120") },
		} {
			change(&b.r.Rules)
			b.refused()
			b.r.Rules = old
		}
		b.r.FeePerBase = units(t, "0.000011")
		b.refused()
		b.r.FeePerBase = units(t, "0.0001")
		b.submit()
		b.apply(b.exec(2, "S1", "F", "2", "0", "1000", "1000", "0.10", brokerNow(), false))
		expect(t, b.d.b, `(SELECT count(*)=1 FROM fx_trade_sent WHERE kind='D') AND
   (SELECT balance=-1000 FROM ledger_accounts WHERE account_key='broker-pos' AND currency='EUR') AND
   (SELECT balance=1118.90 FROM ledger_accounts WHERE account_key='broker-pos' AND currency='USD')`)
	})
	t.Run("V06", func(t *testing.T) {
		b := newBroker(t, "1")
		old := b.x
		b.x.Credit = units(t, "999")
		b.observe("insufficient-credit", true)
		b.refused()
		b.x = old
		b.x.Used = units(t, "180")
		b.observe("insufficient-margin", true)
		b.refused()
		b.x = old
		b.x.Base = units(t, "1")
		b.observe("position-mismatch", false)
		b.refused()
		b.x = old
		b.x.Deposit = units(t, "201")
		b.observe("margin-mismatch", false)
		b.refused()
		b.x = old
		if ok, err := b.db.ObserveBroker(t.Context(), b.x); ok || err == nil {
			t.Fatal("stale statement accepted", ok, err)
		}
		// A later deposit matching the previous mismatching statement
		// cannot retroactively authorize that stale observation.
		apply(t.Context(), b.d.a, post(postgres.Journal{Entity: "issuer", Kind: "OPENING", Reference: "margin-added", Purpose: "fixture", Actor: "operator",
			Lines: []postgres.Entry{{Account: "broker-margin", Currency: "USD", Side: "D", Amount: "1"}, {Account: "capital", Currency: "USD", Side: "C", Amount: "1"}}})).check(t, nil, false)
		b.refused()
		expect(t, b.d.b, "NOT EXISTS(SELECT FROM venue_orders)")
		b.x.Deposit = units(t, "201")
		b.observe("verified", true)
		b.submit()
		expect(t, b.d.b, `(SELECT count(*)=1 FROM fx_trade_sent WHERE kind='D') AND (SELECT count(*)=2 FROM fx_broker_checks WHERE NOT matched)
    AND (SELECT balance=201 FROM ledger_accounts WHERE account_key='broker-margin')
    AND (SELECT bool_and(bank=0 AND venue=0) FROM currency_exposures)`)
	})
	t.Run("V07", func(t *testing.T) {
		b := newBroker(t, "1")
		b.r.Interval = time.Minute
		b.submit()
		b.apply(b.exec(2, "R1", "8", "8", "0", "0", "", "", brokerNow(), false))
		b.lookup()
		b.apply(b.exec(3, "0", "I", "8", "0", "0", "", "", brokerNow(), false))
		b.r.Intent.Trigger = "second"
		for range 4 {
			b.refused()
		}
		expect(t, b.d.b, `(SELECT count(*)=1 FROM fx_trade_sent WHERE kind='D') AND (SELECT count(*)=1 FROM fx_trade_sent WHERE kind='H')`)
		execute(t, b.d.a, "UPDATE hedge_send_slots SET next_us=1")
		b.submit()
		expect(t, b.d.b, `(SELECT count(*)=2 FROM fx_trade_sent WHERE kind='D')`)
	})
	t.Run("V08", func(t *testing.T) {
		b := newBroker(t, "1")
		b.book(3, "999")
		b.refused()
		requireOK(t, b.db.CloseFeed(t.Context(), b.a.Source, b.r.MarketSession))
		b.refused()
		b.feed("1000")
		b.submit()
		expect(t, b.d.b, `(SELECT count(*)=1 FROM fx_trade_sent WHERE kind='D') AND (SELECT market_session=$1 FROM fx_dispatches)`, b.r.MarketSession)
	})
	t.Run("V09", func(t *testing.T) {
		b := newBroker(t, "1")
		b.policy(false, 1)
		b.refused()
		b.connect(2)
		b.r.Revision = 2
		b.refused()
		b.policy(true, 2)
		b.refused()
		b.r.Revision = 3
		_, err := b.db.ChangeExecution(t.Context(), stopExecution())
		requireOK(t, err)
		b.refused()
		expect(t, b.d.b, `NOT EXISTS(SELECT FROM venue_orders) AND NOT EXISTS(SELECT FROM fx_trade_sent WHERE kind='D')`)
	})
	t.Run("V10", func(t *testing.T) {
		b := newBroker(t, "1")
		b.submit()
		requireOK(t, b.peer.Close())
		if err := b.link.Read(t.Context()); err == nil {
			t.Fatal("missing disconnect")
		}
		at := brokerNow()
		b.connect(3)
		b.expect("2", map[string]string{"7": "2", "16": "2"})
		b.apply(b.exec(2, "E1", "F", "2", "0", "1000", "1000", "0.10", at, true))
		b.lookup()
		b.apply(b.exec(4, "0", "I", "2", "0", "1000", "", "", brokerNow(), false))
		expect(t, b.d.b, `(SELECT count(*)=1 FROM fx_trade_sent WHERE kind='D') AND (SELECT count(*)=1 FROM venue_fills) AND (SELECT net=0 FROM positions)`)
	})
	t.Run("V11", testBrokerScopes)
	t.Run("V12", testBrokerProof)
}

func testBrokerScopes(t *testing.T) {
	b := newBroker(t, "1")
	b.submit()
	at := brokerNow()
	b.apply(b.exec(2, "E1", "F", "2", "0", "1000", "1000", "0.10", at, false))
	b.apply(b.exec(3, "E1", "F", "2", "0", "1000", "1000", "0.10", at, true))
	b.send(b.exec(4, "E1", "F", "2", "0", "1000", "1000", "0.09", at, true))
	if err := b.link.Read(t.Context()); !errors.Is(err, venue.ErrConflict) {
		t.Fatal(err)
	}
	expect(t, b.d.b, `(SELECT review FROM fx_trade_heads) AND (SELECT count(*)=1 FROM venue_fills)
   AND (SELECT count(*)=1 FROM fx_trade_received WHERE outcome='DUPLICATE') AND (SELECT count(*)=1 FROM fx_trade_received WHERE outcome='CONFLICT')`)
	b.connect(5)
	more := riskFill(t, b.r.Intent.Key, 10003, "-1000", "1.12", 0)
	more.At = brokerNow()
	apply(t.Context(), b.d.a, riskPost(more)).check(t, nil, false)
	b.r.Intent.Trigger = "second"
	b.x.Base, b.x.Quote = units(t, "1000"), riskUnits(t, "-1121.1")
	b.observe("position-verified", true)
	b.refused()
	// Same day and ExecID on a different execution account must not collide.
	b.a.Alias, b.a.Position, b.a.Collateral, b.a.Sender = "paper2", "broker-pos-2", "broker-margin-2", "TRADES2"
	execute(t, b.d.a, `INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency)
 SELECT entity_id,account_key||'-2',category,owner_key,replace(subaccount,'paper1.','paper2.'),currency FROM ledger_accounts WHERE category='BROKER'`)
	apply(t.Context(), b.d.a, post(postgres.Journal{Entity: "issuer", Kind: "OPENING", Reference: "secondary-collateral", Purpose: "fixture", Actor: "operator",
		Lines: []postgres.Entry{{Account: "broker-margin-2", Currency: "USD", Side: "D", Amount: "200"}, {Account: "capital", Currency: "USD", Side: "C", Amount: "200"}}})).check(t, nil, false)
	b.policy(true, 0)
	b.x.Account, b.x.Base, b.x.Quote = b.a, riskUnits(t, "0"), riskUnits(t, "0")
	b.observe("second", true)
	b.out = 0
	b.connect(1)
	b.submit()
	b.apply(b.exec(2, "E1", "F", "2", "0", "1000", "1000", "0.10", brokerNow(), false))
	expect(t, b.d.b, `(SELECT count(*)=2 AND count(DISTINCT venue_account)=2 FROM venue_fills WHERE trade_id LIKE '%-E1') AND (SELECT sum(fee)=0.20 FROM hedge_fill_costs)`)
}

func testBrokerProof(t *testing.T) {
	b := newBroker(t, "1")
	for _, name := range []string{"00006_capacity", "00012_orders", "00013_funding", "00014_settlement", "00016_recon", "00017_statements"} {
		extendSchema(t, b.d, name)
	}
	b.submit()
	buy := brokerNow()
	b.apply(b.exec(2, "E1", "F", "2", "0", "1000", "1000", "0.10", buy, false))
	// Offset both synthetic initial risk fixtures so booked external fills,
	// local trial and broker positions can all reconcile against the same cut.
	opening := riskFill(t, b.r.Intent.Key, 10003, "1000", "1.12", 0)
	opening.At = brokerNow()
	apply(t.Context(), b.d.a, riskPost(opening)).check(t, nil, false)
	first := b.r.Intent.ClientID()
	b.side, b.price, b.r.Intent.Trigger = "2", "1.119", "hedge-two"
	b.refused()
	b.x.Base, b.x.Quote = units(t, "1000"), riskUnits(t, "-1121.1")
	b.observe("intra-day", true)
	b.submit()
	sell := brokerNow()
	b.apply(b.exec(3, "E2", "F", "2", "0", "1000", "1000", "0.10", sell, false))
	b.x.Base, b.x.Quote = riskUnits(t, "0"), riskUnits(t, "-2.2")
	b.observe("closing", true)
	trial, err := b.db.TrialBalance(t.Context(), b.a.Entity)
	if err != nil || !trial.Balanced {
		t.Fatal(trial, err)
	}
	cap := reconCapture("broker-cut")
	for i := range cap.Brokers {
		cap.Brokers[i].Account = b.a.Alias
	}
	cut := capture(t, b.d, cap)
	stmt := sheet(cut, "fx", b.a.Alias, "broker-day",
		datum("BROKER", "EUR", "EUR", "POSITION", "0"), datum("BROKER", "USD", "USD", "POSITION", "-2.20"), datum("BROKER", "USD", "USD", "MARGIN", "200"))
	for _, z := range []struct {
		client, side, price, fill, remote string
		at                                time.Time
	}{
		{first, "BUY", "1.121", "E1", "BR-hedge-one", buy}, {b.r.Intent.ClientID(), "SELL", "1.119", "E2", "BR-hedge-two", sell},
	} {
		key := z.at.Format("20060102") + "-" + z.fill
		sym := b.a.Pair
		stmt.Rows = append(stmt.Rows, datum("ORDER", sym, z.client, "STATE", "FILLED"), datum("ORDER", sym, z.client, "QUANTITY", "1000"),
			datum("ORDER", sym, z.client, "SIDE", z.side), datum("ORDER", sym, z.client, "FILLED", "1000"), datum("ORDER", sym, z.client, "REMOTE_ID", z.remote),
			datum("FILL", sym, key, "ORDER_ID", z.client), datum("FILL", sym, key, "QUANTITY", "1000"), datum("FILL", sym, key, "PRICE", z.price),
			datum("FILL", sym, key, "FEE", "0.10"), datum("FILL", sym, key, "FEE_ASSET", "USD"), datum("FILL", sym, key, "EXECUTED_US", strconv.FormatInt(z.at.UnixMicro(), 10)))
	}
	page := statementPage(cut, stmt, recon.FX)
	apply(t.Context(), b.d.a, statementAdd(page)).check(t, nil, false)
	batch := recon.Batch{Entity: b.a.Entity, Actor: "operator", Owner: "finance", Reference: "broker-day", CutID: cut.ID, Statements: []recon.Cursor{{Source: page.Source, Cursor: page.Cursor}}}
	report := statementCompare(t, b.d, batch, nil)
	if len(report.Findings) != 0 {
		t.Fatal(report.Findings)
	}
	for _, check := range report.Checks {
		if (check.Code == "RECON-02" || check.Code == "RECON-08") && (check.Count < 1 || check.State != "MATCH") {
			t.Fatal(check)
		}
	}
}

func TestBrokerEvidenceAndRollback(t *testing.T) {
	t.Run("missing fill", func(t *testing.T) {
		b := newBroker(t, "1")
		b.submit()
		b.lookup()
		b.send(b.exec(2, "0", "I", "2", "0", "1000", "", "", brokerNow(), false))
		if err := b.link.Read(t.Context()); !errors.Is(err, venue.ErrConflict) {
			t.Fatal(err)
		}
		expect(t, b.d.b, `(SELECT review FROM fx_trade_heads) AND NOT EXISTS(SELECT FROM venue_fills) AND (SELECT credit=1000 FROM fx_broker_holds)`)
	})
	t.Run("ack then contradictory rejection", func(t *testing.T) {
		b := newBroker(t, "1")
		b.submit()
		b.apply(b.exec(2, "A1", "0", "0", "1000", "0", "", "", brokerNow(), false))
		b.send(b.exec(3, "X1", "8", "8", "0", "0", "", "", brokerNow(), false))
		if err := b.link.Read(t.Context()); !errors.Is(err, venue.ErrConflict) {
			t.Fatal(err)
		}
		expect(t, b.d.b, `(SELECT review FROM fx_trade_heads) AND (SELECT state='SENDING' FROM venue_orders) AND (SELECT credit=1000 FROM fx_broker_holds)`)
	})
	t.Run("failed final write", func(t *testing.T) {
		ctx := t.Context()
		b := newBroker(t, "1")
		b.submit()
		execute(t, b.d.b, `CREATE FUNCTION fail_broker_report() RETURNS trigger LANGUAGE plpgsql AS $$
  BEGIN RAISE EXCEPTION 'fail at receipt' USING ERRCODE='LP008'; END $$;
  CREATE TRIGGER fail_last BEFORE INSERT ON fx_trade_received FOR EACH ROW EXECUTE FUNCTION fail_broker_report()`)
		at := brokerNow()
		b.send(b.exec(2, "E1", "F", "2", "0", "1000", "1000", "0.10", at, false))
		code(t, b.link.Read(ctx), "LP008")
		expect(t, b.d.b, `(SELECT next_in=2 FROM fx_trade_heads) AND NOT EXISTS(SELECT FROM venue_fills)
   AND NOT EXISTS(SELECT FROM hedge_fill_costs) AND NOT EXISTS(SELECT FROM journals WHERE purpose='broker') AND
   (SELECT net=-1000 FROM positions) AND (SELECT credit=1000 FROM fx_broker_holds)`)
		execute(t, b.d.b, "DROP TRIGGER fail_last ON fx_trade_received")
		b.connect(3)
		b.expect("2", map[string]string{"7": "2", "16": "2"})
		// A second disconnect before the replay cannot skip the missing trade.
		b.connect(4)
		b.expect("2", map[string]string{"7": "2", "16": "3"})
		b.apply(b.exec(2, "E1", "F", "2", "0", "1000", "1000", "0.10", at, true))
		expect(t, b.d.b, `(SELECT next_in=5 FROM fx_trade_heads) AND (SELECT count(*)=1 FROM venue_fills)
   AND (SELECT count(*)=1 FROM journals WHERE purpose='broker') AND (SELECT net=0 FROM positions)
   AND NOT EXISTS(SELECT FROM fx_broker_holds)`)
	})
	t.Run("gap fill cannot replace trade", func(t *testing.T) {
		b := newBroker(t, "1")
		b.submit()
		b.connect(3)
		b.expect("2", map[string]string{"7": "2", "16": "2"})
		b.send(fxFrame{kind: "4", seq: 2, body: "123=Y|36=4|"}.wire(b.a.Binding, brokerNow()))
		if err := b.link.Read(t.Context()); !errors.Is(err, localfx.ErrProtocol) {
			t.Fatal(err)
		}
		expect(t, b.d.b, `(SELECT next_in=2 FROM fx_trade_heads) AND (SELECT count(*)=1 FROM fx_trade_sent WHERE kind='D') AND
    (SELECT credit=1000 FROM fx_broker_holds)`)
	})
	t.Run("writer fenced", func(t *testing.T) {
		b := newBroker(t, "1")
		ctx := t.Context()
		control, err := b.db.ExecutionState(ctx, b.a.Entity)
		requireOK(t, err)
		session := broker.Session{Account: b.a, Generation: 1}
		permit, out, err := b.db.AcquireBroker(ctx, session, b.r)
		requireOK(t, err)
		if out.Kind != "D" || out.Order != permit.Order {
			t.Fatal(out)
		}
		requireOK(t, b.db.CheckBrokerWrite(ctx, control, "fx-1", permit))
		bad := permit
		bad.Order.Limit = units(t, "1.122")
		if err = b.db.CheckBrokerWrite(ctx, control, "fx-1", bad); !errors.Is(err, venue.ErrUnavailable) {
			t.Fatal("unbound permit", err)
		}
		b.out = 2
		b.connect(2)
		if err = b.db.CheckBrokerWrite(ctx, control, "fx-1", permit); !errors.Is(err, venue.ErrUnavailable) {
			t.Fatal("old session", err)
		}
		if _, err = b.db.LookupBroker(ctx, session, b.r.Intent.ClientID()); err == nil {
			t.Fatal("old reader")
		}
		b.refused()
		b.lookup()
		code(t, runBrokerBypass(ctx, b), "LP005")
		expect(t, b.d.b, `(SELECT state='SENDING' FROM venue_orders) AND (SELECT credit=1000 FROM fx_broker_holds)`)
	})
}

func runBrokerBypass(ctx context.Context, b *brokerTrial) error {
	_, err := b.d.a.Exec(ctx, "UPDATE venue_orders SET state='REJECTED',external_id='unverified'")
	return err
}

func TestBrokerRecurringAverage(t *testing.T) {
	b := newBroker(t, "1")
	b.submit()
	b.apply(b.fillPrice(2, "Q1", "F", "1", "600", "400", "400", "0.04", brokerNow(), false, "1.12", "1.12"))
	at := brokerNow()
	b.apply(b.fillPrice(3, "Q2", "F", "1", "300", "700", "300", "0.03", at, false, "1.121", "1.120428571428571429"))
	b.apply(b.fillPrice(3, "Q2", "F", "1", "300", "700", "300", "0.03", at, true, "1.121", "1.120428571428571429"))
	expect(t, b.d.b, `(SELECT state='PARTIAL' AND filled=700 FROM venue_orders)
 AND (SELECT count(*)=2 AND sum(quantity*price)=784.30 FROM venue_fills)
 AND (SELECT count(*)=2 FROM journals WHERE purpose='broker')
 AND (SELECT sum(fee)=0.07 FROM hedge_fill_costs)
 AND (SELECT credit=300 FROM fx_broker_holds)
 AND (SELECT NOT review FROM fx_trade_heads)`)
	b.apply(b.fillPrice(4, "Q3", "F", "2", "0", "1000", "300", "0.03", brokerNow(), false, "1.121", "1.1206"))
	expect(t, b.d.b, `(SELECT count(*)=3 AND sum(quantity*price)=1120.60 FROM venue_fills)
 AND (SELECT state='FILLED' AND filled=1000 FROM venue_orders)
 AND (SELECT count(*)=3 FROM journals WHERE purpose='broker')
 AND NOT EXISTS(SELECT FROM fx_broker_holds)`)
}
