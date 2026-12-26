//go:build integration

package integration

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

func rekeyed(t *testing.T, got []postgres.Rekeyed, want string) {
	t.Helper()
	out := ""
	for _, r := range got {
		out += fmt.Sprintf("%s %d %d %d;", r.Table, r.Replaced, r.Left, r.Kept)
	}
	if out != want {
		t.Fatal("wrong count", out)
	}
}

// The customers of the older key go on under the next one alone. They keep their
// authenticator, their letters and the change of address that is under way.
func TestWalletNewKey(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	ctx := t.Context()
	extra := func() *pgx.Conn {
		c, err := pgx.ConnectConfig(ctx, d.a.Config())
		requireOK(t, err)
		t.Cleanup(func() { _ = c.Close(t.Context()) })
		return c
	}
	before := openCustomers(t, d.b, walletKey(1), walletKey(2))
	password := ports.NewSecret(customerPassword)
	change := func(c *client, email string) {
		t.Helper()
		d.letters(t)
		in := walletauth.EmailRequest{Password: password, Email: ports.NewSecret(email)}
		if c.seed != (ports.Secret{}) {
			in.Code = c.code(t)
		}
		_, err := c.ChangeEmail(ctx, from(c.n), c.pass.Session, in)
		answered(t, err, "")
	}
	// One has moved to another address before, and moves again.
	moved := before.client(t, d, 1, "first@example.test")
	change(moved, "second@example.test")
	for _, template := range []string{"mail.changeEmailOld", "mail.changeEmailNew"} {
		to := map[string]string{"mail.changeEmailOld": "first@example.test", "mail.changeEmailNew": "second@example.test"}[template]
		_, _, err := before.ConfirmEmailChange(ctx, from(1), moved.pass.Session, tokenIn(t, before.letter(t), template, to, "/change-email"))
		answered(t, err, "")
	}
	moved.email = "second@example.test"
	moved.signIn(t, customerPassword)
	moved.bind(t)
	// The change under way was proposed while the next key was current already.
	// It keeps the older key for the digests, and the next one for the address.
	next := openCustomers(t, d.b, walletKey(2), walletKey(1))
	moved.customers = next
	change(moved, "third@example.test")
	expect(t, d.a, "(SELECT (new_email_hmac_key_version,new_email_key_version)=(1,2) FROM wallet_email_changes WHERE status='PENDING')")
	leave := tokenIn(t, before.letter(t), "mail.changeEmailOld", "second@example.test", "/change-email")
	_, _, err := before.ConfirmEmailChange(ctx, from(1), moved.pass.Session, leave)
	answered(t, err, "")
	enter := tokenIn(t, before.letter(t), "mail.changeEmailNew", "third@example.test", "/change-email")
	// The next has proposed an address and called it off. The third has a letter that waits.
	calm := before.client(t, d, 2, "calm@example.test")
	change(calm, "other@example.test")
	_, err = calm.CancelEmailChange(ctx, from(2), calm.pass.Session)
	answered(t, err, "")
	answered(t, before.register(t, 3, "waits@example.test"), "")

	service, owner := openCustomers(t, d.b, walletKey(2), walletKey(1)), postgres.New(d.a)
	for _, by := range [][2]string{{"", "case-1"}, {"owner", ""}, {"owner", "a case"}} {
		if _, err = service.store.Rekey(ctx, owner, by[0], by[1]); !errors.Is(err, postgres.ErrInvalid) {
			t.Fatal("accepted", by, err)
		}
	}
	if _, err = before.store.Rekey(ctx, owner, "owner", "case-1"); !errors.Is(err, postgres.ErrInvalid) {
		t.Fatal("went back to the first key", err)
	}
	expect(t, d.a, "NOT EXISTS (SELECT FROM wallet_key_versions) AND NOT EXISTS (SELECT FROM wallet_rekeys)")

	// Every process writes the next key by now, as the procedure demands. Two of
	// them work on, and the same address is registered in each. A third one that
	// was not told yet knows the customers all the same. It must not write any
	// more: its last letters are replaced, but one more would stay behind.
	addresses := []string{"calm@example.test", "waits@example.test", "second@example.test"}
	behind := openCustomers(t, extra(), walletKey(1), walletKey(2))
	d.letters(t)
	for n, email := range addresses {
		answered(t, behind.register(t, 10+n, email), "")
	}
	expect(t, d.a, "(SELECT count(*)=3 FROM wallet_mail_outbox WHERE template='mail.accountExists' AND payload_key_version=1 AND payload_hmac_key_version=1)")
	live := []*customers{openCustomers(t, extra(), walletKey(2), walletKey(1)), openCustomers(t, extra(), walletKey(2), walletKey(1)), behind}
	var group sync.WaitGroup
	stop := make(chan struct{})
	for i, process := range live {
		group.Go(func() {
			for n := 0; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				for _, email := range addresses {
					if process == behind {
						break
					}
					uid := fmt.Sprintf("again%d-%d-%s", i, n, email)
					_, e := process.store.Register(ctx, from(20+n%200), walletauth.NewUser{UID: uid, Locale: "en-US", Email: ports.NewSecret(email),
						Credential: walletauth.Credential{Salt: make([]byte, 16), Hash: make([]byte, 32), MemoryKiB: 19456, Iterations: 2, Parallelism: 1},
						Notice: func(ports.Secret, string) walletauth.Link {
							return walletauth.Link{Digest: []byte(uid), Letter: walletauth.Letter{Template: "mail.accountExists"}}
						}})
					var r walletauth.Refusal
					if e != nil && (!errors.As(e, &r) || r.Code != "RATE_LIMITED") {
						t.Error("registration during the change", e)
					}
				}
				if pass, e := process.SignIn(ctx, from(2), login("calm@example.test", customerPassword)); e != nil || pass.Session.UID != calm.pass.Session.UID {
					t.Error("sign-in during the change", e)
				}
			}
		})
	}
	got, err := service.store.Rekey(ctx, owner, "owner", "case-1")
	close(stop)
	group.Wait()
	requireOK(t, err)
	if len(got) != 16 || got[0] != (postgres.Rekeyed{Table: "wallet_users", Replaced: 3}) {
		t.Fatal("wrong users", got)
	}
	// Nobody knows the first address of the one who left it.
	if got[1] != (postgres.Rekeyed{Table: "wallet_email_changes", Replaced: 2, Kept: 1}) || got[2].Left != 0 || got[2].Kept != 2 || got[3] != (postgres.Rekeyed{Table: "wallet_totp_factors", Replaced: 1}) ||
		got[4].Left != 0 || got[4].Kept != 0 || got[4].Replaced < 3 {
		t.Fatal("wrong count", got)
	}
	expect(t, d.a, "(SELECT count(*)=3 AND bool_and(email_key_version=2 AND email_hmac_key_version=2) FROM wallet_users)"+
		" AND (SELECT count(*)=27 AND bool_and(closed_at>=registered_at AND registered_by='owner' AND reference='case-1' AND key_version=2) FROM wallet_key_versions)"+
		" AND (SELECT count(*)=1 AND bool_and(status='COMPLETED') FROM wallet_email_changes WHERE new_email_hmac_key_version=1)"+
		" AND (SELECT bool_and(consumed_at IS NOT NULL) FROM wallet_email_tokens WHERE target_email_hmac_key_version=1)")

	// Now without the older key.
	d.past(t, "DELETE FROM wallet_login_guards")
	alone := openCustomers(t, d.b, walletKey(2))
	session, err := alone.Read(ctx, moved.pass.Ticket)
	answered(t, err, "")
	_, _, err = alone.ConfirmEmailChange(ctx, from(1), session, enter)
	answered(t, err, "")
	moved.customers, moved.email = alone, "third@example.test"
	moved.signIn(t, customerPassword)
	pass, err := alone.enter(t, 3, "waits@example.test", customerPassword)
	answered(t, err, "")
	for {
		job, found, err := alone.store.Outbox(time.Minute).Claim(ctx)
		if err != nil || found == walletauth.Nothing {
			t.Fatal("the letter is lost", err)
		}
		if job.Message.Template == "mail.verifyEmail" && found == walletauth.Held {
			answered(t, alone.VerifyEmail(ctx, from(3), pass.Session, linkIn(t, job)), "")
			break
		}
	}
	answered(t, alone.register(t, 4, "calm@example.test"), "")
	expect(t, d.a, "(SELECT count(*)=3 FROM wallet_users)")

	// Again there is nothing to do. What an older process writes afterwards needs
	// one more version, unless it is over by then.
	got, err = alone.store.Rekey(ctx, owner, "owner", "case-2")
	requireOK(t, err)
	rekeyed(t, got, "wallet_users 0 0 0;wallet_email_changes 0 0 1;wallet_email_tokens 0 0 2;wallet_totp_factors 0 0 0;wallet_mail_outbox 0 0 0;"+
		"kyc_drafts 0 0 0;kyc_applications 0 0 0;kyc_beneficial_owners 0 0 0;kyc_paired_reviews 0 0 0;kyc_review_events 0 0 0;kyc_attachments 0 0 0;channel_transfers 0 0 0;channel_cases 0 0 0;wallet_beneficiaries 0 0 0;wallet_withdrawals 0 0 0;wallet_convert_orders 0 0 0;")
	expect(t, d.a, "(SELECT count(*)=27 AND bool_and(reference='case-1') FROM wallet_key_versions)")
	answered(t, before.register(t, 5, "late@example.test"), "")
	if got, err = service.store.Rekey(ctx, owner, "owner", "case-3"); !errors.Is(err, postgres.ErrRekeyClosed) || got != nil {
		t.Fatal("used a closed key", got, err)
	}
	later := openCustomers(t, d.b, walletKey(3), walletKey(2))
	// Without the first key that customer cannot move, and is not touched.
	if got, err = later.store.Rekey(ctx, owner, "owner", "case-4"); !errors.Is(err, postgres.ErrRekeyLeft) {
		t.Fatal("left somebody behind in silence", err)
	}
	rekeyed(t, got, "wallet_users 3 1 0;wallet_email_changes 1 0 2;wallet_email_tokens 5 1 4;")
	expect(t, d.a, "(SELECT count(*)=6 AND bool_and(closed_at IS NULL) FROM wallet_key_versions WHERE key_version=3)")
	got, err = openCustomers(t, d.b, walletKey(3), walletKey(2), walletKey(1)).store.Rekey(ctx, owner, "owner", "case-4")
	requireOK(t, err)
	rekeyed(t, got[:3], "wallet_users 1 0 0;wallet_email_changes 1 0 1;wallet_email_tokens 3 0 2;")
	expect(t, d.a, "NOT EXISTS (SELECT FROM wallet_key_versions WHERE closed_at IS NULL) AND (SELECT count(*)=4 AND bool_and(email_hmac_key_version=3) FROM wallet_users)")
	pass, err = openCustomers(t, d.b, walletKey(3)).enter(t, 5, "late@example.test", customerPassword)
	if answered(t, err, ""); pass.Session.UID == "" {
		t.Fatal("nobody")
	}
}

// Rows that do not fit together are not made to fit. The key stays registered
// until somebody has looked at them.
func TestWalletNewKeyRefuses(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	ctx := t.Context()
	before := openCustomers(t, d.b, walletKey(1))
	one := before.client(t, d, 1, "one@example.test")
	one.bind(t)
	answered(t, before.register(t, 2, "two@example.test"), "")
	service, owner := openCustomers(t, d.b, walletKey(2), walletKey(1)), postgres.New(d.a)
	stuck := func(table, breaks, mends string) {
		t.Helper()
		d.past(t, breaks)
		got, err := service.store.Rekey(ctx, owner, "owner", "case-1")
		if !errors.Is(err, postgres.ErrRekeyLeft) {
			t.Fatal(table, "was replaced", err)
		}
		if last := got[len(got)-1]; table != "wallet_users" && (last.Table != table || last.Left != 1) || table == "wallet_users" && got[0].Left != 1 {
			t.Fatal("wrong table", got)
		}
		expect(t, d.a, "(SELECT count(*)>0 FROM wallet_key_versions WHERE table_name='"+table+"' AND closed_at IS NULL)")
		d.past(t, mends)
	}
	flip := "set_byte(%[1]s,0,get_byte(%[1]s,0)#1)"
	for _, c := range []struct{ table, column, row string }{
		{"wallet_users", "email_hmac", "uid='" + one.pass.Session.UID + "'"}, {"wallet_users", "email_cipher", "uid='" + one.pass.Session.UID + "'"},
		{"wallet_totp_factors", "secret_cipher", "status='ACTIVE'"}, {"wallet_mail_outbox", "payload_hmac", "status='PENDING'"}, {"wallet_mail_outbox", "payload_cipher", "status='PENDING'"},
	} {
		sql := "UPDATE " + c.table + " SET " + c.column + "=" + fmt.Sprintf(flip, c.column) + " WHERE " + c.row
		stuck(c.table, sql, sql)
	}
	_, err := service.store.Rekey(ctx, owner, "owner", "case-1")
	requireOK(t, err)
	_, err = openCustomers(t, d.b, walletKey(2)).enter(t, 2, "two@example.test", customerPassword)
	answered(t, err, "")
}

// A customer who moves while the next key is current already has an address
// under that key and a digest under the older one.
func TestWalletNewKeyAfterMove(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	ctx := t.Context()
	next := openCustomers(t, d.b, walletKey(2), walletKey(1))
	p := openCustomers(t, d.b, walletKey(1)).client(t, d, 1, "first@example.test")
	p.customers = next
	d.letters(t)
	_, err := next.ChangeEmail(ctx, from(1), p.pass.Session, walletauth.EmailRequest{Password: ports.NewSecret(customerPassword), Email: ports.NewSecret("second@example.test")})
	answered(t, err, "")
	for _, link := range [][2]string{{"mail.changeEmailOld", "first@example.test"}, {"mail.changeEmailNew", "second@example.test"}} {
		_, _, err = next.ConfirmEmailChange(ctx, from(1), p.pass.Session, tokenIn(t, next.letter(t), link[0], link[1], "/change-email"))
		answered(t, err, "")
	}
	p.email = "second@example.test"
	p.signIn(t, customerPassword)
	p.bind(t)
	expect(t, d.a, "(SELECT (email_key_version,email_hmac_key_version)=(2,1) FROM wallet_users)")
	got, err := next.store.Rekey(ctx, postgres.New(d.a), "owner", "case-1")
	requireOK(t, err)
	if got[0] != (postgres.Rekeyed{Table: "wallet_users", Replaced: 1}) || len(got) != 16 {
		t.Fatal("wrong count", got)
	}
	expect(t, d.a, "(SELECT (email_key_version,email_hmac_key_version)=(2,2) FROM wallet_users)")
	d.past(t, "DELETE FROM wallet_login_guards")
	p.customers = openCustomers(t, d.b, walletKey(2))
	p.signIn(t, customerPassword)

	// The older key is gone. The change that is over had been sealed with it.
	d.past(t, "UPDATE wallet_email_changes SET new_email_key_version=1")
	_, err = p.ReadEmailChange(ctx, p.pass.Session)
	answered(t, err, "NOT_FOUND")
	_, err = p.CancelEmailChange(ctx, from(1), p.pass.Session)
	answered(t, err, "NOT_FOUND")
}

// The papers of a customer are sealed here a second time, from the written rule
// and not with the code under test: the keys come from the secret of the wallet
// file, and the text belongs to its row and to the plain columns beside it.
func paperKey(version int32, use string) []byte { return labelKey(version, "octoport-kyc/v1", use) }

func paperSeal(t *testing.T, version int32) cipher.AEAD {
	t.Helper()
	return labelSeal(t, version, "octoport-kyc/v1")
}

func labelKey(version int32, label, use string) []byte {
	mac := hmac.New(sha256.New, []byte(walletKey(version).Secret.Reveal()))
	mac.Write([]byte(ports.Canonical(label, use).Reveal()))
	return mac.Sum(nil)
}

func labelSeal(t *testing.T, version int32, label string) cipher.AEAD {
	t.Helper()
	block, err := aes.NewCipher(labelKey(version, label, "encryption"))
	requireOK(t, err)
	aead, err := cipher.NewGCM(block)
	requireOK(t, err)
	return aead
}

// papers lists every sealed text of the customer: its table, the condition of
// its row, its column and what it is bound to.
type paper struct {
	table, row, column, text string
	place                    []string
}

func (d *walletTables) papers(t *testing.T, uid string) []paper {
	t.Helper()
	const app = "app1"
	sum := sha256.Sum256([]byte("d1"))
	all := []paper{
		{"kyc_drafts", "application_id='app1'", "payload", `{"fields":{}}`, []string{"issuer", uid, app, "1", "BUSINESS", "3"}},
		{"kyc_applications", "version=1", "payload", `{"digest":"d1"}`, []string{"issuer", uid, app, "1", "BUSINESS", "3"}},
		{"kyc_beneficial_owners", "version=1", "details", `{"name":"A"}`, []string{"issuer", uid, app, "1", numbered("o1"), "true", "25.5", "false"}},
		{"kyc_paired_reviews", "review_id='p1'", "reason", "why", []string{"issuer", uid, "p1", app, "1", "RESUME", "2", "ops-2", "TEST", "case-1"}},
		{"kyc_review_events", "actor='ops-1'", "note", "blurred", []string{"issuer", uid, app, "1", "2", "ops-1", "OPERATOR", "PENDING_INTERNAL", "REJECTED_INTERNAL", "BLURRED", "Send it again.", "r1", "case-1"}},
		{"kyc_attachments", "slot='ownerId'", "dek", strings.Repeat("k", 32), []string{"issuer", uid, numbered("d1"), "ownerId", numbered("o1"), "image/png", "10", hex.EncodeToString(sum[:]), "quarantine/d1"}},
	}
	sealed := map[string]string{}
	for _, p := range all {
		nonce := make([]byte, 12)
		_, _ = rand.Read(nonce)
		place := ports.Canonical(append([]string{p.table, p.column}, p.place...)...).Reveal()
		sealed[p.table] = "'\\x" + hex.EncodeToString(paperSeal(t, 1).Seal(nonce, nonce, []byte(p.text), []byte(place))) + "'"
	}
	mac := hmac.New(sha256.New, paperKey(1, "digest"))
	mac.Write([]byte(ports.Canonical("kyc_applications", "issuer", uid, app, "1", "d1").Reveal()))
	d.past(t, kycDraft+"'app1','"+uid+"','BUSINESS',"+sealed["kyc_drafts"]+",1,3);"+
		kycSubmit+"'app1',1,'"+uid+"','BUSINESS','sub1',1,'\\x"+hex.EncodeToString(mac.Sum(nil))+"',1,"+sealed["kyc_applications"]+",1,1,1,3);UPDATE kyc_applications SET status='REJECTED_INTERNAL',revision=2;"+
		kycOwner+"'app1',1,@o1@,"+sealed["kyc_beneficial_owners"]+",1,true,25.5,false);"+
		strings.Replace(kycReview, "reference)", "reference,note_cipher,note_key_version)", 1)+"'app1',1,'ops-1','OPERATOR','PENDING_INTERNAL','REJECTED_INTERNAL','Send it again.',2,'BLURRED','r1','case-1',"+sealed["kyc_review_events"]+",1)"+
		";INSERT INTO kyc_paired_reviews(entity_id,review_id,application_id,version,kind,revision,proposed_by,reason_code,reference,reason_cipher,reason_key_version) VALUES('issuer','p1','app1',1,'RESUME',2,'ops-2','TEST','case-1',"+sealed["kyc_paired_reviews"]+",1)"+
		kycFirst("app1", 1, uid)+";"+
		kycAttachment+"@d1@,'"+uid+"','ownerId',@o1@,'image/png',10,#d1#,'quarantine/d1',"+sealed["kyc_attachments"]+",1)")
	return all
}

// Identity documents are kept for years. Everything sealed for them moves to the
// next key, and nothing that was tampered with does.
func TestWalletNewKeyPapers(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	ctx := t.Context()
	uid := openCustomers(t, d.b, walletKey(1)).client(t, d, 1, "one@example.test").pass.Session.UID
	all := d.papers(t, uid)
	service, owner := openCustomers(t, d.b, walletKey(2), walletKey(1)), postgres.New(d.a)
	change := func(p paper, column string) {
		t.Helper()
		d.past(t, "UPDATE "+p.table+" SET "+column+"=set_byte("+column+",20,get_byte("+column+",20)#1) WHERE "+p.row)
	}
	// Before the owner registers a key, the service cannot move anything at all.
	for _, p := range all {
		key := p.column + "_key_version"
		set := p.column + "_cipher=" + p.column + "_cipher||'\\x01'," + key + "=9"
		if p.table == "kyc_applications" {
			set += ",content_hmac=sha256(content_hmac),content_hmac_key_version=9"
		}
		if err := d.try(ctx, d.b, "UPDATE "+p.table+" SET "+set+" WHERE "+p.row); !refusedBy(err, "LP013 not registered") {
			t.Error(p.table, "took a key that nobody registered", err)
		}
	}
	for _, p := range all {
		change(p, p.column+"_cipher")
	}
	stuck := func(replaced, left string) {
		t.Helper()
		got, err := service.store.Rekey(ctx, owner, "owner", "case-1")
		if !errors.Is(err, postgres.ErrRekeyLeft) || len(got) != 11 {
			t.Fatal("replaced what does not open", got, err)
		}
		out := ""
		for i, r := range got[5:11] {
			if out += fmt.Sprint(r.Replaced, r.Left, r.Kept, ";"); r.Table != all[i].table {
				t.Fatal("wrong table", got)
			}
		}
		if out != replaced+left {
			t.Fatal("wrong count", out)
		}
		expect(t, d.a, "(SELECT count(*)=8 FROM wallet_key_versions WHERE table_name LIKE 'kyc%' AND closed_at IS NULL)")
	}
	stuck("", "0 1 0;0 1 0;0 1 0;0 1 0;0 1 0;0 1 0;")
	for _, p := range all {
		change(p, p.column+"_cipher")
	}
	// The text opens, but its digest is not the one of the row.
	change(all[1], "content_hmac")
	stuck("1 0 0;", "0 1 0;1 0 0;1 0 0;1 0 0;1 0 0;")
	change(all[1], "content_hmac")
	_, err := service.store.Rekey(ctx, owner, "owner", "case-1")
	requireOK(t, err)
	for _, p := range all {
		var version int32
		var sealed []byte
		requireOK(t, d.b.QueryRow(ctx, "SELECT "+p.column+"_key_version,"+p.column+"_cipher FROM "+p.table+" WHERE "+p.row).Scan(&version, &sealed))
		place := []byte(ports.Canonical(append([]string{p.table, p.column}, p.place...)...).Reveal())
		text, err := paperSeal(t, 2).Open(nil, sealed[:12], sealed[12:], place)
		if version != 2 || err != nil || string(text) != p.text {
			t.Error(p.table, "does not open under the next key alone", version, err)
		}
	}
	mac := hmac.New(sha256.New, paperKey(2, "digest"))
	mac.Write([]byte(ports.Canonical("kyc_applications", "issuer", uid, "app1", "1", "d1").Reveal()))
	expect(t, d.a, "(SELECT content_hmac='\\x"+hex.EncodeToString(mac.Sum(nil))+"' AND content_hmac_key_version=2 FROM kyc_applications)"+
		" AND (SELECT count(*)=6 FROM wallet_rekeys WHERE table_name LIKE 'kyc%') AND (SELECT count(*)=1 FROM kyc_review_events WHERE note_cipher IS NULL)")
}

// The payer of a transfer and the report of a case are sealed by the written rule
// as well, with keys that open neither a letter nor a document.
func TestWalletNewKeyChannels(t *testing.T) {
	const label = "octoport-payout-review/v1"
	d := openTables(t, "00043_wallet_recon")
	ctx := t.Context()
	place := func(names ...string) []byte { return []byte(ports.Canonical(names...).Reveal()) }
	sealed := func(version int32, text string, names ...string) string {
		nonce := sha256.Sum256(place(names...))
		return "'\\x" + hex.EncodeToString(labelSeal(t, version, label).Seal(nonce[:12:12], nonce[:12], []byte(text), place(names...))) + "'"
	}
	seal := func(text string, names ...string) string { return sealed(1, text, names...) }
	about := func(version int32, kind, subject string) string {
		sum := sha256.Sum256([]byte("{\"amount\":\"6\"}"))
		mac := hmac.New(sha256.New, labelKey(version, label, "digest"))
		mac.Write(place("channel_cases", "issuer", kind, subject, hex.EncodeToString(sum[:])))
		return "'\\x" + hex.EncodeToString(mac.Sum(nil)) + "'"
	}
	report := func(version int32) string { return about(version, "TRANSFER_DIVERGENT", "t1") }
	d.run(t, channelAccounts, walletArrival("w1", "t1", "USDT", "TRC20", "tx1", "5", "DEPOSIT"), walletArrival("w1", "t2", "USDT", "TRC20", "tx2", "5", "DEPOSIT"),
		"UPDATE channel_transfers SET counterparty_cipher="+seal("payer", "channel_transfers", "counterparty", "issuer", "t1")+",counterparty_key_version=1 WHERE transfer_id='t1'",
		strings.Replace(caseRow, "~report~", seal("{\"amount\":\"6\"}", "channel_cases", "evidence", "issuer", "TRANSFER_DIVERGENT", "t1"), 1)+"'TRANSFER_DIVERGENT','t1','t1',"+report(1)+")",
		proposeCase("t1", "ADOPT"), approveCase("t1"), executeCase("t1", ",replaced_cipher="+seal("5", "channel_cases", "replaced", "issuer", "TRANSFER_DIVERGENT", "t1")+",replaced_key_version=1"),
		strings.Replace(caseRow, "~report~", seal("{\"amount\":\"6\"}", "channel_cases", "evidence", "issuer", "TRANSFER_DIVERGENT", "t1"), 1)+"'TRANSFER_DIVERGENT','t1','t1',"+report(1)+")")
	service, owner := openCustomers(t, d.b, walletKey(2), walletKey(1)), postgres.New(d.a)
	// Of these rows one half has moved already.
	half := func(kind string, evidence int32) string {
		row := strings.Replace(caseRow, "~report~", sealed(evidence, "{\"amount\":\"6\"}", "channel_cases", "evidence", "issuer", kind, "t2"), 1)
		return row + "'" + kind + "','t2','t2'," + about(3-evidence, kind, "t2") + ")"
	}
	d.past(t, half("REBOOKED", 1)+";"+half("NATIVE_TO_CUSTOMER", 2)+
		";UPDATE channel_cases SET content_hmac_key_version=2 WHERE kind='REBOOKED';UPDATE channel_cases SET evidence_key_version=2 WHERE kind='NATIVE_TO_CUSTOMER'")
	// What does not open stays, and does not keep the ones after it.
	change := "UPDATE channel_cases SET evidence_cipher=set_byte(evidence_cipher,20,get_byte(evidence_cipher,20)#1) WHERE status='CLOSED'"
	d.past(t, change)
	got, err := service.store.Rekey(ctx, owner, "owner", "case-1")
	if !errors.Is(err, postgres.ErrRekeyLeft) {
		t.Fatal("replaced what does not open", got, err)
	}
	rekeyed(t, got[11:], "channel_transfers 1 0 0;channel_cases 3 1 0;")
	d.past(t, change)
	got, err = service.store.Rekey(ctx, owner, "owner", "case-1")
	requireOK(t, err)
	rekeyed(t, got[11:], "channel_transfers 0 0 0;channel_cases 1 0 0;wallet_beneficiaries 0 0 0;wallet_withdrawals 0 0 0;wallet_convert_orders 0 0 0;")
	expect(t, d.a, "(SELECT count(*)=4 AND bool_and(content_hmac=CASE kind WHEN 'REBOOKED' THEN "+about(2, "REBOOKED", "t2")+"::bytea WHEN 'NATIVE_TO_CUSTOMER' THEN "+about(2, "NATIVE_TO_CUSTOMER", "t2")+" ELSE "+report(2)+
		" END AND content_hmac_key_version=2 AND evidence_key_version=2 AND coalesce(replaced_key_version,2)=2) FROM channel_cases)")
	// The end of a case may come from a process that still seals with the older key.
	d.past(t, "UPDATE channel_cases SET replaced_cipher="+seal("5", "channel_cases", "replaced", "issuer", "TRANSFER_DIVERGENT", "t1")+",replaced_key_version=1 WHERE replaced_cipher IS NOT NULL;DELETE FROM wallet_rekeys;DELETE FROM wallet_key_versions")
	got, err = service.store.Rekey(ctx, owner, "owner", "case-1")
	requireOK(t, err)
	rekeyed(t, got[11:], "channel_transfers 0 0 0;channel_cases 1 0 0;wallet_beneficiaries 0 0 0;wallet_withdrawals 0 0 0;wallet_convert_orders 0 0 0;")
	for column, names := range map[string][]string{"counterparty": {"channel_transfers", "counterparty", "issuer", "t1"}, "evidence": {"channel_cases", "evidence", "issuer", "TRANSFER_DIVERGENT", "t1"}, "replaced": {"channel_cases", "replaced", "issuer", "TRANSFER_DIVERGENT", "t1"}} {
		var sealed []byte
		requireOK(t, d.b.QueryRow(ctx, "SELECT "+column+"_cipher FROM "+names[0]+" WHERE "+column+"_key_version=2 AND transfer_id='t1' LIMIT 1").Scan(&sealed))
		text, err := labelSeal(t, 2, label).Open(nil, sealed[:12], sealed[12:], place(names...))
		if want := map[string]string{"counterparty": "payer", "evidence": "{\"amount\":\"6\"}", "replaced": "5"}[column]; err != nil || string(text) != want {
			t.Error(column, "does not open under the next key alone", err)
		}
	}
}

// The digest of a conversion has nothing sealed next to it. It moves only if it is
// that of its own request.
func TestWalletNewKeyConversions(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	intent := func(version int32, number string) string {
		mac := hmac.New(sha256.New, labelKey(version, "octoport-wallet/v1", "digest"))
		mac.Write([]byte(ports.Canonical("convert intent", "issuer", "w1", number, "Q1").Reveal()))
		return "'\\x" + hex.EncodeToString(mac.Sum(nil)) + "'"
	}
	order := func(id, number, digest string) string {
		return "INSERT INTO wallet_convert_orders(entity_id,order_id,wallet_account_id,client_order_id,intent_hmac,intent_hmac_key_version,quote_id,pair,side,from_amount,fee_amount,to_amount,journal_id,risk_event_id)" +
			" VALUES('issuer','" + id + "','w1','" + number + "'," + digest + ",1,'Q1','USDT/USD','BUY',1,0,1,1,1);"
	}
	d.past(t, order("C1", "one", intent(1, "one"))+order("C2", "two", intent(1, "other"))+order("C3", "three", intent(1, "three")))
	service, owner := openCustomers(t, d.b, walletKey(2), walletKey(1)), postgres.New(d.a)
	got, err := service.store.Rekey(t.Context(), owner, "owner", "case-1")
	if !errors.Is(err, postgres.ErrRekeyLeft) {
		t.Fatal("a request that is not its own", got, err)
	}
	rekeyed(t, got[15:], "wallet_convert_orders 2 1 0;")
	expect(t, d.a, "(SELECT array_agg(intent_hmac ORDER BY order_id)=ARRAY["+intent(2, "one")+"::bytea,"+intent(1, "other")+","+intent(2, "three")+"] AND array_agg(intent_hmac_key_version ORDER BY order_id)='{2,1,2}' FROM wallet_convert_orders)")
	d.past(t, "UPDATE wallet_convert_orders SET intent_hmac="+intent(1, "two")+" WHERE order_id='C2'")
	got, err = service.store.Rekey(t.Context(), owner, "owner", "case-1")
	requireOK(t, err)
	rekeyed(t, got[15:], "wallet_convert_orders 1 0 0;")
}

// A row counts as moved only if every sealed value and every digest of it has.
func TestWalletNewKeyHalves(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	ctx := t.Context()
	one := openCustomers(t, d.b, walletKey(1)).client(t, d, 1, "one@example.test")
	d.papers(t, one.pass.Session.UID)
	d.past(t, `CREATE TABLE old_users AS SELECT uid,email_cipher FROM wallet_users;CREATE TABLE old_mail AS SELECT mail_id,payload_cipher FROM wallet_mail_outbox WHERE payload_cipher IS NOT NULL;
 CREATE TABLE old_papers AS SELECT application_id,content_hmac FROM kyc_applications`)
	service, owner := openCustomers(t, d.b, walletKey(2), walletKey(1)), postgres.New(d.a)
	_, err := service.store.Rekey(ctx, owner, "owner", "case-1")
	requireOK(t, err)
	d.past(t, `UPDATE wallet_users u SET email_cipher=o.email_cipher,email_key_version=1 FROM old_users o WHERE o.uid=u.uid;
 UPDATE wallet_mail_outbox m SET payload_cipher=o.payload_cipher,payload_key_version=1 FROM old_mail o WHERE o.mail_id=m.mail_id;
 UPDATE kyc_applications a SET content_hmac=o.content_hmac,content_hmac_key_version=1 FROM old_papers o WHERE o.application_id=a.application_id;
 DELETE FROM wallet_rekeys;DELETE FROM wallet_key_versions;DELETE FROM wallet_login_guards`)
	got, err := service.store.Rekey(ctx, owner, "owner", "case-2")
	requireOK(t, err)
	for i, table := range map[int]string{0: "wallet_users", 4: "wallet_mail_outbox", 6: "kyc_applications"} {
		if got[i].Table != table || got[i].Replaced == 0 || got[i].Left != 0 {
			t.Error("one half was left behind", got[i])
		}
	}
	expect(t, d.a, `(SELECT bool_and(email_key_version=2 AND email_hmac_key_version=2) FROM wallet_users) AND (SELECT count(*)>0 AND bool_and(payload_key_version=2 AND payload_hmac_key_version=2) FROM wallet_mail_outbox WHERE payload_cipher IS NOT NULL)
 AND (SELECT bool_and(payload_key_version=2 AND content_hmac_key_version=2) FROM kyc_applications)`)
	one.customers = openCustomers(t, d.b, walletKey(2))
	one.signIn(t, customerPassword)
}

// A process that nobody has told yet writes to a table that is closed already,
// while the command is still busy with the later ones. Without another look at
// all of them the older key would be thrown away and this customer be lost.
func TestWalletNewKeyGap(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	ctx := t.Context()
	openCustomers(t, d.b, walletKey(1)).client(t, d, 1, "one@example.test")
	_, err := d.a.Exec(ctx, `CREATE FUNCTION late_writer() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		INSERT INTO wallet_users(entity_id,uid,email_cipher,email_key_version,email_hmac_key_version,email_hmac,email_masked,locale,login_revision)
		VALUES('issuer','late',decode(repeat('ab',40),'hex'),1,1,sha256('late'),'x***@mail.test','en-US',1);
		INSERT INTO wallet_login_credentials(entity_id,uid,revision,algorithm,memory_kib,iterations,parallelism,salt,password_hash)
		VALUES('issuer','late',1,'ARGON2ID',19456,2,1,sha256('salt'),sha256('login'));
		RETURN NULL; END $$;
		CREATE TRIGGER late_writer AFTER UPDATE ON wallet_key_versions FOR EACH ROW
		WHEN (NEW.table_name='wallet_mail_outbox' AND NEW.key_column='payload_key_version') EXECUTE FUNCTION late_writer()`)
	requireOK(t, err)
	service, owner := openCustomers(t, d.b, walletKey(2), walletKey(1)), postgres.New(d.a)
	got, err := service.store.Rekey(ctx, owner, "owner", "case-1")
	if !errors.Is(err, postgres.ErrRekeyClosed) {
		t.Fatal("did not see the late customer", got, err)
	}
	if got[0] != (postgres.Rekeyed{Table: "wallet_users", Replaced: 1, Left: 1}) || got[4].Left != 0 {
		t.Fatal("wrong count", got)
	}
	expect(t, d.a, "NOT EXISTS (SELECT FROM wallet_key_versions WHERE closed_at IS NULL) AND (SELECT count(*)=1 FROM wallet_users WHERE email_hmac_key_version=1)")
	// The version stays closed, whoever asks again.
	if got, err = service.store.Rekey(ctx, owner, "owner", "case-2"); !errors.Is(err, postgres.ErrRekeyClosed) || got != nil {
		t.Fatal("used a closed key", got, err)
	}
}

// Tables that no group replaces are named, and the command does not claim to be
// done while one of them needs the older key.
func TestWalletNewKeyElsewhere(t *testing.T) {
	d := openTables(t, "00043_wallet_recon")
	ctx := t.Context()
	openCustomers(t, d.b, walletKey(1)).client(t, d, 1, "one@example.test")
	d.past(t, "INSERT INTO wallet_virtual_accounts(entity_id,virtual_account_id,wallet_account_id,currency,provider,provider_reference,details_cipher,details_key_version,account_hmac,account_hmac_key_version,account_last4)"+
		" VALUES('issuer','va1','w1','USD','sim','ref1',~va~,1,#va#,1,'0001')")
	service, owner := openCustomers(t, d.b, walletKey(2), walletKey(1)), postgres.New(d.a)
	got, err := service.store.Rekey(ctx, owner, "owner", "case-1")
	if !errors.Is(err, postgres.ErrRekeyOther) {
		t.Fatal("said that all is done", got, err)
	}
	if len(got) != 17 || got[0] != (postgres.Rekeyed{Table: "wallet_users", Replaced: 1}) || got[16] != (postgres.Rekeyed{Table: "wallet_virtual_accounts", Left: 1}) {
		t.Fatal("wrong tables", got)
	}
	d.past(t, "UPDATE wallet_virtual_accounts SET details_key_version=2,account_hmac_key_version=2")
	got, err = service.store.Rekey(ctx, owner, "owner", "case-1")
	if requireOK(t, err); len(got) != 16 {
		t.Fatal("wrong tables", got)
	}

	// Every key of the database is replaced, named, or left out for a reason:
	// counters run out, and the log is never written again.
	raw, err := os.ReadFile("../../db/queries/wallet_rekey.sql")
	requireOK(t, err)
	covered := map[string]bool{"wallet_key_versions": true, "wallet_login_guards": true, "wallet_security_events": true}
	for _, r := range got {
		covered[r.Table] = true
	}
	_, others, _ := strings.Cut(string(raw), "-- name: OtherWalletKeys")
	named := map[string]string{}
	for _, m := range regexp.MustCompile(`FROM (\w+) WHERE ([^\n]*_version <> [^\n]*)`).FindAllStringSubmatch(others, -1) {
		named[m[1]] = " " + m[2]
	}
	rows, err := d.a.Query(ctx, "SELECT c.table_name::text,c.column_name::text FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema,table_name)"+
		" WHERE c.table_schema=current_schema() AND t.table_type='BASE TABLE' AND c.column_name LIKE '%key\\_version'")
	requireOK(t, err)
	keys, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (k [2]string, err error) { return k, r.Scan(&k[0], &k[1]) })
	requireOK(t, err)
	for _, k := range keys {
		if !covered[k[0]] && !strings.Contains(named[k[0]], " "+k[1]+" <> ") {
			t.Error("a key that nobody mentions", k)
		}
	}
	if len(keys) < 30 || len(named) != 5 {
		t.Fatal("nothing compared", len(keys), len(named))
	}
}
