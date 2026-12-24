package postgres

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// WalletAuth implements walletauth.Store for one legal entity. Lock order: the
// counters (source, pair, address), the address, the user, then sessions and
// links of the user.
type WalletAuth struct {
	store  *Store
	entity string
	vault  *Vault
	rules  walletauth.Rules
}

const (
	purposeVerify = "VERIFY_EMAIL"
	guardPeer     = "IP"
	guardPair     = "PAIR"
	guardEmail    = "EMAIL"
	guardSignup   = "SIGNUP"
	guardMail     = "MAIL"
	mailAttempts  = 5
)

func NewWalletAuth(store *Store, entity string, vault *Vault, rules walletauth.Rules) (*WalletAuth, error) {
	if !vault.usable() {
		return nil, ErrVaultKeys
	}
	if store == nil || !identifier.MatchString(entity) || !rules.Valid() {
		return nil, ErrInvalid
	}
	return &WalletAuth{store, entity, vault, rules}, nil
}

// digests are one value under every key in use. New rows take the current one.
type digests struct {
	current []byte
	version int32
	all     [][]byte
}

func (v *Vault) digests(parts func(key []byte) []byte) digests {
	d := digests{version: v.current}
	for version, k := range v.keys {
		sum := parts(k.digest)
		d.all = append(d.all, sum)
		if version == v.current {
			d.current = sum
		}
	}
	return d
}

// subject names who a request is about and where it came from, by digests only.
type subject struct {
	from                walletauth.Origin
	email, source, pair digests
}

// source folds what one person controls: an IPv6 customer has a whole /64.
func source(address string) string {
	ip, err := netip.ParseAddr(address)
	if err != nil || ip.Unmap().Is4() {
		return address
	}
	return netip.PrefixFrom(ip.WithZone(""), 64).Masked().String()
}

func (s *WalletAuth) about(from walletauth.Origin, email ports.Secret) subject {
	who, peer := subject{from: from}, source(from.Address)
	who.source = s.vault.digests(func(key []byte) []byte { return keyed(key, "source", peer) })
	if email != (ports.Secret{}) {
		who.email = s.vault.digests(func(key []byte) []byte {
			// The contract has checked the address. A key always fits.
			digest, _ := authn.EmailDigest(key, email.Reveal())
			return digest
		})
		who.pair = s.vault.digests(func(key []byte) []byte {
			digest, _ := authn.EmailDigest(key, email.Reveal())
			return keyed(key, "pair", string(digest), peer)
		})
	}
	return who
}

func micros(d time.Duration) int64 { return d.Microseconds() }

// decide commits also when the answer is a refusal, because the counters and
// the security log have to stay. Nothing leaves the transaction before that.
func (s *WalletAuth) decide(ctx context.Context, do func(*Facts) (walletauth.Refusal, error)) error {
	var out walletauth.Refusal
	err := s.store.repeat(ctx, false, func(f *Facts) (err error) {
		out, err = do(f)
		return err
	})
	switch {
	case errors.Is(err, ErrCommitUnknown):
		return walletauth.ErrUnknown
	case err != nil:
		return walletauth.ErrUnavailable
	case out.Code != "":
		return out
	}
	return nil
}

var granted = walletauth.Refusal{}

func (s *WalletAuth) log(ctx context.Context, f *Facts, who subject, uid, kind, reason string) error {
	return f.q.AddWalletEvent(ctx, db.AddWalletEventParams{EntityID: s.entity, Uid: uid, Kind: kind, ReasonCode: reason, RequestID: who.from.RequestID,
		EmailHmac: who.email.current, EmailHmacKeyVersion: pgtype.Int4{Int32: who.email.version, Valid: who.email.current != nil},
		IpHmac: who.source.current, IpHmacKeyVersion: pgtype.Int4{Int32: who.source.version, Valid: true}})
}

// count adds one attempt and reports a lock that is running or that it starts.
func (s *WalletAuth) count(ctx context.Context, f *Facts, who subject, kind string, d digests, allowed int) (time.Time, error) {
	if err := f.q.PrepareWalletGuard(ctx, db.PrepareWalletGuardParams{EntityID: s.entity, Kind: kind, SubjectHmac: d.current, KeyVersion: d.version, Digests: d.all}); err != nil {
		return time.Time{}, err
	}
	row, err := f.q.CountWalletAttempt(ctx, db.CountWalletAttemptParams{EntityID: s.entity, Kind: kind, Digests: d.all, Allowed: int32(allowed), WindowUs: micros(s.rules.Window)})
	if err != nil {
		return time.Time{}, err
	}
	if row.Began {
		err = s.log(ctx, f, who, "", "LOCK", kind)
	}
	if row.LockedUntil.Time.Unix() == 0 {
		return time.Time{}, err
	}
	return moment(row.LockedUntil), err
}

// turn lets one letter pass per interval and says when the next one may follow.
func (s *WalletAuth) turn(ctx context.Context, f *Facts, kind string, d digests) (time.Time, bool, error) {
	if err := f.q.PrepareWalletGuard(ctx, db.PrepareWalletGuardParams{EntityID: s.entity, Kind: kind, SubjectHmac: d.current, KeyVersion: d.version, Digests: d.all}); err != nil {
		return time.Time{}, false, err
	}
	taken, err := f.q.TakeWalletTurn(ctx, db.TakeWalletTurnParams{EntityID: s.entity, Kind: kind, Digests: d.all, GapUs: micros(s.rules.Resend)})
	if err != nil {
		return time.Time{}, false, err
	}
	ends, err := f.q.WalletTurnEnds(ctx, db.WalletTurnEndsParams{EntityID: s.entity, Kind: kind, Digests: d.all, GapUs: micros(s.rules.Resend)})
	return moment(ends), taken > 0, err
}

func (s *WalletAuth) Admit(ctx context.Context, from walletauth.Origin, email ports.Secret) (time.Time, error) {
	var again time.Time
	who := s.about(from, email)
	err := s.decide(ctx, func(f *Facts) (walletauth.Refusal, error) {
		locked, err := s.count(ctx, f, who, guardPeer, who.source, s.rules.Peer)
		if err != nil || !locked.IsZero() {
			return walletauth.Limited(locked), err
		}
		ends, taken, err := s.turn(ctx, f, guardSignup, who.email)
		if err != nil || !taken {
			return walletauth.Limited(ends), err
		}
		again = ends
		return granted, nil
	})
	return again, err
}

func (s *WalletAuth) address(uid string) []byte {
	return []byte(ports.Canonical("wallet", "email", s.entity, uid).Reveal())
}

// Register keeps the answer to itself: a taken address is seen in the log only.
func (s *WalletAuth) Register(ctx context.Context, from walletauth.Origin, in walletauth.NewUser) error {
	who := s.about(from, in.Email)
	return s.decide(ctx, func(f *Facts) (walletauth.Refusal, error) {
		if err := f.q.LockWalletAddress(ctx, who.email.all); err != nil {
			return granted, err
		}
		taken, err := f.q.WalletAddressTaken(ctx, db.WalletAddressTakenParams{EntityID: s.entity, Digests: who.email.all})
		if err != nil {
			return granted, err
		}
		if taken != "" {
			return granted, s.log(ctx, f, who, taken, "REGISTER", "EMAIL_TAKEN")
		}
		c := in.Credential
		if err = f.q.AddWalletUser(ctx, db.AddWalletUserParams{EntityID: s.entity, Uid: in.UID, Locale: in.Locale, KeyVersion: s.vault.current,
			EmailCipher: s.vault.seal(s.address(in.UID), []byte(in.Email.Reveal())), EmailHmac: who.email.current}); err != nil {
			return granted, err
		}
		if err = f.q.AddWalletCredential(ctx, db.AddWalletCredentialParams{EntityID: s.entity, Uid: in.UID, Revision: 1, MemoryKib: c.MemoryKiB, Iterations: c.Iterations,
			Parallelism: c.Parallelism, Salt: c.Salt, PasswordHash: c.Hash}); err != nil {
			return granted, err
		}
		if _, _, err = s.turn(ctx, f, guardMail, who.email); err != nil {
			return granted, err
		}
		if err = s.send(ctx, f, in.UID, purposeVerify, in.Link); err != nil {
			return granted, err
		}
		return granted, s.log(ctx, f, who, in.UID, "REGISTER", "")
	})
}

// send stores the link and its letter together. Whoever repeats the letter
// later repeats this one.
func (s *WalletAuth) send(ctx context.Context, f *Facts, uid, purpose string, link walletauth.Link) error {
	if err := f.q.AddWalletToken(ctx, db.AddWalletTokenParams{EntityID: s.entity, Uid: uid, Purpose: purpose, TokenHash: link.Digest, LifeUs: micros(s.rules.Link)}); err != nil {
		return err
	}
	return f.q.AddWalletMail(ctx, s.letter(uid, link))
}

func (s *WalletAuth) Challenge(ctx context.Context, from walletauth.Origin, email ports.Secret) (walletauth.Challenge, error) {
	var out walletauth.Challenge
	who := s.about(from, email)
	err := s.decide(ctx, func(f *Facts) (walletauth.Refusal, error) {
		locked, err := s.count(ctx, f, who, guardPeer, who.source, s.rules.Peer)
		if err != nil || !locked.IsZero() {
			return walletauth.Limited(locked), err
		}
		if locked, err = s.count(ctx, f, who, guardPair, who.pair, s.rules.Pair); err != nil || !locked.IsZero() {
			return walletauth.Locked(locked), err
		}
		if locked, err = s.count(ctx, f, who, guardEmail, who.email, s.rules.Email); err != nil {
			return granted, err
		}
		row, err := f.q.FindWalletUser(ctx, db.FindWalletUserParams{EntityID: s.entity, Digests: who.email.all, Sources: who.source.all, FamiliarUs: micros(s.rules.Familiar)})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return granted, err
		}
		// Others can lock an address, but not for a source that its customer uses.
		if !locked.IsZero() && !row.Familiar {
			return walletauth.Locked(locked), nil
		}
		out = walletauth.Challenge{UID: row.Uid, Login: row.LoginRevision, Identity: row.IdentityRevision, Disabled: row.Status == "DISABLED", TwoFactor: row.TwoFactor,
			Credential: walletauth.Credential{Salt: row.Salt, Hash: row.PasswordHash, MemoryKiB: row.MemoryKib, Iterations: row.Iterations, Parallelism: row.Parallelism}}
		return granted, nil
	})
	return out, err
}

func (s *WalletAuth) Reject(ctx context.Context, from walletauth.Origin, email ports.Secret, uid, reason string) error {
	who := s.about(from, email)
	return s.decide(ctx, func(f *Facts) (walletauth.Refusal, error) {
		return granted, s.log(ctx, f, who, uid, "SIGN_IN", reason)
	})
}

// Open locks the user before it compares. A password that was changed while the
// old one was being checked has changed both revisions.
func (s *WalletAuth) Open(ctx context.Context, from walletauth.Origin, email ports.Secret, c walletauth.Challenge, e walletauth.Entry) (walletauth.Session, error) {
	var out walletauth.Session
	who := s.about(from, email)
	life := s.rules.Full
	if e.Scope == walletauth.ScopeRecovery {
		life = s.rules.Rescue
	}
	err := s.decide(ctx, func(f *Facts) (walletauth.Refusal, error) {
		for _, g := range []struct {
			kind string
			digests
		}{{guardPeer, who.source}, {guardPair, who.pair}, {guardEmail, who.email}} {
			if err := f.q.ReturnWalletAttempt(ctx, db.ReturnWalletAttemptParams{EntityID: s.entity, Kind: g.kind, Digests: g.all}); err != nil {
				return granted, err
			}
		}
		user, err := f.q.LockWalletUser(ctx, db.LockWalletUserParams{EntityID: s.entity, Uid: c.UID})
		if err != nil {
			return granted, err
		}
		if user.Status != "ACTIVE" || user.LoginRevision != c.Login || user.IdentityRevision != c.Identity {
			return walletauth.ErrCredentials, s.log(ctx, f, who, c.UID, "SIGN_IN", "CHANGED")
		}
		if err = f.q.AddWalletSession(ctx, db.AddWalletSessionParams{EntityID: s.entity, Uid: c.UID, SessionHash: e.Digest, CsrfHash: e.CSRF, Scope: e.Scope,
			IdentityRevision: user.IdentityRevision, LifeUs: micros(life)}); err != nil {
			return granted, err
		}
		if err = s.log(ctx, f, who, c.UID, "SIGN_IN", ""); err != nil {
			return granted, err
		}
		out, _, err = s.session(ctx, f, e)
		return granted, err
	})
	return out, err
}

func (s *WalletAuth) session(ctx context.Context, f *Facts, e walletauth.Entry) (walletauth.Session, bool, error) {
	row, err := f.q.ReadWalletSession(ctx, db.ReadWalletSessionParams{EntityID: s.entity, SessionHash: e.Digest, CsrfHash: e.CSRF, IdleUs: micros(s.rules.Idle)})
	if err != nil {
		return walletauth.Session{}, false, err
	}
	email, err := s.vault.unseal(row.EmailKeyVersion, s.address(row.Uid), row.EmailCipher)
	if err != nil {
		return walletauth.Session{}, false, err
	}
	return walletauth.Session{UID: row.Uid, Locale: row.Locale, Scope: row.Scope, KYC: row.KycStatus, Email: ports.NewSecret(string(email)), Revision: row.IdentityRevision,
		Verified: row.Verified, FundPassword: row.FundPassword, TwoFactor: row.TwoFactor,
		RegisteredAt: moment(row.RegisteredAt), ExpiresAt: moment(row.ExpiresAt), CooldownUntil: moment(row.CooldownUntil)}, row.Unseen, nil
}

func (s *WalletAuth) Read(ctx context.Context, e walletauth.Entry) (walletauth.Session, error) {
	var out walletauth.Session
	err := s.decide(ctx, func(f *Facts) (walletauth.Refusal, error) {
		found, unseen, err := s.session(ctx, f, e)
		if errors.Is(err, pgx.ErrNoRows) {
			return walletauth.ErrUnauthenticated, nil
		}
		if err == nil && unseen {
			err = f.q.TouchWalletSession(ctx, e.Digest)
		}
		out = found
		return granted, err
	})
	return out, err
}

func (s *WalletAuth) Renew(ctx context.Context, from walletauth.Origin, old, next walletauth.Entry) (walletauth.Session, error) {
	var out walletauth.Session
	who := s.about(from, ports.Secret{})
	err := s.decide(ctx, func(f *Facts) (walletauth.Refusal, error) {
		live, _, err := s.session(ctx, f, old)
		if errors.Is(err, pgx.ErrNoRows) {
			return walletauth.ErrUnauthenticated, nil
		}
		if err != nil {
			return granted, err
		}
		if _, err = f.q.LockWalletUser(ctx, db.LockWalletUserParams{EntityID: s.entity, Uid: live.UID}); err != nil {
			return granted, err
		}
		ended, err := f.q.RevokeWalletSession(ctx, db.RevokeWalletSessionParams{EntityID: s.entity, SessionHash: old.Digest, CsrfHash: old.CSRF})
		if err != nil {
			return granted, err
		}
		if ended == "" {
			return walletauth.ErrUnauthenticated, nil
		}
		// The table refuses an identity that is no longer the current one.
		if err = f.q.AddWalletSession(ctx, db.AddWalletSessionParams{EntityID: s.entity, Uid: live.UID, SessionHash: next.Digest, CsrfHash: next.CSRF, Scope: live.Scope,
			IdentityRevision: live.Revision, ExpiresAt: stamp(live.ExpiresAt)}); err != nil {
			return granted, err
		}
		if err = s.log(ctx, f, who, live.UID, "RENEW", ""); err != nil {
			return granted, err
		}
		out, _, err = s.session(ctx, f, next)
		return granted, err
	})
	return out, err
}

func (s *WalletAuth) Close(ctx context.Context, from walletauth.Origin, e walletauth.Entry) error {
	who := s.about(from, ports.Secret{})
	return s.decide(ctx, func(f *Facts) (walletauth.Refusal, error) {
		uid, err := f.q.RevokeWalletSession(ctx, db.RevokeWalletSessionParams{EntityID: s.entity, SessionHash: e.Digest, CsrfHash: e.CSRF})
		if err != nil || uid == "" {
			return granted, err
		}
		return granted, s.log(ctx, f, who, uid, "SIGN_OUT", "")
	})
}

func (s *WalletAuth) Verify(ctx context.Context, from walletauth.Origin, token []byte) error {
	who := s.about(from, ports.Secret{})
	return s.decide(ctx, func(f *Facts) (walletauth.Refusal, error) {
		uid, err := f.q.WalletTokenOwner(ctx, db.WalletTokenOwnerParams{EntityID: s.entity, TokenHash: token, Purpose: purposeVerify})
		if err != nil {
			return granted, err
		}
		if uid == "" {
			return walletauth.ErrToken, nil
		}
		user, err := f.q.LockWalletUser(ctx, db.LockWalletUserParams{EntityID: s.entity, Uid: uid})
		if err != nil {
			return granted, err
		}
		var used int64
		if user.Status == "ACTIVE" && !user.Verified {
			used, err = f.q.UseWalletToken(ctx, db.UseWalletTokenParams{TokenHash: token, Purpose: purposeVerify, IdentityRevision: user.IdentityRevision})
		}
		if err != nil {
			return granted, err
		}
		if used == 0 {
			return walletauth.ErrToken, s.log(ctx, f, who, uid, "EMAIL_VERIFY", "TOKEN_INVALID")
		}
		if err = f.q.VerifyWalletAddress(ctx, db.VerifyWalletAddressParams{EntityID: s.entity, Uid: uid}); err != nil {
			return granted, err
		}
		if err = f.q.VoidWalletTokens(ctx, db.VoidWalletTokensParams{EntityID: s.entity, Uid: uid, Purpose: purposeVerify}); err != nil {
			return granted, err
		}
		return granted, s.log(ctx, f, who, uid, "EMAIL_VERIFY", "")
	})
}

func (s *WalletAuth) Invite(ctx context.Context, from walletauth.Origin, to walletauth.Session, link walletauth.Link) (time.Time, error) {
	var again time.Time
	who := s.about(from, to.Email)
	err := s.decide(ctx, func(f *Facts) (walletauth.Refusal, error) {
		ends, taken, err := s.turn(ctx, f, guardMail, who.email)
		if err != nil || !taken {
			return walletauth.Limited(ends), err
		}
		user, err := f.q.LockWalletUser(ctx, db.LockWalletUserParams{EntityID: s.entity, Uid: to.UID})
		if err != nil {
			return granted, err
		}
		if user.Status != "ACTIVE" || user.IdentityRevision != to.Revision {
			return walletauth.ErrUnauthenticated, nil
		}
		if user.Verified {
			return walletauth.ErrConflict, nil
		}
		again = ends
		if err = s.send(ctx, f, to.UID, purposeVerify, link); err != nil {
			return granted, err
		}
		return granted, s.log(ctx, f, who, to.UID, "EMAIL_INVITE", "")
	})
	return again, err
}
