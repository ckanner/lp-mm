package postgres

import (
	"context"
	"crypto/rand"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

func (s *WalletAuth) seed(uid, factor string) []byte {
	return []byte(ports.Canonical("wallet", "totp", s.entity, uid, factor).Reveal())
}

func (s *WalletAuth) factor(uid, id string, version int32, sealed []byte) (walletauth.Factor, error) {
	if id == "" {
		return walletauth.Factor{}, nil
	}
	seed, err := s.vault.unseal(version, s.seed(uid, id), sealed)
	return walletauth.Factor{ID: id, Seed: ports.NewSecret(string(seed))}, err
}

// evidence is what the customer is checked against. The user exists.
func (s *WalletAuth) evidence(ctx context.Context, f *Facts, uid string) (walletauth.Challenge, error) {
	row, err := f.q.WalletEvidence(ctx, db.WalletEvidenceParams{EntityID: s.entity, Uid: uid, EnrolUs: micros(s.rules.Enrol)})
	if err != nil {
		return walletauth.Challenge{}, err
	}
	email, unread := s.vault.unseal(row.EmailKeyVersion, s.address(uid), row.EmailCipher)
	bound, unbound := s.factor(uid, row.FactorID, row.SecretKeyVersion, row.SecretCipher)
	pending, open := s.factor(uid, row.PendingID, row.PendingKeyVersion, row.PendingCipher)
	if err = errors.Join(unread, unbound, open); err != nil {
		return walletauth.Challenge{}, err
	}
	return walletauth.Challenge{UID: uid, Locale: row.Locale, Email: ports.NewSecret(string(email)), Disabled: row.Status != "ACTIVE", Verified: row.Verified,
		Login: row.LoginRevision, Identity: row.IdentityRevision, Factor: bound, Pending: pending, At: moment(row.SeenAt),
		Credential: walletauth.Credential{Salt: row.Salt, Hash: row.PasswordHash, MemoryKiB: row.MemoryKib, Iterations: row.Iterations, Parallelism: row.Parallelism},
		Fund:       walletauth.Credential{Salt: row.FundSalt, Hash: row.FundHash, MemoryKiB: row.FundMemoryKib.Int32, Iterations: row.FundIterations.Int32, Parallelism: row.FundParallelism.Int32}}, nil
}

// proofs count for one identity. Whoever resets the password through the mailbox
// is no longer locked by guesses against the old one.
func (s *WalletAuth) proofs(c walletauth.Challenge) counter {
	return counter{s.vault.digests(func(key []byte) []byte {
		return keyed(key, "proof", s.entity, c.UID, strconv.FormatInt(c.Identity, 10))
	}), guardProof, s.rules.Proof, s.rules.Window}
}

// looks count for the customer, whatever becomes of the identity: whoever has
// the mailbox can end one every minute.
func (s *WalletAuth) looks(uid string, at walletauth.Look) []counter {
	kind := string(walletauth.AtFund)
	if at == walletauth.AtCode {
		kind = string(at)
	}
	d := s.vault.digests(func(key []byte) []byte { return keyed(key, "look", s.entity, uid, string(at)) })
	return []counter{{d, kind, s.rules.Guess.Window, s.rules.Window}, {d, kind + daily, s.rules.Guess.Day, walletauth.Day}}
}

// ahead are the looks that the same request still has to take. Where there is no
// second secret there is nothing to look at.
func (s *WalletAuth) ahead(c walletauth.Challenge, next []walletauth.Look) []counter {
	var out []counter
	for _, at := range next {
		if at == walletauth.AtCode && c.Factor.ID != "" || at == walletauth.ByLink || (at == walletauth.AtFund || at == walletauth.AtChange) && c.Fund.Hash != nil {
			out = append(out, s.looks(c.UID, at)...)
		}
	}
	return out
}

func (s *WalletAuth) Guess(ctx context.Context, from walletauth.Origin, c walletauth.Challenge, at walletauth.Look, next ...walletauth.Look) error {
	return s.decide(ctx, "guess", func(f *Facts) (walletauth.Refusal, error) {
		locked, err := s.countAll(ctx, f, s.about(from, c.Email), s.looks(c.UID, at))
		if err != nil || locked.IsZero() {
			return granted, err
		}
		locked, err = s.until(ctx, f, locked, s.ahead(c, next))
		return walletauth.Locked(locked), err
	})
}

func (s *WalletAuth) Spare(ctx context.Context, _ walletauth.Origin, c walletauth.Challenge, at walletauth.Look) error {
	return s.decide(ctx, "spare", func(f *Facts) (walletauth.Refusal, error) {
		return granted, s.giveBack(ctx, f, false, s.looks(c.UID, at))
	})
}

func (s *WalletAuth) Examine(ctx context.Context, from walletauth.Origin, uid string, next ...walletauth.Look) (walletauth.Challenge, error) {
	var out walletauth.Challenge
	err := s.decide(ctx, "examine", func(f *Facts) (walletauth.Refusal, error) {
		c, err := s.evidence(ctx, f, uid)
		if err != nil {
			return granted, err
		}
		locked, err := s.count(ctx, f, s.about(from, c.Email), s.proofs(c))
		if err != nil {
			return granted, err
		}
		if !locked.IsZero() {
			locked, err = s.until(ctx, f, locked, s.ahead(c, next))
			return walletauth.Locked(locked), err
		}
		out = c
		return granted, nil
	})
	return out, err
}

func (s *WalletAuth) Pardon(ctx context.Context, _ walletauth.Origin, c walletauth.Challenge) error {
	return s.decide(ctx, "pardon", func(f *Facts) (walletauth.Refusal, error) {
		return granted, s.giveBack(ctx, f, false, []counter{s.proofs(c)})
	})
}

// spend uses the window of the code that was right. Without a code there is
// nothing to use.
func (s *WalletAuth) spend(ctx context.Context, f *Facts, c walletauth.Challenge) (bool, error) {
	if c.Step == 0 {
		return true, nil
	}
	n, err := f.q.SpendWalletCode(ctx, db.SpendWalletCodeParams{EntityID: s.entity, Uid: c.UID, FactorID: c.Factor.ID, Step: c.Step})
	return n == 1, err
}

// hold locks the customer and compares. Whatever was proved before is void when
// somebody has changed the customer since, or has used the same code.
func (s *WalletAuth) hold(ctx context.Context, f *Facts, who subject, c walletauth.Challenge, kind string) (walletauth.Refusal, error) {
	user, err := f.q.LockWalletUser(ctx, db.LockWalletUserParams{EntityID: s.entity, Uid: c.UID})
	if err != nil {
		return granted, err
	}
	if user.Status != "ACTIVE" || user.LoginRevision != c.Login || user.IdentityRevision != c.Identity {
		return walletauth.ErrConflict, s.log(ctx, f, who, c.UID, kind, "CHANGED")
	}
	fresh, err := s.spend(ctx, f, c)
	if err != nil {
		return granted, err
	}
	if !fresh {
		return walletauth.ErrCode, s.log(ctx, f, who, c.UID, kind, "CODE_USED")
	}
	return granted, nil
}

// calm ends whatever was issued to the identity before, and starts the cooldown
// by the clock of the database.
func (s *WalletAuth) calm(ctx context.Context, f *Facts, uid, reason string) error {
	return calm(ctx, f, s.entity, uid, reason, s.rules.Cooldown)
}

func calm(ctx context.Context, f *Facts, entity, uid, reason string, rest time.Duration) error {
	if err := f.q.EndWalletIdentity(ctx, db.EndWalletIdentityParams{EntityID: entity, Uid: uid}); err != nil {
		return err
	}
	return f.q.AddWalletCooldown(ctx, db.AddWalletCooldownParams{EntityID: entity, Uid: uid, CooldownID: rand.Text(), Reason: reason, Hours: int32(rest / time.Hour)})
}

// asked decides whether one more letter may go to an address now, and when to
// ask again. The address has no limit, because strangers would use it up: its
// letters only come more slowly. A network has one for the day. After that it
// gets a letter only when the last one has expired, so a customer who shares it
// with a stranger always has a link that works or can ask for one.
func (s *WalletAuth) asked(ctx context.Context, f *Facts, who subject) (walletauth.Refusal, time.Time, error) {
	network := who.pairs[2]
	if network.current == nil {
		network = who.pairs[0]
	}
	mine := counter{network, guardAsked, s.rules.Letters, walletauth.Day}
	// This one is never reached. It only tells how many there were.
	total := counter{who.email, guardForgot + daily, 1 << 30, walletauth.Day}
	locked, own, err := s.tally(ctx, f, who, mine)
	if err != nil {
		return granted, time.Time{}, err
	}
	_, all, err := s.tally(ctx, f, who, total)
	if err != nil {
		return granted, time.Time{}, err
	}
	n, spent := int(all.Failures), !locked.IsZero()
	gap := s.rules.Gap(n, own.Failures == 1)
	if spent {
		gap = s.rules.Link
	}
	ends, taken, err := s.turnAfter(ctx, f, guardForgot, who.email, gap)
	if err != nil {
		return granted, ends, err
	}
	last := ends.Add(-gap)
	// On the next day this network asks for the first time again. That may come
	// before the last letter expires.
	used := func(n int) time.Time {
		expired, renewed := last.Add(s.rules.Link), latest(moment(own.Ends), last.Add(s.rules.Gap(n, true)))
		if renewed.Before(expired) {
			return renewed
		}
		return expired
	}
	switch {
	case taken && own.Failures < int32(s.rules.Letters):
		return granted, last.Add(s.rules.Gap(n+1, false)), nil
	case taken:
		return granted, used(n + 1), nil
	case spent:
		return walletauth.Limited(used(n)), ends, s.giveBack(ctx, f, false, []counter{total})
	}
	return walletauth.Limited(ends), ends, s.giveBack(ctx, f, false, []counter{mine, total})
}

func (s *WalletAuth) Forget(ctx context.Context, from walletauth.Origin, email ports.Secret, device []byte, letter walletauth.Writer) (time.Time, error) {
	var again time.Time
	who := s.about(from, email)
	err := s.decide(ctx, "forget", func(f *Facts) (walletauth.Refusal, error) {
		locked, err := s.countAll(ctx, f, who, s.peers(who, nil))
		if err != nil || !locked.IsZero() {
			return walletauth.Limited(locked), err
		}
		known, err := f.q.KnownWalletDevice(ctx, db.KnownWalletDeviceParams{EntityID: s.entity, DeviceHash: device, Digests: who.email.all})
		if err != nil {
			return granted, err
		}
		if known {
			ends, taken, err := s.turn(ctx, f, guardForgot, who.email)
			if err != nil || !taken {
				return walletauth.Limited(ends), err
			}
			again = ends
		} else {
			refusal, ends, err := s.asked(ctx, f, who)
			if err != nil || refusal != granted {
				return refusal, err
			}
			again = ends
		}
		uid, err := f.q.WalletAddressTaken(ctx, db.WalletAddressTakenParams{EntityID: s.entity, Digests: who.email.all})
		if err != nil {
			return granted, err
		}
		if uid == "" {
			return granted, s.log(ctx, f, who, "", "FORGOT", "NO_USER")
		}
		owner, err := s.evidence(ctx, f, uid)
		if err != nil {
			return granted, err
		}
		if owner.Disabled {
			return granted, s.log(ctx, f, who, uid, "FORGOT", "DISABLED")
		}
		if err = s.send(ctx, f, uid, letter(owner.Email, owner.Locale)); err != nil {
			return granted, err
		}
		return granted, s.log(ctx, f, who, uid, "FORGOT", "")
	})
	return again, err
}

func (s *WalletAuth) Redeem(ctx context.Context, token []byte, purpose string) (walletauth.Challenge, error) {
	var out walletauth.Challenge
	err := s.decide(ctx, "redeem", func(f *Facts) (walletauth.Refusal, error) {
		uid, err := f.q.LiveWalletToken(ctx, db.LiveWalletTokenParams{EntityID: s.entity, TokenHash: token, Purpose: purpose})
		if err != nil {
			return granted, err
		}
		if uid == "" {
			return walletauth.ErrToken, nil
		}
		out, err = s.evidence(ctx, f, uid)
		return granted, err
	})
	return out, err
}

func (s *WalletAuth) Apply(ctx context.Context, from walletauth.Origin, c walletauth.Challenge, in walletauth.Change) (walletauth.Session, error) {
	var out walletauth.Session
	who := s.about(from, c.Email)
	err := s.decide(ctx, "apply", func(f *Facts) (walletauth.Refusal, error) {
		refusal, err := s.hold(ctx, f, who, c, in.Kind)
		if in.Token != nil && refusal == walletauth.ErrConflict {
			refusal = walletauth.ErrToken // The change has ended every link as well.
		}
		if err != nil || refusal != granted {
			return refusal, err
		}
		if in.Token != nil {
			if refusal, err = s.accept(ctx, f, who, c, in); err != nil || refusal != granted {
				return refusal, err
			}
		}
		if in.Factor != "" {
			if refusal, err = s.bind(ctx, f, who, c, in); err != nil || refusal != granted {
				return refusal, err
			}
		}
		next := db.MoveWalletUserParams{EntityID: s.entity, Uid: c.UID}
		if in.Login != nil {
			next.LoginRevision = pgtype.Int8{Int64: c.Login + 1, Valid: true}
			if err = s.password(ctx, f, c.UID, c.Login+1, *in.Login); err != nil {
				return granted, err
			}
		}
		if in.Fund != nil {
			if next.FundRevision, err = s.funds(ctx, f, c.UID, *in.Fund); err != nil {
				return granted, err
			}
		}
		revision, err := f.q.MoveWalletUser(ctx, next)
		if err != nil {
			return granted, err
		}
		if err = s.calm(ctx, f, c.UID, in.Cooldown); err != nil {
			return granted, err
		}
		if err = s.log(ctx, f, who, c.UID, in.Kind, ""); err != nil {
			return granted, err
		}
		out, err = s.admit(ctx, f, c.UID, revision, in.Next)
		return granted, err
	})
	return out, err
}

func (s *WalletAuth) funds(ctx context.Context, f *Facts, uid string, c walletauth.Credential) (pgtype.Int8, error) {
	revision, err := f.q.AddWalletFundPassword(ctx, db.AddWalletFundPasswordParams{EntityID: s.entity, Uid: uid, MemoryKib: c.MemoryKiB, Iterations: c.Iterations,
		Parallelism: c.Parallelism, Salt: c.Salt, PasswordHash: c.Hash})
	return pgtype.Int8{Int64: revision, Valid: true}, err
}

// accept uses the link of a reset. It went to the address, so that is verified.
func (s *WalletAuth) accept(ctx context.Context, f *Facts, who subject, c walletauth.Challenge, in walletauth.Change) (walletauth.Refusal, error) {
	used, err := f.q.UseWalletToken(ctx, db.UseWalletTokenParams{TokenHash: in.Token, Uid: c.UID, Purpose: walletauth.ResetPassword.Purpose, IdentityRevision: c.Identity})
	if err != nil {
		return granted, err
	}
	if used == 0 {
		return walletauth.ErrToken, s.log(ctx, f, who, c.UID, in.Kind, "TOKEN_INVALID")
	}
	if c.Verified {
		return granted, nil
	}
	return granted, f.q.VerifyWalletAddress(ctx, db.VerifyWalletAddressParams{EntityID: s.entity, Uid: c.UID})
}

// bind replaces the authenticator. The new one must still be the one that was
// shown last, and in time.
func (s *WalletAuth) bind(ctx context.Context, f *Facts, who subject, c walletauth.Challenge, in walletauth.Change) (walletauth.Refusal, error) {
	live, err := f.q.WalletEnrolment(ctx, db.WalletEnrolmentParams{EntityID: s.entity, Uid: c.UID, EnrolUs: micros(s.rules.Enrol)})
	if err != nil {
		return granted, err
	}
	if live != in.Factor {
		return walletauth.ErrConflict, s.log(ctx, f, who, c.UID, in.Kind, "ENROLMENT_OVER")
	}
	if err = f.q.RetireWalletFactor(ctx, db.RetireWalletFactorParams{EntityID: s.entity, Uid: c.UID}); err != nil {
		return granted, err
	}
	return granted, f.q.ActivateWalletFactor(ctx, db.ActivateWalletFactorParams{EntityID: s.entity, Uid: c.UID, FactorID: in.Factor, Step: in.Step})
}

func (s *WalletAuth) Enroll(ctx context.Context, from walletauth.Origin, c walletauth.Challenge, next walletauth.Factor) (time.Time, error) {
	var ends time.Time
	const kind = "TOTP_ENROL"
	who := s.about(from, c.Email)
	err := s.decide(ctx, "enroll", func(f *Facts) (walletauth.Refusal, error) {
		refusal, err := s.hold(ctx, f, who, c, kind)
		if err != nil || refusal != granted {
			return refusal, err
		}
		if err = f.q.DropWalletEnrolment(ctx, db.DropWalletEnrolmentParams{EntityID: s.entity, Uid: c.UID}); err != nil {
			return granted, err
		}
		until, err := f.q.AddWalletFactor(ctx, db.AddWalletFactorParams{EntityID: s.entity, Uid: c.UID, FactorID: next.ID, KeyVersion: s.vault.current,
			SecretCipher: s.vault.seal(s.seed(c.UID, next.ID), []byte(next.Seed.Reveal())), EnrolUs: micros(s.rules.Enrol)})
		if err != nil {
			return granted, err
		}
		ends = moment(until)
		return granted, s.log(ctx, f, who, c.UID, kind, "")
	})
	return ends, err
}

func (s *WalletAuth) SetLocale(ctx context.Context, uid, locale string) error {
	return s.decide(ctx, "locale", func(f *Facts) (walletauth.Refusal, error) {
		return granted, f.q.SetWalletLocale(ctx, db.SetWalletLocaleParams{EntityID: s.entity, Uid: uid, Locale: locale})
	})
}

func (s *WalletAuth) change(ctx context.Context, f *Facts, uid string) (walletauth.EmailChange, walletauth.Refusal, error) {
	row, err := f.q.WalletEmailChange(ctx, db.WalletEmailChangeParams{EntityID: s.entity, Uid: uid, GapUs: micros(s.rules.Resend)})
	if errors.Is(err, pgx.ErrNoRows) {
		return walletauth.EmailChange{}, walletauth.ErrMissing, nil
	}
	if err != nil {
		return walletauth.EmailChange{}, granted, err
	}
	// A change that is over may outlive its key. Then nobody can show it any more.
	if _, gone := s.vault.key(row.NewEmailKeyVersion); gone != nil && row.Status != "PENDING" {
		return walletauth.EmailChange{}, walletauth.ErrMissing, nil
	}
	email, err := s.vault.unseal(row.NewEmailKeyVersion, s.address(uid), row.NewEmailCipher)
	return walletauth.EmailChange{ID: row.ChangeID, Status: row.Status, Email: ports.NewSecret(string(email)), OldRequired: row.OldRequired, OldConfirmed: row.OldConfirmed,
		NewConfirmed: row.NewConfirmed, ExpiresAt: moment(row.ExpiresAt), ResendAt: moment(row.ResendAt)}, granted, err
}

func (s *WalletAuth) EmailChange(ctx context.Context, uid string) (walletauth.EmailChange, error) {
	var out walletauth.EmailChange
	err := s.decide(ctx, "read change", func(f *Facts) (refusal walletauth.Refusal, err error) {
		out, refusal, err = s.change(ctx, f, uid)
		return refusal, err
	})
	return out, err
}

// Propose limits the letters twice: one change a minute for the customer, and
// one letter a minute to an address that somebody else has typed.
func (s *WalletAuth) Propose(ctx context.Context, from walletauth.Origin, c walletauth.Challenge, in walletauth.Proposal) (walletauth.EmailChange, error) {
	var out walletauth.EmailChange
	const kind = "EMAIL_CHANGE"
	who, next := s.about(from, c.Email), s.about(from, in.Email)
	mine := s.vault.digests(func(key []byte) []byte { return keyed(key, "change", s.entity, c.UID) })
	err := s.decide(ctx, "propose", func(f *Facts) (walletauth.Refusal, error) {
		turns := []struct {
			kind string
			digests
		}{{guardMail, mine}, {guardSignup, next.email}}
		for _, t := range turns {
			ends, taken, err := s.turn(ctx, f, t.kind, t.digests)
			if err != nil || !taken {
				return walletauth.Limited(ends), err
			}
		}
		readable, err := s.readable(ctx, f)
		if err != nil {
			return granted, err
		}
		if !readable {
			for _, t := range turns {
				if err = f.q.ReturnWalletTurn(ctx, db.ReturnWalletTurnParams{EntityID: s.entity, Kind: t.kind, Digests: t.all}); err != nil {
					return granted, err
				}
			}
			return walletauth.ErrUnavailable, s.log(ctx, f, who, c.UID, kind, "UNKNOWN_KEY")
		}
		refusal, err := s.hold(ctx, f, who, c, kind)
		if err != nil || refusal != granted {
			return refusal, err
		}
		if _, err = f.q.CloseWalletEmailChange(ctx, db.CloseWalletEmailChangeParams{EntityID: s.entity, Uid: c.UID}); err != nil {
			return granted, err
		}
		if err = f.q.AddWalletEmailChange(ctx, db.AddWalletEmailChangeParams{EntityID: s.entity, Uid: c.UID, ChangeID: in.ID, KeyVersion: s.vault.current,
			NewEmailCipher: s.vault.seal(s.address(c.UID), []byte(in.Email.Reveal())), Digests: next.email.all, Versions: next.email.keys, NewEmailMasked: authn.MaskEmail(in.Email.Reveal()), LifeUs: micros(s.rules.Link)}); err != nil {
			return granted, err
		}
		if c.Verified {
			if err = s.side(ctx, f, c.UID, in.ID, true, in.Leave); err != nil {
				return granted, err
			}
		}
		taken, err := f.q.WalletAddressTaken(ctx, db.WalletAddressTakenParams{EntityID: s.entity, Digests: next.email.all})
		if err != nil {
			return granted, err
		}
		reason := ""
		if taken == "" {
			err = s.side(ctx, f, c.UID, in.ID, false, in.Enter)
		} else {
			reason = "EMAIL_TAKEN"
			err = s.notify(ctx, f, who, next.email, taken, in.Notice)
		}
		if err != nil {
			return granted, err
		}
		if err = s.log(ctx, f, who, c.UID, kind, reason); err != nil {
			return granted, err
		}
		out, refusal, err = s.change(ctx, f, c.UID)
		return refusal, err
	})
	return out, err
}

func (s *WalletAuth) side(ctx context.Context, f *Facts, uid, change string, old bool, link walletauth.Link) error {
	if err := f.q.AddWalletChangeToken(ctx, db.AddWalletChangeTokenParams{EntityID: s.entity, ChangeID: change, OldSide: old, TokenHash: link.Digest}); err != nil {
		return err
	}
	return f.q.AddWalletMail(ctx, s.letter(uid, link))
}

// Cancel answers with the state of the change, also if it was over before.
func (s *WalletAuth) Cancel(ctx context.Context, from walletauth.Origin, uid string) (walletauth.EmailChange, error) {
	var out walletauth.EmailChange
	who := s.about(from, ports.Secret{})
	err := s.decide(ctx, "cancel", func(f *Facts) (walletauth.Refusal, error) {
		if _, err := f.q.LockWalletUser(ctx, db.LockWalletUserParams{EntityID: s.entity, Uid: uid}); err != nil {
			return granted, err
		}
		closed, err := f.q.CloseWalletEmailChange(ctx, db.CloseWalletEmailChangeParams{EntityID: s.entity, Uid: uid})
		if err == nil && closed > 0 {
			err = s.log(ctx, f, who, uid, "EMAIL_CHANGE_CANCEL", "")
		}
		if err != nil {
			return granted, err
		}
		var refusal walletauth.Refusal
		out, refusal, err = s.change(ctx, f, uid)
		return refusal, err
	})
	return out, err
}

// Confirm takes the lock on the addresses before the one on the customer, as the
// registration does.
func (s *WalletAuth) Confirm(ctx context.Context, from walletauth.Origin, session walletauth.Session, token, device []byte) (walletauth.EmailChange, error) {
	var out walletauth.EmailChange
	const kind = "EMAIL_CONFIRM"
	who := s.about(from, session.Email)
	err := s.decide(ctx, "confirm", func(f *Facts) (walletauth.Refusal, error) {
		link, err := f.q.WalletChangeOfLink(ctx, db.WalletChangeOfLinkParams{EntityID: s.entity, TokenHash: token})
		if errors.Is(err, pgx.ErrNoRows) {
			return walletauth.ErrToken, nil
		}
		if err != nil {
			return granted, err
		}
		if link.Uid != session.UID {
			return walletauth.ErrUnauthenticated, s.log(ctx, f, who, link.Uid, kind, "OTHER_CUSTOMER")
		}
		readable, err := s.readable(ctx, f)
		if err != nil {
			return granted, err
		}
		if !readable {
			return walletauth.ErrUnavailable, s.log(ctx, f, who, link.Uid, kind, "UNKNOWN_KEY")
		}
		user, err := f.q.LockWalletUser(ctx, db.LockWalletUserParams{EntityID: s.entity, Uid: link.Uid})
		if err != nil {
			return granted, err
		}
		var used int64
		if user.Status == "ACTIVE" {
			used, err = f.q.UseWalletToken(ctx, db.UseWalletTokenParams{TokenHash: token, Uid: link.Uid, Purpose: walletauth.EnterAddress.Purpose, IdentityRevision: user.IdentityRevision})
		}
		if err != nil {
			return granted, err
		}
		if used == 0 {
			return walletauth.ErrToken, s.log(ctx, f, who, link.Uid, kind, "TOKEN_INVALID")
		}
		var complete bool
		if link.OldSide {
			complete, err = f.q.ConfirmWalletOldAddress(ctx, db.ConfirmWalletOldAddressParams{EntityID: s.entity, ChangeID: link.ChangeID})
		} else {
			complete, err = f.q.ConfirmWalletNewAddress(ctx, db.ConfirmWalletNewAddressParams{EntityID: s.entity, ChangeID: link.ChangeID})
		}
		if err != nil {
			return granted, err
		}
		if err = s.log(ctx, f, who, link.Uid, kind, ""); err != nil {
			return granted, err
		}
		var refusal walletauth.Refusal
		if out, refusal, err = s.change(ctx, f, link.Uid); err != nil || refusal != granted || !complete {
			return refusal, err
		}
		if refusal, err = s.move(ctx, f, who, link.Uid, out, user.IdentityRevision+1, device); err != nil || refusal != granted {
			return refusal, err
		}
		out, refusal, err = s.change(ctx, f, link.Uid)
		return refusal, err
	})
	return out, err
}

// move gives the customer the new address, unless somebody has registered it
// since the change began.
func (s *WalletAuth) move(ctx context.Context, f *Facts, who subject, uid string, to walletauth.EmailChange, revision int64, device []byte) (walletauth.Refusal, error) {
	const kind = "EMAIL_CHANGED"
	taken, err := f.q.WalletAddressTaken(ctx, db.WalletAddressTakenParams{EntityID: s.entity, Digests: s.about(who.from, to.Email).email.all})
	if err != nil {
		return granted, err
	}
	if taken != "" {
		if _, err = f.q.CloseWalletEmailChange(ctx, db.CloseWalletEmailChangeParams{EntityID: s.entity, Uid: uid}); err != nil {
			return granted, err
		}
		return walletauth.ErrTaken, s.log(ctx, f, who, uid, kind, "EMAIL_TAKEN")
	}
	if err = f.q.CompleteWalletChange(ctx, db.CompleteWalletChangeParams{EntityID: s.entity, ChangeID: to.ID}); err != nil {
		return granted, err
	}
	if err = f.q.MoveWalletAddress(ctx, db.MoveWalletAddressParams{EntityID: s.entity, ChangeID: to.ID}); err != nil {
		return granted, err
	}
	if err = s.calm(ctx, f, uid, kind); err != nil {
		return granted, err
	}
	if err = s.log(ctx, f, who, uid, kind, ""); err != nil {
		return granted, err
	}
	_, err = s.admit(ctx, f, uid, revision, walletauth.Entry{Device: device})
	return granted, err
}
