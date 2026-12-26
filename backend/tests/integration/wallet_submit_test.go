//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
)

// complete is a synthetic form that the matrix accepts, with its documents.
func complete(t *testing.T, name string) (kyc.Change, []kyc.Upload) {
	t.Helper()
	raw, err := os.ReadFile("../../../contracts/examples/kyc.json")
	requireOK(t, err)
	var samples struct {
		Forms map[string]struct {
			ApplicantType string
			Fields        map[string]string
			Owners        []struct {
				OwnerID string
				Fields  map[string]string
			}
			Documents []struct{ Slot, OwnerID string }
		}
	}
	requireOK(t, json.Unmarshal(raw, &samples))
	from := samples.Forms[name]
	out := kyc.Change{Schema: 3, Form: kyc.Form{Type: from.ApplicantType, Fields: from.Fields}}
	for _, o := range from.Owners {
		out.Form.Owners = append(out.Form.Owners, kyc.Owner{ID: o.OwnerID, Fields: o.Fields})
	}
	var papers []kyc.Upload
	for _, d := range from.Documents {
		in := document(d.Slot+d.OwnerID, d.Slot)
		in.Owner = d.OwnerID
		papers = append(papers, in)
	}
	return out, papers
}

// applies is one customer with a complete draft whose documents have passed.
func (p *papers) applies(t *testing.T, who kyc.Customer, name string) kyc.Draft {
	t.Helper()
	form, sent := complete(t, name)
	draft, err := p.SaveDraft(t.Context(), who, form)
	requireOK(t, err)
	for _, in := range sent {
		_, err = p.Upload(t.Context(), who, in)
		requireOK(t, err)
	}
	p.round(t)
	return draft
}

func fieldsOf(err error) []string {
	r, _ := err.(kyc.Refusal)
	return r.Fields
}

func TestWalletSubmit(t *testing.T) {
	d := openTables(t, "00044_hedge_endings")
	ctx, files := t.Context(), storeOf(t)
	c, other := openCustomers(t, d.a, walletKey(1)), openCustomers(t, d.b, walletKey(1))
	one := c.client(t, d, 1, "one@example.test")
	me, stranger := filler(one.pass.Session), filler(c.client(t, d, 2, "two@example.test").pass.Session)
	p, elsewhere := c.papers(t, files), other.papers(t, files)
	submit := func(in kyc.Request, want string, fields ...string) kyc.Progress {
		t.Helper()
		got, err := p.Submit(ctx, me, in)
		if codeOf(err) != want || !slices.Equal(fieldsOf(err), fields) {
			t.Fatalf("want %q %v, got %v %v", want, fields, err, fieldsOf(err))
		}
		return got
	}
	progress := func(want string) kyc.Progress {
		t.Helper()
		got, err := elsewhere.ReadProgress(ctx, me)
		requireOK(t, err)
		if one.read(t); got.Status != want || one.pass.Session.KYC != want {
			t.Fatal("another status", got.Status, one.pass.Session.KYC)
		}
		return got
	}

	if got := progress("UNSUBMITTED"); got.Version != 0 || got.ID != "" || got.Stages != nil {
		t.Fatal("something was submitted", got)
	}
	submit(kyc.Request{Key: "S1", ID: "P1", Revision: 1}, "NOT_FOUND")
	form, sent := complete(t, "america")
	taxNumber := form.Form.Fields["ssn"]
	delete(form.Form.Fields, "ssn")
	draft, err := p.SaveDraft(ctx, me, form)
	requireOK(t, err)
	first := kyc.Request{Key: "S1", ID: draft.ID, Revision: 1}
	submit(first, "KYC_INCOMPLETE", "ssn", "attachments.passport", "attachments.wealthProof", "attachments.addressProof", "attachments.selfieWithNote")
	form.Base, form.Form.Fields["ssn"] = 1, taxNumber
	_, err = p.SaveDraft(ctx, me, form)
	requireOK(t, err)
	submit(first, "KYC_STALE")
	first.Revision = 2
	for _, in := range sent {
		_, err = p.Upload(ctx, me, in)
		requireOK(t, err)
	}
	// Nothing is wrong, but nobody has judged the documents yet. No scanner is as
	// good as none that has finished.
	p.Scanner = nil
	p.round(t)
	submit(first, "ATTACHMENT_PENDING", "attachments.addressProof", "attachments.passport", "attachments.selfieWithNote", "attachments.wealthProof")
	p.Scanner = p.eye
	p.round(t)
	stale := draft.ID
	first.ID = "P9"
	submit(first, "NOT_FOUND")
	first.ID = stale
	expect(t, d.b, "NOT EXISTS (SELECT FROM kyc_applications) AND NOT EXISTS (SELECT FROM kyc_review_events)")

	got := submit(first, "")
	if got.ID != draft.ID || got.Version != 1 || got.Type != "INDIVIDUAL" || got.Status != "PENDING_INTERNAL" || got.SubmittedAt.IsZero() || got.Stages[0].Status != "IN_PROGRESS" {
		t.Fatal("another answer", got)
	}
	if now := progress("PENDING_INTERNAL"); now.Version != 1 || !reflect.DeepEqual(now.Stages, got.Stages) || !now.SubmittedAt.Equal(got.SubmittedAt) {
		t.Fatal("another progress", now)
	}
	expect(t, d.b, "(SELECT (owner_count,attachment_count,schema_version,draft_revision,client_submission_id)=(0,4,3,2,'S1') FROM kyc_applications)"+
		" AND (SELECT count(*)=1 AND bool_and((actor,source,from_status,to_status,reason_code,customer_reason)=($1::text,'CUSTOMER','UNSUBMITTED','PENDING_INTERNAL','','') AND note_cipher IS NULL) FROM kyc_review_events)", me.UID)
	// The answer may get lost. The same request gives it again, through any process,
	// and one with this key that asks for something else does not.
	for _, process := range []*papers{p, elsewhere} {
		if again, err := process.Submit(ctx, me, first); err != nil || !reflect.DeepEqual(again, got) {
			t.Fatal("two answers", again, err)
		}
	}
	submit(kyc.Request{Key: "S1", ID: draft.ID, Revision: 3}, "CONFLICT")
	submit(kyc.Request{Key: "S1", ID: "P9", Revision: 2}, "CONFLICT")
	submit(kyc.Request{Key: "S2", ID: draft.ID, Revision: 2}, "CONFLICT")
	form.Base = 2
	_, err = p.SaveDraft(ctx, me, form)
	answered(t, err, "CONFLICT")
	answered(t, p.DropPaper(ctx, me, sent[0].ID), "CONFLICT")

	// Another customer may choose the same key, and learns nothing of the first.
	theirs := p.applies(t, stranger, "elsewhere")
	if _, err = p.Submit(ctx, stranger, first); codeOf(err) != "NOT_FOUND" {
		t.Fatal("found the application of another customer", err)
	}
	if beside, err := p.Submit(ctx, stranger, kyc.Request{Key: "S1", ID: theirs.ID, Revision: 1}); err != nil || beside.ID == got.ID || beside.Version != 1 {
		t.Fatal("not the own application", err)
	}

	// Refused. The first request still has its answer, and a new passport makes the
	// next version of the same draft.
	d.run(t, strings.Replace(kycRefuse(draft.ID, 1), "The document is unreadable.", "Send the passport again.", 1))
	refused := progress("REJECTED_INTERNAL")
	if refused.Reason != "Send the passport again." || !refused.Again || got.Again || refused.Stages[0].Status != "REJECTED" || refused.Stages[0].DecidedAt.Before(got.SubmittedAt) {
		t.Fatal("the customer does not learn why", refused)
	}
	if again := submit(first, ""); !reflect.DeepEqual(again, got) {
		t.Fatal("the first answer has changed", again)
	}
	passport := document("passport2", "passport")
	_, err = p.Upload(ctx, me, passport)
	requireOK(t, err)
	next := kyc.Request{Key: "S2", ID: draft.ID, Revision: 2}
	submit(next, "ATTACHMENT_PENDING", "attachments.passport")
	p.round(t)
	second := submit(next, "")
	if second.ID != got.ID || second.Version != 2 || second.Reason != "" {
		t.Fatal("not the next version", second)
	}
	if again := submit(first, ""); !reflect.DeepEqual(again, got) {
		t.Fatal("the first answer is of another version", again)
	}
	if now := progress("PENDING_INTERNAL"); now.Version != 2 || now.Reason != "" || now.Again {
		t.Fatal("not the last version", now)
	}
	// The first version keeps what it was refused for.
	for version, name := range map[int]string{1: sent[0].ID, 2: passport.ID} {
		expect(t, d.b, "(SELECT count(*)=4 AND count(*) FILTER (WHERE a.slot='passport' AND a.attachment_id=$2)=1 AND bool_and(a.deleted_at IS NULL) FROM kyc_application_attachments b JOIN kyc_attachments a USING(entity_id,uid,attachment_id) WHERE uid=$1 AND version=$3)", me.UID, name, version)
	}
	expect(t, d.b, "(SELECT status='REJECTED_INTERNAL' FROM kyc_applications WHERE uid=$1 AND version=1)", me.UID)
	// The history of one version says nothing about another, nor about another customer.
	d.run(t, strings.Replace(kycRefuse(draft.ID, 2), "The document is unreadable.", "Still unreadable.", 1))
	if now := progress("REJECTED_INTERNAL"); now.Reason != "Still unreadable." || now.Stages[0].DecidedAt.Before(second.SubmittedAt) {
		t.Fatal("the reason of another version", now)
	}
	if now, err := p.ReadProgress(ctx, stranger); err != nil || now.ID != theirs.ID || now.Version != 1 || now.Status != "PENDING_INTERNAL" {
		t.Fatal("the progress of another customer", now, err)
	}

	// A session that is older than what happened to its customer submits nothing.
	d.past(t, "UPDATE wallet_users SET status='DISABLED' WHERE uid='"+me.UID+"'")
	submit(first, "UNAUTHENTICATED")
}

// frozenLine swallows what is sent while the line is frozen. A database that has stopped
// looks the same: the connection stays, and no answer ever comes.
type frozenLine struct {
	net.Conn
	frozen *atomic.Bool
}

func (l frozenLine) Write(b []byte) (int, error) {
	if l.frozen.Load() {
		return len(b), nil
	}
	return l.Conn.Write(b)
}

// The answer was lost and the customer sends the same number again, while the row of the
// customer is locked, and while the database is frozen. As long as nobody has looked for
// the number the outcome is unknown. Afterwards the first answer is there.
func TestWalletSubmitUnsure(t *testing.T) {
	d := openTables(t, "00044_hedge_endings")
	ctx, files := t.Context(), storeOf(t)
	c := openCustomers(t, d.a, walletKey(1))
	one := c.client(t, d, 1, "one@example.test")
	me, p := filler(one.pass.Session), c.papers(t, files)
	in := kyc.Request{Key: "S1", ID: p.applies(t, me, "america").ID, Revision: 1}
	first, err := p.Submit(ctx, me, in)
	requireOK(t, err)
	same := func(name string, through *papers) {
		t.Helper()
		if again, err := through.Submit(ctx, me, in); err != nil || !reflect.DeepEqual(again, first) {
			t.Fatal(name, again, err)
		}
	}

	execute(t, d.a, "SET lock_timeout='200ms'")
	tx, err := d.b.Begin(ctx)
	requireOK(t, err)
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	_, err = tx.Exec(ctx, "SELECT FROM wallet_users WHERE uid=$1 FOR UPDATE", me.UID)
	requireOK(t, err)
	_, err = p.Submit(ctx, me, in)
	answered(t, err, "RESULT_UNKNOWN")
	// Another number does not learn more. It may have been accepted just as well.
	_, err = p.Submit(ctx, me, kyc.Request{Key: "S2", ID: in.ID, Revision: 1})
	answered(t, err, "RESULT_UNKNOWN")
	requireOK(t, tx.Rollback(ctx))
	same("after the lock", p)

	var frozen atomic.Bool
	cfg := d.cfg.Copy()
	plain := cfg.DialFunc
	cfg.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := plain(ctx, network, address)
		return frozenLine{conn, &frozen}, err
	}
	cold := openCustomers(t, connect(t, cfg), walletKey(1)).papers(t, files)
	same("before the frost", cold)
	frozen.Store(true)
	short, stop := context.WithTimeout(ctx, 300*time.Millisecond)
	defer stop()
	_, err = cold.Submit(short, me, in)
	answered(t, err, "RESULT_UNKNOWN")
	frozen.Store(false)
	// That connection is given up. The next one finds the first answer.
	same("after the frost", openCustomers(t, connect(t, cfg), walletKey(1)).papers(t, files))
	expect(t, d.b, "(SELECT count(*)=1 FROM kyc_applications)")
}

func TestWalletSubmitBusiness(t *testing.T) {
	d := openTables(t, "00044_hedge_endings")
	ctx, files := t.Context(), storeOf(t)
	c, other := openCustomers(t, d.b, walletKey(1)), openCustomers(t, d.a, walletKey(1))
	me := filler(c.client(t, d, 1, "one@example.test").pass.Session)
	p, elsewhere := c.papers(t, files), other.papers(t, files)
	draft := p.applies(t, me, "company")
	form, _ := complete(t, "company")
	in := kyc.Request{Key: "S1", ID: draft.ID, Revision: 1}

	// A harmful document has to be replaced, and time does not help.
	bad := document("harmful", "governance")
	_, err := p.Upload(ctx, me, bad)
	requireOK(t, err)
	p.round(t, "DOCUMENT_REJECTED")
	if _, err = p.Submit(ctx, me, in); codeOf(err) != "KYC_INCOMPLETE" || !slices.Equal(fieldsOf(err), []string{"attachments.governance"}) {
		t.Fatal("submitted a harmful document", err)
	}
	_, err = p.Upload(ctx, me, document("good", "governance"))
	requireOK(t, err)
	p.round(t)

	// At the same moment one request has one version, whoever answers it.
	var one, two kyc.Progress
	a, b := both(func() (err error) { one, err = p.Submit(ctx, me, in); return err }, func() (err error) { two, err = elsewhere.Submit(ctx, me, in); return err })
	if a != nil || b != nil || one.Version != 1 || !reflect.DeepEqual(one, two) {
		t.Fatal("two answers", a, b)
	}
	expect(t, d.b, "(SELECT count(*)=1 AND bool_and((owner_count,attachment_count)=(2,7)) FROM kyc_applications) AND (SELECT count(*)=1 FROM kyc_review_events)")
	expect(t, d.b, "(SELECT array_agg((owner_id,principal,ownership_percent::text,controls)::text ORDER BY owner_id)=ARRAY[$1,$2] FROM kyc_beneficial_owners)",
		"("+form.Form.Owners[0].ID+",t,25.00,f)", "("+form.Form.Owners[1].ID+",f,,t)")

	// Nothing that the customer has typed is stored as it was, nor said in the log.
	d.names = append(d.names, "wallet_rekeys")
	stored := d.facts(t) + strings.Join(append(p.said, elsewhere.said...), " ")
	typed := []map[string]string{form.Form.Fields, form.Form.Owners[0].Fields, form.Form.Owners[1].Fields}
	for _, name := range []string{"companyName", "registrationNumber", "principalPhone", "principalEmail", "businessDescription", "name", "idNumber", "controlDescription"} {
		found := false
		for _, fields := range typed {
			if value := fields[name]; value != "" {
				if found = true; strings.Contains(stored, value) {
					t.Error("stored as it was typed", name)
				}
			}
		}
		if !found {
			t.Error("not typed at all", name)
		}
	}

	// Two pages with a key each: one of them has submitted, the other one learns it.
	d.run(t, kycRefuse(draft.ID, 1))
	again := func(process *papers, key string) func() error {
		return func() error {
			_, err := process.Submit(ctx, me, kyc.Request{Key: key, ID: draft.ID, Revision: 1})
			return err
		}
	}
	a, b = both(again(p, "S2"), again(elsewhere, "S3"))
	if a != nil || codeOf(b) != "CONFLICT" {
		t.Fatal("want one version", a, b)
	}
	// Whoever takes a document back meanwhile was either too late or is seen.
	d.run(t, kycRefuse(draft.ID, 2))
	a, b = both(again(p, "S4"), func() error { return elsewhere.DropPaper(ctx, me, numbered("good")) })
	if code := codeOf(b); a != nil || code != "CONFLICT" && code != "KYC_INCOMPLETE" {
		t.Fatal("want one of them", a, b)
	}
	expect(t, d.b, "(SELECT bool_and(attachment_count=7) AND count(*) IN (2,3) FROM kyc_applications)")

	// The next key opens every version, and what it finds is what was submitted.
	next := openCustomers(t, d.b, walletKey(2), walletKey(1))
	got, err := next.store.Rekey(ctx, postgres.New(d.a), "owner", "case-1")
	requireOK(t, err)
	for _, r := range got {
		if r.Left != 0 || r.Table == "kyc_applications" && r.Replaced < 2 || r.Table == "kyc_beneficial_owners" && r.Replaced < 4 {
			t.Fatal("a version does not open", r)
		}
	}
	if len(got) != 14 {
		t.Fatal("wrong count", got)
	}
}

// What the table itself says about the first event of a version.
func TestWalletSubmittedEvent(t *testing.T) {
	d := openTables(t, "00039_wallet_kyc")
	d.applicants(t)
	next := kycRefuse("app1", 1) + ";" + kycSubmit + "'app1',2,'u1','INDIVIDUAL','sub2',1,#c#,2,~p~,1,0,1,3);" + kycBind + "'app1',2,'u1',@a1@)" + kycFirst("app1", 2, "u1")
	// Each of these is the first event of its version otherwise.
	event := func(source, from, to, basis string) string {
		insert, listed := kycListed(kycReview, to)
		return fmt.Sprintf("%s;%s'app1',2,'u1','%s','%s','%s','x',1,%s%s)", strings.TrimSuffix(next, kycFirst("app1", 2, "u1")), insert, source, from, to, basis, listed)
	}
	d.refuse(t, []refusal{
		{"customer who approves", "23514 kyc_review_move", event("CUSTOMER", "UNSUBMITTED", "APPROVED_INTERNAL", "'',NULL,NULL")},
		{"customer who refuses himself", "23514 kyc_review_move", event("CUSTOMER", "UNSUBMITTED", "REJECTED_INTERNAL", "'',NULL,NULL")},
		{"operator who submits", "23514 kyc_review_move", event("OPERATOR", "UNSUBMITTED", "PENDING_INTERNAL", "'TEST','r1','case-1'")},
	})
	d.run(t, next)
}
