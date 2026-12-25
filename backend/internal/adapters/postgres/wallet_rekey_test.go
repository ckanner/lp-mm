package postgres

import (
	"errors"
	"io"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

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
	tx := &scriptTx{fakeTx: &fakeTx{t: t, commitErr: commit}, script: slices.Clone(steps)}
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
	kyc := old.vault.kyc
	digest := kycDigest(kyc.keys[1].digest, "issuer", "U1", "A1", 1, "d1")
	kycTables := func(due int64) []any {
		return []any{use("kyc_drafts", due, 0), use("kyc_applications", due, 0), use("kyc_beneficial_owners", due, 0), use("kyc_paired_reviews", due, 0), use("kyc_review_events", due, 0), use("kyc_attachments", due, 0)}
	}
	pair := db.KycPairKeysRow{ReviewID: "P1", ApplicationID: "A1", Version: 1, Kind: "RESUME", Revision: 2, ProposedBy: "ops-1", ReasonCode: "TEST", Reference: "case-1"}
	ended := pair
	ended.Status, ended.DecidedBy, ended.DecisionRequest, ended.DecisionCode, ended.DecisionReference = "APPROVED", "ops-2", "R2", "FINE", "case-2"
	why, yes := kyc.seal(kycReasonPlace("issuer", "U1", pair), []byte("why")), kyc.seal(kycDecisionPlace("issuer", "U1", ended), []byte("yes"))
	two := func(status, by, request, code, reference string, reason int32, answer []byte, key int32) []any {
		return []any{"P1", "A1", int64(1), "RESUME", int64(2), "ops-1", "TEST", "case-1", why, reason, status, by, request, code, reference, answer, key}
	}
	papers := []sqlStep{rowOf("NextWalletKycKey", "U1"),
		rowOf("KycDraftKeys", []any{"A1", int64(2), "BUSINESS", int32(3), kyc.seal(kycDraftPlace("issuer", "U1", "A1", 2, "BUSINESS", 3), []byte("{}")), int32(1)}), countOf("RekeyKycDraft", 1),
		rowOf("KycApplicationKeys", []any{"A1", int64(1), "BUSINESS", int32(3), digest, int32(1), kyc.seal(kycPlace("kyc_applications", "payload", "issuer", "U1", "A1", 1, "BUSINESS", 3), []byte(`{"digest":"d1"}`)), int32(1)}), countOf("RekeyKycApplication", 1),
		rowOf("KycOwnerKeys", []any{"A1", int64(1), "O1", true, "25.5", false, kyc.seal(kycPlace("kyc_beneficial_owners", "details", "issuer", "U1", "A1", 1, "O1", true, "25.5", false), []byte("{}")), int32(1)}), countOf("RekeyKycOwner", 1),
		// One waits, one is over, and one was ended under the next key already or was opened with it.
		rowOf("KycPairKeys", two("PENDING", "", "", "", "", 1, nil, 0), two("APPROVED", "ops-2", "R2", "FINE", "case-2", 1, yes, 1), two("APPROVED", "ops-2", "R2", "FINE", "case-2", 1, yes, 2), two("APPROVED", "ops-2", "R2", "FINE", "case-2", 2, yes, 1)),
		countOf("RekeyKycPair", 1), countOf("RekeyKycPair", 1), countOf("RekeyKycPair", 1), countOf("RekeyKycPair", 1),
		rowOf("KycNoteKeys", []any{int64(9), "A1", int64(1), int64(2), "ops-1", "OPERATOR", "PENDING_INTERNAL", "REJECTED_INTERNAL", "BLURRED", "Send it again.", "R1", "case-1",
			kyc.seal(kycPlace("kyc_review_events", "note", "issuer", "U1", "A1", 1, 2, "ops-1", "OPERATOR", "PENDING_INTERNAL", "REJECTED_INTERNAL", "BLURRED", "Send it again.", "R1", "case-1"), []byte("note")), int32(1)}), countOf("RekeyKycNote", 1),
		rowOf("KycDocumentKeys", []any{"D1", "ownerId", "O1", "image/png", int32(10), []byte{1, 2}, "quarantine/x", kyc.seal(kycPlace("kyc_attachments", "dek", "issuer", "U1", "D1", "ownerId", "O1", "image/png", 10, "0102", "quarantine/x"), make([]byte, 32)), int32(1)}), countOf("RekeyKycDocument", 1),
		gone("NextWalletKycKey"), gone("NextWalletKycKey")}
	rest := slices.Concat(opened(1, 10, use("wallet_totp_factors", 1, 0)), []sqlStep{factor, countOf("RekeyWalletFactor", 1), gone("NextWalletFactorKey"), gone("NextWalletFactorKey")}, closed(1, use("wallet_totp_factors", 0, 0)),
		opened(2, 11, use("wallet_mail_outbox", 1, 0)), []sqlStep{letter, countOf("RekeyWalletMail", 1), gone("NextWalletMailKey"), gone("NextWalletMailKey")}, closed(1, use("wallet_mail_outbox", 0, 0)),
		opened(8, 12, kycTables(1)...), papers, closed(9, kycTables(0)...))
	clear := append([]any{use("wallet_users", 0, 0), use("wallet_email_changes", 0, 1), use("wallet_email_tokens", 0, 1), use("wallet_totp_factors", 0, 0), use("wallet_mail_outbox", 0, 0)}, kycTables(0)...)
	last := func(rows ...any) sqlStep { return rowOf("WalletKeyUse", rows...) }
	steps := slices.Concat(first, rest, []sqlStep{last(clear...), rowOf("OtherWalletKeys")})
	got, err := rekeyRun(t, steps, nil)
	want := []Rekeyed{{"wallet_users", 1, 0, 0}, {"wallet_email_changes", 1, 0, 1}, {"wallet_email_tokens", 1, 0, 1}, {"wallet_totp_factors", 1, 0, 0}, {"wallet_mail_outbox", 1, 0, 0},
		{"kyc_drafts", 1, 0, 0}, {"kyc_applications", 1, 0, 0}, {"kyc_beneficial_owners", 1, 0, 0}, {"kyc_paired_reviews", 4, 0, 0}, {"kyc_review_events", 1, 0, 0}, {"kyc_attachments", 1, 0, 0}}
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
	if got, err = rekeyRun(t, slices.Concat(idle(none...), idle(use("wallet_totp_factors", 0, 0)), idle(use("wallet_mail_outbox", 0, 0)), idle(kycTables(0)...), []sqlStep{last(clear...), rowOf("OtherWalletKeys", []any{"wallet_beneficiaries", int64(3)}, []any{"wallet_payouts", int64(1)})}), nil); err != ErrRekeyOther ||
		len(got) != 13 || got[11] != (Rekeyed{"wallet_beneficiaries", 0, 3, 0}) || got[12] != (Rekeyed{"wallet_payouts", 0, 1, 0}) {
		t.Error("tables nobody replaces", got, err)
	}
	// Somebody wrote to the first table after it was closed. That comes before
	// whatever the tables beyond the groups still need.
	late := append([]any{use("wallet_users", 2, 3)}, clear[1:]...)
	if got, err = rekeyRun(t, slices.Concat(idle(none...), idle(use("wallet_totp_factors", 0, 0)), idle(use("wallet_mail_outbox", 0, 0)), idle(kycTables(0)...), []sqlStep{last(late...), rowOf("OtherWalletKeys", []any{"wallet_payouts", int64(1)})}), nil); err != ErrRekeyClosed ||
		len(got) != 12 || got[0] != (Rekeyed{"wallet_users", 0, 2, 3}) || got[11].Left != 1 {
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
			rowOf("NextWalletMailKey", "M2", "mail.verifyEmail", make([]byte, 32), int32(1), old.vault.seal(old.envelope("M2", "mail.verifyEmail"), []byte("{}")), int32(1)), gone("NextWalletMailKey")}, closed(0, use("wallet_mail_outbox", 0, 2)), idle(kycTables(0)...),
		[]sqlStep{last(append([]any{clear[0], clear[1], clear[2], use("wallet_totp_factors", 0, 1), use("wallet_mail_outbox", 0, 2)}, kycTables(0)...)...), rowOf("OtherWalletKeys")})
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

// Whatever was moved, changed or signed for something else stays as it is.
func TestWalletRekeyPapers(t *testing.T) {
	old := newKeyFor(t, New(nil), "issuer", 1).vault.kyc
	sealed := func(place []byte, text string) []byte { return old.seal(place, []byte(text)) }
	version := kycPlace("kyc_applications", "payload", "issuer", "U1", "A1", 1, "BUSINESS", 3)
	digest := kycDigest(old.keys[1].digest, "issuer", "U1", "A1", 1, "d1")
	tx := &scriptTx{fakeTx: &fakeTx{t: t}, script: []sqlStep{rowOf("NextWalletKycKey", "U1"),
		rowOf("KycDraftKeys", []any{"A1", int64(3), "BUSINESS", int32(3), sealed(kycDraftPlace("issuer", "U1", "A1", 2, "BUSINESS", 3), "{}"), int32(1)}),
		rowOf("KycApplicationKeys", []any{"A1", int64(1), "BUSINESS", int32(3), digest, int32(1), sealed(version, `{"digest":"d2"}`), int32(1)},
			[]any{"A1", int64(1), "BUSINESS", int32(3), digest, int32(1), sealed(version, "no content"), int32(1)},
			[]any{"A1", int64(1), "BUSINESS", int32(3), digest, int32(7), sealed(version, `{"digest":"d1"}`), int32(1)},
			[]any{"A1", int64(1), "INDIVIDUAL", int32(3), digest, int32(1), sealed(version, `{"digest":"d1"}`), int32(1)}),
		rowOf("KycOwnerKeys", []any{"A1", int64(1), "O1", true, "30", false, sealed(kycPlace("kyc_beneficial_owners", "details", "issuer", "U1", "A1", 1, "O1", true, "25.5", false), "{}"), int32(1)}),
		rowOf("KycPairKeys", []any{"P1", "A1", int64(1), "RESUME", int64(2), "ops-1", "TEST", "case-1", []byte("sealed"), int32(1), "PENDING", "", "", "", "", []byte(nil), int32(0)},
			[]any{"P1", "A1", int64(1), "RESUME", int64(2), "ops-1", "TEST", "case-1", sealed(kycReasonPlace("issuer", "U1", db.KycPairKeysRow{ReviewID: "P1", ApplicationID: "A1", Version: 1, Kind: "RESUME", Revision: 2, ProposedBy: "ops-1", ReasonCode: "TEST", Reference: "case-1"}), "why"), int32(1),
				"REJECTED", "ops-2", "R2", "NO", "case-1", []byte("sealed"), int32(1)}),
		rowOf("KycNoteKeys", []any{int64(9), "A1", int64(1), int64(2), "ops-1", "OPERATOR", "A", "B", "C", "D", "R1", "case-1", []byte("sealed"), int32(1)}),
		rowOf("KycDocumentKeys", []any{"D1", "ownerId", "O2", "image/png", int32(10), []byte{1, 2}, "x", sealed(kycPlace("kyc_attachments", "dek", "issuer", "U1", "D1", "ownerId", "O1", "image/png", 10, "0102", "x"), "key"), int32(1)}),
	}}
	for _, k := range tx.script {
		tx.steps = append(tx.steps, k.step)
	}
	s := newKeyFor(t, New(tx), "issuer", 2, 1)
	if err := s.store.repeat(t.Context(), false, func(f *Facts) error {
		at, moved, err := s.rekeyKYC(t.Context(), f, "")
		if at != "U1" || !slices.Equal(moved, make([]int64, 6)) {
			t.Error("moved a row that does not open", at, moved)
		}
		return err
	}); err != nil || len(tx.script) != 0 {
		t.Fatal(err, tx.steps)
	}
	if _, err := NewWalletAuth(New(tx), "issuer", old, walletauth.Standard()); err == nil {
		t.Error("took a vault that has no keys for documents")
	}
}
