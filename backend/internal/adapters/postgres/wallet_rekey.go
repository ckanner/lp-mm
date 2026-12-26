package postgres

import (
	"context"
	"crypto/hmac"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

var (
	// ErrRekeyClosed means that this version is closed, now or since an earlier
	// run. A row that was written under an older key since then needs another version.
	ErrRekeyClosed = errors.New("the change to this key has been closed")
	// ErrRekeyLeft means that rows in use did not move: they do not open, or
	// their digest is not the one of their text, or a process still writes under
	// the key before.
	ErrRekeyLeft = errors.New("rows in use remain under another key")
	// ErrRekeyForeign means that somebody else replaced keys at the same time.
	ErrRekeyForeign = errors.New("the entries differ from what was replaced")
	// ErrRekeyOther means that tables beyond the groups still need an older key.
	ErrRekeyOther = errors.New("other tables hold rows under another key")
)

// Rekeyed is what became of one table. Left rows are in use, kept ones are
// history under an older key.
type Rekeyed struct {
	Table                string
	Replaced, Left, Kept int64
}

// keyGroup moves together. A user, his changes and his links are compared by
// digest, so they never show different keys to anybody.
type keyGroup struct {
	tables, columns []string
	next            func(s *WalletAuth, ctx context.Context, f *Facts, after string) (at string, moved []int64, err error)
}

var keyGroups = []keyGroup{
	{[]string{"wallet_users", "wallet_email_changes", "wallet_email_tokens"}, []string{"wallet_users.email_key_version", "wallet_users.email_hmac_key_version",
		"wallet_email_changes.old_email_hmac_key_version", "wallet_email_changes.new_email_key_version", "wallet_email_changes.new_email_hmac_key_version",
		"wallet_email_tokens.target_email_hmac_key_version"}, (*WalletAuth).rekeyUser},
	{[]string{"wallet_totp_factors"}, []string{"wallet_totp_factors.secret_key_version"}, (*WalletAuth).rekeyFactor},
	{[]string{"wallet_mail_outbox"}, []string{"wallet_mail_outbox.payload_hmac_key_version", "wallet_mail_outbox.payload_key_version"}, (*WalletAuth).rekeyMail},
	{[]string{"kyc_drafts", "kyc_applications", "kyc_beneficial_owners", "kyc_paired_reviews", "kyc_review_events", "kyc_attachments"}, []string{"kyc_drafts.payload_key_version", "kyc_applications.content_hmac_key_version",
		"kyc_applications.payload_key_version", "kyc_beneficial_owners.details_key_version",
		"kyc_paired_reviews.reason_key_version", "kyc_paired_reviews.decision_key_version", "kyc_review_events.note_key_version", "kyc_attachments.dek_key_version"}, (*WalletAuth).rekeyKYC},
	{[]string{"channel_transfers"}, []string{"channel_transfers.counterparty_key_version"}, (*WalletAuth).rekeyTransfer},
	{[]string{"channel_cases"}, []string{"channel_cases.content_hmac_key_version", "channel_cases.evidence_key_version", "channel_cases.replaced_key_version"}, (*WalletAuth).rekeyCase},
	{[]string{"wallet_beneficiaries"}, []string{"wallet_beneficiaries.intent_hmac_key_version", "wallet_beneficiaries.target_key_version", "wallet_beneficiaries.target_hmac_key_version"}, (*WalletAuth).rekeyPayee},
	{[]string{"wallet_withdrawals"}, []string{"wallet_withdrawals.intent_hmac_key_version", "wallet_withdrawals.request_key_version"}, (*WalletAuth).rekeyOrder},
	{[]string{"wallet_convert_orders"}, []string{"wallet_convert_orders.intent_hmac_key_version"}, (*WalletAuth).rekeyConversion},
}

// Rekey moves every row that can be computed again to the current key. The owner
// registers the key for one group, this store replaces the rows, and the owner
// closes the key at once. It may be stopped and started again at any time.
// Customers go on using the wallet, provided that every process reads both keys
// and writes the current one.
func (s *WalletAuth) Rekey(ctx context.Context, owner *Store, by, reference string) ([]Rekeyed, error) {
	if owner == nil || s.vault.current < 2 || !identifier.MatchString(by) || !identifier.MatchString(reference) {
		return nil, ErrInvalid
	}
	var out []Rekeyed
	for _, g := range keyGroups {
		done, err := s.rekey(ctx, owner, g, by, reference)
		if out = append(out, done...); err != nil {
			return out, err
		}
	}
	// The groups closed one after the other. A process that still writes the key
	// before may have come back to an earlier one since then, so all of them are
	// counted once more at one moment.
	var others []db.OtherWalletKeysRow
	behind := false
	err := owner.WithinFacts(ctx, func(f *Facts) error {
		use, err := f.q.WalletKeyUse(ctx, db.WalletKeyUseParams{KeyVersion: s.vault.current, Tables: rekeyTables()})
		if err != nil {
			return err
		}
		for i, u := range use {
			out[i].Left, out[i].Kept = u.Due, u.Kept
			behind = behind || u.Due > 0
		}
		others, err = f.q.OtherWalletKeys(ctx, s.vault.current)
		return err
	})
	for _, o := range others {
		out = append(out, Rekeyed{Table: o.TableName, Left: o.Rows})
	}
	switch {
	case err != nil:
		return out, err
	case behind:
		return out, ErrRekeyClosed
	case len(others) > 0:
		return out, ErrRekeyOther
	}
	return out, nil
}

// rekeyTables are in the order in which the groups report them.
func rekeyTables() (tables []string) {
	for _, g := range keyGroups {
		tables = append(tables, g.tables...)
	}
	return tables
}

func (s *WalletAuth) rekey(ctx context.Context, owner *Store, g keyGroup, by, reference string) ([]Rekeyed, error) {
	var mark int64
	var closed bool
	if err := owner.WithinFacts(ctx, func(f *Facts) error {
		use, err := f.q.WalletKeyUse(ctx, db.WalletKeyUseParams{KeyVersion: s.vault.current, Tables: g.tables})
		if err != nil {
			return err
		}
		if err = f.q.RegisterWalletKeys(ctx, db.RegisterWalletKeysParams{KeyVersion: s.vault.current, RegisteredBy: by, Reference: reference, Columns: g.columns}); err != nil {
			return err
		}
		entries, err := f.q.OpenWalletKeys(ctx, db.OpenWalletKeysParams{Columns: g.columns, KeyVersion: s.vault.current})
		if err != nil {
			return err
		}
		needed := slices.ContainsFunc(use, func(u db.WalletKeyUseRow) bool { return u.Due > 0 })
		if mark, closed = entries.Mark, entries.Open != int64(len(g.columns)); needed && closed {
			return ErrRekeyClosed
		}
		return nil
	}); err != nil {
		return nil, err
	}
	out := make([]Rekeyed, len(g.tables))
	var total int64
	// Once more from the start as long as there was something to do.
	for before := int64(-1); before != total && !closed; {
		before = total
		for after, end := "", false; !end; {
			var at string
			var moved []int64
			if err := s.store.repeat(ctx, false, func(f *Facts) (err error) {
				at, moved, err = g.next(s, ctx, f, after)
				if end = errors.Is(err, pgx.ErrNoRows); end {
					return nil
				}
				return err
			}); err != nil {
				return nil, err
			}
			after = at
			for i, n := range moved {
				out[i].Replaced += n
				total += n
			}
		}
	}
	var failure error
	err := owner.WithinFacts(ctx, func(f *Facts) error {
		use, err := f.q.WalletKeyUse(ctx, db.WalletKeyUseParams{KeyVersion: s.vault.current, Tables: g.tables})
		if err != nil {
			return err
		}
		for i, u := range use {
			out[i].Table, out[i].Left, out[i].Kept = u.TableName, u.Due, u.Kept
			if u.Due > 0 {
				failure = ErrRekeyLeft
			}
		}
		if failure != nil {
			return nil
		}
		if err = f.q.CloseWalletKeys(ctx, db.CloseWalletKeysParams{Columns: g.columns, KeyVersion: s.vault.current}); err != nil {
			return err
		}
		recorded, err := f.q.CountWalletRekeys(ctx, db.CountWalletRekeysParams{Mark: mark, Tables: g.tables})
		if recorded != total {
			failure = ErrRekeyForeign
		}
		return err
	})
	return out, errors.Join(err, failure)
}

// digest of an address under one key. Without the key there is none.
func (s *WalletAuth) digest(version int32, email string) []byte {
	k, err := s.vault.key(version)
	if err != nil {
		return nil
	}
	sum, _ := authn.EmailDigest(k.digest, email)
	return sum
}

// named finds the address behind a digest among those that the user has or had.
func (s *WalletAuth) named(known []string, version int32, digest []byte) (string, bool) {
	at := slices.IndexFunc(known, func(email string) bool { return hmac.Equal(s.digest(version, email), digest) })
	if at < 0 {
		return "", false
	}
	return known[at], true
}

func (s *WalletAuth) rekeyUser(ctx context.Context, f *Facts, after string) (string, []int64, error) {
	target, moved := s.vault.current, make([]int64, 3)
	user, err := f.q.NextWalletUserKey(ctx, db.NextWalletUserKeyParams{EntityID: s.entity, After: after, KeyVersion: target})
	if err != nil {
		return after, nil, err
	}
	changes, err := f.q.WalletChangeKeys(ctx, db.WalletChangeKeysParams{EntityID: s.entity, Uid: user.Uid})
	if err != nil {
		return after, nil, err
	}
	links, err := f.q.WalletTokenKeys(ctx, db.WalletTokenKeysParams{EntityID: s.entity, Uid: user.Uid, KeyVersion: target})
	if err != nil {
		return after, nil, err
	}
	// Whatever does not open is not known, and stays as it is.
	var known []string
	if email, e := s.vault.unseal(user.EmailKeyVersion, s.address(user.Uid), user.EmailCipher); e == nil {
		known = append(known, string(email))
	}
	for _, c := range changes {
		if email, e := s.vault.unseal(c.NewEmailKeyVersion, s.address(user.Uid), c.NewEmailCipher); e == nil {
			known = append(known, string(email))
		}
	}
	if email, ok := s.named(known, user.EmailHmacKeyVersion, user.EmailHmac); ok && min(user.EmailHmacKeyVersion, user.EmailKeyVersion) < target {
		// Whoever has moved to an address since then got it sealed with the current key.
		sealed := user.EmailCipher
		if user.EmailKeyVersion < target {
			sealed = s.vault.seal(s.address(user.Uid), []byte(email))
		}
		if err = f.q.RekeyWalletUser(ctx, db.RekeyWalletUserParams{EntityID: s.entity, Uid: user.Uid, KeyVersion: target, EmailCipher: sealed, EmailHmac: s.digest(target, email)}); err != nil {
			return after, nil, err
		}
		moved[0]++
	}
	for _, c := range changes {
		old, first := s.named(known, c.NewEmailHmacKeyVersion, c.OldEmailHmac) // Both digests have one version.
		next, second := s.named(known, c.NewEmailHmacKeyVersion, c.NewEmailHmac)
		if !first || !second || min(c.NewEmailHmacKeyVersion, c.NewEmailKeyVersion) >= target {
			continue
		}
		// Proposed under the current key for a user of the older one, the address
		// is sealed with the current key already.
		sealed := c.NewEmailCipher
		if c.NewEmailKeyVersion < target {
			sealed = s.vault.seal(s.address(user.Uid), []byte(next))
		}
		if err = f.q.RekeyWalletChange(ctx, db.RekeyWalletChangeParams{EntityID: s.entity, ChangeID: c.ChangeID, KeyVersion: target,
			OldEmailHmac: s.digest(target, old), NewEmailCipher: sealed, NewEmailHmac: s.digest(target, next)}); err != nil {
			return after, nil, err
		}
		moved[1]++
	}
	for _, l := range links {
		email, ok := s.named(known, l.TargetEmailHmacKeyVersion, l.TargetEmailHmac)
		if !ok {
			continue
		}
		if err = f.q.RekeyWalletToken(ctx, db.RekeyWalletTokenParams{TokenHash: l.TokenHash, KeyVersion: target, TargetEmailHmac: s.digest(target, email)}); err != nil {
			return after, nil, err
		}
		moved[2]++
	}
	return user.Uid, moved, nil
}

func (s *WalletAuth) rekeyFactor(ctx context.Context, f *Facts, after string) (string, []int64, error) {
	row, err := f.q.NextWalletFactorKey(ctx, db.NextWalletFactorKeyParams{EntityID: s.entity, After: after, KeyVersion: s.vault.current})
	if err != nil {
		return after, nil, err
	}
	seed, closed := s.vault.unseal(row.SecretKeyVersion, s.seed(row.Uid, row.FactorID), row.SecretCipher)
	if closed != nil {
		return row.FactorID, nil, nil
	}
	return row.FactorID, []int64{1}, f.q.RekeyWalletFactor(ctx, db.RekeyWalletFactorParams{EntityID: s.entity, FactorID: row.FactorID, KeyVersion: s.vault.current,
		SecretCipher: s.vault.seal(s.seed(row.Uid, row.FactorID), seed)})
}

func (s *WalletAuth) rekeyMail(ctx context.Context, f *Facts, after string) (string, []int64, error) {
	row, err := f.q.NextWalletMailKey(ctx, db.NextWalletMailKeyParams{EntityID: s.entity, After: after, KeyVersion: s.vault.current})
	if err != nil {
		return after, nil, err
	}
	text, sealed, ok := s.vault.again(row.PayloadKeyVersion, s.envelope(row.MailID, row.Template), row.PayloadCipher)
	if !ok || !hmac.Equal(s.content(row.PayloadHmacKeyVersion, row.Template, text), row.PayloadHmac) {
		return row.MailID, nil, nil
	}
	return row.MailID, []int64{1}, f.q.RekeyWalletMail(ctx, db.RekeyWalletMailParams{EntityID: s.entity, MailID: row.MailID, KeyVersion: s.vault.current,
		PayloadHmac: s.content(s.vault.current, row.Template, text), PayloadCipher: sealed})
}
