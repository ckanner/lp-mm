package walletauth

import (
	"cmp"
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
	passes    int // So many calls of failAt succeed first.
	challenge Challenge
	proved    bool
	user      NewUser
	entries   []Entry
	link      Link
	token     []byte
	reason    string
	device    []byte
	known     Challenge // What Examine and Redeem find.
	kind      string
	change    Change
	factor    Factor
	proposal  Proposal
	status    string // Of the change of the address.
	request   Request
	left      bool // Giving back could still run after the request was gone.
	looks     []Look
	spared    []Look
	next      []Look // What Examine and each Guess were told of the rest.
	then      [][]Look
	redeemed  *Challenge // What Redeem finds instead, and says.
	refused   error
	fault     error // What failAt fails with, instead of errStore.
}

func (d *desk) step(name string) error {
	d.calls = append(d.calls, name)
	if name == d.failAt {
		if d.passes--; d.passes < 0 {
			return cmp.Or(d.fault, errStore)
		}
	}
	return nil
}

// brief tells whether something may still be given back, and only while the site waits.
func brief(ctx context.Context) bool {
	end, limited := ctx.Deadline()
	return ctx.Err() == nil && limited && time.Until(end) <= time.Second
}
func (d *desk) Admit(context.Context, Origin, ports.Secret) error { return d.step("admit") }
func (d *desk) Dismiss(ctx context.Context, _ Origin, _ ports.Secret) error {
	d.left = brief(ctx)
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
	d.left = brief(ctx)
	return d.step("waive")
}
func (d *desk) Reject(_ context.Context, _ Origin, _ ports.Secret, _, kind, reason string) error {
	d.kind, d.reason = kind, reason
	return d.step("reject")
}
func (d *desk) Open(_ context.Context, _ Origin, _ ports.Secret, c Challenge, e Entry) (Session, error) {
	d.known.Step = c.Step
	d.entries = append(d.entries, e)
	return Session{UID: "U1", Scope: e.Scope}, d.step("open")
}
func (d *desk) Read(_ context.Context, e Entry, quiet bool) (Session, error) {
	d.entries = append(d.entries, e)
	return Session{UID: "U1", Verified: quiet}, d.step("read")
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

// Verify takes the text of a hash for its password, if there is one.
func (c checker) Verify(_ context.Context, p ports.Secret, in Credential) (bool, error) {
	if in.Hash != nil {
		return p.Reveal() == string(in.Hash), c.step("check")
	}
	return c.proved, c.step("check")
}
func (c checker) Hash(ctx context.Context, p ports.Secret) (Credential, error) {
	return c.desk.Hash(ctx, p)
}

func serviceFor(d *desk, waits *[]time.Duration) Service {
	return Service{Store: d, Hasher: checker{d}, Letters: sample(), Brand: "Sample", Rules: Standard(), Step: time.Second,
		Wait: func(_ context.Context, w time.Duration) { *waits = append(*waits, w) }, Now: func() time.Time { return moment }}
}

func sample() *Letters {
	return &Letters{Origin: "https://wallet.example.test", Brand: "Sample", Support: "help@example.test",
		Pages: map[string]string{"VERIFY_EMAIL": "/verify-email", "RESET_PASSWORD": "/reset-password", "CHANGE_EMAIL": "/change-email", "RECOVERY": "/recovery", "VERIFY_BENEFICIARY": "/recipients"},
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
	if len(d.user.UID) != 16 || d.user.Locale != "en-US" || d.user.Email != mailbox || d.user.Credential.MemoryKiB != 1 || d.user.Link.Letter.To != mailbox || d.user.Notice(mailbox, "zh-CN").Letter.Template != "mail.accountExists" {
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
		"recovery":           {challenge: Challenge{UID: "U1", Factor: bound}, proved: true, recovery: true, scope: "RECOVERY"},
		"no code":            {challenge: Challenge{UID: "U1", Factor: bound}, proved: true, want: ErrCodeMissing},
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
		if slices.Contains(d.calls, "waive") != (c.failAt == "check" || c.want == ErrCodeMissing) {
			t.Error(name, "gave back", d.calls)
		}
		// An unknown address costs the same work.
		if c.failAt != "challenge" && !slices.Contains(d.calls, "check") {
			t.Error(name, "no password check")
		}
	}
}

// The right password never locks the account. When nothing of the last step is stored,
// its attempt goes back once, also after the request is gone. Any other answer of that
// step may have given it back already, and a second time would be a guess for free.
func TestUnstoredSignIn(t *testing.T) {
	gone, leave := context.WithCancel(t.Context())
	leave()
	for _, c := range []struct {
		fault error
		calls string
	}{{ErrUnavailable, "challenge check open waive"}, {ErrUnknown, "challenge check open"}, {ErrCredentials, "challenge check open"}, {ErrCode, "challenge check open"}} {
		d := &desk{challenge: Challenge{UID: "U1"}, proved: true, failAt: "open", fault: c.fault}
		pass, err := serviceFor(d, new([]time.Duration)).SignIn(gone, who, SignIn{Email: mailbox, Password: secret})
		if err != c.fault || strings.Join(d.calls, " ") != c.calls || d.left != (c.fault == ErrUnavailable) || pass.Session.UID != "" {
			t.Error(c.fault, err, d.calls, d.left)
		}
	}
	// Whoever does not know the password gets nothing back, whatever fails.
	for _, step := range []string{"reject", "open"} {
		d := &desk{challenge: Challenge{UID: "U1"}, failAt: step, fault: ErrUnavailable}
		if _, err := serviceFor(d, new([]time.Duration)).SignIn(t.Context(), who, SignIn{Email: mailbox, Password: secret}); err == nil || slices.Contains(d.calls, "waive") {
			t.Error("a free guess", step, err, d.calls)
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
	// Every sign-in starts the full time again, with another secret.
	if err != nil || !slices.Equal(d.device, deviceDigest(in.Device)) || again.Device == first.Device || again.Keep != first.Keep || !slices.Equal(d.entries[1].Device, deviceDigest(again.Device)) {
		t.Error("a known browser runs out although its customer comes back", err)
	}
	in.Recovery, d.challenge.Device = true, nil
	if rescue, err := serviceFor(d, new([]time.Duration)).SignIn(t.Context(), who, in); err != nil || rescue.Device != (ports.Secret{}) || d.entries[2].Device != nil {
		t.Error("a recovery made a browser known", err)
	}
}

// The desk keeps the clock of the database, and the code belongs to that clock.
func TestSecondFactor(t *testing.T) {
	at := bound.code(100)
	for name, c := range map[string]struct {
		code   string
		at     int64
		failAt string
		want   error
		calls  string
	}{
		"right":         {at, 100, "", nil, "challenge check examine guess pardon spare open"},
		"early":         {at, 99, "", nil, "challenge check examine guess pardon spare open"},
		"late":          {at, 101, "", nil, "challenge check examine guess pardon spare open"},
		"too late":      {at, 102, "", ErrCode, "challenge check examine guess reject"},
		"too early":     {at, 98, "", ErrCode, "challenge check examine guess reject"},
		"locked":        {at, 100, "examine", errStore, "challenge check examine waive"},
		"not pardoned":  {at, 100, "pardon", errStore, "challenge check examine guess pardon waive"},
		"no look left":  {at, 100, "guess", errStore, "challenge check examine guess pardon waive"},
		"not spared":    {at, 100, "spare", errStore, "challenge check examine guess pardon spare waive"},
		"not logged":    {at, 102, "reject", errStore, "challenge check examine guess reject"},
		"not a code":    {"abcdef", 100, "", ErrCode, "challenge check examine guess reject"},
		"another place": {at + "0", 100, "", ErrCode, "challenge check examine guess reject"},
	} {
		d := &desk{challenge: Challenge{UID: "U1", Factor: bound}, proved: true, failAt: c.failAt, known: Challenge{UID: "U1", At: time.Unix(c.at*30, 0)}}
		_, err := serviceFor(d, new([]time.Duration)).SignIn(t.Context(), who, SignIn{Email: mailbox, Password: secret, Code: ports.NewSecret(c.code)})
		if err != c.want || strings.Join(d.calls, " ") != c.calls || err == nil && d.known.Step != 100 || c.want == ErrCode && (d.kind != "SIGN_IN" || d.reason != "BAD_CODE") || len(d.looks) > 0 && d.looks[0] != AtCode || len(d.spared) > 0 && d.spared[0] != AtCode {
			t.Error(name, err, d.calls, d.known.Step)
		}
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
	if out, err := s.Read(t.Context(), ticket); err != nil || out.UID != "U1" || out.Verified {
		t.Fatal(err)
	}
	if out, err := s.Peek(t.Context(), ticket); err != nil || !out.Verified || !slices.Equal(d.entries[1].Digest, ticket.Digest()) {
		t.Fatal("not quiet", err)
	}
	d.entries = d.entries[:1]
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
	if link.Purpose != "VERIFY_EMAIL" {
		t.Error("a link for anything")
	}
	// Whoever has an account already gets a link without a token.
	if n := sample().link(mailbox, "en-US", accountExists, time.Minute); n.Purpose != "" || strings.Contains(n.Letter.Body.Reveal(), "token") || !strings.Contains(n.Letter.Body.Reveal(), "\nhttps://wallet.example.test/app .") || len(n.Digest) != 32 {
		t.Error("wrong notice", n.Letter.Body.Reveal())
	}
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
		"a page":                      func(l *Letters) { delete(l.Pages, "RECOVERY") },
		"the page of a payout method": func(l *Letters) { delete(l.Pages, "VERIFY_BENEFICIARY") },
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
		"proof": func(r *Rules) { r.Proof = 0 }, "looks": func(r *Rules) { r.Guess.Window = 0 }, "looks of a day": func(r *Rules) { r.Guess.Day = 4 }, "letters": func(r *Rules) { r.Letters = 0 }, "fresh": func(r *Rules) { r.Fresh = 9 }, "too slow": func(r *Rules) { r.Slow += time.Second }, "slow": func(r *Rules) { r.Slow = time.Second },
		"review": func(r *Rules) { r.Review = 0 }, "long review": func(r *Rules) { r.Review += time.Second }, "enrolment": func(r *Rules) { r.Enrol = 0 }, "short cooldown": func(r *Rules) { r.Cooldown = 23 * time.Hour },
		"odd cooldown": func(r *Rules) { r.Cooldown += time.Minute }, "long cooldown": func(r *Rules) { r.Cooldown = 721 * time.Hour },
		"long link": func(r *Rules) { r.Link = 25 * time.Hour }, "long session": func(r *Rules) { r.Full = 31 * 24 * time.Hour }, "long rescue": func(r *Rules) { r.Rescue = 31 * 24 * time.Hour },
	} {
		r := Standard()
		if change(&r); r.Valid() {
			t.Error("accepted", name)
		}
	}
	for n, want := range map[int][2]time.Duration{1: {1, 1}, 10: {1, 1}, 11: {2, 1}, 12: {4, 1}, 13: {8, 1}, 14: {15, 1}, 40: {15, 1}, 41: {15, 15}, 1000: {15, 15}} {
		if r := Standard(); r.Gap(n, false) != want[0]*time.Minute || r.Gap(n, true) != want[1]*time.Minute {
			t.Error("wrong interval", n, r.Gap(n, false), r.Gap(n, true))
		}
	}
	if (Refusal{Code: "RATE_LIMITED"}).Error() != "wallet request refused: RATE_LIMITED" || Limited(moment).RetryAt != moment || Locked(moment).Code != "ACCOUNT_LOCKED" || Cooling(moment) != (Refusal{Code: "SECURITY_COOLDOWN", RetryAt: moment}) {
		t.Error("wrong refusal")
	}
}
