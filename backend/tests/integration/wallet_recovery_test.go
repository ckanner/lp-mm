//go:build integration

package integration

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

// seen says that these two have looked at every document of each request that waits.
// The documents of these tests are made up and do not open.
func (d *walletTables) seen(t *testing.T) {
	t.Helper()
	d.past(t, `INSERT INTO kyc_attachment_views(entity_id,uid,attachment_id,application_id,version,recovery_id,viewer,purpose,request_id,reference,page,pages,shown_at)
 SELECT r.entity_id,r.uid,a.attachment_id,b.application_id,b.version,r.recovery_id,who,'RECOVERY_REVIEW','seen-'||gen_random_uuid(),'CASE-1',1,1,now()
 FROM wallet_recoveries r JOIN kyc_attachments a USING(entity_id,uid) LEFT JOIN LATERAL (SELECT * FROM kyc_application_attachments b WHERE b.uid=a.uid AND b.attachment_id=a.attachment_id LIMIT 1) b ON true
 CROSS JOIN unnest(ARRAY['compliance-a','compliance-b']) who WHERE r.status='PENDING_REVIEW' AND r.kind='LOST_TOTP' AND (b.version IS NOT NULL OR a.attachment_id=r.attachment_id)
 AND NOT EXISTS (SELECT FROM kyc_attachment_views v WHERE v.viewer=who AND v.recovery_id=r.recovery_id AND v.attachment_id=a.attachment_id)`)
}

// reviewers are two of the compliance staff.
func (d *walletTables) reviewers(t *testing.T) (one, two *staff) {
	t.Helper()
	store := d.console(t)
	return d.staff(t, store, "compliance-a", id.Operator, id.WalletCompliance), d.staff(t, store, "compliance-b", id.Operator, id.WalletCompliance)
}

// overtakes makes a change that somebody else waits for, and gives what becomes of that.
func (d *walletTables) overtakes(t *testing.T, hold, change string, other func() error) error {
	t.Helper()
	result := make(chan error, 1)
	requireOK(t, pgx.BeginFunc(t.Context(), d.a, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), hold); err != nil {
			return err
		}
		go func() { result <- other() }()
		if err := waitsFor(t, tx, result, someoneWaits); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), change)
		return err
	}))
	return <-result
}

// enrolled gives a customer an application with a passport.
func (d *walletTables) enrolled(t *testing.T, app, uid, status string) {
	t.Helper()
	for _, sql := range kycApplies(app, uid)[2:] {
		// Its number is no name for a document.
		d.run(t, strings.NewReplacer("@"+uid, "@"+app, "#"+uid, "#"+app, "~"+uid, "~"+app).Replace(sql))
	}
	if status != "PENDING_INTERNAL" {
		d.run(t, kycPath(app, 1, status)...)
	}
}

// verdict is a decision of somebody who has seen a request about which nobody has
// said anything yet, or the state that is named.
func verdict(number, consent, reason string, seen ...string) ops.RecoveryDecision {
	return ops.RecoveryDecision{OperationID: "op-" + strings.ToLower(rand.Text()), RecoveryID: number, ExpectedVersion: append(seen, "1")[0], Consent: consent, Reason: reason}
}

func (s *staff) says(t *testing.T, c ops.RecoveryDecision, want string) ops.Receipt {
	t.Helper()
	got, _ := s.asks(t, ops.Request{Command: c}, want).(ops.Receipt)
	return got
}

func (s *staff) recovery(t *testing.T, number string) ops.WalletRecovery {
	t.Helper()
	return s.asks(t, ops.Request{Query: ops.Query{Resource: "wallet-recovery", ID: number}}, "").(ops.WalletRecovery)
}

func (s *staff) recoveries(t *testing.T, q ops.Query) ops.WalletRecoveryPage {
	t.Helper()
	q.Resource = "wallet-recoveries"
	return s.asks(t, ops.Request{Query: q}, "").(ops.WalletRecoveryPage)
}

const recoveryPaper = "INSERT INTO kyc_attachments(entity_id,attachment_id,uid,slot,media_type,size_bytes,content_sha256,object_key,dek_cipher,dek_key_version) VALUES('issuer',"

// loses makes the request of a customer who has lost the authenticator.
func (d *walletTables) loses(t *testing.T, number, uid string, clean bool) {
	t.Helper()
	d.run(t, recoveryPaper+"@"+number+"@,'"+uid+"','recoveryIdentity','image/png',10,#"+number+"#,'recovery/"+number+"',~"+number+"~,1)")
	if clean {
		d.run(t, kycClean+"@"+number+"@")
	}
	d.run(t, "INSERT INTO wallet_recoveries(entity_id,recovery_id,uid,kind,attachment_id,identity_revision) SELECT entity_id,'"+number+"',uid,'LOST_TOTP',@"+number+"@,identity_revision FROM wallet_users WHERE uid='"+uid+"'")
	d.seen(t)
}

// forgets makes the request of one who has only forgotten the fund password.
func (d *walletTables) forgets(t *testing.T, number, uid string) {
	t.Helper()
	d.run(t, "INSERT INTO wallet_fund_passwords(entity_id,uid,revision,algorithm,memory_kib,iterations,parallelism,salt,password_hash) VALUES('issuer','"+uid+"',1,'ARGON2ID',19456,2,1,#salt#,#"+uid+"fund#)",
		"INSERT INTO wallet_recoveries(entity_id,recovery_id,uid,kind,fund_revision,identity_revision) SELECT entity_id,'"+number+"',uid,'LOST_FUND_PASSWORD',1,identity_revision FROM wallet_users WHERE uid='"+uid+"'")
}

// Who sees that there is a request, who sees whose it is, and what a decision leaves behind.
func TestWalletRecoveryConsole(t *testing.T) {
	logs := new(bytes.Buffer)
	usual := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(usual) })
	d := openTables(t, "00044_hedge_endings")
	d.run(t, kycApplies("app1", "u1")...)
	d.run(t, kycPath("app1", 1, "ACTIVE")...)
	d.loses(t, "r1", "u1", true)
	one, two := d.reviewers(t)
	viewer, payouts := d.staff(t, one.store, "viewer", id.OpsReader, id.WalletCustomers), d.staff(t, one.store, "payouts", id.Operator, id.WalletPayouts, "BALANCE_READ")
	books, facts := money(t, d), d.facts(t)
	list, detail := ops.Request{Query: ops.Query{Resource: "wallet-recoveries"}}, ops.Request{Query: ops.Query{Resource: "wallet-recovery", ID: "r1"}}
	first := verdict("r1", "AGREE", "The first remark.")
	for _, x := range []struct {
		who                *staff
		list, open, decide string
	}{{viewer, "", "FORBIDDEN", "DENIED"}, {payouts, "FORBIDDEN", "FORBIDDEN", "DENIED"}} {
		x.who.asks(t, list, x.list)
		x.who.asks(t, detail, x.open)
		x.who.says(t, first, x.decide)
	}
	two.asks(t, ops.Request{Query: ops.Query{Resource: "wallet-recovery", ID: "elsewhere"}}, "NOT_FOUND")
	two.says(t, verdict("elsewhere", "AGREE", "seen"), "NOT_FOUND")
	two.says(t, verdict("r1", "AGREE", " "), "INVALID_CONFIG")
	if d.facts(t) != facts {
		t.Fatal("a refusal left something behind")
	}
	expect(t, d.b, "NOT EXISTS (SELECT FROM ops_commands) AND (SELECT array_agg(DISTINCT principal ORDER BY principal)=ARRAY['payouts','viewer'] FROM access_events WHERE resource='wallet-recovery:r1' AND outcome='REJECTED')")

	at := two.recovery(t, "r1")
	expect(t, d.b, "EXISTS (SELECT FROM access_events WHERE resource='wallet-recovery:r1' AND outcome='OK' AND principal='compliance-b')")
	if at.UID != "u1" || at.Email != "x***@mail.test" || at.Kind != "LOST_TOTP" || at.Status != "PENDING_REVIEW" || at.UserStatus != "ACTIVE" || len(at.Papers) != 1 || at.Papers[0].State != "CLEAN" || at.Papers[0].Slot != "recoveryIdentity" ||
		at.ApplicationID != "app1" || at.Version != "1" || at.ApplicationStatus != "ACTIVE" || len(at.Enrolled) != 1 || at.Enrolled[0].Slot != "passport" || at.AgreedBy != "" || at.Revision != "1" || at.Blocked != "" || !slices.Equal(at.Actions, []string{"AGREE", "REFUSE"}) {
		t.Fatalf("%+v", at)
	}
	submitted, err := time.Parse(time.RFC3339, at.SubmittedAt)
	requireOK(t, err)
	if due, err := time.Parse(time.RFC3339, at.DueAt); err != nil || due.Sub(submitted) != 7*24*time.Hour {
		t.Error("another deadline", at.SubmittedAt, at.DueAt)
	}

	// The answer to the first one is lost. The number gets it again, as often as it takes.
	waits := one.says(t, first, "")
	if a := waits.Audit; waits.Status != kyc.SecondWaits || a.OldValue != "PENDING_REVIEW" || a.NewValue != "PENDING_REVIEW" || a.Kind != "WALLET_RECOVERY_AGREE" || a.Section != "wallet" || a.ResourceID != "r1" || a.Actor != "compliance-a" || a.Reason != "AGREE" {
		t.Fatalf("%s %+v", waits.Status, waits.Audit)
	}
	if again := one.says(t, first, ""); !reflect.DeepEqual(again, waits) {
		t.Errorf("%+v", again)
	}
	if found := one.asks(t, ops.Request{Query: ops.Query{Resource: "operations", ID: first.OperationID}}, ""); !reflect.DeepEqual(found, any(waits)) {
		t.Errorf("%+v", found)
	}
	one.says(t, verdict("r1", "AGREE", "Once more."), kyc.SamePerson)
	// The second one learns who it was and not why. The list tells nobody even that.
	at = two.recovery(t, "r1")
	if at.Revision != "2" || at.AgreedBy != "compliance-a" || at.AgreedAt == nil || at.AgreedReason != "" || at.Blocked != "" {
		t.Fatalf("%+v", at)
	}
	if own := one.recovery(t, "r1"); own.Blocked != kyc.SamePerson || !slices.Equal(own.Actions, []string{"REFUSE"}) || own.AgreedReason != "" {
		t.Fatalf("%+v", own)
	}
	body, err := json.Marshal([]any{at, two.recoveries(t, ops.Query{}), viewer.recoveries(t, ops.Query{})})
	requireOK(t, err)
	if strings.Contains(string(body), "remark") {
		t.Error("the second person knows why")
	}
	page := viewer.recoveries(t, ops.Query{})
	if body, err = json.Marshal(page); err != nil || len(page.Items) != 1 || !page.Items[0].Agreed || page.Items[0].Status != "PENDING_REVIEW" || page.Items[0].DecidedAt != nil || strings.Contains(string(body), "compliance") {
		t.Fatalf("%s", body)
	}
	expect(t, d.b, "(SELECT identity_revision=1 FROM wallet_users) AND NOT EXISTS (SELECT FROM wallet_security_cooldowns)")

	// A page from before that does not say that the account would be released.
	facts = d.facts(t)
	two.says(t, verdict("r1", "AGREE", "The second remark."), ops.RecoveryStale)
	if d.facts(t) != facts {
		t.Error("a refusal left something behind")
	}
	second := verdict("r1", "AGREE", "The second remark.", "2")
	done := two.says(t, second, "")
	if a := done.Audit; done.Status != "APPLIED" || a.OldValue != "PENDING_REVIEW" || a.NewValue != "APPROVED" || a.Actor != "compliance-b" {
		t.Fatalf("%s %+v", done.Status, done.Audit)
	}
	after := d.facts(t)
	for who, c := range map[*staff]ops.RecoveryDecision{one: first, two: second} {
		want := map[*staff]ops.Receipt{one: waits, two: done}[who]
		if again := who.says(t, c, ""); !reflect.DeepEqual(again, want) {
			t.Errorf("another answer: %+v", again)
		}
		for name, change := range map[string]func(*ops.RecoveryDecision){"reason": func(c *ops.RecoveryDecision) { c.Reason += " " }, "consent": func(c *ops.RecoveryDecision) { c.Consent = "REFUSE" }, "request": func(c *ops.RecoveryDecision) { c.RecoveryID = "r2" }, "state": func(c *ops.RecoveryDecision) { c.ExpectedVersion = "3" }} {
			t.Log("another", name)
			other := c
			change(&other)
			who.says(t, other, "OPERATION_MISMATCH")
		}
	}
	two.says(t, first, "OPERATION_MISMATCH")
	viewer.asks(t, ops.Request{Query: ops.Query{Resource: "operations", ID: second.OperationID}}, "NOT_FOUND")
	one.says(t, verdict("r1", "REFUSE", "Too late."), kyc.Conflict)
	if d.facts(t) != after {
		t.Error("a repetition changed something")
	}
	at = one.recovery(t, "r1")
	if at.Status != "APPROVED" || at.AgreedReason != "The first remark." || at.DecidedBy != "compliance-b" || at.Reason != "The second remark." || at.DecidedAt == nil || len(at.Actions) != 0 || at.Blocked != "" {
		t.Fatalf("%+v", at)
	}
	expect(t, d.b, "(SELECT identity_revision=2 FROM wallet_users) AND (SELECT count(*)=1 AND bool_and(reason='RECOVERY' AND hours=24) FROM wallet_security_cooldowns)")
	expect(t, d.b, "(SELECT count(*)=2 FROM ops_commands) AND (SELECT count(*)=2 FROM ops_receipts)")
	expect(t, d.b, "(SELECT count(*)=2 FROM access_events WHERE resource='WALLET_COMPLIANCE' AND outcome='OK' AND request_id IN (SELECT request_id FROM ops_commands))")
	expect(t, d.b, "(SELECT array_agg(kind||':'||reason_code ORDER BY event_id)=ARRAY['RECOVERY_REVIEW:','RECOVERY:'] AND bool_and(request_id IN (SELECT request_id FROM ops_commands)) FROM wallet_security_events)")
	if books != money(t, d) {
		t.Error("a review has moved money")
	}
	var stored string
	requireOK(t, d.b.QueryRow(t.Context(), `SELECT (SELECT jsonb_agg(c)::text FROM ops_commands c)||(SELECT jsonb_agg(convert_from(r.receipt::text::bytea,'UTF8'))::text FROM ops_receipts r)||(SELECT jsonb_agg(e)::text FROM access_events e)||(SELECT jsonb_agg(w)::text FROM wallet_security_events w)`).Scan(&stored))
	if strings.Contains(stored, "remark") || strings.Contains(logs.String(), "remark") {
		t.Error("the common records contain a reason")
	}
}

// The server decides what is missing, whatever the page shows. Refusing takes one
// person and none of it.
func TestWalletRecoveryGuards(t *testing.T) {
	d := openTables(t, "00044_hedge_endings")
	open, second := d.reviewers(t)
	closed := *open
	closed.store = d.consoleWith(t, func(r *postgres.Reviewing) { r.Preview = false })
	const views = "UPDATE kyc_attachment_views SET "
	const passport = "UPDATE kyc_attachments SET detached_at=now(),deleted_at=now(),purged_at=now() WHERE uid='UID' AND slot='passport'"
	for i, x := range []struct {
		name, status string
		clean        bool
		who          *staff
		change, want string
	}{
		{"nobody can show documents yet", "APPROVED_INTERNAL", true, &closed, "", kyc.NoPreview},
		{"not seen", "APPROVED_INTERNAL", true, open, "DELETE FROM kyc_attachment_views WHERE uid='UID'", ops.RecoveryUnseen},
		{"seen without the old one", "APPROVED_INTERNAL", true, open, "DELETE FROM kyc_attachment_views WHERE uid='UID' AND application_id IS NOT NULL", ops.RecoveryUnseen},
		{"seen without the new one", "APPROVED_INTERNAL", true, open, "DELETE FROM kyc_attachment_views WHERE uid='UID' AND application_id IS NULL", ops.RecoveryUnseen},
		{"asked for and not drawn", "APPROVED_INTERNAL", true, open, views + "pages=NULL,shown_at=NULL WHERE uid='UID'", ops.RecoveryUnseen},
		{"half of it seen", "APPROVED_INTERNAL", true, open, views + "pages=2 WHERE uid='UID'", ops.RecoveryUnseen},
		{"seen by somebody else", "APPROVED_INTERNAL", true, open, "DELETE FROM kyc_attachment_views WHERE uid='UID' AND viewer='compliance-a'", ops.RecoveryUnseen},
		{"seen for another request", "APPROVED_INTERNAL", true, open, views + "recovery_id='r0' WHERE uid='UID'", ops.RecoveryUnseen},
		{"still with the scanner", "APPROVED_INTERNAL", false, open, "", ops.RecoveryUnchecked},
		{"harmful", "APPROVED_INTERNAL", false, open, "UPDATE kyc_attachments SET scan_status='REJECTED',scan_report='x',scanned_at=now() WHERE uid='UID' AND slot='recoveryIdentity'", ops.RecoveryUnchecked},
		{"nothing submitted", "", true, open, "", ops.RecoveryUnmatched},
		{"not reviewed", "PENDING_INTERNAL", true, open, "", ops.RecoveryUnmatched},
		{"purged", "APPROVED_INTERNAL", true, open, passport, ops.RecoveryUnmatched},
		{"refused by the provider", "PENDING_KYC_VENDOR", true, open, "", ops.RecoveryUnmatched},
		{"another kind of document", "APPROVED_INTERNAL", true, open, "UPDATE kyc_attachments SET slot='addressProof' WHERE uid='UID' AND slot='passport'", ops.RecoveryUnmatched},
		{"disabled", "APPROVED_INTERNAL", true, open, "UPDATE wallet_users SET status='DISABLED' WHERE uid='UID'", kyc.Conflict},
		{"changed since", "APPROVED_INTERNAL", true, open, "UPDATE wallet_users SET identity_revision=2 WHERE uid='UID'", kyc.Conflict},
		{"complete", "APPROVED_INTERNAL", true, open, "", ""},
	} {
		uid, app, number := fmt.Sprintf("u%d", i), fmt.Sprintf("app%d", i), fmt.Sprintf("r%d", i)
		if x.status == "" {
			d.run(t, strings.ReplaceAll(walletAuthUser, "UID", uid))
		} else {
			d.run(t, kycApplies(app, uid)...)
			if x.status != "PENDING_INTERNAL" {
				d.run(t, kycPath(app, 1, x.status)...)
			}
			if x.name == "refused by the provider" {
				d.run(t, kycMove(app, 1, "KYC_VENDOR", "PENDING_KYC_VENDOR", "REJECTED_KYC_VENDOR"))
			}
		}
		d.loses(t, number, uid, x.clean)
		if x.change != "" {
			d.past(t, strings.ReplaceAll(x.change, "UID", uid))
		}
		before := d.facts(t)
		at, actions := x.who.recovery(t, number), []string{"AGREE", "REFUSE"}
		if x.want != "" {
			actions = actions[1:]
		}
		if at.Blocked != x.want || !slices.Equal(at.Actions, actions) || (at.ApplicationID == "") != (x.want == ops.RecoveryUnmatched) || (len(at.Unseen) > 0) != (x.want == ops.RecoveryUnseen) {
			t.Errorf("%s: %+v", x.name, at)
		}
		x.who.says(t, verdict(number, "AGREE", "seen"), x.want)
		if x.want == "" {
			continue
		}
		if d.facts(t) != before {
			t.Error("a refusal left something behind", x.name)
		}
		if got := x.who.says(t, verdict(number, "REFUSE", "blurred"), ""); got.Status != "APPLIED" || got.Audit.NewValue != "REJECTED" || got.Audit.Kind != "WALLET_RECOVERY_REFUSE" {
			t.Errorf("%s: %s %+v", x.name, got.Status, got.Audit)
		}
	}
	expect(t, d.b, "(SELECT count(*)=17 AND bool_and(decided_by='compliance-a' AND reason='blurred' AND reviewed_by IS NULL) FROM wallet_recoveries WHERE status='REJECTED') AND (SELECT count(*)=18 FROM ops_commands)")
	expect(t, d.b, "(SELECT count(*)=17 FROM wallet_security_events WHERE kind='RECOVERY_REVIEW' AND reason_code='REJECTED')")

	// The newest version that somebody has accepted, not the one that waits.
	renews := func(uid string, version int, document string) {
		t.Helper()
		app := "app" + uid[1:]
		d.run(t, fmt.Sprintf(strings.Replace(kycSubmit, "schema_version)", "schema_version,purpose)", 1)+"'%[1]s',%[2]d,'%[3]s','INDIVIDUAL','sub%[2]d',1,#c#,1,~p~,1,0,1,3,'RENEWAL');"+kycBind+"'%[1]s',%[2]d,'%[3]s',@%[4]s@)", app, version, uid, document)+kycFirst(app, version, uid))
	}
	// replaces puts another document in the place of the passport.
	replaces := func(uid, document, content string) {
		t.Helper()
		d.run(t, "UPDATE kyc_attachments SET detached_at=now() WHERE uid='"+uid+"' AND slot='passport' AND detached_at IS NULL",
			kycAttachment+"@"+document+"@,'"+uid+"','passport',NULL,'image/png',1,#"+content+"#,'kyc/"+document+"',~"+document+"~,1)", kycClean+"@"+document+"@")
	}
	compares := func(uid, version, status, document string) {
		t.Helper()
		d.seen(t)
		at := open.recovery(t, "r"+uid[1:])
		if at.Version != version || at.ApplicationStatus != status || version != "" && (len(at.Enrolled) != 1 || at.Enrolled[0].AttachmentID != numbered(document) || at.Blocked != "") || version == "" && at.Blocked != ops.RecoveryUnmatched {
			t.Errorf("%+v", at)
		}
	}
	for _, uid := range []string{"u20", "u21", "u22", "u23"} {
		app := "app" + uid[1:]
		d.run(t, kycApplies(app, uid)...)
		d.run(t, kycPath(app, 1, "ACTIVE")...)
		d.loses(t, "r"+uid[1:], uid, true)
	}
	replaces("u20", "u20b", "u20b")
	renews("u20", 2, "u20b")
	compares("u20", "1", "ACTIVE", "u20doc")
	// Whoever agrees has compared with this version, and not with the one after it.
	open.says(t, verdict("r20", "AGREE", "seen"), "")
	d.run(t, kycApplies("app24", "u24")...) // Nor does another customer change anything.
	d.run(t, kycPath("app24", 1, "APPROVED_INTERNAL")...)
	if at := second.recovery(t, "r20"); at.AgreedBy != "compliance-a" || at.AgreementLapsed {
		t.Errorf("%+v", at)
	}
	d.run(t, kycPath("app20", 2, "APPROVED_INTERNAL")...)
	if at := second.recovery(t, "r20"); at.AgreedBy != "" || !at.AgreementLapsed || at.Blocked != "" {
		t.Errorf("%+v", at)
	}
	compares("u20", "2", "APPROVED_INTERNAL", "u20b")
	if got := open.says(t, verdict("r20", "AGREE", "seen again", "3"), ""); got.Status != kyc.SecondWaits {
		t.Errorf("%s %+v", got.Status, got.Audit)
	}
	expect(t, d.b, "(SELECT (reviewed_by,review_application,review_version,review_reason)=('compliance-a','app20',2,'seen again') FROM wallet_recoveries WHERE recovery_id='r20')"+
		" AND (SELECT (reviewed_by,review_application,review_version,review_reason)=('compliance-a','app20',1,'seen') FROM wallet_recovery_lapses WHERE recovery_id='r20')")
	// The provider refuses the new one, so the one before counts again.
	const waits, refused = "PENDING_KYC_VENDOR", "REJECTED_KYC_VENDOR"
	d.run(t, kycPath("app20", 2, waits)[1], kycMove("app20", 2, "KYC_VENDOR", waits, refused))
	compares("u20", "1", "ACTIVE", "u20doc")
	// Whoever agreed before the new one was accepted has to say so again, though the
	// comparison is about the same version as then.
	open.says(t, verdict("r23", "AGREE", "seen"), "")
	replaces("u23", "u23b", "u23b")
	renews("u23", 2, "u23b")
	d.run(t, kycPath("app23", 2, waits)...)
	d.run(t, kycMove("app23", 2, "KYC_VENDOR", waits, refused))
	compares("u23", "1", "ACTIVE", "u23doc")
	if at := second.recovery(t, "r23"); at.AgreedBy != "" || !at.AgreementLapsed || at.Blocked != "" {
		t.Errorf("%+v", at)
	}
	if got := second.says(t, verdict("r23", "AGREE", "seen", "3"), ""); got.Status != kyc.SecondWaits {
		t.Errorf("%s %+v", got.Status, got.Audit)
	}
	expect(t, d.b, "(SELECT (status,reviewed_by,review_version,review_approvals)=('PENDING_REVIEW','compliance-b',1,2) FROM wallet_recoveries WHERE recovery_id='r23')")
	if got := open.says(t, verdict("r23", "AGREE", "seen", "4"), ""); got.Audit.NewValue != "APPROVED" {
		t.Errorf("%s %+v", got.Status, got.Audit)
	}
	// Nor does one count about which it contradicts itself.
	replaces("u20", "u20c", "u20c")
	renews("u20", 3, "u20c")
	d.run(t, kycPath("app20", 3, waits)...)
	compares("u20", "3", waits, "u20c")
	d.run(t, "UPDATE wallet_provisioning_steps SET error_code='DIVERGENT' WHERE application_id='app20' AND version=3")
	compares("u20", "1", "ACTIVE", "u20doc")

	// The refused document was good enough before. It is no evidence any more, nor is
	// the same file under another number.
	replaces("u22", "u22b", "u22")
	for uid, document := range map[string]string{"u21": "u21doc", "u22": "u22b"} {
		renews(uid, 2, document)
		app := "app" + uid[1:]
		d.run(t, kycPath(app, 2, waits)...)
		compares(uid, "2", waits, document)
		d.run(t, kycMove(app, 2, "KYC_VENDOR", waits, refused))
		compares(uid, "", "", "")
		open.says(t, verdict("r"+uid[1:], "AGREE", "seen"), ops.RecoveryUnmatched)
	}
	// What the provider has said last about a file counts, in whatever order.
	renews("u21", 3, "u21doc")
	compares("u21", "", "", "")
	d.run(t, kycPath("app21", 3, waits)...)
	compares("u21", "", "", "")
	d.run(t, kycPath("app21", 3, "APPROVED_KYC_VENDOR")[2])
	compares("u21", "3", "APPROVED_KYC_VENDOR", "u21doc")
	renews("u22", 3, "u22b")
	d.run(t, kycPath("app22", 3, waits)...)
	d.run(t, "UPDATE wallet_provisioning_steps SET error_code='DIVERGENT' WHERE application_id='app22' AND version=3", kycMove("app22", 3, "OPERATOR", waits, "CLOSED"))
	compares("u22", "", "", "")
	renews("u22", 4, "u22b")
	d.run(t, kycPath("app22", 4, "APPROVED_KYC_VENDOR")...)
	compares("u22", "4", "APPROVED_KYC_VENDOR", "u22b")
	d.run(t, "UPDATE wallet_provisioning_steps SET error_code='DIVERGENT' WHERE application_id='app22' AND version=4")
	compares("u22", "", "", "")
}

// changed is what an administrator does to one of the staff. Whoever stays keeps his session.
func changed(who, set string) string {
	return "UPDATE access_users SET revision=revision+1," + set + " WHERE principal='" + who + "';INSERT INTO access_revisions(entity_id,principal,revision,profile,enabled,actor) SELECT entity_id,principal,revision,profile,enabled,'lead' FROM access_users WHERE principal='" + who +
		"';UPDATE access_sessions s SET revision=u.revision FROM access_users u WHERE u.principal=s.principal AND u.principal='" + who + "'"
}

// An agreement lasts as long as whoever gave it decides about customers, and does not
// come back with a new grant.
func TestWalletReviewerLeaves(t *testing.T) {
	d := openDesk(t, "elsewhere")
	three := d.staff(t, d.one.store, "compliance-c", id.Operator, id.WalletCompliance)
	d.one.decides(t, d.one.decision(t, kyc.Approve, d.app), "")
	d.opened(t)
	const nothing = "(SELECT status='PENDING_REVIEW' AND decided_by IS NULL FROM wallet_recoveries) AND NOT EXISTS (SELECT FROM wallet_security_cooldowns)"
	leaves, returns := changed("compliance-a", "enabled=false"), changed("compliance-a", "enabled=true")
	alone := func(s *staff, by, revision string) {
		t.Helper()
		if at := s.recovery(t, "f9"); at.Revision != revision || at.AgreementLapsed != (by == "") || at.AgreedBy != by || (at.AgreedAt == nil) != (by == "") || at.Blocked != "" || !slices.Equal(at.Actions, []string{"AGREE", "REFUSE"}) {
			t.Errorf("%+v", at)
		}
	}
	first := func(s *staff, seen string) {
		t.Helper()
		if got := s.says(t, verdict("f9", "AGREE", "heard it too", seen), ""); got.Status != kyc.SecondWaits {
			t.Errorf("%s %+v", got.Status, got.Audit)
		}
		expect(t, d.b, nothing+" AND (SELECT reviewed_by=$1 FROM wallet_recoveries)", s.user.Principal)
	}

	d.run(t, strings.ReplaceAll(walletAuthUser, "UID", "u9"))
	d.forgets(t, "f9", "u9")
	before := verdict("f9", "AGREE", "called back")
	was := d.one.says(t, before, "")
	alone(d.two, "compliance-a", "2")
	d.run(t, leaves)
	alone(d.two, "", "3")
	d.run(t, returns)
	alone(d.two, "", "3")
	// The page still names the first one. Whoever wants to be the second is not the first.
	d.two.says(t, verdict("f9", "AGREE", "heard it too", "2"), ops.RecoveryStale)
	first(d.two, "3")
	alone(d.one, "compliance-b", "4")
	d.one.says(t, verdict("f9", "AGREE", "heard it too", "2"), ops.RecoveryStale)
	// The number of the first one still says what it said.
	if again := d.one.says(t, before, ""); !reflect.DeepEqual(again, was) {
		t.Errorf("%+v", again)
	}
	before.Reason = "other words"
	d.one.says(t, before, "OPERATION_MISMATCH")
	expect(t, d.b, "(SELECT (reviewed_by,review_reason,review_request)=('compliance-a','called back',$1) AND review_application IS NULL AND lapsed_at>reviewed_at FROM wallet_recovery_lapses)", before.OperationID)
	// Another agreement that nobody has carried out, of somebody with other work for a while.
	d.run(t, changed("compliance-b", `profile=jsonb_set(profile,'{Grants}','["WALLET_CUSTOMER_READ"]')`), changed("compliance-b", `profile=jsonb_set(profile,'{Grants}','["WALLET_COMPLIANCE"]')`))
	first(three, "5")
	// One more grant takes nothing away.
	d.run(t, changed("compliance-c", `profile=jsonb_set(profile,'{Grants}','["WALLET_COMPLIANCE","WALLET_CUSTOMER_READ"]')`))
	alone(d.one, "compliance-c", "6")

	// He leaves while the second one agrees.
	if err := d.overtakes(t, changed("compliance-c", "enabled=false"), "SELECT 1", func() error {
		_, err := d.one.send(t, ops.Request{Command: verdict("f9", "AGREE", "heard it too", "6")})
		return err
	}); consoleCode(err) != ops.RecoveryStale {
		t.Fatal(err)
	}
	expect(t, d.b, nothing+" AND (SELECT reviewed_by='compliance-c' FROM wallet_recoveries) AND (SELECT count(*)=2 FROM wallet_recovery_lapses)")
	first(d.one, "7")
	expect(t, d.b, nothing+" AND (SELECT reviewed_by='compliance-a' FROM wallet_recoveries) AND (SELECT count(*)=3 FROM wallet_recovery_lapses)")
	d.two.says(t, verdict("f9", "AGREE", "heard it too", "8"), "")
	expect(t, d.b, "(SELECT (status,reviewed_by,decided_by)=('APPROVED','compliance-a','compliance-b') FROM wallet_recoveries)")
	d.run(t, changed("compliance-c", "enabled=true"))

	// The same for an account that is to be used again.
	d.one.decides(t, d.one.decision(t, kyc.Suspend, d.app), "")
	ask := d.one.decision(t, kyc.Resume, d.app)
	d.one.decides(t, ask, "")
	d.run(t, leaves)
	d.two.decides(t, agreed(ask, "op-left", "AGREE"), kyc.Lapsed)
	d.run(t, returns)
	d.two.decides(t, agreed(ask, "op-back", "AGREE"), kyc.Lapsed)
	expect(t, d.b, "(SELECT status='SUSPENDED' FROM wallet_accounts) AND (SELECT status='PENDING' FROM kyc_paired_reviews)")
	d.two.decides(t, agreed(ask, "op-ends", "REFUSE"), "")
	// Other work for a while counts as well, also once the right is back.
	ask = d.one.decision(t, kyc.Resume, d.app)
	d.one.decides(t, ask, "")
	d.run(t, changed("compliance-a", `profile=jsonb_set(profile,'{Grants}','["WALLET_CUSTOMER_READ"]')`))
	d.two.decides(t, agreed(ask, "op-moved", "AGREE"), kyc.Lapsed)
	d.run(t, changed("compliance-a", `profile=jsonb_set(profile,'{Grants}','["WALLET_COMPLIANCE"]')`))
	d.two.decides(t, agreed(ask, "op-again", "AGREE"), kyc.Lapsed)
	expect(t, d.b, "(SELECT status='SUSPENDED' FROM wallet_accounts)")
	d.two.decides(t, agreed(ask, "op-close", "REFUSE"), "")
	// One more grant takes nothing away here either.
	ask = d.two.decision(t, kyc.Resume, d.app)
	d.two.decides(t, ask, "")
	d.run(t, changed("compliance-b", `profile=jsonb_set(profile,'{Grants}','["WALLET_COMPLIANCE","WALLET_CUSTOMER_READ"]')`))
	if got := three.decides(t, agreed(ask, "op-both", "AGREE"), ""); got.Audit.NewValue != "ACTIVE" {
		t.Errorf("%+v", got.Audit)
	}
	// Nobody knows since when this one was asked for.
	d.one.decides(t, d.one.decision(t, kyc.Suspend, d.app), "")
	d.run(t, strings.Replace(kycPair(d.app, 1, "RESUME"), "'ops-2'", "'compliance-a'", 1))
	ask = d.one.decision(t, kyc.Resume, d.app)
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT review_id FROM kyc_paired_reviews WHERE status='PENDING'").Scan(&ask.OperationID))
	d.two.decides(t, agreed(ask, "op-none", "AGREE"), kyc.Lapsed)
	d.two.decides(t, agreed(ask, "op-over", "REFUSE"), "")
	// Nobody is offered it while the provider contradicts itself, and the page is told why.
	for _, disputed := range []bool{false, true} {
		if disputed {
			d.run(t, "UPDATE wallet_provisioning_steps SET error_code='DIVERGENT',due_at=NULL WHERE step='KYC_SUBMIT'")
		}
		if at := d.one.opens(t, d.app); at.Disputed != disputed || slices.Contains(at.Actions, string(kyc.Resume)) == disputed {
			t.Errorf("%v %v", at.Disputed, at.Actions)
		}
	}
}

// A forgotten fund password has nothing to do with documents. It still takes two people.
func TestWalletRecoveryFund(t *testing.T) {
	d := openTables(t, "00044_hedge_endings")
	for _, uid := range []string{"u1", "u2"} {
		d.run(t, strings.ReplaceAll(walletAuthUser, "UID", uid))
		d.forgets(t, "f"+uid, uid)
	}
	one, two := d.reviewers(t)
	at := one.recovery(t, "fu1")
	if at.Kind != "LOST_FUND_PASSWORD" || at.Blocked != "" || at.Papers == nil || len(at.Papers) != 0 || at.Enrolled == nil || len(at.Enrolled) != 0 || at.ApplicationID+at.Version != "" {
		t.Fatalf("%+v", at)
	}
	one.says(t, verdict("fu1", "AGREE", "called back"), "")
	expect(t, d.b, "NOT EXISTS (SELECT FROM wallet_users WHERE fund_revision IS NOT NULL OR identity_revision<>1)")
	two.says(t, verdict("fu1", "AGREE", "heard it too", "2"), "")
	expect(t, d.b, "(SELECT (fund_revision,identity_revision)=(1,2) FROM wallet_users WHERE uid='u1') AND (SELECT fund_revision IS NULL FROM wallet_users WHERE uid='u2')")
	// Whoever has agreed may think again, and is still one person.
	one.says(t, verdict("fu2", "AGREE", "called back"), "")
	one.says(t, verdict("fu2", "REFUSE", "somebody else answered"), "")
	at = two.recovery(t, "fu2")
	if at.Status != "REJECTED" || at.AgreedBy != "compliance-a" || at.DecidedBy != "compliance-a" || at.AgreedReason != "called back" || at.Reason != "somebody else answered" {
		t.Fatalf("%+v", at)
	}
	two.says(t, verdict("fu2", "AGREE", "heard it too"), kyc.Conflict)
	expect(t, d.b, "(SELECT fund_revision IS NULL AND identity_revision=1 FROM wallet_users WHERE uid='u2')")
}

// After a week a request is over. That stays, although nobody could decide.
func TestWalletRecoveryDeadline(t *testing.T) {
	d := openTables(t, "00044_hedge_endings")
	one, two := d.reviewers(t)
	for i, x := range []struct {
		age, state string
		consent    string
		want       string
	}{{"0", "EXPIRED", "AGREE", kyc.SecondExpired}, {"0", "EXPIRED", "REFUSE", kyc.SecondExpired}, {"30 seconds", "PENDING_REVIEW", "AGREE", "APPLIED"}} {
		uid := fmt.Sprintf("u%d", i)
		number := "f" + uid
		d.run(t, strings.ReplaceAll(walletAuthUser, "UID", uid))
		d.forgets(t, number, uid)
		first := verdict(number, "AGREE", "called back")
		waits := one.says(t, first, "")
		d.past(t, "UPDATE wallet_recoveries SET created_at=clock_timestamp()-interval '168 hours'+interval '"+x.age+"',reviewed_at=reviewed_at-interval '167 hours' WHERE recovery_id='"+number+"'")
		if at := two.recovery(t, number); at.Status != x.state || (at.Blocked == "") != (len(at.Actions) != 1) || (x.state == "EXPIRED") != (len(at.Actions) == 0) {
			t.Errorf("%+v", at)
		}
		if page := two.recoveries(t, ops.Query{Search: number}); page.Items[0].Status != x.state {
			t.Errorf("%+v", page)
		}
		if left := two.recoveries(t, ops.Query{Status: "PENDING_REVIEW", Search: number}); (len(left.Items) == 0) != (x.state == "EXPIRED") {
			t.Errorf("%+v", left)
		}
		c := verdict(number, x.consent, "heard it too", "2")
		got := two.says(t, c, "")
		if got.Status != x.want {
			t.Fatalf("%s %+v", got.Status, got.Audit)
		}
		if again := two.says(t, c, ""); !reflect.DeepEqual(again, got) {
			t.Errorf("%+v", again)
		}
		if again := one.says(t, first, ""); !reflect.DeepEqual(again, waits) {
			t.Errorf("%+v", again)
		}
		if x.state != "EXPIRED" {
			continue
		}
		if got.Audit.NewValue != "EXPIRED" {
			t.Errorf("%+v", got.Audit)
		}
		if at := two.recovery(t, number); at.Status != "EXPIRED" || at.DecidedBy != "system:expired" || at.AgreedReason != "called back" {
			t.Errorf("%+v", at)
		}
		// The first one comes again under another number. Nothing is left to say.
		one.says(t, verdict(number, "AGREE", "called back"), kyc.Conflict)
	}
	expect(t, d.b, "(SELECT array_agg(fund_revision ORDER BY uid)=ARRAY[NULL,NULL,1]::bigint[] FROM wallet_users) AND (SELECT count(*)=2 FROM wallet_security_events WHERE reason_code='EXPIRED' AND ip_hmac_key_version IS NULL)")
}

// The lock of the customer puts everybody in a row.
func TestWalletRecoveryRaces(t *testing.T) {
	d := openTables(t, "00044_hedge_endings")
	one, two := d.reviewers(t)
	send := func(s *staff, c ops.RecoveryDecision, got *ops.Receipt) func() error {
		return func() error {
			out, err := s.send(t, ops.Request{Command: c})
			*got, _ = out.(ops.Receipt)
			return err
		}
	}
	for i := range 5 {
		uid := fmt.Sprintf("u%d", i)
		d.run(t, strings.ReplaceAll(walletAuthUser, "UID", uid))
		d.forgets(t, "f"+uid, uid)
		var a, b ops.Receipt
		// Both have seen that nobody has agreed. Neither is the second one by chance.
		won, lost := both(send(one, verdict("f"+uid, "AGREE", "called back"), &a), send(two, verdict("f"+uid, "AGREE", "heard it too"), &b))
		if won != nil || consoleCode(lost) != ops.RecoveryStale || a.Status+b.Status != kyc.SecondWaits {
			t.Fatal(won, lost, a.Status, b.Status)
		}
		expect(t, d.b, "(SELECT status='PENDING_REVIEW' AND reviewed_by IS NOT NULL FROM wallet_recoveries WHERE uid=$1) AND NOT EXISTS (SELECT FROM wallet_security_cooldowns WHERE uid=$1)", uid)
		other := one
		if b.Status == "" {
			other = two
		}
		other.says(t, verdict("f"+uid, "AGREE", "now as the second one", "2"), "")
		expect(t, d.b, "(SELECT status='APPROVED' AND reviewed_by<>decided_by FROM wallet_recoveries WHERE uid=$1) AND (SELECT count(*)=1 FROM wallet_security_cooldowns WHERE uid=$1)", uid)
	}

	// The customer changes the password while the second one agrees. Whoever comes
	// later sees another identity.
	d.run(t, strings.ReplaceAll(walletAuthUser, "UID", "u9"))
	d.forgets(t, "fu9", "u9")
	one.says(t, verdict("fu9", "AGREE", "called back"), "")
	err := d.overtakes(t, "SELECT 1 FROM wallet_users WHERE uid='u9' FOR NO KEY UPDATE", "UPDATE wallet_users SET identity_revision=2 WHERE uid='u9'", func() error {
		_, err := two.send(t, ops.Request{Command: verdict("fu9", "AGREE", "heard it too", "2")})
		return err
	})
	if consoleCode(err) != kyc.Conflict {
		t.Fatal(err)
	}
	expect(t, d.b, "(SELECT identity_revision=2 AND fund_revision IS NULL FROM wallet_users WHERE uid='u9') AND (SELECT status='PENDING_REVIEW' FROM wallet_recoveries WHERE uid='u9')")
}

func TestWalletRecoveryList(t *testing.T) {
	d := openTables(t, "00044_hedge_endings")
	one, _ := d.reviewers(t)
	for i := 1; i <= 6; i++ {
		uid := fmt.Sprintf("u%d", i)
		d.run(t, strings.ReplaceAll(walletAuthUser, "UID", uid))
		if i%2 == 0 {
			d.loses(t, fmt.Sprintf("r%d", i), uid, true)
		} else {
			d.forgets(t, fmt.Sprintf("r%d", i), uid)
		}
	}
	one.says(t, verdict("r1", "REFUSE", "no"), "")
	d.run(t, "UPDATE wallet_recoveries SET status='REJECTED',decided_by='system:identity-change',decided_at=clock_timestamp(),reason='changed' WHERE recovery_id='r2'")
	one.says(t, verdict("r3", "AGREE", "yes"), "")
	// r4 and r5 came at the same moment, r6 a week ago.
	today := time.Now().UTC().Truncate(24 * time.Hour)
	for i, age := range []string{"3 days", "2 days", "36 hours", "1 day", "1 day", "168 hours"} {
		d.past(t, fmt.Sprintf("UPDATE wallet_recoveries SET created_at=timestamptz '%s'-interval '%s' WHERE recovery_id='r%d'", today.Format(time.RFC3339), age, i+1))
	}
	viewer := d.staff(t, one.store, "viewer", id.OpsReader, id.WalletCustomers)
	numbers := func(page ops.WalletRecoveryPage) string {
		var out []string
		for _, x := range page.Items {
			out = append(out, x.RecoveryID)
		}
		return strings.Join(out, " ")
	}
	at := func(days int) string { return today.AddDate(0, 0, -days).Format("2006-01-02T15:04:05.000Z") }
	for name, x := range map[string]struct {
		q    ops.Query
		want string
	}{
		"all": {ops.Query{}, "r5 r4 r3 r2 r1 r6"}, "waiting": {ops.Query{Status: "PENDING_REVIEW"}, "r5 r4 r3"}, "refused": {ops.Query{Status: "REJECTED"}, "r1"}, "over": {ops.Query{Status: "EXPIRED"}, "r6"}, "changed": {ops.Query{Status: "SUPERSEDED"}, "r2"}, "agreed": {ops.Query{Status: "APPROVED"}, ""},
		"documents": {ops.Query{Kind: "LOST_TOTP"}, "r4 r2 r6"}, "passwords": {ops.Query{Kind: "LOST_FUND_PASSWORD"}, "r5 r3 r1"}, "customer": {ops.Query{Search: "u4"}, "r4"}, "number": {ops.Query{Search: "r4"}, "r4"}, "part": {ops.Query{Search: "r"}, ""},
		"from": {ops.Query{From: at(1)}, "r5 r4"}, "until": {ops.Query{Until: at(1)}, "r3 r2 r1 r6"}, "together": {ops.Query{Status: "PENDING_REVIEW", Kind: "LOST_TOTP", From: at(2)}, "r4"},
	} {
		if got := numbers(viewer.recoveries(t, x.q)); got != x.want {
			t.Errorf("%s: %q", name, got)
		}
	}
	var pages []string
	for q := (ops.Query{Limit: 1}); ; {
		page := viewer.recoveries(t, q)
		pages = append(pages, numbers(page))
		if q.Cursor = page.NextCursor; q.Cursor == "" {
			break
		}
	}
	if !slices.Equal(pages, []string{"r5", "r4", "r3", "r2", "r1", "r6"}) {
		t.Error(pages)
	}
	for _, x := range viewer.recoveries(t, ops.Query{}).Items {
		if x.Agreed != (x.RecoveryID == "r3") || (x.DecidedAt != nil) != (x.RecoveryID == "r1" || x.RecoveryID == "r2") {
			t.Errorf("%+v", x)
		}
	}
}
