package postgres

import (
	"context"
	"crypto/hmac"
	"encoding/hex"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/app/payees"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// The names in the security log.
const (
	payeeAdded   = "BENEFICIARY_ADD"
	payeeMailed  = "BENEFICIARY_MAIL"
	payeeDeleted = "BENEFICIARY_DELETE"
	noKey        = "KEY_UNREADABLE"
)

var (
	errKYC       = walletauth.Refusal{Code: "KYC_REQUIRED"}
	errSuspended = walletauth.Refusal{Code: "ACCOUNT_SUSPENDED"}
)

// payeePlace is the row that a target belongs to, with what it shows in plain text.
func payeePlace(entity, account, id, rail, shown string) []byte {
	return []byte(ports.Canonical("wallet", "payee", entity, account, id, rail, shown).Reveal())
}

// Of one target under one key: what the customer has asked for, what a link is good
// for, and where the money goes. None can stand for another, nor for that of another
// customer.
func payeeIntent(key []byte, entity, account string, c payees.Content) []byte {
	return keyed(key, "payee intent", entity, account, c.Label, c.Full.Reveal())
}

func payeeLink(key []byte, entity, account string, c payees.Content) string {
	return hex.EncodeToString(keyed(key, "payee link", entity, account, c.Full.Reveal()))
}

// payeeWhere is the same for every customer, because the staff close a place for all.
func payeeWhere(key []byte, entity string, c payees.Content) []byte {
	return keyed(key, "payee place", entity, c.Place.Reveal())
}

// mistakes count for one customer: those of one window and those of a day.
func (s *WalletAuth) mistakes(uid, kind string) []counter {
	d := s.vault.digests(func(key []byte) []byte { return keyed(key, "mistake", s.entity, uid, kind) })
	return []counter{{d, kind, s.rules.Numbers.Window, s.rules.Window}, {d, kind + daily, s.rules.Numbers.Day, walletauth.Day}}
}

// mistake counts one more. The last one that is allowed starts the lock, and only it says
// so in the log: whatever the lock refuses from then on is not counted.
func (s *WalletAuth) mistake(ctx context.Context, f *Facts, from subject, uid string, all []counter) error {
	for _, c := range all {
		_, row, err := s.tally(ctx, f, from, c)
		if err == nil && int(row.Failures) == c.allowed {
			err = s.log(ctx, f, from, uid, "LOCK", c.kind)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// unread leaves a trace of what cannot be read, for nobody but the operators can help.
// A key that was taken away too early can be put back. A text that does not open under
// its key was changed or moved. A link and a comparison name no record.
func (s *WalletAuth) unread(ctx context.Context, noun, what, record string, version int32, err error) {
	message := noun + "的密文打不开"
	if errors.Is(err, inbox.ErrIncomparable) {
		message = noun + "所用的密钥版本读不到"
	}
	slog.ErrorContext(ctx, message, "what", what, "record", record, "version", version)
}

type payeeRow struct {
	account, id, rail, shown string
	number                   pgtype.Text
	content                  []byte
	version                  int32
	verified                 bool
	created, deleted         pgtype.Timestamptz
}

// payee reads one record for the use that is named in the log if that fails.
func (s *WalletAuth) payee(ctx context.Context, what string, r payeeRow) (payees.Payee, error) {
	out, _, err := s.payeeContent(ctx, what, r)
	return out, err
}

func (s *WalletAuth) payeeContent(ctx context.Context, what string, r payeeRow) (payees.Payee, payees.Content, error) {
	var c payees.Content
	raw, err := s.vault.unseal(r.version, payeePlace(s.entity, r.account, r.id, r.rail, r.shown), r.content)
	if err == nil {
		c, err = payees.ReadContent(raw)
	}
	if err != nil {
		s.unread(ctx, payeeNoun, what, r.id, r.version, err)
		return payees.Payee{}, c, err
	}
	return payees.Payee{ID: r.id, Number: r.number.String, Label: c.Label, Rail: r.rail, Currency: c.Target.Currency(), Holder: c.Target.Holder, Bank: c.Target.Bank, Shown: r.shown,
		Verified: r.verified, CreatedAt: moment(r.created), DeletedAt: moment(r.deleted)}, c, nil
}

// numbers are those that customers give to one kind of request.
type numbers struct {
	// What counts the requests with other content, and the constraint that no second
	// record gets past.
	guard, rule string
	event       string // In the security log.
	noun        string // For the operators.
}

const payeeNoun = "收款方式"

var payeeNumbers = numbers{guardNumber, "wallet_beneficiary_request", payeeAdded, payeeNoun}

// madeBy is what a record has kept of the request that made it.
type madeBy struct {
	id      string
	version int32
	intent  []byte
}

// repeats compares a request with the record under its number. It grants the record, or
// gives one of three refusals that all leave open what is stored. The order is fixed.
// While the lock runs even the same content is refused, or an old number would still
// tell whether a guess is right.
func (s *WalletAuth) repeats(ctx context.Context, f *Facts, from subject, uid string, n numbers, was madeBy, intent func(key []byte) []byte) (walletauth.Refusal, error) {
	wrong := s.mistakes(uid, n.guard)
	locked, err := s.until(ctx, f, time.Time{}, wrong)
	if err != nil {
		return granted, err
	}
	if !locked.IsZero() {
		return walletauth.Limited(locked), nil // The log has the start of the lock.
	}
	key, err := s.vault.key(was.version)
	if err != nil {
		s.unread(ctx, n.noun, "number", was.id, was.version, err)
		return walletauth.ErrUnknown, s.log(ctx, f, from, uid, n.event, noKey)
	}
	if hmac.Equal(intent(key.digest), was.intent) {
		return granted, nil
	}
	if err = s.mistake(ctx, f, from, uid, wrong); err != nil {
		return granted, err
	}
	return walletauth.ErrConflict, s.log(ctx, f, from, uid, n.event, "NUMBER_REUSED")
}

// replay answers for a number that has a record.
func (s *WalletAuth) replay(ctx context.Context, f *Facts, from subject, uid string, e payees.Entry) (out payees.Payee, found bool, _ walletauth.Refusal, _ error) {
	row, err := f.q.WalletPayeeByNumber(ctx, db.WalletPayeeByNumberParams{EntityID: s.entity, Uid: uid, ClientBeneficiaryID: e.Number})
	if errors.Is(err, pgx.ErrNoRows) {
		return out, false, granted, nil
	}
	if err != nil {
		return out, false, granted, err
	}
	refusal, err := s.repeats(ctx, f, from, uid, payeeNumbers, madeBy{row.BeneficiaryID, row.IntentHmacKeyVersion, row.IntentHmac},
		func(key []byte) []byte { return payeeIntent(key, s.entity, row.WalletAccountID, e.Content) })
	if err != nil || refusal != granted {
		return out, true, refusal, err
	}
	out, err = s.payee(ctx, "number", payeeRow{row.WalletAccountID, row.BeneficiaryID, row.Rail, row.DisplayTarget, row.ClientBeneficiaryID, row.TargetCipher, row.TargetKeyVersion, row.Verified, row.CreatedAt, row.DeletedAt})
	return out, true, granted, err
}

// claim locks the customer and looks for the number before anything else can refuse.
// From then on free says that it has no record, for as long as the lock is held.
func claim[T any](ctx context.Context, s *WalletAuth, f *Facts, who walletauth.Session, free *bool, replay func() (T, bool, walletauth.Refusal, error)) (out T, account string, found bool, _ walletauth.Refusal, _ error) {
	user, err := f.q.LockWalletUser(ctx, db.LockWalletUserParams{EntityID: s.entity, Uid: who.UID})
	if err != nil {
		return out, "", false, granted, err
	}
	out, found, refusal, err := replay()
	if err != nil || found {
		return out, "", found, refusal, err
	}
	*free = true
	account, refusal, err = s.payer(ctx, f, user, who, true)
	return out, account, false, refusal, err
}

// once is conclude for a request that writes under a number. A write that finds
// something else after all takes everything back, and only the log keeps the refusal.
func (s *WalletAuth) once(ctx context.Context, what string, by subject, uid string, n numbers, do func(f *Facts, free *bool) (walletauth.Refusal, error)) error {
	free, undone := false, false
	err := s.conclude(ctx, what, &free, func(f *Facts) (walletauth.Refusal, error) {
		refusal, err := do(f, &free)
		_, undone = errors.AsType[withdrawn](err)
		if clash, ok := errors.AsType[*pgconn.PgError](err); ok && clash.ConstraintName == n.rule {
			free = false // Somebody else has used the number without the lock.
		}
		return refusal, err
	})
	if undone {
		// Its own transaction, and whatever becomes of it the answer stays.
		late, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = s.decide(late, "record refusal", func(f *Facts) (walletauth.Refusal, error) {
			return granted, s.log(late, f, by, uid, n.event, "TAKEN_BACK")
		})
	}
	return err
}

// payer decides whether the customer may have targets. Only a request that saves one
// needs the two secrets, and waits for the end of the cooldown.
func (s *WalletAuth) payer(ctx context.Context, f *Facts, user db.LockWalletUserRow, who walletauth.Session, saves bool) (string, walletauth.Refusal, error) {
	if user.Status != "ACTIVE" || user.IdentityRevision != who.Revision {
		return "", walletauth.ErrUnauthenticated, nil
	}
	if !user.Verified {
		return "", walletauth.ErrUnverified, nil
	}
	row, err := f.q.WalletPayer(ctx, db.WalletPayerParams{EntityID: s.entity, Uid: who.UID})
	switch {
	case err != nil:
		return "", granted, err
	case saves && !row.FundPassword:
		return "", walletauth.ErrNoFundPassword, nil
	case saves && !row.TwoFactor:
		return "", walletauth.ErrNoFactor, nil
	case unopened(row.Status) != granted:
		return "", unopened(row.Status), nil
	case saves && row.CooldownUntil.Valid:
		return "", walletauth.Cooling(moment(row.CooldownUntil)), nil
	}
	return row.Account, granted, nil
}

// unopened refuses an account that cannot pay anything yet, or not any more.
func unopened(status string) walletauth.Refusal {
	switch status {
	case "ACTIVE":
		return granted
	case "SUSPENDED":
		return errSuspended
	}
	return errKYC
}

// find is the first look for a number. It writes nothing but mistakes.
func find[T any](ctx context.Context, s *WalletAuth, what string, who walletauth.Session, replay func(*Facts) (T, bool, walletauth.Refusal, error)) (T, bool, error) {
	var out, none T
	var found, free bool
	err := s.conclude(ctx, what, &free, func(f *Facts) (refusal walletauth.Refusal, err error) {
		out, _, found, refusal, err = claim(ctx, s, f, who, &free, func() (T, bool, walletauth.Refusal, error) { return replay(f) })
		return refusal, err
	})
	if err != nil {
		return none, false, err
	}
	return out, found, nil
}

// FindPayee implements payees.Store.
func (s *WalletAuth) FindPayee(ctx context.Context, from walletauth.Origin, who walletauth.Session, e payees.Entry) (payees.Payee, bool, error) {
	by := s.about(from, who.Email)
	return find(ctx, s, "find target", who, func(f *Facts) (payees.Payee, bool, walletauth.Refusal, error) {
		return s.replay(ctx, f, by, who.UID, e)
	})
}

// AddPayee implements payees.Store. Everything that can refuse comes before the first
// write.
func (s *WalletAuth) AddPayee(ctx context.Context, from walletauth.Origin, who walletauth.Session, e payees.Entry, token []byte, proof walletauth.Proof) (payees.Payee, bool, error) {
	var out payees.Payee
	var found bool
	by := s.about(from, who.Email)
	err := s.once(ctx, "save target", by, who.UID, payeeNumbers, func(f *Facts, free *bool) (walletauth.Refusal, error) {
		var account, about string
		var refusal walletauth.Refusal
		var err error
		if out, account, found, refusal, err = claim(ctx, s, f, who, free, func() (payees.Payee, bool, walletauth.Refusal, error) { return s.replay(ctx, f, by, who.UID, e) }); err != nil || found || refusal != granted {
			return refusal, err
		}
		// What follows is the link's subject, or why there is none.
		if about, refusal, err = s.judge(ctx, f, by, who, account, e, token, proof); err != nil {
			return granted, err
		}
		if refusal != granted {
			if about == "" {
				return refusal, nil // A lock that runs. The log has its start.
			}
			return refusal, s.log(ctx, f, by, who.UID, payeeAdded, about)
		}
		out, err = s.savePayee(ctx, f, by, who, account, e, token, about, proof)
		return granted, err
	})
	if err != nil {
		return payees.Payee{}, false, err
	}
	return out, found, nil
}

// proved tells whether both secrets were right, and the code is not used yet.
func (s *WalletAuth) proved(ctx context.Context, f *Facts, who walletauth.Session, proof walletauth.Proof) (string, walletauth.Refusal, error) {
	if proof.Refusal != granted {
		return proof.Reason, proof.Refusal, nil
	}
	fresh, err := f.q.WalletCodeFresh(ctx, db.WalletCodeFreshParams{EntityID: s.entity, Uid: who.UID, FactorID: proof.Factor, Step: proof.Step})
	if err != nil {
		return "", granted, err
	}
	if !fresh {
		return "CODE_USED", walletauth.ErrCode, nil
	}
	return "", granted, nil
}

// judge asks about the secrets first. Nobody who lacks one of them learns from here
// whether a target is saved. It returns the subject of the link, or the reason of the
// refusal for the security log, which is empty while a lock runs.
func (s *WalletAuth) judge(ctx context.Context, f *Facts, from subject, who walletauth.Session, account string, e payees.Entry, token []byte, proof walletauth.Proof) (string, walletauth.Refusal, error) {
	if reason, refusal, err := s.proved(ctx, f, who, proof); err != nil || refusal != granted {
		return reason, refusal, err
	}
	about, refusal, err := s.confirmed(ctx, f, from, who, account, e, token)
	if err != nil || refusal != granted {
		return about, refusal, err
	}
	if reason, refusal, err := s.reachable(ctx, f, e.Content); err != nil || refusal != granted {
		return reason, refusal, err
	}
	saved, reason, refusal, err := s.placed(ctx, f, account, e, true)
	if err != nil || refusal != granted {
		return reason, refusal, err
	}
	if saved != "" {
		return "SAVED_BEFORE", payees.ErrSaved, nil
	}
	return about, granted, nil
}

// closed tells which digests are of places that the staff have closed for whichever
// customer. A version is one that is not at hand: a closed target under it might be any of
// these places. Nothing else decides this, so that a customer sees and hears the same
// whoever had the target that was closed.
func (f *Facts) closed(ctx context.Context, entity string, digests [][]byte, held []int64) (func([][]byte) bool, int32, error) {
	row, err := f.q.WalletPlacesClosed(ctx, db.WalletPlacesClosedParams{EntityID: entity, Digests: digests, Held: held})
	return func(of [][]byte) bool {
		return slices.ContainsFunc(of, func(d []byte) bool {
			return slices.ContainsFunc(row.Closed, func(c []byte) bool { return hmac.Equal(c, d) })
		})
	}, row.Unreadable, err
}

// places gives the digests of one place under every key.
func (s *WalletAuth) places(c payees.Content) digests {
	return s.vault.digests(func(key []byte) []byte { return payeeWhere(key, s.entity, c) })
}

// uncertain leaves a trace of a closed target whose key is not at hand.
func (s *WalletAuth) uncertain(ctx context.Context, version int32) {
	_, err := s.vault.key(version)
	s.unread(ctx, payeeNoun, "closed targets", "", version, err)
}

// reachable holds every target of one place until the end, and refuses one that the staff
// have closed, or that cannot be compared.
func (s *WalletAuth) reachable(ctx context.Context, f *Facts, c payees.Content) (string, walletauth.Refusal, error) {
	places := s.places(c).all
	if err := f.q.HoldWalletPlace(ctx, db.HoldWalletPlaceParams{EntityID: s.entity, Digests: places}); err != nil {
		return "", granted, err
	}
	closed, version, err := f.closed(ctx, s.entity, places, s.vault.versions())
	switch {
	case err != nil:
		return "", granted, err
	case closed(places):
		return "TARGET_REVOKED", payees.ErrTarget, nil
	case version != 0:
		s.uncertain(ctx, version)
		return noKey, walletauth.ErrUnavailable, nil
	}
	return "", granted, nil
}

// placed looks at a typed target, and gives the one that this customer has saved for the
// same place to whoever wants to save it.
func (s *WalletAuth) placed(ctx context.Context, f *Facts, account string, e payees.Entry, saves bool) (saved, reason string, _ walletauth.Refusal, _ error) {
	if wrong, ok := errors.AsType[walletauth.Refusal](e.Wrong); ok {
		return "", wrong.Code, wrong, nil
	}
	if !saves {
		return "", "", granted, nil
	}
	row, err := f.q.WalletPayeePlace(ctx, db.WalletPayeePlaceParams{EntityID: s.entity, WalletAccountID: account, Digests: s.places(e.Content).all, Held: s.vault.versions()})
	switch {
	case err != nil:
		return "", "", granted, err
	case row.Unreadable != 0:
		_, err = s.vault.key(row.Unreadable)
		s.unread(ctx, payeeNoun, "saved targets", "", row.Unreadable, err)
		return "", noKey, walletauth.ErrUnavailable, nil
	}
	return row.Saved, "", granted, nil
}

// confirmed leaves the link alone when it is for another target, or for a version of
// the key that this process has not got. The latter is nobody's mistake.
func (s *WalletAuth) confirmed(ctx context.Context, f *Facts, from subject, who walletauth.Session, account string, e payees.Entry, token []byte) (string, walletauth.Refusal, error) {
	wrong := s.mistakes(who.UID, guardLink)
	locked, err := s.until(ctx, f, time.Time{}, wrong)
	if err != nil {
		return "", granted, err
	}
	if !locked.IsZero() {
		return "", walletauth.Limited(locked), nil
	}
	about, err := f.q.WalletTargetToken(ctx, db.WalletTargetTokenParams{EntityID: s.entity, Uid: who.UID, TokenHash: token, IdentityRevision: who.Revision})
	if err != nil {
		return "", granted, err
	}
	if version, digest, ok := strings.Cut(about, ":"); ok {
		number, _ := strconv.ParseInt(version, 10, 32) // Written by linkFor. No key has the number 0.
		key, missing := s.vault.key(int32(number))
		if missing != nil {
			s.unread(ctx, payeeNoun, "link", "", int32(number), missing)
			return noKey, walletauth.ErrToken, nil
		}
		if hmac.Equal([]byte(payeeLink(key.digest, s.entity, account, e.Content)), []byte(digest)) {
			return about, granted, nil
		}
	}
	return "BAD_TOKEN", walletauth.ErrToken, s.mistake(ctx, f, from, who.UID, wrong)
}

func (s *WalletAuth) linkFor(version int32, account string, c payees.Content) string {
	return strconv.Itoa(int(version)) + ":" + payeeLink(s.vault.keys[version].digest, s.entity, account, c)
}

// spendCode and useLink write. From here on a refusal is an error, because it has to take
// back what came before it.
func (s *WalletAuth) spendCode(ctx context.Context, f *Facts, who walletauth.Session, proof walletauth.Proof) error {
	n, err := f.q.SpendWalletCode(ctx, db.SpendWalletCodeParams{EntityID: s.entity, Uid: who.UID, FactorID: proof.Factor, Step: proof.Step})
	if err == nil && n != 1 {
		err = withdrawn{walletauth.ErrCode}
	}
	return err
}

func (s *WalletAuth) useLink(ctx context.Context, f *Facts, who walletauth.Session, token []byte, about string) error {
	n, err := f.q.UseWalletToken(ctx, db.UseWalletTokenParams{TokenHash: token, Uid: who.UID, Purpose: walletauth.SaveRecipient.Purpose, IdentityRevision: who.Revision, Subject: about})
	if err == nil && n != 1 {
		err = withdrawn{walletauth.ErrToken}
	}
	return err
}

func (s *WalletAuth) savePayee(ctx context.Context, f *Facts, from subject, who walletauth.Session, account string, e payees.Entry, token []byte, about string, proof walletauth.Proof) (payees.Payee, error) {
	var none payees.Payee
	if err := s.spendCode(ctx, f, who, proof); err != nil {
		return none, err
	}
	if err := s.useLink(ctx, f, who, token, about); err != nil {
		return none, err
	}
	at, err := s.writePayee(ctx, f, account, e, true)
	if err != nil {
		return none, err
	}
	t := e.Content.Target
	return payees.Payee{ID: e.ID, Number: e.Number, Label: e.Content.Label, Rail: e.Rail, Currency: e.Currency, Holder: t.Holder, Bank: t.Bank, Shown: e.Shown, CreatedAt: moment(at)},
		s.log(ctx, f, from, who.UID, payeeAdded, "")
}

// writePayee keeps a target. Without a number it was typed for a withdrawal.
func (s *WalletAuth) writePayee(ctx context.Context, f *Facts, account string, e payees.Entry, saved bool) (pgtype.Timestamptz, error) {
	key := s.vault.keys[s.vault.current].digest
	in := db.AddWalletPayeeParams{EntityID: s.entity, BeneficiaryID: e.ID, WalletAccountID: account, Saved: saved, KeyVersion: s.vault.current, Currency: e.Currency, Rail: e.Rail,
		TargetCipher: s.vault.seal(payeePlace(s.entity, account, e.ID, e.Rail, e.Shown), e.Content.Bytes()), TargetHmac: payeeWhere(key, s.entity, e.Content), DisplayTarget: e.Shown}
	if e.Number != "" {
		in.ClientBeneficiaryID, in.IntentHmac = pgtype.Text{String: e.Number, Valid: true}, payeeIntent(key, s.entity, account, e.Content)
	}
	return f.q.AddWalletPayee(ctx, in)
}

// MailPayee implements payees.Store. The answer is the same when the target is saved
// already: whoever only has the session must not learn it.
func (s *WalletAuth) MailPayee(ctx context.Context, from walletauth.Origin, who walletauth.Session, e payees.Entry, link walletauth.Link) (time.Time, error) {
	var again time.Time
	by := s.about(from, who.Email)
	err := s.decide(ctx, "mail target", func(f *Facts) (walletauth.Refusal, error) {
		user, err := f.q.LockWalletUser(ctx, db.LockWalletUserParams{EntityID: s.entity, Uid: who.UID})
		if err != nil {
			return granted, err
		}
		account, refusal, err := s.payer(ctx, f, user, who, false)
		if err != nil || refusal != granted {
			return refusal, err
		}
		if refusal, ok := errors.AsType[walletauth.Refusal](e.Wrong); ok {
			return refusal, nil
		}
		mine := s.vault.digests(func(key []byte) []byte { return keyed(key, "target mail", s.entity, who.UID) })
		day := []counter{{mine, guardTarget + daily, s.rules.Targets, walletauth.Day}}
		locked, err := s.until(ctx, f, time.Time{}, day)
		if err != nil || !locked.IsZero() {
			return walletauth.Limited(locked), err
		}
		ends, taken, err := s.turn(ctx, f, guardTarget, mine)
		if err != nil || !taken {
			return walletauth.Limited(ends), err
		}
		if _, err = s.countAll(ctx, f, by, day); err != nil {
			return granted, err
		}
		again = ends
		if err = s.sendFor(ctx, f, who.UID, s.linkFor(s.vault.current, account, e.Content), link); err != nil {
			return granted, err
		}
		return granted, s.log(ctx, f, by, who.UID, payeeMailed, "")
	})
	return again, err
}

// Payees implements payees.Store. It leaves out every place that the staff have closed, and
// goes on until the page is full: a short one would tell that something is missing.
func (s *WalletAuth) Payees(ctx context.Context, uid, after string, most int) (out []payees.Payee, err error) {
	err = s.decide(ctx, "list targets", func(f *Facts) (walletauth.Refusal, error) {
		out = nil
		for next, more := after, true; more; {
			rows, err := f.q.WalletPayees(ctx, db.WalletPayeesParams{EntityID: s.entity, Uid: uid, After: next, Most: int32(most)})
			if err != nil {
				return granted, err
			}
			if len(rows) == 0 {
				break
			}
			part, refusal, err := s.openPayees(ctx, f, rows)
			if err != nil || refusal != granted {
				return refusal, err
			}
			out = append(out, part...)
			next, more = rows[len(rows)-1].BeneficiaryID, len(rows) == most && len(out) < most
		}
		out = out[:min(len(out), most)]
		return granted, nil
	})
	return out, err
}

// openPayees reads some records, without those of closed places. All of them are looked up
// at once, whoever had the target that was closed.
func (s *WalletAuth) openPayees(ctx context.Context, f *Facts, rows []db.WalletPayeesRow) ([]payees.Payee, walletauth.Refusal, error) {
	var out []payees.Payee
	var all [][]byte
	of := make([][][]byte, len(rows))
	for i, r := range rows {
		p, c, err := s.payeeContent(ctx, "list", payeeRow{r.WalletAccountID, r.BeneficiaryID, r.Rail, r.DisplayTarget, r.ClientBeneficiaryID, r.TargetCipher, r.TargetKeyVersion, r.Verified, r.CreatedAt, pgtype.Timestamptz{}})
		if err != nil {
			return nil, granted, err
		}
		of[i] = s.places(c).all
		out, all = append(out, p), append(all, of[i]...)
	}
	closed, version, err := f.closed(ctx, s.entity, all, s.vault.versions())
	if err != nil {
		return nil, granted, err
	}
	if version != 0 {
		s.uncertain(ctx, version)
		return nil, walletauth.ErrUnavailable, nil
	}
	n := 0
	return slices.DeleteFunc(out, func(payees.Payee) bool { n++; return closed(of[n-1]) }), granted, nil
}

// PayeeByNumber implements payees.Store. Nothing limits it, and it compares nothing.
// While its text does not open the record exists all the same, so this is a failure
// and never NOT_FOUND.
func (s *WalletAuth) PayeeByNumber(ctx context.Context, uid, number string) (out payees.Payee, err error) {
	err = s.decide(ctx, "look up target", func(f *Facts) (walletauth.Refusal, error) {
		r, err := f.q.WalletPayeeByNumber(ctx, db.WalletPayeeByNumberParams{EntityID: s.entity, Uid: uid, ClientBeneficiaryID: number})
		if errors.Is(err, pgx.ErrNoRows) {
			return walletauth.ErrMissing, nil
		}
		if err != nil {
			return granted, err
		}
		out, err = s.payee(ctx, "lookup", payeeRow{r.WalletAccountID, r.BeneficiaryID, r.Rail, r.DisplayTarget, r.ClientBeneficiaryID, r.TargetCipher, r.TargetKeyVersion, r.Verified, r.CreatedAt, r.DeletedAt})
		return granted, err
	})
	return out, err
}

// DeletePayee implements payees.Store. The row stays for the withdrawals that name it.
func (s *WalletAuth) DeletePayee(ctx context.Context, from walletauth.Origin, who walletauth.Session, id string) error {
	by := s.about(from, who.Email)
	return s.decide(ctx, "delete target", func(f *Facts) (walletauth.Refusal, error) {
		user, err := f.q.LockWalletUser(ctx, db.LockWalletUserParams{EntityID: s.entity, Uid: who.UID})
		if err != nil {
			return granted, err
		}
		if user.Status != "ACTIVE" || user.IdentityRevision != who.Revision {
			return walletauth.ErrUnauthenticated, nil
		}
		n, err := f.q.DeleteWalletPayee(ctx, db.DeleteWalletPayeeParams{EntityID: s.entity, Uid: who.UID, BeneficiaryID: id})
		if err != nil {
			return granted, err
		}
		if n == 1 {
			return granted, s.log(ctx, f, by, who.UID, payeeDeleted, "")
		}
		gone, err := f.q.WalletPayeeDeleted(ctx, db.WalletPayeeDeletedParams{EntityID: s.entity, Uid: who.UID, BeneficiaryID: id})
		if err != nil || gone {
			return granted, err
		}
		return walletauth.ErrMissing, nil
	})
}

func (s *WalletAuth) rekeyPayee(ctx context.Context, f *Facts, after string) (string, []int64, error) {
	row, err := f.q.NextWalletPayeeKey(ctx, db.NextWalletPayeeKeyParams{EntityID: s.entity, After: after, KeyVersion: s.vault.current})
	if err != nil {
		return after, nil, err
	}
	raw, sealed, ok := s.vault.again(row.TargetKeyVersion, payeePlace(s.entity, row.WalletAccountID, row.BeneficiaryID, row.Rail, row.DisplayTarget), row.TargetCipher)
	c, broken := payees.ReadContent(raw)
	// Only digests that belong to this very text are made again.
	if !ok || broken != nil || !s.matches(row.TargetHmacKeyVersion, row.TargetHmac, func(key []byte) []byte { return payeeWhere(key, s.entity, c) }) {
		return row.BeneficiaryID, nil, nil
	}
	var intent []byte
	key := s.vault.keys[s.vault.current].digest
	if row.IntentHmac != nil {
		if !s.matches(row.IntentHmacKeyVersion, row.IntentHmac, func(key []byte) []byte { return payeeIntent(key, s.entity, row.WalletAccountID, c) }) {
			return row.BeneficiaryID, nil, nil
		}
		intent = payeeIntent(key, s.entity, row.WalletAccountID, c)
	}
	return row.BeneficiaryID, []int64{1}, f.q.RekeyWalletPayee(ctx, db.RekeyWalletPayeeParams{EntityID: s.entity, BeneficiaryID: row.BeneficiaryID, KeyVersion: s.vault.current,
		TargetCipher: sealed, TargetHmac: payeeWhere(key, s.entity, c), IntentHmac: intent})
}

// matches tells whether a digest is what this key makes of it.
func (s *WalletAuth) matches(version int32, digest []byte, of func(key []byte) []byte) bool {
	key, err := s.vault.key(version)
	return err == nil && hmac.Equal(of(key.digest), digest)
}
