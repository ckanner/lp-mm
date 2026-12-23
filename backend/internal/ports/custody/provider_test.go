package custody

import (
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

func TestChainRequests(t *testing.T) {
	names := Networks()
	names[0] = "OTHER"
	if got := Networks(); len(got) != 3 || got[0] != "ERC20" || got[1] != "TRC20" || got[2] != "SOL" {
		t.Fatal(got)
	}
	r := AddressRequest{RequestID: "R1", CustomerRef: "W1", Asset: "USDT", Network: "SOL"}
	if !r.Valid() {
		t.Fatal("valid request")
	}
	for name, change := range map[string]func(*AddressRequest){
		"request": func(r *AddressRequest) { r.RequestID = "" }, "customer": func(r *AddressRequest) { r.CustomerRef = "" },
		"asset": func(r *AddressRequest) { r.Asset = "SOL" }, "network": func(r *AddressRequest) { r.Network = "ETHEREUM" },
	} {
		bad := r
		change(&bad)
		if bad.Valid() {
			t.Error("accepted", name)
		}
	}
	one, _ := ports.ParseMoney("USDT", "1")
	p := CryptoPayoutRequest{PayoutID: "P1", Network: "TRC20", Address: "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t", Amount: one}
	if !p.Valid() {
		t.Fatal("valid payout")
	}
	other := p
	other.PayoutID = "P2"
	if other.Target() != p.Target() {
		t.Fatal("only the receiver identifies the target")
	}
	for _, change := range []func(*CryptoPayoutRequest){func(p *CryptoPayoutRequest) { p.Address = "T" }, func(p *CryptoPayoutRequest) { p.Network = "ERC20" }} {
		moved := p
		if change(&moved); moved.Target() == p.Target() {
			t.Error("same target", moved)
		}
	}
	for _, r := range []CryptoPayoutRequest{{}, {Network: "TRC20"}, {Address: "T"}} {
		if r.Target() != (ports.Secret{}) {
			t.Error("a target with a part missing", r)
		}
	}
	for name, change := range map[string]func(*CryptoPayoutRequest){
		"number": func(p *CryptoPayoutRequest) { p.PayoutID = "" }, "other chain": func(p *CryptoPayoutRequest) { p.Network = "SOL" },
		"zero": func(p *CryptoPayoutRequest) { p.Amount = ports.Money{Asset: "USDT"} }, "no asset": func(p *CryptoPayoutRequest) { p.Amount.Asset = "" },
		"gas asset": func(p *CryptoPayoutRequest) { p.Amount.Asset = "TRX" }, "address": func(p *CryptoPayoutRequest) { p.Address = "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6u" },
	} {
		bad := p
		change(&bad)
		if bad.Valid() {
			t.Error("accepted", name)
		}
	}
}
