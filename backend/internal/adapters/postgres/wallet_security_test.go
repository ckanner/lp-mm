package postgres

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

func four(n int32) pgtype.Int4 { return pgtype.Int4{Int32: n, Valid: true} }

// evidenceRow is a customer with everything. Change its columns by their place.
func evidenceRow(t *testing.T, uid string, change func([]any)) sqlStep {
	t.Helper()
	s := authFor(t, nil)
	row := rowOf("WalletEvidence", "ACTIVE", "zh-CN", s.vault.seal(s.address(uid), []byte("person@example.test")), int32(1), true, int64(3), int64(2), int64(1),
		[]byte("salt"), []byte("hash"), int32(19456), int32(2), int32(1), []byte("fund salt"), []byte("fund hash"), four(19457), four(3), four(4),
		"F1", s.vault.seal(s.seed(uid, "F1"), []byte("SEED")), int32(1), "F2", s.vault.seal(s.seed(uid, "F2"), []byte("NEXT")), int32(1), stamp(walletAt))
	if change != nil {
		change(row.values)
	}
	return row
}

// notice writes to the stored address in the language of its owner.
func notice(t *testing.T) walletauth.Writer {
	return func(to ports.Secret, locale string) walletauth.Link {
		if to != walletEmail || locale != "zh-CN" {
			t.Error("the notice goes elsewhere")
		}
		return walletauth.Link{Digest: []byte("notice"), Letter: walletauth.Letter{Template: "mail.accountExists", To: to}}
	}
}

var walletProved = walletauth.Challenge{UID: "U1", Email: walletEmail, Login: 2, Identity: 3, Verified: true}

func TestWalletEvidence(t *testing.T) {
	var got walletauth.Challenge
	examine := func(s *WalletAuth) (err error) {
		got, err = s.Examine(t.Context(), walletWho, "U1")
		return err
	}
	free := counted(notLocked, false)
	walletPath(t, "examined", slices.Concat([]sqlStep{evidenceRow(t, "U1", nil)}, free), nil, examine)
	_ = walletRun(t, slices.Concat([]sqlStep{evidenceRow(t, "U1", nil)}, free), nil, examine)
	if got.UID != "U1" || got.Locale != "zh-CN" || got.Email != walletEmail || !got.Verified || got.Disabled || got.Identity != 3 || got.Login != 2 || !got.At.Equal(walletAt) ||
		got.Factor.ID != "F1" || got.Factor.Seed.Reveal() != "SEED" || got.Pending.ID != "F2" || got.Pending.Seed.Reveal() != "NEXT" ||
		string(got.Fund.Salt) != "fund salt" || string(got.Fund.Hash) != "fund hash" || got.Fund.MemoryKiB != 19457 || got.Fund.Iterations != 3 || got.Fund.Parallelism != 4 {
		t.Error("wrong evidence")
	}
	bare := evidenceRow(t, "U1", func(v []any) {
		v[13], v[14], v[15], v[16], v[17] = []byte(nil), []byte(nil), pgtype.Int4{}, pgtype.Int4{}, pgtype.Int4{}
		v[18], v[19], v[21], v[22] = "", []byte(nil), "", []byte(nil)
	})
	if err := walletRun(t, slices.Concat([]sqlStep{bare}, free), nil, examine); err != nil || got.Fund.Hash != nil || got.Factor.ID != "" || got.Pending.ID != "" {
		t.Error("a customer without anything", err)
	}
	walletPath(t, "locked", slices.Concat([]sqlStep{evidenceRow(t, "U1", nil)}, counted(stamp(walletAt), false)), walletauth.Locked(walletAt), examine)
	if got.UID != "" {
		t.Error("evidence for somebody who may not guess")
	}
	// Whatever cannot be read leaves the customer unproved, never without a code.
	for name, at := range map[string]int{"address": 2, "authenticator": 19, "new authenticator": 22} {
		if err := walletRun(t, []sqlStep{evidenceRow(t, "U1", func(v []any) { v[at] = []byte("moved here from another row, much longer") })}, nil, examine); err != walletauth.ErrUnavailable {
			t.Error(name, err)
		}
	}
	walletPath(t, "pardoned", []sqlStep{countOf("ReturnWalletAttempt", 1)}, nil, func(s *WalletAuth) error { return s.Pardon(t.Context(), walletWho, got) })
	// The answer waits for the looks that the request still needs, if there is
	// something to look at.
	hour := func(n int) time.Time { return walletAt.Add(time.Duration(n) * time.Hour) }
	needs := func(looks ...walletauth.Look) func(*WalletAuth) error {
		return func(s *WalletAuth) error { _, err := s.Examine(t.Context(), walletWho, "U1", looks...); return err }
	}
	walletPath(t, "locked twice", slices.Concat([]sqlStep{evidenceRow(t, "U1", nil)}, counted(stamp(walletAt), false), []sqlStep{further(notLocked), further(stamp(hour(9))), further(stamp(hour(1))), further(notLocked)}),
		walletauth.Locked(hour(9)), needs(walletauth.AtFund, walletauth.AtCode))
	walletPath(t, "nothing else to look at", slices.Concat([]sqlStep{bare}, counted(stamp(walletAt), false)), walletauth.Locked(walletAt), needs(walletauth.AtFund, walletauth.AtCode, walletauth.AtChange))
	walletPath(t, "a link tells anyway", slices.Concat([]sqlStep{bare}, counted(stamp(walletAt), false), []sqlStep{further(notLocked), further(stamp(hour(2)))}), walletauth.Locked(hour(2)), needs(walletauth.ByLink))
	s := authFor(t, nil)
	later := walletProved
	later.Identity++
	// Guesses at a password end with it. Looks at a second secret do not: a new
	// identity is one letter away for whoever has the mailbox.
	seen := map[string]bool{}
	for _, at := range []walletauth.Look{walletauth.AtCode, walletauth.AtFund, walletauth.ByLink, walletauth.AtChange} {
		one, day := s.looks("U1", at)[0], s.looks("U1", at)[1]
		kind := map[walletauth.Look]string{walletauth.AtCode: "CODE", walletauth.AtFund: "FUND", walletauth.ByLink: "FUND", walletauth.AtChange: "FUND"}[at]
		if one.kind != kind || day.kind != kind+"_DAY" || one.allowed != 5 || day.allowed != 10 || one.window != 15*time.Minute || day.window != 24*time.Hour || !slices.Equal(one.current, day.current) || seen[string(one.current)] {
			t.Error("wrong looks", at)
		}
		seen[string(one.current)] = true
		walletPath(t, "look at "+string(at), slices.Concat(free, free), nil, func(s *WalletAuth) error { return s.Guess(t.Context(), walletWho, walletProved, at) })
	}
	guess := func(s *WalletAuth) error { return s.Guess(t.Context(), walletWho, walletProved, walletauth.AtCode) }
	back := countOf("ReturnWalletAttempt", 1)
	walletPath(t, "no looks left", append(counted(stamp(walletAt), true), further(notLocked)), walletauth.Locked(walletAt), guess)
	walletPath(t, "no looks left today either", append(counted(stamp(walletAt), true), further(stamp(hour(8)))), walletauth.Locked(hour(8)), guess)
	walletPath(t, "no looks left today", slices.Concat(free, counted(stamp(walletAt), false), []sqlStep{back}), walletauth.Locked(walletAt), guess)
	both := walletProved
	both.Factor.ID = "F1"
	walletPath(t, "nor at the code", slices.Concat(free, counted(stamp(walletAt), false), []sqlStep{back, further(notLocked), further(stamp(hour(3)))}), walletauth.Locked(hour(3)), func(s *WalletAuth) error {
		return s.Guess(t.Context(), walletWho, both, walletauth.AtFund, walletauth.AtCode)
	})
	walletPath(t, "spared", []sqlStep{back, back}, nil, func(s *WalletAuth) error { return s.Spare(t.Context(), walletWho, walletProved, walletauth.AtCode) })
	if a, b := s.proofs(walletProved), s.proofs(later); a.kind != "PROOF" || a.allowed != 5 || slices.Equal(a.current, b.current) || !slices.Equal(a.current, s.proofs(walletProved).current) {
		t.Error("a new identity inherits the wrong guesses of the old one")
	}
}

func TestWalletForget(t *testing.T) {
	forget := func(s *WalletAuth) error {
		again, err := s.Forget(t.Context(), walletWho, walletEmail, []byte("device"), notice(t))
		if err == nil && !again.Equal(walletAt) {
			t.Error("wrong time", again)
		}
		return err
	}
	free, event := counted(notLocked, false), countOf("AddWalletEvent", 1)
	known := func(yes bool) sqlStep { return rowOf("KnownWalletDevice", yes) }
	back := countOf("ReturnWalletAttempt", 1)
	stranger := slices.Concat(free, free, []sqlStep{known(false)})
	head := slices.Concat(stranger, free, free, turned(1))
	mail := countOf("AddWalletMail", 1)
	walletPath(t, "sent to a known browser", slices.Concat(free, free, []sqlStep{known(true)}, turned(1), []sqlStep{rowOf("WalletAddressTaken", "U1"), evidenceRow(t, "U1", nil), countOf("AddWalletToken", 1), mail, event}), nil, forget)
	walletPath(t, "too soon in a known browser", slices.Concat(free, free, []sqlStep{known(true)}, turned(0)), walletauth.Limited(walletAt), forget)
	// This network has had its letters. The next one waits until the last has
	// expired, which is now, or until its day ends, if that comes first.
	unknown := []sqlStep{rowOf("WalletAddressTaken", ""), event}
	walletPath(t, "enough for this network", slices.Concat(stranger, tallied(stamp(walletAt.Add(10*time.Hour)), true, 11), free, turned(0), []sqlStep{back}), walletauth.Limited(walletAt), forget)
	soon := stamp(walletAt.Add(-10 * time.Minute))
	walletPath(t, "enough until the day ends", slices.Concat(stranger, []sqlStep{countOf("PrepareWalletGuard", 1), rowOf("CountWalletAttempt", soon, false, int32(12), soon)}, free, turned(0), []sqlStep{back}), walletauth.Limited(soon.Time), forget)
	walletPath(t, "the last link has expired", slices.Concat(stranger, tallied(stamp(walletAt.Add(10*time.Hour)), false, 12), free, turned(1), unknown), nil, forget)
	walletPath(t, "the last one for this network", slices.Concat(stranger, tallied(notLocked, false, 10), free, turned(1), unknown), nil, func(s *WalletAuth) error {
		again, err := s.Forget(t.Context(), walletWho, walletEmail, []byte("device"), notice(t))
		if err == nil && !again.Equal(walletAt.Add(29*time.Minute)) {
			t.Error("wrong time", again)
		}
		return err
	})
	walletPath(t, "sent", slices.Concat(head, []sqlStep{rowOf("WalletAddressTaken", "U1"), evidenceRow(t, "U1", nil), countOf("AddWalletToken", 1), mail, event}), nil, forget)
	walletPath(t, "unknown", slices.Concat(head, []sqlStep{rowOf("WalletAddressTaken", ""), event}), nil, forget)
	walletPath(t, "disabled", slices.Concat(head, []sqlStep{rowOf("WalletAddressTaken", "U1"), evidenceRow(t, "U1", func(v []any) { v[0] = "DISABLED" }), event}), nil, forget)
	walletPath(t, "too soon", slices.Concat(stranger, free, free, turned(0), []sqlStep{back, back}), walletauth.Limited(walletAt), forget)
	walletPath(t, "source locked", append(counted(stamp(walletAt), false), further(notLocked)), walletauth.Limited(walletAt), forget)
	// Without a network the address of the source stands for itself.
	odd := walletWho
	odd.Address = "nowhere"
	if err := walletRun(t, slices.Concat(free, []sqlStep{known(false)}, free, free, turned(1), []sqlStep{rowOf("WalletAddressTaken", ""), event}), nil, func(s *WalletAuth) error {
		_, err := s.Forget(t.Context(), odd, walletEmail, nil, notice(t))
		return err
	}); err != nil {
		t.Error("no network", err)
	}
	redeem := func(s *WalletAuth) error {
		c, err := s.Redeem(t.Context(), []byte("token"), "RESET_PASSWORD")
		if (c.UID == "U1") != (err == nil) && !errors.Is(err, walletauth.ErrUnknown) {
			t.Error("wrong customer", err)
		}
		return err
	}
	walletPath(t, "redeemed", []sqlStep{rowOf("LiveWalletToken", "U1"), evidenceRow(t, "U1", nil)}, nil, redeem)
	walletPath(t, "nothing to redeem", []sqlStep{rowOf("LiveWalletToken", "")}, walletauth.ErrToken, redeem)
}

func TestWalletApply(t *testing.T) {
	c, in := walletProved, walletauth.Change{}
	var got walletauth.Session
	apply := func(s *WalletAuth) (err error) {
		got, err = s.Apply(t.Context(), walletWho, c, in)
		return err
	}
	event, user := countOf("AddWalletEvent", 1), userRow("ACTIVE", 3, 2, true)
	calm := []sqlStep{rowOf("MoveWalletUser", int64(4)), countOf("EndWalletIdentity", 1), countOf("AddWalletCooldown", 1), event}
	secret := &walletauth.Credential{Hash: []byte("hash")}

	in = walletauth.Change{Kind: "PASSWORD_CHANGE", Login: secret, Next: walletauth.Entry{Device: []byte("device")}}
	c.Step = 100
	spent := countOf("SpendWalletCode", 1)
	walletPath(t, "password", slices.Concat([]sqlStep{user, spent, countOf("AddWalletCredential", 1)}, calm, []sqlStep{countOf("AddWalletDevice", 1)}), nil, apply)
	walletPath(t, "used code", []sqlStep{user, countOf("SpendWalletCode", 0), event}, walletauth.ErrCode, apply)
	c.Step = 0
	for name, other := range map[string]sqlStep{"disabled": userRow("DISABLED", 3, 2, true), "other identity": userRow("ACTIVE", 4, 2, true), "other password": userRow("ACTIVE", 3, 3, true)} {
		in.Token = nil
		walletPath(t, name, []sqlStep{other, event}, walletauth.ErrConflict, apply)
		in.Token = []byte("token")
		walletPath(t, name+", by a link", []sqlStep{other, event}, walletauth.ErrToken, apply)
	}
	used := countOf("UseWalletToken", 1)
	reset := slices.Concat([]sqlStep{countOf("AddWalletCredential", 1)}, calm, []sqlStep{countOf("AddWalletDevice", 1)})
	walletPath(t, "reset", slices.Concat([]sqlStep{user, used}, reset), nil, apply)
	walletPath(t, "reset twice", []sqlStep{user, countOf("UseWalletToken", 0), event}, walletauth.ErrToken, apply)
	c.Verified = false
	walletPath(t, "reset verifies", slices.Concat([]sqlStep{user, used, countOf("VerifyWalletAddress", 1)}, reset), nil, apply)

	c.Verified = true
	in = walletauth.Change{Kind: "FUND_PASSWORD", Fund: secret, Next: walletauth.Entry{Digest: []byte("next"), Scope: walletauth.ScopeFull}}
	opened := []sqlStep{countOf("AddWalletSession", 1), sessionRow(t, false)}
	fund := slices.Concat([]sqlStep{user, rowOf("AddWalletFundPassword", int64(2))}, calm, opened)
	walletPath(t, "fund password", fund, nil, apply)
	_ = walletRun(t, fund, nil, apply)
	isSession(t, got)

	in = walletauth.Change{Kind: "TOTP_BIND", Factor: "F2", Step: 100, Next: in.Next}
	walletPath(t, "authenticator", slices.Concat([]sqlStep{user, rowOf("WalletEnrolment", "F2"), countOf("RetireWalletFactor", 0), countOf("ActivateWalletFactor", 1)}, calm, opened), nil, apply)
	walletPath(t, "authenticator too late", []sqlStep{user, rowOf("WalletEnrolment", ""), event}, walletauth.ErrConflict, apply)

	enroll := func(s *WalletAuth) error {
		until, err := s.Enroll(t.Context(), walletWho, c, walletauth.Factor{ID: "F2", Seed: ports.NewSecret("SEED")})
		if err == nil && !until.Equal(walletAt) {
			t.Error("wrong time", until)
		}
		return err
	}
	walletPath(t, "enrolled", []sqlStep{user, countOf("DropWalletEnrolment", 1), rowOf("AddWalletFactor", stamp(walletAt)), event}, nil, enroll)
	walletPath(t, "enrolled by an old session", []sqlStep{userRow("ACTIVE", 4, 2, true), event}, walletauth.ErrConflict, enroll)
	walletPath(t, "locale", []sqlStep{countOf("SetWalletLocale", 1)}, nil, func(s *WalletAuth) error { return s.SetLocale(t.Context(), "U1", "en-US") })
}

func TestWalletAddressChange(t *testing.T) {
	s := authFor(t, nil)
	state := func(status string) sqlStep {
		return rowOf("WalletEmailChange", "C1", s.vault.seal(s.address("U1"), []byte("next@example.test")), int32(1), true, true, false, status, stamp(walletAt), stamp(walletAt.Add(time.Minute)))
	}
	none := sqlError("WalletEmailChange", pgx.ErrNoRows)
	// A change that is over is not shown without its key. One that is open needs it.
	old := func(status string) []sqlStep {
		return []sqlStep{rowOf("WalletEmailChange", "C1", []byte("sealed long ago"), int32(9), true, true, false, status, stamp(walletAt), stamp(walletAt))}
	}
	var got walletauth.EmailChange
	read := func(s *WalletAuth) (err error) {
		got, err = s.EmailChange(t.Context(), "U1")
		return err
	}
	walletPath(t, "read", []sqlStep{state("PENDING")}, nil, read)
	_ = walletRun(t, []sqlStep{state("PENDING")}, nil, read)
	if got.ID != "C1" || got.Email.Reveal() != "next@example.test" || !got.OldRequired || !got.OldConfirmed || got.NewConfirmed || got.Status != "PENDING" || !got.ExpiresAt.Equal(walletAt) || !got.ResendAt.Equal(walletAt.Add(time.Minute)) {
		t.Error("wrong change")
	}
	if err := walletRun(t, []sqlStep{none}, nil, read); err != walletauth.ErrMissing {
		t.Error("a change out of nowhere", err)
	}
	for status, want := range map[string]error{"COMPLETED": walletauth.ErrMissing, "CANCELLED": walletauth.ErrMissing, "EXPIRED": walletauth.ErrMissing, "PENDING": walletauth.ErrUnavailable} {
		if err := walletRun(t, old(status), nil, read); err != want {
			t.Error("a change without its key", status, err)
		}
	}

	event, user, closed := countOf("AddWalletEvent", 1), userRow("ACTIVE", 3, 2, true), countOf("CloseWalletEmailChange", 1)
	cancel := func(s *WalletAuth) error {
		_, err := s.Cancel(t.Context(), walletWho, "U1")
		return err
	}
	walletPath(t, "cancelled", []sqlStep{user, closed, event, state("CANCELLED")}, nil, cancel)
	walletPath(t, "cancelled before", []sqlStep{user, countOf("CloseWalletEmailChange", 0), state("COMPLETED")}, nil, cancel)

	c := walletProved
	propose := func(s *WalletAuth) error {
		_, err := s.Propose(t.Context(), walletWho, c, walletauth.Proposal{ID: "C1", Email: ports.NewSecret("next@example.test"), Notice: notice(t)})
		return err
	}
	mail, link := countOf("AddWalletMail", 1), countOf("AddWalletChangeToken", 1)
	readable := []sqlStep{countOf("LockWalletAddresses", 1), rowOf("UnknownWalletKey", false)}
	head := slices.Concat(turned(1), turned(1), readable)
	begun := slices.Concat(head, []sqlStep{user, countOf("CloseWalletEmailChange", 0), countOf("AddWalletEmailChange", 1)})
	walletPath(t, "proposed", slices.Concat(begun, []sqlStep{link, mail, rowOf("WalletAddressTaken", ""), link, mail, event, state("PENDING")}), nil, propose)
	walletPath(t, "proposed a taken one", slices.Concat(begun, []sqlStep{link, mail, rowOf("WalletAddressTaken", "U2"), evidenceRow(t, "U2", nil)}, counted(notLocked, false), []sqlStep{mail, event, state("PENDING")}), nil, propose)
	walletPath(t, "proposed a taken one once more", slices.Concat(begun, []sqlStep{link, mail, rowOf("WalletAddressTaken", "U2"), evidenceRow(t, "U2", nil)}, counted(stamp(walletAt), false), []sqlStep{event, state("PENDING")}), nil, propose)
	walletPath(t, "proposed too often", turned(0), walletauth.Limited(walletAt), propose)
	walletPath(t, "written to too often", slices.Concat(turned(1), turned(0)), walletauth.Limited(walletAt), propose)
	walletPath(t, "changed since", slices.Concat(head, []sqlStep{userRow("ACTIVE", 4, 2, true), event}), walletauth.ErrConflict, propose)
	turn := countOf("ReturnWalletTurn", 1)
	walletPath(t, "a key that is not here", slices.Concat(turned(1), turned(1), []sqlStep{countOf("LockWalletAddresses", 1), rowOf("UnknownWalletKey", true), turn, turn, event}), walletauth.ErrUnavailable, propose)
	c.Verified = false
	walletPath(t, "proposed by an unverified address", slices.Concat(begun, []sqlStep{rowOf("WalletAddressTaken", ""), link, mail, event, state("PENDING")}), nil, propose)
}

func TestWalletConfirm(t *testing.T) {
	s := authFor(t, nil)
	cipher := s.vault.seal(s.address("U1"), []byte("next@example.test"))
	state := func(status string) sqlStep {
		return rowOf("WalletEmailChange", "C1", cipher, int32(1), true, true, false, status, stamp(walletAt), stamp(walletAt))
	}
	of := func(uid string, old bool) sqlStep {
		return rowOf("WalletChangeOfLink", uid, "C1", cipher, int32(1), old)
	}
	confirm := func(s *WalletAuth) error {
		out, err := s.Confirm(t.Context(), walletWho, walletauth.Session{UID: "U1", Email: walletEmail}, []byte("token"), []byte("device"))
		if err == nil && out.ID != "C1" {
			t.Error("wrong change")
		}
		return err
	}
	event, user, used := countOf("AddWalletEvent", 1), userRow("ACTIVE", 3, 2, true), countOf("UseWalletToken", 1)
	readable := []sqlStep{countOf("LockWalletAddresses", 1), rowOf("UnknownWalletKey", false)}
	first := slices.Concat([]sqlStep{of("U1", true)}, readable, []sqlStep{user, used, rowOf("ConfirmWalletOldAddress", false), event, state("PENDING")})
	walletPath(t, "one side", first, nil, confirm)
	last := slices.Concat([]sqlStep{of("U1", false)}, readable, []sqlStep{user, used, rowOf("ConfirmWalletNewAddress", true), event, state("PENDING")})
	walletPath(t, "both sides", slices.Concat(last, []sqlStep{rowOf("WalletAddressTaken", ""), countOf("CompleteWalletChange", 1), countOf("MoveWalletAddress", 1),
		countOf("EndWalletIdentity", 1), countOf("AddWalletCooldown", 1), event, countOf("AddWalletDevice", 1), state("COMPLETED")}), nil, confirm)
	walletPath(t, "taken meanwhile", slices.Concat(last, []sqlStep{rowOf("WalletAddressTaken", "U2"), countOf("CloseWalletEmailChange", 1), event}), walletauth.ErrTaken, confirm)
	walletPath(t, "of another customer", []sqlStep{of("U2", false), event}, walletauth.ErrUnauthenticated, confirm)
	walletPath(t, "a key that is not here", []sqlStep{of("U1", true), countOf("LockWalletAddresses", 1), rowOf("UnknownWalletKey", true), event}, walletauth.ErrUnavailable, confirm)
	walletPath(t, "used", slices.Concat([]sqlStep{of("U1", true)}, readable, []sqlStep{user, countOf("UseWalletToken", 0), event}), walletauth.ErrToken, confirm)
	walletPath(t, "disabled", slices.Concat([]sqlStep{of("U1", true)}, readable, []sqlStep{userRow("DISABLED", 3, 2, true), event}), walletauth.ErrToken, confirm)
	if err := walletRun(t, []sqlStep{sqlError("WalletChangeOfLink", pgx.ErrNoRows)}, nil, confirm); err != walletauth.ErrToken {
		t.Error("nobody's", err)
	}
}

func TestWalletRecoveries(t *testing.T) {
	state := func(status string) sqlStep {
		return rowOf("WalletRecovery", "R1", "LOST_TOTP", status, stamp(walletAt), pgtype.Timestamptz{})
	}
	none := sqlError("WalletRecovery", pgx.ErrNoRows)
	read := func(s *WalletAuth) error {
		out, err := s.Recovery(t.Context(), "U1")
		if err == nil && out != (walletauth.Recovery{ID: "R1", Kind: "LOST_TOTP", Status: "REJECTED", SubmittedAt: out.SubmittedAt}) {
			t.Error("wrong recovery", out)
		}
		return err
	}
	walletPath(t, "read", []sqlStep{state("REJECTED")}, nil, read)
	if err := walletRun(t, []sqlStep{none}, nil, read); err != walletauth.ErrMissing {
		t.Error("a recovery out of nowhere", err)
	}

	event, user, used, added := countOf("AddWalletEvent", 1), userRow("ACTIVE", 3, 2, true), countOf("UseWalletToken", 1), countOf("AddWalletRecovery", 1)
	request := walletauth.Request{ID: "R1", Kind: "LOST_TOTP", Attachment: "A1", Token: []byte("token")}
	start := func(s *WalletAuth) error {
		_, err := s.Recover(t.Context(), walletWho, walletProved, request)
		return err
	}
	document, open := rowOf("LockWalletDocument", "A1"), state("PENDING_REVIEW")
	intime := countOf("EndWalletRecovery", 0)
	walletPath(t, "after one that nobody decided", []sqlStep{user, countOf("EndWalletRecovery", 1), event, state("REJECTED"), document, used, added, event, open}, nil, start)
	walletPath(t, "lost authenticator", []sqlStep{user, intime, state("REJECTED"), document, used, added, event, open}, nil, start)
	if err := walletRun(t, []sqlStep{user, intime, none, document, used, added, event, open}, nil, start); err != nil {
		t.Error("the first request", err)
	}
	walletPath(t, "one is open", []sqlStep{user, intime, open, event}, walletauth.ErrConflict, start)
	if err := walletRun(t, []sqlStep{user, intime, none, sqlError("LockWalletDocument", pgx.ErrNoRows), event}, nil, start); err != walletauth.ErrDocument {
		t.Error("no document", err)
	}
	walletPath(t, "used link", []sqlStep{user, intime, state("REJECTED"), document, countOf("UseWalletToken", 0), event}, walletauth.ErrToken, start)
	walletPath(t, "changed since", []sqlStep{userRow("ACTIVE", 4, 2, true), event}, walletauth.ErrConflict, start)
	request = walletauth.Request{ID: "R1", Kind: "LOST_FUND_PASSWORD", Fund: &walletauth.Credential{}, Token: []byte("token")}
	walletPath(t, "forgot", []sqlStep{user, intime, state("REJECTED"), used, rowOf("AddWalletFundPassword", int64(2)), added, event, open}, nil, start)
}

func TestWalletReview(t *testing.T) {
	in := walletauth.Review{ID: "R1", By: "second", Approve: true, Reason: "seen"}
	review := func(s *WalletAuth) error {
		_, err := s.Review(t.Context(), walletWho, in)
		return err
	}
	event, user, owner := countOf("AddWalletEvent", 1), userRow("ACTIVE", 3, 2, true), rowOf("WalletRecoveryOwner", "U1")
	request := func(kind, status string, identity int64, by string) sqlStep {
		return rowOf("ReadWalletRecovery", kind, status, pgtype.Int8{Int64: 2, Valid: kind == "LOST_FUND_PASSWORD"}, identity, by, true)
	}
	const open = "PENDING_REVIEW"
	intime := countOf("EndWalletRecovery", 0)
	state := rowOf("WalletRecovery", "R1", "LOST_TOTP", "APPROVED", stamp(walletAt), stamp(walletAt))
	decided := countOf("DecideWalletRecovery", 1)
	calm := []sqlStep{rowOf("MoveWalletUser", int64(4)), countOf("EndWalletIdentity", 1), countOf("AddWalletCooldown", 1), event, state}
	walletPath(t, "first approval", []sqlStep{owner, user, intime, request("LOST_TOTP", open, 3, ""), countOf("ReviewWalletRecovery", 1), event, state}, nil, review)
	walletPath(t, "second approval", slices.Concat([]sqlStep{owner, user, intime, request("LOST_TOTP", open, 3, "first"), decided, countOf("RetireWalletFactor", 1)}, calm), nil, review)
	walletPath(t, "second approval of a password", slices.Concat([]sqlStep{owner, user, intime, request("LOST_FUND_PASSWORD", open, 3, "first"), decided}, calm), nil, review)
	walletPath(t, "twice by one", []sqlStep{owner, user, intime, request("LOST_TOTP", open, 3, "second")}, walletauth.ErrForbidden, review)
	unread := func(by string) sqlStep {
		return rowOf("ReadWalletRecovery", "LOST_TOTP", open, pgtype.Int8{}, int64(3), by, false)
	}
	walletPath(t, "first approval of an unchecked document", []sqlStep{owner, user, intime, unread("")}, walletauth.ErrDocument, review)
	walletPath(t, "second approval of an unchecked document", []sqlStep{owner, user, intime, unread("first")}, walletauth.ErrDocument, review)
	walletPath(t, "decided", []sqlStep{owner, user, intime, request("LOST_TOTP", "REJECTED", 3, "first")}, walletauth.ErrConflict, review)
	walletPath(t, "too late", []sqlStep{owner, user, countOf("EndWalletRecovery", 1), event, request("LOST_TOTP", "REJECTED", 3, "first")}, walletauth.ErrConflict, review)
	walletPath(t, "changed since", []sqlStep{owner, user, intime, request("LOST_TOTP", open, 2, "first")}, walletauth.ErrConflict, review)
	walletPath(t, "disabled", []sqlStep{owner, userRow("DISABLED", 3, 2, true), intime, request("LOST_TOTP", open, 3, "first")}, walletauth.ErrConflict, review)
	walletPath(t, "nobody's", []sqlStep{rowOf("WalletRecoveryOwner", "")}, walletauth.ErrMissing, review)
	in.Approve, in.Reason = false, "blurred"
	walletPath(t, "refused with an unchecked document", []sqlStep{owner, user, intime, unread(""), decided, event, state}, nil, review)
	walletPath(t, "refused", []sqlStep{owner, userRow("DISABLED", 3, 2, true), intime, request("LOST_TOTP", open, 2, ""), decided, event, state}, nil, review)
}

func TestWalletSeeds(t *testing.T) {
	s := authFor(t, nil)
	sealed := s.vault.seal(s.seed("U1", "F1"), []byte("SEED"))
	for _, place := range [][2]string{{"U2", "F1"}, {"U1", "F2"}} {
		if _, err := s.factor(place[0], place[1], 1, sealed); err == nil {
			t.Error("a seed moved to", place)
		}
	}
	if strings.Contains(string(sealed), "SEED") {
		t.Error("a seed in clear")
	}
}
