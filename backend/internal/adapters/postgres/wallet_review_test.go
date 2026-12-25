package postgres

import (
	"bytes"
	"errors"
	"io"
	"slices"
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
	if action == kyc.Approve {
		o.Checklist, o.Checked = 1, "documentValid,nameMatches"
	}
	if action == kyc.Reject {
		o.Reason, o.Note = "Send it again.", "Blurred."
	}
	if action.Paired() {
		o.Note = "Heard the customer."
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
	fresh, alone, move, event := sqlError("KycReviewRequest", pgx.ErrNoRows), sqlError("KycPairRequest", pgx.ErrNoRows), countOf("MoveKycApplication", 1), rowOf("AddKycReview", stamp(walletAt))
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
		"close":         {kyc.Close, "PENDING_KYC_VENDOR", "CLOSED", []sqlStep{shut, rowOf("KycBankOpen", false)}},
		"retry":         {kyc.Retry, "PENDING_KYC_VENDOR", "PENDING_KYC_VENDOR", []sqlStep{asked("FAILED", "", "", "RATE_LIMITED", 5, 0), countOf("ResendKycStep", 1)}},
	} {
		in = staffOrder(c.action)
		steps := append(append([]sqlStep{held, reviewed(c.from, 3, false, false), fresh, alone}, c.between...), move, event)
		if c.action == kyc.Close {
			steps = append(steps, over)
		}
		numberedPath(t, name, 4, steps, nil, review)
		if err := walletRun(t, steps, nil, review); err != nil || got != (kyc.Verdict{Status: c.to, Revision: 4, At: walletAt}) {
			t.Error(name, got, err)
		}
		if err := walletRun(t, steps, io.EOF, review); err != walletauth.ErrUnknown || got != (kyc.Verdict{}) {
			t.Error("commit", name, got, err)
		}
	}
	in = staffOrder(kyc.Approve)
	numberedPath(t, "seen an older one", 4, []sqlStep{held, reviewed("PENDING_INTERNAL", 4, false, false), fresh, alone}, refuse(kyc.Stale), review)
	numberedPath(t, "too late", 4, []sqlStep{held, reviewed("APPROVED_INTERNAL", 3, false, false), fresh, alone}, walletauth.ErrConflict, review)
	if err := walletRun(t, []sqlStep{held, sqlError("LockKycApplication", pgx.ErrNoRows)}, nil, review); err != walletauth.ErrMissing {
		t.Error("not there", err)
	}
	// Another application has taken the number at the same moment. Nothing of this one stays.
	taken := sqlError("AddKycReview", &pgconn.PgError{Code: "23505", ConstraintName: "kyc_review_request"})
	if err := walletRun(t, []sqlStep{held, reviewed("PENDING_INTERNAL", 3, false, false), fresh, alone, countOf("AddKycStep", 1), move, taken}, nil, review); err != walletauth.ErrConflict || got != (kyc.Verdict{}) {
		t.Error("one number for two", got, err)
	}
	if err := review(authFor(t, &scriptTx{fakeTx: &fakeTx{t: t, beginErr: io.EOF}})); err != walletauth.ErrUnknown {
		t.Error("nobody has looked for the number", err)
	}
	// The second try has not looked for it either, whatever the first one has found.
	again := []sqlStep{held, reviewed("PENDING_INTERNAL", 3, false, false), fresh, alone, sqlError("AddKycStep", &pgconn.PgError{Code: "40P01"}), sqlError("GuardChannel", io.EOF)}
	if err := walletRun(t, again, nil, review); err != walletauth.ErrUnknown {
		t.Error("the second try", err)
	}
	in = staffOrder(kyc.Suspend)
	if err := walletRun(t, []sqlStep{held, reviewed("ACTIVE", 3, false, false), fresh, alone, countOf("SetWalletAccountStatus", 0)}, nil, review); err != walletauth.ErrUnavailable {
		t.Error("active without an account", err)
	}
	in = staffOrder(kyc.Close)
	at := reviewed("PENDING_KYC_VENDOR", 3, false, false)
	numberedPath(t, "still open", 4, []sqlStep{held, at, fresh, alone, open}, refuse(kyc.RequestOpen), review)
	numberedPath(t, "bank still open", 4, []sqlStep{held, at, fresh, alone, shut, rowOf("KycBankOpen", true)}, refuse(kyc.BankOpen), review)
	// The bank account belongs to the opening. A renewal ends without it.
	at.values = append([]any(nil), at.values...)
	at.values[2] = "RENEWAL"
	numberedPath(t, "renewal closed", 4, []sqlStep{held, at, fresh, alone, shut, rowOf("KycBankOpen", true), move, event, over}, nil, review)
	in = staffOrder(kyc.Retry)
	for code, want := range map[string]error{kyc.Lost: refuse(kyc.Lost), kyc.Divergent: walletauth.ErrConflict} {
		numberedPath(t, code, 4, []sqlStep{held, reviewed("PENDING_KYC_VENDOR", 3, false, false), fresh, alone, asked("FAILED", "", "V1", code, 1, 0)}, want, review)
	}
	numberedPath(t, "has not failed", 4, []sqlStep{held, reviewed("PENDING_KYC_VENDOR", 3, false, false), fresh, alone, asked("UNKNOWN", "", "", "TIMEOUT", 1, 0)}, walletauth.ErrConflict, review)
	in = staffOrder(kyc.Release)
	for _, k := range []struct{ final, released bool }{{false, false}, {true, true}} {
		numberedPath(t, "nothing to release", 4, []sqlStep{held, reviewed("REJECTED_KYC_VENDOR", 3, k.final, k.released), fresh, alone}, walletauth.ErrConflict, review)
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
		return rowOf("KycReviewRequest", "U1", "A1", int64(2), int64(4), "ops-1", "PENDING_INTERNAL", "REJECTED_INTERNAL", "TEST", "Send it again.", "case-1", "", note, version, stamp(walletAt), int64(0), "")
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
	sealed := stored(v.kyc.seal(v.notePlace("U1", event), []byte("Blurred.")), 1)
	if err := walletRun(t, []sqlStep{held, now, sealed}, nil, review); err != nil {
		t.Error("with a note", err)
	}
	if err := walletRun(t, []sqlStep{held, now, stored(sealed.values[11].([]byte), 7)}, nil, review); err != walletauth.ErrUnknown {
		t.Error("nobody can compare it", err)
	}
	same := in
	for name, change := range map[string]func(*kyc.Order){
		"person": func(o *kyc.Order) { o.By = "ops-2" }, "case": func(o *kyc.Order) { o.Reference = "case-2" }, "application": func(o *kyc.Order) { o.ID = "A2" }, "version": func(o *kyc.Order) { o.Version = 1 },
		"revision": func(o *kyc.Order) { o.Revision = 4 }, "action": func(o *kyc.Order) { o.Action, o.Reason, o.Checklist, o.Checked = kyc.Approve, "", 1, "a" }, "word": func(o *kyc.Order) { o.Code = "OTHER" },
		"reason": func(o *kyc.Order) { o.Reason = "No." }, "note": func(o *kyc.Order) { o.Note = "Fine." },
	} {
		in = same
		change(&in)
		if err := walletRun(t, []sqlStep{held, now, sealed}, nil, review); err != walletauth.ErrConflict {
			t.Error("another", name, err)
		}
	}
	// An approval is another one with another list, and without its items.
	in = staffOrder(kyc.Approve)
	for name, k := range map[string]struct {
		version int64
		items   string
		want    error
	}{"the same": {1, in.Checked, nil}, "list": {2, in.Checked, walletauth.ErrConflict}, "items": {1, "nameMatches", walletauth.ErrConflict}} {
		row := stored(nil, 0)
		row.values[6], row.values[8], row.values[14], row.values[15] = "APPROVED_INTERNAL", "", k.version, k.items
		if err := walletRun(t, []sqlStep{held, now, row}, nil, review); err != k.want {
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

// pairRow is a review by two people while it is locked.
func pairRow(status, by string, revision int64, expired bool) sqlStep {
	return rowOf("LockKycPair", "P1", "A1", int64(2), "RESUME", revision, status, by, "ASKED", "case-9", expired)
}

// Two people: the first one opens a review, the second one agrees or refuses.
func TestWalletReviewPairs(t *testing.T) {
	var got kyc.Verdict
	var in kyc.Order
	review := func(s *WalletAuth) (err error) {
		got, err = s.ReviewApplication(t.Context(), in)
		return err
	}
	refuse := func(code string) error { return walletauth.Refusal{Code: code} }
	begin := func(status string, final bool) []sqlStep {
		return []sqlStep{held, reviewed(status, 3, final, false), sqlError("KycReviewRequest", pgx.ErrNoRows), sqlError("KycPairRequest", pgx.ErrNoRows)}
	}
	suspended := begin("SUSPENDED", false)
	nobody, fine, disputed := sqlError("LockKycPair", pgx.ErrNoRows), rowOf("KycDisputed", false), rowOf("KycDisputed", true)
	added, ended := rowOf("AddKycPair", stamp(walletAt)), rowOf("EndKycPair", stamp(walletAt))
	account, move, event := countOf("SetWalletAccountStatus", 1), countOf("MoveKycApplication", 1), rowOf("AddKycReview", stamp(walletAt))
	there, still := countOf("HoldReviewer", 1), rowOf("ReviewerLapsed", false)
	ask := staffOrder(kyc.Resume)
	agree := ask
	agree.Pair = "P1"
	no := agree
	no.Refuse = true
	waits := kyc.Verdict{Status: "SUSPENDED", Revision: 3, At: walletAt, Pair: "R1", Outcome: kyc.SecondWaits}
	over := func(outcome string) kyc.Verdict {
		return kyc.Verdict{Status: "SUSPENDED", Revision: 3, At: walletAt, Pair: "P1", Outcome: outcome}
	}
	for name, c := range map[string]struct {
		in    kyc.Order
		steps []sqlStep
		want  kyc.Verdict
		err   error
	}{
		"opened":                   {ask, []sqlStep{nobody, fine, added}, waits, nil},
		"opened in a dispute":      {ask, []sqlStep{nobody, disputed}, kyc.Verdict{}, refuse(kyc.Disputed)},
		"opened twice":             {ask, []sqlStep{pairRow("PENDING", "ops-2", 3, false), fine}, kyc.Verdict{}, refuse(kyc.Awaited)},
		"opened after a week":      {ask, []sqlStep{pairRow("PENDING", "ops-2", 3, true), fine, ended, added}, waits, nil},
		"agreed":                   {agree, []sqlStep{pairRow("PENDING", "ops-2", 3, false), there, still, ended, fine, account, move, event}, kyc.Verdict{Status: "ACTIVE", Revision: 4, At: walletAt, Pair: "P1"}, nil},
		"agreed with oneself":      {agree, []sqlStep{pairRow("PENDING", "ops-1", 3, false)}, kyc.Verdict{}, refuse(kyc.SamePerson)},
		"agreed with one who left": {agree, []sqlStep{pairRow("PENDING", "ops-2", 3, false), there, rowOf("ReviewerLapsed", true)}, kyc.Verdict{}, refuse(kyc.Lapsed)},
		"agreed to an old one":     {agree, []sqlStep{pairRow("PENDING", "ops-2", 2, false)}, kyc.Verdict{}, refuse(kyc.Stale)},
		"agreed too late":          {agree, []sqlStep{pairRow("PENDING", "ops-2", 3, true), ended}, over(kyc.SecondExpired), nil},
		"agreed twice":             {agree, []sqlStep{pairRow("APPROVED", "ops-2", 3, false)}, kyc.Verdict{}, walletauth.ErrConflict},
		"agreed to nothing":        {agree, []sqlStep{nobody}, kyc.Verdict{}, walletauth.ErrConflict},
		"refused":                  {no, []sqlStep{pairRow("PENDING", "ops-2", 3, false), ended}, over(kyc.SecondRefused), nil},
		"refused by oneself":       {no, []sqlStep{pairRow("PENDING", "ops-1", 3, false), ended}, over(kyc.SecondRefused), nil},
		"refused, an older one":    {no, []sqlStep{pairRow("PENDING", "ops-2", 2, false), ended}, over(kyc.SecondRefused), nil},
	} {
		in = c.in
		steps := slices.Concat(suspended, c.steps)
		numberedPath(t, name, 4, steps, c.err, review)
		if err := walletRun(t, steps, nil, review); err != c.err || got != c.want {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
	// Whatever else the number names is not this review.
	in = agree
	for i, other := range []any{"A2", int64(1), "RELEASE"} {
		row := pairRow("PENDING", "ops-2", 3, false)
		row.values[i+1] = other
		if err := walletRun(t, append(slices.Clone(suspended), row), nil, review); err != walletauth.ErrConflict {
			t.Error("another review", other, err)
		}
	}
	// A dispute since then takes the agreement back as well.
	if err := walletRun(t, append(slices.Clone(suspended), pairRow("PENDING", "ops-2", 3, false), there, still, ended, disputed), nil, review); err != refuse(kyc.Disputed) {
		t.Error("resumed in a dispute", err)
	}
	for rule, steps := range map[string][]sqlStep{"kyc_paired_reviews_pkey": {nobody, fine, sqlError("AddKycPair", &pgconn.PgError{Code: "23505", ConstraintName: "kyc_paired_reviews_pkey"})},
		"kyc_pair_request": {pairRow("PENDING", "ops-2", 3, false), there, still, sqlError("EndKycPair", &pgconn.PgError{Code: "23505", ConstraintName: "kyc_pair_request"})}} {
		if in = ask; rule == "kyc_pair_request" {
			in = agree
		}
		if err := walletRun(t, append(slices.Clone(suspended), steps...), nil, review); err != walletauth.ErrConflict {
			t.Error("one number for two", rule, err)
		}
	}
	in = staffOrder(kyc.Release)
	in.Pair = "P1"
	row := pairRow("PENDING", "ops-2", 3, false)
	row.values[3] = "RELEASE"
	steps := append(begin("REJECTED_KYC_VENDOR", true), row, there, still, ended, move, event)
	if err := walletRun(t, steps, nil, review); err != nil || got != (kyc.Verdict{Status: "REJECTED_KYC_VENDOR", Revision: 4, At: walletAt, Pair: "P1"}) {
		t.Error("released", got, err)
	}
}

// What is sealed opens for whoever reads the row afterwards: the same request again
// and the next key.
func TestWalletPairKept(t *testing.T) {
	sent := func(in kyc.Order, name string, steps ...sqlStep) (*WalletAuth, []any) {
		t.Helper()
		tx := &scriptTx{fakeTx: &fakeTx{t: t}, heard: map[string][]any{}, script: append([]sqlStep{held, reviewed("SUSPENDED", 3, false, false), sqlError("KycReviewRequest", pgx.ErrNoRows), sqlError("KycPairRequest", pgx.ErrNoRows)}, steps...)}
		for _, k := range tx.script {
			tx.steps = append(tx.steps, k.step)
		}
		s := authFor(t, tx)
		if _, err := s.ReviewApplication(t.Context(), in); err != nil {
			t.Fatal(err)
		}
		return s, tx.heard[name]
	}
	opens := func(s *WalletAuth, place []byte, given []any) {
		t.Helper()
		for _, v := range given {
			if sealed, ok := v.([]byte); ok {
				if text, err := s.kyc.unseal(s.kyc.current, place, sealed); err != nil || string(text) != "Heard the customer." {
					t.Error("does not open beside its row", err)
				}
				return
			}
		}
		t.Error("nothing was sealed", given)
	}
	in := staffOrder(kyc.Resume)
	s, given := sent(in, "AddKycPair", sqlError("LockKycPair", pgx.ErrNoRows), rowOf("KycDisputed", false), rowOf("AddKycPair", stamp(walletAt)))
	opens(s, kycReasonPlace("issuer", "U1", db.KycPairKeysRow{ReviewID: "R1", ApplicationID: "A1", Version: 2, Kind: "RESUME", Revision: 3, ProposedBy: "ops-1", ReasonCode: "TEST", Reference: "case-1"}), given)
	in.Pair, in.Refuse = "P1", true
	s, given = sent(in, "EndKycPair", pairRow("PENDING", "ops-2", 3, false), rowOf("EndKycPair", stamp(walletAt)))
	opens(s, kycDecisionPlace("issuer", "U1", db.KycPairKeysRow{ReviewID: "P1", ApplicationID: "A1", Version: 2, Kind: "RESUME", Revision: 3, ProposedBy: "ops-2", ReasonCode: "ASKED", Reference: "case-9", Status: "REJECTED", DecidedBy: "ops-1",
		DecisionRequest: "R1", DecisionCode: "TEST", DecisionReference: "case-1"}), given)
}

// What two people have done gets the same answer again as well.
func TestWalletPairAgain(t *testing.T) {
	v := authFor(t, nil)
	keys := db.KycPairKeysRow{ReviewID: "P1", ApplicationID: "A1", Version: 2, Kind: "RESUME", Revision: 3, ProposedBy: "ops-2", ReasonCode: "TEST", Reference: "case-1"}
	reason := v.kyc.seal(kycReasonPlace("issuer", "U1", keys), []byte("Heard the customer."))
	stored := func(status, by string) sqlStep {
		if status == "PENDING" {
			return rowOf("KycPairRequest", "U1", "P1", "A1", int64(2), "RESUME", int64(3), status, "ops-2", "TEST", "case-1", reason, int32(1), stamp(walletAt), "", "", "", "", []byte(nil), int32(0), stamp(walletAt))
		}
		k := keys
		k.Status, k.DecidedBy, k.DecisionRequest, k.DecisionCode, k.DecisionReference = status, by, "R1", "TEST", "case-1"
		return rowOf("KycPairRequest", "U1", "P1", "A1", int64(2), "RESUME", int64(3), status, "ops-2", "TEST", "case-1", reason, int32(1), stamp(walletAt), by, "R1", "TEST", "case-1",
			v.kyc.seal(kycDecisionPlace("issuer", "U1", k), []byte("Heard the customer.")), int32(1), stamp(walletAt.Add(time.Second)))
	}
	event := rowOf("KycReviewRequest", "U1", "A1", int64(2), int64(4), "ops-1", "SUSPENDED", "ACTIVE", "TEST", "", "case-1", "P1", []byte(nil), int32(0), stamp(walletAt.Add(time.Minute)), int64(0), "")
	none := sqlError("KycReviewRequest", pgx.ErrNoRows)
	now := []sqlStep{held, reviewed("ACTIVE", 9, false, false)}
	var got kyc.Verdict
	var in kyc.Order
	review := func(s *WalletAuth) (err error) {
		got, err = s.ReviewApplication(t.Context(), in)
		return err
	}
	ask := staffOrder(kyc.Resume)
	ask.RequestID, ask.By = "P1", "ops-2"
	agree := staffOrder(kyc.Resume)
	agree.Pair = "P1"
	no := agree
	no.Refuse = true
	then := walletAt.Add(time.Second)
	for name, c := range map[string]struct {
		in    kyc.Order
		steps []sqlStep
		want  kyc.Verdict
	}{
		"opened":  {ask, []sqlStep{none, stored("PENDING", "")}, kyc.Verdict{Status: "SUSPENDED", Revision: 3, At: walletAt, Pair: "P1", Outcome: kyc.SecondWaits}},
		"agreed":  {agree, []sqlStep{event, stored("APPROVED", "ops-1")}, kyc.Verdict{Status: "ACTIVE", Revision: 4, At: walletAt.Add(time.Minute), Pair: "P1"}},
		"refused": {no, []sqlStep{none, stored("REJECTED", "ops-1")}, kyc.Verdict{Status: "SUSPENDED", Revision: 3, At: then, Pair: "P1", Outcome: kyc.SecondRefused}},
		"expired": {agree, []sqlStep{none, stored("REJECTED", "system:expiry")}, kyc.Verdict{Status: "SUSPENDED", Revision: 3, At: then, Pair: "P1", Outcome: kyc.SecondExpired}},
	} {
		in = c.in
		steps := slices.Concat(now, c.steps)
		numberedPath(t, name, len(steps), steps, nil, review)
		if err := walletRun(t, steps, nil, review); err != nil || got != c.want {
			t.Errorf("%s: %+v %v", name, got, err)
		}
		for what, change := range map[string]func(*kyc.Order){"application": func(o *kyc.Order) { o.ID = "A2" }, "action": func(o *kyc.Order) { o.Action = kyc.Release }, "person": func(o *kyc.Order) { o.By = "ops-3" },
			"note": func(o *kyc.Order) { o.Note = "Other." }, "word": func(o *kyc.Order) { o.Code = "OTHER" }, "case": func(o *kyc.Order) { o.Reference = "case-2" }, "review": func(o *kyc.Order) { o.Pair = "P9" }} {
			if in = c.in; name == "expired" && what != "application" && what != "action" && what != "review" {
				continue // Nothing else was kept of it.
			}
			change(&in)
			if err := walletRun(t, steps, nil, review); err != walletauth.ErrConflict {
				t.Error("another", what, name, err)
			}
		}
	}
	in = no
	if err := walletRun(t, slices.Concat(now, []sqlStep{event, stored("APPROVED", "ops-1")}), nil, review); err != walletauth.ErrConflict {
		t.Error("refused what was agreed", err)
	}
	// Without the keys nobody can compare the words, and nothing new is sealed.
	blind := kycDesk{entity: "issuer"}
	if _, err := blind.opened(1, nil, reason); !errors.Is(err, ErrVaultKeys) {
		t.Error("opened without a key", err)
	}
	at := application{db.LockKycApplicationRow{Status: "ACTIVE", Revision: 3}, "A1", 2}
	noted := staffOrder(kyc.Suspend)
	noted.Note = "Seen."
	if _, refused, err := blind.settle(t.Context(), nil, &at, noted); refused.Code != kyc.Unopened || err != nil {
		t.Error("kept a note without a key", refused, err)
	}
}

// Both texts of a pair open beside everything that was said with them.
func TestWalletPairSeals(t *testing.T) {
	good := db.KycPairKeysRow{ReviewID: "P1", ApplicationID: "A1", Version: 2, Kind: "RESUME", Revision: 3, ProposedBy: "ops-2", ReasonCode: "TEST", Reference: "case-1", Status: "APPROVED", DecidedBy: "ops-1", DecisionRequest: "R1",
		DecisionCode: "FINE", DecisionReference: "case-2"}
	first, second := kycReasonPlace("issuer", "U1", good), kycDecisionPlace("issuer", "U1", good)
	if bytes.Equal(first, second) || bytes.Equal(first, kycReasonPlace("issuer", "U2", good)) || bytes.Equal(second, kycDecisionPlace("other", "U1", good)) {
		t.Error("the same place")
	}
	for name, c := range map[string]struct {
		change      func(*db.KycPairKeysRow)
		one, answer bool
	}{
		"number": {func(p *db.KycPairKeysRow) { p.ReviewID = "P2" }, true, true}, "application": {func(p *db.KycPairKeysRow) { p.ApplicationID = "A2" }, true, true}, "version": {func(p *db.KycPairKeysRow) { p.Version = 1 }, true, true},
		"kind": {func(p *db.KycPairKeysRow) { p.Kind = "RELEASE" }, true, true}, "revision": {func(p *db.KycPairKeysRow) { p.Revision = 4 }, true, true}, "first": {func(p *db.KycPairKeysRow) { p.ProposedBy = "ops-3" }, true, true},
		"word": {func(p *db.KycPairKeysRow) { p.ReasonCode = "OTHER" }, true, true}, "case": {func(p *db.KycPairKeysRow) { p.Reference = "case-3" }, true, true}, "answer": {func(p *db.KycPairKeysRow) { p.Status = "REJECTED" }, false, true},
		"second": {func(p *db.KycPairKeysRow) { p.DecidedBy = "ops-3" }, false, true}, "request": {func(p *db.KycPairKeysRow) { p.DecisionRequest = "R2" }, false, true}, "second word": {func(p *db.KycPairKeysRow) { p.DecisionCode = "" }, false, true},
		"second case": {func(p *db.KycPairKeysRow) { p.DecisionReference = "" }, false, true},
	} {
		other := good
		c.change(&other)
		if bytes.Equal(first, kycReasonPlace("issuer", "U1", other)) == c.one || bytes.Equal(second, kycDecisionPlace("issuer", "U1", other)) == c.answer {
			t.Error("the wrong place for another", name)
		}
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
