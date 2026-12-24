package capacity

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

var at = time.UnixMicro(1_000_000)

func value(v string) amount.Decimal {
	x, err := amount.ParseSigned(v, amount.MaxScale)
	if err != nil {
		panic(err)
	}
	return x
}
func standard() Policy {
	return Policy{Mode: Credit, Currency: "USD", CreditLine: "100", Absolute: "100", Near: "80", FromUS: at.UnixMicro(), UntilUS: at.UnixMicro() + 5}
}
func prepaid() Policy {
	return Policy{Mode: Deposit, Currency: "USD", Absolute: "2500000", Near: "2400000", Rating: "A", Multiplier: "4", Conversions: map[string]Discount{"USD": {"1", "1"}}, FromUS: at.UnixMicro(), UntilUS: at.UnixMicro() + 5}
}
func TestNear(t *testing.T) {
	for _, tc := range []struct {
		used, n string
		want    error
	}{
		{"79", "1", nil}, {"79", "2", ErrNear}, {"80", "1", ErrNear}, {"100", "1", ErrOver},
		{"79.99", "0.01", nil}, {"79.99", "0.02", ErrNear}, {"0", "0", ErrPolicy}, {"0", "-1", ErrPolicy},
	} {
		state, err := standard().Assess(tc.used, nil, at)
		if err != nil || !errors.Is(state.Claim(value(tc.n)), tc.want) {
			t.Fatal(tc, err, state)
		}
	}
	for _, now := range []time.Time{{}, at.Add(-time.Microsecond), at.Add(5 * time.Microsecond)} {
		state, err := standard().Assess("30", nil, now)
		if !errors.Is(err, ErrFrozen) || state.Available.Sign() != 0 || state.Claim(value("1")) == nil {
			t.Fatal(now, err, state)
		}
	}
	p := standard()
	p.Frozen = true
	if _, err := p.Assess("55", nil, at); !errors.Is(err, ErrFrozen) {
		t.Fatal(err)
	}
	p.Frozen = false
	p.CreditLine = "150"
	p.Near = "100"
	s, err := p.Assess("5", nil, at)
	if err != nil || s.Available.String() != "95" || s.Claim(value("95")) != nil {
		t.Fatal(s, err)
	}
}
func TestPrepaid(t *testing.T) {
	p := prepaid()
	lots := []Lot{{"bank:1", "USD", "500000", "0", "0", true}, {"bank:missing", "USD", "1000000", "0", "0", false}}
	s, err := p.Assess("0", lots, at)
	if err != nil || s.Eligible.String() != "500000" || s.Ceiling.String() != "2000000" || s.Claim(value("1200000")) != nil {
		t.Fatal(s, err)
	}
	p.Multiplier = "1"
	s, err = p.Assess("1200000", lots, at)
	if err != nil || s.Deficit.String() != "700000" || s.Available.Sign() != 0 || !errors.Is(s.Claim(value("0.01")), ErrOver) {
		t.Fatal(s, err)
	}
	p = prepaid()
	p.Conversions["HKD"] = Discount{"0.12821", "0.9"}
	lots[0].Paid = "200000"
	lots[0].Frozen = "100000"
	lots = append(lots, Lot{"cash:2", "HKD", "100", "0", "0", true}, Lot{"cash:3", "HKD", "100", "0", "0", true})
	s, err = p.Assess("100", lots, at)
	// Each lot = 11.5389 -> 11.53. No rounding up across lots.
	if err != nil || s.Eligible.String() != "200023.06" || s.Ceiling.String() != "800092.24" {
		t.Fatal(s, err)
	}
	lots[0].Frozen = "300000.01"
	if _, err := p.Assess("1", lots, at); !errors.Is(err, ErrPolicy) {
		t.Fatal(err)
	}
	lots[0].Frozen = "300000"
	if _, err := p.Assess("1", append(lots, lots[0]), at); !errors.Is(err, ErrPolicy) {
		t.Fatal(err)
	}
	for _, l := range []Lot{
		{"a", "USD", strings.Repeat("9", 38), "0", "0", true},
		{"a", "EUR", "1", "0", "0", true}, {"a", "USD", "1", "0", "", true},
	} {
		if _, err := p.Assess("0", []Lot{l, {"b", "USD", "1", "0", "0", true}}, at); !errors.Is(err, ErrPolicy) {
			t.Fatal(l, err)
		}
	}
	if s, err := p.Assess("0", nil, at); err != nil || s.Ceiling.Sign() != 0 || s.Claim(one) == nil {
		t.Fatal(s, err)
	}
}
func TestMissingPolicy(t *testing.T) {
	for _, bad := range []func(*Policy){
		func(p *Policy) { p.Absolute = "0" }, func(p *Policy) { p.Near = "101" }, func(p *Policy) { p.FromUS = p.UntilUS },
		func(p *Policy) { p.Rating = "A" }, func(p *Policy) { p.Currency = "ABC" }, func(p *Policy) { p.Mode = "BOTH" },
		func(p *Policy) { *p = prepaid(); p.Rating = "" }, func(p *Policy) { *p = prepaid(); p.Multiplier = "-1" },
		func(p *Policy) { *p = prepaid(); p.Conversions["USD"] = Discount{"2", "1"} },
		func(p *Policy) { *p = prepaid(); p.Conversions["EUR"] = Discount{"1", "1.0001"} },
	} {
		p := standard()
		bad(&p)
		if _, err := p.Assess("0", nil, at); !errors.Is(err, ErrPolicy) {
			t.Fatal(p, err)
		}
	}
}
func TestLimits(t *testing.T) {
	l := Limits{Global: Global{"USD", "UTC", "25", "100"}, Direction: Direction{"BTC", "1", "2", "0.2"}, Net: "0.8", Daily: "80"}
	v := Valuation{"HKD", "USD", "0.125", "broker", 1, 1, at.UnixMicro() + 1}
	d := Demand{"BTC/HKD", Buy, value("0.2"), value("160"), v, false}
	for _, tc := range []struct {
		side, net, quantity, cash, after string
		available                        bool
		want                             error
	}{
		{Buy, "0.8", "0.2", "160", "1", false, nil}, {Buy, "0.8", "0.20000001", "159", "", false, ErrMarket},
		{Buy, "0.8", "0.20000001", "159", "", true, ErrLimit}, {Buy, "0", "0.2", "160.0001", "", false, ErrLimit},
		{Sell, "0.8", "2.8", "159.99", "-2", true, nil}, {Sell, "0.8", "2.80000001", "159", "", true, ErrLimit},
		{Sell, "-1.8", "0.2", "160", "-2", false, nil}, {Buy, "-1.8", "0.2", "160", "-1.6", false, nil},
		{"", "0", "1", "1", "", true, ErrPolicy},
	} {
		check := l
		check.Net = tc.net
		in := d
		in.Side = tc.side
		in.Quantity = value(tc.quantity)
		in.Cash = value(tc.cash)
		in.VenueAvailable = tc.available
		res, err := check.Check(in, at)
		if !errors.Is(err, tc.want) || (err == nil && (res.NetAfter.String() != tc.after || res.DayAfter.String() != "100" || res.Notional.String() != "20")) {
			t.Fatal(tc, res, err)
		}
	}
	for _, bad := range []func(*Limits){
		func(x *Limits) { x.Single = "19.99" }, func(x *Limits) { x.Long = "0"; x.Net = "-1" },
		func(x *Limits) { x.Threshold = "0" }, func(x *Limits) { x.Daily = "-0.1" }, func(x *Limits) { x.Asset = "ETH" },
		func(x *Limits) { x.Long = "" }, func(x *Limits) { x.Currency = "EUR" }, func(x *Limits) { x.Zone = "" },
	} {
		check := l
		bad(&check)
		if _, err := check.Check(d, at); err == nil {
			t.Fatal(check)
		}
	}
	for _, bad := range []func(*Valuation){
		func(x *Valuation) { x.Into = "HKD" }, func(x *Valuation) { x.Revision = 0 }, func(x *Valuation) { x.UntilUS = at.UnixMicro() },
		func(x *Valuation) { x.FromUS = at.UnixMicro() + 1 }, func(x *Valuation) { x.Rate = "0" }, func(x *Valuation) { x.Source = "" }, func(x *Valuation) { x.From = "EUR" },
	} {
		in := d
		bad(&in.Valuation)
		if _, err := l.Check(in, at); !errors.Is(err, ErrPolicy) {
			t.Fatal(in, err)
		}
	}
	v.Rate = "10"
	if _, err := v.Convert(value(strings.Repeat("9", 38)), at); !errors.Is(err, ErrPolicy) {
		t.Fatal(err)
	}
}
