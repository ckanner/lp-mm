package payees

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

const (
	mixed = "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed" // From the samples of EIP-55.
	usdt  = "0xfB6916095ca1df60bB79Ce92cE3Ea74c37c5d359" // Another of them, as if it were the contract.

	sampleTron, otherTron = "TA4Y62o6YC2Zsck9rZVGTvqW1AQ7X9zTnj", "TZJozAg1ruapycCicgz31GxvYJ1FraLjZa"
	sampleSol, otherSol   = "4vJ9JU1bJJE96FWSJKvHsmmFADCg4gpZQff4P3bkLKi", "8mPivtqM4qrHPdTRfGBQTpxwqp1utW1jm22yzSuyAAcN"
)

func TestChecks(t *testing.T) {
	c := Checks{Country: func(code string) bool { return code == "DE" }, Contracts: map[string]string{"ERC20": usdt, "TRC20": otherTron, "SOL": otherSol}}
	for name, in := range map[string]struct {
		target Target
		want   error
	}{
		"ACH":                 {bank, nil},
		"ACH number":          {Target{Rail: byABA, Code: "021000022"}, ErrTarget},
		"no ACH number":       {Target{Rail: byABA}, ErrTarget},
		"SWIFT":               {Target{Rail: bySWIFT, Code: "BANKDEFFXXX"}, nil},
		"SWIFT in no country": {Target{Rail: bySWIFT, Code: "BANKZZFF"}, ErrTarget},
		"no SWIFT":            {Target{Rail: bySWIFT, Code: "BANK"}, ErrTarget},
		"ERC20":               {Target{Rail: "ERC20", Number: mixed}, nil},
		"ERC20 with a slip":   {Target{Rail: "ERC20", Number: strings.Replace(mixed, "eAed", "eAeD", 1)}, ErrTarget},
		"TRC20":               {Target{Rail: "TRC20", Number: sampleTron}, nil},
		"SOL":                 {Target{Rail: "SOL", Number: sampleSol}, nil},
		"another chain":       {Target{Rail: "ERC20", Number: sampleTron}, ErrTarget},
		"the other way":       {Target{Rail: "TRC20", Number: mixed}, ErrTarget},
		"the contract":        {Target{Rail: "ERC20", Number: usdt}, ErrTarget},
		"contract in small":   {Target{Rail: "ERC20", Number: strings.ToLower(usdt)}, ErrTarget},
		"TRC20 contract":      {Target{Rail: "TRC20", Number: otherTron}, ErrTarget},
		"the mint":            {Target{Rail: "SOL", Number: otherSol}, ErrTarget},
		"no network":          {Target{Rail: "BTC", Number: mixed}, ErrTarget},
	} {
		if got := c.pass(in.target); got != in.want {
			t.Error(name, got)
		}
	}
	// Nobody can tell a customer from a contract that nobody has named.
	delete(c.Contracts, "SOL")
	if got := c.pass(Target{Rail: "SOL", Number: sampleSol}); got != walletauth.ErrUnavailable || c.Stray() != "" {
		t.Error("no contract", got)
	}
	for want, contracts := range map[string]map[string]string{
		"": nil, "SOL": {"ERC20": usdt, "SOL": usdt}, "BTC": {"BTC": usdt, "ERC20": usdt, "TRC20": ""}, "TRC20": {"TRC20": ""}, "ERC20": {"ERC20": strings.ToLower(usdt)},
	} {
		if got := (Checks{Contracts: contracts}).Stray(); got != want {
			t.Error("a contract of", want, got)
		}
	}
}

// The page finds its record by the last characters, exactly as they were typed. Of a
// number below eight characters only two are shown.
func TestShown(t *testing.T) {
	for want, in := range map[string]Target{
		"****6789": bank, "****F00d": {Rail: bySWIFT, Number: "DE00F00d"}, "****5678": {Rail: byABA, Number: "12345678"}, "****67": {Rail: byABA, Number: "1234567"}, "****34": {Rail: bySWIFT, Number: "1234"}, "****1": {Rail: byABA, Number: "1"},
		mixed: {Rail: "ERC20", Number: mixed}, sampleTron: {Rail: "TRC20", Number: sampleTron}, sampleSol: {Rail: "SOL", Number: sampleSol},
	} {
		if got := in.shown(); got != want {
			t.Error(got, want)
		}
	}
	if !strings.HasSuffix((Target{Rail: "ERC20", Number: mixed}).shown(), "eAed") || bank.Currency() != "USD" || (Target{Rail: "SOL"}).Currency() != "USDT" {
		t.Error("wrong end, or currency")
	}
}

func TestContent(t *testing.T) {
	in := Content{Label: "mine", Target: Target{Rail: bySWIFT, Holder: "h", Bank: "b", Number: "n", Code: "c"}, Full: ports.NewSecret("full"), Place: ports.NewSecret("place")}
	got, err := ReadContent(in.Bytes())
	if err != nil || got != in {
		t.Error("changed", err)
	}
	if string(in.Bytes()) != "{\"label\":\"mine\",\"rail\":\"USD_SWIFT\",\"holder\":\"h\",\"bank\":\"b\",\"number\":\"n\",\"code\":\"c\",\"full\":\"full\",\"place\":\"place\"}" {
		t.Error(string(in.Bytes()))
	}
	if _, err = ReadContent([]byte("the holder")); err != walletauth.ErrUnavailable {
		t.Error("read nothing", err)
	}
	if text := fmt.Sprintf("%v %+v %#v", in, Request{Label: "mine"}, Payee{Label: "mine"}); strings.Contains(text, "mine") || strings.Contains(text, "full") {
		t.Error("shows the customer", text)
	}
}
