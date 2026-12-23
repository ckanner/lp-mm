package inbox_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/simcobo"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simkyc"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simva"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/custody"
	"github.com/ckanner/lp-mm/backend/internal/ports/fiatrail"
	"github.com/ckanner/lp-mm/backend/internal/ports/kyc"
	"github.com/ckanner/lp-mm/backend/internal/ports/simkit"
)

var key = ports.WebhookKey{Version: "k1", Secret: bytes.Repeat([]byte{7}, 32)}

func clock() time.Time { return time.Unix(1797987600, 0) }

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func dec(text string) amount.Decimal { return must(amount.Parse(text, amount.MaxScale)) }

type desk struct {
	*inbox.Memory
	service *inbox.Service[*inbox.MemoryTx]
}

func newDesk() desk {
	m := inbox.NewMemory()
	return desk{m, inbox.New(m, func(_ context.Context, tx *inbox.MemoryTx, e inbox.Event, d inbox.Disposition) (string, error) {
		name, _, _ := strings.Cut(e.Fact.Subject, ":")
		tx.Post(fmt.Sprintf("%s %s %s %s", d, name, e.Fact.Outcome, e.Detail["amount"]+e.Detail["settled"]))
		return e.Key.EventID, nil
	})}
}

// intake is what the webhook handler will do: verify the raw bytes, then hand
// the event to the inbox.
func intake[E any](t *testing.T, d desk, list []ports.SignedPayload, verify func(ports.SignedPayload) (E, error), convert func(ports.SignedPayload, E) inbox.Event) (failures []error) {
	t.Helper()
	for _, p := range list {
		e, err := verify(p)
		if err == nil {
			_, err = d.service.Accept(t.Context(), convert(p, e))
		}
		if err != nil {
			failures = append(failures, err)
		}
	}
	return failures
}

func newRail(t *testing.T) (*simva.Simulator, string) {
	t.Helper()
	s := must(simva.New(simva.Config{Now: clock, Next: simkit.Sequence(1), Keys: []ports.WebhookKey{key}, PageSize: 10, Opening: dec("5000")}))
	a := must(s.OpenVirtualAccount(t.Context(), fiatrail.AccountRequest{RequestID: "R1", CustomerRef: "W1", ApplicantType: "INDIVIDUAL", HolderName: "Ada", Currency: "USD", KYCRef: "K1"}))
	if err := s.Approve(a.VendorRef); err != nil {
		t.Fatal(err)
	}
	return s, a.VendorRef
}

func newVault() *simcobo.Simulator {
	return must(simcobo.New(simcobo.Config{Now: clock, Next: simkit.Sequence(2), Keys: []ports.WebhookKey{key}, PageSize: 10,
		Opening: map[string]simcobo.Stock{"TRC20": {Token: dec("5000"), Gas: dec("100")}}}))
}

func equal(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// 998 was paid. Every event arrives twice and in reverse order, and later the
// bank returns 980. The completed payout keeps its outcome throughout.
func TestWirePayoutAndReturn(t *testing.T) {
	s, _ := newRail(t)
	d := newDesk()
	if got := intake(t, d, s.Drain(), s.VerifyWebhook, inbox.FromRail); got != nil {
		t.Fatal(got)
	}
	equal(t, d.Effects(), "APPLIED account PENDING ", "APPLIED account OPEN ")
	must(s.InitiateWirePayout(t.Context(), fiatrail.WirePayoutRequest{PayoutID: "P1", Rail: "USD_ABA", Amount: ports.Money{Asset: "USD", Value: dec("998")},
		HolderName: "Ada", BankName: "B", AccountNumber: "1", RoutingNumber: "999999992"}))
	if err := s.Settle("P1", dec("0.8")); err != nil {
		t.Fatal(err)
	}
	if got := intake(t, d, s.Drain(simkit.Reordered, simkit.Repeated), s.VerifyWebhook, inbox.FromRail); got != nil {
		t.Fatal(got)
	}
	equal(t, d.Effects()[2:], "APPLIED payout SUCCEEDED 998")
	must(s.Return("P1", dec("998"), dec("18")))
	list := s.Drain()
	e := inbox.FromRail(list[0], must(s.VerifyWebhook(list[0])))
	if e.Detail["kind"] != "PAYOUT_RETURN" || e.Detail["amount"] != "980" || e.Detail["deducted"] != "18" || e.Detail["payout_id"] != "P1" {
		t.Fatal(e.Detail)
	}
	if got := intake(t, d, list, s.VerifyWebhook, inbox.FromRail); got != nil {
		t.Fatal(got)
	}
	equal(t, d.Effects()[3:], "APPLIED transfer BOOKED 980")
}

// 600 of 1000 arrives, then the network refuses the rest.
func TestCryptoPartialPayout(t *testing.T) {
	s := newVault()
	d := newDesk()
	must(s.InitiateCryptoPayout(t.Context(), custody.CryptoPayoutRequest{PayoutID: "P1", Network: "TRC20", Address: "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t", Amount: ports.Money{Asset: "USDT", Value: dec("1000")}}))
	if err := errors.Join(s.Pay("P1", dec("600"), dec("0.5")), s.Fail("P1", "NETWORK_REJECTED")); err != nil {
		t.Fatal(err)
	}
	list := s.Drain()
	last := inbox.FromCustody(list[2], must(s.VerifyWebhook(list[2])))
	if last.Fact.Stage != inbox.Final || !maps.Equal(last.Detail, map[string]string{"payout_id": "P1", "outcome": "PARTIAL", "network": "TRC20", "asset": "USDT", "requested": "1000",
		"settled": "600", "failed": "400", "cost_asset": "TRX", "cost": "0.5", "external_ref": last.Detail["external_ref"], "reason": "NETWORK_REJECTED"}) || last.Detail["external_ref"] == "" {
		t.Fatal(last.Fact.Stage, last.Detail)
	}
	if got := intake(t, d, list, s.VerifyWebhook, inbox.FromCustody); got != nil {
		t.Fatal(got)
	}
	equal(t, d.Effects(), "APPLIED payout ACCEPTED 0", "APPLIED payout PARTIAL 600", "APPLIED payout PARTIAL 600")
}

// Two lines of one transaction are two deposits. A high-risk result reaches the
// inbox before the transfer it belongs to.
func TestDepositsAndScreening(t *testing.T) {
	s := newVault()
	d := newDesk()
	to := must(s.AllocateDepositAddress(t.Context(), custody.AddressRequest{RequestID: "R1", CustomerRef: "W1", Asset: "USDT", Network: "TRC20"}))
	coin := simcobo.Coin{Address: to.Address, From: "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t", TxID: "0xabc", Amount: dec("100"), Risk: ports.RiskHigh, Confirming: true}
	id := must(s.Deliver(coin))
	list := s.Drain(simkit.Reordered)
	if err := s.Confirm(id); err != nil {
		t.Fatal(err)
	}
	coin.Line, coin.Confirming, coin.Risk = 1, false, ports.RiskClear
	must(s.Deliver(coin))
	if got := intake(t, d, append(list, s.Drain()...), s.VerifyWebhook, inbox.FromCustody); got != nil {
		t.Fatal(got)
	}
	equal(t, d.Effects(), "APPLIED screening HIGH 100", "APPLIED transfer CONFIRMING 100", "APPLIED transfer BOOKED 100", "APPLIED transfer BOOKED 100", "APPLIED screening CLEAR 100")
}

func TestHostileDeliveries(t *testing.T) {
	s, vendor := newRail(t)
	d := newDesk()
	s.Drain()
	send := func(faults ...simkit.Fault) []error {
		t.Helper()
		must(s.Deliver(simva.Wire{VendorRef: vendor, Rail: "USD_ABA", Originator: "Someone Else", Amount: dec("250")}))
		return intake(t, d, s.Drain(faults...), s.VerifyWebhook, inbox.FromRail)
	}
	for fault, want := range map[simkit.Fault]error{simkit.Forged: ports.ErrSignature, simkit.Expired: ports.ErrWindow} {
		if got := send(fault); len(got) != 1 || !errors.Is(got[0], want) || len(d.Effects()) != 0 {
			t.Fatal(got, d.Effects())
		}
	}
	if got := send(simkit.Altered); len(got) != 1 || !errors.Is(got[0], inbox.ErrConflict) {
		t.Fatal(got)
	}
	equal(t, d.Effects(), "APPLIED transfer BOOKED 250")
}

// A late decision about version 1 has another subject than version 2.
func TestDecisionsPerVersion(t *testing.T) {
	s := must(simkyc.New(simkyc.Config{Now: clock, Next: simkit.Sequence(3), Keys: []ports.WebhookKey{key}}))
	d := newDesk()
	in := kyc.Submission{RequestID: "R1", ApplicationID: "A1", Version: 1, ApplicantType: "INDIVIDUAL", Fields: map[string]string{"lastName": "canary"}}
	first := must(s.SubmitApplication(t.Context(), in))
	in.RequestID, in.Version = "R2", 2
	second := must(s.SubmitApplication(t.Context(), in))
	if err := errors.Join(s.Decide(second.VendorRef, kyc.Approved, ""), s.Decide(first.VendorRef, kyc.Rejected, "LATE")); err != nil {
		t.Fatal(err)
	}
	list := s.Drain()
	subjects := map[string]string{}
	for _, p := range list {
		e := inbox.FromKYC(p, must(s.VerifyWebhook(p)))
		subjects[e.Fact.Subject] = e.Fact.Outcome
		if strings.Contains(fmt.Sprint(e.Detail), "canary") || strings.Contains(string(e.Raw), "canary") {
			t.Fatal("applicant data left the submission")
		}
	}
	if got := intake(t, d, list, s.VerifyWebhook, inbox.FromKYC); got != nil {
		t.Fatal(got)
	}
	if subjects["kyc:A1:1"] != "REJECTED" || subjects["kyc:A1:2"] != "APPROVED" || len(d.Effects()) != 4 {
		t.Fatal(subjects, d.Effects())
	}
}

// Bank account numbers appear in the raw evidence only.
func TestAccountDetailOmitsTheNumber(t *testing.T) {
	s, vendor := newRail(t)
	a := must(s.QueryAccount(t.Context(), vendor))
	list := s.Drain()
	e := inbox.FromRail(list[1], must(s.VerifyWebhook(list[1])))
	if !bytes.Contains(e.Raw, []byte(a.AccountNumber)) || strings.Contains(fmt.Sprint(e.Detail), a.AccountNumber) || e.Detail["customer_ref"] != "W1" {
		t.Fatal(e.Detail)
	}
}

func TestEmptyObservationSaysNothing(t *testing.T) {
	var p ports.SignedPayload
	for _, e := range []inbox.Event{
		inbox.FromKYC(p, kyc.WebhookEvent{Kind: ports.EventDecision}), inbox.FromRail(p, fiatrail.WebhookEvent{Kind: ports.EventAccount}),
		inbox.FromRail(p, fiatrail.WebhookEvent{Kind: ports.EventPayout, Payout: ports.UnknownPayout("P1")}),
		inbox.FromCustody(p, custody.WebhookEvent{Kind: ports.EventScreening}), inbox.FromCustody(p, custody.WebhookEvent{Kind: ports.EventTransfer}),
	} {
		if e.Fact.Stage != inbox.None || inbox.Merge(inbox.Fact{}, e.Fact) != inbox.Stale {
			t.Error("an empty observation became a fact", e.Fact)
		}
	}
}
