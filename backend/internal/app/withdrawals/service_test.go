package withdrawals

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

func number(t *testing.T, text string) amount.Decimal {
	t.Helper()
	out, err := amount.Parse(text, amount.MaxScale)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func terms(t *testing.T, fixed, rate, least, most string) Terms {
	t.Helper()
	return Terms{Revision: 7, Fixed: number(t, fixed), Rate: number(t, rate), Least: number(t, least), Most: number(t, most)}
}

func TestPrice(t *testing.T) {
	chain, bank := Ask{Rail: "SOL"}, Ask{Rail: "USD_SWIFT", Bearer: "SHA"}
	open, exact := terms(t, "2", "0", "10", "1000"), terms(t, "1", "0.001", "100", "1000")
	for name, c := range map[string]struct {
		ask      Ask
		terms    Terms
		amount   string
		fee, net string
		want     error
	}{
		"fixed":        {chain, open, "1000", "2", "998", nil},
		"the least":    {chain, open, "10", "2", "8", nil},
		"both parts":   {bank, exact, "100.01", "1.11", "98.9", nil},
		"a step below": {chain, open, "9.999999", "", "", walletauth.Refusal{Code: "AMOUNT_BELOW_MINIMUM", Limit: "10", Currency: "USDT"}},
		"a step above": {bank, exact, "1000.01", "", "", walletauth.Refusal{Code: "AMOUNT_ABOVE_MAXIMUM", Limit: "1000", Currency: "USD"}},
		"too precise":  {bank, exact, "100.001", "", "", walletauth.ErrInvalid},
		"zero":         {chain, open, "0", "", "", walletauth.ErrInvalid},
		"all of it":    {chain, terms(t, "10", "0", "10", "1000"), "10", "", "", walletauth.ErrUnavailable},
	} {
		c.ask.Amount = c.amount
		got, err := c.ask.Price(c.terms)
		if err != c.want {
			t.Error(name, err)
		}
		if err == nil && (got.Ask != c.ask || got.Terms != c.terms || got.Requested != number(t, c.amount) || got.Fee != number(t, c.fee) || got.Net != number(t, c.net)) {
			t.Error(name, got.Fee, got.Net)
		}
		if err != nil && got != (Quote{}) {
			t.Error(name, "refused and priced")
		}
	}
}

func TestStates(t *testing.T) {
	for state, want := range map[string]string{
		"FROZEN_EVALUATING": "PROCESSING", "PENDING_REVIEW": "PROCESSING", "PENDING_PAYOUT": "PROCESSING", "DISPATCHING": "PROCESSING", "SENT_PROCESSING": "PROCESSING",
		"PARTIAL_SETTLED": "PROCESSING", "UNKNOWN_RECONCILING": "PROCESSING", "COMPLETED": "COMPLETED", "PARTIAL_REFUNDED": "COMPLETED", "REJECTED_REFUNDED": "FAILED", "FAILED_REFUNDED": "FAILED",
	} {
		if o := (Order{Status: state}); o.Display() != want || o.Detail() != state {
			t.Error(state, o.Display(), o.Detail())
		}
	}
	back := Order{Status: "COMPLETED", Returned: number(t, "1")}
	if back.Detail() != "BOUNCED_RECORDED" || back.Display() != "COMPLETED" {
		t.Error("sent back", back.Detail(), back.Display())
	}
	if back.Status = "PARTIAL_REFUNDED"; back.Detail() != "PARTIAL_REFUNDED" {
		t.Error("sent back in part", back.Detail())
	}
}

var errStore = errors.New("store")

type shelf struct {
	asked []any
	entry Entry
	calls []string
	found bool
	err   error
}

func (s *shelf) Quote(_ context.Context, who walletauth.Session, a Ask, served bool) (Quote, error) {
	s.asked = []any{who.UID, a, served}
	return Quote{Ask: a}, errStore
}

func (s *shelf) Order(_ context.Context, uid, id, number string) (Order, error) {
	s.asked = []any{uid, id, number}
	return Order{ID: "W-1"}, errStore
}

func TestReads(t *testing.T) {
	who := walletauth.Session{UID: "U1"}
	store := &shelf{}
	s := Service{Store: store, Rails: map[string]bool{"SOL": true, "TRC20": false}, Gate: walletauth.NewGate(1)}
	for _, k := range []struct {
		rail   string
		served bool
	}{{"SOL", true}, {"TRC20", false}, {"ERC20", false}} {
		in := Ask{Rail: k.rail, Amount: "5"}
		if out, err := s.Preview(t.Context(), who, in); err != errStore || out.Ask != in || !slices.Equal(store.asked, []any{"U1", in, k.served}) {
			t.Error("preview", k.rail, store.asked, err)
		}
	}
	// It has a place of its own beside the order of the same customer, and not beside others.
	s.Gate = walletauth.NewGate(1)
	leave := s.Gate.Enter("U2")
	store.asked = nil
	if _, err := s.Preview(t.Context(), who, Ask{Rail: "SOL"}); err != walletauth.ErrUnavailable || store.asked != nil {
		t.Error("no room", store.asked, err)
	}
	leave()
	s.Gate = walletauth.NewGate(2)
	leave = s.Gate.Enter("U1")
	if _, err := s.Preview(t.Context(), who, Ask{Rail: "SOL"}); err != errStore {
		t.Error("an order is in the way of its preview", err)
	}
	leave()
	if out, err := s.Read(t.Context(), who, "W-1"); err != errStore || out.ID != "W-1" || !slices.Equal(store.asked, []any{"U1", "W-1", ""}) {
		t.Error("read", store.asked, err)
	}
	if out, err := s.Lookup(t.Context(), who, "N1"); err != errStore || out.ID != "W-1" || !slices.Equal(store.asked, []any{"U1", "", "N1"}) {
		t.Error("lookup", store.asked, err)
	}
}
