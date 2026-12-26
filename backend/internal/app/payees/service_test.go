package payees

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

var (
	errStore = errors.New("down")
	origin   = walletauth.Origin{Address: "192.0.2.1", RequestID: "R1"}
	customer = walletauth.Session{UID: "U1", Email: ports.NewSecret("person@example.test"), Locale: "en-US", Revision: 3}
	now      = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	proven   = walletauth.Proof{Factor: "F1", Step: 7}
)

// shelf plays the store and the proof of the secrets, and fails at one step.
type shelf struct {
	calls  []string
	failAt string
	found  string // The step that finds an earlier record.
	entry  Entry
	token  []byte
	proof  walletauth.Proof
	link   walletauth.Link
	items  []Payee
	asked  string
	inside func()
}

func (s *shelf) step(name string) error {
	if s.calls = append(s.calls, name); name == s.failAt {
		return errStore
	}
	if s.inside != nil {
		s.inside()
	}
	return nil
}

func (s *shelf) FindPayee(_ context.Context, _ walletauth.Origin, _ walletauth.Session, e Entry) (Payee, bool, error) {
	s.entry = e
	return Payee{ID: "earlier"}, s.found == "find", s.step("find")
}

func (s *shelf) AddPayee(_ context.Context, _ walletauth.Origin, _ walletauth.Session, e Entry, token []byte, proof walletauth.Proof) (Payee, bool, error) {
	if e.ID != s.entry.ID {
		return Payee{}, false, errors.New("another record")
	}
	s.token, s.proof = token, proof
	return Payee{ID: "new"}, s.found == "add", s.step("add")
}

func (s *shelf) MailPayee(_ context.Context, _ walletauth.Origin, _ walletauth.Session, e Entry, link walletauth.Link) (time.Time, error) {
	s.entry, s.link = e, link
	return now, s.step("mail")
}

func (s *shelf) Payees(_ context.Context, uid, after string, most int) ([]Payee, error) {
	s.asked = fmt.Sprint(uid, " ", after, " ", most)
	return s.items[:min(most, len(s.items))], s.step("list")
}

func (s *shelf) PayeeByNumber(_ context.Context, uid, number string) (Payee, error) {
	return Payee{ID: uid + number}, s.step("lookup")
}

func (s *shelf) DeletePayee(_ context.Context, _ walletauth.Origin, who walletauth.Session, id string) error {
	s.asked = who.UID + " " + id
	return s.step("delete")
}

func (s *shelf) ProveFunds(_ context.Context, _ walletauth.Origin, _ walletauth.Session, password, code ports.Secret) (walletauth.Proof, error) {
	s.asked = password.Reveal() + " " + code.Reveal()
	return proven, s.step("prove")
}

func (s *shelf) Excuse(_ context.Context, p walletauth.Proof) {
	if p.Step == proven.Step {
		_ = s.step("excuse")
	}
}

func serviceFor(s *shelf) Service {
	return Service{Store: s, Funds: s, Checks: Checks{Country: func(code string) bool { return code == "DE" }, Contracts: map[string]string{"ERC20": usdt}},
		Compare: func(t Target) (ports.Secret, ports.Secret, error) {
			if t.Rail == "" {
				return ports.Secret{}, ports.Secret{}, errStore
			}
			return ports.NewSecret("full " + t.Number), ports.NewSecret("place " + t.Number), nil
		},
		Letters: &walletauth.Letters{Origin: "https://wallet.example.test", Pages: map[string]string{"VERIFY_BENEFICIARY": "/recipients"}, Text: func(_, key string) string {
			return map[string]string{"mail.target.bank": "{holder}/{bank}/{tail}", "mail.target.chain": "{address}"}[key] + map[bool]string{true: "{label} {target} {minutes}"}[strings.HasSuffix(key, ".body")]
		}},
		Life: 30 * time.Minute, Gate: walletauth.NewGate(1), Page: 3}
}

var bank = Target{Rail: byABA, Holder: "the holder", Bank: "the bank", Number: "00123456789", Code: "021000021"}

func TestAdd(t *testing.T) {
	in := Request{Number: "N1", Label: "mine", Target: bank, FundPassword: ports.NewSecret("fund"), Code: ports.NewSecret("123456"), Token: ports.NewSecret("the link")}
	for name, c := range map[string]struct {
		failAt, found string
		want          error
		id, calls     string
	}{
		"new":                    {id: "new", calls: "find prove add"},
		"repeated":               {found: "find", id: "earlier", calls: "find"},
		"repeated meanwhile":     {found: "add", id: "new", calls: "find prove add excuse"},
		"not looked":             {failAt: "find", want: errStore, id: "earlier", calls: "find"},
		"nobody can tell":        {failAt: "prove", want: walletauth.ErrUnknown, calls: "find prove"},
		"not saved":              {failAt: "add", want: errStore, id: "new", calls: "find prove add"},
		"a number of the others": {failAt: "add", found: "add", want: errStore, id: "new", calls: "find prove add excuse"},
	} {
		s := &shelf{failAt: c.failAt, found: c.found}
		desk := serviceFor(s)
		s.inside = func() {
			if s.inside = nil; desk.Gate.Enter("U2") != nil {
				t.Error("nobody counts the requests")
			}
		}
		got, err := desk.Add(t.Context(), origin, customer, in)
		if err != c.want || got.ID != c.id || strings.Join(s.calls, " ") != c.calls {
			t.Error(name, err, got.ID, s.calls)
		}
		if desk.Gate.Enter("U1") == nil {
			t.Error(name, "keeps its place")
		}
		if slices.Contains(s.calls, "add") && (s.asked != "fund 123456" || s.proof.Step != proven.Step || !slices.Equal(s.token, walletauth.LinkDigest(in.Token))) {
			t.Error(name, "other secrets arrived")
		}
		if e := s.entry; e.ID == "" || e.Number != "N1" || e.Rail != byABA || e.Currency != "USD" || e.Shown != "****6789" || e.Wrong != nil || e.Content.Label != "mine" || e.Content.Target != bank ||
			e.Content.Full.Reveal() != "full 00123456789" || e.Content.Place.Reveal() != "place 00123456789" {
			t.Error(name, "another record")
		}
	}
	s := &shelf{}
	desk := serviceFor(s)
	desk.Gate.Enter("U2")
	if _, err := desk.Add(t.Context(), origin, customer, in); err != walletauth.ErrUnknown || s.calls != nil {
		t.Error("no room", err, s.calls)
	}
	// What is wrong with a target waits until the number is known to be free.
	in.Target.Code = "021000022"
	if _, err := serviceFor(s).Add(t.Context(), origin, customer, in); err != nil || s.entry.Wrong != error(ErrTarget) {
		t.Error("said too early", err, s.entry.Wrong)
	}
	in.Target.Rail = ""
	if _, err := serviceFor(s).Add(t.Context(), origin, customer, in); err != walletauth.ErrInvalid {
		t.Error("no target", err)
	}
}

func TestMail(t *testing.T) {
	s := &shelf{}
	desk := serviceFor(s)
	for want, in := range map[string]Target{"mine the holder/the bank/6789 30": bank, "mine " + mixed + " 30": {Rail: "ERC20", Number: mixed}} {
		again, err := desk.Mail(t.Context(), origin, customer, "mine", in)
		if err != nil || !again.Equal(now) || s.link.Letter.Body.Reveal() != want || s.link.Letter.To != customer.Email || s.link.Purpose != "VERIFY_BENEFICIARY" || s.entry.Content.Target != in {
			t.Error(want, err, s.link.Letter.Body.Reveal())
		}
	}
	if _, err := desk.Mail(t.Context(), origin, customer, "mine", Target{}); err != walletauth.ErrInvalid {
		t.Error("no target", err)
	}
	s.failAt = "mail"
	if _, err := desk.Mail(t.Context(), origin, customer, "mine", bank); err != errStore {
		t.Error("not sent", err)
	}
	desk.Letters = nil
	if _, err := desk.Mail(t.Context(), origin, customer, "mine", bank); err != walletauth.ErrUnavailable {
		t.Error("no mail server", err)
	}
}

func TestLists(t *testing.T) {
	s := &shelf{}
	desk := serviceFor(s)
	for i := range 4 {
		s.items = append(s.items, Payee{ID: fmt.Sprint("B", i)})
	}
	for _, c := range []struct {
		limit, items int
		next, asked  string
	}{{0, 3, "B2", "U1 B9 4"}, {-1, 3, "B2", "U1 B9 4"}, {4, 3, "B2", "U1 B9 4"}, {3, 3, "B2", "U1 B9 4"}, {2, 2, "B1", "U1 B9 3"}, {1, 1, "B0", "U1 B9 2"}} {
		got, err := desk.List(t.Context(), customer, "B9", c.limit)
		if err != nil || len(got.Items) != c.items || got.Next != c.next || s.asked != c.asked {
			t.Error(c, err, len(got.Items), got.Next, s.asked)
		}
	}
	s.items = s.items[:3]
	if got, err := desk.List(t.Context(), customer, "", 3); err != nil || len(got.Items) != 3 || got.Next != "" {
		t.Error("the last page", err, got.Next)
	}
	s.failAt = "list"
	if got, err := desk.List(t.Context(), customer, "", 3); err != errStore || got.Items != nil {
		t.Error("no list", err)
	}
	if got, err := desk.Lookup(t.Context(), customer, "N1"); err != nil || got.ID != "U1N1" {
		t.Error("lookup", err, got.ID)
	}
	s.failAt = "delete"
	if err := desk.Delete(t.Context(), origin, customer, "B1"); err != errStore || s.asked != "U1 B1" {
		t.Error("delete", err, s.asked)
	}
}

func TestReady(t *testing.T) {
	if err := serviceFor(&shelf{}).Ready(); err != nil {
		t.Error(err)
	}
	for name, change := range map[string]func(*Service){
		"store": func(s *Service) { s.Store = nil }, "secrets": func(s *Service) { s.Funds = nil }, "rules": func(s *Service) { s.Compare = nil }, "gate": func(s *Service) { s.Gate = nil },
		"countries": func(s *Service) { s.Checks.Country = nil }, "contracts": func(s *Service) { s.Checks.Contracts = map[string]string{"SOL": usdt} }, "page": func(s *Service) { s.Page = 0 }, "life": func(s *Service) { s.Life = 0 },
	} {
		s := serviceFor(&shelf{})
		if change(&s); s.Ready() == nil {
			t.Error("ready without", name)
		}
	}
}
