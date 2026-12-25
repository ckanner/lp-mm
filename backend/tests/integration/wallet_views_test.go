//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/rand"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
	"github.com/ckanner/lp-mm/backend/internal/ports/preview"
)

func (s *staff) reads(t *testing.T, c ops.FieldView, want string) ops.FieldLook {
	t.Helper()
	got, _ := s.asks(t, ops.Request{Command: c}, want).(ops.FieldLook)
	return got
}

func (s *staff) sees(t *testing.T, c ops.PaperView, want string) ops.PaperLook {
	t.Helper()
	got, _ := s.asks(t, ops.Request{Command: c}, want).(ops.PaperLook)
	return got
}

func opNumbered() string { return "op-" + strings.ToLower(rand.Text()) }

// The answers of a section in full, for one look, with a record of who and why but
// not of what.
func TestWalletFieldViews(t *testing.T) {
	logs := new(bytes.Buffer)
	usual := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(usual) })
	for _, name := range []string{"elsewhere", "company"} {
		d := openDesk(t, name)
		form, _ := complete(t, name)
		all, _ := private(t, name)
		at := d.one.opens(t, d.app)
		looks := 0
		check := func(owner string, fields []ops.WalletField, plain map[string]string) {
			t.Helper()
			done := map[string]bool{"": true}
			for _, f := range fields {
				if done[f.Section] {
					continue
				}
				done[f.Section] = true
				in := ops.FieldView{OperationID: opNumbered(), ApplicationID: d.app, Version: at.Version, OwnerID: owner, Section: f.Section, Reference: "CASE-7"}
				got := d.one.reads(t, in, "")
				if looks++; got.Disclosure == nil || got.Disclosure.Section != f.Section || got.Disclosure.OwnerID != owner || len(got.Disclosure.Fields) == 0 {
					t.Fatalf("%+v", got)
				}
				for _, x := range got.Disclosure.Fields {
					i := slices.IndexFunc(fields, func(m ops.WalletField) bool { return m.Field == x.Field })
					if x.Value != plain[x.Field] || i < 0 || fields[i].Section != f.Section || x.Value != "" && fields[i].Value == x.Value {
						t.Errorf("%s: %+v", f.Section, x)
					}
				}
				if a := got.Receipt.Audit; a.Section != "wallet" || a.Kind != "WALLET_VIEW_FIELDS" || a.ResourceID != d.app || a.Version != at.Version || a.NewValue != strings.TrimSpace(f.Section+" "+owner) || a.OldValue != "" || a.Reason != "CASE-7" {
					t.Errorf("%+v", a)
				}
				if again := d.one.reads(t, in, ""); again.Disclosure != nil || !reflect.DeepEqual(again.Receipt, got.Receipt) {
					t.Errorf("%+v", again)
				}
				in.Reference = "CASE-8"
				d.one.reads(t, in, "OPERATION_MISMATCH")
			}
		}
		check("", at.Fields, form.Form.Fields)
		for _, o := range at.Owners {
			i := slices.IndexFunc(form.Form.Owners, func(x kyc.Owner) bool { return x.ID == o.OwnerID })
			check(o.OwnerID, o.Fields, form.Form.Owners[i].Fields)
		}
		if name == "company" && len(at.Owners) == 0 || looks < 3 {
			t.Fatal("nothing to look at", looks)
		}
		expect(t, d.b, "(SELECT count(*)=$1 AND bool_and((viewer,purpose,reference,application_id,version)=('compliance-a','INITIAL_REVIEW','CASE-7',$2,1)) FROM kyc_field_views)", looks, d.app)

		before := d.facts(t)
		for want, change := range map[string]func(*ops.FieldView){
			"NOT_FOUND":      func(c *ops.FieldView) { c.Section = "NOTHING" },
			"NOT_FOUND ":     func(c *ops.FieldView) { c.ApplicationID = "other" },
			"NOT_FOUND  ":    func(c *ops.FieldView) { c.Version = "2" },
			"NOT_FOUND   ":   func(c *ops.FieldView) { c.OwnerID = "other" },
			"INVALID_CONFIG": func(c *ops.FieldView) { c.Reference = "" },
		} {
			c := ops.FieldView{OperationID: opNumbered(), ApplicationID: d.app, Version: "1", Section: at.Fields[slices.IndexFunc(at.Fields, func(f ops.WalletField) bool { return f.Section != "" })].Section, Reference: "CASE-7"}
			change(&c)
			d.one.reads(t, c, strings.TrimSpace(want))
		}
		c := ops.FieldView{OperationID: opNumbered(), ApplicationID: d.app, Version: "1", Section: "ADDRESS", Reference: "CASE-7"}
		d.viewer.reads(t, c, "DENIED")
		keyless := *d.one
		keyless.store = d.console(t)
		keyless.reads(t, c, kyc.Unopened)
		if d.facts(t) != before {
			t.Error("a refusal left something behind")
		}
		var stored string
		requireOK(t, d.b.QueryRow(t.Context(), "SELECT concat((SELECT string_agg(r::text,' ') FROM ops_receipts r),(SELECT string_agg(c::text,' ') FROM ops_commands c),(SELECT string_agg(e::text,' ') FROM access_events e),(SELECT string_agg(v::text,' ') FROM kyc_field_views v))").Scan(&stored))
		for _, text := range all {
			if strings.Contains(stored, text) || strings.Contains(logs.String(), text) {
				t.Error("the common records contain an answer")
			}
		}
	}
}

type draws func(preview.Sheet) (preview.Picture, error)

func (d draws) Draw(_ context.Context, in preview.Sheet) (preview.Picture, error) { return d(in) }

// From the record through the store to the picture. A page counts only once it was
// drawn, and the record of that is there before anybody gets it.
func TestWalletPage(t *testing.T) {
	d := openDesk(t, "elsewhere")
	paper := d.one.opens(t, d.app).Papers[0]
	var sheet preview.Sheet
	var broken error
	var reported []string
	viewer := &kyc.Viewer{Entity: "issuer", Files: d.papers.files, Turn: make(chan struct{}, 1), Wait: time.Second, Timeout: 5 * time.Second, Now: time.Now,
		Drawer: draws(func(in preview.Sheet) (preview.Picture, error) {
			sheet = in
			sheet.Body = bytes.Clone(in.Body)
			return preview.Picture{PNG: []byte("marked"), Pages: 1}, broken
		}),
		Shown: func(ctx context.Context, view int64, pages int) error {
			return d.one.store.PaperShown(ctx, "issuer", view, pages)
		},
		Report: func(_ context.Context, code, operation string) { reported = append(reported, code+" "+operation) }}
	run := ops.WithPages(d.one.store.RunOperations, viewer, time.Now)
	ask := func(want string) (ops.PaperView, any) {
		t.Helper()
		c := ops.PaperView{OperationID: opNumbered(), ApplicationID: d.app, Version: "1", AttachmentID: paper.AttachmentID, Page: "1", Reference: "CASE-7"}
		r := d.one.request
		r.RequestID = rand.Text()
		got, err := run(t.Context(), r, d.one.Rules, d.one.ticket, ops.Request{Command: c})
		if consoleCode(err) != want || err != nil && got != nil {
			t.Fatalf("want %q, got %v", want, err)
		}
		return c, got
	}
	shown := func(looks, pages int) {
		t.Helper()
		expect(t, d.b, "(SELECT (count(*),count(pages))::text=($1::int,$2::int)::text FROM kyc_attachment_views)", looks, pages)
		if got := slices.Contains(d.one.opens(t, d.app).Unseen, paper.AttachmentID); got != (pages == 0) {
			t.Error("unseen", got)
		}
	}
	broken = preview.Refused("ENCRYPTED")
	c, _ := ask(kyc.DocumentLocked)
	shown(1, 0)
	broken = nil
	var object string
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT object_key FROM kyc_attachments WHERE attachment_id=$1", paper.AttachmentID).Scan(&object))
	sealed, err := d.papers.files.Get(t.Context(), docstore.Clean, object)
	requireOK(t, err)
	replace := func(body []byte) {
		t.Helper()
		requireOK(t, d.papers.files.Delete(t.Context(), docstore.Clean, object))
		if body != nil {
			requireOK(t, d.papers.files.Put(t.Context(), docstore.Clean, object, body))
		}
	}
	replace(nil)
	gone, _ := ask(kyc.DocumentAway)
	altered := bytes.Clone(sealed)
	altered[len(altered)-1] ^= 1
	replace(altered)
	other, _ := ask(kyc.DocumentAway)
	shown(3, 0)
	if want := []string{"DOCUMENT_ENCRYPTED " + c.OperationID, "DOCUMENT_UNAVAILABLE " + gone.OperationID, "DOCUMENT_UNAVAILABLE " + other.OperationID}; !slices.Equal(reported, want) {
		t.Error(reported)
	}
	replace(sealed)
	last, got := ask("")
	page, _ := got.(ops.PaperPage)
	if string(page.PNG) != "marked" || page.Pages != 1 || page.ExpiresAt == "" {
		t.Errorf("%+v", got)
	}
	if !bytes.HasPrefix(sheet.Body, []byte("%PDF-1.7")) || sheet.Kind != paper.MediaType || sheet.Page != 1 || sheet.Staff != "compliance-a" || sheet.Operation != last.OperationID {
		t.Error("another sheet")
	}
	shown(4, 1)
	expect(t, d.b, "(SELECT request_id=$1 FROM kyc_attachment_views WHERE pages=1)", last.OperationID)
}

// The key of a document leaves with a record, and only a page that was drawn counts.
func TestWalletPaperViews(t *testing.T) {
	d := openDesk(t, "elsewhere")
	at := d.one.opens(t, d.app)
	paper := at.Papers[0]
	ask := func(page string) ops.PaperView {
		return ops.PaperView{OperationID: opNumbered(), ApplicationID: d.app, Version: "1", AttachmentID: paper.AttachmentID, Page: page, Reference: "CASE-7"}
	}
	unseen := func(want bool) {
		t.Helper()
		if got := slices.Contains(d.one.opens(t, d.app).Unseen, paper.AttachmentID); got != want {
			t.Errorf("unseen: %v", got)
		}
	}
	c := ask("1")
	got := d.one.sees(t, c, "")
	if p := got.Paper; p == nil || p.UID != d.me.UID || p.ID != paper.AttachmentID || p.Slot != paper.Slot || p.MediaType != paper.MediaType || p.Object == "" || len(p.Key.Reveal()) == 0 {
		t.Fatal("not the document")
	}
	if a := got.Receipt.Audit; a.Kind != "WALLET_VIEW_PAPER" || a.ResourceID != d.app || a.NewValue != paper.AttachmentID+":1" || a.Version != "1" || a.Reason != "CASE-7" {
		t.Errorf("%+v", a)
	}
	if again := d.one.sees(t, c, ""); again.Paper != nil || again.View != 0 || !reflect.DeepEqual(again.Receipt, got.Receipt) {
		t.Error("the key left twice")
	}
	unseen(true)
	if err := d.one.store.PaperShown(t.Context(), "other", got.View, 1); consoleCode(err) != "CONFLICT" {
		t.Error("shown elsewhere", err)
	}
	// One page of two is not the document, however often somebody looks at it.
	for _, view := range []int64{got.View, d.one.sees(t, ask("1"), "").View} {
		requireOK(t, d.one.store.PaperShown(t.Context(), "issuer", view, 2))
		unseen(true)
	}
	if err := d.one.store.PaperShown(t.Context(), "issuer", got.View, 2); consoleCode(err) != "CONFLICT" {
		t.Error("shown twice", err)
	}
	if err := d.one.store.PaperShown(t.Context(), "issuer", d.one.sees(t, ask("3"), "").View, 2); err == nil {
		t.Error("a page behind the last")
	}
	unseen(true)
	requireOK(t, d.one.store.PaperShown(t.Context(), "issuer", d.one.sees(t, ask("2"), "").View, 2))
	unseen(false)
	// It counts for this version and this purpose.
	for change, back := range map[string]string{"version=2": "version=1", "purpose='RECHECK'": "purpose='INITIAL_REVIEW'"} {
		d.past(t, "UPDATE kyc_attachment_views SET "+change)
		unseen(true)
		d.past(t, "UPDATE kyc_attachment_views SET "+back)
		unseen(false)
	}
	expect(t, d.b, "(SELECT array_agg((viewer,purpose,reference,application_id,version,page,pages)::text ORDER BY view_id)=ARRAY[('compliance-a','INITIAL_REVIEW','CASE-7',$1::text,1,1,2)::text,('compliance-a','INITIAL_REVIEW','CASE-7',$1::text,1,1,2)::text,('compliance-a','INITIAL_REVIEW','CASE-7',$1::text,1,3,NULL)::text,('compliance-a','INITIAL_REVIEW','CASE-7',$1::text,1,2,2)::text] FROM kyc_attachment_views)", d.app)

	before := d.facts(t)
	other := ask("1")
	other.AttachmentID = numbered("nothing")
	d.one.sees(t, other, "NOT_FOUND")
	other = ask("1")
	other.Version = "2"
	d.one.sees(t, other, "NOT_FOUND")
	d.one.sees(t, ask("0"), "INVALID_CONFIG")
	d.viewer.sees(t, ask("1"), "DENIED")
	closed := *d.one
	closed.store = d.consoleWith(t, func(r *postgres.Reviewing) { r.Preview = false }, 1)
	closed.sees(t, ask("1"), kyc.NoPreview)
	closed.store = d.console(t)
	closed.sees(t, ask("1"), kyc.Unopened)
	if d.facts(t) != before {
		t.Error("a refusal left something behind")
	}

	// Afterwards it is another purpose, and says nothing about the approval.
	d.one.decides(t, d.one.decision(t, kyc.Approve, d.app), "")
	d.one.sees(t, ask("1"), "")
	expect(t, d.b, "(SELECT purpose='RECHECK' FROM kyc_attachment_views ORDER BY view_id DESC LIMIT 1)")
	d.past(t, "UPDATE kyc_attachments SET detached_at=now(),deleted_at=now(),purged_at=now()")
	d.one.sees(t, ask("1"), ops.RecoveryUnchecked)
}

// For a recovery there are two documents to open, that of the request and the one
// that it is compared with.
func TestWalletRecoveryViews(t *testing.T) {
	d := openDesk(t, "elsewhere")
	d.one.decides(t, d.one.decision(t, kyc.Approve, d.app), "")
	d.opened(t)
	d.loses(t, "r1", d.me.UID, true)
	d.past(t, "DELETE FROM kyc_attachment_views WHERE recovery_id='r1'")
	at := d.one.recovery(t, "r1")
	if len(at.Unseen) != len(at.Enrolled)+1 || at.Blocked != ops.RecoveryUnseen || len(at.Enrolled) == 0 {
		t.Fatalf("%+v", at)
	}
	ask := func(paper string) ops.PaperView {
		return ops.PaperView{OperationID: opNumbered(), RecoveryID: "r1", AttachmentID: paper, Page: "1", Reference: "CASE-9"}
	}
	// This one was made up for the test and does not open.
	d.one.sees(t, ask(numbered("r1")), kyc.Unopened)
	for _, p := range at.Enrolled {
		got := d.one.sees(t, ask(p.AttachmentID), "")
		if a := got.Receipt.Audit; a.ResourceID != "r1" || a.NewValue != p.AttachmentID+":1" || a.Version != "" {
			t.Errorf("%+v", a)
		}
		requireOK(t, d.one.store.PaperShown(t.Context(), "issuer", got.View, 1))
	}
	expect(t, d.b, "(SELECT count(*)=$1 AND bool_and((purpose,application_id,version,recovery_id)=('RECOVERY_REVIEW',$2,1,'r1')) FROM kyc_attachment_views WHERE recovery_id IS NOT NULL)", len(at.Enrolled), d.app)
	if at = d.one.recovery(t, "r1"); !slices.Equal(at.Unseen, []string{numbered("r1")}) || at.Blocked != ops.RecoveryUnseen {
		t.Errorf("%+v", at)
	}
	for _, p := range d.one.opens(t, d.app).Papers {
		if !slices.ContainsFunc(at.Enrolled, func(e ops.WalletPaper) bool { return e.AttachmentID == p.AttachmentID }) {
			d.one.sees(t, ask(p.AttachmentID), "NOT_FOUND")
		}
	}
	none := ask(at.Enrolled[0].AttachmentID)
	none.RecoveryID = "r2"
	d.one.sees(t, none, "NOT_FOUND")
	d.one.says(t, verdict("r1", "REFUSE", "blurred"), "")
	d.one.sees(t, ask(at.Enrolled[0].AttachmentID), kyc.Conflict)
}

// So many looks within an hour and a day, whatever somebody looks at.
func TestWalletViewLimits(t *testing.T) {
	d := openDesk(t, "elsewhere")
	set := func(hour, day int64) {
		store := d.consoleWith(t, func(r *postgres.Reviewing) { r.Views = kyc.ViewRules{Hour: hour, Day: day} }, 1)
		d.one.store, d.two.store = store, store
	}
	set(2, 3)
	at := d.one.opens(t, d.app)
	fields := func() ops.FieldView {
		return ops.FieldView{OperationID: opNumbered(), ApplicationID: d.app, Version: "1", Section: "ADDRESS", Reference: "CASE-7"}
	}
	paper := func(page string) ops.PaperView {
		return ops.PaperView{OperationID: opNumbered(), ApplicationID: d.app, Version: "1", AttachmentID: at.Papers[0].AttachmentID, Page: page, Reference: "CASE-7"}
	}
	first := fields()
	d.one.reads(t, first, "")
	for _, page := range []string{"1", "2", "3"} { // Three pages are one look.
		requireOK(t, d.one.store.PaperShown(t.Context(), "issuer", d.one.sees(t, paper(page), "").View, 3))
	}
	before := d.facts(t)
	d.one.reads(t, fields(), kyc.ManyViews)
	d.one.sees(t, paper("2"), kyc.ManyViews)
	if d.facts(t) != before {
		t.Error("a refusal left something behind")
	}
	// The receipt is no look, and somebody else has his own.
	if again := d.one.reads(t, first, ""); again.Disclosure != nil {
		t.Error("the answers again")
	}
	d.two.reads(t, fields(), "")
	ages := func(by string) {
		t.Helper()
		for _, table := range []string{"kyc_field_views", "kyc_attachment_views"} {
			d.past(t, "UPDATE "+table+" SET created_at=created_at-interval '"+by+"'")
		}
	}
	ages("61 minutes")
	set(1, 3)
	d.one.reads(t, fields(), "")
	set(2, 3)
	d.one.reads(t, fields(), kyc.ManyViews)
	ages("23 hours")
	set(2, 2)
	d.one.reads(t, fields(), "")
	// Nothing came of these. For a moment they count, because they still may.
	d.past(t, "DELETE FROM kyc_field_views")
	set(1, 1)
	slow := d.one.sees(t, paper("1"), "").View
	d.one.sees(t, paper("1"), kyc.ManyViews)
	next := paper("1")
	next.AttachmentID = at.Papers[1].AttachmentID // Another document is another look.
	d.one.sees(t, next, kyc.ManyViews)
	ages("61 seconds")
	if err := d.one.store.PaperShown(t.Context(), "issuer", slow, 3); consoleCode(err) != "CONFLICT" { // Or this page would be seen and not counted.
		t.Error("drawn after its minute", err)
	}
	d.one.sees(t, paper("1"), "")

	// Two at once do not both get the last one. One session does one thing after the
	// other anyway, so the same person has two. Nobody commits before both have come
	// as far as they get.
	d.past(t, "DELETE FROM kyc_attachment_views")
	d.past(t, "UPDATE access_users SET last_step=0") // The same code once more.
	again := *d.one
	again.ticket = d.one.login(t)
	gate, err := d.a.Begin(t.Context())
	requireOK(t, err)
	_, err = gate.Exec(t.Context(), "LOCK TABLE ops_receipts IN SHARE MODE")
	requireOK(t, err)
	results := make(chan error, 2)
	for _, s := range []*staff{d.one, &again} {
		go func() {
			_, err := s.send(t, ops.Request{Command: fields()})
			results <- err
		}()
	}
	for waiting := false; !waiting; time.Sleep(5 * time.Millisecond) {
		requireOK(t, d.b.QueryRow(t.Context(), `WITH RECURSIVE held(pid) AS (SELECT $1::int UNION SELECT a.pid FROM held h JOIN pg_stat_activity a ON h.pid=ANY(pg_blocking_pids(a.pid)))
			SELECT count(*)=3 FROM held`, int32(gate.Conn().PgConn().PID())).Scan(&waiting))
	}
	requireOK(t, gate.Rollback(t.Context()))
	if codes := []string{consoleCode(<-results), consoleCode(<-results)}; !slices.Contains(codes, "") || !slices.Contains(codes, kyc.ManyViews) {
		t.Error("looks at once:", codes)
	}
	d.staff(t, d.one.store, "compliance-c", id.Operator, id.WalletCompliance).reads(t, fields(), "")
}
