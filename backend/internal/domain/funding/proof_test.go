package funding_test

import (
	"errors"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/funding"
	"testing"
	"time"
)

func TestManualProof(t *testing.T) {
	x, _ := amount.Parse("100", 0)
	y, _ := amount.Parse("24.75", 2)
	p := funding.Proof{Entity: "issuer", Operation: "operation", Actor: "finance", Statement: "statement", Detail: "1", At: time.Unix(30, 0), Verified: true,
		Leg: funding.Leg{Account: "bank", Counter: "offset", Currency: "USD", Amount: x}}
	for _, test := range []struct {
		kind                  funding.Kind
		owner, category, side string
	}{
		{funding.Deposit, "client", "MARGIN", "D"}, {funding.Receipt, "client", "CLIENT", "D"}, {funding.Delivery, "client", "CLIENT", "C"},
		{funding.CapitalIn, "", "EQUITY", "D"}, {funding.CapitalOut, "", "EQUITY", "C"}, {funding.TopUp, "", "VENUE", "C"},
		{funding.BrokerIn, "", "BROKER", "D"}, {funding.BrokerOut, "", "BROKER", "C"},
	} {
		p.Kind, p.Institution = test.kind, test.owner
		lines, err := p.Plan()
		if err != nil || len(lines) != 2 || lines[0].Account != "bank" || lines[0].Side != test.side || lines[0].Amount != x || lines[1].Amount != x ||
			lines[1].Owner != test.owner || lines[1].Category != test.category || lines[1].Side == test.side || lines[1].Account != "offset" ||
			(lines[1].Category == "CLIENT") != (lines[1].Subaccount == "UNALLOCATED") {
			t.Fatal(test, lines, err)
		}
	}
	p.AssetClass = "VENUE"
	p.Kind = funding.Exchange
	p.Received = funding.Leg{Account: "second", Counter: "trading", Currency: "BTC", Amount: y}
	lines, err := p.Plan()
	if err != nil || len(lines) != 4 || lines[0].Category != "VENUE" || lines[0].Side != "C" || lines[1].Category != "TRADING" || lines[2].Side != "D" || lines[3].Amount != y || lines[3].Category != "TRADING" || lines[3].Currency != "BTC" {
		t.Fatal(lines, err)
	}
	for _, bad := range []func(*funding.Proof){
		func(x *funding.Proof) { x.Verified = false }, func(x *funding.Proof) { x.Received.Currency = "USD" }, func(x *funding.Proof) { x.Received.Currency = "JPY" },
		func(x *funding.Proof) { x.Detail = "" }, func(x *funding.Proof) { x.Institution = "1/2" }, func(x *funding.Proof) { x.Institution = "client" },
		func(x *funding.Proof) { x.Kind = funding.Deposit; x.Received = funding.Leg{} }, func(x *funding.Proof) { x.Kind = funding.Receipt },
	} {
		x := p
		bad(&x)
		if got, err := x.Plan(); !errors.Is(err, funding.ErrInvalid) || len(got) > 0 {
			t.Fatal(x, got, err)
		}
	}
}

func TestCashAmountLimits(t *testing.T) {
	for _, x := range []struct {
		asset, qty string
		valid      bool
	}{
		{"BTC", "0.00000001", true}, {"BTC", "0.000000001", false},
		{"USDT", "0.0000001", false}, {"USDT", "0.000001", true}, {"JPY", "0.01", false},
		{"ETH", "0.000000000000000001", true}, {"USDC", "0.0000001", true}, {"untested", "1", false},
	} {
		q, e := amount.Parse(x.qty, amount.MaxScale)
		if e != nil || funding.ValidCash(x.asset, q) != x.valid {
			t.Fatal(x, e)
		}
	}
}

func TestCashAndBookedPrecision(t *testing.T) {
	for _, x := range []struct {
		currency, maximum, raw string
		fact, remainder        bool
	}{
		{"BTC", "0.000000001", "0.000000001", true, true},
		{"USDT", "700.7007007", "700.7007007", true, true},
		{"USDT", "0.0000001", "0.00000010", true, false},
		{"USDT", "0.0000002", "0.0000001", true, false},
		{"USDT", "1", "1", true, false},
		{"USDT", "0", "0", false, false},
		{"ETH", "0.000000000000000001", "0.000000000000000001", true, false},
		{"USDC", "0.0000001", "0.0000001", true, false},
		{"JPY", "0.01", "0.01", false, false},
		{"USD", "1.001", "1.001", false, false},
		{"invalid", "1", "1", false, false},
	} {
		maximum, err := amount.Parse(x.maximum, amount.MaxScale)
		if err != nil || funding.ValidFact(x.currency, maximum) != x.fact || funding.ExactRemainder(x.currency, x.raw, maximum) != x.remainder {
			t.Fatal(x, err)
		}
	}
}
