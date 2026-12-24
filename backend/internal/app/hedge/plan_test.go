package hedge

import (
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func n(s string) amount.Decimal {
	x, err := amount.ParseSigned(s, 18)
	if err != nil {
		panic(err)
	}
	return x
}

var at = time.Unix(200, 0).UTC()
var intent = Intent{Key: risk.Key{Entity: "desk", Instrument: "BTC/USDT"}, Trigger: "fill-8"}

func fixture(name string) Offer {
	rules := spot.Rules{Pair: intent.Instrument, Price: spot.Grid{Min: n("0.01"), Max: n("200"), Step: n("0.01")}, Quantity: spot.Grid{Min: n("0.01"), Max: n("1"), Step: n("0.01")}, MinNotional: n("0.1")}
	route := spot.Route{Venue: name, Account: "test", Rules: rules, Enabled: true, AuthoritativeHistory: true, Starts: at.Add(-time.Hour), Ends: at.Add(time.Hour), MaxAge: time.Second}
	return Offer{Route: Route{Route: route, Revision: 8, Session: 1, Trading: "desk", Inventory: "inventory", Expense: "fee", FeeBasis: QuoteFee, FeeRate: n("0.001"), SendInterval: time.Second},
		Book: market.Snapshot{Source: market.Source{Venue: name, Pair: intent.Instrument}, Session: 1, Version: 5, PolicyRevision: 9, At: at, ValidUntil: at.Add(time.Second),
			Bids: []market.Level{{Price: n("99.9"), Quantity: n("0.08")}, {Price: n("99.8"), Quantity: n("0.2")}},
			Asks: []market.Level{{Price: n("100.2"), Quantity: n("0.08")}, {Price: n("100.3"), Quantity: n("0.2")}}},
		Balances: []venue.Balance{{Asset: "BTC", Available: n("1")}, {Asset: "USDT", Available: n("100")}}}
}
func decision(q, protect string) risk.Decision {
	return risk.Decision{Key: intent.Key, Revision: 1, ConfigRevision: 4, Mode: risk.Normal, Reason: "ELIGIBLE", Net: n(q).Neg(), Sendable: n(q), LimitPrice: n(protect), At: at}
}
func TestSelectionAndFeeHold(t *testing.T) {
	min := n("0.01")
	a, b := fixture("alpha"), fixture("beta")
	b.FeeRate = n("0.01")
	b.Book.Asks = []market.Level{{Price: n("100.1"), Quantity: n("0.2")}}
	b.Book.Bids = []market.Level{{Price: n("100"), Quantity: n("0.2")}}
	for _, d := range []risk.Decision{decision("0.179", "102"), decision("-0.179", "98")} {
		p, e := Pick(intent, d, min, []Offer{b, a})
		if e != nil || p.Order.Quantity != n("0.17") || p.Order.Key.Venue != "alpha" || p.Order.Key.ClientID != intent.ClientID() || !Recheck(p, d, min, a) {
			t.Fatal(e, p)
		}
		holds := p.Charges(p.Order.Quantity, p.FeeCap)
		if p.Order.Side == venue.Buy {
			if p.Order.Limit != n("100.3") || p.Effective != n("17.060043") || p.FeeCap != n("0.017051") || len(holds) != 1 || holds[0] != (Charge{"USDT", n("17.068051")}) {
				t.Fatal(p, holds)
			}
		} else {
			if p.Order.Side != venue.Sell || p.Order.Limit != n("99.8") || p.Effective != n("16.957026") || len(holds) != 2 || holds[0] != (Charge{"BTC", n("0.17")}) || holds[1] != (Charge{"USDT", n("0.016983")}) {
				t.Fatal(p, holds)
			}
		}
	}
	d := decision("0.17", "102")
	for _, offers := range [][]Offer{{fixture("z"), a}, {a, fixture("z")}} {
		p, e := Pick(intent, d, min, offers)
		if e != nil || p.Order.Key.Venue != "alpha" {
			t.Fatal(e, p)
		}
	}
	if (Intent{Key: intent.Key, Trigger: "fill-9"}).ClientID() == intent.ClientID() || len(intent.ClientID()) > 36 {
		t.Fatal("unstable identity")
	}
}
func TestRefuseUnsafeOrUnavailable(t *testing.T) {
	d := decision("0.17", "101")
	min := n("0.01")
	a := fixture("alpha")
	p, err := Pick(intent, d, min, []Offer{a})
	if err != nil {
		t.Fatal(err)
	}
	denied := func(d risk.Decision, off Offer) {
		t.Helper()
		if _, e := Pick(intent, d, min, []Offer{off}); !errors.Is(e, venue.ErrUnavailable) || Recheck(p, d, min, off) {
			t.Fatal(d, off, e)
		}
	}
	denied(decision("0", "101"), a)
	denied(decision("0.009", "101"), a)
	denied(decision("0.17", "100.39"), a)
	denied(decision("-0.17", "99.71"), a)
	if _, err := Pick(intent, decision("0.29", "101"), min, []Offer{a}); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	for _, change := range []func(*Offer){
		func(x *Offer) { x.Enabled = false }, func(x *Offer) { x.Book.Session++ },
		func(x *Offer) { x.Book.ValidUntil = at }, func(x *Offer) { x.Book.At = at.Add(time.Second) },
		func(x *Offer) { x.Rules.Quantity.Step = amount.Decimal{} }, func(x *Offer) { x.FeeRate = n("1") },
		func(x *Offer) { x.Balances[1].Available = n("17.06805"); x.Balances[1].Frozen = n("100") },
		func(x *Offer) { x.Expense = x.Inventory }, func(x *Offer) { x.Book.Asks[1].Price = n("100.33"); x.Rules.Price.Step = n("0.1") },
	} {
		x := fixture("alpha")
		change(&x)
		denied(d, x)
	}
	for _, change := range []func(*Plan){
		func(p *Plan) { p.PositionRevision++ }, func(p *Plan) { p.ConfigRevision++ }, func(p *Plan) { p.Order.Key.Account = "other" }, func(p *Plan) { p.FeeCap = n("0.01") },
	} {
		copy := p
		change(&copy)
		if Recheck(copy, d, min, a) {
			t.Fatal(copy)
		}
	}
	if Recheck(p, decision("0.16", "101"), min, a) || Recheck(p, decision("-0.17", "99"), min, a) {
		t.Fatal("changed risk approved")
	}
}

// The review's case: long 0.35, a limit of 7 dollars. At 100 the band is 0.07
// and 0.28 is due. At 99.9 the band is wider and 0.27 aligned units are due.
func TestRecheckAfterSmallMove(t *testing.T) {
	min, x := n("0.01"), fixture("alpha")
	x.Book.Bids[1].Quantity, x.Book.Asks[1].Quantity = n("1"), n("1")
	for _, tc := range []struct {
		q, protect, due, net string
		pending              risk.Pending
		ok                   bool
	}{
		{"-0.28", "99", "-0.279929929929929929", "0.35", risk.Pending{}, true},
		{"0.28", "101", "0.279929929929929929", "-0.35", risk.Pending{}, true},
		{"-0.28", "99", "-0.01", "0.28", risk.Pending{}, true},
		{"-0.28", "99", "-0.27", "0.27", risk.Pending{}, false},
		{"-0.28", "99", "-0.27", "0.35", risk.Pending{Sell: n("0.07")}, true},
		{"-0.28", "99", "-0.27", "0.35", risk.Pending{Sell: n("0.08")}, false},
		{"0.28", "101", "0.27", "-0.35", risk.Pending{Buy: n("0.08")}, false},
		{"-0.28", "99", "0.28", "-0.35", risk.Pending{}, false},
		{"-0.28", "99", "0", "0.35", risk.Pending{}, false},
	} {
		p, err := Pick(intent, decision(tc.q, tc.protect), min, []Offer{x})
		if err != nil || p.Order.Quantity != n(tc.q).Abs() {
			t.Fatal(p, err)
		}
		d := decision(tc.due, tc.protect)
		d.Net, d.Pending = n(tc.net), tc.pending
		if Recheck(p, d, min, x) != tc.ok {
			t.Fatal("wrong claim", tc)
		}
	}
}

// An order planned under one risk mode is not sent under another, in either
// direction, although its size still fits the position.
func TestRecheckNeedsSameMode(t *testing.T) {
	min, x := n("0.01"), fixture("alpha")
	x.Book.Bids[1].Quantity, x.Book.Asks[1].Quantity = n("1"), n("1")
	modes := []risk.Mode{risk.Normal, risk.Expired, risk.Forced, risk.Stop}
	for _, side := range []struct{ q, due, protect string }{{"-0.35", "-0.25", "99"}, {"0.35", "0.25", "101"}} {
		for _, was := range modes {
			d := decision(side.q, side.protect)
			d.Mode = was
			p, err := Pick(intent, d, min, []Offer{x})
			if err != nil || p.Mode != was {
				t.Fatal(p, err)
			}
			for _, now := range modes {
				d.Sendable, d.Mode = n(side.due), now
				if Recheck(p, d, min, x) != (was == now) {
					t.Fatal("wrong claim", side.q, was, now)
				}
			}
		}
	}
}

func TestRecheckPreservesOriginalPrice(t *testing.T) {
	d := decision("0.17", "101")
	x := fixture("a")
	p, err := Pick(intent, d, n("0.01"), []Offer{x})
	if err != nil {
		t.Fatal(err)
	}
	x.Book.Asks[1].Price = n("100.31")
	if Recheck(p, d, n("0.01"), x) {
		t.Fatal("worse price after reserve")
	}
	x.Book.Asks[1].Price = n("100.29")
	if !Recheck(p, d, n("0.01"), x) {
		t.Fatal("better price refused")
	}
}

// One order never exceeds the account's cap. The remainder is left to the next
// round, and rechecking the reserved part never enlarges it.
func TestOrderCapSplitsExposure(t *testing.T) {
	min := n("0.01")
	for _, tc := range []struct{ sendable, protect, cap, want string }{
		{"0.17", "101", "10.03", "0.1"}, {"0.17", "101", "10.02", "0.09"}, {"0.05", "101", "10.03", "0.05"},
		// A sell can execute at the best bid, above its own limit.
		{"-0.17", "98", "9.99", "0.1"}, {"-0.17", "98", "9.98", "0.09"},
	} {
		x := fixture("alpha")
		x.Rules.MaxNotional = n(tc.cap)
		d := decision(tc.sendable, tc.protect)
		p, err := Pick(intent, d, min, []Offer{x})
		if err != nil || p.Order.Quantity != n(tc.want) || !Recheck(p, d, min, x) {
			t.Fatal(tc, p.Order, err)
		}
	}
	x := fixture("alpha")
	x.Rules.MaxNotional = n("1.01")
	if _, err := Pick(intent, decision("0.17", "101"), n("0.02"), []Offer{x}); err == nil {
		t.Fatal("sent less than the approved minimum")
	}
}
