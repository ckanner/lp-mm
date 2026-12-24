package risk_test

import (
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

// flat is a market without a spread.
func flat(v string) risk.Mark {
	return risk.Mark{Long: n(v), Short: n(v), Source: "kraken", Version: 1, At: at}
}
func fixture(p risk.Position) risk.Input {
	return risk.Input{Position: p, At: at, Config: risk.Config{Revision: 3, BandsSet: true,
		Long: risk.Limit{Band: n("0.1"), MaxQuantity: n("2"), MaxUSD: n("100")}, Short: risk.Limit{Band: n("0.07"), MaxQuantity: n("2"), MaxUSD: n("120")},
		Minimum: n("0.01"), MaxGrossUSD: n("500"), MaxLossUSD: n("12"), NormalTolerance: n("0.01"), ForcedTolerance: n("0.03"), MaxExcess: 10 * time.Second},
		Bid: n("99"), Ask: n("101"), USDPerBase: flat("100"), USDPerQuote: n("1"), VenueAvailable: true}
}
func check(t *testing.T, in risk.Input, mode risk.Mode, target, send, reason string) risk.Decision {
	t.Helper()
	d, err := risk.Decide(in)
	if err != nil || d.Mode != mode || d.Target != n(target) || d.Sendable != n(send) || d.Reason != reason || d.ConfigRevision != in.Config.Revision || d.Revision != in.Position.Revision || d.Pending != in.Pending {
		t.Fatalf("want %s %s %s %s, got %+v err=%v", mode, target, send, reason, d, err)
	}
	return d
}
func TestBandWaitAndProtection(t *testing.T) {
	for _, tc := range [][2]string{{"0.1", "-10"}, {"0.09", "-9"}, {"-0.07", "7"}} {
		in := fixture(open(t, tc[0], tc[1]))
		d := check(t, in, risk.Hold, "0", "0", "IN_BAND")
		if d.Alarm || d.BlockBuy || d.BlockSell || d.DueAt != in.Position.Lots[0].DueAt {
			t.Fatal(d)
		}
	}
	in := fixture(open(t, "0.35", "-35"))
	in.Pending.Sell = n("0.08")
	d := check(t, in, risk.Normal, "-0.25", "-0.17", "ELIGIBLE")
	if d.LimitPrice != n("99") || !d.ExcessSince.Equal(at) || !d.DueAt.Equal(at.Add(10*time.Second)) {
		t.Fatal(d)
	}
	in.Bid = n("98.99")
	in.Position.ExcessSince = d.ExcessSince
	in.At = at.Add(10*time.Second - time.Microsecond)
	check(t, in, risk.Normal, "-0.25", "0", "PRICE_PROTECTION")
	in.At = at.Add(10 * time.Second)
	d = check(t, in, risk.Forced, "-0.25", "-0.17", "ELIGIBLE")
	if d.LimitPrice != n("97") {
		t.Fatal(d)
	}
	in.VenueAvailable = false
	d = check(t, in, risk.Forced, "-0.25", "0", "NO_MARKET")
	if !d.Alarm || !d.BlockBuy || d.BlockSell {
		t.Fatal(d)
	}
	in = fixture(open(t, "-0.32", "32"))
	in.Pending.Buy = n("0.08")
	d = check(t, in, risk.Normal, "0.25", "0.17", "ELIGIBLE")
	if d.LimitPrice != n("101") {
		t.Fatal(d)
	}
	in.Ask = n("101.01")
	check(t, in, risk.Normal, "0.25", "0", "PRICE_PROTECTION")
	in.Pending.Buy = n("0.25")
	check(t, in, risk.Normal, "0.25", "0", "PENDING")
	in.Pending.Buy = n("0.33")
	check(t, in, risk.Reconcile, "0.25", "0", "PENDING_CONFLICT")
	in.Pending.Buy, in.Pending.Sell = n("0"), n("0.01")
	check(t, in, risk.Reconcile, "0.25", "0", "PENDING_CONFLICT")
	in.Halted = true
	check(t, in, risk.Halted, "0.25", "0", "HALTED")
}
func TestDueFIFOAndMinimum(t *testing.T) {
	p := open(t, "0.08", "-8")
	x := move(t, p, "-0.03", "3", 20)
	in := fixture(x)
	in.Pending.Sell = n("0.02")
	in.At = at.Add(30*time.Second - time.Microsecond)
	d := check(t, in, risk.Hold, "0", "0", "PENDING")
	if !d.DueAt.Equal(at.Add(30 * time.Second)) {
		t.Fatal(d)
	}
	in.At = at.Add(30 * time.Second)
	check(t, in, risk.Expired, "-0.05", "-0.03", "ELIGIBLE")
	in.Position = move(t, x, "0.08", "-8", 25)
	check(t, in, risk.Expired, "-0.05", "-0.03", "ELIGIBLE")
	in.Pending.Sell = n("0.049")
	d = check(t, in, risk.Expired, "-0.05", "0", "BELOW_MINIMUM")
	if !d.Alarm || !d.BlockBuy || d.BlockSell || !d.DueAt.Equal(in.At) {
		t.Fatal(d)
	}
	in.Position = move(t, x, "-0.05", "5", 25)
	in.Pending = risk.Pending{}
	check(t, in, risk.Hold, "0", "0", "FLAT")
	in = fixture(open(t, "0.004", "-0.4"))
	in.Config.Long.Band = n("0")
	in.Position.Lots[0].DueAt = at
	d = check(t, in, risk.Normal, "-0.004", "0", "BELOW_MINIMUM")
	if !d.ExcessSince.IsZero() || d.Alarm {
		t.Fatal(d)
	}
	in.Position = move(t, in.Position, "0.006", "-0.6", 3)
	in.At = at.Add(3 * time.Second)
	d = check(t, in, risk.Normal, "-0.01", "-0.01", "ELIGIBLE")
	if !d.ExcessSince.Equal(in.At) {
		t.Fatal(d)
	}
}
func TestLossAndControls(t *testing.T) {
	in := fixture(open(t, "0.5", "-50"))
	in.Pending.Sell = n("0.1")
	in.Bid = n("98")
	in.Config.MaxLossUSD = n("1.000000000000000001")
	check(t, in, risk.Normal, "-0.4", "0", "PRICE_PROTECTION")
	in.Config.MaxLossUSD = n("1")
	d := check(t, in, risk.Stop, "-0.5", "-0.4", "ELIGIBLE")
	if !d.StopLatched || !d.BlockBuy || !d.BlockSell || d.LimitPrice != n("97") {
		t.Fatal(d)
	}
	in.Position.Stopped = true
	in.Bid = n("99")
	check(t, in, risk.Stop, "-0.5", "-0.4", "ELIGIBLE")
	in.Halted = true
	d = check(t, in, risk.Halted, "-0.5", "0", "HALTED")
	if !d.StopLatched || !d.Alarm {
		t.Fatal(d)
	}
	in = fixture(open(t, "0.07", "-7"))
	in.Config.BandsSet = false
	d = check(t, in, risk.Normal, "-0.07", "-0.07", "ELIGIBLE")
	if !d.Alarm || !d.BandFallback {
		t.Fatal(d)
	}
	in.Config.BandsSet = true
	in.Config.Long.Band = n("-2")
	if !check(t, in, risk.Normal, "-0.07", "-0.07", "ELIGIBLE").BandFallback {
		t.Fatal("invalid band")
	}
	in.Bid = n("0")
	d = check(t, in, risk.Normal, "-0.07", "0", "NO_MARKET")
	if !d.BlockBuy || !d.BlockSell {
		t.Fatal(d)
	}
}
func TestLimits(t *testing.T) {
	for _, tc := range []struct {
		q, v, other string
		buy, sell   bool
	}{
		{"1", "-100", "0", true, false}, {"0.999999999999999999", "-99.9999999999999999", "0", false, false},
		{"-1.2", "120", "0", false, true}, {"-1.199999999999999999", "119.9999999999999999", "0", false, false},
		{"-0.8", "80", "420", false, true}, {"0.8", "-80", "419.999999999999999999", false, false},
	} {
		in := fixture(open(t, tc.q, tc.v))
		in.OtherUSD = n(tc.other)
		d, err := risk.Decide(in)
		if err != nil || d.BlockBuy != tc.buy || d.BlockSell != tc.sell || d.Allows(n("0.1")) == tc.buy || d.Allows(n("-0.1")) == tc.sell || d.Alarm != (tc.buy || tc.sell) {
			t.Fatal(tc, d, err)
		}
	}
	in := fixture(open(t, "0.5", "-50"))
	in.Config.Long.MaxQuantity = n("0.5")
	d := check(t, in, risk.Normal, "-0.4", "-0.4", "ELIGIBLE")
	if !d.BlockBuy || d.BlockSell || d.Allows(n("-0.501")) {
		t.Fatal(d)
	}
	in.Config.Long.MaxQuantity = n("2")
	in.Quantity, in.Threshold = n("1"), n("1")
	in.VenueAvailable = false
	d = check(t, in, risk.Normal, "-0.4", "0", "NO_MARKET")
	if d.BlockBuy || d.BlockSell {
		t.Fatal(d)
	}
	in.Quantity = n("1.000000000000000001")
	d = check(t, in, risk.Normal, "-0.4", "0", "NO_MARKET")
	if !d.BlockBuy || !d.BlockSell {
		t.Fatal(d)
	}
	in.VenueAvailable = true
	in.Threshold = n("0")
	d = check(t, in, risk.Normal, "-0.4", "-0.4", "ELIGIBLE")
	if !d.BlockBuy || !d.BlockSell {
		t.Fatal(d)
	}
}
func TestUSDGate(t *testing.T) {
	for _, tc := range []struct {
		net, delta     string
		blocked, alarm bool
	}{
		{"10", "-10.1", true, true}, {"10", "1", true, true}, {"10", "-1", false, true}, {"9.999999999999999999", "1", false, false},
		{"-9", "-1", true, true}, {"-9", "1", false, true}, {"-8.999999999999999999", "-1", false, false},
	} {
		b, a, e := risk.USDGate(n(tc.net), n(tc.delta), n("10"), n("9"))
		if e != nil || a != tc.alarm || b != tc.blocked {
			t.Fatal(tc, b, a, e)
		}
	}
	if _, _, err := risk.USDGate(n("0"), n("-1"), n("0"), n("5")); !errors.Is(err, risk.ErrPolicy) {
		t.Fatal(err)
	}
}

// A band is a quantity. When the price takes it past the dollar limit, the band
// gives way and the position keeps the hedge that reduces it.
func TestBandWithinDollarLimit(t *testing.T) {
	in := fixture(open(t, "0.35", "-35"))
	in.Config.Long.MaxUSD = n("10")
	if d := check(t, in, risk.Normal, "-0.25", "-0.25", "ELIGIBLE"); d.BandTightened {
		t.Fatal("a band worth exactly its limit was tightened", d)
	}
	in.Config.Long.MaxUSD = n("7")
	if d := check(t, in, risk.Normal, "-0.28", "-0.28", "ELIGIBLE"); !d.BandTightened || !d.Alarm || !d.BlockBuy || d.BlockSell || d.BandFallback {
		t.Fatal(d)
	}
	// The fixed scale rounds the quantity down, never past the limit.
	in.USDPerBase.Long, in.Config.Long.MaxUSD = n("99.9"), n("1")
	if d := check(t, in, risk.Normal, "-0.33998998998998999", "-0.33998998998998999", "ELIGIBLE"); !d.BandTightened {
		t.Fatal(d)
	}
	// Each side has its own price and limit.
	in = fixture(open(t, "-0.32", "32"))
	in.USDPerBase.Short, in.Config.Short.MaxUSD = n("200"), n("10")
	if d := check(t, in, risk.Normal, "0.27", "0.27", "ELIGIBLE"); !d.BandTightened || !d.BlockSell || d.BlockBuy {
		t.Fatal(d)
	}
	in = fixture(open(t, "0.09", "-9"))
	in.USDPerBase.Short = n("2000")
	if d := check(t, in, risk.Hold, "0", "0", "IN_BAND"); !d.BandTightened || !d.Alarm || d.BlockBuy || d.BlockSell {
		t.Fatal("the other side stopped this one", d)
	}
}
func TestInvalidEvidence(t *testing.T) {
	for _, tc := range []func(*risk.Input){
		func(i *risk.Input) { i.Config.Long.MaxUSD = n("0") },
		func(i *risk.Input) { i.Config.Short.MaxQuantity = n("0") },
		func(i *risk.Input) { i.Config.Revision = 0 },
		func(i *risk.Input) { i.Config.ForcedTolerance = n("1") },
	} {
		in := fixture(open(t, "1", "-100"))
		tc(&in)
		if _, e := risk.Decide(in); !errors.Is(e, risk.ErrPolicy) {
			t.Fatal(in, e)
		}
	}
	in := fixture(open(t, "1", "-100"))
	in.At = at.Add(-time.Microsecond)
	if _, e := risk.Decide(in); !errors.Is(e, risk.ErrInvalid) {
		t.Fatal(e)
	}
	in.At = at
	in.Pending.Buy = n("-1")
	if _, e := risk.Decide(in); !errors.Is(e, risk.ErrInvalid) {
		t.Fatal(e)
	}
}

func TestRouteBlockSurvivesQuote(t *testing.T) {
	reduced := fixture(open(t, "0.01", "-1"))
	reduced.Position.RouteBlocked = true
	if d, err := risk.Decide(reduced); err != nil || d.RouteBlocked || d.Alarm || d.Reason != "IN_BAND" {
		t.Fatal("reduction left no overdue quantity", d, err)
	}
	for _, tc := range []struct {
		mode  risk.Mode
		after time.Duration
		stop  bool
	}{
		{risk.Normal, 0, false}, {risk.Forced, 10 * time.Second, false}, {risk.Expired, time.Minute, false}, {risk.Stop, 0, true},
	} {
		in := fixture(open(t, "0.35", "-35"))
		in.Position.ExcessSince = at
		if tc.mode == risk.Expired {
			in.Config.MaxExcess = time.Hour
		}
		in.At = at.Add(tc.after)
		in.Position.Stopped = tc.stop
		d, err := risk.Resolve(in, func(d risk.Decision) bool {
			if d.Mode != tc.mode || d.Reason != "ELIGIBLE" {
				t.Fatal(tc.mode, d)
			}
			return false
		})
		urgent := tc.mode != risk.Normal
		if err != nil || d.Sendable.Sign() != 0 || d.RouteBlocked != urgent || d.Alarm != urgent || d.BlockBuy != urgent || d.BlockSell != tc.stop || d.Reason != "NO_EXECUTABLE_ROUTE" {
			t.Fatal(d, err)
		}
		in.Position.RouteBlocked = d.RouteBlocked
		preview, err := risk.Decide(in)
		if err != nil || preview.Allows(n("0.01")) == urgent || urgent && preview.Reason != "NO_EXECUTABLE_ROUTE" {
			t.Fatal("preview", preview, err)
		}
		restored, err := risk.Resolve(in, func(risk.Decision) bool { return true })
		if err != nil || restored.RouteBlocked || restored.Reason != "ELIGIBLE" || restored.StopLatched != tc.stop {
			t.Fatal(restored, err)
		}
		in.Position.ConfigRevision = in.Config.Revision + 1
		if _, err = risk.Decide(in); !errors.Is(err, risk.ErrPolicy) {
			t.Fatal("downgrade", err)
		}
	}
}
