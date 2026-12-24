package market_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

func num(t *testing.T, raw string) amount.Decimal {
	t.Helper()
	n, err := amount.ParsePositive(raw, 18)
	if err != nil {
		t.Fatal(err)
	}
	return n
}
func livePolicy() market.Policy {
	return market.Policy{Enabled: true, TTL: 2 * time.Second, MaxLevels: 2, Hours: catalog.Calendar{Always: true}}
}
func sample(t *testing.T) market.Snapshot {
	return market.Snapshot{Source: market.Source{Venue: "alpha", Pair: "BTC/USDT"}, Session: 2, Version: 40,
		At: time.Unix(10, 0), Bids: []market.Level{{Price: num(t, "7.9"), Quantity: num(t, "0.4")}, {Price: num(t, "7.8"), Quantity: num(t, "0.3")}},
		Asks: []market.Level{{Price: num(t, "8"), Quantity: num(t, "0.5")}, {Price: num(t, "8.2"), Quantity: num(t, "0.4")}}}
}
func TestCalendarAndPause(t *testing.T) {
	u := time.UnixMicro
	p := livePolicy()
	if !p.Open(u(2), u(5)) || (market.Policy{}).Open(u(2), u(5)) || !(market.Policy{}).Valid() {
		t.Fatal("activation")
	}
	p.Pauses = []catalog.Window{{Start: 5, End: 8}}
	if !p.Open(u(2), u(4)) || p.Open(u(2), u(5)) || p.Open(u(6), u(8)) || p.Open(u(2), u(9)) || !p.Open(u(8), u(10)) {
		t.Fatal("pause boundary")
	}
	p.Hours = catalog.Calendar{Sessions: []catalog.Window{{Start: 1, End: 10}, {Start: 14, End: 18}}}
	if p.Open(u(8), u(14)) || !p.Open(u(14), u(17)) || p.Open(u(14), u(18)) || p.Open(u(15), u(14)) {
		t.Fatal("session gap")
	}
	for _, change := range []func(*market.Policy){
		func(p *market.Policy) { p.TTL = 0 }, func(p *market.Policy) { p.TTL = time.Millisecond + 1 }, func(p *market.Policy) { p.MaxLevels = 1001 },
		func(p *market.Policy) { p.MaxLevels = 0 }, func(p *market.Policy) { p.Hours = catalog.Calendar{} }, func(p *market.Policy) { p.Enabled = false },
		func(p *market.Policy) { p.Pauses = []catalog.Window{{Start: 1, End: 1}} },
	} {
		x := p
		change(&x)
		if x.Valid() {
			t.Fatal(x)
		}
	}
}
func TestCompleteBook(t *testing.T) {
	p := livePolicy()
	b := sample(t)
	opened := b.At.Add(-time.Second)
	if err := b.Validate(p, opened, b.At.Add(p.TTL-time.Microsecond)); err != nil {
		t.Fatal(err)
	}
	if b.Validate(market.Policy{}, opened, b.At) != market.ErrUnavailable {
		t.Fatal("disabled")
	}
	for _, v := range []struct{ open, now time.Time }{{opened, b.At.Add(p.TTL)}, {opened, b.At.Add(-1)}, {b.At.Add(1), b.At.Add(time.Second)}} {
		if b.Validate(p, v.open, v.now) != market.ErrStale {
			t.Fatal(v)
		}
	}
	for _, edit := range []func(*market.Snapshot){
		func(b *market.Snapshot) { b.Version = 0 }, func(b *market.Snapshot) { b.Session = 0 }, func(b *market.Snapshot) { b.Venue = "" }, func(b *market.Snapshot) { b.Pair = "BTC/BTC" },
		func(b *market.Snapshot) { b.Bids = nil }, func(b *market.Snapshot) { b.Asks = nil }, func(b *market.Snapshot) { b.Bids = append(b.Bids, b.Bids[1]) },
		func(b *market.Snapshot) { b.Bids[0].Price = b.Asks[0].Price }, func(b *market.Snapshot) { b.Asks[0].Price = amount.Decimal{} },
		func(b *market.Snapshot) { b.Bids[1].Quantity = b.Bids[1].Quantity.Neg() }, func(b *market.Snapshot) { b.Bids[1].Price = b.Bids[0].Price },
		func(b *market.Snapshot) { b.Asks[0], b.Asks[1] = b.Asks[1], b.Asks[0] },
	} {
		x := sample(t)
		edit(&x)
		if err := x.Validate(p, opened, b.At); !errors.Is(err, market.ErrInvalid) {
			t.Fatal(x, err)
		}
	}
}
func TestVisibleDepth(t *testing.T) {
	b := sample(t)
	for _, v := range []struct {
		side, q string
		ok      bool
	}{
		{"BUY", "0.9", true}, {"BUY", "0.900000000000000001", false}, {"SELL", "0.7", true}, {"SELL", "0.700000000000000001", false}, {"SELL", "0.8", false}, {"bid", "0.1", false},
	} {
		if b.Covers(v.side, num(t, v.q)) != v.ok {
			t.Fatal(v)
		}
	}
	if b.Covers("BUY", amount.Decimal{}) {
		t.Fatal("zero quantity")
	}
	x := num(t, strings.Repeat("9", 38))
	x, _ = x.Mul(x)
	x, _ = x.Mul(x)
	if b.Covers("BUY", x) {
		t.Fatal("arithmetic overflow")
	}
}

func TestExpiryIncludesSchedule(t *testing.T) {
	p := livePolicy()
	u := time.UnixMicro
	p.Hours = catalog.Calendar{Sessions: []catalog.Window{{Start: 1, End: 20}, {Start: 21, End: 30}}}
	p.Pauses = []catalog.Window{{Start: 5, End: 8}}
	for _, v := range []struct{ at, expiry int64 }{{2, 5}, {8, 20}, {22, 30}} {
		if x := p.Deadline(u(v.at)); !x.Equal(u(v.expiry)) {
			t.Fatal(x, v)
		}
	}
	if !p.Deadline(u(6)).IsZero() || !p.Deadline(u(20)).IsZero() {
		t.Fatal("expired market valid during closure")
	}
}

func TestPegValidity(t *testing.T) {
	at := time.Unix(10, 0)
	good := market.Peg{Bid: num(t, "0.9988"), Ask: num(t, "0.9988"), At: at, Until: at.Add(market.PegTTL), Version: 1, Sources: "kraken"}
	if !good.Valid() || market.PegTTL != 5*time.Second {
		t.Fatal(good)
	}
	for i, change := range []func(*market.Peg){
		func(p *market.Peg) { *p = market.Peg{} }, func(p *market.Peg) { p.Bid = amount.Decimal{} }, func(p *market.Peg) { p.Ask = num(t, "0.99879") },
		func(p *market.Peg) { p.At = time.Unix(0, 0) }, func(p *market.Peg) { p.Until = p.At }, func(p *market.Peg) { p.Version = 0 }, func(p *market.Peg) { p.Sources = "" },
	} {
		p := good
		change(&p)
		if p.Valid() {
			t.Fatal(i, p)
		}
	}
}
