package walletauth

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

var (
	errStore = errors.New("store")
	moment   = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	who      = Origin{Address: "192.0.2.1", RequestID: "R1"}
	mailbox  = ports.NewSecret("person@example.test")
	secret   = ports.NewSecret("correct horse battery")
)

// desk plays the store and the hasher, records the calls and fails at one.
type desk struct {
	calls     []string
	failAt    string
	challenge Challenge
	proved    bool
	user      NewUser
	entries   []Entry
	link      Link
	token     []byte
	reason    string
	device    []byte
	left      bool // Giving back could still run after the request was gone.
}

func (d *desk) step(name string) error {
	d.calls = append(d.calls, name)
	if name == d.failAt {
		return errStore
	}
	return nil
}
func (d *desk) Admit(context.Context, Origin, ports.Secret) error { return d.step("admit") }
func (d *desk) Dismiss(ctx context.Context, _ Origin, _ ports.Secret) error {
	d.left = ctx.Err() == nil
	return d.step("dismiss")
}
func (d *desk) Register(_ context.Context, _ Origin, u NewUser) (time.Time, error) {
	d.user = u
	if err := d.step("register"); err != nil {
		return time.Time{}, err
	}
	return moment.Add(time.Minute), nil
}
func (d *desk) Challenge(_ context.Context, _ Origin, _ ports.Secret, device []byte) (Challenge, error) {
	d.device = device
	return d.challenge, d.step("challenge")
}
func (d *desk) Waive(ctx context.Context, _ Origin, _ ports.Secret, _ Challenge) error {
	d.left = ctx.Err() == nil
	return d.step("waive")
}
func (d *desk) Reject(_ context.Context, _ Origin, _ ports.Secret, _, reason string) error {
	d.reason = reason
	return d.step("reject")
}
func (d *desk) Open(_ context.Context, _ Origin, _ ports.Secret, _ Challenge, e Entry) (Session, error) {
	d.entries = append(d.entries, e)
	return Session{UID: "U1", Scope: e.Scope}, d.step("open")
}
func (d *desk) Read(_ context.Context, e Entry) (Session, error) {
	d.entries = append(d.entries, e)
	return Session{UID: "U1"}, d.step("read")
}
func (d *desk) Renew(_ context.Context, _ Origin, old, next Entry) (Session, error) {
	d.entries = append(d.entries, old, next)
	return Session{UID: "U1"}, d.step("renew")
}
func (d *desk) Close(_ context.Context, _ Origin, e Entry) error {
	d.entries = append(d.entries, e)
	return d.step("close")
}
func (d *desk) Verify(_ context.Context, _ Origin, who Session, token []byte) error {
	d.token, d.user.UID = token, who.UID
	return d.step("verify")
}
func (d *desk) Invite(_ context.Context, _ Origin, _ Session, l Link) (time.Time, error) {
	d.link = l
	return moment, d.step("invite")
}
func (d *desk) Hash(context.Context, ports.Secret) (Credential, error) {
	return Credential{MemoryKiB: 1}, d.step("hash")
}

type checker struct{ *desk }

func (c checker) Verify(context.Context, ports.Secret, Credential) (bool, error) {
	return c.proved, c.step("check")
}
func (c checker) Hash(ctx context.Context, p ports.Secret) (Credential, error) {
	return c.desk.Hash(ctx, p)
}

func serviceFor(d *desk, waits *[]time.Duration) Service {
	return Service{Store: d, Hasher: checker{d}, Letters: sample(), Rules: Standard(), Step: time.Second,
		Wait: func(_ context.Context, w time.Duration) { *waits = append(*waits, w) }, Now: func() time.Time { return moment }}
}

func sample() *Letters {
	return &Letters{Origin: "https://wallet.example.test", Brand: "Sample", Support: "help@example.test",
		Text: func(locale, key string) string {
			return locale + " " + key + " {brand} {minutes} {link}. {supportEmail}"
		}}
}

func TestRegister(t *testing.T) {
	in := Registration{Email: mailbox, Password: secret, Locale: "en-US"}
	d, waits := &desk{}, []time.Duration{}
	s := serviceFor(d, &waits)
	again, err := s.Register(t.Context(), who, in)
	if err != nil || !again.Equal(moment.Add(time.Minute)) || !slices.Equal(d.calls, []string{"admit", "hash", "register"}) || !slices.Equal(waits, []time.Duration{time.Second}) {
		t.Fatal(again, err, d.calls, waits)
	}
	if len(d.user.UID) != 16 || d.user.Locale != "en-US" || d.user.Email != mailbox || d.user.Credential.MemoryKiB != 1 || d.user.Link.Letter.To != mailbox {
		t.Fatal("wrong user")
	}
	gone, leave := context.WithCancel(t.Context())
	leave()
	for step, calls := range map[string]string{"admit": "admit", "hash": "admit hash dismiss", "register": "admit hash register"} {
		d, waits = &desk{failAt: step}, nil
		if _, err = serviceFor(d, &waits).Register(gone, who, in); err != errStore || strings.Join(d.calls, " ") != calls || len(waits) != 1 || d.left != (step == "hash") {
			t.Error(step, err, d.calls, waits)
		}
	}
	for _, weak := range []string{"1234567", "       1234567 ", "Person@Example.test"} {
		d, waits = &desk{}, nil
		in.Password = ports.NewSecret(weak)
		if _, err = serviceFor(d, &waits).Register(t.Context(), who, in); err != ErrWeak || len(d.calls) != 0 {
			t.Error("weak password", err, d.calls)
		}
	}
	in.Password = ports.NewSecret("密码密码密码密码")
	s = serviceFor(d, &waits)
	if _, err = s.Register(t.Context(), who, in); err != nil {
		t.Error("eight characters refused", err)
	}
	s.Letters, d.calls = nil, nil
	if _, err = s.Register(t.Context(), who, in); err != ErrUnavailable || len(d.calls) != 0 {
		t.Error("registered without a mail server", err)
	}
}

func TestSignIn(t *testing.T) {
	known := Challenge{UID: "U1", Login: 1, Identity: 1}
	for name, c := range map[string]struct {
		challenge Challenge
		proved    bool
		recovery  bool
		failAt    string
		want      error
		reason    string
		scope     string
	}{
		"right":              {challenge: known, proved: true, scope: "FULL"},
		"recovery":           {challenge: Challenge{UID: "U1", TwoFactor: true}, proved: true, recovery: true, scope: "RECOVERY"},
		"second factor":      {challenge: Challenge{UID: "U1", TwoFactor: true}, proved: true, want: ErrUnavailable},
		"unknown":            {proved: true, want: ErrCredentials, reason: "NO_USER"},
		"wrong password":     {challenge: known, want: ErrCredentials, reason: "BAD_PASSWORD"},
		"wrong for recovery": {challenge: known, recovery: true, want: ErrCredentials, reason: "BAD_PASSWORD"},
		"disabled":           {challenge: Challenge{UID: "U1", Disabled: true}, proved: true, want: ErrCredentials, reason: "DISABLED"},
		"challenge fails":    {failAt: "challenge", want: errStore},
		"check fails":        {challenge: known, failAt: "check", want: errStore},
		"reject fails":       {failAt: "reject", want: errStore, reason: "NO_USER"},
		"open fails":         {challenge: known, proved: true, failAt: "open", want: errStore, scope: "FULL"},
	} {
		d, waits := &desk{challenge: c.challenge, proved: c.proved, failAt: c.failAt}, []time.Duration{}
		pass, err := serviceFor(d, &waits).SignIn(t.Context(), who, SignIn{Email: mailbox, Password: secret, Recovery: c.recovery})
		ticket := pass.Ticket
		if err != c.want || d.reason != c.reason || len(waits) != 1 || (ticket.Cookie() != "") != (err == nil) || (pass.Session.UID != "") != (err == nil) {
			t.Error(name, err, d.reason, waits)
		}
		if c.scope != "" && (len(d.entries) != 1 || d.entries[0].Scope != c.scope) || c.scope == "" && len(d.entries) != 0 {
			t.Error(name, "opened", len(d.entries))
		}
		if err == nil && (!slices.Equal(d.entries[0].Digest, ticket.Digest()) || slices.Equal(d.entries[0].CSRF, d.entries[0].Digest) || len(d.entries[0].CSRF) != 32) {
			t.Error(name, "wrong digests")
		}
		// Only a hash that never ran gives its attempt back.
		if slices.Contains(d.calls, "waive") != (c.failAt == "check") {
			t.Error(name, "gave back", d.calls)
		}
		// An unknown address costs the same work.
		if c.failAt != "challenge" && !slices.Contains(d.calls, "check") {
			t.Error(name, "no password check")
		}
	}
}

// A browser gets its own secret once. A recovery proves too little for that.
func TestDevices(t *testing.T) {
	in := SignIn{Email: mailbox, Password: secret}
	d := &desk{challenge: Challenge{UID: "U1"}, proved: true}
	first, err := serviceFor(d, new([]time.Duration)).SignIn(t.Context(), who, in)
	if err != nil || d.device != nil || len(first.Device.Reveal()) != 43 || first.Keep != 90*24*time.Hour || !slices.Equal(d.entries[0].Device, deviceDigest(first.Device)) || len(d.entries[0].Device) != 32 {
		t.Fatal("no device", err)
	}
	if strings.Contains(fmt.Sprintf("%v %+v", first, first), first.Device.Reveal()) || slices.Equal(tokenDigest(first.Device.Reveal()), deviceDigest(first.Device)) {
		t.Error("the device shows itself or passes for a link")
	}
	in.Device = first.Device
	d.challenge.Device = deviceDigest(in.Device)
	again, err := serviceFor(d, new([]time.Duration)).SignIn(t.Context(), who, in)
	if err != nil || !slices.Equal(d.device, deviceDigest(in.Device)) || again.Device != (ports.Secret{}) || again.Keep != 0 || d.entries[1].Device != nil {
		t.Error("a known browser got another device", err)
	}
	in.Recovery, d.challenge.Device = true, nil
	if rescue, err := serviceFor(d, new([]time.Duration)).SignIn(t.Context(), who, in); err != nil || rescue.Device != (ports.Secret{}) || d.entries[2].Device != nil {
		t.Error("a recovery made a browser known", err)
	}
}

func TestSteps(t *testing.T) {
	var waits []time.Duration
	s := serviceFor(&desk{}, &waits)
	for _, spent := range []time.Duration{0, 300 * time.Millisecond, time.Second, 1001 * time.Millisecond, 2500 * time.Millisecond} {
		s.even(t.Context(), moment.Add(-spent))
	}
	if !slices.Equal(waits, []time.Duration{time.Second, 700 * time.Millisecond, time.Second, 999 * time.Millisecond, 500 * time.Millisecond}) {
		t.Fatal(waits)
	}
	Pause(t.Context(), time.Nanosecond)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	Pause(ctx, time.Hour)
}

func TestSessions(t *testing.T) {
	ticket := authn.Issue()
	d := &desk{}
	s := serviceFor(d, new([]time.Duration))
	if out, err := s.Read(t.Context(), ticket); err != nil || out.UID != "U1" {
		t.Fatal(err)
	}
	next, _, err := s.Renew(t.Context(), who, ticket)
	if err != nil || next.Cookie() == ticket.Cookie() || s.SignOut(t.Context(), who, ticket) != nil {
		t.Fatal(err)
	}
	for i, want := range [][]byte{ticket.Digest(), ticket.Digest(), next.Digest(), ticket.Digest()} {
		if !slices.Equal(d.entries[i].Digest, want) {
			t.Error("wrong session", i)
		}
	}
	d.failAt = "renew"
	if next, _, err = s.Renew(t.Context(), who, ticket); err != errStore || next.Cookie() != "" {
		t.Error("kept a session that was not stored", err)
	}
	if s.VerifyEmail(t.Context(), who, Session{UID: "U1"}, ports.NewSecret("token")) != nil || d.user.UID != "U1" || !slices.Equal(d.token, tokenDigest("token")) || slices.Equal(d.token, tokenDigest("other")) {
		t.Error("wrong token")
	}
}

func TestSendVerification(t *testing.T) {
	d := &desk{}
	s := serviceFor(d, new([]time.Duration))
	person := Session{UID: "U1", Email: mailbox, Locale: "zh-CN"}
	if again, err := s.SendVerification(t.Context(), who, person); err != nil || !again.Equal(moment) || d.link.Letter.To != mailbox {
		t.Fatal(err)
	}
	person.Verified = true
	if _, err := s.SendVerification(t.Context(), who, person); err != ErrConflict {
		t.Error("a second verification", err)
	}
	s.Letters = nil
	if _, err := s.SendVerification(t.Context(), who, Session{}); err != ErrUnavailable || len(d.calls) != 1 {
		t.Error("no mail server", err)
	}
}

func TestLetters(t *testing.T) {
	link := sample().link(mailbox, "zh-CN", VerifyEmail, 30*time.Minute)
	l := link.Letter
	head, rest, ok := strings.Cut(l.Body.Reveal(), "https://wallet.example.test/app#/verify-email?token=")
	token, tail, _ := strings.Cut(rest, " ")
	if !ok || head != "zh-CN mail.verifyEmail.body Sample 30 \n" || tail != ". help@example.test" || !slices.Equal(tokenDigest(token), link.Digest) || len(token) != 43 {
		t.Fatal("wrong letter")
	}
	if l.To != mailbox || l.Template != "mail.verifyEmail" || !strings.HasPrefix(l.Subject, "zh-CN mail.verifyEmail.subject Sample") || sample().link(mailbox, "zh-CN", VerifyEmail, time.Minute).Letter.Body == l.Body {
		t.Fatal("wrong subject or a repeated token")
	}
	if text := fmt.Sprintf("%v %+v %#v", link, l, Registration{Email: mailbox}); strings.Contains(text, "example") || strings.Contains(text, token) {
		t.Fatal("a letter shows its content")
	}
	for name, change := range map[string]func(*Letters){
		"text": func(l *Letters) { l.Text = nil }, "origin": func(l *Letters) { l.Origin = "http://wallet.example.test" },
		"brand": func(l *Letters) { l.Brand = "" }, "support": func(l *Letters) { l.Support = "nobody" },
	} {
		bad := sample()
		if change(bad); bad.Valid() || !sample().Valid() {
			t.Error("accepted letters without", name)
		}
	}
}

func TestRules(t *testing.T) {
	if !Standard().Valid() {
		t.Fatal("standard rules refused")
	}
	for name, change := range map[string]func(*Rules){
		"pair": func(r *Rules) { r.Pair = Tiers{} }, "email": func(r *Rules) { r.Email = 40 }, "peer": func(r *Rules) { r.Peer.Own = 0 },
		"near below own": func(r *Rules) { r.Peer.Near = 29 }, "wide below near": func(r *Rules) { r.Peer.Wide = 59 },
		"window": func(r *Rules) { r.Window = 0 }, "device": func(r *Rules) { r.Device = 0 }, "long device": func(r *Rules) { r.Device = 181 * 24 * time.Hour }, "resend": func(r *Rules) { r.Resend = 0 },
		"link": func(r *Rules) { r.Link = 0 }, "full": func(r *Rules) { r.Full = 0 }, "idle": func(r *Rules) { r.Idle = 0 }, "rescue": func(r *Rules) { r.Rescue = 0 },
		"long link": func(r *Rules) { r.Link = 25 * time.Hour }, "long session": func(r *Rules) { r.Full = 31 * 24 * time.Hour }, "long rescue": func(r *Rules) { r.Rescue = 31 * 24 * time.Hour },
	} {
		r := Standard()
		if change(&r); r.Valid() {
			t.Error("accepted", name)
		}
	}
	if (Refusal{Code: "RATE_LIMITED"}).Error() != "wallet request refused: RATE_LIMITED" || Limited(moment).RetryAt != moment || Locked(moment).Code != "ACCOUNT_LOCKED" {
		t.Error("wrong refusal")
	}
}
