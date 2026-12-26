package withdrawals

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/payees"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

var (
	proven = walletauth.Proof{Factor: "F1", Step: 7}
	chain  = payees.Target{Rail: "TRC20", Number: "Tsomewhere"}
	full   = payees.Content{Label: "mine", Target: chain, Full: ports.NewSecret("full"), Place: ports.NewSecret("place")}
)

func (s *shelf) FindWithdrawal(_ context.Context, _ walletauth.Origin, who walletauth.Session, e Entry) (Order, bool, error) {
	s.entry, s.calls = e, append(s.calls, "find "+who.UID)
	return Order{ID: "W-old"}, s.found, s.err
}

func (s *shelf) AddWithdrawal(_ context.Context, _ walletauth.Origin, who walletauth.Session, e Entry, proof walletauth.Proof) (Order, bool, error) {
	if e.ID != s.entry.ID || proof.Factor != proven.Factor || proof.Step != proven.Step {
		return Order{}, false, errors.New("another order")
	}
	s.calls = append(s.calls, "add "+who.UID)
	return Order{ID: e.ID}, false, s.err
}

func (s *shelf) ProveFunds(_ context.Context, _ walletauth.Origin, _ walletauth.Session, password, code ports.Secret) (walletauth.Proof, error) {
	s.calls = append(s.calls, "prove "+password.Reveal()+" "+code.Reveal())
	return proven, nil
}

func (s *shelf) Excuse(context.Context, walletauth.Proof) {}

func TestSubmit(t *testing.T) {
	who, from := walletauth.Session{UID: "U1"}, walletauth.Origin{RequestID: "R1"}
	in := Request{Number: "N1", Amount: "100.50", Bearer: "OUR", FeeRevision: 7, Target: chain, Save: true, Label: "mine", Contact: "ann@example.test",
		FundPassword: ports.NewSecret("fund"), Code: ports.NewSecret("123456"), Token: ports.NewSecret("the link")}
	store := &shelf{}
	desk := Service{Store: store, Funds: store, Gate: walletauth.NewGate(1), Rails: map[string]bool{"TRC20": true}, Target: func(label string, to payees.Target) (payees.Entry, error) {
		if to != chain || label != "mine" {
			return payees.Entry{}, walletauth.ErrInvalid
		}
		return payees.Entry{ID: "B1", Rail: to.Rail, Content: full}, nil
	}}
	got, err := desk.Submit(t.Context(), from, who, in)
	e := store.entry
	if err != nil || got.ID != e.ID || !slices.Equal(store.calls, []string{"find U1", "prove fund 123456", "add U1"}) {
		t.Error("submit", store.calls, err)
	}
	if !strings.HasPrefix(e.ID, "W-") || len(e.ID) < 20 || e.Number != "N1" || e.Typed.ID != "B1" || !e.Rails["TRC20"] || !slices.Equal(e.Token, walletauth.LinkDigest(in.Token)) ||
		e.Content != (Content{Amount: "100.5", Bearer: "OUR", FeeRevision: 7, Contact: "ann@example.test", Save: true, Target: full}) {
		t.Error("another entry")
	}
	store.found, store.calls = true, nil
	if got, err = desk.Submit(t.Context(), from, who, in); err != nil || got.ID != "W-old" || len(store.calls) != 1 || store.entry.ID == e.ID {
		t.Error("again", store.calls, err)
	}
	// Whoever does not save it has got no link, and a saved target is not read at all.
	in.Save = false
	if _, err = desk.Submit(t.Context(), from, who, in); err != nil || store.entry.Token != nil || store.entry.Typed.ID != "B1" {
		t.Error("typed for once", err)
	}
	in.Payee, in.Target, in.Label = "B7", payees.Target{}, ""
	if _, err = desk.Submit(t.Context(), from, who, in); err != nil || store.entry.Typed.ID != "" || store.entry.Content.Payee != "B7" || store.entry.Content.Target != (payees.Content{}) {
		t.Error("a saved one", err)
	}
	store.calls = nil
	for name, change := range map[string]func(*Request){"nothing": func(r *Request) { r.Amount = "0" }, "no amount": func(r *Request) { r.Amount = "1e3" }, "no target": func(r *Request) { r.Payee = "" }} {
		bad := in
		change(&bad)
		if _, err = desk.Submit(t.Context(), from, who, bad); err != walletauth.ErrInvalid || store.calls != nil {
			t.Error(name, store.calls, err)
		}
	}
}

func TestContent(t *testing.T) {
	typed := Content{Amount: "100.5", Bearer: "OUR", FeeRevision: 7, Contact: "ann@example.test", Save: true, Target: full}
	named := typed
	named.Payee, named.Save = "B7", false
	for _, c := range []Content{typed, named} {
		if back, err := ReadContent(c.Bytes()); err != nil || back != c {
			t.Error("lost something", err)
		}
	}
	for _, raw := range []string{"", "[]", "{}"} {
		if _, err := ReadContent([]byte(raw)); err != walletauth.ErrUnavailable {
			t.Error(raw, err)
		}
	}
	if !slices.Equal(typed.Intent(), []string{"100.5", "OUR", "7", "ann@example.test", "", "true", "mine", "full"}) || !slices.Equal(named.Intent(), []string{"100.5", "OUR", "7", "ann@example.test", "B7"}) {
		t.Error("another intent")
	}
}

func TestJudge(t *testing.T) {
	n := func(text string) amount.Decimal { return number(t, text) }
	known := Limits{Version: 3, Single: n("100"), ClientDay: n("150"), Hour: n("300"), Day: n("1000"), UsedClientDay: n("50"), UsedHour: n("200"), UsedDay: n("900")}
	good := Aim{Verified: true, Settled: true}
	for name, c := range map[string]struct {
		asked  string
		limits Limits
		to     Aim
		want   string
	}{
		"at every limit":     {"100", known, good, ""},
		"above every limit":  {"100.000001", known, good, "SINGLE_LIMIT CLIENT_DAY_LIMIT GLOBAL_HOUR_LIMIT GLOBAL_DAY_LIMIT"},
		"nobody has said":    {"1", Limits{}, good, "NO_LIMITS GLOBAL_NOT_ASSESSED"},
		"nobody has looked":  {"1", known, Aim{Ours: true}, "TARGET_UNVERIFIED TARGET_IS_OURS"},
		"looked at just now": {"1", known, Aim{Verified: true}, "TARGET_COOLDOWN"},
		"nothing is known":   {"1", Limits{}, Aim{}, "NO_LIMITS GLOBAL_NOT_ASSESSED TARGET_UNVERIFIED"},
	} {
		if got := Judge(n(c.asked), c.limits, c.to); strings.Join(got, " ") != c.want {
			t.Error(name, got)
		}
	}
}
