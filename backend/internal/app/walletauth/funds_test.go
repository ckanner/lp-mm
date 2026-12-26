package walletauth

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Both secrets are worked out whatever becomes of the first. A right one costs
// nothing, a wrong one stays counted, and only the caller learns which it was.
func TestProveFunds(t *testing.T) {
	limit := Limited(moment)
	for name, c := range map[string]struct {
		password, code ports.Secret
		know           func(*Challenge)
		failAt         string
		passes         int
		fault          error
		want           Proof
		err            error
		calls          string
		spared         []Look
		excused        []Look // On top, when the request turns out to be a repeat.
	}{
		"right":          {want: Proof{Factor: bound.ID, Step: 100}, calls: "examine guess guess check spare spare pardon", spared: []Look{AtFund, AtCode}},
		"wrong password": {password: text(loginText), want: Proof{Refusal: ErrFundPassword, Reason: "BAD_FUND_PASSWORD", Factor: bound.ID, Step: 100}, calls: "examine guess guess check spare", spared: []Look{AtCode}, excused: []Look{AtFund}},
		"wrong code":     {code: text(bound.code(98)), want: Proof{Refusal: ErrCode, Reason: "BAD_CODE", Factor: bound.ID}, calls: "examine guess guess check spare", spared: []Look{AtFund}, excused: []Look{AtCode}},
		"both wrong":     {password: text(loginText), code: text(bound.code(98)), want: Proof{Refusal: ErrFundPassword, Reason: "BAD_FUND_PASSWORD", Factor: bound.ID}, calls: "examine guess guess check", excused: []Look{AtFund, AtCode}},
		"disabled":       {know: func(c *Challenge) { c.Disabled = true }, want: Proof{Refusal: ErrUnauthenticated, Reason: "CHANGED"}, calls: "examine pardon"},
		"changed since":  {know: func(c *Challenge) { c.Identity = 4 }, want: Proof{Refusal: ErrUnauthenticated, Reason: "CHANGED"}, calls: "examine pardon"},
		"locked":         {failAt: "examine", fault: limit, want: Proof{Refusal: limit}, calls: "examine"},
		"no store":       {failAt: "examine", err: errStore, calls: "examine"},
		"unavailable":    {failAt: "examine", fault: ErrUnavailable, err: ErrUnavailable, calls: "examine"},
		"no look left":   {failAt: "guess", fault: limit, want: Proof{Refusal: limit}, calls: "examine guess pardon"},
		"no code left":   {failAt: "guess", passes: 1, fault: limit, want: Proof{Refusal: limit}, calls: "examine guess guess pardon spare", spared: []Look{AtFund}},
		"busy hasher":    {failAt: "check", err: errStore, calls: "examine guess guess check pardon spare spare", spared: []Look{AtFund, AtCode}},
		// What cannot be given back counts too much, never too little.
		"not given back":   {failAt: "spare", want: Proof{Factor: bound.ID, Step: 100}, calls: "examine guess guess check spare", spared: []Look{AtFund}},
		"not all of it":    {failAt: "pardon", want: Proof{Factor: bound.ID, Step: 100}, calls: "examine guess guess check spare spare pardon", spared: []Look{AtFund, AtCode}},
		"nothing to prove": {know: func(c *Challenge) { c.Factor = Factor{} }, want: Proof{Refusal: ErrCode, Reason: "BAD_CODE"}, calls: "examine guess guess check spare", spared: []Look{AtFund}, excused: []Look{AtCode}},
	} {
		d := &desk{known: evidence(), failAt: c.failAt, passes: c.passes, fault: c.fault}
		if c.know != nil {
			c.know(&d.known)
		}
		password, code := text(fundText), rightCode()
		if c.password != (ports.Secret{}) {
			password = c.password
		}
		if c.code != (ports.Secret{}) {
			code = c.code
		}
		s := serviceFor(d, new([]time.Duration))
		got, err := s.ProveFunds(t.Context(), who, person(), password, code)
		if err != c.err || got.Refusal != c.want.Refusal || got.Reason != c.want.Reason || got.Factor != c.want.Factor || got.Step != c.want.Step || strings.Join(d.calls, " ") != c.calls || !slices.Equal(d.spared, c.spared) {
			t.Error(name, err, got.Refusal, got.Reason, got.Step, d.calls, d.spared)
		}
		d.calls, d.spared = nil, nil
		s.Excuse(t.Context(), got)
		if c.excused == nil && d.calls != nil || c.excused != nil && (!slices.Equal(d.spared, c.excused) || d.calls[len(d.calls)-1] != "pardon" || !d.left) {
			t.Error(name, "excused", d.calls, d.spared)
		}
		if len(d.next) != 0 && !slices.Equal(d.next, []Look{AtFund, AtCode}) || len(d.then) > 0 && !slices.Equal(d.then[0], []Look{AtCode}) {
			t.Error(name, "the rest is not named", d.next, d.then)
		}
	}
}

// teller plays the proof of the two secrets.
type teller struct {
	calls *[]string
	err   error
}

func (s teller) ProveFunds(_ context.Context, _ Origin, who Session, password, code ports.Secret) (Proof, error) {
	*s.calls = append(*s.calls, "prove "+who.UID+" "+password.Reveal()+" "+code.Reveal())
	return Proof{Factor: "F1", Step: 7}, s.err
}

func (s teller) Excuse(_ context.Context, p Proof) { *s.calls = append(*s.calls, "excuse "+p.Factor) }

func TestNumbered(t *testing.T) {
	const prove = "prove U1 fund 123456"
	for name, c := range map[string]struct {
		found, writes bool // An earlier record, before the secrets and after them.
		find, funds   error
		write, want   error
		out           string
		calls         []string
	}{
		"new":                    {out: "written", calls: []string{"find", prove, "write 7"}},
		"repeated":               {found: true, out: "earlier", calls: []string{"find"}},
		"repeated meanwhile":     {writes: true, out: "written", calls: []string{"find", prove, "write 7", "excuse F1"}},
		"not looked":             {find: errStore, want: errStore, out: "earlier", calls: []string{"find"}},
		"nobody can tell":        {funds: errStore, want: ErrUnknown, calls: []string{"find", prove}},
		"not written":            {write: ErrUnavailable, want: ErrUnavailable, out: "written", calls: []string{"find", prove, "write 7"}},
		"a number of the others": {writes: true, write: ErrConflict, want: ErrConflict, out: "written", calls: []string{"find", prove, "write 7", "excuse F1"}},
	} {
		var calls []string
		g := NewGate(1)
		out, err := Numbered(t.Context(), g, teller{&calls, c.funds}, Origin{}, Session{UID: "U1"}, text("fund"), text("123456"), func() (string, bool, error) {
			if g.Enter("U2") != nil {
				t.Error("nobody counts the requests")
			}
			calls = append(calls, "find")
			return "earlier", c.found, c.find
		}, func(p Proof) (string, bool, error) {
			calls = append(calls, fmt.Sprint("write ", p.Step))
			return "written", c.writes, c.write
		})
		if err != c.want || out != c.out || !slices.Equal(calls, c.calls) {
			t.Error(name, err, out, calls)
		}
		if g.Enter("U1") == nil {
			t.Error(name, "keeps its place")
		}
	}
	g := NewGate(1)
	g.Enter("U2")
	if out, err := Numbered[string](t.Context(), g, nil, Origin{}, Session{UID: "U1"}, text(""), text(""), nil, nil); err != ErrUnknown || out != "" {
		t.Error("no room", err)
	}
}

func TestGate(t *testing.T) {
	g := NewGate(2)
	one := g.Enter("U1")
	if one == nil || g.Enter("U1") != nil {
		t.Fatal("two requests of one customer")
	}
	two := g.Enter("U2")
	if two == nil || g.Enter("U3") != nil {
		t.Fatal("wrong room")
	}
	one()
	three := g.Enter("U3")
	if three == nil || g.Enter("U1") != nil || g.Enter("U2") != nil {
		t.Fatal("a place was lost, or taken twice")
	}
	two()
	three()
	if g.Enter("U1") == nil {
		t.Error("nobody can enter any more")
	}
}

// What a customer has typed stands in the letter as it is. It is never read again,
// so it cannot name a part of the letter itself.
func TestConfirmLetter(t *testing.T) {
	l := sample()
	l.Text = func(locale, key string) string {
		return map[string]string{"mail.saveRecipient.subject": "{brand}", "mail.target.bank": "{rail}|{holder}|{bank}|{tail}", "mail.target.chain": "{rail}|{address}"}[key] + map[string]string{"rail.USD_ABA": "ACH", "rail.SOL": "Solana"}[key]
	}
	body := l.Text
	l.Text = func(locale, key string) string {
		if key == SaveRecipient.Template+".body" {
			return locale + " {label} [{target}] {minutes} {link} {supportEmail}"
		}
		return body(locale, key)
	}
	for want, r := range map[string]Recipient{
		"en-US {link} [ACH|{brand}|the bank|6789] 30 ": {Label: "{link}", Rail: "USD_ABA", Holder: "{brand}", Bank: "the bank", Tail: "6789"},
		"en-US mine [Solana|So1ana] 30 ":               {Label: "mine", Rail: "SOL", Address: "So1ana"},
	} {
		link := l.Confirm(mailbox, "en-US", 30*time.Minute, r)
		text := link.Letter.Body.Reveal()
		_, token, _ := strings.Cut(text, "/app#/recipients?token=")
		token, _, _ = strings.Cut(token, " ")
		if !strings.HasPrefix(text, want) || token == "" || !slices.Equal(link.Digest, LinkDigest(ports.NewSecret(token))) || link.Purpose != "VERIFY_BENEFICIARY" || link.Letter.To != mailbox {
			t.Errorf("%q", text)
		}
	}
}
