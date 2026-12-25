package postgres

import (
	"bytes"
	"io"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

func reviewed(status string, revision int64, final, released bool) sqlStep {
	return rowOf("LockKycApplication", "U1", "INDIVIDUAL", "OPENING", status, revision, final, released, "en-US")
}

// held is the lock on the request number, and over ends the question about it.
var held, over = countOf("GuardChannel", 1), countOf("CloseChannelLookup", 1)

func pgText(s string) pgtype.Text { return pgtype.Text{String: s, Valid: true} }

// asked is where the request to the provider stands.
// asked is a step that was looked up five times, the last time four seconds ago.
func asked(status, owner, reference, code string, attempts, forgiven int32) sqlStep {
	return rowOf("LockKycStep", status, pgText("sim"), pgText("sandbox"), attempts, forgiven, owner, int32(5), stamp(walletAt.Add(-4*time.Second)), false, stamp(walletAt.Add(-time.Hour)), reference, code, stamp(walletAt))
}

func staffOrder(action kyc.Action) kyc.Order {
	o := kyc.Order{RequestID: "R1", By: "ops-1", Reference: "case-1", ID: "A1", Version: 2, Revision: 3, Action: action, Code: "TEST"}
	if action == kyc.Reject {
		o.Reason, o.Note = "Send it again.", "Blurred."
	}
	return o
}

func TestWalletReviewApplication(t *testing.T) {
	var got kyc.Verdict
	var in kyc.Order
	review := func(s *WalletAuth) (err error) {
		got, err = s.ReviewApplication(t.Context(), in)
		return err
	}
	fresh, move, event := sqlError("KycReviewRequest", pgx.ErrNoRows), countOf("MoveKycApplication", 1), rowOf("AddKycReview", stamp(walletAt))
	shut, open := rowOf("KycStepsOpen", false), rowOf("KycStepsOpen", true)
	refuse := func(code string) error { return walletauth.Refusal{Code: code} }
	for name, c := range map[string]struct {
		action   kyc.Action
		from, to string
		between  []sqlStep
	}{
		"approve":       {kyc.Approve, "PENDING_INTERNAL", "APPROVED_INTERNAL", []sqlStep{countOf("AddKycStep", 1)}},
		"reject":        {kyc.Reject, "PENDING_INTERNAL", "REJECTED_INTERNAL", nil},
		"suspend":       {kyc.Suspend, "ACTIVE", "SUSPENDED", []sqlStep{countOf("SetWalletAccountStatus", 1)}},
		"suspend early": {kyc.Suspend, "VA_OPENED", "PROVISIONING_REVIEW", nil},
		"resume":        {kyc.Resume, "SUSPENDED", "ACTIVE", []sqlStep{rowOf("KycDisputed", false), countOf("SetWalletAccountStatus", 1)}},
		"close":         {kyc.Close, "PENDING_KYC_VENDOR", "CLOSED", []sqlStep{shut, rowOf("KycBankOpen", false)}},
		"retry":         {kyc.Retry, "PENDING_KYC_VENDOR", "PENDING_KYC_VENDOR", []sqlStep{asked("FAILED", "", "", "RATE_LIMITED", 5, 0), countOf("ResendKycStep", 1)}},
	} {
		in = staffOrder(c.action)
		steps := append(append([]sqlStep{held, reviewed(c.from, 3, false, false), fresh}, c.between...), move, event)
		if c.action == kyc.Close {
			steps = append(steps, over)
		}
		numberedPath(t, name, 3, steps, nil, review)
		if err := walletRun(t, steps, nil, review); err != nil || got != (kyc.Verdict{Status: c.to, Revision: 4, At: walletAt}) {
			t.Error(name, got, err)
		}
		if err := walletRun(t, steps, io.EOF, review); err != walletauth.ErrUnknown || got != (kyc.Verdict{}) {
			t.Error("commit", name, got, err)
		}
	}
	in = staffOrder(kyc.Release)
	numberedPath(t, "release", 3, []sqlStep{held, reviewed("REJECTED_KYC_VENDOR", 3, true, false), fresh, move, event}, nil, review)

	in = staffOrder(kyc.Approve)
	numberedPath(t, "seen an older one", 3, []sqlStep{held, reviewed("PENDING_INTERNAL", 4, false, false), fresh}, refuse(kyc.Stale), review)
	numberedPath(t, "too late", 3, []sqlStep{held, reviewed("APPROVED_INTERNAL", 3, false, false), fresh}, walletauth.ErrConflict, review)
	if err := walletRun(t, []sqlStep{held, sqlError("LockKycApplication", pgx.ErrNoRows)}, nil, review); err != walletauth.ErrMissing {
		t.Error("not there", err)
	}
	// Another application has taken the number at the same moment. Nothing of this one stays.
	taken := sqlError("AddKycReview", &pgconn.PgError{Code: "23505", ConstraintName: "kyc_review_request"})
	if err := walletRun(t, []sqlStep{held, reviewed("PENDING_INTERNAL", 3, false, false), fresh, countOf("AddKycStep", 1), move, taken}, nil, review); err != walletauth.ErrConflict || got != (kyc.Verdict{}) {
		t.Error("one number for two", got, err)
	}
	if err := review(authFor(t, &scriptTx{fakeTx: &fakeTx{t: t, beginErr: io.EOF}})); err != walletauth.ErrUnknown {
		t.Error("nobody has looked for the number", err)
	}
	// The second try has not looked for it either, whatever the first one has found.
	again := []sqlStep{held, reviewed("PENDING_INTERNAL", 3, false, false), fresh, sqlError("AddKycStep", &pgconn.PgError{Code: "40P01"}), sqlError("GuardChannel", io.EOF)}
	if err := walletRun(t, again, nil, review); err != walletauth.ErrUnknown {
		t.Error("the second try", err)
	}
	in = staffOrder(kyc.Resume)
	if err := walletRun(t, []sqlStep{held, reviewed("SUSPENDED", 3, false, false), fresh, rowOf("KycDisputed", true)}, nil, review); err != refuse(kyc.Disputed) {
		t.Error("resumed in a dispute", err)
	}
	in = staffOrder(kyc.Suspend)
	if err := walletRun(t, []sqlStep{held, reviewed("ACTIVE", 3, false, false), fresh, countOf("SetWalletAccountStatus", 0)}, nil, review); err != walletauth.ErrUnavailable {
		t.Error("active without an account", err)
	}
	in = staffOrder(kyc.Close)
	at := reviewed("PENDING_KYC_VENDOR", 3, false, false)
	numberedPath(t, "still open", 3, []sqlStep{held, at, fresh, open}, refuse(kyc.RequestOpen), review)
	numberedPath(t, "bank still open", 3, []sqlStep{held, at, fresh, shut, rowOf("KycBankOpen", true)}, refuse(kyc.BankOpen), review)
	// The bank account belongs to the opening. A renewal ends without it.
	at.values = append([]any(nil), at.values...)
	at.values[2] = "RENEWAL"
	numberedPath(t, "renewal closed", 3, []sqlStep{held, at, fresh, shut, rowOf("KycBankOpen", true), move, event, over}, nil, review)
	in = staffOrder(kyc.Retry)
	for code, want := range map[string]error{kyc.Lost: refuse(kyc.Lost), kyc.Divergent: walletauth.ErrConflict} {
		numberedPath(t, code, 3, []sqlStep{held, reviewed("PENDING_KYC_VENDOR", 3, false, false), fresh, asked("FAILED", "", "V1", code, 1, 0)}, want, review)
	}
	numberedPath(t, "has not failed", 3, []sqlStep{held, reviewed("PENDING_KYC_VENDOR", 3, false, false), fresh, asked("UNKNOWN", "", "", "TIMEOUT", 1, 0)}, walletauth.ErrConflict, review)
	in = staffOrder(kyc.Release)
	for _, k := range []struct{ final, released bool }{{false, false}, {true, true}} {
		numberedPath(t, "nothing to release", 3, []sqlStep{held, reviewed("REJECTED_KYC_VENDOR", 3, k.final, k.released), fresh}, walletauth.ErrConflict, review)
	}
	in = kyc.Order{}
	if err := review(authFor(t, nil)); err == nil || err.(kyc.Refusal).Code != kyc.Invalid {
		t.Error("nobody decides nothing", err)
	}
}

// The same order again gets the first answer, and nothing else under its number.
func TestWalletReviewAgain(t *testing.T) {
	v := authFor(t, nil)
	event := db.AddKycReviewParams{ApplicationID: "A1", Version: 2, Revision: 4, Actor: "ops-1", Source: "OPERATOR", FromStatus: "PENDING_INTERNAL", ToStatus: "REJECTED_INTERNAL", ReasonCode: "TEST",
		CustomerReason: "Send it again.", RequestID: "R1", Reference: "case-1"}
	stored := func(note []byte, version int32) sqlStep {
		return rowOf("KycReviewRequest", "U1", "A1", int64(2), int64(4), "ops-1", "PENDING_INTERNAL", "REJECTED_INTERNAL", "TEST", "Send it again.", "case-1", note, version, stamp(walletAt))
	}
	var got kyc.Verdict
	in := staffOrder(kyc.Reject)
	in.Note = ""
	review := func(s *WalletAuth) (err error) {
		got, err = s.ReviewApplication(t.Context(), in)
		return err
	}
	now, plain := reviewed("PENDING_KYC_VENDOR", 9, false, false), stored(nil, 0)
	numberedPath(t, "without a note", 3, []sqlStep{held, now, plain}, nil, review)
	if err := walletRun(t, []sqlStep{held, now, plain}, nil, review); err != nil || got != (kyc.Verdict{Status: "REJECTED_INTERNAL", Revision: 4, At: walletAt}) {
		t.Error(got, err)
	}
	in.Note = "Blurred."
	sealed := stored(v.vault.kyc.seal(v.notePlace("U1", event), []byte("Blurred.")), 1)
	if err := walletRun(t, []sqlStep{held, now, sealed}, nil, review); err != nil {
		t.Error("with a note", err)
	}
	if err := walletRun(t, []sqlStep{held, now, stored(sealed.values[10].([]byte), 7)}, nil, review); err != walletauth.ErrUnknown {
		t.Error("nobody can compare it", err)
	}
	same := in
	for name, change := range map[string]func(*kyc.Order){
		"person": func(o *kyc.Order) { o.By = "ops-2" }, "case": func(o *kyc.Order) { o.Reference = "case-2" }, "application": func(o *kyc.Order) { o.ID = "A2" }, "version": func(o *kyc.Order) { o.Version = 1 },
		"revision": func(o *kyc.Order) { o.Revision = 4 }, "action": func(o *kyc.Order) { o.Action, o.Reason = kyc.Approve, "" }, "word": func(o *kyc.Order) { o.Code = "OTHER" },
		"reason": func(o *kyc.Order) { o.Reason = "No." }, "note": func(o *kyc.Order) { o.Note = "Fine." },
	} {
		in = same
		change(&in)
		if err := walletRun(t, []sqlStep{held, now, sealed}, nil, review); err != walletauth.ErrConflict {
			t.Error("another", name, err)
		}
	}
	// The same fields with another meaning: closed and not refused.
	in = same
	in.Action, in.Reason, in.Note = kyc.Close, "", ""
	other := stored(nil, 0)
	other.values[8] = ""
	if err := walletRun(t, []sqlStep{held, now, other}, nil, review); err != walletauth.ErrConflict {
		t.Error("another action", err)
	}
}

// A note opens beside what was decided, and nowhere else.
func TestWalletNoteSeals(t *testing.T) {
	s := authFor(t, nil)
	good := db.AddKycReviewParams{ApplicationID: "A1", Version: 2, Revision: 4, Actor: "ops-1", Source: "OPERATOR", FromStatus: "ACTIVE", ToStatus: "SUSPENDED", ReasonCode: "TEST", CustomerReason: "x", RequestID: "R1", Reference: "case-1"}
	place := s.notePlace("U1", good)
	for name, change := range map[string]func(*db.AddKycReviewParams){
		"application": func(e *db.AddKycReviewParams) { e.ApplicationID = "A2" }, "version": func(e *db.AddKycReviewParams) { e.Version = 1 }, "revision": func(e *db.AddKycReviewParams) { e.Revision = 5 },
		"actor": func(e *db.AddKycReviewParams) { e.Actor = "ops-2" }, "source": func(e *db.AddKycReviewParams) { e.Source = "SYSTEM" }, "from": func(e *db.AddKycReviewParams) { e.FromStatus = "SUSPENDED" },
		"to": func(e *db.AddKycReviewParams) { e.ToStatus = "ACTIVE" }, "word": func(e *db.AddKycReviewParams) { e.ReasonCode = "" }, "reason": func(e *db.AddKycReviewParams) { e.CustomerReason = "" },
		"request": func(e *db.AddKycReviewParams) { e.RequestID = "R2" }, "case": func(e *db.AddKycReviewParams) { e.Reference = "case-2" },
	} {
		other := good
		change(&other)
		if bytes.Equal(place, s.notePlace("U1", other)) {
			t.Error("the same place for another", name)
		}
	}
	if bytes.Equal(place, s.notePlace("U2", good)) {
		t.Error("the same place for another customer")
	}
}
