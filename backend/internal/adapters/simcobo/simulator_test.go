package simcobo_test

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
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
	key = ports.WebhookKey{Version: "k1", Secret: ports.NewSecret(strings.Repeat("\x07", 32))}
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
	stock := simcobo.Stock{Token: dec(t, "5000"), Gas: dec(t, "10")}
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
	if err != nil || !simcobo.ValidAddress(network, a.Address) {
		t.Fatal(a, err)
	}
	return a
}

func deliveries(resend func(...simkit.Fault) []ports.SignedPayload) porttest.Webhooks {
	one := func(faults ...simkit.Fault) func() ports.SignedPayload {
		return func() ports.SignedPayload { return resend(faults...)[0] }
	}
	return porttest.Webhooks{Event: one(), Expired: one(simkit.Expired), Garbled: one(simkit.Garbled)}
}

// Real published addresses. The simulator never sends anything to them.
var receivers = map[string][2]string{
	"ERC20": {"0xdAC17F958D2ee523a2206206994597C13D831ec7", "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed"},
	"TRC20": {"TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t", "TJRyWwFs9wTFGZg3JbrVriFbNfCug5tDeC"},
	"SOL":   {"4vJ9JU1bJJE96FWSJKvHsmmFADCg4gpZQff4P3bkLKi", "Es9vMFrzaCERmJfrF4H2FYD4KCoNkY11McCe8BenwNYB"},
}

// Gas is paid in the native asset of each network and in nothing else.
func TestContract(t *testing.T) {
	for network, c := range map[string]struct{ gas, cost string }{"ERC20": {"ETH", "0.0004"}, "TRC20": {"TRX", "0.5"}, "SOL": {"SOL", "0.000005"}} {
		t.Run(network, func(t *testing.T) {
			s := start(t)
			porttest.Custody{
				Webhooks: deliveries(s.Resend), ValidAddress: simcobo.ValidAddress, Other: receivers[network][1], Provider: s, Address: custody.AddressRequest{RequestID: "R1", CustomerRef: "W1", Asset: "USDT", Network: network},
				Payout: custody.CryptoPayoutRequest{PayoutID: "P1", Network: network, Address: receivers[network][0], Amount: ports.Money{Asset: "USDT", Value: dec(t, "998")}},
				Fail: func(call string, executed bool) {
					s.FailNext(call, map[bool]simkit.Reply{true: simkit.TimeoutExecuted, false: simkit.TimeoutLost}[executed])
				},
				Script: porttest.Script{CostAsset: c.gas,
					Settle: func(id string) error { return s.Settle(id, dec(t, c.cost)) },
					Part:   func(id string, value amount.Decimal) error { return s.Pay(id, value, dec(t, c.cost)) },
					Refuse: func(id string) error { return s.Fail(id, "NETWORK_REJECTED") },
					Return: func(id string) error { _, err := s.Return(id, dec(t, "998"), dec(t, "0")); return err },
					Deposit: func(to string) error {
						_, err := s.Deliver(simcobo.Coin{Address: simcobo.Alias(to), From: receivers[network][1], Amount: dec(t, "100")})
						return err
					},
				},
			}.Run(t.Context(), t)
			o, err := s.QueryPayout(t.Context(), "P1")
			if err != nil || o.Cost != (ports.Money{Asset: c.gas, Value: dec(t, c.cost)}) || o.Requested.Value != dec(t, "998") {
				t.Fatal(o, err)
			}
			page, _ := s.ListBalancesAndTransfers(t.Context(), "")
			left := dec(t, "10")
			for range 3 { // The payout, the partial one and the simultaneous one.
				left, _ = left.Sub(dec(t, c.cost))
			}
			for _, b := range page.Balances {
				want := dec(t, "5000")
				if b.Asset != "USDT" {
					want = dec(t, "10")
				}
				if b.Network == network && b.Asset == "USDT" {
					want = dec(t, "3603") // 998 twice and 499 out, 998 and 100 in.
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

// A customer who copies a simulated address into a real wallet must be stopped
// by that wallet. The contract text still accepts it, so the pages work.
func TestSimulatedAddressesAreNotReal(t *testing.T) {
	s := start(t)
	contract := regexp.MustCompile("^[A-Za-z0-9]{26,64}$") // The address pattern of the wallet contract.
	for _, network := range custody.Networks() {
		a := allocate(t, s, "W1", network).Address
		for _, live := range custody.Networks() {
			if address.ValidWallet("USDT", live, a) || live != network && simcobo.ValidAddress(live, a) {
				t.Error("accepted elsewhere", live, a)
			}
		}
		if !strings.HasPrefix(a, "SIM"+network) || !contract.MatchString(a) {
			t.Error("no marker", a)
		}
		if o, err := s.InitiateCryptoPayout(t.Context(), custody.CryptoPayoutRequest{PayoutID: "P1", Network: network, Address: a, Amount: ports.Money{Asset: "USDT", Value: dec(t, "1")}}); !errors.Is(err, ports.ErrInvalid) || o != ports.UnknownPayout("P1") {
			t.Error("a payout uses real formats only", o, err)
		}
		for _, bad := range []string{"", "SIM" + network, strings.ToUpper(a), a + "00", a[:len(a)-2], strings.TrimPrefix(a, "SIM"+network), receivers[network][0]} {
			if simcobo.ValidAddress(network, bad) {
				t.Error("accepted", bad)
			}
		}
	}
	if simcobo.ValidAddress("BTC", "SIMBTC"+strings.Repeat("00", 20)) {
		t.Error("unknown network")
	}
}

// The first transfer was accepted although the answer was lost. The retry has a
// blank in front of the address.
func TestMalformedRetry(t *testing.T) {
	s := start(t)
	in := custody.CryptoPayoutRequest{PayoutID: "P1", Network: "TRC20", Address: receivers["TRC20"][0], Amount: ports.Money{Asset: "USDT", Value: dec(t, "998")}}
	s.FailNext(simcobo.OpPayout, simkit.TimeoutExecuted)
	if _, err := s.InitiateCryptoPayout(t.Context(), in); !errors.Is(err, ports.ErrTimeout) {
		t.Fatal(err)
	}
	bad := in
	bad.Address = " " + bad.Address
	if o, err := s.InitiateCryptoPayout(t.Context(), bad); !errors.Is(err, ports.ErrConflict) || errors.Is(err, ports.ErrInvalid) || o != ports.UnknownPayout("P1") {
		t.Fatal(o, err)
	}
	if o, err := s.QueryPayout(t.Context(), "P1"); err != nil || o.Outcome != ports.Accepted || o.Target != in.Target() {
		t.Fatal(o, err)
	}
	if err := s.Freeze("TRC20", dec(t, "4002.000001")); !errors.Is(err, ports.ErrInvalid) {
		t.Fatal(err)
	}
	if err := s.Freeze("TRC20", dec(t, "4002")); err != nil {
		t.Fatal(err)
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
		if e, err := s.VerifyWebhook(s.Drain()[0]); !errors.Is(err, ports.ErrMalformed) || e.Delivery.EventID == "" || e != (custody.WebhookEvent{Delivery: e.Delivery}) {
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
