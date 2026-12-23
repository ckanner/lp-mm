package fiatrail

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

func TestAccountRequestShape(t *testing.T) {
	good := AccountRequest{RequestID: "R1", CustomerRef: "W1", ApplicantType: "INDIVIDUAL", HolderName: ports.NewSecret("Ada"), Currency: "USD", KYCRef: "K1"}
	company := good
	company.ApplicantType = "BUSINESS"
	if !good.Valid() || !company.Valid() {
		t.Fatal("valid request")
	}
	for name, change := range map[string]func(*AccountRequest){
		"request": func(r *AccountRequest) { r.RequestID = "" }, "customer": func(r *AccountRequest) { r.CustomerRef = "" }, "holder": func(r *AccountRequest) { r.HolderName = ports.Secret{} },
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
	aba := WirePayoutRequest{PayoutID: "P1", Rail: "USD_ABA", Amount: usd, HolderName: ports.NewSecret("Ada"), BankName: "B", AccountNumber: ports.NewSecret("1"), RoutingNumber: "999999992"}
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
		"holder":    func() WirePayoutRequest { x := aba; x.HolderName = ports.Secret{}; return x }, "bank": func() WirePayoutRequest { x := aba; x.BankName = ""; return x },
		"account": func() WirePayoutRequest { x := aba; x.AccountNumber = ports.Secret{}; return x }, "routing": func() WirePayoutRequest { x := aba; x.RoutingNumber = ""; return x },
		"both codes": func() WirePayoutRequest { x := aba; x.SwiftCode = "ZZZZUS00"; return x }, "bearer on ABA": func() WirePayoutRequest { x := aba; x.ChargeBearer = "SHA"; return x },
		"no swift": func() WirePayoutRequest { x := swift; x.SwiftCode = ""; return x }, "routing on SWIFT": func() WirePayoutRequest { x := swift; x.RoutingNumber = "1"; return x },
		"no bearer": func() WirePayoutRequest { x := swift; x.ChargeBearer = ""; return x }, "rail": func() WirePayoutRequest { x := aba; x.Rail = "ERC20"; return x },
	} {
		if bad().Valid() {
			t.Error("accepted", name)
		}
	}
}

func TestWireTarget(t *testing.T) {
	good := WirePayoutRequest{PayoutID: "P1", Rail: "USD_ABA", HolderName: ports.NewSecret("Ada"), BankName: "B", AccountNumber: ports.NewSecret("1"), RoutingNumber: "2", Reference: "a"}
	same := good
	same.PayoutID, same.Reference, same.ChargeBearer = "P2", "b", "SHA"
	same.HolderName, same.BankName = ports.NewSecret(" ADA "), "b" // As a bank might return them.
	if same.Target() != good.Target() {
		t.Fatal("only the receiver identifies the target")
	}
	for name, change := range map[string]func(*WirePayoutRequest){
		"rail": func(r *WirePayoutRequest) { r.Rail = "USD_SWIFT" }, "holder": func(r *WirePayoutRequest) { r.HolderName = ports.NewSecret("Bob") },
		"bank": func(r *WirePayoutRequest) { r.BankName = "C" }, "account": func(r *WirePayoutRequest) { r.AccountNumber = ports.NewSecret("9") },
		"routing": func(r *WirePayoutRequest) { r.RoutingNumber = "3" }, "swift": func(r *WirePayoutRequest) { r.SwiftCode = "Z" },
	} {
		other := good
		change(&other)
		if other.Target() == good.Target() || other.Target() == (ports.Secret{}) {
			t.Error("same target with another", name)
		}
	}
	for name, change := range map[string]func(*WirePayoutRequest){
		"rail": func(r *WirePayoutRequest) { r.Rail = "" }, "holder": func(r *WirePayoutRequest) { r.HolderName = ports.NewSecret(" ") },
		"bank": func(r *WirePayoutRequest) { r.BankName = "" }, "account": func(r *WirePayoutRequest) { r.AccountNumber = ports.Secret{} },
		"routing": func(r *WirePayoutRequest) { r.RoutingNumber = "" },
	} {
		other := good
		if change(&other); other.Target() != (ports.Secret{}) {
			t.Error("a target without", name)
		}
	}
}

// Bank details stay out of every default output, also inside unexported fields.
func TestBankDetailsStayHidden(t *testing.T) {
	name, number := ports.NewSecret("canary-name"), ports.NewSecret("canary-number")
	type cache struct {
		request AccountRequest
		payout  WirePayoutRequest
		account VirtualAccount
	}
	for _, value := range []any{
		AccountRequest{HolderName: name}, WirePayoutRequest{HolderName: name, AccountNumber: number}, VirtualAccount{HolderName: name, AccountNumber: number},
		WebhookEvent{Account: VirtualAccount{HolderName: name}, Transfer: ports.Transfer{Counterparty: name}},
		cache{AccountRequest{HolderName: name}, WirePayoutRequest{AccountNumber: number}, VirtualAccount{AccountNumber: number}},
	} {
		var out bytes.Buffer
		slog.New(slog.NewJSONHandler(&out, nil)).Info("x", "value", value)
		slog.New(slog.NewTextHandler(&out, nil)).Info("x", "value", value)
		raw, err := json.Marshal(value)
		_, _ = fmt.Fprintf(&out, "%s %v %+v %#v %s", raw, value, value, value, value)
		if err != nil || strings.Contains(out.String(), "canary") {
			t.Error(out.String(), err)
		}
	}
}
