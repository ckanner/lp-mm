package postgres

import (
	"cmp"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

var recoveryDue = orderUS + 7*24*3600*1_000_000

// lostSeed waits for the first of two people, with everything that they need.
func lostSeed(change func(*db.WalletRecoveryCaseRow)) db.WalletRecoveryCaseRow {
	out := db.WalletRecoveryCaseRow{NowUs: orderUS, Uid: "U1", EmailMasked: "p***@example.test", UserStatus: "ACTIVE", Current: true, Kind: "LOST_TOTP", Status: "PENDING_REVIEW", Progress: "PENDING_REVIEW", SubmittedUs: orderUS, DueUs: recoveryDue,
		AttachmentID: "P1", Slot: "recoveryIdentity", MediaType: "image/png", SizeBytes: 10, State: "CLEAN", UploadedUs: orderUS, ScannedUs: orderUS, ApplicationID: "A1", Version: 2, Approvals: 3, ApplicationStatus: "ACTIVE", Papers: []string{"P2", "P4"}}
	if change != nil {
		change(&out)
	}
	return out
}

func forgotFund(at *db.WalletRecoveryCaseRow) {
	*at = db.WalletRecoveryCaseRow{NowUs: orderUS, Uid: "U1", UserStatus: "ACTIVE", Current: true, Kind: "LOST_FUND_PASSWORD", Status: "PENDING_REVIEW", Progress: "PENDING_REVIEW", FundRevision: pgtype.Int8{Int64: 2, Valid: true}, SubmittedUs: orderUS, DueUs: recoveryDue}
}

func caseOf(at db.WalletRecoveryCaseRow) sqlStep {
	return rowOf("WalletRecoveryCase", rowValues(at)...)
}

// unseenOf are the documents that are left to look at.
func unseenOf(papers ...string) sqlStep {
	out := sqlStep{step: step{name: "UnseenPapers"}}
	for _, paper := range papers {
		out.values = append(out.values, []any{paper})
	}
	return out
}

func digestOf(t *testing.T, s ops.Operator, intent protectedIntent) string {
	t.Helper()
	m, err := opAction(s, preparedCommand{protectedIntent: intent})
	if err != nil {
		t.Fatal(err)
	}
	return m.digest
}

func TestOpsRecoveryDecision(t *testing.T) {
	first, second := func(at *db.WalletRecoveryCaseRow) {}, func(at *db.WalletRecoveryCaseRow) {
		at.ReviewedBy, at.ReviewRequest, at.ReviewApplication, at.ReviewVersion, at.ReviewApprovals, at.Agreements = "ops-2", "R0", at.ApplicationID, at.Version, at.Approvals, 1
	}
	owner, user, intime, event := rowOf("WalletRecoveryOwner", "U1"), userRow("ACTIVE", 3, 2, true), countOf("EndWalletRecovery", 0), countOf("AddWalletEvent", 1)
	agreed, decided := countOf("ReviewWalletRecovery", 1), countOf("DecideWalletRecovery", 1)
	there, still, left := countOf("HoldReviewer", 1), rowOf("ReviewerLapsed", false), rowOf("ReviewerLapsed", true)
	looked := unseenOf()
	calm := []sqlStep{rowOf("MoveWalletUser", int64(4)), countOf("EndWalletIdentity", 1), countOf("AddWalletCooldown", 1), event}
	both := func(changes ...func(*db.WalletRecoveryCaseRow)) func(*db.WalletRecoveryCaseRow) {
		return func(at *db.WalletRecoveryCaseRow) {
			for _, change := range changes {
				change(at)
			}
		}
	}
	// What the page has shown. Whoever refuses may have seen anything.
	seen := map[string]string{"second": "2", "second about a password": "2", "not scanned, second": "2", "has not looked": "2",
		"the first one has left": "3", "another application": "3", "another version": "3", "a newer one was refused": "3", "another version by the first": "3", "the third one": "6",
		"has left since the page": "2", "somebody else since the page": "2", "never shown": "4", "too late": "1"}
	for name, c := range map[string]struct {
		consent     string
		at          func(*db.WalletRecoveryCaseRow)
		preview     bool
		then        []sqlStep
		to, outcome string
		code        string
	}{
		"first":                    {"AGREE", first, true, []sqlStep{intime, looked, agreed, event}, "PENDING_REVIEW", kyc.SecondWaits, ""},
		"second":                   {"AGREE", second, true, slices.Concat([]sqlStep{intime, there, still, looked, decided, countOf("RetireWalletFactor", 1)}, calm), "APPROVED", "APPLIED", ""},
		"second about a password":  {"AGREE", both(forgotFund, second), true, slices.Concat([]sqlStep{intime, there, still, decided}, calm), "APPROVED", "APPLIED", ""},
		"refused":                  {"REFUSE", first, false, []sqlStep{intime, decided, event}, "REJECTED", "APPLIED", ""},
		"refused by the first one": {"REFUSE", func(at *db.WalletRecoveryCaseRow) { at.ReviewedBy = "ops-1" }, false, []sqlStep{intime, decided, event}, "REJECTED", "APPLIED", ""},
		"refused for somebody else": {"REFUSE", func(at *db.WalletRecoveryCaseRow) {
			at.UserStatus, at.Current, at.State, at.ApplicationID = "DISABLED", false, "QUARANTINED", ""
		}, false, []sqlStep{intime, decided, event}, "REJECTED", "APPLIED", ""},
		"too late":                     {"AGREE", second, true, []sqlStep{countOf("EndWalletRecovery", 1), event}, "EXPIRED", kyc.SecondExpired, ""},
		"too late to refuse":           {"REFUSE", second, true, []sqlStep{countOf("EndWalletRecovery", 1), event}, "EXPIRED", kyc.SecondExpired, ""},
		"decided":                      {"AGREE", func(at *db.WalletRecoveryCaseRow) { at.Status, at.Progress = "REJECTED", "REJECTED" }, true, nil, "", "", kyc.Conflict},
		"disabled":                     {"AGREE", func(at *db.WalletRecoveryCaseRow) { at.UserStatus = "DISABLED" }, true, []sqlStep{intime}, "", "", kyc.Conflict},
		"changed since":                {"AGREE", func(at *db.WalletRecoveryCaseRow) { at.Current = false }, true, []sqlStep{intime}, "", "", kyc.Conflict},
		"twice by one":                 {"AGREE", both(forgotFund, func(at *db.WalletRecoveryCaseRow) { at.ReviewedBy = "ops-1" }), true, []sqlStep{intime, there, still}, "", "", kyc.SamePerson},
		"not scanned":                  {"AGREE", func(at *db.WalletRecoveryCaseRow) { at.State = "QUARANTINED" }, true, []sqlStep{intime}, "", "", ops.RecoveryUnchecked},
		"not scanned, second":          {"AGREE", both(second, func(at *db.WalletRecoveryCaseRow) { at.State = "REJECTED" }), true, []sqlStep{intime, there, still}, "", "", ops.RecoveryUnchecked},
		"the first one has left":       {"AGREE", second, true, []sqlStep{intime, there, left, looked, agreed, event}, "PENDING_REVIEW", kyc.SecondWaits, ""},
		"another application":          {"AGREE", both(second, func(at *db.WalletRecoveryCaseRow) { at.ReviewApplication = "A0" }), true, []sqlStep{intime, looked, agreed, event}, "PENDING_REVIEW", kyc.SecondWaits, ""},
		"another version":              {"AGREE", both(second, func(at *db.WalletRecoveryCaseRow) { at.ReviewVersion = 1 }), true, []sqlStep{intime, looked, agreed, event}, "PENDING_REVIEW", kyc.SecondWaits, ""},
		"a newer one was refused":      {"AGREE", both(second, func(at *db.WalletRecoveryCaseRow) { at.Approvals = 4 }), true, []sqlStep{intime, looked, agreed, event}, "PENDING_REVIEW", kyc.SecondWaits, ""},
		"another version by the first": {"AGREE", both(second, func(at *db.WalletRecoveryCaseRow) { at.ReviewedBy, at.ReviewVersion = "ops-1", 1 }), true, []sqlStep{intime, looked, agreed, event}, "PENDING_REVIEW", kyc.SecondWaits, ""},
		// Nobody is the second one, or the first one again, without knowing it.
		"somebody has agreed since":    {"AGREE", second, true, []sqlStep{intime, there, still, looked}, "", "", ops.RecoveryStale},
		"has left since the page":      {"AGREE", second, true, []sqlStep{intime, there, left, looked}, "", "", ops.RecoveryStale},
		"somebody else since the page": {"AGREE", both(second, func(at *db.WalletRecoveryCaseRow) { at.Agreements = 2 }), true, []sqlStep{intime, there, still, looked}, "", "", ops.RecoveryStale},
		"never shown":                  {"AGREE", second, true, []sqlStep{intime, there, still, looked}, "", "", ops.RecoveryStale},
		"the third one":                {"AGREE", both(second, func(at *db.WalletRecoveryCaseRow) { at.Agreements = 3 }), true, slices.Concat([]sqlStep{intime, there, still, looked, decided, countOf("RetireWalletFactor", 1)}, calm), "APPROVED", "APPLIED", ""},
		"refused after that":           {"REFUSE", second, false, []sqlStep{intime, decided, event}, "REJECTED", "APPLIED", ""},
		"nothing to compare":           {"AGREE", func(at *db.WalletRecoveryCaseRow) { at.ApplicationID = "" }, true, []sqlStep{intime}, "", "", ops.RecoveryUnmatched},
		"nobody can look":              {"AGREE", first, false, []sqlStep{intime}, "", "", kyc.NoPreview},
		"nobody can look, a password":  {"AGREE", forgotFund, false, []sqlStep{intime, agreed, event}, "PENDING_REVIEW", kyc.SecondWaits, ""},
		"has not looked":               {"AGREE", second, true, []sqlStep{intime, there, still, unseenOf("P2")}, "", "", ops.RecoveryUnseen},
	} {
		t.Run(name, func(t *testing.T) {
			s, desk := reviewerOf("operator", id.WalletCompliance), reviewDesk{Reviewing: Reviewing{Preview: c.preview}}
			s.RequestID = "REQ1"
			in := ops.RecoveryDecision{OperationID: "R1", RecoveryID: "REC1", ExpectedVersion: cmp.Or(seen[name], "1"), Consent: c.consent, Reason: "A remark."}
			var got ops.Receipt
			write := func(f *Facts) (err error) {
				got, err = f.decideRecovery(t.Context(), s, desk, in)
				return err
			}
			path := append([]sqlStep{opClaim(), owner, user, caseOf(lostSeed(c.at))}, c.then...)
			if c.code != "" {
				deskFail(t, path, write, c.code)
				return
			}
			path = append(path, opSave())
			runSQL(t, path, write, nil)
			if a := got.Audit; got.Status != c.outcome || a.Section != "wallet" || a.Kind != "WALLET_RECOVERY_"+c.consent || a.ResourceID != "REC1" || a.OldValue != "PENDING_REVIEW" || a.NewValue != c.to || a.Actor != "ops-1" || a.Reason != c.consent {
				t.Errorf("%s %+v", got.Status, got.Audit)
			}
			if strings.Contains(string(asJSON(got)), "remark") {
				t.Error("a receipt with a reason")
			}
			before := got
			interruptSQL(t, path, write)

			// The number again.
			intent, saved := in.Intent("issuer"), asJSON(before)
			old := func(then ...sqlStep) []sqlStep {
				return append([]sqlStep{sqlError("ClaimOperation", pgx.ErrNoRows), rowOf("ReadOperation", intent.Action(), digestOf(t, s, intent), int64(9), "", "", "", false, saved, false)}, then...)
			}
			if c.outcome == kyc.SecondExpired {
				runSQL(t, old(), write, nil)
				return
			}
			deskPath(t, old(rowOf("SameRecoveryReason", true)), write)
			runSQL(t, old(rowOf("SameRecoveryReason", true)), write, nil)
			if !reflect.DeepEqual(got, before) {
				t.Errorf("%+v", got)
			}
			deskFail(t, old(rowOf("SameRecoveryReason", false)), write, "OPERATION_MISMATCH")
		})
	}
	s, in := reviewerOf("operator", id.WalletCompliance), ops.RecoveryDecision{OperationID: "R1", RecoveryID: "REC1", ExpectedVersion: "2", Consent: "AGREE", Reason: "A remark."}
	write := func(f *Facts) error {
		_, err := f.decideRecovery(t.Context(), s, reviewDesk{Reviewing: Reviewing{Preview: true}}, in)
		return err
	}
	deskFail(t, []sqlStep{opClaim(), rowOf("WalletRecoveryOwner", "")}, write, "NOT_FOUND")
	// The week ends while the second one agrees.
	deskFail(t, []sqlStep{opClaim(), owner, user, caseOf(lostSeed(second)), intime, there, still, looked, sqlError("DecideWalletRecovery", &pgconn.PgError{Code: "23514", ConstraintName: "wallet_recovery_in_time"})}, write, kyc.Conflict)
	other := &pgconn.PgError{Code: "23514", ConstraintName: "wallet_recovery_two_people"}
	runSQL(t, []sqlStep{opClaim(), owner, user, caseOf(lostSeed(second)), intime, there, still, looked, sqlError("DecideWalletRecovery", other)}, write, other)
	in.Reason = " "
	deskFail(t, nil, write, "INVALID_CONFIG")
	s = reviewerOf("ops-reader", id.WalletCustomers)
	deskFail(t, nil, write, "FORBIDDEN")
}

// What the staff do is in the log of the customer, and where they sit is not.
func TestOpsRecoveryLog(t *testing.T) {
	at := lostSeed(func(at *db.WalletRecoveryCaseRow) { at.ReviewedBy = "ops-2" })
	steps := []sqlStep{countOf("RetireWalletFactor", 1), rowOf("MoveWalletUser", int64(4)), countOf("EndWalletIdentity", 1), countOf("AddWalletCooldown", 1), countOf("AddWalletEvent", 1)}
	tx := &scriptTx{fakeTx: &fakeTx{t: t}, script: slices.Clone(steps), heard: map[string][]any{"AddWalletEvent": nil, "AddWalletCooldown": nil}}
	for _, k := range steps {
		tx.steps = append(tx.steps, k.step)
	}
	if err := New(tx).WithinFacts(t.Context(), func(f *Facts) error {
		return f.release(t.Context(), "issuer", subject{}, at)
	}); err != nil {
		t.Fatal(err)
	}
	for _, x := range tx.heard["AddWalletEvent"] {
		if v, ok := x.(pgtype.Int4); ok && v.Valid {
			t.Error("the key of a digest that is not there", tx.heard["AddWalletEvent"])
		}
	}
	if !slices.Contains(tx.heard["AddWalletCooldown"], any(int32(24))) {
		t.Error("another cooldown", tx.heard["AddWalletCooldown"])
	}
}

func TestOpsRecoveryCase(t *testing.T) {
	s := reviewerOf("operator", id.WalletCompliance)
	console := New(nil)
	desk := console.reviews // Until somebody can show documents.
	var got ops.WalletRecovery
	read := func(f *Facts) error {
		out, err := f.readWallet(t.Context(), s, desk, ops.Query{Resource: "wallet-recovery", ID: "REC1"})
		got, _ = out.(ops.WalletRecovery)
		return err
	}
	passport := db.WalletPapersRow{AttachmentID: "P2", Slot: "passport", MediaType: "image/png", SizeBytes: 9, State: "CLEAN", UploadedUs: orderUS}
	papers := listOf("WalletPapers", passport, db.WalletPapersRow{AttachmentID: "P3", Slot: "passport", State: "PURGED", UploadedUs: orderUS})
	path := []sqlStep{caseOf(lostSeed(nil)), papers}
	deskPath(t, path, read)
	runSQL(t, path, read, nil)
	now := opStamp(orderUS)
	want := ops.WalletRecovery{AsOf: now, RecoveryID: "REC1", UID: "U1", Email: "p***@example.test", UserStatus: "ACTIVE", Kind: "LOST_TOTP", Status: "PENDING_REVIEW", Revision: "1", SubmittedAt: now, DueAt: opStamp(recoveryDue),
		Papers:        []ops.WalletPaper{{AttachmentID: "P1", Slot: "recoveryIdentity", MediaType: "image/png", SizeBytes: "10", State: "CLEAN", UploadedAt: now, ScannedAt: &now}},
		ApplicationID: "A1", Version: "2", ApplicationStatus: "ACTIVE", Enrolled: []ops.WalletPaper{{AttachmentID: "P2", Slot: "passport", MediaType: "image/png", SizeBytes: "9", State: "CLEAN", UploadedAt: now}},
		Actions: []string{"REFUSE"}, Blocked: kyc.NoPreview, Preview: "UNAVAILABLE", Unseen: []string{}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
	console.ReviewWallet(nil, Reviewing{Preview: true})
	desk = console.reviews
	looked := unseenOf()
	deskPath(t, append(slices.Clone(path), looked), read)
	runSQL(t, append(slices.Clone(path), looked), read, nil)
	if got.Blocked != "" || got.Preview != "READY" || got.Unseen == nil || len(got.Unseen) != 0 || !slices.Equal(got.Actions, []string{"AGREE", "REFUSE"}) {
		t.Errorf("%+v", got)
	}
	runSQL(t, append(slices.Clone(path), unseenOf("P1", "P4")), read, nil)
	if got.Blocked != ops.RecoveryUnseen || !slices.Equal(got.Unseen, []string{"P1", "P4"}) || !slices.Equal(got.Actions, []string{"REFUSE"}) {
		t.Errorf("%+v", got)
	}
	runSQL(t, []sqlStep{caseOf(lostSeed(forgotFund))}, read, nil)
	if got.Papers == nil || got.Enrolled == nil || len(got.Papers)+len(got.Enrolled) != 0 || got.ApplicationID+got.Version != "" || got.Blocked != "" {
		t.Errorf("%+v", got)
	}
	runSQL(t, []sqlStep{caseOf(lostSeed(func(at *db.WalletRecoveryCaseRow) { at.ApplicationID = "" }))}, read, nil)
	if got.Blocked != ops.RecoveryUnmatched || got.ApplicationID+got.Version != "" || len(got.Enrolled) != 0 || len(got.Papers) != 1 {
		t.Errorf("%+v", got)
	}
	over := lostSeed(func(at *db.WalletRecoveryCaseRow) {
		at.Status, at.Progress, at.ReviewedBy, at.ReviewedUs, at.ReviewReason, at.DecidedBy, at.DecidedUs, at.Reason, at.Agreements = "APPROVED", "APPROVED", "ops-2", orderUS, "first", "ops-3", orderUS, "second", 2
	})
	runSQL(t, []sqlStep{caseOf(over), papers}, read, nil)
	if got.Status != "APPROVED" || got.Revision != "4" || got.AgreedBy != "ops-2" || got.AgreedAt == nil || got.AgreedReason != "first" || got.DecidedBy != "ops-3" || got.DecidedAt == nil || got.Reason != "second" || got.Actions == nil || len(got.Actions) != 0 || got.Blocked != "" {
		t.Errorf("%+v", got)
	}
	// It is over, though nobody has written that yet.
	runSQL(t, []sqlStep{caseOf(lostSeed(func(at *db.WalletRecoveryCaseRow) { at.Progress = "EXPIRED" })), papers}, read, nil)
	if got.Status != "EXPIRED" || len(got.Actions) != 0 {
		t.Errorf("%+v", got)
	}
	agreed := caseOf(lostSeed(func(at *db.WalletRecoveryCaseRow) {
		at.ReviewedBy, at.ReviewedUs, at.ReviewApplication, at.ReviewVersion, at.ReviewApprovals, at.Agreements = "ops-2", orderUS, "A1", 2, 3, 1
	}))
	deskPath(t, []sqlStep{agreed, papers, countOf("HoldReviewer", 1), rowOf("ReviewerLapsed", true), looked}, read)
	runSQL(t, []sqlStep{agreed, papers, countOf("HoldReviewer", 1), rowOf("ReviewerLapsed", true), looked}, read, nil)
	if !got.AgreementLapsed || got.Revision != "3" || got.AgreedBy != "" || got.AgreedAt != nil || got.Blocked != "" {
		t.Errorf("%+v", got)
	}
	stays := []sqlStep{agreed, papers, countOf("HoldReviewer", 1), rowOf("ReviewerLapsed", false), looked}
	deskPath(t, stays, read)
	runSQL(t, stays, read, nil)
	if got.AgreementLapsed || got.Revision != "2" || got.AgreedBy != "ops-2" || got.AgreedAt == nil || got.Blocked != "" {
		t.Errorf("%+v", got)
	}
	deskFail(t, []sqlStep{sqlError("WalletRecoveryCase", pgx.ErrNoRows)}, read, "NOT_FOUND")
	s = reviewerOf("ops-reader", id.WalletCustomers)
	deskFail(t, nil, read, "FORBIDDEN")
}

func TestOpsRecoveries(t *testing.T) {
	s := reviewerOf("ops-reader", id.WalletCustomers)
	q := ops.Query{Resource: "wallet-recoveries", Limit: 1}
	var got ops.WalletRecoveryPage
	read := func(f *Facts) error {
		out, err := f.readWallet(t.Context(), s, reviewDesk{}, q)
		got, _ = out.(ops.WalletRecoveryPage)
		return err
	}
	clock := rowOf("HedgeClock", orderUS)
	one := db.WalletRecoveriesRow{RecoveryID: "REC2", Uid: "U1", EmailMasked: "p***@example.test", Kind: "LOST_TOTP", State: "REJECTED", Agreed: true, SubmittedUs: orderUS, DueUs: recoveryDue, DecidedUs: orderUS}
	path := []sqlStep{clock, listOf("WalletRecoveries", one, db.WalletRecoveriesRow{RecoveryID: "REC1", SubmittedUs: orderUS - 1})}
	deskPath(t, path, read)
	runSQL(t, path, read, nil)
	now := opStamp(orderUS)
	if want := (ops.WalletRecoveryItem{RecoveryID: "REC2", UID: "U1", Email: "p***@example.test", Kind: "LOST_TOTP", Status: "REJECTED", Agreed: true, SubmittedAt: now, DueAt: opStamp(recoveryDue), DecidedAt: &now}); len(got.Items) != 1 || !reflect.DeepEqual(got.Items[0], want) || got.NextCursor == "" || got.AsOf != now {
		t.Errorf("%+v", got)
	}
	next := got.NextCursor
	q.Cursor = next
	runSQL(t, []sqlStep{clock, listOf[db.WalletRecoveriesRow]("WalletRecoveries")}, read, nil)
	if got.Items == nil || len(got.Items) != 0 || got.NextCursor != "" {
		t.Errorf("%+v", got)
	}
	q.Cursor = ""
	for name, change := range map[string]func(*ops.Query){
		"a status": func(q *ops.Query) { q.Status = "LOST" }, "a kind": func(q *ops.Query) { q.Kind = "INDIVIDUAL" }, "a search": func(q *ops.Query) { q.Search = "a b" }, "a time": func(q *ops.Query) { q.From = "yesterday" },
		"an end before the start": func(q *ops.Query) { q.From, q.Until = "2026-12-02T00:00:00.000Z", "2026-12-01T00:00:00.000Z" }, "a cursor of another list": func(q *ops.Query) { q.Status, q.Cursor = "EXPIRED", next },
	} {
		before := q
		change(&q)
		t.Log(name)
		deskFail(t, nil, read, "INVALID_CONFIG")
		q = before
	}
	s = reviewerOf("operator", id.WalletPayouts)
	deskFail(t, nil, read, "FORBIDDEN")
}
