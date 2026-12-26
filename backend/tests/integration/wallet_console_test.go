//go:build integration

package integration

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/walletspec"
	port "github.com/ckanner/lp-mm/backend/internal/ports/kyc"
)

// staff is one person at the operator console, which has the keys of the staff only.
type staff struct {
	authFixture
	ticket authn.Ticket
	store  *postgres.Store
}

func consoleForms(t *testing.T) kyc.Archive {
	t.Helper()
	forms, err := kyc.ReadArchive(append(slices.Clone(walletspec.KycArchive), walletspec.KycFields)...)
	requireOK(t, err)
	return forms
}

// console can show documents. That the staff look at them is up to each test.
func (d *walletTables) console(t *testing.T, versions ...int32) *postgres.Store {
	t.Helper()
	return d.consoleWith(t, func(*postgres.Reviewing) {}, versions...)
}

func (d *walletTables) consoleWith(t *testing.T, change func(*postgres.Reviewing), versions ...int32) *postgres.Store {
	t.Helper()
	store := postgres.New(inboxPool(t, d.cfg.RuntimeParams["search_path"]))
	var all []postgres.VaultKey
	for _, version := range versions {
		key, err := postgres.ReviewKey(walletKey(version))
		requireOK(t, err)
		all = append(all, key)
	}
	var keys *postgres.ReviewKeys
	if all != nil {
		var err error
		keys, err = postgres.NewReviewKeys(all[0], all[1:]...)
		requireOK(t, err)
	}
	forms := consoleForms(t)
	guide, err := kyc.ReadGuide(walletspec.KycReview, forms)
	requireOK(t, err)
	with := postgres.Reviewing{Forms: forms, Guide: guide, Views: kyc.StandardViews, Preview: true}
	change(&with)
	store.ReviewWallet(keys, with)
	return store
}

func (d *walletTables) staff(t *testing.T, store *postgres.Store, name string, role id.Role, grants ...string) *staff {
	t.Helper()
	s := &staff{authFixture: consoleSubject(t, d.database, id.Profile{Organization: "issuer", Principal: name, Role: role, Grants: grants}, true), store: store}
	s.ticket = s.login(t)
	return s
}

// asks sends one request. Whatever is refused has no data.
func (s *staff) asks(t *testing.T, in ops.Request, want string) any {
	t.Helper()
	got, err := s.send(t, in)
	if consoleCode(err) != want || err != nil && got != nil {
		t.Fatalf("%s: want %q, got %v", s.user.Principal, want, err)
	}
	return got
}

func (s *staff) send(t *testing.T, in ops.Request) (any, error) {
	r := s.request
	r.RequestID = rand.Text()
	return s.store.RunOperations(t.Context(), r, s.Rules, s.ticket, in)
}

func consoleCode(err error) string {
	var failure *ops.Failure
	switch {
	case err == nil:
		return ""
	case errors.As(err, &failure):
		return failure.Code
	case errors.Is(err, id.ErrDenied):
		return "DENIED"
	case errors.Is(err, id.ErrLogin):
		return "LOGIN"
	}
	return err.Error()
}

func (s *staff) list(t *testing.T, q ops.Query) ops.WalletCustomerPage {
	t.Helper()
	q.Resource = "wallet-customers"
	return s.asks(t, ops.Request{Query: q}, "").(ops.WalletCustomerPage)
}

func (s *staff) opens(t *testing.T, app string) ops.WalletApplication {
	t.Helper()
	return s.asks(t, ops.Request{Query: ops.Query{Resource: "wallet-application", ID: app}}, "").(ops.WalletApplication)
}

// looks opens a page of a document as the console does it, and gets it drawn.
func (s *staff) looks(t *testing.T, c ops.PaperView, pages int) {
	t.Helper()
	c.OperationID, c.Reference = "op-"+strings.ToLower(rand.Text()), "CASE-7"
	got := s.asks(t, ops.Request{Command: c}, "").(ops.PaperLook)
	requireOK(t, s.store.PaperShown(t.Context(), "issuer", got.View, pages))
}

// decision is about the version as this person sees it. Before an approval he looks
// at every document.
func (s *staff) decision(t *testing.T, action kyc.Action, app string) ops.WalletDecision {
	t.Helper()
	at := s.opens(t, app)
	out := ops.WalletDecision{OperationID: "op-" + strings.ToLower(rand.Text()), ApplicationID: app, Version: at.Version, ExpectedVersion: at.Revision, Action: string(action), ReasonCode: "CHECKED", Reference: "CASE-7", Note: "Synthetic remark."}
	switch action {
	case kyc.Reject:
		out.CustomerReason = "Please send it again."
	case kyc.Approve:
		out.ReasonCode, out.ChecklistVersion = "", at.Checklist.Version
		for _, paper := range at.Unseen {
			if at.Preview == ops.PreviewReady {
				s.looks(t, ops.PaperView{ApplicationID: app, Version: at.Version, AttachmentID: paper, Page: "1"}, 1)
			}
		}
		for _, c := range at.Checklist.Items {
			out.Checklist = append(out.Checklist, c.CheckID)
		}
	}
	return out
}

func (s *staff) decides(t *testing.T, c ops.WalletDecision, want string) ops.Receipt {
	t.Helper()
	got, _ := s.asks(t, ops.Request{Command: c}, want).(ops.Receipt)
	return got
}

// agreed is the answer of the second person.
func agreed(c ops.WalletDecision, number, consent string) ops.WalletDecision {
	c.PairID, c.OperationID, c.Consent, c.ReasonCode, c.Reference, c.Note = c.OperationID, number, consent, "LOOKED", "CASE-8", "Second remark."
	return c
}

// desk is a customer with a complete application, and three of the staff.
type deskCase struct {
	*walletTables
	customers *customers
	me        kyc.Customer
	papers    *papers
	app       string
	one, two  *staff
	viewer    *staff
}

func openDesk(t *testing.T, form string) *deskCase {
	t.Helper()
	d := openTables(t, "00044_hedge_endings")
	c := openCustomers(t, d.a, walletKey(1))
	out := &deskCase{walletTables: d, customers: c}
	out.me = filler(c.client(t, d, 1, "one@example.test").pass.Session)
	out.papers = c.papers(t, storeOf(t))
	draft := out.papers.applies(t, out.me, form)
	out.app = draft.ID
	out.submit(t, "S1")
	store := d.console(t, 1)
	out.one, out.two = d.staff(t, store, "compliance-a", id.Operator, id.WalletCompliance), d.staff(t, store, "compliance-b", id.Operator, id.WalletCompliance)
	out.viewer = d.staff(t, store, "viewer", id.OpsReader, id.WalletCustomers)
	return out
}

func (d *deskCase) submit(t *testing.T, key string) {
	t.Helper()
	_, err := d.papers.Submit(t.Context(), d.me, kyc.Request{Key: key, ID: d.app, Revision: 1})
	requireOK(t, err)
}

// opened gives the customer an account, as the bank will do it later.
func (d *deskCase) opened(t *testing.T) {
	t.Helper()
	d.run(t, "INSERT INTO wallet_accounts(entity_id,wallet_account_id,uid,legal_party_id) SELECT entity_id,'w1',uid,'party1' FROM wallet_users", "UPDATE wallet_accounts SET status='ACTIVE'")
	path := kycPath(d.app, 1, "ACTIVE")
	d.run(t, path[1:]...)
}

func money(t *testing.T, d *walletTables) string {
	t.Helper()
	var out string
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT (SELECT count(*) FROM journals)||':'||(SELECT count(*) FROM entries)||':'||(SELECT coalesce(string_agg(to_jsonb(l)::text,'|' ORDER BY id),'') FROM ledger_accounts l)").Scan(&out))
	return out
}

// private are the texts of a form: those that nobody may meet outside of it, and
// among them those that even its page masks.
func private(t *testing.T, name string) (all, masked []string) {
	t.Helper()
	form, _ := complete(t, name)
	type fields struct {
		Fields []struct{ ID, Tier string }
	}
	var table struct {
		Individual fields
		Business   struct {
			fields
			Owners fields
		}
	}
	requireOK(t, json.Unmarshal([]byte(walletspec.KycFields), &table))
	tiers := map[string]string{}
	for _, f := range slices.Concat(table.Individual.Fields, table.Business.Fields, table.Business.Owners.Fields) {
		tiers[f.ID] = f.Tier
	}
	add := func(fields map[string]string) {
		for field, value := range fields {
			if len(value) > 5 {
				if all = append(all, value); tiers[field] != kyc.Basic {
					masked = append(masked, value)
				}
			}
		}
	}
	add(form.Form.Fields)
	for _, o := range form.Form.Owners {
		add(o.Fields)
	}
	if len(all) < 10 || len(masked) < 5 {
		t.Fatal("nothing to look for")
	}
	return all, masked
}

// Who sees the list, who opens an application, and who decides. The page asks the
// server for all of it.
func TestWalletConsoleRoles(t *testing.T) {
	d := openDesk(t, "elsewhere")
	c := d.one.decision(t, kyc.Suspend, d.app)
	everything := consoleAdmin()
	everything.Principal = "finance"
	finance := &staff{authFixture: consoleSubject(t, d.database, everything, true), store: d.one.store}
	finance.ticket = finance.login(t)
	payouts := d.staff(t, d.one.store, "payouts", id.Operator, id.WalletPayouts, "BALANCE_READ")
	list, detail := ops.Request{Query: ops.Query{Resource: "wallet-customers"}}, ops.Request{Query: ops.Query{Resource: "wallet-application", ID: d.app}}
	before := d.facts(t)
	for _, x := range []struct {
		who                *staff
		list, open, decide string
	}{{d.viewer, "", "FORBIDDEN", "DENIED"}, {payouts, "FORBIDDEN", "FORBIDDEN", "DENIED"}, {finance, "FORBIDDEN", "FORBIDDEN", "DENIED"}, {d.one, "", "", "CONFLICT"}} {
		x.who.asks(t, list, x.list)
		x.who.asks(t, detail, x.open)
		x.who.asks(t, ops.Request{Command: c}, x.decide)
	}
	client := &staff{authFixture: consoleSubject(t, d.database, consoleClient(), true), store: d.one.store}
	client.ticket = client.login(t)
	client.request.Surface = id.Operations
	client.asks(t, list, "LOGIN")
	d.one.asks(t, ops.Request{Query: ops.Query{Resource: "wallet-application", ID: "elsewhere"}}, "NOT_FOUND")
	if d.facts(t) != before {
		t.Error("a refusal left something behind")
	}
	expect(t, d.b, "(SELECT array_agg(DISTINCT principal ORDER BY principal)=ARRAY['finance','payouts','viewer'] FROM access_events WHERE outcome='DENIED' AND resource='WALLET_COMPLIANCE') AND NOT EXISTS (SELECT FROM ops_commands)")
	// A right that has been taken away ends at once.
	gone := d.two.user
	gone.Grants = []string{"OPS_CONTEXT"}
	requireOK(t, d.two.update(t, postgres.IdentityChange{Profile: gone, Enabled: true, Expected: 1}))
	d.two.asks(t, detail, "LOGIN")
}

// Everything that a decision writes is there together, once, and tells nobody
// outside of the application what is in it.
func TestWalletConsoleReview(t *testing.T) {
	logs := new(bytes.Buffer)
	usual := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(usual) })
	d := openDesk(t, "company")
	books := money(t, d.walletTables)
	var said bytes.Buffer
	keep := func(v any) {
		body, err := json.Marshal(v)
		requireOK(t, err)
		said.Write(body)
	}
	page := d.viewer.list(t, ops.Query{})
	keep(page)
	if len(page.Items) != 1 || page.Items[0].Content != "SHOWN" || page.Items[0].Kind != "BUSINESS" || !strings.HasSuffix(page.Items[0].Name, "***") || page.Items[0].Email != "o***@example.test" || page.Items[0].Group != "PENDING" || page.Items[0].ApplicationID != d.app || page.Items[0].Balance != nil {
		t.Fatalf("%+v", page)
	}
	at := d.one.opens(t, d.app)
	keep(at)
	if at.Content != "SHOWN" || at.Version != "1" || at.Revision != "1" || len(at.Fields) == 0 || len(at.Owners) == 0 || len(at.Papers) == 0 || len(at.Events) != 1 || at.Events[0].Source != "CUSTOMER" || len(at.Steps) != 0 || !slices.Equal(at.Actions, []string{"REJECT"}) || len(at.Unseen) != len(at.Papers) ||
		at.Channel != (ops.WalletChannel{Status: "UNKNOWN"}) || at.Papers[0].State != "CLEAN" {
		t.Fatalf("%+v", at)
	}

	c := d.one.decision(t, kyc.Reject, d.app)
	got := d.one.decides(t, c, "")
	keep(got)
	if a := got.Audit; got.Status != "APPLIED" || a.OldValue != "PENDING_INTERNAL" || a.NewValue != "REJECTED_INTERNAL" || a.Version != "2" || a.Actor != "compliance-a" || a.Kind != "WALLET_KYC_REJECT" || a.ResourceID != d.app || a.Reason != "CHECKED CASE-7" {
		t.Fatalf("%+v", got.Audit)
	}
	expect(t, d.b, `(SELECT (status,revision)=('REJECTED_INTERNAL',2) FROM kyc_applications) AND (SELECT (actor,source,from_status,to_status,request_id,reference,customer_reason)=('compliance-a','OPERATOR','PENDING_INTERNAL','REJECTED_INTERNAL',$1,'CASE-7','Please send it again.')
 FROM kyc_review_events WHERE revision=2) AND (SELECT (actor,action,operation_id)=('compliance-a','WALLET_KYC_REJECT',$1) FROM ops_commands) AND (SELECT count(*)=1 FROM ops_receipts)
 AND (SELECT count(*)=1 FROM access_events WHERE resource='WALLET_COMPLIANCE' AND outcome='OK')`, c.OperationID)

	// The number again. Only the very same decision has an answer.
	facts := d.facts(t)
	if again := d.one.decides(t, c, ""); !reflect.DeepEqual(again, got) {
		t.Fatalf("another answer %+v", again)
	}
	found := d.one.asks(t, ops.Request{Query: ops.Query{Resource: "operations", ID: c.OperationID}}, "")
	keep(found)
	if !reflect.DeepEqual(found, any(got)) {
		t.Errorf("%+v", found)
	}
	for name, change := range map[string]func(*ops.WalletDecision){
		"note": func(c *ops.WalletDecision) { c.Note = "Another remark." }, "text": func(c *ops.WalletDecision) { c.CustomerReason = "Call us." }, "word": func(c *ops.WalletDecision) { c.ReasonCode = "OTHER" },
		"revision": func(c *ops.WalletDecision) { c.ExpectedVersion = "2" }, "action": func(c *ops.WalletDecision) {
			c.Action, c.ReasonCode, c.CustomerReason, c.ChecklistVersion, c.Checklist = "APPROVE", "", "", "1", []string{"nameMatches"}
		}, "no note": func(c *ops.WalletDecision) { c.Note = "" },
	} {
		t.Log("another", name)
		other := c
		change(&other)
		d.one.decides(t, other, "OPERATION_MISMATCH")
	}
	d.two.decides(t, c, "OPERATION_MISMATCH")
	d.two.asks(t, ops.Request{Query: ops.Query{Resource: "operations", ID: c.OperationID}}, "NOT_FOUND")
	d.viewer.asks(t, ops.Request{Query: ops.Query{Resource: "operations", ID: c.OperationID}}, "NOT_FOUND")
	stale := c
	stale.OperationID = "op-late"
	d.one.decides(t, stale, kyc.Stale)
	if d.facts(t) != facts {
		t.Fatal("a repetition changed something")
	}

	// The next version. Nothing about the first one can be decided any more.
	d.submit(t, "S2")
	if at = d.one.opens(t, d.app); at.Version != "2" || at.LatestVersion != "2" || at.Status != "PENDING_INTERNAL" || len(at.Events) != 1 {
		t.Fatal(at.Version, at.Status, at.Events)
	}
	if page = d.viewer.list(t, ops.Query{}); len(page.Items) != 1 || page.Items[0].Version != "2" || page.Items[0].Status != "PENDING_INTERNAL" {
		t.Fatalf("%+v", page)
	}
	first := d.one.asks(t, ops.Request{Query: ops.Query{Resource: "wallet-application", ID: d.app, Version: "1"}}, "").(ops.WalletApplication)
	keep(first)
	if first.Version != "1" || first.LatestVersion != "2" || first.Status != "REJECTED_INTERNAL" || len(first.Actions) != 0 || len(first.Events) != 2 || !first.Events[1].HasNote || first.Events[1].CustomerReason != "Please send it again." {
		t.Fatalf("%+v", first)
	}
	stale.ExpectedVersion = "2"
	d.one.decides(t, stale, kyc.Conflict)

	// Nobody has set up a provider here. The approval waits, and the page says so.
	approve := d.two.decision(t, kyc.Approve, d.app)
	keep(d.two.decides(t, approve, ""))
	at = d.two.opens(t, d.app)
	keep(at)
	if at.Status != "APPROVED_INTERNAL" || len(at.Steps) != 1 || at.Steps[0].Step != "KYC_SUBMIT" || at.Steps[0].Status != "PENDING" || at.Steps[0].Attempts != "0" || at.Channel.Status != "UNKNOWN" || !slices.Equal(at.Actions, []string{"CLOSE"}) {
		t.Fatalf("%+v", at)
	}
	if books != money(t, d.walletTables) {
		t.Error("a review has moved money")
	}
	var stored string
	requireOK(t, d.b.QueryRow(t.Context(), `SELECT (SELECT jsonb_agg(c)::text FROM ops_commands c)||(SELECT jsonb_agg(convert_from(r.receipt::text::bytea,'UTF8'))::text FROM ops_receipts r)||(SELECT jsonb_agg(e)::text FROM access_events e)`).Scan(&stored))
	all, masked := private(t, "company")
	for name, x := range map[string]struct {
		out   string
		texts []string
	}{"answers": {said.String(), append(masked, "one@example.test")}, "records": {stored, append(all, "one@example.test")}, "log": {logs.String(), append(all, "one@example.test")}} {
		for _, text := range x.texts {
			if strings.Contains(x.out, text) {
				t.Errorf("the %s contain %q", name, text)
			}
		}
	}
	for _, text := range []string{"Synthetic remark.", "Please send it again."} {
		if strings.Contains(stored, text) || strings.Contains(logs.String(), text) {
			t.Error("the common records contain", text)
		}
	}
	if strings.Contains(said.String(), "Synthetic remark.") {
		t.Error("shows a note that only the application may open")
	}
}

// Nobody approves where documents cannot be shown, nor before he has seen all of them.
func TestWalletConsoleApproval(t *testing.T) {
	d := openDesk(t, "elsewhere")
	closed := *d.two
	closed.store = d.consoleWith(t, func(r *postgres.Reviewing) { r.Preview = false }, 1)
	if at := closed.opens(t, d.app); !slices.Equal(at.Actions, []string{"REJECT"}) || at.Preview != ops.PreviewUnavailable {
		t.Fatal("offers it", at.Actions)
	}
	c := closed.decision(t, kyc.Approve, d.app)
	facts := d.facts(t)
	closed.decides(t, c, kyc.NoPreview)
	d.two.decides(t, c, kyc.HalfReviewed)
	if d.facts(t) != facts {
		t.Fatal("a refusal left something behind")
	}
	if at := d.two.opens(t, d.app); !slices.Equal(at.Actions, []string{"REJECT"}) || at.Preview != ops.PreviewReady || len(at.Unseen) != len(at.Papers) || len(at.Unseen) == 0 {
		t.Fatalf("%+v", at)
	}
	// What somebody else has seen does not count.
	d.one.decision(t, kyc.Approve, d.app)
	d.two.decides(t, c, kyc.HalfReviewed)
	d.two.decision(t, kyc.Approve, d.app)
	if at := d.two.opens(t, d.app); !slices.Equal(at.Actions, []string{"APPROVE", "REJECT"}) || len(at.Unseen) != 0 {
		t.Fatalf("%+v", at)
	}
	facts = d.facts(t)
	short := c
	short.Checklist = c.Checklist[1:]
	d.two.decides(t, short, kyc.HalfReviewed)
	if d.facts(t) != facts {
		t.Fatal("half of a review left something behind")
	}
	got := d.two.decides(t, c, "")
	if got.Audit.NewValue != "APPROVED_INTERNAL" || got.Audit.Reason != "CASE-7" {
		t.Fatalf("%+v", got.Audit)
	}
	if again := closed.decides(t, c, ""); !reflect.DeepEqual(again, got) {
		t.Errorf("%+v", again)
	}
	short.OperationID = c.OperationID
	closed.decides(t, short, "OPERATION_MISMATCH")
	if at := closed.opens(t, d.app); at.Events[1].ReasonCode != "" || len(at.Unseen) != 0 || at.Events[1].ChecklistVersion != "1" || len(at.Events[1].Checklist) != len(c.Checklist) {
		t.Errorf("%+v", at.Events)
	}
	expect(t, d.b, "(SELECT reason_code='' AND actor='compliance-b' FROM kyc_review_events WHERE to_status='APPROVED_INTERNAL')")

	// Whose papers were opened, in which version, and who was not allowed to. The list
	// has no such name.
	d.viewer.asks(t, ops.Request{Query: ops.Query{Resource: "wallet-application", ID: d.app}}, "FORBIDDEN")
	d.viewer.list(t, ops.Query{})
	expect(t, d.b, `(SELECT array_agg(DISTINCT principal||':'||outcome ORDER BY principal||':'||outcome)=ARRAY['compliance-a:ADMITTED','compliance-b:ADMITTED','viewer:ADMITTED','viewer:REJECTED'] FROM access_events WHERE resource='wallet-application:'||$1)
 AND (SELECT array_agg(DISTINCT principal||':'||outcome ORDER BY principal||':'||outcome)=ARRAY['compliance-a:OK','compliance-b:OK'] FROM access_events WHERE resource='wallet-application:'||$1||':1')
 AND NOT EXISTS (SELECT FROM access_events WHERE resource='wallet-application') AND EXISTS (SELECT FROM access_events WHERE resource='wallet-customers' AND outcome='OK')`, d.app)
}

// Whatever only the server knows about the state decides, not the page.
func TestWalletConsoleProvider(t *testing.T) {
	d := openDesk(t, "elsewhere")
	r := d.customers.reviews(t, d.walletTables, newInboxKeys())
	r.filed(t, d.app, 1)
	if at := d.one.opens(t, d.app); at.Status != "PENDING_KYC_VENDOR" || at.Steps[0].Status != "DONE" || !strings.HasPrefix(at.Steps[0].Applicant, "****") || strings.HasSuffix(at.Steps[0].Applicant, d.app) {
		t.Fatalf("%+v", at.Steps)
	}
	r.learn(t, r.take(t, kyc.Poll, d.app, 1), port.RejectedFinal, "", "REJECTED_KYC_VENDOR")
	at := d.one.opens(t, d.app)
	if !at.FinalRefusal || at.Released || !slices.Equal(at.Actions, []string{"RELEASE"}) {
		t.Fatalf("%+v", at)
	}
	before := d.facts(t)
	for _, action := range []kyc.Action{kyc.Approve, kyc.Resume, kyc.Reject, kyc.Suspend, kyc.Close, kyc.Retry} {
		d.one.decides(t, d.one.decision(t, action, d.app), kyc.Conflict)
	}
	if d.facts(t) != before {
		t.Fatal("somebody overruled the provider")
	}
	expect(t, d.b, "NOT EXISTS (SELECT FROM ops_commands)")

	ask := d.one.decision(t, kyc.Release, d.app)
	d.one.decides(t, ask, "")
	if got := d.two.decides(t, agreed(ask, "op-agree", "AGREE"), ""); got.Audit.OldValue != "REJECTED_KYC_VENDOR" || got.Audit.NewValue != "REJECTED_KYC_VENDOR" {
		t.Fatalf("%+v", got.Audit)
	}
	if at = d.one.opens(t, d.app); at.Status != "REJECTED_KYC_VENDOR" || !at.FinalRefusal || !at.Released || len(at.Actions) != 0 {
		t.Fatalf("%+v", at)
	}
	expect(t, d.b, "(SELECT (released_by,release_reference)=('compliance-b','CASE-8') FROM kyc_applications)")
	d.submit(t, "S2")
}

func TestWalletConsolePairs(t *testing.T) {
	d := openDesk(t, "elsewhere")
	d.one.decides(t, d.one.decision(t, kyc.Approve, d.app), "")
	d.opened(t)
	d.one.decides(t, d.one.decision(t, kyc.Suspend, d.app), "")
	expect(t, d.b, "(SELECT status='SUSPENDED' FROM wallet_accounts)")

	ask := d.one.decision(t, kyc.Resume, d.app)
	got := d.one.decides(t, ask, "")
	if got.Status != kyc.SecondWaits || got.Audit.NewValue != "SUSPENDED / SECOND_REVIEW_AWAITED" || got.Audit.Reason != kyc.SecondWaits {
		t.Fatalf("%s %+v", got.Status, got.Audit)
	}
	if again := d.one.decides(t, ask, ""); !reflect.DeepEqual(again, got) {
		t.Errorf("%+v", again)
	}
	// The second person sees who has asked, and not why.
	at := d.two.opens(t, d.app)
	if p := at.Reviews[0]; len(at.Reviews) != 1 || p.PairID != ask.OperationID || p.State != "PENDING" || p.ProposedBy != "compliance-a" || p.ReasonCode+p.Reference+p.DecidedBy != "" || p.DecidedAt != nil || at.Status != "SUSPENDED" {
		t.Fatalf("%+v", at.Reviews)
	}
	expect(t, d.b, "NOT EXISTS (SELECT FROM ops_receipts WHERE receipt::text LIKE '%CHECKED%' AND receipt::text LIKE '%RESUME%') AND (SELECT status='SUSPENDED' FROM wallet_accounts)")
	d.one.decides(t, agreed(ask, "op-self", "AGREE"), kyc.SamePerson)
	d.two.decides(t, d.two.decision(t, kyc.Resume, d.app), kyc.Awaited)
	other := agreed(ask, "op-other", "AGREE")
	other.PairID = "op-unknown"
	d.two.decides(t, other, kyc.Conflict)

	refused := d.two.decides(t, agreed(ask, "op-no", "REFUSE"), "")
	if refused.Status != kyc.SecondRefused || refused.Audit.NewValue != "SUSPENDED / "+kyc.SecondRefused {
		t.Fatalf("%s %+v", refused.Status, refused.Audit)
	}
	at = d.one.opens(t, d.app)
	if p := at.Reviews[0]; p.State != "REJECTED" || p.ReasonCode != "CHECKED" || p.DecidedBy != "compliance-b" || p.DecisionCode != "LOOKED" || p.DecisionReference != "CASE-8" || at.Status != "SUSPENDED" {
		t.Fatalf("%+v", at.Reviews)
	}
	d.two.decides(t, agreed(ask, "op-late", "AGREE"), kyc.Conflict)

	ask = d.one.decision(t, kyc.Resume, d.app)
	d.one.decides(t, ask, "")
	yes := agreed(ask, "op-yes", "AGREE")
	final := d.two.decides(t, yes, "")
	if final.Status != "APPLIED" || final.Audit.OldValue != "SUSPENDED" || final.Audit.NewValue != "ACTIVE" || final.Audit.Actor != "compliance-b" {
		t.Fatalf("%s %+v", final.Status, final.Audit)
	}
	if again := d.two.decides(t, yes, ""); !reflect.DeepEqual(again, final) {
		t.Errorf("%+v", again)
	}
	if first := d.one.decides(t, ask, ""); first.Status != kyc.SecondWaits {
		t.Errorf("the first receipt changed: %+v", first)
	}
	yes.Note = "Something else."
	d.two.decides(t, yes, "OPERATION_MISMATCH")
	expect(t, d.b, "(SELECT status='ACTIVE' FROM wallet_accounts) AND (SELECT count(*)=2 FROM kyc_paired_reviews) AND (SELECT count(*)=1 FROM kyc_review_events WHERE to_status='ACTIVE' AND from_status='SUSPENDED' AND paired_review IS NOT NULL)")

	// Both of them can be read now, one look at a time. While somebody waits for the
	// second person, nobody reads what the first one has written.
	notes := func(who *staff) (texts, places []string) {
		t.Helper()
		look := who.reads(t, ops.FieldView{OperationID: opNumbered(), ApplicationID: d.app, Version: "1", Section: "NOTES", Reference: "CASE-7"}, "")
		for _, x := range look.Disclosure.Fields {
			texts, places = append(texts, x.Value), append(places, x.Field)
		}
		return texts, places
	}
	texts, places := notes(d.two)
	if want := []string{"Synthetic remark.", "Synthetic remark.", "Synthetic remark.", "Second remark.", "Synthetic remark.", "Second remark."}; !slices.Equal(texts, want) || !strings.HasPrefix(places[1], "EVENT:") || places[4] != "REVIEW:"+ask.OperationID+":REASON" || places[5] != "REVIEW:"+ask.OperationID+":DECISION" {
		t.Error(texts, places)
	}
	expect(t, d.b, "NOT EXISTS (SELECT FROM ops_receipts WHERE receipt::text LIKE '%remark%') AND (SELECT count(*)=1 FROM kyc_field_views WHERE section='NOTES')")

	// Nobody has answered in a week.
	d.one.decides(t, d.one.decision(t, kyc.Suspend, d.app), "")
	ask = d.one.decision(t, kyc.Resume, d.app)
	d.one.decides(t, ask, "")
	if now, where := notes(d.two); len(now) != len(texts)+1 || strings.Contains(strings.Join(where, " "), ask.OperationID) { // The note of the suspension.
		t.Error(now, where)
	}
	d.past(t, "UPDATE kyc_paired_reviews SET created_at=created_at-interval '8 days' WHERE status='PENDING'")
	if at = d.two.opens(t, d.app); at.Reviews[0].State != "EXPIRED" && at.Reviews[len(at.Reviews)-1].State != "EXPIRED" {
		t.Errorf("%+v", at.Reviews)
	}
	late := agreed(ask, "op-old", "AGREE")
	if got = d.two.decides(t, late, ""); got.Status != kyc.SecondExpired {
		t.Fatal(got.Status)
	}
	// What came too late is not kept, so another note is the same decision here.
	late.Note = "Something else."
	if again := d.two.decides(t, late, ""); !reflect.DeepEqual(again, got) {
		t.Errorf("%+v", again)
	}
	late.ReasonCode = "OTHER"
	d.two.decides(t, late, "OPERATION_MISMATCH")
	expect(t, d.b, "(SELECT status='SUSPENDED' FROM wallet_accounts)")
}

// Two processes at the same time: one decision, and one answer to one number.
func TestWalletConsoleRaces(t *testing.T) {
	d := openDesk(t, "elsewhere")
	send := func(s *staff, c ops.WalletDecision, got *ops.Receipt) func() error {
		return func() error {
			out, err := s.send(t, ops.Request{Command: c})
			*got, _ = out.(ops.Receipt)
			return err
		}
	}
	var a, b ops.Receipt
	yes, no := d.one.decision(t, kyc.Approve, d.app), d.two.decision(t, kyc.Reject, d.app)
	won, lost := both(send(d.one, yes, &a), send(d.two, no, &b))
	if won != nil || consoleCode(lost) != kyc.Stale || (a.Audit == nil) == (b.Audit == nil) {
		t.Fatal(won, lost)
	}
	expect(t, d.b, "(SELECT count(*)=1 FROM kyc_review_events WHERE source='OPERATOR') AND (SELECT count(*)=1 FROM ops_commands JOIN ops_receipts r ON r.command_id=ops_commands.id WHERE action LIKE 'WALLET_KYC_%')")
	if a.Audit != nil {
		d.one.decides(t, d.one.decision(t, kyc.Close, d.app), "")
	}
	d.submit(t, "S2")
	same := d.one.decision(t, kyc.Approve, d.app)
	won, lost = both(send(d.one, same, &a), send(d.one, same, &b))
	if won != nil || lost != nil || !reflect.DeepEqual(a, b) || a.Audit == nil {
		t.Fatalf("%v %v %+v %+v", won, lost, a, b)
	}
	expect(t, d.b, "(SELECT count(*)=1 FROM kyc_review_events WHERE request_id=$1) AND (SELECT count(*)=1 FROM ops_commands WHERE operation_id=$1)", same.OperationID)
}

// someoneWaits says whether a session waits for this one. The list of locks is as of
// now, while the list of sessions stays the same within a transaction.
const someoneWaits = "SELECT EXISTS(SELECT FROM pg_locks WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))"

// waitsFor returns once a session waits for a lock, as the query tells. Whoever has
// ended, and says so, will not.
func waitsFor(t *testing.T, tx pgx.Tx, ended chan error, query string, args ...any) error {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		var waits bool
		if err := tx.QueryRow(t.Context(), query, args...).Scan(&waits); err != nil || waits {
			return err
		}
		if len(ended) > 0 || time.Now().After(end) {
			return errors.New("nobody waits")
		}
	}
}

// A payment of the customer holds the account and wants the application, while the
// decision has the application and wants the account. The database ends one of
// them. The decision comes again, with everything that it has to check.
//
// Whoever waits first may look for a circle before there is one, and would not look
// again. So the decision is stopped before the account until the payment waits. It
// then closes the circle itself, and it alone looks for one: the payment would take
// ten minutes. That the payment goes through says who was ended.
func TestWalletConsoleDeadlock(t *testing.T) {
	for name, revoked := range map[string]bool{"goes on": false, "without the right": true} {
		t.Run(name, func(t *testing.T) {
			d := openDesk(t, "elsewhere")
			d.one.decides(t, d.one.decision(t, kyc.Approve, d.app), "")
			d.opened(t)
			c := d.one.decision(t, kyc.Suspend, d.app)
			before := d.facts(t)
			result, paid := make(chan error, 1), make(chan error, 1)
			var got any
			requireOK(t, pgx.BeginFunc(t.Context(), d.a, func(payment pgx.Tx) error {
				if _, err := payment.Exec(t.Context(), "SET LOCAL deadlock_timeout='10min'; SELECT 1 FROM wallet_accounts WHERE wallet_account_id='w1' FOR UPDATE"); err != nil {
					return err
				}
				if err := pgx.BeginFunc(t.Context(), d.b, func(gate pgx.Tx) error {
					// This stops whoever changes an account, and not who only holds one.
					if _, err := gate.Exec(t.Context(), "LOCK TABLE wallet_accounts IN SHARE MODE"); err != nil {
						return err
					}
					go func() {
						var err error
						got, err = d.one.send(t, ops.Request{Command: c})
						result <- err
					}()
					if err := waitsFor(t, gate, result, someoneWaits); err != nil {
						return err
					}
					payer := payment.Conn().PgConn().PID()
					go func() {
						_, err := payment.Exec(t.Context(), "SELECT 1 FROM kyc_applications WHERE application_id=$1 FOR UPDATE", d.app)
						paid <- err
					}()
					return waitsFor(t, gate, paid, "SELECT cardinality(pg_blocking_pids($1::integer))>0", int64(payer))
				}); err != nil {
					return err
				}
				err := <-paid
				if err == nil && revoked {
					_, err = payment.Exec(t.Context(), "DELETE FROM access_sessions WHERE principal='compliance-a'")
				}
				return err
			}))
			err := <-result
			if revoked {
				if consoleCode(err) != "LOGIN" || got != nil || d.facts(t) != before {
					t.Fatal("decided without a session", err)
				}
				expect(t, d.b, "NOT EXISTS (SELECT FROM ops_commands WHERE operation_id=$1)", c.OperationID)
				return
			}
			if err != nil || got.(ops.Receipt).Audit.NewValue != "SUSPENDED" {
				t.Fatal(err, got)
			}
			expect(t, d.b, "(SELECT count(*)=1 FROM kyc_review_events WHERE request_id=$1) AND (SELECT count(*)=1 FROM ops_commands WHERE operation_id=$1) AND (SELECT status='SUSPENDED' FROM wallet_accounts) AND (SELECT status='SUSPENDED' FROM kyc_applications)", c.OperationID)
		})
	}
}

// Without keys the list still tells who waits, and an account can still be stopped.
func TestWalletConsoleKeys(t *testing.T) {
	d := openDesk(t, "elsewhere")
	d.one.decides(t, d.one.decision(t, kyc.Approve, d.app), "")
	d.opened(t)
	bare, late := *d.one, *d.one
	bare.store, late.store = d.console(t), d.console(t, 2)
	for name, x := range map[string]struct {
		s    *staff
		want string
	}{"no keys": {&bare, "LOCKED"}, "other keys": {&late, "UNREADABLE"}} {
		page, at := x.s.list(t, ops.Query{}), x.s.opens(t, d.app)
		if row := page.Items[0]; row.Content != x.want || row.Name != "" || row.Email != "o***@example.test" || row.Status != "ACTIVE" {
			t.Errorf("%s: %+v", name, row)
		}
		if at.Content != x.want || len(at.Fields) != 0 || at.Fields == nil || len(at.Papers) == 0 || !slices.Equal(at.Actions, []string{"SUSPEND"}) {
			t.Errorf("%s: %+v", name, at)
		}
	}
	c := bare.decision(t, kyc.Suspend, d.app)
	bare.decides(t, c, kyc.Unopened) // Nobody could seal the note.
	c.Note = ""
	bare.decides(t, c, "")
	c = bare.decision(t, kyc.Resume, d.app)
	bare.decides(t, c, kyc.Unopened)
	expect(t, d.b, "(SELECT status='SUSPENDED' FROM kyc_applications) AND NOT EXISTS (SELECT FROM kyc_paired_reviews)")

	// The wallet changes its key. The staff who have both read on, before and after.
	next := *d.one
	next.store = d.console(t, 2, 1)
	ask := next.decision(t, kyc.Resume, d.app)
	next.decides(t, ask, "")
	expect(t, d.b, "(SELECT reason_key_version=2 FROM kyc_paired_reviews)")
	rekeying := openCustomers(t, d.a, walletKey(2), walletKey(1))
	_, err := rekeying.store.Rekey(t.Context(), postgres.New(d.b), "owner", "CASE-9")
	requireOK(t, err)
	if at := late.opens(t, d.app); at.Content != "SHOWN" || at.Email != "o***@example.test" {
		t.Errorf("%+v", at)
	}
	if again := next.decides(t, ask, ""); again.Status != kyc.SecondWaits {
		t.Error(again.Status)
	}
}

func TestWalletConsoleList(t *testing.T) {
	d := openTables(t, "00044_hedge_endings")
	for i := 1; i <= 5; i++ {
		d.run(t, kycApplies(fmt.Sprintf("app%d", i), fmt.Sprintf("u%d", i))...)
	}
	d.run(t, strings.ReplaceAll(walletAuthUser, "UID", "u6"), strings.ReplaceAll(walletAuthUser, "UID", "u7"), kycDraft+"'app7','u7','BUSINESS',~u7~,1,3)")
	d.run(t, kycRefuse("app2", 1))
	d.run(t, kycPath("app3", 1, "ACTIVE")...)
	d.run(t, "INSERT INTO wallet_accounts(entity_id,wallet_account_id,uid,legal_party_id) VALUES('issuer','w3','u3','party3'),('issuer','w4','u4','party4')", "UPDATE wallet_accounts SET status='ACTIVE' WHERE uid='u3'",
		"INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope) VALUES('issuer','wallet:w3','CLIENT','w3','wallet_available','USD','WALLET')")
	d.past(t, "UPDATE ledger_accounts SET balance=-1250.50 WHERE account_key='wallet:w3'")
	// u4 and u5 came at the same moment.
	for i, uid := range []string{"u1", "u2", "u3", "u4", "u5", "u6", "u7"} {
		d.past(t, fmt.Sprintf("UPDATE wallet_users SET registered_at='2026-12-0%dT00:00:00Z' WHERE uid='%s'", max(1, []int{1, 2, 3, 4, 4, 6, 7}[i]), uid))
	}
	store := d.console(t, 1)
	rich, poor := d.staff(t, store, "rich", id.OpsReader, id.WalletCustomers, "BALANCE_READ"), d.staff(t, store, "poor", id.OpsReader, id.WalletCustomers)
	// The page reads the same sample. Who has only registered has nothing, and a draft
	// has its number and its kind already.
	var sample struct{ Customers ops.WalletCustomerPage }
	raw, err := os.ReadFile("../../../web/test/fixtures/wallet-review.json")
	requireOK(t, err)
	requireOK(t, json.Unmarshal(raw, &sample))
	shape := func(x ops.WalletCustomer) ops.WalletCustomer {
		for _, own := range []*string{&x.UID, &x.ApplicationID, &x.Email, &x.RegisteredAt} {
			if *own != "" {
				*own = "given"
			}
		}
		return x
	}
	for uid, like := range map[string]string{"u6": "SYNTHETICUID0003", "u7": "SYNTHETICUID0004"} {
		i := slices.IndexFunc(sample.Customers.Items, func(x ops.WalletCustomer) bool { return x.UID == like })
		if got := poor.list(t, ops.Query{Search: uid}).Items[0]; i < 0 || !reflect.DeepEqual(shape(got), shape(sample.Customers.Items[i])) {
			t.Errorf("%s is not like %s: %+v", uid, like, got)
		}
	}
	uids := func(page ops.WalletCustomerPage) string {
		var out []string
		for _, x := range page.Items {
			out = append(out, x.UID)
		}
		return strings.Join(out, " ")
	}
	for name, x := range map[string]struct {
		q    ops.Query
		want string
	}{
		"all": {ops.Query{}, "u7 u6 u5 u4 u3 u2 u1"}, "nothing sent": {ops.Query{Status: "UNSUBMITTED"}, "u7 u6"}, "waiting": {ops.Query{Status: "PENDING"}, "u5 u4 u1"}, "accepted": {ops.Query{Status: "APPROVED"}, "u3"},
		"refused": {ops.Query{Status: "REJECTED"}, "u2"}, "other": {ops.Query{Status: "OTHER"}, ""}, "companies": {ops.Query{Kind: "BUSINESS"}, "u7"}, "people": {ops.Query{Kind: "INDIVIDUAL"}, "u5 u4 u3 u2 u1"},
		"by number": {ops.Query{Search: "u4"}, "u4"}, "by application": {ops.Query{Search: "app2"}, "u2"}, "part of a number": {ops.Query{Search: "app"}, ""},
		"from": {ops.Query{From: "2026-12-04T00:00:00.000Z"}, "u7 u6 u5 u4"}, "until": {ops.Query{Until: "2026-12-04T00:00:00.000Z"}, "u3 u2 u1"}, "together": {ops.Query{Status: "PENDING", From: "2026-12-02T00:00:00.000Z", Kind: "INDIVIDUAL"}, "u5 u4"},
	} {
		if got := uids(poor.list(t, x.q)); got != x.want {
			t.Errorf("%s: %q", name, got)
		}
	}
	var pages []string
	for q := (ops.Query{Limit: 3}); ; {
		page := poor.list(t, q)
		pages = append(pages, uids(page))
		if q.Cursor = page.NextCursor; q.Cursor == "" {
			break
		}
	}
	if !slices.Equal(pages, []string{"u7 u6 u5", "u4 u3 u2", "u1"}) {
		t.Error(pages)
	}
	next := poor.list(t, ops.Query{Limit: 3}).NextCursor
	rich.asks(t, ops.Request{Query: ops.Query{Resource: "wallet-customers", Limit: 3, Cursor: next}}, "INVALID_CONFIG")
	balances := func(s *staff) (out []string) {
		for _, x := range s.list(t, ops.Query{From: "2026-12-03T00:00:00.000Z", Until: "2026-12-05T00:00:00.000Z"}).Items {
			if x.Balance == nil {
				out = append(out, "-")
			} else {
				out = append(out, *x.Balance)
			}
		}
		return out
	}
	if got := balances(rich); !slices.Equal(got, []string{"-", "0", "1250.5"}) {
		t.Error("another balance", got)
	}
	if got := balances(poor); !slices.Equal(got, []string{"-", "-", "-"}) {
		t.Error("a balance for somebody without the right", got)
	}
	// A renewal says nothing about where the customer stands.
	d.run(t, strings.Replace(kycSubmit, "schema_version)", "schema_version,purpose)", 1)+"'app3',2,'u3','INDIVIDUAL','sub2',1,#c#,1,~p~,1,0,1,3,'RENEWAL');"+kycBind+"'app3',2,'u3',@u3doc@)"+kycFirst("app3", 2, "u3"))
	if got := poor.list(t, ops.Query{Search: "u3"}).Items[0]; got.Status != "ACTIVE" || got.Version != "1" {
		t.Errorf("%+v", got)
	}
}
