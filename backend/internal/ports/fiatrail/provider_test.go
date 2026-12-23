package fiatrail

import (
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

func TestAccountRequestShape(t *testing.T) {
	good := AccountRequest{RequestID: "R1", CustomerRef: "W1", ApplicantType: "INDIVIDUAL", HolderName: "Ada", Currency: "USD", KYCRef: "K1"}
	company := good
	company.ApplicantType = "BUSINESS"
	if !good.Valid() || !company.Valid() {
		t.Fatal("valid request")
	}
	for name, change := range map[string]func(*AccountRequest){
		"request": func(r *AccountRequest) { r.RequestID = "" }, "customer": func(r *AccountRequest) { r.CustomerRef = "" }, "holder": func(r *AccountRequest) { r.HolderName = "" },
		"currency": func(r *AccountRequest) { r.Currency = "EUR" }, "review": func(r *AccountRequest) { r.KYCRef = "" }, "type": func(r *AccountRequest) { r.ApplicantType = "" },
	} {
		bad := good
		change(&bad)
		if bad.Valid() {
			t.Error("accepted", name)
		}
	}
	for state, final := range map[AccountState]bool{AccountUnknown: false, AccountPending: false, AccountOpen: true, AccountRejected: true} {
		if state.Final() != final {
			t.Error(state)
		}
	}
}

func thousandth(t *testing.T) amount.Decimal {
	t.Helper()
	d, err := amount.Parse("0.001", 3)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestWirePayoutShape(t *testing.T) {
	usd, _ := ports.ParseMoney("USD", "998")
	usdt, _ := ports.ParseMoney("USDT", "998")
	aba := WirePayoutRequest{PayoutID: "P1", Rail: "USD_ABA", Amount: usd, HolderName: "Ada", BankName: "B", AccountNumber: "1", RoutingNumber: "999999992"}
	swift := aba
	swift.Rail, swift.RoutingNumber, swift.SwiftCode, swift.ChargeBearer = "USD_SWIFT", "", "ZZZZUS00", "SHA"
	ours := swift
	ours.ChargeBearer = "OUR"
	if !aba.Valid() || !swift.Valid() || !ours.Valid() {
		t.Fatal("valid payout")
	}
	for name, bad := range map[string]func() WirePayoutRequest{
		"number": func() WirePayoutRequest { x := aba; x.PayoutID = ""; return x }, "asset": func() WirePayoutRequest { x := aba; x.Amount = usdt; return x },
		"zero":      func() WirePayoutRequest { x := aba; x.Amount = ports.Money{Asset: "USD"}; return x },
		"precision": func() WirePayoutRequest { x := aba; x.Amount.Value, _ = x.Amount.Value.Mul(thousandth(t)); return x },
		"holder":    func() WirePayoutRequest { x := aba; x.HolderName = ""; return x }, "bank": func() WirePayoutRequest { x := aba; x.BankName = ""; return x },
		"account": func() WirePayoutRequest { x := aba; x.AccountNumber = ""; return x }, "routing": func() WirePayoutRequest { x := aba; x.RoutingNumber = ""; return x },
		"both codes": func() WirePayoutRequest { x := aba; x.SwiftCode = "ZZZZUS00"; return x }, "bearer on ABA": func() WirePayoutRequest { x := aba; x.ChargeBearer = "SHA"; return x },
		"no swift": func() WirePayoutRequest { x := swift; x.SwiftCode = ""; return x }, "routing on SWIFT": func() WirePayoutRequest { x := swift; x.RoutingNumber = "1"; return x },
		"no bearer": func() WirePayoutRequest { x := swift; x.ChargeBearer = ""; return x }, "rail": func() WirePayoutRequest { x := aba; x.Rail = "ERC20"; return x },
	} {
		if bad().Valid() {
			t.Error("accepted", name)
		}
	}
}
