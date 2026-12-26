package postgres

import (
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

var (
	walletAt    = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	walletWho   = walletauth.Origin{Address: "192.0.2.1", RequestID: "R1"}
	walletEmail = ports.NewSecret("person@example.test")
	notLocked   = pgtype.Timestamptz{Time: time.Unix(0, 0), Valid: true}
)

func walletSecret(version int32) VaultKey {
	return VaultKey{Version: version, Secret: ports.NewSecret(strings.Repeat("k", 31+int(version)))}
}

func authFor(t *testing.T, tx *scriptTx) *WalletAuth {
	t.Helper()
	vault, err := NewWalletVault(walletSecret(1), walletSecret(2))
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewWalletAuth(New(tx), "issuer", vault, walletauth.Standard())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func walletRun(t *testing.T, steps []sqlStep, commit error, call func(*WalletAuth) error) error {
	t.Helper()
	tx := &scriptTx{fakeTx: &fakeTx{t: t, commitErr: commit}, script: slices.Clone(steps)}
	for _, k := range steps {
		tx.steps = append(tx.steps, k.step)
	}
	err := call(authFor(t, tx))
	if len(tx.script) != 0 {
		t.Fatal("statements left", len(tx.script))
	}
	return err
}

// Every statement of the path may fail. Then nothing is stored and the caller
// learns only that nothing was accepted.
func walletPath(t *testing.T, name string, steps []sqlStep, want error, call func(*WalletAuth) error) {
	t.Helper()
	numberedPath(t, name, 0, steps, want, call)
}

// numberedPath is for a request with a number. The first statements do not tell
// yet whether it was accepted before, so after them the caller has to ask again.
func numberedPath(t *testing.T, name string, unsure int, steps []sqlStep, want error, call func(*WalletAuth) error) {
	t.Helper()
	if err := walletRun(t, steps, nil, call); !errors.Is(err, want) || (err == nil) != (want == nil) {
		t.Errorf("%s: want %v, got %v", name, want, err)
	}
	for i, k := range steps {
		if err := walletRun(t, append(slices.Clone(steps[:i]), sqlError(k.name, io.EOF)), nil, call); err != walletauth.ErrUnavailable && i >= unsure || err != walletauth.ErrUnknown && i < unsure {
			t.Errorf("%s: %d %s: %v", name, i, k.name, err)
		}
	}
	if err := walletRun(t, steps, io.EOF, call); err != walletauth.ErrUnknown {
		t.Error(name, "commit", err)
	}
}

func counted(until pgtype.Timestamptz, began bool) []sqlStep {
	return tallied(until, began, 1)
}

// tallied is a counter with so many attempts. Its window ends in ten hours.
func tallied(until pgtype.Timestamptz, began bool, failures int32) []sqlStep {
	steps := []sqlStep{countOf("PrepareWalletGuard", 1), rowOf("CountWalletAttempt", until, began, failures, stamp(walletAt.Add(10*time.Hour)))}
	if began {
		steps = append(steps, countOf("AddWalletEvent", 1))
	}
	return steps
}

// further is what another limit says that has been reached or not.
func further(until pgtype.Timestamptz) sqlStep { return rowOf("WalletAttemptsEnd", until) }

func turned(taken int64) []sqlStep {
	return []sqlStep{countOf("PrepareWalletGuard", 1), countOf("TakeWalletTurn", taken), rowOf("WalletTurnEnds", stamp(walletAt))}
}

func userRow(status string, identity, login int64, verified bool) sqlStep {
	return rowOf("LockWalletUser", status, identity, login, verified)
}

func sessionRow(t *testing.T, unseen bool) sqlStep {
	t.Helper()
	s := authFor(t, nil)
	return rowOf("ReadWalletSession", "U1", s.vault.seal(s.address("U1"), []byte("person@example.test")), int32(1), true, "en-US", int64(3), stamp(walletAt),
		true, "FULL", stamp(walletAt.Add(time.Hour)), unseen, true, "ACTIVE", stamp(walletAt.Add(2*time.Hour)))
}

func isSession(t *testing.T, s walletauth.Session) {
	t.Helper()
	if s.UID != "U1" || s.Email != walletEmail || !s.Verified || s.Locale != "en-US" || s.Revision != 3 || !s.FundPassword || !s.TwoFactor || s.Scope != "FULL" || s.KYC != "ACTIVE" ||
		!s.RegisteredAt.Equal(walletAt) || !s.ExpiresAt.Equal(walletAt.Add(time.Hour)) || !s.CooldownUntil.Equal(walletAt.Add(2*time.Hour)) {
		t.Error("wrong session")
	}
}

func TestWalletAuthSetup(t *testing.T) {
	vault, _ := NewWalletVault(walletSecret(1))
	if _, err := NewWalletAuth(New(nil), "issuer", nil, walletauth.Standard()); err != ErrVaultKeys {
		t.Error("accepted no keys", err)
	}
	for _, bad := range []struct {
		store  *Store
		entity string
		rules  walletauth.Rules
	}{{nil, "issuer", walletauth.Standard()}, {New(nil), " ", walletauth.Standard()}, {New(nil), "issuer", walletauth.Rules{}}} {
		if _, err := NewWalletAuth(bad.store, bad.entity, vault, bad.rules); err != ErrInvalid {
			t.Error("accepted", bad.entity, err)
		}
	}
	// One secret in two files still gives two keys.
	inbox, _ := NewVault(walletSecret(1))
	if _, err := inbox.unseal(1, []byte("a"), vault.seal([]byte("a"), []byte("text"))); err != errTampered {
		t.Error("the inbox reads the wallet", err)
	}
	if _, err := vault.unseal(1, []byte("b"), vault.seal([]byte("a"), []byte("text"))); err != errTampered {
		t.Error("opened for another row", err)
	}
	if _, err := vault.unseal(9, nil, nil); err == nil {
		t.Error("opened under a missing key")
	}
	if text, err := vault.unseal(1, []byte("a"), vault.seal([]byte("a"), []byte("text"))); err != nil || string(text) != "text" {
		t.Error(err)
	}
}

func TestWalletSubjects(t *testing.T) {
	for in, want := range map[string][3]string{"192.0.2.1": {"192.0.2.1/32", "", "192.0.2.0/24"}, "::ffff:192.0.2.1": {"192.0.2.1/32", "", "192.0.2.0/24"},
		"2001:db8:1:2345:3:4:5:6": {"2001:db8:1:2345::/64", "2001:db8:1:2300::/56", "2001:db8:1::/48"}, "2001:db8::%zone": {"2001:db8::/64", "2001:db8::/56", "2001:db8::/48"}, "odd": {"odd"}} {
		if got := networks(in); got != want {
			t.Error(in, got)
		}
	}
	s := authFor(t, nil)
	about := func(address, email string) subject {
		return s.about(walletauth.Origin{Address: address}, ports.NewSecret(email))
	}
	one := about("192.0.2.1", "Person@example.test")
	if same := about("192.0.2.1", "person@EXAMPLE.test"); !slices.Equal(one.email.current, same.email.current) || !slices.Equal(one.pairs[0].current, same.pairs[0].current) {
		t.Error("letter case makes another customer")
	}
	if other := about("192.0.2.2", "person@example.test"); slices.Equal(one.pairs[0].current, other.pairs[0].current) || slices.Equal(one.sources[0].current, other.sources[0].current) || !slices.Equal(one.email.current, other.email.current) ||
		!slices.Equal(one.pairs[2].current, other.pairs[2].current) || !slices.Equal(one.sources[2].current, other.sources[2].current) {
		t.Error("the source is not counted, or its network is not")
	}
	bounds := func(all []counter) (out []int) {
		for _, c := range all {
			out = append(out, c.allowed)
		}
		return out
	}
	six := about("2001:db8::1", "person@example.test")
	if !slices.Equal(bounds(s.peers(one, nil)), []int{30, 120}) || !slices.Equal(bounds(s.pairs(one, nil)), []int{5, 20}) || !slices.Equal(bounds(s.peers(six, nil)), []int{30, 60, 120}) || !slices.Equal(bounds(s.pairs(six, nil)), []int{5, 10, 20}) {
		t.Error("wrong bounds")
	}
	// A known browser has one pair of its own in every network, and answers only for
	// its own address there.
	if !slices.Equal(bounds(s.peers(one, []byte("device"))), []int{30}) || !slices.Equal(bounds(s.peers(six, []byte("device"))), []int{30}) || !slices.Equal(s.peers(six, []byte("device"))[0].current, six.sources[0].current) {
		t.Error("strangers can lock a known browser")
	}
	if a, b := s.pairs(one, []byte("device")), s.pairs(six, []byte("device")); !slices.Equal(bounds(a), []int{5}) || !slices.Equal(a[0].current, b[0].current) || slices.Equal(a[0].current, s.pairs(one, []byte("other"))[0].current) {
		t.Error("wrong pair of a device")
	}
	if len(one.email.all) != 2 || one.email.version != 1 || slices.Equal(one.email.all[0], one.email.all[1]) || !slices.ContainsFunc(one.email.all, func(d []byte) bool { return slices.Equal(d, one.email.current) }) {
		t.Error("not every key is looked up")
	}
	if none := about("192.0.2.1", ""); none.email.current != nil || none.pairs[0].current != nil || none.sources[0].current == nil {
		t.Error("a request without an address has one")
	}
}

func TestWalletAdmit(t *testing.T) {
	admit := func(s *WalletAuth) error { return s.Admit(t.Context(), walletWho, walletEmail) }
	free := counted(notLocked, false)
	walletPath(t, "admitted", slices.Concat(free, free, turned(1)), nil, admit)
	walletPath(t, "too soon", slices.Concat(free, free, turned(0)), walletauth.Limited(walletAt), admit)
	back := countOf("ReturnWalletAttempt", 1)
	walletPath(t, "network locked", slices.Concat(free, counted(stamp(walletAt), false), []sqlStep{back}), walletauth.Limited(walletAt), admit)
	walletPath(t, "dismissed", []sqlStep{countOf("ReturnWalletAttempt", 1), countOf("ReturnWalletAttempt", 1), countOf("ReturnWalletTurn", 1)}, nil, func(s *WalletAuth) error {
		return s.Dismiss(t.Context(), walletWho, walletEmail)
	})
	walletPath(t, "source locked", append(counted(stamp(walletAt), false), further(notLocked)), walletauth.Limited(walletAt), admit)
	walletPath(t, "lock begins", append(counted(stamp(walletAt), true), further(notLocked)), walletauth.Limited(walletAt), admit)
	// The answer is the last end of all limits, whichever comes first.
	walletPath(t, "network locked for longer", append(counted(stamp(walletAt), true), further(stamp(walletAt.Add(time.Hour)))), walletauth.Limited(walletAt.Add(time.Hour)), admit)
	walletPath(t, "network locked for less", append(counted(stamp(walletAt), true), further(stamp(walletAt.Add(-time.Hour)))), walletauth.Limited(walletAt), admit)
}

func TestWalletRegister(t *testing.T) {
	register := func(s *WalletAuth) error {
		again, err := s.Register(t.Context(), walletWho, walletauth.NewUser{UID: "U1", Locale: "en-US", Email: walletEmail, Link: walletauth.Link{Digest: make([]byte, 32)}, Notice: notice(t)})
		if err == nil && !again.Equal(walletAt.Add(time.Minute)) {
			t.Error("wrong time", again)
		}
		return err
	}
	lock, event := countOf("LockWalletAddresses", 1), countOf("AddWalletEvent", 1)
	head, ends := []sqlStep{lock, rowOf("UnknownWalletKey", false)}, rowOf("NextWalletTurn", stamp(walletAt.Add(time.Minute)))
	walletPath(t, "free", slices.Concat(head, []sqlStep{rowOf("WalletAddressTaken", "")}, turned(1), []sqlStep{ends, countOf("AddWalletUser", 1), countOf("AddWalletCredential", 1), countOf("AddWalletToken", 1), countOf("AddWalletMail", 1), event}), nil, register)
	noticed := slices.Concat(head, []sqlStep{rowOf("WalletAddressTaken", "U0"), ends, evidenceRow(t, "U0", nil)})
	taken := slices.Concat(noticed, counted(notLocked, false), []sqlStep{countOf("AddWalletMail", 1), event})
	walletPath(t, "taken", taken, nil, register)
	// The answer stays the same when the day has had enough letters.
	walletPath(t, "taken once more", slices.Concat(noticed, counted(stamp(walletAt), false), []sqlStep{event}), nil, register)
	walletPath(t, "taken by a disabled user", slices.Concat(head, []sqlStep{rowOf("WalletAddressTaken", "U0"), ends, evidenceRow(t, "U0", func(v []any) { v[0] = "DISABLED" }), event}), nil, register)
	// Nothing was tried, so the customer may try again at once.
	back := countOf("ReturnWalletAttempt", 1)
	walletPath(t, "a key that is not here", []sqlStep{lock, rowOf("UnknownWalletKey", true), back, back, countOf("ReturnWalletTurn", 1), event}, walletauth.ErrUnavailable, register)
	// A deadlock is no answer. The transaction runs again.
	if err := walletRun(t, slices.Concat([]sqlStep{sqlError("LockWalletAddresses", &pgconn.PgError{Code: "40P01"})}, taken), nil, register); err != nil {
		t.Error(err)
	}
}

// The log names the operation and the code. The text of an error may quote the
// customer.
func TestWalletFailuresAreLogged(t *testing.T) {
	var out strings.Builder
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	defer slog.SetDefault(before)
	refused := &pgconn.PgError{Code: "23505", Message: "person@example.test", Detail: "person@example.test"}
	for _, c := range []struct {
		step   sqlStep
		commit error
		want   string
	}{{sqlError("AddWalletEvent", refused), nil, "operation=reject code=23505 answer=UNAVAILABLE"}, {sqlError("AddWalletEvent", errors.New("person@example.test")), nil, "operation=reject code=NONE answer=UNAVAILABLE"},
		{countOf("AddWalletEvent", 1), io.EOF, "operation=reject code=NONE answer=RESULT_UNKNOWN"}} {
		out.Reset()
		_ = walletRun(t, []sqlStep{c.step}, c.commit, func(s *WalletAuth) error {
			return s.Reject(t.Context(), walletWho, walletEmail, "", "SIGN_IN", "NO_USER")
		})
		if text := out.String(); !strings.Contains(text, c.want) || strings.Contains(text, "example") || strings.Contains(text, walletWho.Address) {
			t.Error("wrong log", text)
		}
	}
	out.Reset()
	if walletRun(t, slices.Concat(counted(notLocked, false), counted(stamp(walletAt), false), []sqlStep{countOf("ReturnWalletAttempt", 1)}), nil, func(s *WalletAuth) error { return s.Admit(t.Context(), walletWho, walletEmail) }) == nil || out.Len() != 0 {
		t.Error("a refusal is no failure", out.String())
	}
}

func TestWalletChallenge(t *testing.T) {
	var got walletauth.Challenge
	challenge := func(s *WalletAuth) (err error) {
		got, err = s.Challenge(t.Context(), walletWho, walletEmail, []byte("device"))
		return err
	}
	device := func(known bool) []sqlStep { return []sqlStep{rowOf("KnownWalletDevice", known)} }
	found := func(status string) []sqlStep {
		return []sqlStep{rowOf("WalletAddressTaken", "U1"), evidenceRow(t, "U1", func(v []any) { v[0] = status })}
	}
	free := counted(notLocked, false)
	open := slices.Concat(device(false), free, free, free, free, free)
	walletPath(t, "known", slices.Concat(open, found("ACTIVE")), nil, challenge)
	_ = walletRun(t, slices.Concat(open, found("ACTIVE")), nil, challenge)
	if got.Device != nil || got.UID != "U1" || got.Identity != 3 || got.Login != 2 || got.Disabled || got.Factor.ID != "F1" || string(got.Credential.Salt) != "salt" || string(got.Credential.Hash) != "hash" ||
		got.Credential.MemoryKiB != 19456 || got.Credential.Iterations != 2 || got.Credential.Parallelism != 1 {
		t.Error("wrong challenge")
	}
	if err := walletRun(t, slices.Concat(open, found("DISABLED")), nil, challenge); err != nil || !got.Disabled {
		t.Error("disabled", err)
	}
	if err := walletRun(t, append(slices.Clone(open), rowOf("WalletAddressTaken", "")), nil, challenge); err != nil || got.UID != "" {
		t.Error("unknown", err)
	}
	locked, back := counted(stamp(walletAt), false), countOf("ReturnWalletAttempt", 1)
	more := further(notLocked)
	walletPath(t, "source locked", slices.Concat(device(false), locked, []sqlStep{more}), walletauth.Limited(walletAt), challenge)
	walletPath(t, "network locked", slices.Concat(device(false), free, locked, []sqlStep{back}), walletauth.Limited(walletAt), challenge)
	walletPath(t, "pair locked", slices.Concat(device(false), free, free, locked, []sqlStep{more, more}), walletauth.Locked(walletAt), challenge)
	walletPath(t, "pair of the network locked", slices.Concat(device(false), free, free, free, locked, []sqlStep{back, more}), walletauth.Locked(walletAt), challenge)
	walletPath(t, "address locked", slices.Concat(device(false), free, free, free, free, locked, []sqlStep{back, back}), walletauth.Locked(walletAt), challenge)
	// A known browser has one pair, and the lock of the address is not for it.
	walletPath(t, "known browser", slices.Concat(device(true), free, free, locked, found("ACTIVE")), nil, challenge)
	if err := walletRun(t, slices.Concat(device(true), free, free, locked, found("ACTIVE")), nil, challenge); err != nil || string(got.Device) != "device" {
		t.Error("lost the browser", err)
	}
	walletPath(t, "known browser locked", slices.Concat(device(true), free, locked), walletauth.Locked(walletAt), challenge)
	walletPath(t, "waived", []sqlStep{back, back, back, back, back}, nil, func(s *WalletAuth) error {
		return s.Waive(t.Context(), walletWho, walletEmail, walletauth.Challenge{})
	})
	walletPath(t, "waived in a known browser", []sqlStep{back, back, back}, nil, func(s *WalletAuth) error {
		return s.Waive(t.Context(), walletWho, walletEmail, walletauth.Challenge{Device: []byte("device")})
	})
	walletPath(t, "rejected", []sqlStep{countOf("AddWalletEvent", 1)}, nil, func(s *WalletAuth) error {
		return s.Reject(t.Context(), walletWho, walletEmail, "", "SIGN_IN", "NO_USER")
	})
}

func TestWalletOpen(t *testing.T) {
	var got walletauth.Session
	scope := walletauth.ScopeFull
	var device []byte
	var step int64
	open := func(s *WalletAuth) (err error) {
		got, err = s.Open(t.Context(), walletWho, walletEmail, walletauth.Challenge{UID: "U1", Login: 2, Identity: 3, Step: step}, walletauth.Entry{Digest: []byte("next"), Scope: scope, Device: device})
		return err
	}
	back := slices.Repeat([]sqlStep{countOf("ReturnWalletAttempt", 1)}, 5)
	steps := slices.Concat(back, []sqlStep{userRow("ACTIVE", 3, 2, true), countOf("AddWalletEvent", 1), countOf("AddWalletSession", 1), sessionRow(t, false)})
	walletPath(t, "opened", steps, nil, open)
	step = 100
	walletPath(t, "opened with a code", slices.Insert(slices.Clone(steps), 6, countOf("SpendWalletCode", 1)), nil, open)
	walletPath(t, "opened with a used code", slices.Concat(back, []sqlStep{userRow("ACTIVE", 3, 2, true), countOf("SpendWalletCode", 0), countOf("AddWalletEvent", 1)}), walletauth.ErrCode, open)
	step, device = 0, []byte("device")
	walletPath(t, "opened in a new browser", slices.Insert(slices.Clone(steps), 7, countOf("AddWalletDevice", 1)), nil, open)
	scope, device = walletauth.ScopeRecovery, nil
	if err := walletRun(t, steps, nil, open); err != nil {
		t.Error(err)
	}
	isSession(t, got)
	for name, user := range map[string]sqlStep{"disabled": userRow("DISABLED", 3, 2, true), "other identity": userRow("ACTIVE", 4, 2, true), "other password": userRow("ACTIVE", 3, 3, true)} {
		walletPath(t, name, slices.Concat(back, []sqlStep{user, countOf("AddWalletEvent", 1)}), walletauth.ErrCredentials, open)
	}
	broken := sessionRow(t, false)
	broken.values[2] = int32(9)
	if err := walletRun(t, slices.Concat(steps[:len(steps)-1], []sqlStep{broken}), nil, open); err != walletauth.ErrUnavailable {
		t.Error("read an address without its key", err)
	}
}

func TestWalletSessions(t *testing.T) {
	var got walletauth.Session
	old, next := walletauth.Entry{Digest: []byte("old")}, walletauth.Entry{Digest: []byte("next")}
	read := func(s *WalletAuth) (err error) {
		got, err = s.Read(t.Context(), old, false)
		return err
	}
	walletPath(t, "peeked", []sqlStep{sessionRow(t, true)}, nil, func(s *WalletAuth) error {
		_, err := s.Read(t.Context(), old, true)
		return err
	})
	walletPath(t, "seen now", []sqlStep{sessionRow(t, false)}, nil, read)
	walletPath(t, "seen before", []sqlStep{sessionRow(t, true), countOf("TouchWalletSession", 1)}, nil, read)
	_ = walletRun(t, []sqlStep{sessionRow(t, false)}, nil, read)
	isSession(t, got)
	gone := []sqlStep{sqlError("ReadWalletSession", pgx.ErrNoRows)}
	if err := walletRun(t, gone, nil, read); err != walletauth.ErrUnauthenticated {
		t.Error(err)
	}
	renew := func(s *WalletAuth) (err error) {
		got, err = s.Renew(t.Context(), walletWho, old, next)
		return err
	}
	head := []sqlStep{sessionRow(t, false), userRow("ACTIVE", 3, 2, true)}
	walletPath(t, "renewed", slices.Concat(head, []sqlStep{rowOf("RevokeWalletSession", "U1"), countOf("AddWalletSession", 1), countOf("AddWalletEvent", 1), sessionRow(t, false)}), nil, renew)
	walletPath(t, "renewed elsewhere", slices.Concat(head, []sqlStep{rowOf("RevokeWalletSession", "")}), walletauth.ErrUnauthenticated, renew)
	if err := walletRun(t, gone, nil, renew); err != walletauth.ErrUnauthenticated {
		t.Error(err)
	}
	end := func(s *WalletAuth) error { return s.Close(t.Context(), walletWho, old) }
	walletPath(t, "closed", []sqlStep{rowOf("RevokeWalletSession", "U1"), countOf("AddWalletEvent", 1)}, nil, end)
	walletPath(t, "closed before", []sqlStep{rowOf("RevokeWalletSession", "")}, nil, end)
}

func TestWalletVerify(t *testing.T) {
	verify := func(s *WalletAuth) error {
		return s.Verify(t.Context(), walletWho, walletauth.Session{UID: "U1"}, []byte("token"))
	}
	owner, event := rowOf("WalletTokenOwner", "U1"), countOf("AddWalletEvent", 1)
	walletPath(t, "verified", []sqlStep{owner, userRow("ACTIVE", 3, 2, false), countOf("UseWalletToken", 1), countOf("VerifyWalletAddress", 1), countOf("VoidWalletTokens", 1), event}, nil, verify)
	walletPath(t, "nobody's", []sqlStep{rowOf("WalletTokenOwner", "")}, walletauth.ErrToken, verify)
	walletPath(t, "of another customer", []sqlStep{rowOf("WalletTokenOwner", "U2"), event}, walletauth.ErrUnauthenticated, verify)
	walletPath(t, "used", []sqlStep{owner, userRow("ACTIVE", 3, 2, false), countOf("UseWalletToken", 0), event}, walletauth.ErrToken, verify)
	walletPath(t, "verified before", []sqlStep{owner, userRow("ACTIVE", 3, 2, true), event}, walletauth.ErrToken, verify)
	walletPath(t, "disabled", []sqlStep{owner, userRow("DISABLED", 3, 2, false), event}, walletauth.ErrToken, verify)
	purpose := "VERIFY_EMAIL"
	invite := func(s *WalletAuth) error {
		again, err := s.Invite(t.Context(), walletWho, walletauth.Session{UID: "U1", Email: walletEmail, Revision: 3}, walletauth.Link{Digest: make([]byte, 32), Purpose: purpose})
		if err == nil && !again.Equal(walletAt) {
			t.Error("wrong time", again, err)
		}
		return err
	}
	walletPath(t, "invited", slices.Concat(turned(1), []sqlStep{userRow("ACTIVE", 3, 2, false), countOf("AddWalletToken", 1), countOf("AddWalletMail", 1), event}), nil, invite)
	walletPath(t, "too soon", turned(0), walletauth.Limited(walletAt), invite)
	walletPath(t, "verified meanwhile", slices.Concat(turned(1), []sqlStep{userRow("ACTIVE", 3, 2, true)}), walletauth.ErrConflict, invite)
	purpose = "RECOVERY"
	walletPath(t, "invited to recover", slices.Concat(turned(1), []sqlStep{userRow("ACTIVE", 3, 2, true), countOf("AddWalletToken", 1), countOf("AddWalletMail", 1), event}), nil, invite)
	walletPath(t, "changed meanwhile", slices.Concat(turned(1), []sqlStep{userRow("ACTIVE", 4, 2, false)}), walletauth.ErrUnauthenticated, invite)
	walletPath(t, "disabled meanwhile", slices.Concat(turned(1), []sqlStep{userRow("DISABLED", 3, 2, false)}), walletauth.ErrUnauthenticated, invite)
}

func TestWalletOutbox(t *testing.T) {
	s := authFor(t, nil)
	link := walletauth.Link{Digest: []byte("digest"), Letter: walletauth.Letter{Template: "mail.verifyEmail", To: walletEmail, Subject: "Hello", Body: ports.NewSecret("the link")}}
	row := s.letter("U1", link)
	if other := s.letter("U1", link); other.MailID == row.MailID || other.IdempotencyKey != row.IdempotencyKey || !slices.Equal(other.PayloadHmac, row.PayloadHmac) || row.IdempotencyKey != "646967657374" {
		t.Error("the letter has another identity")
	}
	if strings.Contains(string(row.PayloadCipher), "link") {
		t.Error("a letter in clear")
	}
	var got walletauth.Job
	var found walletauth.Claimed
	claim := func(s *WalletAuth) (err error) {
		got, found, err = s.Outbox(time.Minute).Claim(t.Context())
		return err
	}
	usable := true
	claimed := func(id, template string, text []byte) []sqlStep {
		return []sqlStep{countOf("DropWalletMail", 0), rowOf("ClaimWalletMail", id, template, text, int32(1), int32(2), usable)}
	}
	good := claimed(row.MailID, row.Template, row.PayloadCipher)
	walletPath(t, "claimed", good, nil, claim)
	if found != walletauth.Nothing {
		t.Error("handed out a letter of an unknown commit")
	}
	if err := walletRun(t, good, nil, claim); err != nil || found != walletauth.Held || got.Attempt != 2 || got.Message.MessageID != row.MailID || got.Message.Template != "mail.verifyEmail" ||
		got.Message.To != walletEmail || got.Message.Subject != "Hello" || got.Message.Body.Reveal() != "the link" {
		t.Error("wrong letter", err)
	}
	for name, steps := range map[string][]sqlStep{
		"moved to another row": claimed("M2", row.Template, row.PayloadCipher), "renamed": claimed(row.MailID, "mail.recovery", row.PayloadCipher),
		"not a letter": claimed("M1", "mail.verifyEmail", s.vault.seal(s.envelope("M1", "mail.verifyEmail"), []byte("text"))),
	} {
		steps = append(steps, countOf("SettleWalletMail", 1))
		walletPath(t, name, steps, nil, claim)
		// The next letter may be good, so the courier must not wait now.
		if err := walletRun(t, steps, nil, claim); err != nil || found != walletauth.Ended {
			t.Error("not passed over", name, err)
		}
	}
	usable = false
	over := append(claimed(row.MailID, row.Template, row.PayloadCipher), countOf("SettleWalletMail", 1))
	walletPath(t, "its link has ended", over, nil, claim)
	if err := walletRun(t, over, nil, claim); err != nil || found != walletauth.Ended {
		t.Error("sent a link that opens nothing", err)
	}
	if err := walletRun(t, []sqlStep{countOf("DropWalletMail", 0), sqlError("ClaimWalletMail", pgx.ErrNoRows)}, nil, claim); err != nil || found != walletauth.Nothing {
		t.Error("a letter out of nowhere", err)
	}
	walletPath(t, "settled", []sqlStep{countOf("SettleWalletMail", 0)}, nil, func(s *WalletAuth) error {
		return s.Outbox(time.Minute).Settle(t.Context(), walletauth.Job{}, walletauth.Outcome{Status: "SENT"})
	})
}
