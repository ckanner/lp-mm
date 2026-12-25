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

// The seed of RFC 6238, appendix B.
var bound = Factor{ID: "F1", Seed: ports.NewSecret("GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ")}

func (d *desk) Examine(_ context.Context, _ Origin, _ string, next ...Look) (Challenge, error) {
	d.next = next
	return d.known, d.step("examine")
}
func (d *desk) Pardon(ctx context.Context, _ Origin, c Challenge) error {
	d.left = ctx.Err() == nil && c.UID == d.known.UID
	return d.step("pardon")
}
func (d *desk) Guess(_ context.Context, _ Origin, c Challenge, at Look, next ...Look) error {
	d.looks, d.then = append(d.looks, at), append(d.then, next)
	if c.UID != d.known.UID {
		return errStore
	}
	return d.step("guess")
}
func (d *desk) Spare(ctx context.Context, _ Origin, c Challenge, at Look) error {
	d.spared, d.left = append(d.spared, at), ctx.Err() == nil && c.UID == d.known.UID
	return d.step("spare")
}
func (d *desk) Forget(_ context.Context, _ Origin, to ports.Secret, device []byte, w Writer) (time.Time, error) {
	d.link, d.device = w(to, "en-US"), device
	return moment, d.step("forget")
}
func (d *desk) Redeem(_ context.Context, token []byte, purpose string) (Challenge, error) {
	d.token, d.kind = token, purpose
	if d.redeemed != nil {
		_ = d.step("redeem")
		return *d.redeemed, d.refused
	}
	return d.known, d.step("redeem")
}
func (d *desk) Apply(_ context.Context, _ Origin, c Challenge, in Change) (Session, error) {
	d.challenge, d.change = c, in
	return Session{UID: "U1"}, d.step("apply")
}
func (d *desk) Enroll(_ context.Context, _ Origin, c Challenge, f Factor) (time.Time, error) {
	d.challenge, d.factor = c, f
	return moment, d.step("enroll")
}
func (d *desk) SetLocale(_ context.Context, uid, locale string) error {
	return d.step("locale " + uid + " " + locale)
}
func (d *desk) Propose(_ context.Context, _ Origin, c Challenge, p Proposal) (EmailChange, error) {
	d.challenge, d.proposal = c, p
	return EmailChange{ID: p.ID}, d.step("propose")
}
func (d *desk) EmailChange(_ context.Context, uid string) (EmailChange, error) {
	return EmailChange{ID: uid}, d.step("read change")
}
func (d *desk) Cancel(_ context.Context, _ Origin, uid string) (EmailChange, error) {
	return EmailChange{ID: uid}, d.step("cancel")
}
func (d *desk) Confirm(_ context.Context, _ Origin, _ Session, token, device []byte) (EmailChange, error) {
	d.token, d.device = token, device
	return EmailChange{Status: d.status}, d.step("confirm")
}
func (d *desk) Recover(_ context.Context, _ Origin, c Challenge, r Request) (Recovery, error) {
	d.challenge, d.request = c, r
	return Recovery{ID: r.ID}, d.step("recover")
}
func (d *desk) Recovery(_ context.Context, uid string) (Recovery, error) {
	return Recovery{ID: uid}, d.step("read recovery")
}
func (d *desk) Review(_ context.Context, _ Origin, r Review) (Recovery, error) {
	d.reviewed = r
	return Recovery{ID: r.ID}, d.step("review")
}

const (
	loginText = "correct horse battery"
	fundText  = "another good secret"
	nextText  = "a third good secret"
)

func text(s string) ports.Secret { return ports.NewSecret(s) }

// person has everything: a verified address, both passwords and a code.
func person() Session {
	return Session{UID: "U1", Email: mailbox, Locale: "zh-CN", Scope: ScopeFull, Revision: 3, Verified: true, FundPassword: true, TwoFactor: true}
}

func evidence() Challenge {
	return Challenge{UID: "U1", Email: mailbox, Login: 2, Identity: 3, Verified: true, Credential: Credential{Hash: []byte(loginText)}, Fund: Credential{Hash: []byte(fundText)},
		Factor: bound, At: time.Unix(3000, 0)}
}

func rightCode() ports.Secret { return text(bound.code(100)) }

func TestTotp(t *testing.T) {
	for at, want := range map[int64]string{59: "287082", 1111111109: "081804", 1234567890: "005924", 20000000000: "353130"} {
		if got := bound.code(at / 30); got != want || bound.step(text(want), time.Unix(at, 0)) != at/30 {
			t.Error(at, got)
		}
	}
	// One window to each side, and no more.
	for step, want := range map[int64]int64{98: 0, 99: 99, 100: 100, 101: 101, 102: 0} {
		if got := bound.step(text(bound.code(step)), time.Unix(100*30+15, 0)); got != want {
			t.Error("window", step, got)
		}
	}
	f := newFactor()
	if other := newFactor(); f.ID == other.ID || f.Seed == other.Seed || len(f.Seed.Reveal()) != 32 {
		t.Error("a repeated seed")
	}
	uri := f.uri("A & B", text("a+b@example.test")).Reveal()
	if uri != "otpauth://totp/A%20%26%20B:a%2Bb%40example.test?secret="+f.Seed.Reveal()+"&issuer=A%20%26%20B&algorithm=SHA1&digits=6&period=30" {
		t.Error(uri)
	}
	if (Factor{}).step(text(""), moment) != 0 || strings.Contains(fmt.Sprintf("%v %+v %#v", f, f, Enrollment{Secret: f.Seed}), f.Seed.Reveal()) {
		t.Error("no factor accepts a code, or a seed shows itself")
	}
}

// Each one asks for the password, then for whatever else is bound, and counts
// only a wrong secret.
func TestProof(t *testing.T) {
	good := FundPasswordChange{Login: text(loginText), Current: text(fundText), Next: text(nextText), Code: rightCode()}
	for name, c := range map[string]struct {
		in     func(*FundPasswordChange)
		know   func(*Challenge)
		failAt string
		want   error
		reason string
		calls  string
	}{
		"right":               {calls: "examine check guess check spare guess spare pardon hash check check apply"},
		"locked":              {failAt: "examine", want: errStore, calls: "examine"},
		"hash has no room":    {failAt: "check", want: errStore, calls: "examine check pardon"},
		"wrong password":      {in: func(p *FundPasswordChange) { p.Login = text("wrong") }, want: ErrCredentials, reason: "BAD_PASSWORD", calls: "examine check reject"},
		"not logged":          {in: func(p *FundPasswordChange) { p.Login = text("wrong") }, failAt: "reject", want: errStore, reason: "BAD_PASSWORD", calls: "examine check reject"},
		"no fund password":    {in: func(p *FundPasswordChange) { p.Current = ports.Secret{} }, want: ErrNoFundPassword, calls: "examine check pardon"},
		"wrong fund password": {in: func(p *FundPasswordChange) { p.Current = text(loginText) }, want: ErrFundPassword, reason: "BAD_FUND_PASSWORD", calls: "examine check guess check reject"},
		"first fund password": {in: func(p *FundPasswordChange) { p.Current = ports.Secret{} }, know: func(c *Challenge) { c.Fund = Credential{} }, calls: "examine check guess spare pardon hash check apply"},
		"no code":             {in: func(p *FundPasswordChange) { p.Code = ports.Secret{} }, want: ErrCodeMissing, calls: "examine check guess check spare pardon"},
		"wrong code":          {in: func(p *FundPasswordChange) { p.Code = text(bound.code(98)) }, want: ErrCode, reason: "BAD_CODE", calls: "examine check guess check spare guess reject"},
		"no looks left":       {failAt: "guess", want: errStore, calls: "examine check guess pardon"},
		"look not given back": {failAt: "spare", want: errStore, calls: "examine check guess check spare"},
		"no authenticator":    {in: func(p *FundPasswordChange) { p.Code = ports.Secret{} }, know: func(c *Challenge) { c.Factor = Factor{} }, calls: "examine check guess check spare pardon hash check check apply"},
		"not pardoned":        {failAt: "pardon", want: errStore, calls: "examine check guess check spare guess spare pardon"},
		"disabled":            {know: func(c *Challenge) { c.Disabled = true }, want: ErrUnauthenticated, calls: "examine pardon"},
		"changed since":       {know: func(c *Challenge) { c.Identity = 4 }, want: ErrUnauthenticated, calls: "examine pardon"},
		"login password":      {in: func(p *FundPasswordChange) { p.Next = text(loginText) }, want: ErrReused, reason: "REUSED", calls: "examine check guess check spare guess spare pardon hash check check reject"},
		"same again":          {in: func(p *FundPasswordChange) { p.Next = text(fundText) }, want: ErrReused, reason: "REUSED", calls: "examine check guess check spare guess spare pardon hash check reject"},
		"not hashed":          {failAt: "hash", want: errStore, calls: "examine check guess check spare guess spare pardon hash"},
		"not applied":         {failAt: "apply", want: errStore, calls: "examine check guess check spare guess spare pardon hash check check apply"},
		"weak":                {in: func(p *FundPasswordChange) { p.Next = text("1234567") }, want: ErrWeak},
	} {
		d, in := &desk{known: evidence(), failAt: c.failAt}, good
		if c.in != nil {
			c.in(&in)
		}
		if c.know != nil {
			c.know(&d.known)
		}
		pass, err := serviceFor(d, new([]time.Duration)).SetFundPassword(t.Context(), who, person(), in)
		if err != c.want || strings.Join(d.calls, " ") != c.calls || d.reason != c.reason || c.reason != "" && d.kind != "FUND_PASSWORD" || (pass.Ticket.Cookie() == "") != (err != nil) {
			t.Error(name, err, d.calls, d.reason)
		}
	}
	late := &desk{known: evidence(), failAt: "check", passes: 1}
	if _, err := serviceFor(late, new([]time.Duration)).SetFundPassword(t.Context(), who, person(), good); err != errStore || strings.Join(late.calls, " ") != "examine check guess check pardon spare" || !late.left {
		t.Error("no room for the second hash", err, late.calls)
	}
	guess := &desk{known: evidence(), failAt: "guess", passes: 1}
	if _, err := serviceFor(guess, new([]time.Duration)).SetFundPassword(t.Context(), who, person(), good); err != errStore || !slices.Equal(guess.looks, []Look{AtFund, AtCode}) || !slices.Equal(guess.spared, []Look{AtFund}) {
		t.Error("no look at the code left", err, guess.looks)
	}
	stranger, d := person(), &desk{known: evidence()}
	stranger.Verified = false
	if _, err := serviceFor(d, new([]time.Duration)).SetFundPassword(t.Context(), who, stranger, good); err != ErrUnverified || len(d.calls) != 0 {
		t.Error("a fund password without an address", err)
	}
	// What was used up by a proof is spent with the change.
	_, _ = serviceFor(d, new([]time.Duration)).SetFundPassword(t.Context(), who, person(), good)
	if c := d.change; d.challenge.Step != 100 || c.Kind != "FUND_PASSWORD" || c.Cooldown != "FUND_PASSWORD_CHANGED" || c.Fund == nil || c.Login != nil || c.Factor != "" || c.Token != nil || c.Next.Scope != ScopeFull || c.Next.Digest == nil || c.Next.Device == nil {
		t.Error("wrong change")
	}
}

func TestPasswords(t *testing.T) {
	d, waits := &desk{known: evidence()}, []time.Duration{}
	s := serviceFor(d, &waits)
	in := PasswordChange{Current: text(loginText), Next: text(nextText), Code: rightCode()}
	pass, err := s.ChangePassword(t.Context(), who, person(), in)
	if c := d.change; err != nil || pass.Ticket.Cookie() != "" || !slices.Equal(c.Next.Device, deviceDigest(pass.Device)) || c.Next.Digest != nil || c.Kind != "PASSWORD_CHANGE" || c.Cooldown != "LOGIN_PASSWORD_CHANGED" || c.Login == nil || c.Fund != nil || c.Token != nil || d.challenge.Step != 100 {
		t.Error("changed", err)
	}
	for name, c := range map[string]struct {
		next, current string
		want          error
	}{"weak": {"1234567", loginText, ErrWeak}, "wrong": {nextText, "wrong", ErrCredentials}, "same": {loginText, loginText, ErrReused}, "fund password": {fundText, loginText, ErrReused}} {
		in.Next, in.Current = text(c.next), text(c.current)
		if _, err = s.ChangePassword(t.Context(), who, person(), in); err != c.want {
			t.Error(name, err)
		}
	}

	d.calls, waits = nil, nil
	if again, err := s.ForgotPassword(t.Context(), who, mailbox, text("a browser")); err != nil || !again.Equal(moment) || len(waits) != 1 || !slices.Equal(d.device, deviceDigest(text("a browser"))) || d.link.Purpose != "RESET_PASSWORD" || !strings.Contains(d.link.Letter.Body.Reveal(), "/app#/reset-password?token=") {
		t.Error("forgot", err)
	}
	reset := func(next string) error {
		pass, err = s.ResetPassword(t.Context(), who, text("the link"), text(next))
		return err
	}
	if err = reset(nextText); err != nil || pass.Ticket.Cookie() != "" || len(waits) != 2 || d.kind != "RESET_PASSWORD" || !slices.Equal(d.token, tokenDigest("the link")) {
		t.Error("reset", err)
	}
	if c := d.change; !slices.Equal(c.Token, d.token) || c.Kind != "PASSWORD_RESET" || c.Cooldown != "LOGIN_PASSWORD_RESET" || c.Login == nil || c.Next.Digest != nil || !slices.Equal(c.Next.Device, deviceDigest(pass.Device)) || pass.Keep != 90*24*time.Hour {
		t.Error("wrong reset")
	}
	if reset("1234567") != ErrWeak || reset(mailbox.Reveal()) != ErrWeak || reset(loginText) != ErrReused || reset(fundText) != ErrReused {
		t.Error("reset to a bad password")
	}
	// Its answer tells what the current ones are. That look never comes back.
	d.looks, d.spared, d.kind = nil, nil, ""
	if reset(fundText) != ErrReused || !slices.Equal(d.looks, []Look{ByLink}) || d.spared != nil || d.kind != "PASSWORD_RESET" || d.reason != "REUSED" {
		t.Error("a free look", d.looks, d.spared)
	}
	d.known.Fund, d.looks = Credential{}, nil
	if reset(nextText) != nil || !slices.Equal(d.looks, []Look{ByLink}) {
		t.Error("a free look at the login password", d.looks)
	}
	d.known = evidence()
	for _, next := range []string{nextText, fundText} {
		d.looks, d.spared = nil, nil
		if _, err = s.ChangePassword(t.Context(), who, person(), PasswordChange{Current: text(loginText), Next: text(next), Code: rightCode()}); (err != nil) != (next == fundText) || !slices.Equal(d.looks, []Look{AtCode, AtChange}) || !slices.Equal(d.spared, []Look{AtCode}) || !slices.Equal(d.next, []Look{AtCode, AtChange}) {
			t.Error("a free look with a session", next, d.looks, d.spared)
		}
	}
	d.known.Fund, d.looks = Credential{}, nil
	if _, err = s.ChangePassword(t.Context(), who, person(), PasswordChange{Current: text(loginText), Next: text(nextText), Code: rightCode()}); err != nil || !slices.Equal(d.looks, []Look{AtCode}) {
		t.Error("counted where nothing is", d.looks)
	}
	d.known, d.failAt = evidence(), "reject"
	if reset(loginText) != errStore {
		t.Error("not logged")
	}
	for _, step := range []string{"redeem", "guess", "check", "hash", "apply"} {
		if d.failAt = step; reset(nextText) != errStore || pass.Device != (ports.Secret{}) {
			t.Error("reset although it failed at", step)
		}
	}
	s.Letters = nil
	if _, err = s.ForgotPassword(t.Context(), who, mailbox, ports.Secret{}); err != ErrUnavailable {
		t.Error("no mail server", err)
	}
}

func TestEnrolment(t *testing.T) {
	d := &desk{known: evidence()}
	s := serviceFor(d, new([]time.Duration))
	e, err := s.EnrollTotp(t.Context(), who, person(), text(loginText), rightCode())
	if err != nil || e.ID != d.factor.ID || e.Secret != d.factor.Seed || e.URI != d.factor.uri("Sample", mailbox) || !e.ExpiresAt.Equal(moment) || d.challenge.Step != 100 {
		t.Fatal(err)
	}
	if _, err = s.EnrollTotp(t.Context(), who, person(), text(loginText), ports.Secret{}); err != ErrCodeMissing {
		t.Error("replaced without the old one", err)
	}
	d.failAt = "enroll"
	if e, err = s.EnrollTotp(t.Context(), who, person(), text(loginText), rightCode()); err != errStore || e.Secret != (ports.Secret{}) {
		t.Error("a seed that was not stored", err)
	}
	if _, err = s.EnrollTotp(t.Context(), who, Session{UID: "U1"}, text(loginText), rightCode()); err != ErrUnverified {
		t.Error("an authenticator for the address of somebody else", err)
	}

	next := newFactor()
	for name, c := range map[string]struct {
		id     string
		know   func(*Challenge)
		failAt string
		want   error
		calls  string
	}{
		"bound":         {id: next.ID, calls: "examine pardon apply"},
		"locked":        {id: next.ID, failAt: "examine", want: errStore, calls: "examine"},
		"another one":   {id: "F9", want: ErrConflict, calls: "examine pardon"},
		"run out":       {id: next.ID, know: func(c *Challenge) { c.Pending = Factor{} }, want: ErrConflict, calls: "examine pardon"},
		"none at all":   {know: func(c *Challenge) { c.Pending = Factor{} }, want: ErrConflict, calls: "examine pardon"},
		"wrong code":    {id: next.ID, know: func(c *Challenge) { c.At = c.At.Add(time.Minute) }, want: ErrCode, calls: "examine reject"},
		"not logged":    {id: next.ID, know: func(c *Challenge) { c.At = c.At.Add(time.Minute) }, failAt: "reject", want: errStore, calls: "examine reject"},
		"changed since": {id: next.ID, know: func(c *Challenge) { c.Identity = 4 }, want: ErrUnauthenticated, calls: "examine pardon"},
		"disabled":      {id: next.ID, know: func(c *Challenge) { c.Disabled = true }, want: ErrUnauthenticated, calls: "examine pardon"},
		"not pardoned":  {id: next.ID, failAt: "pardon", want: errStore, calls: "examine pardon"},
		"not applied":   {id: next.ID, failAt: "apply", want: errStore, calls: "examine pardon apply"},
	} {
		d.calls, d.reason, d.failAt, d.known = nil, "", c.failAt, evidence()
		if d.known.Pending = next; c.know != nil {
			c.know(&d.known)
		}
		pass, err := s.ConfirmTotp(t.Context(), who, person(), c.id, text(next.code(100)))
		if err != c.want || strings.Join(d.calls, " ") != c.calls || (d.reason == "BAD_CODE") != strings.Contains(c.calls, "reject") || (pass.Ticket.Cookie() == "") != (err != nil) {
			t.Error(name, err, d.calls)
		}
		if g := d.change; name == "bound" && (g.Factor != next.ID || g.Step != 100 || g.Kind != "TOTP_BIND" || g.Cooldown != "TOTP_CHANGED" || g.Next.Digest == nil || d.challenge.Step != 0) {
			t.Error("wrong change")
		}
	}
}

func TestAddress(t *testing.T) {
	d, waits := &desk{known: evidence()}, []time.Duration{}
	s := serviceFor(d, &waits)
	in := EmailRequest{Password: text(loginText), Email: text("next@example.test"), Code: rightCode()}
	change, err := s.ChangeEmail(t.Context(), who, person(), in)
	p := d.proposal
	if err != nil || change.ID != p.ID || len(p.ID) < 16 || p.Email != in.Email || d.challenge.Step != 100 || len(waits) != 1 || p.Leave.Purpose != "CHANGE_EMAIL" || p.Enter.Purpose != "CHANGE_EMAIL" ||
		p.Leave.Letter.To != mailbox || p.Leave.Letter.Template != "mail.changeEmailOld" || p.Enter.Letter.To != in.Email || p.Enter.Letter.Template != "mail.changeEmailNew" || p.Notice(in.Email, "en-US").Purpose != "" {
		t.Fatal("wrong proposal", err)
	}
	in.Password = text("wrong")
	if _, err = s.ChangeEmail(t.Context(), who, person(), in); err != ErrCredentials || d.kind != "EMAIL_CHANGE" {
		t.Error("wrong password", err)
	}
	in.Email = text("Person@EXAMPLE.test")
	if _, err = s.ChangeEmail(t.Context(), who, person(), in); err != ErrInvalid {
		t.Error("the same address", err)
	}
	d.calls = nil
	if change, err = s.ReadEmailChange(t.Context(), person()); err != nil || change.ID != "U1" {
		t.Error("read", err)
	}
	if change, err = s.CancelEmailChange(t.Context(), who, person()); err != nil || change.ID != "U1" || !slices.Equal(d.calls, []string{"read change", "cancel"}) {
		t.Error("cancelled", err)
	}
	for status, failAt := range map[string]string{"PENDING": "", "COMPLETED": "", "": "confirm"} {
		d.status, d.failAt = status, failAt
		change, pass, err := s.ConfirmEmailChange(t.Context(), who, person(), text("the link"))
		if (err != nil) != (failAt != "") || change.Status != status || !slices.Equal(d.token, tokenDigest("the link")) || (pass.Device != (ports.Secret{})) != (status == "COMPLETED") || status == "COMPLETED" && !slices.Equal(d.device, deviceDigest(pass.Device)) {
			t.Error("confirmed", status, err)
		}
	}
	s.Letters = nil
	if _, err = s.ChangeEmail(t.Context(), who, person(), in); err != ErrUnavailable {
		t.Error("no mail server", err)
	}
}

func TestRecovery(t *testing.T) {
	lost := RecoveryRequest{Kind: LostTotp, Attachment: "A1", Password: text(loginText), Token: text("the link")}
	forgot := RecoveryRequest{Kind: LostFundPassword, Fund: text(nextText), Password: text(loginText), Token: text("the link")}
	rescue := person()
	rescue.Scope = ScopeRecovery
	bare := person()
	bare.TwoFactor, bare.FundPassword = false, false
	with := func(r RecoveryRequest, change func(*RecoveryRequest)) RecoveryRequest { change(&r); return r }
	for name, c := range map[string]struct {
		who    Session
		in     RecoveryRequest
		failAt string
		want   error
		calls  string
	}{
		"lost authenticator":                  {who: rescue, in: lost, calls: "examine check pardon recover"},
		"lost authenticator, still signed in": {who: person(), in: lost, calls: "examine check pardon recover"},
		"forgot":                              {who: person(), in: forgot, calls: "redeem examine check pardon guess hash check check recover"},
		"forgot, no such link":                {who: person(), in: forgot, failAt: "redeem", want: errStore, calls: "redeem"},
		"forgot, no look left":                {who: person(), in: forgot, failAt: "guess", want: errStore, calls: "redeem examine check pardon guess"},
		"forgot, recovery session":            {who: rescue, in: forgot, want: ErrForbidden},
		"no authenticator":                    {who: bare, in: lost, want: ErrConflict},
		"no fund password":                    {who: bare, in: forgot, want: ErrConflict},
		"no document":                         {who: rescue, in: with(lost, func(r *RecoveryRequest) { r.Attachment = "" }), want: ErrInvalid},
		"a password with it":                  {who: rescue, in: with(lost, func(r *RecoveryRequest) { r.Fund = text(nextText) }), want: ErrInvalid},
		"no new password":                     {who: person(), in: with(forgot, func(r *RecoveryRequest) { r.Fund = ports.Secret{} }), want: ErrInvalid},
		"a document with it":                  {who: person(), in: with(forgot, func(r *RecoveryRequest) { r.Attachment = "A1" }), want: ErrInvalid},
		"weak":                                {who: person(), in: with(forgot, func(r *RecoveryRequest) { r.Fund = text("1234567") }), want: ErrWeak},
		"wrong password":                      {who: rescue, in: with(lost, func(r *RecoveryRequest) { r.Password = text("wrong") }), want: ErrCredentials, calls: "examine check reject"},
		"login password":                      {who: person(), in: with(forgot, func(r *RecoveryRequest) { r.Fund = text(loginText) }), want: ErrReused, calls: "redeem examine check pardon guess hash check check reject"},
		"the same fund password":              {who: person(), in: with(forgot, func(r *RecoveryRequest) { r.Fund = text(fundText) }), want: ErrReused, calls: "redeem examine check pardon guess hash check reject"},
		"not stored":                          {who: rescue, in: lost, failAt: "recover", want: errStore, calls: "examine check pardon recover"},
	} {
		d := &desk{known: evidence(), failAt: c.failAt}
		_, err := serviceFor(d, new([]time.Duration)).StartRecovery(t.Context(), who, c.who, c.in)
		if err != c.want || strings.Join(d.calls, " ") != c.calls {
			t.Error(name, err, d.calls)
		}
		if r := d.request; err == nil && (r.Kind != c.in.Kind || r.Attachment != c.in.Attachment || (r.Fund != nil) != (c.in.Kind == LostFundPassword) || !slices.Equal(r.Token, tokenDigest("the link")) || len(r.ID) < 16 || d.challenge.Step != 0) {
			t.Error(name, "wrong request")
		}
	}
	// Whoever has no good link of this customer learns nothing about the password.
	for name, c := range map[string]struct {
		found  Challenge
		answer error
		failAt string
		want   error
	}{
		"no link":            {answer: ErrToken, want: ErrToken},
		"of somebody else":   {found: Challenge{UID: "U2", Identity: 3}, want: ErrToken},
		"of another session": {found: Challenge{UID: "U1", Identity: 4}, want: ErrToken},
		"not logged":         {found: Challenge{UID: "U2"}, failAt: "reject", want: errStore},
	} {
		d := &desk{known: evidence(), redeemed: &c.found, refused: c.answer, failAt: c.failAt}
		in := with(forgot, func(r *RecoveryRequest) { r.Fund = text(fundText) })
		if _, err := serviceFor(d, new([]time.Duration)).StartRecovery(t.Context(), who, person(), in); err != c.want || !slices.Equal(d.calls, []string{"redeem", "reject"}) || d.kind != "RECOVERY_REQUEST" || d.reason != "TOKEN_INVALID" {
			t.Error(name, err, d.calls)
		}
	}
	d := &desk{}
	s := serviceFor(d, new([]time.Duration))
	if again, err := s.SendRecoveryMail(t.Context(), who, rescue); err != nil || !again.Equal(moment) || d.link.Purpose != "RECOVERY" || d.link.Letter.To != mailbox {
		t.Error("mail", err)
	}
	if r, err := s.ReadRecovery(t.Context(), rescue); err != nil || r.ID != "U1" {
		t.Error("read", err)
	}
	for name, c := range map[string]struct {
		in   Review
		want error
	}{"approve": {Review{ID: "R1", By: " Staff-07 ", Approve: true, Reason: " seen "}, nil}, "no reason to approve": {Review{ID: "R1", By: "a", Approve: true}, ErrInvalid}, "refuse": {Review{ID: "R1", By: "a", Reason: "blurred"}, nil}, "no reason": {Review{ID: "R1", By: "a", Reason: " "}, ErrInvalid},
		"nobody": {Review{ID: "R1", Approve: true, Reason: "seen"}, ErrInvalid}, "the system": {Review{ID: "R1", By: "system:expired", Approve: true, Reason: "seen"}, ErrInvalid}, "a name": {Review{ID: "R1", By: "Ann Other", Approve: true, Reason: "seen"}, ErrInvalid},
		"wide letters": {Review{ID: "R1", By: "a", Reason: strings.Repeat("证", 500)}, nil}, "a novel": {Review{ID: "R1", By: "a", Reason: strings.Repeat("a", 501)}, ErrInvalid}} {
		if _, err := s.ReviewRecovery(t.Context(), who, c.in); err != c.want || name == "approve" && (d.reviewed.By != "staff-07" || d.reviewed.Reason != "seen") {
			t.Error(name, err, d.reviewed)
		}
	}
	s.Letters = nil
	if _, err := s.SendRecoveryMail(t.Context(), who, rescue); err != ErrUnavailable {
		t.Error("no mail server", err)
	}
}

func TestLocale(t *testing.T) {
	// Nothing comes after the write, so nothing can fail once it is stored.
	d, want := &desk{failAt: "read", fault: ErrUnavailable}, person()
	want.Locale = "en-US"
	s := serviceFor(d, new([]time.Duration))
	if out, err := s.SetLocale(t.Context(), person(), "en-US"); err != nil || out != want || !slices.Equal(d.calls, []string{"locale U1 en-US"}) {
		t.Error(err, d.calls)
	}
	d.failAt, d.fault = "locale U1 en-US", nil
	if _, err := s.SetLocale(t.Context(), person(), "en-US"); err != errStore {
		t.Error(err)
	}
}

func TestMoney(t *testing.T) {
	for name, c := range map[string]struct {
		change          func(*Session)
		convert, payout error
	}{
		"ready":            {func(*Session) {}, nil, nil},
		"recovery session": {func(s *Session) { s.Scope = ScopeRecovery }, ErrForbidden, ErrForbidden},
		"no address":       {func(s *Session) { s.Verified = false }, ErrUnverified, ErrUnverified},
		"no fund password": {func(s *Session) { s.FundPassword = false }, nil, ErrNoFundPassword},
		"no authenticator": {func(s *Session) { s.TwoFactor = false }, nil, ErrNoFactor},
		"cooldown":         {func(s *Session) { s.CooldownUntil = moment }, nil, Cooling(moment)},
	} {
		s := person()
		c.change(&s)
		if s.MayMoveFunds(false) != c.convert || s.MayMoveFunds(true) != c.payout {
			t.Error(name, s.MayMoveFunds(false), s.MayMoveFunds(true))
		}
	}
}

// A look without an answer is no look. Once the hasher has compared the fund
// password the look stays, or a busy hasher would let somebody guess for free.
func TestBusyHasher(t *testing.T) {
	for name, c := range map[string]struct {
		before int // Comparisons that somebody else has a look or an attempt for.
		looks  int // Those that come first.
		at     Look
		ask    func(Service) error
	}{
		"reset": {0, 0, ByLink, func(s Service) error {
			_, err := s.ResetPassword(t.Context(), who, text("the link"), text(nextText))
			return err
		}},
		"change": {1, 1, AtChange, func(s Service) error {
			_, err := s.ChangePassword(t.Context(), who, person(), PasswordChange{Current: text(loginText), Next: text(nextText), Code: rightCode()})
			return err
		}},
		"recovery": {1, 0, ByLink, func(s Service) error {
			_, err := s.StartRecovery(t.Context(), who, person(), RecoveryRequest{Kind: LostFundPassword, Fund: text(nextText), Password: text(loginText), Token: text("the link")})
			return err
		}},
	} {
		for compared, step := range []string{"check", "check", "hash"} {
			d := &desk{known: evidence(), failAt: step, passes: c.before + compared}
			if step == "hash" {
				d.passes = 0
			}
			err := c.ask(serviceFor(d, new([]time.Duration)))
			// Neither the new hash nor a comparison without an answer tells anything.
			back := slices.Contains(d.spared, c.at)
			if err != errStore || !slices.Contains(d.looks, c.at) || back != (compared != 1) || back && !d.left {
				t.Error(name, compared, err, d.looks, d.spared)
			}
		}
		// Whoever has no look left keeps the hasher from nobody.
		d := &desk{known: evidence(), failAt: "guess", passes: c.looks}
		if err := c.ask(serviceFor(d, new([]time.Duration))); err != errStore || d.looks[len(d.looks)-1] != c.at || d.calls[len(d.calls)-1] != "guess" || slices.Contains(d.calls, "hash") {
			t.Error(name, "work without a look", err, d.calls)
		}
	}
	d := &desk{known: evidence()}
	if _, err := serviceFor(d, new([]time.Duration)).SetFundPassword(t.Context(), who, person(), FundPasswordChange{Login: text(loginText), Current: text(fundText), Next: text(nextText), Code: rightCode()}); err != nil ||
		!slices.Equal(d.next, []Look{AtFund, AtCode}) || !slices.Equal(d.then[0], []Look{AtCode}) || len(d.then[1]) != 0 {
		t.Error("the rest is not named", err, d.next, d.then)
	}
}
