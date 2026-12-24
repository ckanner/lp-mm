package postgres

import (
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
)

var (
	draftText   = []byte(`{"fields":{"firstName":"Wei"}}`)
	draftWriter = kyc.Customer{UID: "U1", Revision: 3, Verified: true}
	draftPapers = rowOf("KycPapers", []any{"A1", "ownerId", "O1", "image/png", int32(7), []byte{0xab}, "CLEAN", stamp(walletAt)})
	draftRecord = kyc.Record{ID: "P1", Type: "BUSINESS", Revision: 4, Schema: 3, Content: draftText, SavedAt: walletAt,
		Papers: []kyc.Paper{{Document: kyc.Document{Slot: "ownerId", Owner: "O1"}, ID: "A1", MediaType: "image/png", SHA256: "ab", Status: "CLEAN", Size: 7, SentAt: walletAt}}}
)

func draftRow(t *testing.T, uid string) sqlStep {
	s := authFor(t, nil)
	return rowOf("KycDraft", "P1", int64(4), "BUSINESS", int32(3), s.vault.kyc.seal(kycDraftPlace("issuer", uid, "P1", 4, "BUSINESS", 3), draftText), int32(1), stamp(walletAt))
}

func TestWalletReadDraft(t *testing.T) {
	var got kyc.Record
	read := func(s *WalletAuth) (err error) {
		got, err = s.Draft(t.Context(), "U1")
		return err
	}
	_ = walletRun(t, []sqlStep{draftRow(t, "U1"), draftPapers}, nil, read)
	if !reflect.DeepEqual(got, draftRecord) {
		t.Error("another draft")
	}
	walletPath(t, "read", []sqlStep{draftRow(t, "U1"), draftPapers}, nil, read)
	if err := walletRun(t, []sqlStep{sqlError("KycDraft", pgx.ErrNoRows)}, nil, read); err != walletauth.ErrMissing {
		t.Error("no draft", err)
	}
	// The text of somebody else does not open, whoever put it here.
	if err := walletRun(t, []sqlStep{draftRow(t, "U2")}, nil, read); err != walletauth.ErrUnavailable || got.Content != nil {
		t.Error("the draft of another customer", err)
	}
}

func TestWalletSaveDraft(t *testing.T) {
	var got kyc.Record
	in := kyc.Record{ID: "P9", Type: "BUSINESS", Revision: 5, Schema: 3, Content: draftText}
	save := func(s *WalletAuth) (err error) {
		got, err = s.SaveDraft(t.Context(), draftWriter, in)
		return err
	}
	user := func(status string, identity int64, verified bool) sqlStep {
		return rowOf("LockWalletUser", status, identity, int64(1), verified)
	}
	live, free, saved := user("ACTIVE", 3, true), rowOf("KycUnderWay", false), rowOf("SaveKycDraft", stamp(walletAt))
	steps := []sqlStep{live, free, draftRow(t, "U1"), saved, draftPapers}
	walletPath(t, "saved", steps, nil, save)
	_ = walletRun(t, steps, nil, save)
	want := draftRecord
	want.Revision = 5
	if !reflect.DeepEqual(got, want) {
		t.Error("the number of the application changed", got.ID)
	}
	first := []sqlStep{live, free, sqlError("KycDraft", pgx.ErrNoRows), saved, draftPapers}
	stale := walletauth.Refusal{Code: kyc.Stale}
	if err := walletRun(t, first[:3], nil, save); err != stale {
		t.Error("changed a draft that is not there", err)
	}
	in.Revision = 1
	if err := walletRun(t, first, nil, save); err != nil || got.ID != "P9" || got.Revision != 1 {
		t.Error("the first draft", err)
	}
	walletPath(t, "a second first draft", steps[:3], stale, save)
	// The same change again, whose answer was lost. It is written once.
	in.Revision = 4
	repeated := []sqlStep{live, free, draftRow(t, "U1"), draftPapers}
	walletPath(t, "repeated", repeated, nil, save)
	if _ = walletRun(t, repeated, nil, save); !reflect.DeepEqual(got, draftRecord) {
		t.Error("another answer", got.ID)
	}
	for name, change := range map[string]func(*kyc.Record){
		"type":    func(r *kyc.Record) { r.Type = "INDIVIDUAL" },
		"version": func(r *kyc.Record) { r.Schema = 2 },
		"content": func(r *kyc.Record) { r.Content = append(slices.Clone(draftText), '\n') },
	} {
		same := in
		change(&in)
		if err := walletRun(t, repeated, nil, save); err != stale {
			t.Error("another", name, err)
		}
		in = same
	}
	if err := walletRun(t, []sqlStep{live, free, draftRow(t, "U2")}, nil, save); err != walletauth.ErrUnavailable {
		t.Error("compared with what does not open", err)
	}
	in.Revision = 0
	if err := walletRun(t, first[:3], nil, save); err != stale {
		t.Error("repeated what was never there", err)
	}
	walletPath(t, "under way", []sqlStep{live, rowOf("KycUnderWay", true)}, walletauth.ErrConflict, save)
	for _, c := range []struct {
		user sqlStep
		want walletauth.Refusal
	}{{user("DISABLED", 3, true), walletauth.ErrUnauthenticated}, {user("ACTIVE", 4, true), walletauth.ErrUnauthenticated}, {user("ACTIVE", 3, false), walletauth.ErrUnverified}} {
		walletPath(t, c.want.Code, slices.Clone([]sqlStep{c.user}), c.want, save)
	}
}
