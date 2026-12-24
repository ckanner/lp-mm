package postgres

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
)

// rekeyTx answers both for the owner and for the service.
type rekeyTx struct{ *scriptTx }

func (tx *rekeyTx) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	_, err := tx.fakeTx.BeginTx(ctx, opts)
	return tx, err
}

func (tx *rekeyTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	k := tx.next(sql, args)
	rows := &riskRows{}
	for _, v := range k.values {
		rows.data = append(rows.data, v.([]any))
	}
	return rows, k.err
}

func newKeyFor(t *testing.T, store *Store, entity string, versions ...int32) *WalletAuth {
	t.Helper()
	keys := make([]VaultKey, len(versions))
	for i, v := range versions {
		keys[i] = walletSecret(v)
	}
	vault, err := NewWalletVault(keys[0], keys[1:]...)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewWalletAuth(store, entity, vault, walletauth.Standard())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func rekeyRun(t *testing.T, steps []sqlStep, commit error) ([]Rekeyed, error) {
	t.Helper()
	tx := &rekeyTx{&scriptTx{fakeTx: &fakeTx{t: t, commitErr: commit}, script: slices.Clone(steps)}}
	for _, k := range steps {
		tx.steps = append(tx.steps, k.step)
	}
	out, err := newKeyFor(t, New(tx), "issuer", 2, 1).Rekey(t.Context(), New(tx), "owner", "case-1")
	if len(tx.script) != 0 {
		t.Fatal("statements left", tx.steps)
	}
	return out, err
}

func use(name string, due, kept int64) []any { return []any{name, due, kept} }

func opened(columns, mark int64, rows ...any) []sqlStep {
	return []sqlStep{rowOf("WalletKeyUse", rows...), countOf("RegisterWalletKeys", columns), rowOf("OpenWalletKeys", columns, mark)}
}

func closed(count int64, rows ...any) []sqlStep {
	return []sqlStep{rowOf("WalletKeyUse", rows...), countOf("CloseWalletKeys", 1), rowOf("CountWalletRekeys", count)}
}

func TestWalletRekey(t *testing.T) {
	old := newKeyFor(t, New(nil), "issuer", 1)
	address := func(email string) []byte { return old.vault.seal(old.address("U1"), []byte(email)) }
	gone := func(name string) sqlStep { return sqlError(name, pgx.ErrNoRows) }
	change := func(id, from, to string) []any {
		return []any{id, old.digest(1, from), address(to), int32(1), old.digest(1, to), int32(1)}
	}
	link := func(email string) []any { return []any{[]byte(email), old.digest(1, email), int32(1)} }
	user := rowOf("NextWalletUserKey", "U1", address("c@example.test"), int32(1), old.digest(1, "c@example.test"), int32(1))
	factor := rowOf("NextWalletFactorKey", "F1", "U1", old.vault.seal(old.seed("U1", "F1"), []byte("SEED")), int32(1))
	letter := rowOf("NextWalletMailKey", "M1", "mail.verifyEmail", old.content(1, "mail.verifyEmail", []byte("{}")), int32(1), old.vault.seal(old.envelope("M1", "mail.verifyEmail"), []byte("{}")), int32(1))
	users := []any{use("wallet_users", 1, 0), use("wallet_email_changes", 1, 1), use("wallet_email_tokens", 1, 1)}
	none := []any{use("wallet_users", 0, 0), use("wallet_email_changes", 0, 1), use("wallet_email_tokens", 0, 1)}
	// The first address is known to nobody any more, the later ones are.
	first := slices.Concat(opened(6, 7, users...), []sqlStep{user,
		rowOf("WalletChangeKeys", change("C1", "a@example.test", "b@example.test"), change("C2", "b@example.test", "c@example.test"),
			[]any{"C3", old.digest(9, "x"), []byte("sealed under a key that is gone"), int32(9), make([]byte, 32), int32(9)}),
		rowOf("WalletTokenKeys", link("a@example.test"), link("c@example.test")),
		countOf("RekeyWalletUser", 1), countOf("RekeyWalletChange", 1), countOf("RekeyWalletToken", 1), gone("NextWalletUserKey"), gone("NextWalletUserKey")}, closed(3, none...))
	rest := slices.Concat(opened(1, 10, use("wallet_totp_factors", 1, 0)), []sqlStep{factor, countOf("RekeyWalletFactor", 1), gone("NextWalletFactorKey"), gone("NextWalletFactorKey")}, closed(1, use("wallet_totp_factors", 0, 0)),
		opened(2, 11, use("wallet_mail_outbox", 1, 0)), []sqlStep{letter, countOf("RekeyWalletMail", 1), gone("NextWalletMailKey"), gone("NextWalletMailKey")}, closed(1, use("wallet_mail_outbox", 0, 0)))
	clear := []any{use("wallet_users", 0, 0), use("wallet_email_changes", 0, 1), use("wallet_email_tokens", 0, 1), use("wallet_totp_factors", 0, 0), use("wallet_mail_outbox", 0, 0)}
	last := func(rows ...any) sqlStep { return rowOf("WalletKeyUse", rows...) }
	steps := slices.Concat(first, rest, []sqlStep{last(clear...), rowOf("OtherWalletKeys")})
	got, err := rekeyRun(t, steps, nil)
	want := []Rekeyed{{"wallet_users", 1, 0, 0}, {"wallet_email_changes", 1, 0, 1}, {"wallet_email_tokens", 1, 0, 1}, {"wallet_totp_factors", 1, 0, 0}, {"wallet_mail_outbox", 1, 0, 0}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatal(got, err)
	}
	for i, k := range steps {
		if _, err = rekeyRun(t, append(slices.Clone(steps[:i]), sqlError(k.name, io.EOF)), nil); !errors.Is(err, io.EOF) {
			t.Error(i, k.name, err)
		}
	}
	if _, err = rekeyRun(t, steps[:3], io.EOF); !errors.Is(err, ErrCommitUnknown) {
		t.Error("commit", err)
	}

	// The version was closed. Nothing is touched, whether or not a row needs it.
	shut := opened(6, 7, users...)
	shut[2] = rowOf("OpenWalletKeys", int64(5), int64(7))
	if got, err = rekeyRun(t, shut, nil); err != ErrRekeyClosed || got != nil {
		t.Error(got, err)
	}
	idle := func(tables ...any) []sqlStep {
		s := opened(0, 0, tables...)
		s[2] = rowOf("OpenWalletKeys", int64(0), int64(0))
		return append(s, closed(0, tables...)...)
	}
	if got, err = rekeyRun(t, slices.Concat(idle(none...), idle(use("wallet_totp_factors", 0, 0)), idle(use("wallet_mail_outbox", 0, 0)), []sqlStep{last(clear...), rowOf("OtherWalletKeys", []any{"kyc_drafts", int64(3)}, []any{"wallet_payouts", int64(1)})}), nil); err != ErrRekeyOther ||
		len(got) != 7 || got[5] != (Rekeyed{"kyc_drafts", 0, 3, 0}) || got[6] != (Rekeyed{"wallet_payouts", 0, 1, 0}) {
		t.Error("tables nobody replaces", got, err)
	}
	// Somebody wrote to the first table after it was closed. That comes before
	// whatever the tables beyond the groups still need.
	late := append([]any{use("wallet_users", 2, 3)}, clear[1:]...)
	if got, err = rekeyRun(t, slices.Concat(idle(none...), idle(use("wallet_totp_factors", 0, 0)), idle(use("wallet_mail_outbox", 0, 0)), []sqlStep{last(late...), rowOf("OtherWalletKeys", []any{"wallet_payouts", int64(1)})}), nil); err != ErrRekeyClosed ||
		len(got) != 6 || got[0] != (Rekeyed{"wallet_users", 0, 2, 3}) || got[5].Left != 1 {
		t.Error("a late row", got, err)
	}

	// Rows that do not open, or not to what their digest says, stay as they are.
	odd := slices.Concat(opened(6, 7, users...), []sqlStep{
		rowOf("NextWalletUserKey", "U1", address("c@example.test"), int32(1), old.digest(1, "d@example.test"), int32(1)), rowOf("WalletChangeKeys"), rowOf("WalletTokenKeys"),
		rowOf("NextWalletUserKey", "U2", address("c@example.test"), int32(1), old.digest(1, "c@example.test"), int32(1)), rowOf("WalletChangeKeys"), rowOf("WalletTokenKeys"), gone("NextWalletUserKey"),
		rowOf("WalletKeyUse", use("wallet_users", 2, 0), use("wallet_email_changes", 0, 0), use("wallet_email_tokens", 0, 0))})
	if got, err = rekeyRun(t, odd, nil); !errors.Is(err, ErrRekeyLeft) || len(got) != 3 || got[0] != (Rekeyed{"wallet_users", 0, 2, 0}) {
		t.Error(got, err)
	}
	broken := slices.Concat(idle(none...), opened(1, 0, use("wallet_totp_factors", 0, 1)), []sqlStep{rowOf("NextWalletFactorKey", "F1", "U1", []byte("sealed"), int32(1)), gone("NextWalletFactorKey")}, closed(0, use("wallet_totp_factors", 0, 1)),
		opened(2, 0, use("wallet_mail_outbox", 0, 2)), []sqlStep{rowOf("NextWalletMailKey", "M1", "mail.verifyEmail", make([]byte, 32), int32(1), []byte("sealed"), int32(1)),
			rowOf("NextWalletMailKey", "M2", "mail.verifyEmail", make([]byte, 32), int32(1), old.vault.seal(old.envelope("M2", "mail.verifyEmail"), []byte("{}")), int32(1)), gone("NextWalletMailKey")}, closed(0, use("wallet_mail_outbox", 0, 2)),
		[]sqlStep{last(clear[0], clear[1], clear[2], use("wallet_totp_factors", 0, 1), use("wallet_mail_outbox", 0, 2)), rowOf("OtherWalletKeys")})
	if got, err = rekeyRun(t, broken, nil); err != nil || got[3] != (Rekeyed{"wallet_totp_factors", 0, 0, 1}) || got[4] != (Rekeyed{"wallet_mail_outbox", 0, 0, 2}) {
		t.Error(got, err)
	}
	// The address of a proposed change may be sealed with the current key before.
	mixed := newKeyFor(t, New(nil), "issuer", 2, 1)
	early := change("C2", "c@example.test", "d@example.test")
	early[2], early[3] = mixed.vault.seal(mixed.address("U1"), []byte("d@example.test")), int32(2)
	half := slices.Concat(opened(6, 7, users...), []sqlStep{user, rowOf("WalletChangeKeys", early), rowOf("WalletTokenKeys"), countOf("RekeyWalletUser", 1), countOf("RekeyWalletChange", 1),
		gone("NextWalletUserKey"), gone("NextWalletUserKey")}, closed(3, none...))
	// Two rows were replaced here, and three entries were written.
	if got, err = rekeyRun(t, half, nil); !errors.Is(err, ErrRekeyForeign) || got[1].Replaced != 1 {
		t.Error(got, err)
	}
	if _, err = newKeyFor(t, New(nil), "issuer", 2).Rekey(t.Context(), nil, "owner", "case-1"); err != ErrInvalid {
		t.Error("without an owner", err)
	}
}
