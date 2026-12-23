package simcobo_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/simcobo"
	"github.com/ckanner/lp-mm/backend/internal/domain/address"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/custody"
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

func config(t *testing.T) simcobo.Config {
	stock := simcobo.Stock{Token: dec(t, "5000"), Gas: dec(t, "1")}
	return simcobo.Config{Now: func() time.Time { return now }, Next: simkit.Sequence(1), Keys: []ports.WebhookKey{key}, PageSize: 1,
		Opening: map[string]simcobo.Stock{"ERC20": stock, "TRC20": stock, "SOL": stock}}
}

func start(t *testing.T) *simcobo.Simulator {
	t.Helper()
	s, err := simcobo.New(config(t))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func allocate(t *testing.T, s *simcobo.Simulator, customer, network string) custody.DepositAddress {
	t.Helper()
	a, err := s.AllocateDepositAddress(t.Context(), custody.AddressRequest{RequestID: customer + "-" + network, CustomerRef: customer, Asset: "USDT", Network: network})
	if err != nil || !address.ValidWallet("USDT", network, a.Address) {
		t.Fatal(a, err)
	}
	return a
}

// Gas is paid in the native asset of each network and in nothing else.
func TestContract(t *testing.T) {
	for network, c := range map[string]struct{ gas, cost string }{"ERC20": {"ETH", "0.0004"}, "TRC20": {"TRX", "0.5"}, "SOL": {"SOL", "0.000005"}} {
		t.Run(network, func(t *testing.T) {
			s := start(t)
			to := allocate(t, s, "payee", network)
			porttest.Custody{
				Provider: s, Address: custody.AddressRequest{RequestID: "R1", CustomerRef: "W1", Asset: "USDT", Network: network},
				Payout: custody.CryptoPayoutRequest{PayoutID: "P1", Network: network, Address: to.Address, Amount: ports.Money{Asset: "USDT", Value: dec(t, "998")}},
				Fail: func(call string, executed bool) {
					s.FailNext(call, map[bool]simkit.Reply{true: simkit.TimeoutExecuted, false: simkit.TimeoutLost}[executed])
				},
				Settle: func(id string) error { return s.Settle(id, dec(t, c.cost)) },
				Event:  func() ports.SignedPayload { return s.Drain()[0] },
			}.Run(t.Context(), t)
			o, err := s.QueryPayout(t.Context(), "P1")
			if err != nil || o.Cost != (ports.Money{Asset: c.gas, Value: dec(t, c.cost)}) || o.Requested.Value != dec(t, "998") {
				t.Fatal(o, err)
			}
			page, _ := s.ListBalancesAndTransfers(t.Context(), "")
			left, _ := dec(t, "1").Sub(dec(t, c.cost))
			for _, b := range page.Balances {
				want := dec(t, "5000")
				if b.Asset != "USDT" {
					want = dec(t, "1")
				}
				if b.Network == network && b.Asset == "USDT" {
					want = dec(t, "4002")
				} else if b.Network == network {
					want = left
				}
				if b.Posted != want || b.Vault != simcobo.Hot {
					t.Fatal("wrong pool", b, want)
				}
			}
		})
	}
}

func TestAddresses(t *testing.T) {
	s := start(t)
	seen := map[string]bool{}
	s.FailNext(simcobo.OpAddress, simkit.UpstreamLost)
	if a, err := s.AllocateDepositAddress(t.Context(), custody.AddressRequest{RequestID: "R1", CustomerRef: "W1", Asset: "USDT", Network: "SOL"}); !errors.Is(err, ports.ErrUnknown) || a != (custody.DepositAddress{}) {
		t.Fatal(a, err)
	}
	for _, customer := range []string{"W1", "W2"} {
		for _, network := range custody.Networks() {
			a := allocate(t, s, customer, network)
			if seen[a.Address] {
				t.Fatal("shared address", a)
			}
			seen[a.Address] = true
		}
	}
	if len(seen) != 6 {
		t.Fatal(seen)
	}
}

func TestCoins(t *testing.T) {
	s := start(t)
	to := allocate(t, s, "W1", "TRC20")
	in := simcobo.Coin{Address: to.Address, From: "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t", TxID: "0xabc", Amount: dec(t, "100"), Risk: ports.RiskHigh, Confirming: true}
	id, err := s.Deliver(in)
	if err != nil || id.Network != "TRC20" {
		t.Fatal(id, err)
	}
	// The screening result overtakes the transfer.
	events := s.Drain(simkit.Reordered)
	first, err := s.VerifyWebhook(events[0])
	if err != nil || first.Kind != ports.EventScreening || first.Transfer.Risk != ports.RiskHigh || first.Transfer.ID != id {
		t.Fatal(first, err)
	}
	last, err := s.VerifyWebhook(events[1])
	if err != nil || last.Kind != ports.EventTransfer || last.Transfer.Status != ports.Confirming || last.Transfer.Contract != "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t" {
		t.Fatal(last, err)
	}
	if err := s.Confirm(id); err != nil {
		t.Fatal(err)
	}
	in.Line, in.Risk, in.Confirming, in.Contract = 1, ports.RiskClear, false, "TA4Y62o6YC2Zsck9rZVGTvqW1AQ7X9zTnj"
	if fake, err := s.Deliver(in); err != nil || fake == id {
		t.Fatal(fake, err)
	}
	events = s.Drain()
	if e, err := s.VerifyWebhook(events[1]); err != nil || e.Transfer.Contract != in.Contract {
		t.Fatal("a counterfeit token must stay visible", e, err)
	}
	in.Address = "TA4Y62o6YC2Zsck9rZVGTvqW1AQ7X9zTnj"
	if _, err := s.Deliver(in); !errors.Is(err, ports.ErrInvalid) {
		t.Fatal("an unassigned address received funds", err)
	}
}

func TestMalformedEvents(t *testing.T) {
	s := start(t)
	to := allocate(t, s, "W1", "SOL")
	if _, err := s.Deliver(simcobo.Coin{Address: to.Address, From: "x", Amount: dec(t, "1"), Risk: ports.RiskClear}); err != nil {
		t.Fatal(err)
	}
	var screened, plain any
	for i, p := range s.Drain() {
		var body struct{ Data any }
		if err := json.Unmarshal(p.RawBody, &body); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			plain = body.Data
		} else {
			screened = body.Data
		}
	}
	for name, c := range map[string]struct {
		kind ports.EventKind
		data any
	}{
		"kind": {"OTHER", nil}, "payout": {ports.EventPayout, nil}, "transfer": {ports.EventTransfer, nil},
		"screening without a result": {ports.EventScreening, plain}, "transfer with a risk": {ports.EventTransfer, screened},
	} {
		s.Emit(c.kind, c.data)
		if e, err := s.VerifyWebhook(s.Drain()[0]); !errors.Is(err, ports.ErrMalformed) || e != (custody.WebhookEvent{}) {
			t.Error(name, err)
		}
	}
	s.Emit(ports.EventScreening, screened)
	if _, err := s.VerifyWebhook(s.Drain(simkit.Expired)[0]); !errors.Is(err, ports.ErrWindow) {
		t.Fatal(err)
	}
}

func TestConfiguration(t *testing.T) {
	for name, change := range map[string]func(*simcobo.Config){
		"clock": func(c *simcobo.Config) { c.Now = nil }, "keys": func(c *simcobo.Config) { c.Keys = nil }, "page": func(c *simcobo.Config) { c.PageSize = 0 },
	} {
		cfg := config(t)
		change(&cfg)
		if _, err := simcobo.New(cfg); !errors.Is(err, ports.ErrInvalid) {
			t.Error(name, err)
		}
	}
}
