//go:build integration

package integration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/localdocstore"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
	"github.com/ckanner/lp-mm/backend/internal/ports/scan"
)

// readsPapers is the engine of these tests. It knows one harmful text.
type readsPapers struct {
	err  error
	seen int
}

func (e *readsPapers) Scan(_ context.Context, plain []byte) (scan.Report, error) {
	e.seen++
	return scan.Report{Clean: !bytes.Contains(plain, []byte("harmful")), By: "engine/1"}, e.err
}

// papers is one wallet process and the one that checks documents, over the same
// objects.
type papers struct {
	kyc.Service
	*kyc.Checker
	files *localdocstore.Store
	eye   *readsPapers
	now   time.Time
	said  []string
}

func (c *customers) papers(t *testing.T, files *localdocstore.Store) *papers {
	t.Helper()
	p := &papers{Service: c.applications(t), files: files, eye: &readsPapers{}, now: time.Now()}
	p.Service.Entity, p.Service.Files = "issuer", files
	p.Service.Report = func(code string) { p.said = append(p.said, code) }
	p.Checker = &kyc.Checker{Entity: "issuer", Desk: c.store, Files: files, Scanner: p.eye, Timeout: time.Minute, Idle: time.Second, Now: func() time.Time { return p.now }, Report: p.Service.Report}
	return p
}

// round lets the checker do everything once.
func (p *papers) round(t *testing.T, said ...string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p.said = nil
	p.Wait = func(context.Context, time.Duration) { cancel() }
	requireOK(t, p.Run(ctx))
	if !slices.Equal(p.said, said) {
		t.Fatal(p.said)
	}
}

func (p *papers) objects(t *testing.T) (quarantine, clean int) {
	t.Helper()
	count := func(area docstore.Area) (n int) {
		for after := ""; ; {
			all, err := p.files.List(t.Context(), area, after)
			requireOK(t, err)
			if len(all) == 0 {
				return n
			}
			n += len(all)
			after = all[len(all)-1].Name
		}
	}
	return count(docstore.Quarantine), count(docstore.Clean)
}

func (p *papers) holds(t *testing.T, quarantine, clean int) {
	t.Helper()
	if q, c := p.objects(t); q != quarantine || c != clean {
		t.Fatalf("%d in quarantine and %d clean", q, c)
	}
}

func document(name, slot string) kyc.Upload {
	return kyc.Upload{Document: kyc.Document{Slot: slot}, ID: numbered(name), MediaType: "application/pdf", Body: []byte("%PDF-1.7 " + name)}
}

func proofOf(name string) kyc.Upload {
	in := document(name, "recoveryIdentity")
	in.Proof = true
	return in
}

func codeOf(err error) string {
	var one kyc.Refusal
	var other walletauth.Refusal
	switch {
	case errors.As(err, &one):
		return one.Code
	case errors.As(err, &other):
		return other.Code
	case err != nil:
		return err.Error()
	}
	return ""
}

func storeOf(t *testing.T) *localdocstore.Store {
	t.Helper()
	files, err := localdocstore.New(t.TempDir(), 5<<20+kyc.Spare)
	requireOK(t, err)
	t.Cleanup(func() { _ = files.Close() })
	return files
}

func TestWalletPapers(t *testing.T) {
	d := openTables(t, "00044_hedge_endings")
	ctx, files := t.Context(), storeOf(t)
	c, other := openCustomers(t, d.a, walletKey(1)), openCustomers(t, d.b, walletKey(1))
	me, stranger := filler(c.client(t, d, 1, "one@example.test").pass.Session), filler(c.client(t, d, 2, "two@example.test").pass.Session)
	p, elsewhere := c.papers(t, files), other.papers(t, files)
	send := func(who kyc.Customer, in kyc.Upload, want string) kyc.Paper {
		t.Helper()
		got, err := p.Upload(ctx, who, in)
		if codeOf(err) != want {
			t.Fatalf("want %q, got %v", want, err)
		}
		return got
	}
	drop := func(who kyc.Customer, name, want string) {
		t.Helper()
		if err := p.DropPaper(ctx, who, numbered(name)); codeOf(err) != want {
			t.Fatalf("want %q, got %v", want, err)
		}
	}
	current := func(want ...string) {
		t.Helper()
		read, err := p.ReadDraft(ctx, me)
		requireOK(t, err)
		var got []string
		for _, paper := range read.Papers {
			got = append(got, paper.ID)
		}
		for i, name := range want {
			want[i] = numbered(name)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatal("other documents", len(got))
		}
	}

	// A document belongs to a draft and to a purpose that the draft has.
	send(me, document("a1", "passport"), "NOT_FOUND")
	person := kyc.Change{Schema: 3, Form: kyc.Form{Type: kyc.Individual, Fields: map[string]string{}}}
	_, err := p.SaveDraft(ctx, me, person)
	requireOK(t, err)
	send(me, document("a1", "governance"), "INVALID_REQUEST")
	p.holds(t, 0, 0)
	first := send(me, document("a1", "passport"), "")
	p.holds(t, 1, 0)
	if first.Status != "QUARANTINED" || first.SentAt.IsZero() {
		t.Fatal("wrong answer", first)
	}
	expect(t, d.b, "(SELECT scan_status='QUARANTINED' AND dek_key_version=1 AND position('PDF' in encode(dek_cipher,'escape'))=0 AND object_key<>attachment_id FROM kyc_attachments)")
	// The answer may get lost. The same document again changes nothing, also
	// through another process.
	if again := send(me, document("a1", "passport"), ""); again != first {
		t.Fatal("another answer", again)
	}
	if again, err := elsewhere.Upload(ctx, me, document("a1", "passport")); err != nil || again != first {
		t.Fatal("another answer elsewhere", err)
	}
	p.holds(t, 1, 0)
	changed := document("a1", "passport")
	changed.Body = append(changed.Body, '!')
	send(me, changed, "CONFLICT")
	send(me, document("a1", "wealthProof"), "CONFLICT")
	// The number of another customer means nothing here.
	_, err = p.SaveDraft(ctx, stranger, person)
	requireOK(t, err)
	theirs := send(stranger, document("a1", "passport"), "")
	p.holds(t, 2, 0)
	expect(t, d.b, "(SELECT count(*)=2 AND count(DISTINCT uid)=2 AND count(DISTINCT object_key)=2 FROM kyc_attachments WHERE attachment_id='"+numbered("a1")+"')")
	drop(stranger, "a2", "NOT_FOUND")

	// The next document for a purpose takes the place of the last one.
	send(me, document("a2", "passport"), "")
	send(me, document("a3", "wealthProof"), "")
	current("a2", "a3")
	send(me, document("a1", "passport"), "CONFLICT")
	drop(me, "a1", "")
	drop(me, "a3", "")
	drop(me, "a3", "")
	drop(me, "a9", "NOT_FOUND")
	current("a2")
	expect(t, d.b, "(SELECT count(*)=2 AND bool_and(deleted_at IS NOT NULL) FROM kyc_attachments WHERE detached_at IS NOT NULL)")
	if again := send(stranger, document("a1", "passport"), ""); again != theirs {
		t.Fatal("lost the document of another customer", again)
	}
	// Each owner of a company has the own document for the same purpose.
	company := filler(c.client(t, d, 3, "three@example.test").pass.Session)
	owners := []kyc.Owner{{ID: numbered("o1")}, {ID: numbered("o2")}}
	_, err = p.SaveDraft(ctx, company, kyc.Change{Schema: 3, Form: kyc.Form{Type: kyc.Business, Owners: owners}})
	requireOK(t, err)
	for _, sent := range []struct{ name, owner string }{{"e1", "o1"}, {"e2", "o2"}, {"e3", "o1"}} {
		in := document(sent.name, "ownerId")
		in.Owner = numbered(sent.owner)
		send(company, in, "")
	}
	expect(t, d.b, "(SELECT array_agg(attachment_id ORDER BY owner_id=$2)=ARRAY[$3,$4] FROM kyc_attachments WHERE uid=$1 AND detached_at IS NULL)", company.UID, numbered("o1"), numbered("e2"), numbered("e3"))

	// A proof is no document of the application, and the other way round.
	send(me, proofOf("r1"), "")
	drop(me, "r1", "NOT_FOUND")
	current("a2")

	// At the same moment one document has one row, and one purpose one document.
	var one, two kyc.Paper
	a, b := both(func() (err error) { one, err = p.Upload(ctx, me, document("b1", "wealthProof")); return err },
		func() (err error) { two, err = elsewhere.Upload(ctx, me, document("b1", "wealthProof")); return err })
	if a != nil || b != nil || one != two {
		t.Fatal("two answers", a, b)
	}
	a, b = both(func() error { _, err := p.Upload(ctx, me, document("b2", "wealthProof")); return err },
		func() error { _, err := elsewhere.Upload(ctx, me, document("b3", "wealthProof")); return err })
	if a != nil || b != nil {
		t.Fatal(a, b)
	}
	expect(t, d.b, "(SELECT count(*)=1 FROM kyc_attachments WHERE uid='"+me.UID+"' AND slot='wealthProof' AND detached_at IS NULL)")
	expect(t, d.b, "(SELECT count(*)=1 FROM kyc_attachments WHERE uid='"+me.UID+"' AND attachment_id='"+numbered("b1")+"')")

	// What was submitted stays, whatever the customer does with it afterwards.
	read, err := p.ReadDraft(ctx, me)
	requireOK(t, err)
	d.past(t, "UPDATE kyc_attachments SET scan_status='CLEAN',scan_report='x',scanned_at=now() WHERE uid='"+me.UID+"' AND attachment_id=@a2@")
	d.run(t, kycSubmit+"'"+read.ID+"',1,'"+me.UID+"','INDIVIDUAL','sub1',1,#c1#,"+fmt.Sprint(read.Revision)+",~p1~,1,0,1,3);"+kycBind+"'"+read.ID+"',1,'"+me.UID+"',@a2@)"+kycFirst(read.ID, 1, me.UID))
	send(me, document("c1", "passport"), "CONFLICT")
	drop(me, "a2", "CONFLICT")
	if again := send(me, document("a2", "passport"), ""); again.Status != "CLEAN" {
		t.Fatal("another answer", again)
	}
	d.past(t, "UPDATE kyc_applications SET status='REJECTED_KYC_VENDOR'")
	send(me, document("c1", "passport"), "")
	expect(t, d.b, "(SELECT detached_at IS NOT NULL AND deleted_at IS NULL FROM kyc_attachments WHERE uid='"+me.UID+"' AND attachment_id='"+numbered("a2")+"')")

	// The session may be older than what happened to its customer.
	for _, now := range []string{"identity_revision=identity_revision+1", "status='DISABLED'"} {
		d.past(t, "UPDATE wallet_users SET "+now+" WHERE uid='"+me.UID+"'")
		send(me, document("d1", "passport"), "UNAUTHENTICATED")
		drop(me, "c1", "UNAUTHENTICATED")
		d.past(t, "UPDATE wallet_users SET status='ACTIVE',identity_revision=1 WHERE uid='"+me.UID+"'")
	}
	d.past(t, "UPDATE wallet_users SET email_verified_at=NULL WHERE uid='"+me.UID+"'")
	send(me, document("d1", "passport"), "EMAIL_UNVERIFIED")
	send(me, proofOf("r2"), "")
}

// Rows count, also those of documents that were taken back.
func TestWalletPaperQuota(t *testing.T) {
	d := openTables(t, "00044_hedge_endings")
	ctx, files := t.Context(), storeOf(t)
	c := openCustomers(t, d.a, walletKey(1))
	me, stranger := filler(c.client(t, d, 1, "one@example.test").pass.Session), filler(c.client(t, d, 2, "two@example.test").pass.Session)
	p := c.papers(t, files)
	for _, who := range []kyc.Customer{me, stranger} {
		_, err := p.SaveDraft(ctx, who, kyc.Change{Schema: 3, Form: kyc.Form{Type: kyc.Individual}})
		requireOK(t, err)
	}
	fill := func(name, slot string, n int) {
		t.Helper()
		d.past(t, "INSERT INTO kyc_attachments(entity_id,attachment_id,uid,slot,media_type,size_bytes,content_sha256,object_key,dek_cipher,dek_key_version,created_at,detached_at,deleted_at) "+
			"SELECT 'issuer',md5('"+name+"'||i)::uuid::text,'"+me.UID+"','"+slot+"','image/png',9,#x#,'"+name+"'||i,~x~,1,now()-interval '23 hours',now(),now() FROM generate_series(0,"+fmt.Sprint(n-1)+") i")
	}
	fill("k", "passport", 59)
	fill("p", "recoveryIdentity", 4)
	d.past(t, "UPDATE kyc_attachments SET created_at=now()-interval '23 hours 50 minutes' WHERE attachment_id IN (@k7@,@p2@)")
	for name, in := range map[string]func(string) kyc.Upload{"application": func(id string) kyc.Upload { return document(id, "passport") }, "proof": proofOf} {
		last := in("last" + name[:1])
		first, err := p.Upload(ctx, me, last)
		requireOK(t, err)
		_, err = p.Upload(ctx, me, in("over"+name[:1]))
		var limited walletauth.Refusal
		if !errors.As(err, &limited) || limited.Code != "RATE_LIMITED" || time.Until(limited.RetryAt).Round(time.Minute) != 10*time.Minute {
			t.Fatal(name, err, limited.RetryAt)
		}
		// The last one again is no other document, and another customer has the own quota.
		if again, err := p.Upload(ctx, me, in("last"+name[:1])); err != nil || again != first {
			t.Fatal(name, "again", err)
		}
		_, err = p.Upload(ctx, stranger, in("other"+name[:1]))
		requireOK(t, err)
	}
	p.holds(t, 4, 0)
	d.past(t, "UPDATE kyc_attachments SET created_at=now()-interval '24 hours' WHERE attachment_id IN (@k7@,@p2@)")
	for _, in := range []kyc.Upload{document("later", "passport"), proofOf("laterp")} {
		if _, err := p.Upload(ctx, me, in); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWalletDocuments(t *testing.T) {
	d := openTables(t, "00044_hedge_endings")
	ctx, files := t.Context(), storeOf(t)
	c := openCustomers(t, d.a, walletKey(1))
	me := filler(c.client(t, d, 1, "one@example.test").pass.Session)
	p := c.papers(t, files)
	_, err := p.SaveDraft(ctx, me, kyc.Change{Schema: 3, Form: kyc.Form{Type: kyc.Individual}})
	requireOK(t, err)
	send := func(in kyc.Upload) {
		t.Helper()
		_, err := p.Upload(ctx, me, in)
		requireOK(t, err)
	}
	state := func(name, want string) {
		t.Helper()
		expect(t, d.b, "(SELECT concat_ws(' ',scan_status,scan_report,CASE WHEN deleted_at IS NOT NULL THEN 'deleted' END,CASE WHEN purged_at IS NOT NULL THEN 'purged' END)=$2 FROM kyc_attachments WHERE uid=$1 AND attachment_id=$3)",
			me.UID, want, numbered(name))
	}
	bad := document("harmful", "wealthProof")
	send(document("good", "passport"))
	send(bad)
	send(proofOf("proof"))

	// Without a scanner, or with one that does not answer, nothing is let through.
	p.Scanner = nil
	p.round(t)
	p.Scanner, p.eye.err = p.eye, scan.ErrUnavailable
	p.round(t, "DOCUMENT_SCANNER_UNAVAILABLE")
	p.holds(t, 3, 0)
	state("good", "QUARANTINED")
	p.eye.err = nil
	p.round(t, "DOCUMENT_REJECTED")
	p.holds(t, 1, 2)
	state("good", "CLEAN engine/1")
	state("harmful", "REJECTED engine/1")
	state("proof", "CLEAN engine/1")
	seen := p.eye.seen
	if p.round(t); p.eye.seen != seen {
		t.Fatal("scanned again")
	}

	// A key that belongs to another document does not open this one.
	send(document("moved", "chinaIdFront"))
	send(document("next", "chinaIdBack"))
	const swap = "UPDATE kyc_attachments a SET dek_cipher=b.dek_cipher FROM kyc_attachments b WHERE a.attachment_id=@moved@ AND b.attachment_id=@next@"
	d.past(t, swap)
	p.round(t, "DOCUMENT_DAMAGED")
	state("moved", "QUARANTINED")
	state("next", "CLEAN engine/1")

	// The customer takes back what is being checked. Its copies go away.
	send(document("quick", "selfieWithNote"))
	requireOK(t, p.DropPaper(ctx, me, numbered("quick")))
	requireOK(t, p.DropPaper(ctx, me, numbered("moved")))
	if decided, err := p.Desk.Decide(ctx, kyc.Held{UID: me.UID, Paper: kyc.Paper{ID: numbered("quick")}}, kyc.Passed, "engine/1"); err != nil || decided {
		t.Fatal("decided on what was taken back", err)
	}
	p.round(t)
	state("quick", "QUARANTINED deleted purged")
	state("moved", "QUARANTINED deleted purged")
	p.holds(t, 1, 3)
	send(document("good2", "passport"))
	p.round(t)
	state("good", "CLEAN engine/1 deleted purged")
	p.holds(t, 1, 3)

	// A harmful object is kept for a week, and for good if somebody has submitted it.
	d.past(t, "UPDATE kyc_attachments SET scanned_at=now()-interval '6 days 23 hours' WHERE scan_status='REJECTED'")
	p.round(t)
	state("harmful", "REJECTED engine/1")
	const old = "UPDATE kyc_attachments SET scanned_at=now()-interval '7 days 1 hour' WHERE scan_status='REJECTED'"
	d.past(t, old+";"+kycBind+"'app',1,'"+me.UID+"',@harmful@)")
	p.round(t)
	state("harmful", "REJECTED engine/1")
	d.past(t, "DELETE FROM kyc_application_attachments")
	p.round(t)
	state("harmful", "REJECTED engine/1 purged")
	p.holds(t, 0, 3)

	// A proof that nobody has used for a week is taken back. A used one stays.
	const aged = "UPDATE kyc_attachments SET created_at=now()-interval '7 days 1 hour'"
	d.past(t, "UPDATE kyc_attachments SET created_at=now()-interval '6 days 23 hours'")
	p.round(t)
	state("proof", "CLEAN engine/1")
	d.past(t, aged+";INSERT INTO wallet_recoveries(entity_id,recovery_id,uid,kind,attachment_id,identity_revision) VALUES('issuer','r1','"+me.UID+"','LOST_TOTP',@proof@,1)")
	p.round(t)
	state("proof", "CLEAN engine/1")
	d.past(t, "UPDATE kyc_attachments SET scan_status='REJECTED',scanned_at=now()-interval '7 days 1 hour' WHERE attachment_id=@proof@")
	p.round(t)
	state("proof", "REJECTED engine/1")
	d.past(t, "UPDATE kyc_attachments SET scan_status='CLEAN' WHERE attachment_id=@proof@;DELETE FROM wallet_recoveries")
	p.round(t)
	state("proof", "CLEAN engine/1 deleted purged")
	state("good2", "CLEAN engine/1")
	p.holds(t, 0, 2)

	// An upload that broke off leaves an object without a row. A day later it goes,
	// and with it the second copy that a crash after a verdict left behind.
	var object string
	requireOK(t, d.b.QueryRow(ctx, "SELECT object_key FROM kyc_attachments WHERE uid=$1 AND attachment_id=$2", me.UID, numbered("good2")).Scan(&object))
	requireOK(t, files.Put(ctx, docstore.Quarantine, object, []byte("copy")))
	requireOK(t, files.Put(ctx, docstore.Quarantine, "LOST", []byte("lost")))
	requireOK(t, files.Put(ctx, docstore.Clean, "LOST", []byte("lost")))
	// Another legal entity may share the store. Its objects are not lost ones.
	d.past(t, "INSERT INTO kyc_attachments(entity_id,attachment_id,uid,slot,media_type,size_bytes,content_sha256,object_key,dek_cipher,dek_key_version,scan_status,scan_report,scanned_at) "+
		"VALUES('other',@x1@,'x1','passport','image/png',9,#x1#,'OTHERS',~x1~,1,'CLEAN','x',now())")
	requireOK(t, files.Put(ctx, docstore.Clean, "OTHERS", []byte("others")))
	send(document("fresh", "wealthProof"))
	p.Scanner = nil
	p.now = p.now.Add(23 * time.Hour)
	p.round(t)
	p.holds(t, 3, 4)
	p.now = p.now.Add(2 * time.Hour)
	p.round(t)
	p.holds(t, 1, 3)
	if _, err = files.Get(ctx, docstore.Clean, object); err != nil {
		t.Fatal("deleted what is needed", err)
	}

	// With the next key the same document opens and is let through.
	next := openCustomers(t, d.b, walletKey(2), walletKey(1)).papers(t, files)
	next.round(t)
	state("fresh", "CLEAN engine/1")
}
