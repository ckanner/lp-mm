//go:build integration

package integration

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simkyc"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	port "github.com/ckanner/lp-mm/backend/internal/ports/kyc"
)

// reviews is one process that works for a scripted provider, and the staff.
type reviews struct {
	*postgres.KycChannel
	d      *walletTables
	store  *postgres.WalletAuth
	inbox  *inbox.Service[inboxTx]
	keys   inboxKeys
	alarms []inbox.Incident
	orders int
	spoken string // The level that messages name. Without it they name the right one.
}

// sentAt is the level that every request here goes out for.
const sentAt = "level one"

func (c *customers) reviews(t *testing.T, d *walletTables, keys inboxKeys) *reviews {
	t.Helper()
	r := &reviews{d: d, store: c.store, keys: keys}
	// Whoever agrees first has to be there when the second one does.
	d.run(t, `INSERT INTO access_users(entity_id,principal,revision,profile,salt,password_hash,encrypted_factor,enabled)
		VALUES('issuer','ops-2',1,'{"Organization":"issuer","Principal":"ops-2","Role":"operator","Grants":["WALLET_COMPLIANCE"]}',
			decode(repeat('00',16),'hex'),sha256('x'),decode(repeat('00',60),'hex'),true) ON CONFLICT DO NOTHING`)
	var err error
	r.KycChannel, err = postgres.NewKycChannel(c.store, keys.sealer(t, 1), func(_ context.Context, i inbox.Incident) { r.alarms = append(r.alarms, i) },
		kyc.Channel{Provider: simkyc.Provider, Environment: "sandbox", Level: sentAt, Types: []string{kyc.Individual}, Lease: time.Minute})
	requireOK(t, err)
	store, err := postgres.NewInbox(postgres.New(inboxPool(t, d.cfg.RuntimeParams["search_path"])), "issuer", keys.vault(t, 1), quick)
	requireOK(t, err)
	r.inbox, err = inbox.New(store, r.Merger(), r.Listener())
	requireOK(t, err)
	return r
}

// order decides something about the version as it is now.
func (r *reviews) order(t *testing.T, action kyc.Action, app string, version int64) kyc.Order {
	t.Helper()
	r.orders++
	o := kyc.Order{RequestID: fmt.Sprintf("%s-%d-%d", app, version, r.orders), By: "ops-1", Reference: "case-1", ID: app, Version: version, Action: action, Code: "TEST"}
	if action == kyc.Approve {
		o.Checklist, o.Checked = 1, "documentValid,nameMatches"
	}
	if action == kyc.Reject {
		o.Reason = "Send it again."
	}
	if action.Paired() {
		o.Note = "Heard the customer."
	}
	requireOK(t, r.d.a.QueryRow(t.Context(), "SELECT revision FROM kyc_applications WHERE application_id=$1 AND version=$2", app, version).Scan(&o.Revision))
	return o
}

// asked is an order that somebody else has opened first, where it needs two people.
func (r *reviews) asked(t *testing.T, action kyc.Action, app string, version int64) (kyc.Order, error) {
	t.Helper()
	o := r.order(t, action, app, version)
	if !action.Paired() {
		return o, nil
	}
	first := r.order(t, action, app, version)
	first.By, o.Pair = "ops-2", first.RequestID
	r.d.past(t, "INSERT INTO ops_commands(entity_id,actor,operation_id,auth_revision,action,fingerprint) VALUES('issuer','ops-2','"+first.RequestID+"',1,'WALLET_REVIEW',repeat('0',64))")
	got, err := r.store.ReviewApplication(t.Context(), first)
	if err == nil && (got.Outcome != kyc.SecondWaits || got.Pair != first.RequestID || got.Revision != first.Revision) {
		t.Fatal("one person was enough", got)
	}
	return o, err
}

func (r *reviews) decide(t *testing.T, action kyc.Action, app string, version int64, want string) kyc.Verdict {
	t.Helper()
	o, err := r.asked(t, action, app, version)
	var got kyc.Verdict
	if err == nil {
		got, err = r.store.ReviewApplication(t.Context(), o)
	}
	if codeOf(err) != want {
		t.Fatalf("%s: want %q, got %v", action, want, err)
	}
	return got
}

// take expects this task about this version, or none.
func (r *reviews) take(t *testing.T, want kyc.Task, app string, version int64) kyc.Job {
	t.Helper()
	job, found, err := r.Take(t.Context(), "worker-1", true)
	if err != nil || found != (want != "") || job.Task != want || found && (job.ID != app || job.Version != version || job.RequestID != fmt.Sprintf("%s:%d", app, version)) {
		t.Fatalf("want %q, got %+v %v", want, job, err)
	}
	return job
}

// others are the processes for another provider, another place or other applicants.
// They find nothing here, neither to send nor to ask about.
func (r *reviews) others(t *testing.T) {
	t.Helper()
	for _, other := range []kyc.Channel{{Provider: "other", Environment: "sandbox", Types: []string{kyc.Individual}}, {Provider: simkyc.Provider, Environment: "production", Types: []string{kyc.Individual}},
		{Provider: simkyc.Provider, Environment: "sandbox", Types: []string{kyc.Business}}} {
		other.Lease, other.Level = time.Minute, sentAt
		stranger, err := postgres.NewKycChannel(r.store, r.keys.sealer(t, 1), func(context.Context, inbox.Incident) {}, other)
		requireOK(t, err)
		if job, found, err := stranger.Take(t.Context(), "worker-3", true); found || err != nil {
			t.Fatal("took the step of another", job, err)
		}
	}
}

func (r *reviews) settle(t *testing.T, job kyc.Job, in kyc.Result, want string) kyc.Plan {
	t.Helper()
	plan, err := r.Settle(t.Context(), job, in)
	requireOK(t, err)
	if got := strings.TrimSpace(plan.Status + " " + plan.Code); got != want {
		t.Fatalf("want %q, got %q", want, got)
	}
	return plan
}

func (r *reviews) learn(t *testing.T, job kyc.Job, state port.State, reason, want string) {
	t.Helper()
	got, err := r.Learn(t.Context(), job, port.Decision{VendorRef: job.Reference, ApplicationID: job.ID, Version: int(job.Version), Level: job.Level, State: state, Reason: reason, At: time.Now()})
	if err != nil || got != want {
		t.Fatalf("want %q, got %q %v", want, got, err)
	}
}

// hears delivers a signed message of the provider about this version. Its number
// is never the one that the provider has given to us.
func (r *reviews) hears(t *testing.T, id, app string, version int, state port.State) inbox.Result {
	t.Helper()
	raw := []byte(id + string(state))
	event, err := inbox.FromKYC(ports.SignedPayload{RawBody: raw}, port.WebhookEvent{Kind: ports.EventDecision, Delivery: ports.Delivery{Provider: simkyc.Provider, EventID: id, Digest: sha256.Sum256(raw), OccurredAt: time.Now()},
		Decision: port.Decision{VendorRef: "X-" + app, ApplicationID: app, Version: version, Level: cmp.Or(r.spoken, sentAt), State: state, At: time.Now()}}, nil)
	requireOK(t, err)
	got, err := r.inbox.Accept(t.Context(), event)
	if err != nil || got.State != inbox.Processed {
		t.Fatal(got.State, err)
	}
	return got.Result
}

// asks delivers a message that has to cause a question, and nothing else.
func (r *reviews) asks(t *testing.T, id, app string, version int, state port.State) {
	t.Helper()
	if got := r.hears(t, id, app, version, state); got != (inbox.Result{Disposition: inbox.Triggered, Reference: fmt.Sprintf("%s:%d", app, version)}) {
		t.Fatal(got)
	}
}

// later is what the clock does to every step and every question.
func (r *reviews) later(t *testing.T, by string) {
	t.Helper()
	r.d.past(t, "UPDATE wallet_provisioning_steps SET due_at=due_at-interval '"+by+"',lease_until=lease_until-interval '"+by+"',sent_at=sent_at-interval '"+by+"',searched_at=searched_at-interval '"+by+"',heard_at=heard_at-interval '"+by+"',created_at=created_at-interval '"+by+"'")
	r.d.past(t, "UPDATE kyc_applications SET status_at=status_at-interval '"+by+"'")
	r.d.past(t, "UPDATE channel_lookups SET due_at=due_at-interval '"+by+"',asked_at=asked_at-interval '"+by+"',claimed_until=claimed_until-interval '"+by+"',created_at=created_at-interval '"+by+"'")
}

// gap is as long as a message has to wait after the last question.
func (r *reviews) gap(t *testing.T) {
	t.Helper()
	r.take(t, "", "", 0)
	r.later(t, "11 seconds")
}

func (r *reviews) stands(t *testing.T, app string, version int, want string) {
	t.Helper()
	var got string
	requireOK(t, r.d.b.QueryRow(t.Context(), "SELECT status FROM kyc_applications WHERE application_id=$1 AND version=$2", app, version).Scan(&got))
	if got != want {
		t.Fatalf("%s:%d: want %s, got %s", app, version, want, got)
	}
}

// filed brings a submitted version to the provider, who has numbered it.
func (r *reviews) filed(t *testing.T, app string, version int64) {
	t.Helper()
	r.decide(t, kyc.Approve, app, version, "")
	r.settle(t, r.take(t, kyc.Send, app, version), kyc.Result{Answer: kyc.Filed, Reference: "V-" + app}, "DONE")
	r.later(t, "31 seconds")
}

func openReviews(t *testing.T, applicants int) (*walletTables, *customers, *reviews) {
	t.Helper()
	d := openTables(t, "00044_hedge_endings")
	for i := 1; i <= applicants; i++ {
		d.run(t, kycApplies(fmt.Sprintf("app%d", i), fmt.Sprintf("u%d", i))...)
	}
	c := openCustomers(t, d.a, walletKey(1))
	return d, c, c.reviews(t, d, newInboxKeys())
}

func TestWalletReviewOrders(t *testing.T) {
	d, c, r := openReviews(t, 5)
	ctx := t.Context()
	approve := r.order(t, kyc.Approve, "app1", 1)
	approve.Note = "Seen the original."
	for name, change := range map[string]func(*kyc.Order){"nobody": func(o *kyc.Order) { o.By = "" }, "no case": func(o *kyc.Order) { o.Reference = "" }, "no number": func(o *kyc.Order) { o.RequestID = "" }} {
		bad := approve
		change(&bad)
		if _, err := r.store.ReviewApplication(ctx, bad); codeOf(err) != "INVALID_REQUEST" {
			t.Error(name, err)
		}
	}
	other := approve
	other.ID = "app9"
	_, err := r.store.ReviewApplication(ctx, other)
	answered(t, err, "NOT_FOUND")
	other = approve
	other.Revision = 2
	_, err = r.store.ReviewApplication(ctx, other)
	answered(t, err, "KYC_STALE")
	r.decide(t, kyc.Suspend, "app1", 1, "CONFLICT")

	first, err := r.store.ReviewApplication(ctx, approve)
	if err != nil || first.Status != "APPROVED_INTERNAL" || first.Revision != 2 || first.At.IsZero() {
		t.Fatal(first, err)
	}
	// The answer got lost. Whatever has happened since, it is the same one, and the
	// number does not serve for anything else.
	r.take(t, kyc.Send, "app1", 1)
	if again, err := r.store.ReviewApplication(ctx, approve); err != nil || again != first {
		t.Fatal("another answer", again, err)
	}
	for name, change := range map[string]func(*kyc.Order){"note": func(o *kyc.Order) { o.Note = "" }, "person": func(o *kyc.Order) { o.By = "ops-2" }, "revision": func(o *kyc.Order) { o.Revision = 3 },
		"action": func(o *kyc.Order) { o.Action, o.Reason, o.Checklist, o.Checked = kyc.Reject, "x", 0, "" }, "list": func(o *kyc.Order) { o.Checklist = 2 }, "items": func(o *kyc.Order) { o.Checked = "nameMatches" }, "version": func(o *kyc.Order) { o.ID = "app2" }} {
		bad := approve
		change(&bad)
		if _, err = r.store.ReviewApplication(ctx, bad); codeOf(err) != "CONFLICT" {
			t.Error(name, err)
		}
	}
	expect(t, d.b, "(SELECT array_agg(source||':'||from_status||'>'||to_status ORDER BY revision)=ARRAY['CUSTOMER:UNSUBMITTED>PENDING_INTERNAL','OPERATOR:PENDING_INTERNAL>APPROVED_INTERNAL','SYSTEM:APPROVED_INTERNAL>PENDING_KYC_VENDOR'] FROM kyc_review_events WHERE application_id='app1')")
	expect(t, d.b, "(SELECT note_key_version=1 AND position('original' in encode(note_cipher,'escape'))=0 FROM kyc_review_events WHERE request_id=$1)", approve.RequestID)
	next := openCustomers(t, d.b, walletKey(1))

	// Two people decide about one version. One of them has seen an older one.
	refuse, agree := r.order(t, kyc.Reject, "app2", 1), r.order(t, kyc.Approve, "app2", 1)
	one, two := both(func() error { _, err := c.store.ReviewApplication(ctx, refuse); return err }, func() error { _, err := next.store.ReviewApplication(ctx, agree); return err })
	if one != nil || codeOf(two) != "KYC_STALE" {
		t.Fatal("want one decision", one, two)
	}
	expect(t, d.b, "(SELECT count(*)=2 FROM kyc_review_events WHERE application_id='app2') AND (SELECT revision=2 FROM kyc_applications WHERE application_id='app2')")
	// The same click twice is one decision.
	same := r.order(t, kyc.Reject, "app3", 1)
	one, two = both(func() error { _, err := c.store.ReviewApplication(ctx, same); return err }, func() error { _, err := next.store.ReviewApplication(ctx, same); return err })
	if one != nil || two != nil {
		t.Fatal("two answers", one, two)
	}
	expect(t, d.b, "(SELECT count(*)=2 FROM kyc_review_events WHERE application_id='app3')")

	// Somebody else gives the number to another application at the same moment.
	tx, err := d.a.Begin(ctx)
	requireOK(t, err)
	_, err = tx.Exec(ctx, kycRefuse("app4", 1))
	requireOK(t, err)
	order := kyc.Order{RequestID: "app4:1:2", By: "ops-1", Reference: "case-1", ID: "app5", Version: 1, Revision: 1, Action: kyc.Approve, Code: "TEST", Checklist: 1, Checked: "nameMatches"}
	late := make(chan error, 1)
	go func() { _, err := next.store.ReviewApplication(ctx, order); late <- err }()
	for n := 0; n == 0; time.Sleep(5 * time.Millisecond) {
		select {
		case err := <-late:
			t.Fatal("did not wait", err)
		default:
			_, err = tx.Exec(ctx, "SELECT pg_stat_clear_snapshot()")
			requireOK(t, err)
			requireOK(t, tx.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE wait_event_type='Lock' AND query LIKE '%AddKycReview%' AND datname=current_database()").Scan(&n))
		}
	}
	requireOK(t, tx.Commit(ctx))
	if err := <-late; codeOf(err) != "CONFLICT" {
		t.Fatal("one number for two applications", err)
	}
	r.stands(t, "app5", 1, "PENDING_INTERNAL")
	expect(t, d.b, "NOT EXISTS (SELECT FROM wallet_provisioning_steps WHERE application_id='app5')")

	// The answer is lost, and then nobody gets to see whether the number was used.
	order.RequestID = "app5-1"
	first, err = next.store.ReviewApplication(ctx, order)
	requireOK(t, err)
	tx, err = d.a.Begin(ctx)
	requireOK(t, err)
	_, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('channel/issuer/kyc:app5:1',0))")
	requireOK(t, err)
	hurried, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if _, err := next.store.ReviewApplication(hurried, order); codeOf(err) != "RESULT_UNKNOWN" {
		t.Fatal("says that nothing was accepted", err)
	}
	requireOK(t, tx.Rollback(ctx))
	if again, err := r.store.ReviewApplication(ctx, order); err != nil || again != first {
		t.Fatal("another answer", again, err)
	}
}

// The bank account and the addresses come later. Until then their part of the
// way is written by hand.
func TestWalletReviewAccounts(t *testing.T) {
	d, _, r := openReviews(t, 3)
	d.run(t, kycPath("app1", 1, "ACTIVE")...)
	r.decide(t, kyc.Suspend, "app1", 1, "UNAVAILABLE") // There is no account at all.
	d.run(t, "INSERT INTO wallet_accounts(entity_id,wallet_account_id,uid,legal_party_id) VALUES('issuer','w1','u1','party1'),('issuer','w2','u2','party2')", "UPDATE wallet_accounts SET status='ACTIVE' WHERE uid='u1'")
	if got := r.decide(t, kyc.Suspend, "app1", 1, ""); got.Status != "SUSPENDED" {
		t.Fatal(got)
	}
	expect(t, d.b, "(SELECT array_agg(status ORDER BY uid)=ARRAY['SUSPENDED','PROVISIONING'] FROM wallet_accounts)")
	if got := r.decide(t, kyc.Resume, "app1", 1, ""); got.Status != "ACTIVE" {
		t.Fatal(got)
	}
	expect(t, d.b, "(SELECT array_agg(status ORDER BY uid)=ARRAY['ACTIVE','PROVISIONING'] FROM wallet_accounts)")
	r.decide(t, kyc.Close, "app1", 1, "CONFLICT")

	// The bank has an account, and nobody knows yet whether it is the right one.
	d.run(t, kycPath("app2", 1, "VA_OPENED")...)
	d.run(t, "INSERT INTO wallet_virtual_accounts(entity_id,virtual_account_id,wallet_account_id,currency,provider,provider_reference,details_cipher,details_key_version,account_hmac,account_hmac_key_version,account_last4) VALUES('issuer','va1','w2','USD','sim','ref1',~va~,1,#va#,1,'0001')")
	if got := r.decide(t, kyc.Suspend, "app2", 1, ""); got.Status != "PROVISIONING_REVIEW" {
		t.Fatal(got)
	}
	r.decide(t, kyc.Resume, "app2", 1, "CONFLICT")
	r.decide(t, kyc.Close, "app2", 1, "KYC_BANK_OPEN")
	d.refuse(t, []refusal{{"closed while the bank holds an account", "LP013 bank account is still open", kycMove("app2", 1, "OPERATOR", "PROVISIONING_REVIEW", "CLOSED")},
		{"addresses go on without the check", "LP013 cannot move from PROVISIONING_REVIEW to ALLOCATING_ADDRESSES", kycMove("app2", 1, "SYSTEM", "PROVISIONING_REVIEW", "ALLOCATING_ADDRESSES")}})
	d.run(t, "UPDATE wallet_virtual_accounts SET status='CLOSED'")
	if got := r.decide(t, kyc.Close, "app2", 1, ""); got.Status != "CLOSED" {
		t.Fatal(got)
	}
	expect(t, d.b, "(SELECT array_agg(status ORDER BY uid)=ARRAY['ACTIVE','PROVISIONING'] FROM wallet_accounts)")

	// The bank account belongs to the opening, so a renewal ends without it.
	d.run(t, "INSERT INTO wallet_virtual_accounts(entity_id,virtual_account_id,wallet_account_id,currency,provider,provider_reference,details_cipher,details_key_version,account_hmac,account_hmac_key_version,account_last4) VALUES('issuer','va2','w1','USD','sim','ref2',~vb~,1,#vb#,1,'0002')",
		strings.Replace(kycSubmit, "schema_version)", "schema_version,purpose)", 1)+"'app1',2,'u1','INDIVIDUAL','sub2',1,#c#,1,~p~,1,0,1,3,'RENEWAL');"+kycBind+"'app1',2,'u1',@u1doc@)"+kycFirst("app1", 2, "u1"))
	r.decide(t, kyc.Approve, "app1", 2, "")
	r.decide(t, kyc.Close, "app1", 2, "")
}

// What leaves for the provider is read under the request, and each document that is
// opened leaves a record. The last look at the channel is kept apart from all.
func TestWalletProviderDossier(t *testing.T) {
	d, _, r := openReviews(t, 2)
	r.decide(t, kyc.Approve, "app1", 1, "")
	job := r.take(t, kyc.Send, "app1", 1)
	other := job
	other.Owner = "worker-2"
	for _, call := range []func(kyc.Job) error{
		func(j kyc.Job) error { _, err := r.Dossier(t.Context(), j); return err },
		func(j kyc.Job) error { _, err := r.Open(t.Context(), j, "x"); return err },
	} {
		if err := call(other); codeOf(err) != "CONFLICT" {
			t.Fatal("read by somebody else", err)
		}
	}
	// The rows of these tests are sealed with nothing, so the content does not open.
	if _, err := r.Dossier(t.Context(), job); !errors.Is(err, kyc.ErrSealed) {
		t.Fatal(err)
	}
	var document string
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT attachment_id FROM kyc_application_attachments WHERE application_id='app1'").Scan(&document))
	d.past(t, "UPDATE kyc_attachments SET scan_status='REJECTED',scan_report='test',scanned_at=now() WHERE attachment_id='"+document+"'")
	if _, err := r.Open(t.Context(), job, document); codeOf(err) != "NOT_FOUND" {
		t.Fatal("a document that is not clean", err)
	}
	d.past(t, "UPDATE kyc_attachments SET scan_status='CLEAN' WHERE attachment_id='"+document+"'")
	if held, err := r.Open(t.Context(), job, document); err != nil || held.ID != document || held.UID != "u1" {
		t.Fatal(held, err)
	}
	var foreign string
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT attachment_id FROM kyc_application_attachments WHERE application_id='app2'").Scan(&foreign))
	if _, err := r.Open(t.Context(), job, foreign); codeOf(err) != "NOT_FOUND" {
		t.Fatal("a document of another application", err)
	}
	expect(t, d.b, "(SELECT array_agg((viewer,purpose,request_id,uid,attachment_id)::text)=ARRAY[('worker-1','KYC_SUBMIT','app1:1','u1',$1::text)::text] FROM kyc_attachment_views)", document)

	for _, at := range []kyc.Health{{Status: "UNKNOWN", Code: "TIMEOUT"}, {Status: "ONLINE"}, {Status: "DISCONNECTED", Code: "CREDENTIALS"}} {
		requireOK(t, r.store.MarkKyc(t.Context(), "sumsub", "sandbox", at))
		expect(t, d.b, "(SELECT count(*)=1 AND bool_and(status=$1 AND coalesce(error_code,'')=$2 AND channel='KYC') FROM channel_health)", at.Status, at.Code)
	}
	expect(t, d.b, "(SELECT last_success_at<checked_at FROM channel_health)")
}

// The way of one request through crashes and lost answers. Its number stays.
func TestWalletProviderSteps(t *testing.T) {
	d, c, r := openReviews(t, 2)
	ctx := t.Context()
	filed := kyc.Result{Answer: kyc.Filed, Reference: "V-app1"}
	r.take(t, "", "", 0)
	r.decide(t, kyc.Approve, "app1", 1, "")
	// Without a provider nothing is sent, refused or left out.
	r.stands(t, "app1", 1, "APPROVED_INTERNAL")
	if _, err := postgres.NewKycChannel(c.store, r.keys.sealer(t, 1), func(context.Context, inbox.Incident) {}, kyc.Channel{}); err == nil {
		t.Fatal("works without a provider")
	}
	if got, err := c.store.KycBacklog(ctx); err != nil || got.Unsent != 1 || got.Waiting != 0 || got.Oldest.IsZero() {
		t.Fatal(got, err)
	}

	// Two processes ask at once. One of them has it.
	elsewhere := openCustomers(t, d.b, walletKey(1)).reviews(t, d, r.keys)
	var jobs [2]kyc.Job
	var found [2]bool
	one, two := both(func() (err error) { jobs[0], found[0], err = r.Take(ctx, "worker-1", true); return err }, func() (err error) { jobs[1], found[1], err = elsewhere.Take(ctx, "worker-2", true); return err })
	if one != nil || two != nil || found[0] == found[1] {
		t.Fatal("want one worker", found, one, two)
	}
	job := jobs[0]
	if found[1] {
		job = jobs[1]
	}
	if job.Task != kyc.Send || job.Attempt != 1 || job.RequestID != "app1:1" || job.Reference != "" {
		t.Fatal(job)
	}
	r.stands(t, "app1", 1, "PENDING_KYC_VENDOR")
	r.take(t, "", "", 0)
	r.decide(t, kyc.Close, "app1", 1, "KYC_REQUEST_OPEN")

	// It dies before it can report, whatever it has sent. Nobody sends it again
	// before a search, and a search says nothing while it may still arrive. That
	// counts from when it lost the step, not from when it got it. A process for
	// another provider, another place or other applicants leaves it alone.
	r.later(t, "10 minutes")
	r.others(t)
	search := r.take(t, kyc.Find, "app1", 1)
	if _, err := r.Settle(ctx, job, filed); codeOf(err) != "CONFLICT" {
		t.Fatal("reported after its time", err)
	}
	r.decide(t, kyc.Close, "app1", 1, "KYC_REQUEST_OPEN")
	r.decide(t, kyc.Retry, "app1", 1, "CONFLICT")
	r.settle(t, search, kyc.Result{Answer: kyc.Absent}, "UNKNOWN UNCONFIRMED")
	if _, err := r.Settle(ctx, search, kyc.Result{Answer: kyc.Absent}); codeOf(err) != "CONFLICT" {
		t.Fatal("reported twice", err)
	}
	r.later(t, "186 seconds")
	if plan := r.settle(t, r.take(t, kyc.Find, "app1", 1), kyc.Result{Answer: kyc.Absent}, "FAILED NOT_FOUND"); !plan.Resend || plan.Wait != time.Minute {
		t.Fatal(plan)
	}
	r.take(t, "", "", 0)
	r.later(t, "61 seconds")

	// The next attempt gets a number and dies again. A search finds the applicant
	// without its documents, so the same one is completed.
	job = r.take(t, kyc.Send, "app1", 1)
	job, err := r.Renew(ctx, job, "V-app1")
	if err != nil || job.Reference != "V-app1" || job.Attempt != 2 {
		t.Fatal(job, err)
	}
	if _, err = r.Renew(ctx, job, "V-other"); codeOf(err) != "CONFLICT" {
		t.Fatal("two numbers for one request", err)
	}
	r.later(t, "61 seconds")
	search = r.take(t, kyc.Find, "app1", 1)
	if search.Reference != "V-app1" {
		t.Fatal("the number got lost", search)
	}
	r.settle(t, search, kyc.Result{Answer: kyc.Unclear, Code: "TIMEOUT"}, "UNKNOWN TIMEOUT")
	r.later(t, "186 seconds")
	if plan := r.settle(t, r.take(t, kyc.Find, "app1", 1), kyc.Result{Answer: kyc.Unfinished}, "FAILED NOT_SUBMITTED"); plan.Wait != 2*time.Minute {
		t.Fatal(plan)
	}
	r.later(t, "121 seconds")
	job = r.take(t, kyc.Send, "app1", 1)
	if job.Reference != "V-app1" || job.Attempt != 3 {
		t.Fatal(job)
	}
	r.settle(t, job, filed, "DONE")

	// It dies between the answers. The next one asks again, by the same number.
	r.take(t, "", "", 0)
	r.later(t, "31 seconds")
	r.take(t, kyc.Poll, "app1", 1)
	r.later(t, "61 seconds")
	poll := r.take(t, kyc.Poll, "app1", 1)
	r.learn(t, poll, port.Pending, "", "PENDING_KYC_VENDOR")
	r.take(t, "", "", 0)
	r.later(t, "31 seconds")
	stale := poll
	poll = r.take(t, kyc.Poll, "app1", 1)
	approved := port.Decision{VendorRef: "V-app1", ApplicationID: "app1", Version: 1, Level: sentAt, State: port.Approved, At: time.Now()}
	if _, err = r.Learn(ctx, stale, approved); codeOf(err) != "CONFLICT" {
		t.Fatal("answered to an older question", err)
	}
	for name, change := range map[string]func(*port.Decision){"application": func(d *port.Decision) { d.ApplicationID = "app2" }, "version": func(d *port.Decision) { d.Version = 2 }, "number": func(d *port.Decision) { d.VendorRef = "V-app2" }} {
		wrong := approved
		change(&wrong)
		if _, err = r.Learn(ctx, poll, wrong); codeOf(err) != "INVALID_REQUEST" {
			t.Error("the answer about another", name, err)
		}
	}
	r.stands(t, "app1", 1, "PENDING_KYC_VENDOR")
	r.learn(t, poll, port.Approved, "", "APPROVED_KYC_VENDOR")
	if _, err = r.Learn(ctx, poll, approved); codeOf(err) != "CONFLICT" {
		t.Fatal("decided twice", err)
	}
	// Nobody has a bank here, so it stays where it is, and no step is made.
	r.later(t, "2 days")
	r.take(t, "", "", 0)
	r.stands(t, "app1", 1, "APPROVED_KYC_VENDOR")
	expect(t, d.b, "(SELECT count(*)=1 AND bool_and((request_id,provider,environment,attempts,status,external_reference)=('app1:1','simkyc','sandbox',3,'DONE','V-app1') AND level=$1 AND due_at IS NULL) FROM wallet_provisioning_steps)", sentAt)
	expect(t, d.b, "(SELECT count(*)=4 AND count(*) FILTER (WHERE source='KYC_VENDOR')=1 FROM kyc_review_events WHERE application_id='app1')")
	// What was closed before it was sent never goes out.
	r.decide(t, kyc.Approve, "app2", 1, "")
	r.decide(t, kyc.Close, "app2", 1, "")
	r.later(t, "2 days")
	r.take(t, "", "", 0)
	if len(r.alarms) != 0 {
		t.Fatal("somebody was called", r.alarms)
	}
}

// Only an answer at the level that the request was sent for counts. Whatever is said at
// another one stops the application, and a person has to look.
func TestWalletProviderLevel(t *testing.T) {
	d, c, r := openReviews(t, 6)
	ctx := t.Context()
	stopped := func(app string, alarms int) {
		t.Helper()
		if len(r.alarms) != alarms || r.alarms[alarms-1].Kind != inbox.NeedsPerson || r.alarms[alarms-1].Subject != "kyc:simkyc:"+app+":1" {
			t.Fatal("nobody was called", app, r.alarms)
		}
		r.stands(t, app, 1, "PENDING_KYC_VENDOR")
		expect(t, d.b, "NOT EXISTS (SELECT FROM channel_facts WHERE subject=$1) AND NOT EXISTS (SELECT FROM kyc_review_events WHERE application_id=$2 AND source='KYC_VENDOR') AND (SELECT error_code='DIVERGENT' FROM wallet_provisioning_steps WHERE application_id=$2)",
			"kyc:simkyc:"+app+":1", app)
		r.later(t, "2 days")
		r.take(t, "", "", 0)
		r.decide(t, kyc.Retry, app, 1, "CONFLICT")
	}
	// Approved, and moved to another level after it was sent.
	r.filed(t, "app1", 1)
	job := r.take(t, kyc.Poll, "app1", 1)
	if job.Level != sentAt {
		t.Fatal(job)
	}
	moved := port.Decision{VendorRef: "V-app1", ApplicationID: "app1", Version: 1, Level: "level two", State: port.Approved, At: time.Now()}
	if status, err := r.Learn(ctx, job, moved); status != "" || err != nil {
		t.Fatal(status, err)
	}
	stopped("app1", 1)
	if r.alarms[0].Source.Reference != kyc.LevelChanged {
		t.Fatal(r.alarms)
	}
	expect(t, d.b, "(SELECT array_agg(result)=ARRAY['MISMATCH'] FROM channel_lookups WHERE reference='app1:1')")
	if got, err := c.store.KycBacklog(ctx); err != nil || got.Divergent != 1 || got.Reviewing != 0 {
		t.Fatal(got, err)
	}
	r.decide(t, kyc.Close, "app1", 1, "")

	// Found, or there already, at another level.
	r.decide(t, kyc.Approve, "app2", 1, "")
	if plan := r.settle(t, r.take(t, kyc.Send, "app2", 1), kyc.Result{Answer: kyc.Mismatched, Code: kyc.LevelChanged}, "FAILED DIVERGENT"); plan.Resend || plan.Wait != 0 {
		t.Fatal(plan)
	}
	stopped("app2", 2)
	r.decide(t, kyc.Approve, "app3", 1, "")
	r.settle(t, r.take(t, kyc.Send, "app3", 1), kyc.Result{Answer: kyc.Unclear, Code: "TIMEOUT"}, "UNKNOWN TIMEOUT")
	r.later(t, "10 minutes")
	r.settle(t, r.take(t, kyc.Find, "app3", 1), kyc.Result{Answer: kyc.Mismatched, Code: kyc.LevelChanged}, "FAILED DIVERGENT")
	stopped("app3", 3)

	// A message says so. It is no fact, but nothing may go on after it, not even with
	// an answer that looks right.
	r.filed(t, "app4", 1)
	job = r.take(t, kyc.Poll, "app4", 1)
	r.spoken = "level two"
	if got := r.hears(t, "E1", "app4", 1, port.Approved); got != (inbox.Result{Disposition: inbox.Unasked, Reference: "app4:1"}) || len(r.alarms) != 4 {
		t.Fatal(got, r.alarms)
	}
	r.spoken = ""
	r.learn(t, job, port.Approved, "", "PENDING_KYC_VENDOR")
	r.stands(t, "app4", 1, "PENDING_KYC_VENDOR")
	expect(t, d.b, "NOT EXISTS (SELECT FROM kyc_review_events WHERE application_id='app4' AND source='KYC_VENDOR')")

	// The settings get another level. What was sent before keeps its own, in every
	// further attempt, and what goes out now has the new one.
	r.decide(t, kyc.Approve, "app5", 1, "")
	r.settle(t, r.take(t, kyc.Send, "app5", 1), kyc.Result{Answer: kyc.Postponed, Code: "RATE_LIMITED"}, "FAILED RATE_LIMITED")
	var alarms []inbox.Incident
	next, err := postgres.NewKycChannel(c.store, r.keys.sealer(t, 1), func(_ context.Context, i inbox.Incident) { alarms = append(alarms, i) },
		kyc.Channel{Provider: simkyc.Provider, Environment: "sandbox", Level: "level two", Types: []string{kyc.Individual}, Lease: time.Minute})
	requireOK(t, err)
	r.KycChannel = next
	r.later(t, "61 seconds")
	job = r.take(t, kyc.Send, "app5", 1)
	if job.Level != sentAt || job.Attempt != 2 {
		t.Fatal("sent for something else", job)
	}
	r.settle(t, job, kyc.Result{Answer: kyc.Unclear, Code: "TIMEOUT"}, "UNKNOWN TIMEOUT")
	r.later(t, "10 minutes")
	if job = r.take(t, kyc.Find, "app5", 1); job.Level != sentAt {
		t.Fatal(job)
	}
	r.settle(t, job, kyc.Result{Answer: kyc.Filed, Reference: "V-app5"}, "DONE")
	r.later(t, "31 seconds")
	r.learn(t, r.take(t, kyc.Poll, "app5", 1), port.Approved, "", "APPROVED_KYC_VENDOR")
	r.decide(t, kyc.Approve, "app6", 1, "")
	if job = r.take(t, kyc.Send, "app6", 1); job.Level != "level two" {
		t.Fatal(job)
	}
	r.settle(t, job, kyc.Result{Answer: kyc.Filed, Reference: "V-app6"}, "DONE")
	r.later(t, "31 seconds")
	moved = port.Decision{VendorRef: "V-app6", ApplicationID: "app6", Version: 1, Level: sentAt, State: port.Approved, At: time.Now()}
	if status, err := r.Learn(ctx, r.take(t, kyc.Poll, "app6", 1), moved); status != "" || err != nil || len(alarms) != 1 {
		t.Fatal("the older level is not the one of this request", status, alarms, err)
	}
	r.stands(t, "app6", 1, "PENDING_KYC_VENDOR")
	expect(t, d.b, "(SELECT array_agg(level ORDER BY application_id)=ARRAY['level one','level one','level one','level one','level one','level two'] FROM wallet_provisioning_steps)")
}

// What the provider has numbered and does not show is not missing: it is never sent
// again, a person hears of it once, and the desk sees it as long as it lasts.
func TestWalletProviderHidden(t *testing.T) {
	d, c, r := openReviews(t, 3)
	ctx := t.Context()
	// The channel works, whatever becomes of single applications. The desk reads of
	// them next to it, and tells the two troubles apart.
	health := func(hidden, lost int64) {
		t.Helper()
		requireOK(t, c.store.MarkKyc(ctx, simkyc.Provider, "SIMULATED", kyc.Health{Status: "ONLINE"}))
		if got, err := db.New(d.b).OpsKycHealth(ctx, "issuer"); err != nil || got.Status != "ONLINE" || got.ErrorCode != "" || got.Hidden != hidden || got.Lost != lost {
			t.Fatal(hidden, lost, got, err)
		}
	}
	r.filed(t, "app1", 1)
	health(0, 0)
	for i := range 3 {
		requireOK(t, r.Stall(ctx, r.take(t, kyc.Poll, "app1", 1), kyc.Hidden))
		r.stands(t, "app1", 1, "PENDING_KYC_VENDOR")
		health(1, 0)
		if got, err := c.store.KycBacklog(ctx); err != nil || got.Doubtful != 1 || got.Reviewing != 0 || got.Lost != 0 || len(r.alarms) != 1 || r.alarms[0].Source.Reference != kyc.Hidden {
			t.Fatal(i, got, r.alarms, err)
		}
		r.take(t, "", "", 0)
		r.later(t, "6 minutes")
	}
	requireOK(t, c.store.MarkKyc(ctx, "other", "SIMULATED", kyc.Health{Status: "ONLINE"}))
	if got, err := db.New(d.b).OpsKycHealth(ctx, "issuer"); err != nil || got.Status != "ONLINE" || got.Hidden != 0 {
		t.Fatal("what another provider does not show", got, err)
	}
	// Somebody has given the account the right to see it.
	r.learn(t, r.take(t, kyc.Poll, "app1", 1), port.Pending, "", "PENDING_KYC_VENDOR")
	health(0, 0)
	if got, err := c.store.KycBacklog(ctx); err != nil || got.Doubtful != 0 || got.Reviewing != 1 {
		t.Fatal(got, err)
	}
	// A verdict that nobody can read says nothing about the account.
	r.later(t, "6 minutes")
	requireOK(t, r.Stall(ctx, r.take(t, kyc.Poll, "app1", 1), "VERDICT_UNCLEAR"))
	health(0, 0)
	if got, err := c.store.KycBacklog(ctx); err != nil || got.Doubtful != 1 || len(r.alarms) != 2 {
		t.Fatal(got, r.alarms, err)
	}
	r.later(t, "6 minutes")
	r.learn(t, r.take(t, kyc.Poll, "app1", 1), port.Approved, "", "APPROVED_KYC_VENDOR")
	// A message asks again, and by now it is out of sight. That changes nothing.
	r.asks(t, "E1", "app1", 1, port.Approved)
	r.gap(t)
	requireOK(t, r.Stall(ctx, r.take(t, kyc.Poll, "app1", 1), kyc.Hidden))
	r.stands(t, "app1", 1, "APPROVED_KYC_VENDOR")
	expect(t, d.b, "(SELECT array_agg(result ORDER BY lookup_id)=ARRAY['FINAL','NOT_FOUND'] FROM channel_lookups) AND (SELECT error_code='' FROM wallet_provisioning_steps WHERE application_id='app1')")
	health(0, 0)

	// It has a number, and the answer to the last request got lost.
	r.alarms = nil
	r.decide(t, kyc.Approve, "app2", 1, "")
	job, err := r.Renew(ctx, r.take(t, kyc.Send, "app2", 1), "V-app2")
	requireOK(t, err)
	r.settle(t, job, kyc.Result{Answer: kyc.Unclear, Code: "TIMEOUT"}, "UNKNOWN TIMEOUT")
	for range 4 {
		r.later(t, "2 hours")
		r.settle(t, r.take(t, kyc.Find, "app2", 1), kyc.Result{Answer: kyc.Unclear, Code: kyc.Hidden}, "UNKNOWN APPLICANT_HIDDEN")
		health(1, 0)
	}
	if got, err := c.store.KycBacklog(ctx); err != nil || got.Doubtful != 1 || got.Waiting != 1 || len(r.alarms) != 1 {
		t.Fatal(got, r.alarms, err)
	}
	expect(t, d.b, "(SELECT attempts=1 FROM wallet_provisioning_steps WHERE application_id='app2')")
	r.later(t, "2 hours")
	r.settle(t, r.take(t, kyc.Find, "app2", 1), kyc.Result{Answer: kyc.Filed}, "DONE")
	health(0, 0)

	// Asked for by its number, and gone for good. That also shows until somebody has
	// closed the application.
	r.later(t, "31 seconds")
	requireOK(t, r.Stall(ctx, r.take(t, kyc.Poll, "app2", 1), kyc.Lost))
	health(0, 1)
	if len(r.alarms) != 2 {
		t.Fatal(r.alarms)
	}
	r.later(t, "2 days")
	r.decide(t, kyc.Close, "app2", 1, "")
	health(0, 0)

	// While our own store is away an application waits, and loses none of its attempts.
	// Nothing is handed out to go then, and everything else is.
	r.decide(t, kyc.Approve, "app3", 1, "")
	idle := func(when string) {
		t.Helper()
		if job, found, err := r.Take(ctx, "worker-1", false); found || err != nil {
			t.Fatal(when, job, err)
		}
	}
	idle("approved")
	for try := range 9 {
		plan := r.settle(t, r.take(t, kyc.Send, "app3", 1), kyc.Result{Answer: kyc.Halted, Code: "DOCUMENT_STORE_DENIED"}, "FAILED DOCUMENT_STORE_DENIED")
		if !plan.Resend || plan.Wait != time.Minute {
			t.Fatal("given up", try, plan)
		}
		d.past(t, "UPDATE wallet_provisioning_steps SET due_at=due_at-interval '61 seconds' WHERE application_id='app3'")
	}
	expect(t, d.b, "(SELECT (attempts,forgiven,status)=(9,9,'PENDING') FROM wallet_provisioning_steps WHERE application_id='app3')")
	if len(r.alarms) != 2 {
		t.Fatal("called for a store that comes back", r.alarms)
	}
	idle("tried before")
	r.settle(t, r.take(t, kyc.Send, "app3", 1), kyc.Result{Answer: kyc.Unclear, Code: "TIMEOUT"}, "UNKNOWN TIMEOUT")
	r.later(t, "2 hours")
	job, found, err := r.Take(ctx, "worker-1", false)
	if err != nil || !found || job.Task != kyc.Find || job.ID != "app3" {
		t.Fatal("the search waits for the store", job, err)
	}
	r.settle(t, job, kyc.Result{Answer: kyc.Filed, Reference: "V-app3"}, "DONE")
	r.later(t, "31 seconds")
	if job, found, err = r.Take(ctx, "worker-1", false); err != nil || !found || job.Task != kyc.Poll || job.ID != "app3" {
		t.Fatal("the question waits for the store", job, err)
	}
}

// What the provider speaks of is looked up although nothing may go, even if it waits
// to go out again.
func TestWalletProviderHeardAlone(t *testing.T) {
	_, _, r := openReviews(t, 1)
	r.decide(t, kyc.Approve, "app1", 1, "")
	r.settle(t, r.take(t, kyc.Send, "app1", 1), kyc.Result{Answer: kyc.Postponed, Code: "RATE_LIMITED"}, "FAILED RATE_LIMITED")
	r.asks(t, "E1", "app1", 1, port.Approved)
	r.later(t, "1 hour")
	if job, found, err := r.Take(t.Context(), "worker-1", false); err != nil || !found || job.Task != kyc.Find || job.ID != "app1" {
		t.Fatal(job, found, err)
	}
}

// What needs a person stops there, and goes on or ends as he decides.
func TestWalletProviderLimits(t *testing.T) {
	d, c, r := openReviews(t, 3)
	r.decide(t, kyc.Approve, "app1", 1, "")
	for try := 1; ; try++ {
		plan := r.settle(t, r.take(t, kyc.Send, "app1", 1), kyc.Result{Answer: kyc.Postponed, Code: "RATE_LIMITED"}, "FAILED RATE_LIMITED")
		if plan.Resend != (try < 5) {
			t.Fatal("tried so often", try, plan)
		}
		if !plan.Resend {
			break
		}
		r.later(t, "2 hours")
	}
	r.later(t, "2 days")
	r.take(t, "", "", 0)
	if got, err := c.store.KycBacklog(t.Context()); err != nil || got.Failed != 1 || got.Lost != 0 || len(r.alarms) != 1 || r.alarms[0].Subject != "kyc:simkyc:app1:1" {
		t.Fatal("nobody was called", got, r.alarms, err)
	}
	if got := r.decide(t, kyc.Retry, "app1", 1, ""); got.Status != "PENDING_KYC_VENDOR" {
		t.Fatal(got)
	}
	job := r.take(t, kyc.Send, "app1", 1)
	if job.Attempt != 6 {
		t.Fatal(job)
	}
	// The person has forgiven the earlier attempts.
	if plan := r.settle(t, job, kyc.Result{Answer: kyc.Postponed, Code: "RATE_LIMITED"}, "FAILED RATE_LIMITED"); !plan.Resend || plan.Wait != time.Minute {
		t.Fatal(plan)
	}
	r.later(t, "61 seconds")
	if plan := r.settle(t, r.take(t, kyc.Send, "app1", 1), kyc.Result{Answer: kyc.Refused, Code: "REJECTED_REQUEST"}, "FAILED REJECTED_REQUEST"); plan.Resend {
		t.Fatal("a refusal goes again by itself")
	}
	r.decide(t, kyc.Close, "app1", 1, "")
	r.decide(t, kyc.Retry, "app1", 1, "CONFLICT")

	// The provider has numbered it and does not know it any more. A second one
	// under the same number could be another person's.
	r.decide(t, kyc.Approve, "app2", 1, "")
	job, err := r.Renew(t.Context(), r.take(t, kyc.Send, "app2", 1), "V-app2")
	requireOK(t, err)
	r.settle(t, job, kyc.Result{Answer: kyc.Unclear, Code: "TIMEOUT"}, "UNKNOWN TIMEOUT")
	r.later(t, "10 minutes")
	if plan := r.settle(t, r.take(t, kyc.Find, "app2", 1), kyc.Result{Answer: kyc.Absent}, "FAILED REFERENCE_LOST"); plan.Resend {
		t.Fatal(plan)
	}
	if got, err := c.store.KycBacklog(t.Context()); err != nil || got.Failed != 0 || got.Lost != 1 || r.alarms[len(r.alarms)-1].Source.Reference != "REFERENCE_LOST" {
		t.Fatal("counted as an ordinary failure", got, err)
	}
	r.decide(t, kyc.Retry, "app2", 1, "REFERENCE_LOST")
	r.later(t, "2 days")
	r.take(t, "", "", 0)
	r.decide(t, kyc.Close, "app2", 1, "")
	if got, err := c.store.KycBacklog(t.Context()); err != nil || got != (kyc.Backlog{}) {
		t.Fatal("still waits for somebody", got, err)
	}

	// Closing and sending at the same moment.
	r.decide(t, kyc.Approve, "app3", 1, "")
	other := openCustomers(t, d.b, walletKey(1))
	order := r.order(t, kyc.Close, "app3", 1)
	var found bool
	one, two := both(func() (err error) { _, found, err = r.Take(t.Context(), "worker-1", true); return err }, func() error { _, err := other.store.ReviewApplication(t.Context(), order); return err })
	if one != nil || found == (two == nil) || two != nil && codeOf(two) != "KYC_STALE" {
		t.Fatal("sent and closed", found, one, two)
	}
	expect(t, d.b, "(SELECT (a.status='CLOSED' AND s.status='PENDING') OR (a.status='PENDING_KYC_VENDOR' AND s.status='SENDING') FROM kyc_applications a JOIN wallet_provisioning_steps s USING(entity_id,application_id,version) WHERE a.application_id='app3')")
}

// A message moves nothing, and nothing that it says is kept as a fact. Whatever
// it says, our own question is asked at once, and its answer counts.
func TestWalletProviderMessages(t *testing.T) {
	d, c, r := openReviews(t, 4)
	nothing := func(app string) {
		t.Helper()
		r.stands(t, app, 1, "PENDING_KYC_VENDOR")
		expect(t, d.b, "NOT EXISTS (SELECT FROM channel_facts WHERE subject=$1) AND NOT EXISTS (SELECT FROM kyc_review_events WHERE application_id=$2 AND source='KYC_VENDOR')", "kyc:simkyc:"+app+":1", app)
	}
	send := func(app string, answer kyc.Result, want string) {
		t.Helper()
		r.decide(t, kyc.Approve, app, 1, "")
		r.settle(t, r.take(t, kyc.Send, app, 1), answer, want)
		r.take(t, "", "", 0)
	}
	// The same as the answer, first.
	send("app1", kyc.Result{Answer: kyc.Filed, Reference: "V-app1"}, "DONE")
	r.asks(t, "E1", "app1", 1, port.Approved)
	nothing("app1")
	job := r.take(t, kyc.Poll, "app1", 1)
	// The provider may be behind its own message.
	r.learn(t, job, port.Pending, "", "PENDING_KYC_VENDOR")
	r.take(t, "", "", 0)
	r.later(t, "31 seconds")
	job = r.take(t, kyc.Poll, "app1", 1)
	// The same message again while the question is out. It is asked once more, though
	// the message says nothing new.
	r.asks(t, "E2", "app1", 1, port.Approved)
	r.learn(t, job, port.Pending, "", "PENDING_KYC_VENDOR")
	r.gap(t)
	// Still nothing, and no message. The question stays open all the same.
	r.learn(t, r.take(t, kyc.Poll, "app1", 1), port.Pending, "", "PENDING_KYC_VENDOR")
	r.take(t, "", "", 0)
	r.later(t, "31 seconds")
	r.learn(t, r.take(t, kyc.Poll, "app1", 1), port.Approved, "", "APPROVED_KYC_VENDOR")
	expect(t, d.b, "(SELECT count(*)=1 FROM kyc_review_events WHERE source='KYC_VENDOR') AND (SELECT (stage,outcome,source_channel)=('FINAL','APPROVED','QUERY') FROM channel_facts WHERE subject='kyc:simkyc:app1:1')")
	r.take(t, "", "", 0)

	// Somebody has forged a decision. The provider says something else.
	send("app2", kyc.Result{Answer: kyc.Filed, Reference: "V-app2"}, "DONE")
	r.asks(t, "E3", "app2", 1, port.Rejected)
	nothing("app2")
	r.learn(t, r.take(t, kyc.Poll, "app2", 1), port.Approved, "", "APPROVED_KYC_VENDOR")

	// Nor does a message without a decision and with another number get in the way.
	send("app3", kyc.Result{Answer: kyc.Filed, Reference: "V-app3"}, "DONE")
	r.asks(t, "E4", "app3", 1, port.Pending)
	nothing("app3")
	r.learn(t, r.take(t, kyc.Poll, "app3", 1), port.Approved, "", "APPROVED_KYC_VENDOR")

	// Two messages contradict each other while the request is looked up. That makes
	// the search come at once, and then the question.
	send("app4", kyc.Result{Answer: kyc.Unclear, Code: "TIMEOUT"}, "UNKNOWN TIMEOUT")
	r.asks(t, "E5", "app4", 1, port.Approved)
	r.asks(t, "E6", "app4", 1, port.Rejected)
	search := r.take(t, kyc.Find, "app4", 1)
	r.take(t, "", "", 0) // The question waits for the number of the provider.
	r.settle(t, search, kyc.Result{Answer: kyc.Filed, Reference: "V-app4"}, "DONE")
	nothing("app4")
	r.learn(t, r.take(t, kyc.Poll, "app4", 1), port.Rejected, "", "REJECTED_KYC_VENDOR")
	if got, err := c.store.KycBacklog(t.Context()); err != nil || got.Divergent != 0 || len(r.alarms) != 0 {
		t.Fatal("somebody was called", got, r.alarms, err)
	}
	expect(t, d.b, "(SELECT count(*)=4 AND bool_and(result='FINAL' AND triggers=claimed_triggers) FROM channel_lookups)")

	// Nobody asks about numbers that were never sent, or people would be kept busy.
	for _, unknown := range []string{"app9", "app1"} {
		if got := r.hears(t, "E-"+unknown, unknown, 2, port.Approved); got != (inbox.Result{Disposition: inbox.UnknownReference}) {
			t.Fatal(got)
		}
	}
	// Nor does a message from the other place concern what was sent to this one.
	production, err := postgres.NewKycChannel(c.store, r.keys.sealer(t, 1), func(context.Context, inbox.Incident) {}, kyc.Channel{Provider: simkyc.Provider, Environment: "production", Level: sentAt, Types: []string{kyc.Individual}, Lease: time.Minute})
	requireOK(t, err)
	store, err := postgres.NewInbox(postgres.New(inboxPool(t, d.cfg.RuntimeParams["search_path"])), "issuer", r.keys.vault(t, 1), quick)
	requireOK(t, err)
	here := r.inbox
	r.inbox, err = inbox.New(store, production.Merger(), production.Listener())
	requireOK(t, err)
	if got := r.hears(t, "E7", "app1", 1, port.Approved); got != (inbox.Result{Disposition: inbox.UnknownReference}) {
		t.Fatal(got)
	}
	r.inbox = here
	expect(t, d.b, "(SELECT count(*)=4 FROM channel_lookups) AND (SELECT count(*)=9 FROM channel_webhook_events)")
	if len(r.alarms) != 2 || r.alarms[0].Kind != inbox.Unheard || r.alarms[0].Subject != "kyc:simkyc:app9:2" {
		t.Fatal("nobody heard of it", r.alarms)
	}
}

// Two answers of the provider contradict each other. A person has to look, and
// closing does not wipe that out.
func TestWalletProviderContradiction(t *testing.T) {
	d, c, r := openReviews(t, 4)
	r.filed(t, "app1", 1)
	r.learn(t, r.take(t, kyc.Poll, "app1", 1), port.Approved, "", "APPROVED_KYC_VENDOR")
	r.later(t, "2 days")
	r.take(t, "", "", 0)
	// The same answer to another message changes nothing.
	r.asks(t, "E1", "app1", 1, port.Rejected)
	r.learn(t, r.take(t, kyc.Poll, "app1", 1), port.Approved, "", "APPROVED_KYC_VENDOR")
	r.asks(t, "E2", "app1", 1, port.Rejected)
	r.gap(t)
	r.learn(t, r.take(t, kyc.Poll, "app1", 1), port.Rejected, "", "APPROVED_KYC_VENDOR")
	if got, err := c.store.KycBacklog(t.Context()); err != nil || got.Divergent != 1 || got.Failed != 0 || len(r.alarms) != 1 || r.alarms[0].Subject != "kyc:simkyc:app1:1" || r.alarms[0].Kind != inbox.NeedsPerson {
		t.Fatal("nobody was called", got, r.alarms, err)
	}
	expect(t, d.b, "(SELECT array_agg(result ORDER BY lookup_id)=ARRAY['FINAL','FINAL','DIVERGENT'] FROM channel_lookups) AND (SELECT outcome='APPROVED' FROM channel_facts)")
	r.decide(t, kyc.Close, "app1", 1, "")
	if got, err := c.store.KycBacklog(t.Context()); err != nil || got != (kyc.Backlog{}) {
		t.Fatal("still waits for somebody", got, err)
	}
	expect(t, d.b, "(SELECT error_code='DIVERGENT' FROM wallet_provisioning_steps WHERE application_id='app1') AND (SELECT count(*)=1 FROM kyc_review_events WHERE application_id='app1' AND source='KYC_VENDOR')")

	// Before the decision the mark holds the application, whatever comes in.
	r.filed(t, "app2", 1)
	d.run(t, "UPDATE wallet_provisioning_steps SET error_code='DIVERGENT' WHERE application_id='app2'")
	r.learn(t, r.take(t, kyc.Poll, "app2", 1), port.Approved, "", "PENDING_KYC_VENDOR")
	r.later(t, "2 days")
	r.take(t, "", "", 0)
	r.decide(t, kyc.Retry, "app2", 1, "CONFLICT")
	r.decide(t, kyc.Close, "app2", 1, "")
	if got, err := c.store.KycBacklog(t.Context()); err != nil || got != (kyc.Backlog{}) {
		t.Fatal("still waits for somebody", got, err)
	}
	expect(t, d.b, "(SELECT error_code='DIVERGENT' FROM wallet_provisioning_steps WHERE application_id='app2') AND NOT EXISTS (SELECT FROM kyc_review_events WHERE application_id='app2' AND source='KYC_VENDOR')")

	// Nor is it lost if the request has failed, or waits to go out again.
	store, err := postgres.NewInbox(postgres.New(inboxPool(t, d.cfg.RuntimeParams["search_path"])), "issuer", r.keys.vault(t, 1), quick)
	requireOK(t, err)
	for app, answer := range map[string]kyc.Result{"app3": {Answer: kyc.Refused, Code: "REJECTED_REQUEST"}, "app4": {Answer: kyc.Postponed, Code: "RATE_LIMITED"}} {
		r.alarms = nil
		r.decide(t, kyc.Approve, app, 1, "")
		r.settle(t, r.take(t, kyc.Send, app, 1), answer, "FAILED "+answer.Code)
		r.alarms = nil
		for _, state := range []port.State{port.Approved, port.Rejected} {
			requireOK(t, store.Within(t.Context(), func(ctx context.Context, x *postgres.InboxTx) error {
				_, err := r.Merger().Apply(ctx, x, inbox.Source{Channel: inbox.Query}, inbox.Decision(simkyc.Provider, port.Decision{VendorRef: "V-" + app, ApplicationID: app, Version: 1, State: state, At: time.Now()}))
				return err
			}))
		}
		if got, err := c.store.KycBacklog(t.Context()); err != nil || got.Divergent != 1 || got.Failed != 0 || got.Waiting != 0 || len(r.alarms) != 1 {
			t.Fatal("nobody was called", app, got, r.alarms, err)
		}
		r.later(t, "2 days")
		r.take(t, "", "", 0)
		r.decide(t, kyc.Retry, app, 1, "CONFLICT")
		r.decide(t, kyc.Close, app, 1, "")
		expect(t, d.b, "(SELECT error_code='DIVERGENT' FROM wallet_provisioning_steps WHERE application_id=$1)", app)
	}
}

// A question belongs to one process at a time. Whoever answers after his time
// leaves nothing behind, not even the fact.
func TestWalletProviderQuestions(t *testing.T) {
	d, c, r := openReviews(t, 3)
	ctx := t.Context()
	elsewhere := openCustomers(t, d.b, walletKey(1)).reviews(t, d, r.keys)
	decision := func(job kyc.Job, state port.State) port.Decision {
		return port.Decision{VendorRef: job.Reference, ApplicationID: job.ID, Version: int(job.Version), Level: job.Level, State: state, At: time.Now()}
	}
	r.filed(t, "app1", 1)
	r.others(t)
	var jobs [2]kyc.Job
	var found [2]bool
	one, two := both(func() (err error) { jobs[0], found[0], err = r.Take(ctx, "worker-1", true); return err }, func() (err error) { jobs[1], found[1], err = elsewhere.Take(ctx, "worker-2", true); return err })
	if one != nil || two != nil || found[0] == found[1] {
		t.Fatal("want one worker", found, one, two)
	}
	late := jobs[0]
	if found[1] {
		late = jobs[1]
	}
	if _, found, err := elsewhere.Take(ctx, "worker-3", true); found || err != nil {
		t.Fatal("asked by two", err)
	}
	r.later(t, "61 seconds")
	job, ok, err := elsewhere.Take(ctx, "worker-3", true)
	if err != nil || !ok || job.Task != kyc.Poll || job.Lookup != late.Lookup || job.Attempt != late.Attempt+1 {
		t.Fatal("nobody took over", job, err)
	}
	impostor := job
	impostor.Owner = "worker-1"
	for _, old := range []kyc.Job{late, impostor} {
		if _, err := r.Learn(ctx, old, decision(old, port.Approved)); codeOf(err) != "CONFLICT" {
			t.Fatal("answered for somebody else", err)
		}
	}
	r.stands(t, "app1", 1, "PENDING_KYC_VENDOR")
	expect(t, d.b, "NOT EXISTS (SELECT FROM channel_facts) AND NOT EXISTS (SELECT FROM kyc_review_events WHERE source='KYC_VENDOR') AND (SELECT claimed_by='worker-3' AND ended_at IS NULL FROM channel_lookups)")
	// Both at the same moment. One answer counts, and it is the one of the owner.
	var refused, taken error
	_, _ = both(func() error { _, refused = r.Learn(ctx, late, decision(late, port.Approved)); return nil }, func() error { _, taken = elsewhere.Learn(ctx, job, decision(job, port.Rejected)); return nil })
	if codeOf(refused) != "CONFLICT" || taken != nil {
		t.Fatal(refused, taken)
	}
	r.stands(t, "app1", 1, "REJECTED_KYC_VENDOR")
	expect(t, d.b, "(SELECT (outcome,source_channel)=('REJECTED','QUERY') FROM channel_facts) AND (SELECT count(*)=1 FROM kyc_review_events WHERE source='KYC_VENDOR')")

	// The staff close it while somebody asks. A message after that is asked about,
	// and moves nothing.
	r.filed(t, "app2", 1)
	job = r.take(t, kyc.Poll, "app2", 1)
	r.decide(t, kyc.Close, "app2", 1, "")
	if _, err := r.Learn(ctx, job, decision(job, port.Approved)); codeOf(err) != "CONFLICT" {
		t.Fatal("answered after the end", err)
	}
	r.asks(t, "E1", "app2", 1, port.Approved)
	r.gap(t) // Counted from the question that was closed.
	r.learn(t, r.take(t, kyc.Poll, "app2", 1), port.Pending, "", "CLOSED")
	r.take(t, "", "", 0)
	expect(t, d.b, "(SELECT array_agg(result ORDER BY lookup_id)=ARRAY['CLOSED','CLOSED'] FROM channel_lookups WHERE reference='app2:1')")

	// What has a record of ours comes before what only a message speaks of.
	r.asks(t, "E2", "app1", 1, port.Approved)
	d.past(t, "UPDATE channel_lookups SET recorded=false,due_at=due_at-interval '1 day' WHERE ended_at IS NULL")
	r.filed(t, "app3", 1)
	job = r.take(t, kyc.Poll, "app3", 1)
	r.learn(t, r.take(t, kyc.Poll, "app1", 1), port.Rejected, "", "REJECTED_KYC_VENDOR")
	// Even after the final answer, a message in the meantime is asked about.
	r.asks(t, "E3", "app3", 1, port.Rejected)
	r.learn(t, job, port.Approved, "", "APPROVED_KYC_VENDOR")
	r.gap(t)
	r.learn(t, r.take(t, kyc.Poll, "app3", 1), port.Approved, "", "APPROVED_KYC_VENDOR")
	r.take(t, "", "", 0)
	if got, err := c.store.KycBacklog(ctx); err != nil || got.Divergent != 0 {
		t.Fatal(got, err)
	}
}

// A message arrives during every search. The search is still his who has it, its
// result counts, and only a result that says nothing is followed by another search.
func TestWalletProviderHeardSearches(t *testing.T) {
	d, _, r := openReviews(t, 3)
	unknown := func(app string) {
		t.Helper()
		r.decide(t, kyc.Approve, app, 1, "")
		r.settle(t, r.take(t, kyc.Send, app, 1), kyc.Result{Answer: kyc.Unclear, Code: "TIMEOUT"}, "UNKNOWN TIMEOUT")
		r.later(t, "10 minutes")
	}
	unknown("app1")
	job := r.take(t, kyc.Find, "app1", 1)
	r.asks(t, "E1", "app1", 1, port.Approved)
	r.take(t, "", "", 0) // Nobody else gets it because of that.
	expect(t, d.b, "(SELECT due_at=lease_until AND heard_at IS NOT NULL AND searches=1 FROM wallet_provisioning_steps WHERE application_id='app1')")
	r.settle(t, job, kyc.Result{Answer: kyc.Filed, Reference: "V-app1"}, "DONE")
	r.learn(t, r.take(t, kyc.Poll, "app1", 1), port.Approved, "", "APPROVED_KYC_VENDOR")

	// The provider does not find what it speaks of. Then it is no proof that nothing
	// has arrived, and it does not go out again.
	unknown("app2")
	for round := 1; round <= 5; round++ {
		job = r.take(t, kyc.Find, "app2", 1)
		if job.Attempt != int32(round) {
			t.Fatal("not the number of the search", job)
		}
		r.asks(t, fmt.Sprint("F", round), "app2", 1, port.Approved)
		stale := job
		stale.Attempt--
		impostor := job
		impostor.Owner = "worker-2"
		for _, old := range []kyc.Job{stale, impostor} {
			if _, err := r.Settle(t.Context(), old, kyc.Result{Answer: kyc.Absent}); codeOf(err) != "CONFLICT" {
				t.Fatal("reported for somebody else", err)
			}
		}
		if plan := r.settle(t, job, kyc.Result{Answer: kyc.Absent}, "UNKNOWN UNCONFIRMED"); plan.Resend || plan.Wait > inbox.Gap || plan.Wait < inbox.Gap/2 {
			t.Fatal(plan)
		}
		r.gap(t)
	}
	r.settle(t, r.take(t, kyc.Find, "app2", 1), kyc.Result{Answer: kyc.Filed, Reference: "V-app2"}, "DONE")
	r.learn(t, r.take(t, kyc.Poll, "app2", 1), port.Approved, "", "APPROVED_KYC_VENDOR")

	// The one who had it has died. Whoever takes over has another number.
	unknown("app3")
	job = r.take(t, kyc.Find, "app3", 1)
	r.asks(t, "G1", "app3", 1, port.Approved)
	r.later(t, "61 seconds")
	next := r.take(t, kyc.Find, "app3", 1)
	if _, err := r.Settle(t.Context(), job, kyc.Result{Answer: kyc.Absent}); codeOf(err) != "CONFLICT" || next.Attempt != job.Attempt+1 {
		t.Fatal("reported after its time", next, err)
	}
	// It has asked after the message, so nothing has to be repeated.
	r.settle(t, next, kyc.Result{Answer: kyc.Absent}, "FAILED NOT_FOUND")

	// During a send the message waits for its end, and then the search is at once.
	r.later(t, "61 seconds")
	job = r.take(t, kyc.Send, "app3", 1)
	r.asks(t, "G2", "app3", 1, port.Approved)
	r.take(t, "", "", 0)
	r.settle(t, job, kyc.Result{Answer: kyc.Unclear, Code: "TIMEOUT"}, "UNKNOWN TIMEOUT")
	r.later(t, "1 second")
	r.settle(t, r.take(t, kyc.Find, "app3", 1), kyc.Result{Answer: kyc.Filed, Reference: "V-app3"}, "DONE")
	if len(r.alarms) != 0 {
		t.Fatal("somebody was called", r.alarms)
	}
}

// What waits to go out again, and that the provider speaks of in the meantime, is
// looked up first. Only a search without another message lets it go.
func TestWalletProviderHeardResend(t *testing.T) {
	d, c, r := openReviews(t, 3)
	sent := func(app string, want int) {
		t.Helper()
		expect(t, d.b, "(SELECT attempts=$2 FROM wallet_provisioning_steps WHERE application_id=$1)", app, want)
	}
	missing := func(app string) {
		t.Helper()
		r.later(t, "10 minutes")
		if plan := r.settle(t, r.take(t, kyc.Find, app, 1), kyc.Result{Answer: kyc.Absent}, "FAILED NOT_FOUND"); !plan.Resend {
			t.Fatal(plan)
		}
	}
	r.decide(t, kyc.Approve, "app1", 1, "")
	r.settle(t, r.take(t, kyc.Send, "app1", 1), kyc.Result{Answer: kyc.Unclear, Code: "TIMEOUT"}, "UNKNOWN TIMEOUT")
	missing("app1")
	r.asks(t, "E1", "app1", 1, port.Approved)
	r.take(t, "", "", 0) // It keeps the time that it has.
	r.later(t, "61 seconds")
	r.settle(t, r.take(t, kyc.Find, "app1", 1), kyc.Result{Answer: kyc.Filed, Reference: "V-app1"}, "DONE")
	r.learn(t, r.take(t, kyc.Poll, "app1", 1), port.Approved, "", "APPROVED_KYC_VENDOR")
	sent("app1", 1)

	// The message comes while it is being sent, and the provider has no room.
	r.decide(t, kyc.Approve, "app2", 1, "")
	job := r.take(t, kyc.Send, "app2", 1)
	r.asks(t, "F0", "app2", 1, port.Pending)
	if plan := r.settle(t, job, kyc.Result{Answer: kyc.Postponed, Code: "RATE_LIMITED"}, "FAILED RATE_LIMITED"); !plan.Resend {
		t.Fatal(plan)
	}
	for round := 1; round <= 7; round++ { // More often than it would be sent.
		missing("app2")
		r.asks(t, fmt.Sprint("F", round), "app2", 1, port.Pending)
	}
	sent("app2", 1)
	missing("app2")
	r.later(t, "61 seconds")
	if job = r.take(t, kyc.Send, "app2", 1); job.Attempt != 2 {
		t.Fatal(job)
	}
	r.settle(t, job, kyc.Result{Answer: kyc.Filed, Reference: "V-app2"}, "DONE")
	r.learn(t, r.take(t, kyc.Poll, "app2", 1), port.Approved, "", "APPROVED_KYC_VENDOR")

	// The provider speaks of it for ever and never finds it. It still does not go out
	// again, but somebody hears of that, now and then and in the numbers.
	endless := func(want int64, alarms int) {
		t.Helper()
		if got, err := c.store.KycBacklog(t.Context()); err != nil || got.Endless != want || len(r.alarms) != alarms {
			t.Fatal(got, r.alarms, err)
		}
	}
	r.decide(t, kyc.Approve, "app3", 1, "")
	r.settle(t, r.take(t, kyc.Send, "app3", 1), kyc.Result{Answer: kyc.Unclear, Code: "TIMEOUT"}, "UNKNOWN TIMEOUT")
	r.later(t, "10 minutes")
	d.past(t, "UPDATE wallet_provisioning_steps SET searches=49,searched_at=now()-interval '1 hour' WHERE application_id='app3'")
	for search := int32(kyc.MostSearches); search <= 2*kyc.MostSearches+1; search++ {
		job = r.take(t, kyc.Find, "app3", 1)
		r.asks(t, fmt.Sprint("G", search), "app3", 1, port.Approved)
		if plan := r.settle(t, job, kyc.Result{Answer: kyc.Absent}, "UNKNOWN UNCONFIRMED"); job.Attempt != search || plan.Resend {
			t.Fatal(job, plan)
		}
		switch {
		case search == kyc.MostSearches:
			endless(0, 0)
		case search <= 2*kyc.MostSearches:
			endless(1, 1)
		default:
			endless(1, 2)
		}
		r.gap(t)
	}
	if a := r.alarms[0]; a.Kind != inbox.NeedsPerson || a.Subject != "kyc:simkyc:app3:1" || a.Source.Reference != "ENDLESS_SEARCH" {
		t.Fatal(a)
	}
	// It is not there after all, and waits to go out. The next message starts the same
	// search again, and counts at once.
	missing("app3")
	endless(0, 2)
	r.asks(t, "H1", "app3", 1, port.Approved)
	endless(1, 2)
	r.later(t, "61 seconds")
	sent("app3", 1)
	r.settle(t, r.take(t, kyc.Find, "app3", 1), kyc.Result{Answer: kyc.Filed, Reference: "V-app3"}, "DONE")
	endless(0, 2)
}

// However many messages come, the provider is asked about one thing six times a
// minute at most, also about what has ended, and the first time at once.
func TestWalletProviderStorm(t *testing.T) {
	d, _, r := openReviews(t, 4)
	n := 0
	storm := func(app string, minutes int, answer func(kyc.Job)) (asked int) {
		t.Helper()
		for second := range minutes * 60 {
			n++
			r.asks(t, fmt.Sprint("E", n), app, 1, port.Approved)
			job, found, err := r.Take(t.Context(), "worker-1", true)
			requireOK(t, err)
			if found {
				asked++
				answer(job)
			} else if second == 0 {
				t.Fatal("the first message has to wait")
			}
			r.later(t, "1 second")
		}
		return asked
	}
	r.decide(t, kyc.Approve, "app1", 1, "")
	r.settle(t, r.take(t, kyc.Send, "app1", 1), kyc.Result{Answer: kyc.Unclear, Code: "TIMEOUT"}, "UNKNOWN TIMEOUT")
	if got := storm("app1", 1, func(job kyc.Job) {
		r.settle(t, job, kyc.Result{Answer: kyc.Unclear, Code: "TIMEOUT"}, "UNKNOWN TIMEOUT")
	}); got < 5 || got > 7 {
		t.Fatal("searched so often", got)
	}
	d.past(t, "UPDATE wallet_provisioning_steps SET due_at=due_at+interval '1 day' WHERE application_id='app1'")
	r.filed(t, "app2", 1)
	if got := storm("app2", 1, func(job kyc.Job) { r.learn(t, job, port.Pending, "", "PENDING_KYC_VENDOR") }); got < 5 || got > 7 {
		t.Fatal("asked so often", got)
	}
	r.later(t, "31 seconds")
	if got := storm("app2", 1, func(job kyc.Job) { r.learn(t, job, port.Approved, "", "APPROVED_KYC_VENDOR") }); got < 5 || got > 7 {
		t.Fatal("asked so often after the end", got)
	}
	// Everything keeps its own distance.
	d.past(t, "UPDATE channel_lookups SET due_at=due_at+interval '1 day' WHERE ended_at IS NULL")
	r.filed(t, "app3", 1)
	r.filed(t, "app4", 1)
	d.past(t, "UPDATE channel_lookups SET due_at=due_at+interval '1 day' WHERE ended_at IS NULL")
	for _, app := range []string{"app3", "app4"} {
		r.asks(t, "first-"+app, app, 1, port.Approved)
		r.learn(t, r.take(t, kyc.Poll, app, 1), port.Approved, "", "APPROVED_KYC_VENDOR")
	}
}

// Nobody asks about a request that has failed or was closed before it arrived. A
// message about it calls a person at once, leaves no question, and is counted.
func TestWalletProviderEnded(t *testing.T) {
	d, c, r := openReviews(t, 5)
	backlog := func(want kyc.Backlog) {
		t.Helper()
		got, err := c.store.KycBacklog(t.Context())
		if got.Oldest = (time.Time{}); err != nil || got != want {
			t.Fatal(got, err)
		}
	}
	ended := func(id, app string) {
		t.Helper()
		before := len(r.alarms)
		if got := r.hears(t, id, app, 1, port.Approved); got != (inbox.Result{Disposition: inbox.Unasked, Reference: app + ":1"}) {
			t.Fatal(got)
		}
		if len(r.alarms) != before+1 || r.alarms[before].Kind != inbox.NeedsPerson || r.alarms[before].Subject != "kyc:simkyc:"+app+":1" || r.alarms[before].Source != (inbox.Source{Channel: inbox.Webhook, Reference: id}) {
			t.Fatal("nobody was called", r.alarms)
		}
		r.later(t, "2 days")
		r.take(t, "", "", 0)
		expect(t, d.b, "NOT EXISTS (SELECT FROM channel_lookups WHERE reference=$1 AND ended_at IS NULL)", app+":1")
	}
	// A question from before the failure ends with it.
	r.decide(t, kyc.Approve, "app1", 1, "")
	job := r.take(t, kyc.Send, "app1", 1)
	r.asks(t, "E1", "app1", 1, port.Pending)
	r.settle(t, job, kyc.Result{Answer: kyc.Refused, Code: "REJECTED_REQUEST"}, "FAILED REJECTED_REQUEST")
	expect(t, d.b, "(SELECT count(*)=1 AND bool_and(result='CLOSED') FROM channel_lookups WHERE reference='app1:1')")
	backlog(kyc.Backlog{Failed: 1, Heard: 1})
	// A person sends it again. What the provider has said is looked into first.
	r.decide(t, kyc.Retry, "app1", 1, "")
	r.later(t, "10 minutes")
	r.settle(t, r.take(t, kyc.Find, "app1", 1), kyc.Result{Answer: kyc.Absent}, "FAILED NOT_FOUND")
	r.later(t, "61 seconds")
	r.settle(t, r.take(t, kyc.Send, "app1", 1), kyc.Result{Answer: kyc.Refused, Code: "REJECTED_REQUEST"}, "FAILED REJECTED_REQUEST")
	backlog(kyc.Backlog{Failed: 1})
	ended("E2", "app1")
	backlog(kyc.Backlog{Failed: 1, Heard: 1})
	// Whoever closes it has seen that.
	r.decide(t, kyc.Close, "app1", 1, "")
	backlog(kyc.Backlog{})
	ended("E3", "app1")
	backlog(kyc.Backlog{Heard: 1})

	// Closed while it waited to go out again.
	r.decide(t, kyc.Approve, "app2", 1, "")
	r.settle(t, r.take(t, kyc.Send, "app2", 1), kyc.Result{Answer: kyc.Postponed, Code: "RATE_LIMITED"}, "FAILED RATE_LIMITED")
	r.asks(t, "E4", "app2", 1, port.Pending) // The next attempt finds out.
	backlog(kyc.Backlog{Waiting: 1, Heard: 1})
	r.take(t, "", "", 0) // It waits as long as before.
	r.decide(t, kyc.Close, "app2", 1, "")
	backlog(kyc.Backlog{Heard: 1})
	ended("E5", "app2")
	backlog(kyc.Backlog{Heard: 2})

	// The provider had lost its own number.
	r.decide(t, kyc.Approve, "app4", 1, "")
	job, err := r.Renew(t.Context(), r.take(t, kyc.Send, "app4", 1), "V-app4")
	requireOK(t, err)
	r.settle(t, job, kyc.Result{Answer: kyc.Unclear, Code: "TIMEOUT"}, "UNKNOWN TIMEOUT")
	r.later(t, "10 minutes")
	r.settle(t, r.take(t, kyc.Find, "app4", 1), kyc.Result{Answer: kyc.Absent}, "FAILED REFERENCE_LOST")
	r.decide(t, kyc.Close, "app4", 1, "")
	ended("E7", "app4")
	backlog(kyc.Backlog{Heard: 3})

	// A contradiction keeps it from going out again.
	r.decide(t, kyc.Approve, "app5", 1, "")
	r.settle(t, r.take(t, kyc.Send, "app5", 1), kyc.Result{Answer: kyc.Postponed, Code: "RATE_LIMITED"}, "FAILED RATE_LIMITED")
	d.run(t, "UPDATE wallet_provisioning_steps SET error_code='DIVERGENT',due_at=NULL WHERE application_id='app5'")
	backlog(kyc.Backlog{Divergent: 1, Heard: 3})
	ended("E8", "app5")
	backlog(kyc.Backlog{Divergent: 1, Heard: 4})
	r.decide(t, kyc.Close, "app5", 1, "")
	backlog(kyc.Backlog{Heard: 3})
	ended("E9", "app5")
	backlog(kyc.Backlog{Heard: 4})

	// What the provider has reviewed is compared, also after the end.
	r.filed(t, "app3", 1)
	r.decide(t, kyc.Close, "app3", 1, "")
	r.asks(t, "E6", "app3", 1, port.Approved)
	r.learn(t, r.take(t, kyc.Poll, "app3", 1), port.Approved, "", "CLOSED")
	backlog(kyc.Backlog{Heard: 4})
}

// While the provider contradicts itself about a customer, nobody lets him go on,
// whichever version it is about.
func TestWalletReviewDisputed(t *testing.T) {
	d, _, r := openReviews(t, 1)
	const dispute = "UPDATE wallet_provisioning_steps SET error_code='DIVERGENT' WHERE step='KYC_SUBMIT' AND version="
	d.run(t, kycPath("app1", 1, "ACTIVE")...)
	d.run(t, "INSERT INTO wallet_accounts(entity_id,wallet_account_id,uid,legal_party_id) VALUES('issuer','w1','u1','party1')", "UPDATE wallet_accounts SET status='ACTIVE'")
	d.run(t, strings.Replace(kycSubmit, "schema_version)", "schema_version,purpose)", 1)+"'app1',2,'u1','INDIVIDUAL','sub2',1,#c#,1,~p~,1,0,1,3,'RENEWAL');"+kycBind+"'app1',2,'u1',@u1doc@)"+kycFirst("app1", 2, "u1"))
	r.decide(t, kyc.Approve, "app1", 2, "")
	r.decide(t, kyc.Suspend, "app1", 1, "")
	resume := kycMove("app1", 1, "OPERATOR", "SUSPENDED", "ACTIVE")
	for name, version := range map[string]string{"resumed in its own dispute": "1", "resumed in the dispute of a renewal": "2"} {
		d.refuse(t, []refusal{{name, "LP013 contradict each other", strings.Replace(dispute, "SET ", "SET due_at=NULL,", 1) + version + ";" + resume}})
	}
	d.run(t, strings.Replace(dispute, "SET ", "SET due_at=NULL,", 1)+"2")
	r.decide(t, kyc.Resume, "app1", 1, "KYC_DISPUTED")
	r.stands(t, "app1", 1, "SUSPENDED")
	expect(t, d.b, "(SELECT status='SUSPENDED' FROM wallet_accounts)")
	// The disputed renewal was closed, and says nothing any more.
	r.decide(t, kyc.Close, "app1", 2, "")
	r.decide(t, kyc.Resume, "app1", 1, "")
	r.decide(t, kyc.Suspend, "app1", 1, "")
	// The dispute comes between the two people. Nothing of the agreement stays.
	second, err := r.asked(t, kyc.Resume, "app1", 1)
	requireOK(t, err)
	d.run(t, dispute+"1")
	if _, err = r.store.ReviewApplication(t.Context(), second); codeOf(err) != "KYC_DISPUTED" {
		t.Error("agreed in a dispute", err)
	}
	expect(t, d.b, "(SELECT status='PENDING' FROM kyc_paired_reviews WHERE review_id=$1)", second.Pair)
	r.decide(t, kyc.Resume, "app1", 1, "KYC_DISPUTED")
}

// Whatever concerns one request takes its turn: the end of an attempt, a message,
// an answer and a decision of the staff.
func TestWalletProviderTurns(t *testing.T) {
	d, _, r := openReviews(t, 1)
	ctx := t.Context()
	waits := func(what string, do func()) {
		t.Helper()
		tx, err := d.b.Begin(ctx)
		requireOK(t, err)
		_, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('channel/issuer/kyc:app1:1',0))")
		requireOK(t, err)
		done := make(chan struct{})
		go func() { defer close(done); do() }()
		for until, n := time.Now().Add(5*time.Second), 0; n == 0; time.Sleep(5 * time.Millisecond) {
			_, err = tx.Exec(ctx, "SELECT pg_stat_clear_snapshot()") // Or it sees the same for ever.
			requireOK(t, err)
			requireOK(t, tx.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE wait_event_type='Lock' AND query LIKE '%GuardChannel%' AND datname=current_database()").Scan(&n))
			if time.Now().After(until) {
				_ = tx.Rollback(ctx)
				<-done
				t.Fatal("nobody waited:", what)
			}
		}
		requireOK(t, tx.Rollback(ctx))
		<-done
	}
	r.decide(t, kyc.Approve, "app1", 1, "")
	job := r.take(t, kyc.Send, "app1", 1)
	waits("attempt", func() { r.settle(t, job, kyc.Result{Answer: kyc.Filed, Reference: "V-app1"}, "DONE") })
	waits("message", func() { r.asks(t, "E1", "app1", 1, port.Approved) })
	job = r.take(t, kyc.Poll, "app1", 1)
	waits("answer", func() { r.learn(t, job, port.Pending, "", "PENDING_KYC_VENDOR") })
	waits("staff", func() { r.decide(t, kyc.Close, "app1", 1, "") })
	r.stands(t, "app1", 1, "CLOSED")
}

// A final refusal holds the customer until somebody has released it, and an
// older version says nothing about a newer one.
func TestWalletFinalRefusal(t *testing.T) {
	d := openTables(t, "00044_hedge_endings")
	ctx, files := t.Context(), storeOf(t)
	c, other := openCustomers(t, d.a, walletKey(1)), openCustomers(t, d.b, walletKey(1))
	one := c.client(t, d, 1, "one@example.test")
	me := filler(one.pass.Session)
	p, elsewhere := c.papers(t, files), other.papers(t, files)
	r := c.reviews(t, d, newInboxKeys())
	draft := p.applies(t, me, "elsewhere")
	form, _ := complete(t, "elsewhere")
	form.Base = 1
	submit := func(process *papers, key string) error {
		_, err := process.Submit(ctx, me, kyc.Request{Key: key, ID: draft.ID, Revision: 1})
		return err
	}
	blocked := func(want bool) {
		t.Helper()
		now, err := p.ReadProgress(ctx, me)
		if err != nil || now.Again == want || now.Status != "REJECTED_KYC_VENDOR" || now.Reason == "" {
			t.Fatal("the customer is told something else", now, err)
		}
		if want {
			answered(t, submit(p, "S9"), "CONFLICT")
			_, err = p.SaveDraft(ctx, me, form)
			answered(t, err, "CONFLICT")
		}
	}
	requireOK(t, submit(p, "S1"))
	r.filed(t, draft.ID, 1)
	r.learn(t, r.take(t, kyc.Poll, draft.ID, 1), port.Rejected, "DOCUMENT_UNREADABLE", "REJECTED_KYC_VENDOR")
	blocked(false)
	r.decide(t, kyc.Release, draft.ID, 1, "CONFLICT") // Nothing holds him.

	requireOK(t, submit(p, "S2"))
	r.filed(t, draft.ID, 2)
	r.asks(t, "E1", draft.ID, 1, port.Approved) // Late, and about the first version.
	r.stands(t, draft.ID, 1, "REJECTED_KYC_VENDOR")
	r.stands(t, draft.ID, 2, "PENDING_KYC_VENDOR")
	r.learn(t, r.take(t, kyc.Poll, draft.ID, 2), port.RejectedFinal, "Name on a list of somebody", "REJECTED_KYC_VENDOR")
	r.learn(t, r.take(t, kyc.Poll, draft.ID, 1), port.Rejected, "", "REJECTED_KYC_VENDOR")
	expect(t, d.b, "(SELECT reason_code='OTHER' AND customer_reason NOT LIKE '%list%' FROM kyc_review_events WHERE version=2 AND source='KYC_VENDOR')")
	blocked(true)
	if one.read(t); one.pass.Session.KYC != "REJECTED_KYC_VENDOR" {
		t.Fatal(one.pass.Session.KYC)
	}

	// The release and the next version at the same moment.
	order, err := r.asked(t, kyc.Release, draft.ID, 2)
	requireOK(t, err)
	first, second := both(func() error { _, err := c.store.ReviewApplication(ctx, order); return err }, func() error { return submit(elsewhere, "S3") })
	if first != nil || second != nil && codeOf(second) != "CONFLICT" {
		t.Fatal("neither before nor after", first, second)
	}
	if second != nil {
		blocked(false)
		requireOK(t, submit(p, "S3"))
	}
	r.decide(t, kyc.Release, draft.ID, 2, "CONFLICT")
	r.stands(t, draft.ID, 3, "PENDING_INTERNAL")
	expect(t, d.b, "(SELECT refusal_final AND (released_by,release_reference)=('ops-1','case-1') FROM kyc_applications WHERE version=2) AND (SELECT count(*)=3 FROM kyc_applications)")
	// What the staff do afterwards changes nothing that the customer reads.
	r.filed(t, draft.ID, 3)
	r.learn(t, r.take(t, kyc.Poll, draft.ID, 3), port.RejectedFinal, "", "REJECTED_KYC_VENDOR")
	blocked(true)
	r.decide(t, kyc.Release, draft.ID, 3, "")
	blocked(false)
	// The next key opens the note as well.
	next := openCustomers(t, d.b, walletKey(2), walletKey(1))
	if _, err := next.store.Rekey(ctx, postgres.New(d.a), "owner", "case-1"); !errors.Is(err, postgres.ErrRekeyOther) {
		t.Fatal(err) // The messages have keys of their own.
	}
	if _, err := next.store.ReviewApplication(ctx, order); err != nil {
		t.Fatal("does not open any more", err)
	}
	expect(t, d.b, "(SELECT (reason_key_version,decision_key_version)=(2,2) FROM kyc_paired_reviews WHERE decision_request=$1)", order.RequestID)
}

// counted reads every document like a real provider, and loses answers on demand.
type counted struct {
	*simkyc.Simulator
	read []string
	sent int
	lost bool
}

func (c *counted) SubmitApplication(ctx context.Context, in port.Submission) (port.VendorReceipt, error) {
	if c.sent++; in.Fields["passportNumber"].Reveal() == "" {
		return port.VendorReceipt{}, port.Trouble{Code: "NO_NUMBER"}
	}
	for _, d := range in.Documents {
		body, err := in.Open(ctx, d.DocumentID)
		if err != nil {
			return port.VendorReceipt{}, err
		}
		if digest := sha256.Sum256(body); fmt.Sprintf("%x", digest) != d.SHA256 {
			return port.VendorReceipt{}, port.Trouble{Code: "OTHER_BYTES"}
		}
		c.read = append(c.read, d.Slot)
	}
	got, err := c.Simulator.SubmitApplication(ctx, in)
	if c.lost && err == nil {
		return port.VendorReceipt{}, ports.ErrTimeout
	}
	return got, err
}

// An application from the customer to the decision of the provider, through the
// process that speaks to it. An answer that got lost leads to a search, not to a
// second request.
func TestWalletHandoff(t *testing.T) {
	d := openTables(t, "00044_hedge_endings")
	ctx, files := t.Context(), storeOf(t)
	c := openCustomers(t, d.a, walletKey(1))
	me := filler(c.client(t, d, 1, "one@example.test").pass.Session)
	p, r := c.papers(t, files), c.reviews(t, d, newInboxKeys())
	draft := p.applies(t, me, "elsewhere")
	_, err := p.Submit(ctx, me, kyc.Request{Key: "S1", ID: draft.ID, Revision: 1})
	requireOK(t, err)
	r.decide(t, kyc.Approve, draft.ID, 1, "")

	numbers := 0
	sim, err := simkyc.New(simkyc.Config{Now: time.Now, Next: func(kind string) string { numbers++; return fmt.Sprintf("%s-%d", kind, numbers) },
		Keys: []ports.WebhookKey{{Version: "k1", Secret: ports.NewSecret(strings.Repeat("k", 32))}}})
	requireOK(t, err)
	vendor := &counted{Simulator: sim, lost: true}
	var said []string
	works := func(provider port.Provider, health string, want ...string) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		said = nil
		h := kyc.Handoff{Entity: "issuer", Worker: "worker-1", Registry: r.KycChannel, Files: files, Provider: provider, Timeout: time.Minute, Idle: time.Second, Now: time.Now,
			Mark: func(ctx context.Context, at kyc.Health) error {
				return c.store.MarkKyc(ctx, simkyc.Provider, "SIMULATED", at)
			},
			Report: func(code string) { said = append(said, code) },
			Wait: func(_ context.Context, wait time.Duration) {
				if wait > 0 {
					cancel()
				}
			}}
		requireOK(t, h.Run(ctx))
		if !slices.Equal(said, want) {
			t.Fatal(said)
		}
		expect(t, d.b, "(SELECT concat_ws(' ',status,error_code)=$1 FROM channel_health WHERE channel='KYC')", health)
	}
	// Without a provider the application waits, and the desk can read why.
	works(nil, "UNKNOWN NOT_CONFIGURED")
	r.stands(t, draft.ID, 1, "APPROVED_INTERNAL")
	works(vendor, "ONLINE", "TIMEOUT")
	r.stands(t, draft.ID, 1, "PENDING_KYC_VENDOR")
	if slices.Sort(vendor.read); vendor.sent != 1 || len(vendor.read) == 0 {
		t.Fatal(vendor.sent, vendor.read)
	}
	expect(t, d.b, "(SELECT count(*)=$1 AND bool_and((viewer,purpose,request_id)=('worker-1','KYC_SUBMIT',$2)) FROM kyc_attachment_views)", len(vendor.read), draft.ID+":1")
	vendor.lost = false
	r.later(t, "10 minutes")
	works(vendor, "ONLINE")
	expect(t, d.b, "(SELECT (status,searches)=('DONE',1) FROM wallet_provisioning_steps)")
	receipt, err := sim.FindReview(ctx, port.Review{RequestID: draft.ID + ":1", Level: sentAt})
	requireOK(t, err)
	requireOK(t, sim.Decide(receipt.VendorRef, port.Approved, ""))
	r.later(t, "1 day")
	works(vendor, "ONLINE")
	r.stands(t, draft.ID, 1, "APPROVED_KYC_VENDOR")
	if vendor.sent != 1 {
		t.Fatal("sent again", vendor.sent)
	}
}

// The customer reads about the account and never about a renewal.
func TestWalletRenewal(t *testing.T) {
	d := openTables(t, "00044_hedge_endings")
	ctx := t.Context()
	c := openCustomers(t, d.a, walletKey(1))
	one := c.client(t, d, 1, "one@example.test")
	me := filler(one.pass.Session)
	p, r := c.papers(t, storeOf(t)), c.reviews(t, d, newInboxKeys())
	draft := p.applies(t, me, "elsewhere")
	_, err := p.Submit(ctx, me, kyc.Request{Key: "S1", ID: draft.ID, Revision: 1})
	requireOK(t, err)
	d.run(t, kycPath(draft.ID, 1, "ACTIVE")...)
	before, err := p.ReadProgress(ctx, me)
	requireOK(t, err)
	same := func(when string) {
		t.Helper()
		now, err := p.ReadProgress(ctx, me)
		if one.read(t); err != nil || now.Status != "ACTIVE" || now.Again || now.Version != 1 || !slices.Equal(now.Stages, before.Stages) || one.pass.Session.KYC != "ACTIVE" {
			t.Fatal(when, now, one.pass.Session.KYC, err)
		}
		_, err = p.Submit(ctx, me, kyc.Request{Key: "S9", ID: draft.ID, Revision: 1})
		answered(t, err, "CONFLICT")
	}
	renew := func(version int64) {
		t.Helper()
		d.run(t, strings.Replace(kycSubmit, "schema_version)", "schema_version,purpose)", 1)+fmt.Sprintf("'%s',%d,'%s','INDIVIDUAL','renewal%[2]d',1,#c#,1,~p~,1,0,1,3,'RENEWAL');", draft.ID, version, me.UID)+
			fmt.Sprintf("%s'%s',%d,'%s',(SELECT min(attachment_id) FROM kyc_attachments WHERE slot='passport'))", kycBind, draft.ID, version, me.UID)+kycFirst(draft.ID, int(version), me.UID))
	}
	renew(2)
	same("submitted")
	r.filed(t, draft.ID, 2)
	same("with the provider")
	r.learn(t, r.take(t, kyc.Poll, draft.ID, 2), port.Approved, "", "RENEWED")
	same("renewed")
	renew(3)
	r.filed(t, draft.ID, 3)
	r.learn(t, r.take(t, kyc.Poll, draft.ID, 3), port.RejectedFinal, "", "REJECTED_KYC_VENDOR")
	same("refused")
	r.decide(t, kyc.Release, draft.ID, 3, "")
	renew(4)
	r.decide(t, kyc.Reject, draft.ID, 4, "")
	same("refused here")
	renew(5)
	r.decide(t, kyc.Approve, draft.ID, 5, "")
	r.decide(t, kyc.Close, draft.ID, 5, "")
	same("closed")
	r.stands(t, draft.ID, 1, "ACTIVE")
	expect(t, d.b, "(SELECT array_agg(status ORDER BY version)=ARRAY['ACTIVE','RENEWED','REJECTED_KYC_VENDOR','REJECTED_INTERNAL','CLOSED'] FROM kyc_applications)")
}
