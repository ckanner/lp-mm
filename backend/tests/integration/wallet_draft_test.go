//go:build integration

package integration

import (
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
)

func (c *customers) applications(t *testing.T) kyc.Service {
	t.Helper()
	var text [2]string
	for i, name := range []string{"kyc-fields.json", "countries.json"} {
		raw, err := os.ReadFile("../../../contracts/" + name)
		requireOK(t, err)
		text[i] = string(raw)
	}
	matrix, err := kyc.Parse(text[0], text[1])
	requireOK(t, err)
	return kyc.Service{Store: c.store, Matrix: matrix, Now: time.Now}
}

func filler(s walletauth.Session) kyc.Customer {
	return kyc.Customer{UID: s.UID, Revision: s.Revision, Verified: s.Verified}
}

func typed(base int64, name string) kyc.Change {
	return kyc.Change{Base: base, Schema: 3, Form: kyc.Form{Type: kyc.Business, Fields: map[string]string{"companyName": name},
		Owners: []kyc.Owner{{ID: numbered("o1"), Fields: map[string]string{"idNumber": "X0000001"}}}}}
}

func TestWalletDraft(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	ctx := t.Context()
	c, other := openCustomers(t, d.a, walletKey(1)), openCustomers(t, d.b, walletKey(1))
	one, two := c.client(t, d, 1, "one@example.test"), c.client(t, d, 2, "two@example.test")
	papers, elsewhere := c.applications(t), other.applications(t)
	me, stranger := filler(one.pass.Session), filler(two.pass.Session)
	mine := func(want string) {
		t.Helper()
		got, err := papers.ReadDraft(ctx, me)
		if err != nil || got.Form.Fields["companyName"] != want {
			t.Fatal("not my draft", err)
		}
	}

	_, err := papers.ReadDraft(ctx, me)
	answered(t, err, "NOT_FOUND")
	_, err = papers.SaveDraft(ctx, me, typed(1, "Early Ltd"))
	answered(t, err, "KYC_STALE")
	first, err := papers.SaveDraft(ctx, me, typed(0, "First Ltd"))
	answered(t, err, "")
	if read, err := elsewhere.ReadDraft(ctx, me); err != nil || !reflect.DeepEqual(read, first) || first.Revision != 1 || first.ID == "" {
		t.Fatal("another draft", err)
	}
	// Neither the name nor the number of the document is stored as it was typed.
	expect(t, d.b, "(SELECT position('First' in encode(payload_cipher,'escape'))=0 AND position('X0000001' in encode(payload_cipher,'escape'))=0 AND schema_version=3 FROM kyc_drafts)")

	// Two pages were open. The one that saves last has not seen the other.
	second, err := elsewhere.SaveDraft(ctx, me, typed(1, "Second Ltd"))
	answered(t, err, "")
	for _, base := range []int64{0, 1, 3} {
		_, err = papers.SaveDraft(ctx, me, typed(base, "Late Ltd"))
		answered(t, err, "KYC_STALE")
	}
	// The answer to a change may get lost. Sent again it gives the same one, also
	// through another process, and nothing is written twice.
	for _, again := range []kyc.Service{papers, elsewhere} {
		got, err := again.SaveDraft(ctx, me, typed(1, "Second Ltd"))
		if answered(t, err, ""); !reflect.DeepEqual(got, second) {
			t.Fatal("another answer", got.Revision)
		}
	}
	person := typed(1, "Second Ltd")
	person.Form = kyc.Form{Type: kyc.Individual}
	_, err = papers.SaveDraft(ctx, me, person)
	answered(t, err, "KYC_STALE")
	mine("Second Ltd")
	if second.ID != first.ID || second.Revision != 2 {
		t.Fatal("another application", second.Revision)
	}
	// At the same moment only one of them wins, also for the first draft.
	for base, who := range map[int64]kyc.Customer{2: me, 0: stranger} {
		a, b := both(func() error { _, err := papers.SaveDraft(ctx, who, typed(base, "A Ltd")); return err },
			func() error { _, err := elsewhere.SaveDraft(ctx, who, typed(base, "B Ltd")); return err })
		if a == nil {
			a, b = b, a
		}
		answered(t, b, "")
		answered(t, a, "KYC_STALE")
	}

	// Another customer sees nothing, and a text that was moved does not open.
	theirs, err := papers.ReadDraft(ctx, stranger)
	if err != nil || theirs.ID == first.ID || theirs.Revision != 1 {
		t.Fatal("not the own draft", err)
	}
	const moved = "UPDATE kyc_drafts a SET payload_cipher=b.payload_cipher FROM kyc_drafts b WHERE a.uid<>b.uid"
	d.past(t, "UPDATE kyc_drafts SET revision=3;"+moved)
	for _, who := range []kyc.Customer{me, stranger} {
		_, err = papers.ReadDraft(ctx, who)
		answered(t, err, "UNAVAILABLE")
	}
	d.past(t, moved+";UPDATE kyc_drafts SET revision=1 WHERE uid='"+stranger.UID+"'")
	_, err = papers.ReadDraft(ctx, me)
	answered(t, err, "")

	// Nobody changes what is being reviewed. A refused version may be corrected.
	d.past(t, kycSubmit+"'"+first.ID+"',1,'"+me.UID+"','BUSINESS','sub1',1,#c1#,3,~p1~,1,1,1,3)")
	_, err = papers.SaveDraft(ctx, me, typed(3, "Under review Ltd"))
	answered(t, err, "CONFLICT")
	_, err = papers.SaveDraft(ctx, stranger, typed(1, "Free Ltd"))
	answered(t, err, "")
	d.past(t, "UPDATE kyc_applications SET status='REJECTED_KYC_VENDOR'")
	corrected, err := papers.SaveDraft(ctx, me, typed(3, "Corrected Ltd"))
	if answered(t, err, ""); corrected.ID != first.ID || corrected.Revision != 4 {
		t.Fatal("a correction belongs to the same application", corrected.Revision)
	}

	// The current documents are listed, not those of a recovery or replaced ones.
	for i, id := range []string{"a1", "a2", "a3"} {
		slot := []string{"governance", "recoveryIdentity", "incorporation"}[i]
		d.run(t, kycAttachment+"@"+id+"@,'"+me.UID+"','"+slot+"',NULL,'image/png',9,#"+id+"#,'kyc/"+id+"',~"+id+"~,1)")
	}
	d.run(t, "UPDATE kyc_attachments SET detached_at='2001-01-01' WHERE attachment_id=@a3@")
	listed, err := papers.ReadDraft(ctx, me)
	if err != nil || len(listed.Papers) != 1 || listed.Papers[0].ID != numbered("a1") || listed.Papers[0].Slot != "governance" || listed.Papers[0].Status != "QUARANTINED" || listed.Papers[0].Size != 9 {
		t.Fatal("wrong documents", err, len(listed.Papers))
	}

	// The next key opens it, and saving uses that one.
	next := openCustomers(t, d.b, walletKey(2), walletKey(1)).applications(t)
	_, err = next.SaveDraft(ctx, me, typed(4, "Next key Ltd"))
	answered(t, err, "")
	expect(t, d.b, "(SELECT payload_key_version=2 FROM kyc_drafts WHERE uid='"+me.UID+"')")

	// The session may be older than what happened to its customer.
	for _, now := range []string{"identity_revision=identity_revision+1", "status='DISABLED'"} {
		d.past(t, "UPDATE wallet_users SET "+now+" WHERE uid='"+stranger.UID+"'")
		_, err = papers.SaveDraft(ctx, stranger, typed(2, "Stopped Ltd"))
		answered(t, err, "UNAUTHENTICATED")
		d.past(t, "UPDATE wallet_users SET status='ACTIVE',identity_revision=1 WHERE uid='"+stranger.UID+"'")
	}
	d.past(t, "UPDATE wallet_users SET email_verified_at=NULL WHERE uid='"+stranger.UID+"'")
	_, err = papers.SaveDraft(ctx, stranger, typed(2, "Unverified Ltd"))
	answered(t, err, "EMAIL_UNVERIFIED")
	stranger.Verified = false
	_, err = papers.SaveDraft(ctx, stranger, typed(2, "Unverified Ltd"))
	var refusal kyc.Refusal
	if !errors.As(err, &refusal) || refusal.Code != kyc.Unverified {
		t.Fatal(err)
	}
}
