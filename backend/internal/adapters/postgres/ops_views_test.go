package postgres

import (
	"bytes"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// eachBreaks lets every one of the steps fail in turn.
func eachBreaks(t *testing.T, path []sqlStep, fn transactionCase) {
	t.Helper()
	for i, k := range path {
		runSQL(t, append(slices.Clone(path[:i]), sqlError(k.name, io.EOF)), fn, io.EOF)
	}
}

func priorLook(t *testing.T, s ops.Operator, intent ops.WalletIntent, saved []byte) []sqlStep {
	t.Helper()
	return []sqlStep{sqlError("ClaimOperation", pgx.ErrNoRows), rowOf("ReadOperation", intent.Action(), digestOf(t, s, intent), int64(9), "", "", "", false, saved, false)}
}

func TestOpsFieldView(t *testing.T) {
	desk := reviewDeskFor(t)
	s := reviewerOf("operator", id.WalletCompliance)
	c := ops.FieldView{OperationID: "L1", ApplicationID: "A1", Version: "2", Section: "NAME", Reference: "case-1"}
	var got ops.FieldLook
	look := func(f *Facts) (err error) {
		got, err = f.viewFields(t.Context(), s, desk, c)
		return err
	}
	opened := func(row db.WalletApplicationRow, owners ...db.WalletOwnersRow) []sqlStep {
		return []sqlStep{opClaim(), rowOf("WalletApplication", rowValues(row)...), listOf("WalletOwners", owners...)}
	}
	held, added := countOf("HoldViewer", 1), rowOf("AddFieldView", orderUS)
	path := append(opened(individual(t, "PENDING_INTERNAL")), held, added, rowOf("WalletViews", int64(2), int64(3)), opSave())
	deskPath(t, path, look)
	eachBreaks(t, path, look)
	runSQL(t, path, look, nil)
	want := ops.FieldDisclosure{Section: "NAME", ExpiresAt: opStamp(orderUS + 120000000), Fields: []ops.PlainField{{Field: "firstName", Value: "Synthetic"}, {Field: "lastName", Value: "Person"}}}
	if a := got.Receipt.Audit; got.Disclosure == nil || !reflect.DeepEqual(*got.Disclosure, want) || a.Section != "wallet" || a.Kind != "WALLET_VIEW_FIELDS" || a.ResourceID != "A1" || a.NewValue != "NAME" || a.Version != "2" || a.Reason != "case-1" || a.Actor != "ops-1" {
		t.Fatalf("%s", asJSON(got))
	}
	saved := asJSON(got.Receipt)
	for _, text := range []string{"Synthetic", "Person"} {
		if bytes.Contains(saved, []byte(text)) {
			t.Error("a receipt with an answer")
		}
	}
	if runSQL(t, priorLook(t, s, c.Intent(s.Entity), saved), look, nil); got.Disclosure != nil || got.Receipt.OperationID != "L1" {
		t.Errorf("the answers again %s", asJSON(got))
	}
	for _, used := range [][]any{{int64(3), int64(3)}, {int64(1), int64(4)}} {
		deskFail(t, append(slices.Clone(path[:5]), rowOf("WalletViews", used...)), look, "VIEW_LIMITED")
	}
	if got.Disclosure != nil {
		t.Error("the answers in spite of the limit")
	}
	deskFail(t, []sqlStep{opClaim(), sqlError("WalletApplication", pgx.ErrNoRows)}, look, "NOT_FOUND")
	c.Section = "FUNDS"
	deskFail(t, path[:3], look, "NOT_FOUND")
	c.Section, c.OwnerID = "NAME", "O1"
	deskFail(t, path[:3], look, "NOT_FOUND")
	c.OwnerID = "a b"
	deskFail(t, nil, look, "INVALID_CONFIG")

	// One owner, for another purpose.
	row := individual(t, "ACTIVE")
	row.ApplicantType = "BUSINESS"
	vault := authFor(t, nil).kyc
	row.PayloadCipher = vault.seal(kycVersionPlace("issuer", "U1", "A1", 2, "BUSINESS", 3), []byte(`{"fields":{"companyName":"Example","registrationCountry":"HK"}}`))
	owner := db.WalletOwnersRow{OwnerID: "O1", Principal: true, Percent: "60", Controls: true, DetailsKeyVersion: 1}
	owner.DetailsCipher = vault.seal(kycOwnerPlace("issuer", "U1", "A1", 2, "O1", true, "60", true), []byte(`{"name":"Synthetic"}`))
	c.OwnerID, c.Section = "O1", "OWNER"
	runSQL(t, append(opened(row, owner), path[3:]...), look, nil)
	if got.Disclosure.OwnerID != "O1" || !reflect.DeepEqual(got.Disclosure.Fields, []ops.PlainField{{Field: "name", Value: "Synthetic"}}) || got.Receipt.Audit.NewValue != "OWNER O1" {
		t.Errorf("%s", asJSON(got))
	}
	desk = reviewDesk{Reviewing: desk.Reviewing}
	deskFail(t, opened(row, owner), look, kyc.Unopened)
	s = reviewerOf("ops-reader", id.WalletCustomers)
	deskFail(t, nil, look, "FORBIDDEN")
}

// What the staff has written is opened like a section, whatever the form is.
func TestOpsNotesView(t *testing.T) {
	desk := reviewDeskFor(t)
	s := reviewerOf("operator", id.WalletCompliance)
	c := ops.FieldView{OperationID: "L1", ApplicationID: "A1", Version: "2", Section: "NOTES", Reference: "case-1"}
	var got ops.FieldLook
	look := func(f *Facts) (err error) {
		got, err = f.viewFields(t.Context(), s, desk, c)
		return err
	}
	vault := authFor(t, nil).kyc
	note := db.WalletNotesRow{EventID: 5, ApplicationID: "A1", Version: 2, Revision: 3, Actor: "ops-1", Source: "OPERATOR", FromStatus: "ACTIVE", ToStatus: "SUSPENDED", ReasonCode: "CHECKED", RequestID: "R1", Reference: "case-0", NoteKeyVersion: 1}
	note.NoteCipher = vault.seal(kycNotePlace("issuer", "U1", db.KycNoteKeysRow(note)), []byte("Called the customer."))
	pair := db.WalletReasonsRow{ReviewID: "R2", ApplicationID: "A1", Version: 2, Kind: "RESUME", Revision: 3, ProposedBy: "ops-1", ReasonCode: "CHECKED", Reference: "case-2", ReasonKeyVersion: 1, Status: "REJECTED", DecidedBy: "ops-2", DecisionRequest: "R3", DecisionCode: "LOOKED", DecisionReference: "case-3", DecisionKeyVersion: 1}
	pair.ReasonCipher = vault.seal(kycReasonPlace("issuer", "U1", db.KycPairKeysRow(pair)), []byte("All is well."))
	pair.DecisionCipher = vault.seal(kycDecisionPlace("issuer", "U1", db.KycPairKeysRow(pair)), []byte("It is not."))
	late := pair
	late.ReviewID, late.DecisionCipher, late.DecisionKeyVersion = "R4", nil, 0
	late.ReasonCipher = vault.seal(kycReasonPlace("issuer", "U1", db.KycPairKeysRow(late)), []byte("Nobody came."))
	row := individual(t, "ACTIVE")
	row.SchemaVersion = 99 // The form is unknown, and still somebody has written this.
	open := []sqlStep{opClaim(), rowOf("WalletApplication", rowValues(row)...), listOf[db.WalletOwnersRow]("WalletOwners")}
	rest := []sqlStep{countOf("HoldViewer", 1), rowOf("AddFieldView", orderUS), rowOf("WalletViews", int64(2), int64(3)), opSave()}
	path := slices.Concat(open, []sqlStep{listOf("WalletNotes", note), listOf("WalletReasons", pair, late)}, rest)
	eachBreaks(t, path, look)
	runSQL(t, path, look, nil)
	if want := []ops.PlainField{{Field: "EVENT:3", Value: "Called the customer."}, {Field: "REVIEW:R2:REASON", Value: "All is well."}, {Field: "REVIEW:R2:DECISION", Value: "It is not."}, {Field: "REVIEW:R4:REASON", Value: "Nobody came."}}; !reflect.DeepEqual(got.Disclosure.Fields, want) || got.Receipt.Audit.NewValue != "NOTES" {
		t.Errorf("%s", asJSON(got))
	}
	if bytes.Contains(asJSON(got.Receipt), []byte("customer")) {
		t.Error("a receipt with a note")
	}
	// Moved to another event, the text does not open. The others are not shown alone.
	moved := note
	moved.Revision = 4
	deskFail(t, append(slices.Clone(open), listOf("WalletNotes", moved, note), listOf("WalletReasons", pair)), look, kyc.Unopened)
	deskFail(t, append(slices.Clone(open), listOf[db.WalletNotesRow]("WalletNotes"), listOf[db.WalletReasonsRow]("WalletReasons")), look, "NOT_FOUND")
	c.OwnerID = "O1"
	deskFail(t, open, look, kyc.Unopened) // An owner has no notes, only a form.
	c.OwnerID = ""
	desk = reviewDesk{Reviewing: desk.Reviewing}
	deskFail(t, open, look, kyc.Unopened)
}

func TestOpsPaperView(t *testing.T) {
	desk := reviewDeskFor(t)
	s := reviewerOf("operator", id.WalletCompliance)
	c := ops.PaperView{OperationID: "L1", ApplicationID: "A1", Version: "2", AttachmentID: "D1", Page: "2", Reference: "case-1"}
	var got ops.PaperLook
	look := func(f *Facts) (err error) {
		got, err = f.viewPaper(t.Context(), s, desk, c)
		return err
	}
	row := db.WalletPaperRow{Uid: "U1", AttachmentID: "D1", Slot: "passport", MediaType: "image/png", SizeBytes: 5, ContentSha256: bytes.Repeat([]byte{1}, 32), ObjectKey: "kyc/one", DekKeyVersion: 1}
	row.DekCipher = authFor(t, nil).kyc.seal(kycDocumentPlace("issuer", "U1", "D1", "passport", "", "image/png", 5, row.ContentSha256, "kyc/one"), []byte("the key"))
	of := func(status string, bound bool) sqlStep { return rowOf("WalletVersion", "U1", status, bound) }
	path := []sqlStep{opClaim(), of("PENDING_INTERNAL", true), rowOf("WalletPaper", rowValues(row)...), countOf("HoldViewer", 1), rowOf("AddPaperView", int64(7)), rowOf("WalletViews", int64(2), int64(3)), opSave()}
	deskPath(t, path, look)
	eachBreaks(t, path, look)
	runSQL(t, path, look, nil)
	if p := got.Paper; got.View != 7 || p == nil || p.UID != "U1" || p.ID != "D1" || p.Slot != "passport" || p.MediaType != "image/png" || p.Size != 5 || p.SHA256 != strings.Repeat("01", 32) || p.Object != "kyc/one" || p.Key.Reveal() != "the key" {
		t.Fatal("not the document")
	}
	if a := got.Receipt.Audit; a.Section != "wallet" || a.Kind != "WALLET_VIEW_PAPER" || a.ResourceID != "A1" || a.NewValue != "D1:2" || a.Version != "2" || a.Reason != "case-1" {
		t.Errorf("%+v", a)
	}
	saved := asJSON(got.Receipt)
	if runSQL(t, priorLook(t, s, c.Intent(s.Entity), saved), look, nil); got.Paper != nil || got.View != 0 || got.Receipt.OperationID != "L1" {
		t.Error("the key again")
	}
	deskFail(t, append(slices.Clone(path[:5]), rowOf("WalletViews", int64(3), int64(3))), look, "VIEW_LIMITED")
	if got.Paper != nil {
		t.Error("the key in spite of the limit")
	}
	deskFail(t, []sqlStep{path[0], of("PENDING_INTERNAL", false)}, look, "NOT_FOUND")
	deskFail(t, []sqlStep{path[0], sqlError("WalletVersion", pgx.ErrNoRows)}, look, "NOT_FOUND")
	deskFail(t, []sqlStep{path[0], path[1], sqlError("WalletPaper", pgx.ErrNoRows)}, look, "ATTACHMENT_NOT_READY")
	moved := row
	moved.ObjectKey = "kyc/two"
	deskFail(t, []sqlStep{path[0], path[1], rowOf("WalletPaper", rowValues(moved)...)}, look, kyc.Unopened)
	whole := desk
	desk.Preview = false
	deskFail(t, path[:2], look, kyc.NoPreview)
	desk = reviewDesk{Reviewing: whole.Reviewing}
	deskFail(t, path[:2], look, kyc.Unopened)
	desk = whole
	c.Page = "0"
	deskFail(t, nil, look, "INVALID_CONFIG")
	s = reviewerOf("ops-reader", id.WalletCustomers)
	deskFail(t, nil, look, "FORBIDDEN")
}

// What the record says about the document, and which of them belong together.
func TestOpsPaperPurpose(t *testing.T) {
	version := func(status string) []sqlStep { return []sqlStep{rowOf("WalletVersion", "U1", status, true)} }
	recovery := func(change func(*db.WalletRecoveryCaseRow)) []sqlStep { return []sqlStep{caseOf(lostSeed(change))} }
	for name, c := range map[string]struct {
		paper, application string
		steps              []sqlStep
		want               db.AddPaperViewParams
		code               string
	}{
		"first review":        {"D1", "A7", version("PENDING_INTERNAL"), db.AddPaperViewParams{Purpose: "INITIAL_REVIEW", ApplicationID: "A7", Version: 5}, ""},
		"later":               {"D1", "A7", version("ACTIVE"), db.AddPaperViewParams{Purpose: "RECHECK", ApplicationID: "A7", Version: 5}, ""},
		"recovery":            {"P1", "", recovery(nil), db.AddPaperViewParams{Purpose: "RECOVERY_REVIEW"}, ""},
		"compared with":       {"P4", "", recovery(nil), db.AddPaperViewParams{Purpose: "RECOVERY_REVIEW", ApplicationID: "A1", Version: 2}, ""},
		"not compared with":   {"P3", "", recovery(nil), db.AddPaperViewParams{}, "NOT_FOUND"},
		"a password":          {"P1", "", recovery(forgotFund), db.AddPaperViewParams{}, "NOT_FOUND"},
		"over":                {"P1", "", recovery(func(at *db.WalletRecoveryCaseRow) { at.Progress = "EXPIRED" }), db.AddPaperViewParams{}, "CONFLICT"},
		"over, compared with": {"P2", "", recovery(func(at *db.WalletRecoveryCaseRow) { at.Progress = "REJECTED" }), db.AddPaperViewParams{}, "CONFLICT"},
		"no such request":     {"P1", "", []sqlStep{sqlError("WalletRecoveryCase", pgx.ErrNoRows)}, db.AddPaperViewParams{}, "NOT_FOUND"},
	} {
		view := db.AddPaperViewParams{AttachmentID: c.paper, ApplicationID: c.application}
		if c.application == "" {
			view.RecoveryID = "REC1"
		} else {
			view.Version = 5
		}
		run := func(f *Facts) error {
			got := view
			err := f.viewed(t.Context(), &got)
			c.want.AttachmentID, c.want.RecoveryID, c.want.Uid = c.paper, view.RecoveryID, "U1"
			if err == nil && got != c.want {
				t.Errorf("%s: %+v", name, got)
			}
			return opPublicError(err)
		}
		if c.code == "" {
			runSQL(t, c.steps, run, nil)
		} else {
			t.Log(name)
			deskFail(t, c.steps, run, c.code)
		}
	}
	// It is the request that the records name.
	desk, s := reviewDeskFor(t), reviewerOf("operator", id.WalletCompliance)
	row := db.WalletPaperRow{Uid: "U1", AttachmentID: "P1", Slot: "recoveryIdentity", MediaType: "image/png", SizeBytes: 10, ContentSha256: make([]byte, 32), ObjectKey: "o", DekKeyVersion: 1}
	row.DekCipher = authFor(t, nil).kyc.seal(kycDocumentPlace("issuer", "U1", "P1", "recoveryIdentity", "", "image/png", 10, row.ContentSha256, "o"), []byte("the key"))
	runSQL(t, []sqlStep{opClaim(), caseOf(lostSeed(nil)), rowOf("WalletPaper", rowValues(row)...), countOf("HoldViewer", 1), rowOf("AddPaperView", int64(7)), rowOf("WalletViews", int64(1), int64(1)), opSave()}, func(f *Facts) error {
		got, err := f.viewPaper(t.Context(), s, desk, ops.PaperView{OperationID: "L1", RecoveryID: "REC1", AttachmentID: "P1", Page: "1", Reference: "case-1"})
		if a := got.Receipt.Audit; err != nil || a.ResourceID != "REC1" || a.NewValue != "P1:1" || a.Version != "" {
			t.Errorf("%+v %v", a, err)
		}
		return err
	}, nil)
}

func TestPaperShown(t *testing.T) {
	for rows, code := range map[int64]string{1: "", 0: "CONFLICT"} {
		tx := &scriptTx{fakeTx: &fakeTx{t: t, steps: []step{countOf("PaperShown", rows).step}}, script: []sqlStep{countOf("PaperShown", rows)}, heard: map[string][]any{"PaperShown": nil}}
		err := New(tx).PaperShown(t.Context(), "issuer", 7, 3)
		if failure, _ := err.(*ops.Failure); (err == nil) != (code == "") || code != "" && (failure == nil || failure.Code != code) {
			t.Error(rows, err)
		}
		if !slices.Contains(tx.heard["PaperShown"], any(int64(7))) || !slices.Contains(tx.heard["PaperShown"], any("issuer")) || !slices.ContainsFunc(tx.heard["PaperShown"], func(x any) bool { return x == any(int32(3)) || x == any(pgtype.Int4{Int32: 3, Valid: true}) }) {
			t.Error(tx.heard)
		}
	}
}
