package postgres

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// WalletAuth implements walletauth.Store for one legal entity. Lock order: the
// counters (source, pair, address), the address, the user, then sessions and
// links of the user. The counters of the payout targets belong to one user and to
// nobody else's request, so they come after the user. A request that needs both
// kinds counts the shared ones in a transaction of their own.
type WalletAuth struct {
	kycDesk
	store *Store
	vault *Vault
	rules walletauth.Rules
}

const (
	guardPeer    = "IP"
	guardPair    = "PAIR"
	guardEmail   = "EMAIL"
	guardSignup  = "SIGNUP"
	guardMail    = "MAIL"
	guardForgot  = "FORGOT"
	guardAsked   = "FORGOT_PAIR"
	guardProof   = "PROOF"
	guardNotice  = "NOTICE_DAY"
	guardNumber  = "NUMBER"
	guardLink    = "TARGET_TOKEN"
	guardTarget  = "TARGET_MAIL"
	daily        = "_DAY" // Of the same kind, for a whole day.
	mailAttempts = 5
)

func NewWalletAuth(store *Store, entity string, vault *Vault, rules walletauth.Rules) (*WalletAuth, error) {
	if !vault.usable() || !vault.kyc.usable() || !vault.review.usable() {
		return nil, ErrVaultKeys
	}
	if store == nil || !identifier.MatchString(entity) || !rules.Valid() {
		return nil, ErrInvalid
	}
	return &WalletAuth{kycDesk{entity, vault.kyc}, store, vault, rules}, nil
}

// digests are one value under every key in use. New rows take the current one.
type digests struct {
	current []byte
	version int32
	all     [][]byte
	keys    []int32 // Of all, in the same order.
}

func (v *Vault) digests(parts func(key []byte) []byte) digests {
	d := digests{version: v.current}
	for version, k := range v.keys {
		sum := parts(k.digest)
		d.all, d.keys = append(d.all, sum), append(d.keys, version)
		if version == v.current {
			d.current = sum
		}
	}
	return d
}

// subject names who a request is about and where it came from, by digests only.
type subject struct {
	from  walletauth.Origin
	email digests
	// One for each of the networks. A network that does not apply has none.
	sources, pairs [3]digests
}

// networks folds what one person can take addresses from: one IPv4 address and
// its /24, or a /64, a /56 and a /48 of IPv6. The names keep them apart.
func networks(address string) [3]string {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return [3]string{address}
	}
	ip = ip.Unmap().WithZone("")
	within := func(bits int) string { return netip.PrefixFrom(ip, bits).Masked().String() }
	if ip.Is4() {
		return [3]string{within(32), "", within(24)}
	}
	return [3]string{within(64), within(56), within(48)}
}

func (s *WalletAuth) about(from walletauth.Origin, email ports.Secret) subject {
	who := subject{from: from}
	named := email != (ports.Secret{})
	if named {
		who.email = s.vault.digests(func(key []byte) []byte {
			// The contract has checked the address. A key always fits.
			digest, _ := authn.EmailDigest(key, email.Reveal())
			return digest
		})
	}
	for i, network := range networks(from.Address) {
		if network == "" {
			continue
		}
		who.sources[i] = s.vault.digests(func(key []byte) []byte { return keyed(key, "source", network) })
		if named {
			who.pairs[i] = s.vault.digests(func(key []byte) []byte {
				digest, _ := authn.EmailDigest(key, email.Reveal())
				return keyed(key, "pair", string(digest), network)
			})
		}
	}
	return who
}

// counter is one row that attempts are counted in.
type counter struct {
	digests
	kind    string
	allowed int
	window  time.Duration // The usual one, if it is missing.
}

// span is the window of a counter. The lock of a day ends with that day.
func (s *WalletAuth) span(c counter) (us int64, rest bool) {
	if c.window == 0 {
		c.window = s.rules.Window
	}
	return micros(c.window), c.window == walletauth.Day
}

func tiers(kind string, all [3]digests, allowed walletauth.Tiers) []counter {
	var out []counter
	for i, most := range [3]int{allowed.Own, allowed.Near, allowed.Wide} {
		if all[i].current != nil {
			out = append(out, counter{digests: all[i], kind: kind, allowed: most})
		}
	}
	return out
}

// peers of a known browser are its own network only. The wider ones are shared
// with strangers, who could use them up.
func (s *WalletAuth) peers(who subject, device []byte) []counter {
	all := tiers(guardPeer, who.sources, s.rules.Peer)
	if device != nil {
		return all[:1]
	}
	return all
}

// pairs of a known browser are its own, whatever network it is in. Whoever
// shares that network cannot use up its attempts.
func (s *WalletAuth) pairs(who subject, device []byte) []counter {
	if device == nil {
		return tiers(guardPair, who.pairs, s.rules.Pair)
	}
	own := s.vault.digests(func(key []byte) []byte { return keyed(key, "device", string(device)) })
	return []counter{{digests: own, kind: guardPair, allowed: s.rules.Pair.Own}}
}

func micros(d time.Duration) int64 { return d.Microseconds() }

// decide commits also when the answer is a refusal, because the counters and
// the security log have to stay. Nothing leaves the transaction before that. An
// error is logged by its code only: its text may quote the customer.
func (s *WalletAuth) decide(ctx context.Context, what string, do func(*Facts) (walletauth.Refusal, error)) error {
	first := true
	return s.conclude(ctx, what, &first, do)
}

// conclude is decide for a request with a number of its own. Until first says that
// nothing has been accepted under that number, a failure tells nobody that. The
// caller keeps the number and asks again.
func (s *WalletAuth) conclude(ctx context.Context, what string, first *bool, do func(*Facts) (walletauth.Refusal, error)) error {
	var out walletauth.Refusal
	before := *first
	err := retry(ctx, false, func() error {
		// What an earlier try has found ended with its lock.
		*first = before
		return s.store.WithinFacts(ctx, func(f *Facts) (err error) {
			out, err = do(f)
			return err
		})
	})
	if err == nil {
		if out.Code != "" {
			return out
		}
		return nil
	}
	if back, ok := errors.AsType[withdrawn](err); ok {
		return back.Refusal
	}
	answer := walletauth.ErrUnavailable
	if errors.Is(err, ErrCommitUnknown) || !*first {
		answer = walletauth.ErrUnknown
	}
	slog.ErrorContext(ctx, "钱包认证的数据库操作失败", "operation", what, "code", sqlState(err), "answer", answer.Code)
	return answer
}

func sqlState(err error) string {
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		return refused.Code
	}
	return "NONE"
}

var granted = walletauth.Refusal{}

func (s *WalletAuth) log(ctx context.Context, f *Facts, who subject, uid, kind, reason string) error {
	return remember(ctx, f, s.entity, who, uid, kind, reason)
}

// remember writes the log of the customer. What the staff do comes from no
// address of his, so there is none.
func remember(ctx context.Context, f *Facts, entity string, who subject, uid, kind, reason string) error {
	return f.q.AddWalletEvent(ctx, db.AddWalletEventParams{EntityID: entity, Uid: uid, Kind: kind, ReasonCode: reason, RequestID: who.from.RequestID,
		EmailHmac: who.email.current, EmailHmacKeyVersion: pgtype.Int4{Int32: who.email.version, Valid: who.email.current != nil},
		IpHmac: who.sources[0].current, IpHmacKeyVersion: pgtype.Int4{Int32: who.sources[0].version, Valid: who.sources[0].current != nil}})
}

// count adds one attempt and reports a lock that is running or that it starts.
func (s *WalletAuth) count(ctx context.Context, f *Facts, who subject, c counter) (time.Time, error) {
	locked, _, err := s.tally(ctx, f, who, c)
	return locked, err
}

// tally tells also how many attempts there are and when the window ends.
func (s *WalletAuth) tally(ctx context.Context, f *Facts, who subject, c counter) (time.Time, db.CountWalletAttemptRow, error) {
	var row db.CountWalletAttemptRow
	if err := f.q.PrepareWalletGuard(ctx, db.PrepareWalletGuardParams{EntityID: s.entity, Kind: c.kind, SubjectHmac: c.current, KeyVersion: c.version, Digests: c.all}); err != nil {
		return time.Time{}, row, err
	}
	us, rest := s.span(c)
	row, err := f.q.CountWalletAttempt(ctx, db.CountWalletAttemptParams{EntityID: s.entity, Kind: c.kind, Digests: c.all, Allowed: int32(c.allowed), WindowUs: us, Rest: rest})
	if err != nil {
		return time.Time{}, row, err
	}
	if row.Began {
		err = s.log(ctx, f, who, "", "LOCK", c.kind)
	}
	return ending(row.LockedUntil), row, err
}

func ending(at pgtype.Timestamptz) time.Time {
	if at.Time.Unix() == 0 {
		return time.Time{}
	}
	return moment(at)
}

func latest(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}

// countAll stops at the first lock and gives back what it has counted by then:
// nobody judges a refused attempt. The answer waits for whatever else would
// refuse the next one. Everybody counts from the narrow network to the wide one,
// so two of them never wait for each other.
func (s *WalletAuth) countAll(ctx context.Context, f *Facts, who subject, all []counter) (time.Time, error) {
	for i, c := range all {
		locked, err := s.count(ctx, f, who, c)
		if err != nil {
			return locked, err
		}
		if !locked.IsZero() {
			if err = s.giveBack(ctx, f, false, all[:i]); err != nil {
				return locked, err
			}
			return s.until(ctx, f, locked, all[i+1:])
		}
	}
	return time.Time{}, nil
}

// until is the end of the last of these limits that have been reached.
func (s *WalletAuth) until(ctx context.Context, f *Facts, locked time.Time, all []counter) (time.Time, error) {
	for _, c := range all {
		us, _ := s.span(c)
		ends, err := f.q.WalletAttemptsEnd(ctx, db.WalletAttemptsEndParams{EntityID: s.entity, Kind: c.kind, Digests: c.all, Allowed: int32(c.allowed), WindowUs: us})
		if err != nil {
			return locked, err
		}
		locked = latest(locked, ending(ends))
	}
	return locked, nil
}

func (s *WalletAuth) giveBack(ctx context.Context, f *Facts, clear bool, all []counter) error {
	for _, c := range all {
		if err := f.q.ReturnWalletAttempt(ctx, db.ReturnWalletAttemptParams{EntityID: s.entity, Kind: c.kind, Digests: c.all, Clear: clear}); err != nil {
			return err
		}
	}
	return nil
}

// turn lets one letter pass per interval and says when the next one may follow.
func (s *WalletAuth) turn(ctx context.Context, f *Facts, kind string, d digests) (time.Time, bool, error) {
	return s.turnAfter(ctx, f, kind, d, s.rules.Resend)
}

func (s *WalletAuth) turnAfter(ctx context.Context, f *Facts, kind string, d digests, gap time.Duration) (time.Time, bool, error) {
	if err := f.q.PrepareWalletGuard(ctx, db.PrepareWalletGuardParams{EntityID: s.entity, Kind: kind, SubjectHmac: d.current, KeyVersion: d.version, Digests: d.all}); err != nil {
		return time.Time{}, false, err
	}
	taken, err := f.q.TakeWalletTurn(ctx, db.TakeWalletTurnParams{EntityID: s.entity, Kind: kind, Digests: d.all, GapUs: micros(gap)})
	if err != nil {
		return time.Time{}, false, err
	}
	ends, err := f.q.WalletTurnEnds(ctx, db.WalletTurnEndsParams{EntityID: s.entity, Kind: kind, Digests: d.all, GapUs: micros(gap)})
	return moment(ends), taken > 0, err
}

func (s *WalletAuth) Admit(ctx context.Context, from walletauth.Origin, email ports.Secret) error {
	who := s.about(from, email)
	return s.decide(ctx, "admit", func(f *Facts) (walletauth.Refusal, error) {
		locked, err := s.countAll(ctx, f, who, s.peers(who, nil))
		if err != nil || !locked.IsZero() {
			return walletauth.Limited(locked), err
		}
		ends, taken, err := s.turn(ctx, f, guardSignup, who.email)
		if err != nil || !taken {
			return walletauth.Limited(ends), err
		}
		return granted, nil
	})
}

func (s *WalletAuth) Dismiss(ctx context.Context, from walletauth.Origin, email ports.Secret) error {
	who := s.about(from, email)
	return s.decide(ctx, "dismiss", func(f *Facts) (walletauth.Refusal, error) {
		return granted, s.dismiss(ctx, f, who)
	})
}

// dismiss gives back what Admit has counted.
func (s *WalletAuth) dismiss(ctx context.Context, f *Facts, who subject) error {
	if err := s.giveBack(ctx, f, false, s.peers(who, nil)); err != nil {
		return err
	}
	return f.q.ReturnWalletTurn(ctx, db.ReturnWalletTurnParams{EntityID: s.entity, Kind: guardSignup, Digests: who.email.all})
}

func (s *WalletAuth) address(uid string) []byte {
	return []byte(ports.Canonical("wallet", "email", s.entity, uid).Reveal())
}

// readable refuses to go on while an address is stored under a key that this
// process has not got. Registered here once more, it would have two accounts.
func (s *WalletAuth) readable(ctx context.Context, f *Facts) (bool, error) {
	if err := f.q.LockWalletAddresses(ctx, s.entity); err != nil {
		return false, err
	}
	unknown, err := f.q.UnknownWalletKey(ctx, db.UnknownWalletKeyParams{EntityID: s.entity, Held: s.vault.versions()})
	return !unknown, err
}

// Register keeps the answer to itself: a taken address is seen in the log only.
func (s *WalletAuth) Register(ctx context.Context, from walletauth.Origin, in walletauth.NewUser) (time.Time, error) {
	var again time.Time
	who := s.about(from, in.Email)
	err := s.decide(ctx, "register", func(f *Facts) (walletauth.Refusal, error) {
		readable, err := s.readable(ctx, f)
		if err != nil {
			return granted, err
		}
		if !readable {
			if err = s.dismiss(ctx, f, who); err != nil {
				return granted, err
			}
			return walletauth.ErrUnavailable, s.log(ctx, f, who, "", "REGISTER", "UNKNOWN_KEY")
		}
		taken, err := f.q.WalletAddressTaken(ctx, db.WalletAddressTakenParams{EntityID: s.entity, Digests: who.email.all})
		if err != nil {
			return granted, err
		}
		// Only a letter takes a turn. Otherwise a stranger who registers the address
		// again could keep its customer from asking for another letter.
		if taken == "" {
			if _, _, err = s.turn(ctx, f, guardMail, who.email); err != nil {
				return granted, err
			}
		}
		// The answer counts from here, whoever it is, and never ends before the turn.
		ends, err := f.q.NextWalletTurn(ctx, micros(s.rules.Resend))
		if err != nil {
			return granted, err
		}
		again = moment(ends)
		if taken != "" {
			if err = s.notify(ctx, f, who, who.email, taken, in.Notice); err != nil {
				return granted, err
			}
			return granted, s.log(ctx, f, who, taken, "REGISTER", "EMAIL_TAKEN")
		}
		if err = f.q.AddWalletUser(ctx, db.AddWalletUserParams{EntityID: s.entity, Uid: in.UID, Locale: in.Locale, KeyVersion: s.vault.current,
			EmailCipher: s.vault.seal(s.address(in.UID), []byte(in.Email.Reveal())), EmailHmac: who.email.current, EmailMasked: authn.MaskEmail(in.Email.Reveal())}); err != nil {
			return granted, err
		}
		if err = s.password(ctx, f, in.UID, 1, in.Credential); err != nil {
			return granted, err
		}
		if err = s.send(ctx, f, in.UID, in.Link); err != nil {
			return granted, err
		}
		return granted, s.log(ctx, f, who, in.UID, "REGISTER", "")
	})
	return again, err
}

func (s *WalletAuth) password(ctx context.Context, f *Facts, uid string, revision int64, c walletauth.Credential) error {
	return f.q.AddWalletCredential(ctx, db.AddWalletCredentialParams{EntityID: s.entity, Uid: uid, Revision: revision, MemoryKib: c.MemoryKiB, Iterations: c.Iterations,
		Parallelism: c.Parallelism, Salt: c.Salt, PasswordHash: c.Hash})
}

// notify writes to the customer who has an address already. It takes no turn of
// that customer: the turn of the stranger limits it to one letter a minute. The
// stranger does not learn that the day has had enough of them.
func (s *WalletAuth) notify(ctx context.Context, f *Facts, who subject, to digests, uid string, notice walletauth.Writer) error {
	owner, err := s.evidence(ctx, f, uid)
	if err != nil || owner.Disabled {
		return err
	}
	if enough, err := s.count(ctx, f, who, counter{to, guardNotice, s.rules.Letters, walletauth.Day}); err != nil || !enough.IsZero() {
		return err
	}
	return f.q.AddWalletMail(ctx, s.letter(uid, notice(owner.Email, owner.Locale)))
}

// send stores the link and its letter together. Whoever repeats the letter
// later repeats this one.
func (s *WalletAuth) send(ctx context.Context, f *Facts, uid string, link walletauth.Link) error {
	return s.sendFor(ctx, f, uid, "", link)
}

// sendFor binds the link to a subject, without which it is of no use.
func (s *WalletAuth) sendFor(ctx context.Context, f *Facts, uid, about string, link walletauth.Link) error {
	if err := f.q.AddWalletToken(ctx, db.AddWalletTokenParams{EntityID: s.entity, Uid: uid, Purpose: link.Purpose, Subject: about, TokenHash: link.Digest, LifeUs: micros(s.rules.Link)}); err != nil {
		return err
	}
	return f.q.AddWalletMail(ctx, s.letter(uid, link))
}

func (s *WalletAuth) mailbox(who subject) counter {
	return counter{digests: who.email, kind: guardEmail, allowed: s.rules.Email}
}

func (s *WalletAuth) Challenge(ctx context.Context, from walletauth.Origin, email ports.Secret, device []byte) (walletauth.Challenge, error) {
	var out walletauth.Challenge
	who := s.about(from, email)
	err := s.decide(ctx, "challenge", func(f *Facts) (walletauth.Refusal, error) {
		known, err := f.q.KnownWalletDevice(ctx, db.KnownWalletDeviceParams{EntityID: s.entity, DeviceHash: device, Digests: who.email.all})
		if err != nil {
			return granted, err
		}
		var mine []byte
		if known {
			mine = device
		}
		locked, err := s.countAll(ctx, f, who, s.peers(who, mine))
		if err != nil || !locked.IsZero() {
			return walletauth.Limited(locked), err
		}
		// Others can lock an address, but not for a browser that its customer uses.
		all := s.pairs(who, mine)
		if !known {
			all = append(all, s.mailbox(who))
		}
		if locked, err = s.countAll(ctx, f, who, all); err != nil || !locked.IsZero() {
			return walletauth.Locked(locked), err
		}
		if known {
			if _, err = s.count(ctx, f, who, s.mailbox(who)); err != nil {
				return granted, err
			}
		}
		uid, err := f.q.WalletAddressTaken(ctx, db.WalletAddressTakenParams{EntityID: s.entity, Digests: who.email.all})
		if err != nil {
			return granted, err
		}
		out = walletauth.Challenge{}
		if uid != "" {
			out, err = s.evidence(ctx, f, uid)
		}
		out.Device = mine
		return granted, err
	})
	return out, err
}

// Waive gives back what Challenge has counted.
func (s *WalletAuth) Waive(ctx context.Context, from walletauth.Origin, email ports.Secret, c walletauth.Challenge) error {
	who := s.about(from, email)
	return s.decide(ctx, "waive", func(f *Facts) (walletauth.Refusal, error) {
		return granted, s.giveBack(ctx, f, false, append(append(s.peers(who, c.Device), s.pairs(who, c.Device)...), s.mailbox(who)))
	})
}

func (s *WalletAuth) Reject(ctx context.Context, from walletauth.Origin, email ports.Secret, uid, kind, reason string) error {
	who := s.about(from, email)
	return s.decide(ctx, "reject", func(f *Facts) (walletauth.Refusal, error) {
		return granted, s.log(ctx, f, who, uid, kind, reason)
	})
}

// Open locks the user before it compares. A password that was changed while the
// old one was being checked has changed both revisions.
func (s *WalletAuth) Open(ctx context.Context, from walletauth.Origin, email ports.Secret, c walletauth.Challenge, e walletauth.Entry) (walletauth.Session, error) {
	var out walletauth.Session
	who := s.about(from, email)
	err := s.decide(ctx, "open", func(f *Facts) (walletauth.Refusal, error) {
		// Only the own pair of the customer starts again from nothing.
		pairs := s.pairs(who, c.Device)
		for _, part := range []struct {
			clear bool
			all   []counter
		}{{false, s.peers(who, c.Device)}, {true, pairs[:1]}, {false, append(pairs[1:], s.mailbox(who))}} {
			if err := s.giveBack(ctx, f, part.clear, part.all); err != nil {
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
		fresh, err := s.spend(ctx, f, c)
		if err != nil {
			return granted, err
		}
		if !fresh {
			return walletauth.ErrCode, s.log(ctx, f, who, c.UID, "SIGN_IN", "CODE_USED")
		}
		if err = s.log(ctx, f, who, c.UID, "SIGN_IN", ""); err != nil {
			return granted, err
		}
		out, err = s.admit(ctx, f, c.UID, user.IdentityRevision, e)
		return granted, err
	})
	return out, err
}

// admit knows this browser from now on, and opens a session in it, if e says so.
func (s *WalletAuth) admit(ctx context.Context, f *Facts, uid string, revision int64, e walletauth.Entry) (walletauth.Session, error) {
	if e.Device != nil {
		if err := f.q.AddWalletDevice(ctx, db.AddWalletDeviceParams{EntityID: s.entity, Uid: uid, DeviceHash: e.Device, IdentityRevision: revision, LifeUs: micros(s.rules.Device)}); err != nil {
			return walletauth.Session{}, err
		}
	}
	if e.Digest == nil {
		return walletauth.Session{}, nil
	}
	life := s.rules.Full
	if e.Scope == walletauth.ScopeRecovery {
		life = s.rules.Rescue
	}
	if err := f.q.AddWalletSession(ctx, db.AddWalletSessionParams{EntityID: s.entity, Uid: uid, SessionHash: e.Digest, CsrfHash: e.CSRF, Scope: e.Scope,
		IdentityRevision: revision, LifeUs: micros(life)}); err != nil {
		return walletauth.Session{}, err
	}
	out, _, err := s.session(ctx, f, e)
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

// Read implements walletauth.Store. A quiet one leaves the session as idle as it was.
func (s *WalletAuth) Read(ctx context.Context, e walletauth.Entry, quiet bool) (walletauth.Session, error) {
	var out walletauth.Session
	err := s.decide(ctx, "read", func(f *Facts) (walletauth.Refusal, error) {
		found, unseen, err := s.session(ctx, f, e)
		if errors.Is(err, pgx.ErrNoRows) {
			return walletauth.ErrUnauthenticated, nil
		}
		if err == nil && unseen && !quiet {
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
	err := s.decide(ctx, "renew", func(f *Facts) (walletauth.Refusal, error) {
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
	return s.decide(ctx, "close", func(f *Facts) (walletauth.Refusal, error) {
		uid, err := f.q.RevokeWalletSession(ctx, db.RevokeWalletSessionParams{EntityID: s.entity, SessionHash: e.Digest, CsrfHash: e.CSRF})
		if err != nil || uid == "" {
			return granted, err
		}
		return granted, s.log(ctx, f, who, uid, "SIGN_OUT", "")
	})
}

func (s *WalletAuth) Verify(ctx context.Context, from walletauth.Origin, session walletauth.Session, token []byte) error {
	who := s.about(from, ports.Secret{})
	return s.decide(ctx, "verify", func(f *Facts) (walletauth.Refusal, error) {
		uid, err := f.q.WalletTokenOwner(ctx, db.WalletTokenOwnerParams{EntityID: s.entity, TokenHash: token, Purpose: walletauth.VerifyEmail.Purpose})
		if err != nil {
			return granted, err
		}
		if uid == "" {
			return walletauth.ErrToken, nil
		}
		if uid != session.UID {
			return walletauth.ErrUnauthenticated, s.log(ctx, f, who, uid, "EMAIL_VERIFY", "OTHER_CUSTOMER")
		}
		user, err := f.q.LockWalletUser(ctx, db.LockWalletUserParams{EntityID: s.entity, Uid: uid})
		if err != nil {
			return granted, err
		}
		var used int64
		if user.Status == "ACTIVE" && !user.Verified {
			used, err = f.q.UseWalletToken(ctx, db.UseWalletTokenParams{TokenHash: token, Uid: uid, Purpose: walletauth.VerifyEmail.Purpose, IdentityRevision: user.IdentityRevision})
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
		if err = f.q.VoidWalletTokens(ctx, db.VoidWalletTokensParams{EntityID: s.entity, Uid: uid, Purpose: walletauth.VerifyEmail.Purpose}); err != nil {
			return granted, err
		}
		return granted, s.log(ctx, f, who, uid, "EMAIL_VERIFY", "")
	})
}

func (s *WalletAuth) Invite(ctx context.Context, from walletauth.Origin, to walletauth.Session, link walletauth.Link) (time.Time, error) {
	var again time.Time
	who := s.about(from, to.Email)
	err := s.decide(ctx, "invite", func(f *Facts) (walletauth.Refusal, error) {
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
		kind := "RECOVERY_INVITE"
		if link.Purpose == walletauth.VerifyEmail.Purpose {
			kind = "EMAIL_INVITE"
			if user.Verified {
				return walletauth.ErrConflict, nil
			}
		}
		again = ends
		if err = s.send(ctx, f, to.UID, link); err != nil {
			return granted, err
		}
		return granted, s.log(ctx, f, who, to.UID, kind, "")
	})
	return again, err
}
