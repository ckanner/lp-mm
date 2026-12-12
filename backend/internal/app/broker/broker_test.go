package broker

import (
	"bytes"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/fx"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

var at = time.Unix(600, 0).UTC()

func n(str string) amount.Decimal {
	x, err := amount.ParseSigned(str, amount.MaxScale)
	if err != nil {
		panic(err)
	}
	return x
}
func session() Session {
	return Session{Account: Account{Binding: fx.Binding{Source: market.Source{Venue: "demo", Pair: "EUR/USD"}, Sender: "BROKER", Target: "DESK"},
		Entity: "issuer", Alias: "test", Position: "broker-pos", Collateral: "broker-margin", Trading: "desk", Expense: "fees"}, Generation: 1}
}
func report(s Session) Report {
	o := venue.Order{Key: venue.Key{Venue: s.Venue, Account: s.Alias, Pair: s.Pair, ClientID: "dedicated"}, Side: venue.Buy, Quantity: n("1000"), Limit: n("1.121")}
	return Report{Evidence: venue.Evidence{Order: o, OrderID: "BR", State: venue.Partial, Filled: n("400"), At: at}, ExecID: "E1", Type: "F", Leaves: n("600"), Last: n("400"), Average: n("1.12"), Price: n("1.12"), Fee: n("0.04")}
}

func TestAccountAndAuthority(t *testing.T) {
	s := session()
	x := Statement{Account: s.Account, Proof: "statement1", At: at, Until: at.Add(time.Second), Credit: n("1000"), Deposit: n("100"), Used: n("80"), Base: n("-12")}
	if !x.Valid() {
		t.Fatal(x)
	}
	for _, edit := range []func(*Statement){
		func(y *Statement) { y.Collateral = y.Position }, func(y *Statement) { y.Proof = "" }, func(y *Statement) { y.Until = y.At },
		func(y *Statement) { y.Base = n("0.001") }, func(y *Statement) { y.Credit = n("-1") }, func(y *Statement) { y.Used = n("101") },
		func(y *Statement) { y.Pair = "USD/JPY"; y.Deposit = n("100.01") }, func(y *Statement) { y.Alias = "key=secret" },
	} {
		bad := x
		edit(&bad)
		if bad.Valid() {
			t.Fatal(bad)
		}
	}
	r := report(s)
	for _, x := range []Outbound{{Session: s, Sequence: 1, Kind: Admin, SentAt: at}, {Session: s, Sequence: 2, Kind: Resend, First: 1, Last: 2, SentAt: at},
		{Session: s, Sequence: 3, Kind: Submit, Order: r.Order, SentAt: at}, {Session: s, Sequence: 4, Kind: Status, Order: r.Order, SentAt: at}} {
		if !x.Valid() {
			t.Fatal(x)
		}
		wrong := x
		wrong.Kind = "9"
		if wrong.Valid() {
			t.Fatal(wrong)
		}
		wrong = x
		wrong.Sequence = 0
		if wrong.Valid() {
			t.Fatal(wrong)
		}
	}
	e := Inbound{Session: s, Sequence: 1, Kind: Admin, SentAt: at}
	if !e.Valid() {
		t.Fatal(e)
	}
	e.Kind, e.Sequence, e.Report = Exec, 2, r
	if !e.Valid() {
		t.Fatal(e)
	}
	e.Original = at.Add(-time.Second)
	if e.Valid() {
		t.Fatal("execution after original send")
	}
	e.SentAt, e.Original = at.Add(time.Second), at
	if !e.Valid() {
		t.Fatal(e)
	}
	e.Generation = 0
	if e.Valid() {
		t.Fatal(e)
	}
}

func TestProtectedLimitsBothSides(t *testing.T) {
	s := session()
	k := risk.Key{Entity: s.Entity, Instrument: s.Pair}
	r := Request{Intent: hedge.Intent{Key: k, Trigger: "trade"}, Revision: 1, MarketSession: 1, MarginPerBase: n("0.02"), FeePerBase: n("0.0001"), Interval: time.Second,
		Rules: spot.Rules{Pair: s.Pair, Quantity: spot.Grid{Min: n("100"), Max: n("2000"), Step: n("100")}, Price: spot.Grid{Min: n("0.5"), Max: n("2"), Step: n("0.001")}, MinNotional: n("1")}}
	b := market.Snapshot{Source: s.Source, Session: 1, Version: 1, At: at, ValidUntil: at.Add(time.Second),
		Bids: []market.Level{{Price: n("1.119"), Quantity: n("600")}, {Price: n("1.118"), Quantity: n("400")}},
		Asks: []market.Level{{Price: n("1.121"), Quantity: n("400")}, {Price: n("1.122"), Quantity: n("600")}}}
	if !r.Valid(s) {
		t.Fatal(r)
	}
	for _, tc := range []struct{ q, limit, price string }{
		{"1000", "1.1221", "1.122"}, {"1000", "1.122", ""}, {"1100", "2", ""}, {"900.01", "2", ""},
		{"-1000", "1.1179", "1.118"}, {"-1000", "1.118", ""}, {"-1100", "1", ""}, {"0", "1", ""},
	} {
		d := risk.Decision{Key: k, Sendable: n(tc.q), LimitPrice: n(tc.limit), At: at}
		p, ok := r.Select(s.Account, d, b)
		if ok != (tc.price != "") || ok && (p.Order.Limit.String() != tc.price || p.Margin != n("20") || p.Fee != n("0.1")) {
			t.Fatal(tc, p, ok)
		}
		d.At = b.ValidUntil
		if _, ok = r.Select(s.Account, d, b); ok {
			t.Fatal("stale")
		}
	}
	r.MarginPerBase = n("-1")
	if r.Valid(s) {
		t.Fatal("negative margin")
	}
}

func TestReportValidationAndAmount(t *testing.T) {
	s := session()
	r := report(s)
	p := Prior{Order: r.Order, Claimed: at, FeeCap: n("0.1")}
	f, ok := r.Resolve(p)
	if !r.Valid(s) || !ok || f.FeeAsset != "USD" || f.TradeID != "19700101-E1" || f.Quantity != n("400") {
		t.Fatal(r, f, ok)
	}
	for _, change := range []func(*Report){
		func(x *Report) { x.OrderID = "0" }, func(x *Report) { x.ExecID = "0" }, func(x *Report) { x.Order.Key.Account = "other" },
		func(x *Report) { x.Order.Key.Pair = "USD/EUR" }, func(x *Report) { x.Order.Side = venue.Sell },
		func(x *Report) { x.Last = n("500") }, func(x *Report) { x.Price = n("1.122") }, func(x *Report) { x.Fee = n("0.001") },
		func(x *Report) { x.Leaves = n("500") }, func(x *Report) { x.Type = "G" }, func(x *Report) { x.Reason = "LIMIT" },
		func(x *Report) { x.State, x.Leaves = venue.Filled, n("0") }, func(x *Report) { x.State = venue.Unknown },
	} {
		wrong := r
		change(&wrong)
		if wrong.Valid(s) || bytes.Equal(wrong.Digest(), r.Digest()) {
			t.Fatal(wrong)
		}
	}
	for _, change := range []func(*Prior){
		func(x *Prior) { x.FeeCap = n("0.01") }, func(x *Prior) { x.Remote = "other" }, func(x *Prior) { x.Claimed = at.Add(time.Second) },
		func(x *Prior) { x.State = venue.Rejected }, func(x *Prior) { x.Value = n("1") }, func(x *Prior) { x.Filled = n("400") },
	} {
		wrong := p
		change(&wrong)
		if _, ok = r.Resolve(wrong); ok {
			t.Fatal(wrong)
		}
	}
	r.Fee = n("0")
	f, ok = r.Resolve(p)
	if !ok || f.FeeAsset != "" {
		t.Fatal(f)
	}
	p.Filled, p.Value, p.State = n("400"), n("448"), venue.Partial
	r.Type, r.ExecID, r.Last, r.Price = "I", "0", n("0"), n("0")
	if !r.Valid(s) {
		t.Fatal(r)
	}
	if f, ok = r.Resolve(p); !ok || f != (venue.Fill{}) {
		t.Fatal(f, ok)
	}
	r.State, r.Type, r.ExecID, r.Leaves = venue.Canceled, "C", "X1", n("0")
	if !r.Valid(s) {
		t.Fatal(r)
	}
	r.State, r.Type, r.Filled, r.Average = venue.Rejected, "8", n("0"), n("0")
	r.Reason = "LIMIT"
	if !r.Valid(s) {
		t.Fatal(r)
	}
	if _, ok = r.Resolve(p); ok {
		t.Fatal("rejected after fill")
	}
	r.State, r.Type, r.Reason, r.Leaves = venue.Accepted, "0", "", n("1000")
	if !r.Valid(s) {
		t.Fatal(r)
	}
}

func TestBrokerCapacity(t *testing.T) {
	p := Plan{Order: report(session()).Order, Margin: n("20"), Fee: n("0.1")}
	if !p.Covered("1000", "20.1") || p.Covered("1000", "20.09") || p.Covered("999", "25") || p.Covered("", "") || p.Covered("1e6", "20.1") {
		t.Fatal("credit or margin")
	}
}

func TestAveragePriceRounding(t *testing.T) {
	s := session()
	r := report(s)
	p := Prior{Order: r.Order, Claimed: at, State: venue.Partial, Filled: n("400"), Value: n("448"), Fees: n("0.04"), FeeCap: n("0.1")}
	r.ExecID, r.Price, r.Filled, r.Last, r.Leaves, r.Fee = "E2", n("1.121"), n("700"), n("300"), n("300"), n("0.03")
	r.Average = n("1.120428571428571429")
	fill, ok := r.Resolve(p)
	if !r.Valid(s) || !ok || fill.Quantity != n("300") || fill.Price != n("1.121") {
		t.Fatal("rounded average rejected", fill)
	}
	for _, bad := range []string{"1.120428571428571428", "1.12042857142857143", "1.12"} {
		changed := r
		changed.Average = n(bad)
		if _, ok := changed.Resolve(p); ok {
			t.Fatal("incorrect avg accepted", bad)
		}
	}
	r.Type, r.ExecID, r.Last, r.Price, r.Fee = "I", "0", n("0"), n("0"), n("0")
	p.Filled, p.Value, p.Fees = r.Filled, n("784.30"), n("0.07")
	if _, ok = r.Resolve(p); !ok {
		t.Fatal("status ignored prior amount")
	}
	r.Filled, r.Leaves, p.Filled, p.Value = n("0"), n("1000"), n("0"), n("0")
	r.Type, r.State, r.Average = "0", venue.Accepted, n("0")
	if _, ok = r.Resolve(p); !ok {
		t.Fatal("empty ACK")
	}
	p.Value = n("1")
	if _, ok = r.Resolve(p); ok {
		t.Fatal("empty ACK hid value")
	}
	// Ties use round-to-nearest-even, never always up or down.
	for _, pair := range [][2]string{{"1.000000000000000001", "0.5"}, {"1.000000000000000003", "0.500000000000000002"}} {
		if !matchesAverage(n(pair[0]), n("2"), n(pair[1])) {
			t.Fatal(pair)
		}
	}
}
