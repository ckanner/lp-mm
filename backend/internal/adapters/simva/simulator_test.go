package simva_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/simva"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/fiatrail"
	"github.com/ckanner/lp-mm/backend/internal/ports/porttest"
	"github.com/ckanner/lp-mm/backend/internal/ports/simkit"
)

var (
	now = time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	key = ports.WebhookKey{Version: "k1", Secret: bytes.Repeat([]byte{7}, 32)}
)

func dec(t *testing.T, text string) amount.Decimal {
	t.Helper()
	d, err := amount.Parse(text, amount.MaxScale)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func config(t *testing.T) simva.Config {
	return simva.Config{Now: func() time.Time { return now }, Next: simkit.Sequence(1), Keys: []ports.WebhookKey{key}, PageSize: 1, Opening: dec(t, "5000")}
}

func start(t *testing.T) *simva.Simulator {
	t.Helper()
	s, err := simva.New(config(t))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func request() fiatrail.AccountRequest {
	return fiatrail.AccountRequest{RequestID: "R1", CustomerRef: "W1", ApplicantType: "INDIVIDUAL", HolderName: "Ada Lovelace", Currency: "USD", KYCRef: "K1"}
}

func wire(t *testing.T) fiatrail.WirePayoutRequest {
	return fiatrail.WirePayoutRequest{PayoutID: "P1", Rail: "USD_ABA", Amount: ports.Money{Asset: "USD", Value: dec(t, "998")},
		HolderName: "Ada Lovelace", BankName: "Test Bank", AccountNumber: "000123", RoutingNumber: "999999992"}
}

func TestContract(t *testing.T) {
	s := start(t)
	porttest.Rail{
		Provider: s, Account: request(), Payout: wire(t),
		Fail: func(call string, executed bool) {
			s.FailNext(call, map[bool]simkit.Reply{true: simkit.UpstreamExecuted, false: simkit.TimeoutLost}[executed])
		},
		Approve: s.Approve,
		Settle:  func(id string) error { return s.Settle(id, dec(t, "0.8")) },
		Event:   func() ports.SignedPayload { return s.Drain()[0] },
	}.Run(t.Context(), t)
	// Every attempt is counted, the refused ones included, and one was paid.
	page, err := s.ListBalancesAndTransfers(t.Context(), "")
	if err != nil || s.Calls(simva.OpPayout) != 5 || page.Balances[0].Posted != dec(t, "4001.2") {
		t.Fatal(s.Calls(simva.OpPayout), page, err)
	}
}

func TestAccountRejection(t *testing.T) {
	s := start(t)
	first, err := s.OpenVirtualAccount(t.Context(), request())
	if err != nil || first.State != fiatrail.AccountPending || first.AccountNumber != "" {
		t.Fatal(first.State, err)
	}
	if err := s.Decline("none", ""); !errors.Is(err, ports.ErrNotFound) {
		t.Fatal(err)
	}
	if err := s.Decline(first.VendorRef, "BANK_REJECTED"); err != nil {
		t.Fatal(err)
	}
	if err := s.Approve(first.VendorRef); !errors.Is(err, ports.ErrConflict) {
		t.Fatal("a rejected account opened", err)
	}
	same, err := s.OpenVirtualAccount(t.Context(), request())
	if err != nil || same.VendorRef != first.VendorRef || same.State != fiatrail.AccountRejected || same.Reason != "BANK_REJECTED" {
		t.Fatal("a repeated request must report the original rejection", same.State, err)
	}
	retry := request()
	retry.RequestID, retry.KYCRef = "R2", "K2"
	second, err := s.OpenVirtualAccount(t.Context(), retry)
	if err != nil || second.VendorRef == first.VendorRef || second.State != fiatrail.AccountPending {
		t.Fatal("a corrected application needs a new review", second.State, err)
	}
	retry.RequestID, retry.HolderName = "R3", "Another Name"
	if _, err := s.OpenVirtualAccount(t.Context(), retry); !errors.Is(err, ports.ErrConflict) {
		t.Fatal("one customer, two holders", err)
	}
	s.FailNext(simva.OpQuery, simkit.TimeoutExecuted)
	if a, err := s.QueryAccount(t.Context(), first.VendorRef); !errors.Is(err, ports.ErrUnknown) || a.State != fiatrail.AccountUnknown {
		t.Fatal(a.State, err)
	}
	events := s.Drain()
	e, err := s.VerifyWebhook(events[1])
	if err != nil || len(events) != 3 || e.Account.State != fiatrail.AccountRejected || e.Account.VendorRef != first.VendorRef {
		t.Fatal(len(events), err)
	}
}

func TestWires(t *testing.T) {
	s := start(t)
	account, err := s.OpenVirtualAccount(t.Context(), request())
	if err != nil {
		t.Fatal(err)
	}
	in := simva.Wire{VendorRef: account.VendorRef, Rail: "USD_ABA", Originator: "Someone Else", Amount: dec(t, "250.25")}
	if _, err := s.Deliver(in); !errors.Is(err, ports.ErrInvalid) {
		t.Fatal("a pending account received funds", err)
	}
	if err := s.Approve(account.VendorRef); err != nil {
		t.Fatal(err)
	}
	s.Drain()
	id, err := s.Deliver(in)
	if err != nil {
		t.Fatal(err)
	}
	events := s.Drain()
	e, err := s.VerifyWebhook(events[0])
	// The provider reports the name. It neither compares nor hides it.
	if err != nil || len(events) != 1 || e.Kind != ports.EventTransfer || e.Transfer.ID != id || e.Transfer.Counterparty != "Someone Else" ||
		e.Transfer.Destination != account.VendorRef || e.Transfer.Amount != dec(t, "250.25") || e.Transfer.Risk != ports.Unscreened {
		t.Fatal(e, err)
	}
	for _, bad := range []simva.Wire{{VendorRef: "none", Originator: "x", Amount: in.Amount}, {VendorRef: in.VendorRef, Rail: in.Rail, Amount: in.Amount}, {VendorRef: in.VendorRef, Rail: in.Rail, Originator: "x"}} {
		if _, err := s.Deliver(bad); !errors.Is(err, ports.ErrInvalid) {
			t.Error(bad, err)
		}
	}
	if o, err := s.InitiateWirePayout(t.Context(), wire(t)); err != nil || o.Network != "USD_ABA" {
		t.Fatal(o, err)
	}
	events = s.Drain()
	if e, err = s.VerifyWebhook(events[0]); err != nil || e.Kind != ports.EventPayout || e.Payout.Outcome != ports.Accepted {
		t.Fatal(e, err)
	}
}

func TestMalformedEvents(t *testing.T) {
	s := start(t)
	for name, c := range map[string]struct {
		kind ports.EventKind
		data any
	}{
		"kind": {"OTHER", nil}, "account": {ports.EventAccount, json.RawMessage("[]")}, "account number": {ports.EventAccount, fiatrail.VirtualAccount{State: fiatrail.AccountOpen}},
		"account state": {ports.EventAccount, fiatrail.VirtualAccount{VendorRef: "V1", State: "CLOSED"}}, "payout": {ports.EventPayout, nil}, "transfer": {ports.EventTransfer, nil},
		"screening": {ports.EventScreening, nil},
	} {
		s.Emit(c.kind, c.data)
		if e, err := s.VerifyWebhook(s.Drain()[0]); !errors.Is(err, ports.ErrMalformed) || e != (fiatrail.WebhookEvent{}) {
			t.Error(name, err)
		}
	}
	s.Emit(ports.EventPayout, nil)
	if _, err := s.VerifyWebhook(s.Drain(simkit.Forged)[0]); !errors.Is(err, ports.ErrSignature) {
		t.Fatal("parsed before it was authenticated", err)
	}
}

func TestConfiguration(t *testing.T) {
	for name, change := range map[string]func(*simva.Config){
		"clock": func(c *simva.Config) { c.Now = nil }, "keys": func(c *simva.Config) { c.Keys = nil }, "page": func(c *simva.Config) { c.PageSize = 0 },
	} {
		cfg := config(t)
		change(&cfg)
		if _, err := simva.New(cfg); !errors.Is(err, ports.ErrInvalid) {
			t.Error(name, err)
		}
	}
}
