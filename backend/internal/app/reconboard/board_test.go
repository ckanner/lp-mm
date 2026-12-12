package reconboard

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

func TestCommandsAndScope(t *testing.T) {
	x := BankEntry{OperationID: "recon-1", Batch: "B-11", Account: "bank_wire", Asset: "USD", Day: "2026-01-01", AsOf: "2026-01-01T00:00:00.123456Z", ExpectedVersion: "0", Amount: "0.00", Proof: "bank-1", Reason: "statement"}
	a, e := Prepare("issuer", x)
	if e != nil || a.Action() != EnterBank || a.ReadGrant() != Read || a.Entity() != "issuer" || a.Run() != 11 || a.Expected() != 0 || a.Journal() != 0 || a.CommandID() != x.OperationID || a.Reason() != x.Reason || len(a.Fingerprint()) != 64 || a.Command().(BankEntry).Amount != "0" || (Prepared{}).CommandID() != "" {
		t.Fatal(a, e)
	}
	x.Amount = "-1.00"
	if overdraft, e := Prepare("issuer", x); e != nil || overdraft.Command().(BankEntry).Amount != "-1" {
		t.Fatal("incorrect negative bank observation")
	}
	x.Amount = "0"
	same, _ := Prepare("issuer", x)
	if same.Fingerprint() != a.Fingerprint() {
		t.Fatal("noncanonical zero")
	}
	for _, change := range []func(*BankEntry){
		func(y *BankEntry) { y.Batch = "B-01" }, func(y *BankEntry) { y.AsOf = "2026-01-01T00:00:00.123Z" }, func(y *BankEntry) { y.Amount = "0.001" },
		func(y *BankEntry) { y.Proof = "invalid#" }, func(y *BankEntry) { y.Amount = "-0.00" }, func(y *BankEntry) { y.Asset = "BTC" },
		func(y *BankEntry) { y.Amount = "0.0"; y.Asset = "JPY" }, func(y *BankEntry) { y.Day = "2026-02-29" }, func(y *BankEntry) { y.ExpectedVersion = "01" },
		func(y *BankEntry) { y.Account = "" }, func(y *BankEntry) { y.OperationID = "?" }, func(y *BankEntry) { y.Reason = "\u200b" }, func(y *BankEntry) { y.Reason = strings.Repeat("a", 121) },
	} {
		bad := x
		change(&bad)
		if _, e := Prepare("issuer", bad); !errors.Is(e, ErrInvalid) {
			t.Fatal(bad, e)
		}
	}
	y := Verification{OperationID: "resolve", Batch: x.Batch, FindingID: "K-11-3", Reason: "correction", Proof: "evidence-1", JournalID: "J-CASH-8", ExpectedVersion: "2"}
	b, e := Prepare("issuer", y)
	if e != nil || b.Action() != Verify || b.Journal() != 8 || b.CommandID() != y.OperationID || b.Expected() != 2 || b.Fingerprint() == a.Fingerprint() {
		t.Fatal(b, e)
	}
	for _, id := range []string{"K-111-3", "K-11-0", "X-11-3", "K-11-3/child", "D-11-01"} {
		y.FindingID = id
		if _, e := Prepare("issuer", y); !errors.Is(e, ErrInvalid) {
			t.Fatal(id)
		}
	}
	y.FindingID = "D-11-2"
	y.JournalID = "J-CASH-09"
	if _, e := Prepare("issuer", y); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	y.JournalID = ""
	if _, e := Prepare("issuer", y); e != nil {
		t.Fatal(e)
	}
	if _, e := Prepare("issuer", nil); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	s := SignedScope{Entity: "issuer", Verifier: "finance", Zone: "UTC", Day: x.Day, Proof: "scope", NoBanks: true}
	if !s.Valid() {
		t.Fatal(s)
	}
	s.Zone = "Local"
	if s.Valid() {
		t.Fatal(s)
	}
	s.Zone = "UTC"
	s.NoBanks = false
	if s.Valid() {
		t.Fatal(s)
	}
	l := Tolerance{Code: recon.Stock, Venue: "venue", Account: "spot", Asset: "BTC", Amount: "0.000000000000000001"}
	s.Limits = []Tolerance{l}
	if !s.Valid() {
		t.Fatal(s)
	}
	s.Limits = append(s.Limits, l)
	if s.Valid() {
		t.Fatal(s)
	}
	s.Limits = s.Limits[:1]
	s.Limits[0].Code = Bank
	if s.Valid() {
		t.Fatal("crypto bank tolerance")
	}
	s.Limits[0].Asset = "USD"
	s.Limits[0].Amount = "0.01"
	if !s.Valid() {
		t.Fatal(s)
	}
	s.NoBanks = true
	if s.Valid() {
		t.Fatal("bank limit in empty scope")
	}
}
func fixture(t *testing.T) Frame {
	t.Helper()
	c := recon.Cut{Entity: "issuer", At: time.Date(2026, 1, 2, 1, 0, 0, 123000, time.UTC), Zone: "America/New_York", ID: 1}
	local := func(code, ref, asset, field, want, have string) recon.Metric {
		return recon.Metric{Check: code, Trace: ref, Datum: recon.Datum{Key: recon.Key{Kind: "LOCAL", Asset: asset, Reference: ref, Field: field}, Value: want}, Compare: have}
	}
	ms := []recon.Metric{
		local(recon.Trial, "usd", "USD", "TOTAL", "0", "0"),
		local(recon.Movement, "BTC", "BTC", "NET", "2", "1"),
		local(recon.Broker, "broker", "EUR", "MAPPING", "APPROVED", "UNMAPPED"),
		local(recon.Deliver, "S1", "EUR", "DELIVERED", "1", "1"),
		{Check: recon.Stock, Trace: "acct", Source: recon.Source{Venue: "alpha", Account: "cex"}, Datum: recon.Datum{Key: recon.Key{Kind: "BALANCE", Reference: "BTC", Field: "FROZEN", Asset: "BTC"}, Value: "3"}},
	}
	pricing := local(recon.Price, "O11", "ETH/USD", "PRICE", "EXACT", "EXACT")
	sheet := recon.Sheet{Entity: c.Entity, CutUS: c.At.UnixMicro(), Source: recon.Source{Venue: "alpha", Account: "cex"}, Cursor: "page",
		Rows: []recon.Datum{{Key: recon.Key{Kind: "ORDER", Reference: "H2", Asset: "ETH/USD", Field: "STATE"}, Value: "FILLED"}}}
	r, e := recon.Compare(c, append(slices.Clone(ms), pricing), recon.Request{Entity: c.Entity, CutID: 1, Actor: "auditor", Owner: "finance", Reference: "batch-1", Sheets: []recon.Sheet{sheet}})
	if e != nil {
		t.Fatal(e)
	}
	return Frame{RunID: 7, Report: r, Metrics: ms, Trades: []Trade{{ID: 11, Pair: "ETH/USD"}}, Versions: map[string]int64{"D-7-1": 2}, Verified: map[string]Resolution{},
		BankSnapshot: &Snapshot{Accounts: []Account{{ID: 4, Account: "bank-a", Asset: "USD", Balance: "5", Venue: "wire", Reference: "wire-1", Bound: true}, {ID: 5, Account: "bank-b", Asset: "USD", Balance: "0", Venue: "wire", Reference: "wire-2", Bound: true}}}}
}
func mustBoard(t *testing.T, f Frame) Page {
	t.Helper()
	p, e := f.Build("issuer", 7)
	if e != nil {
		t.Fatal(e)
	}
	return p
}
func TestImmutableAccountComparisons(t *testing.T) {
	f := fixture(t)
	p := mustBoard(t, f)
	if p.BankScope != "CAPTURED" || p.Day != "2026-01-01" || len(p.Layers) != 5 || len(p.Checks) != 13 || p.State != Difference || p.Checks[8].Missing != "2" || p.Checks[1].Differences != "1" || p.Checks[2].Missing != "1" || p.Checks[7].Missing != "1" || p.Checks[6].Count != "1" {
		t.Fatal(p)
	}
	if issue, ok := p.Issue("D-7-1"); !ok || issue.Version != "2" || issue.Difference == nil || *issue.Difference != "-1" {
		t.Fatal(issue)
	}
	if _, ok := p.Bank("other", "USD"); ok {
		t.Fatal("bank leak")
	}
	if _, ok := p.Issue("K-7-4"); ok {
		t.Fatal("missing was verifiable")
	}
	f.Observations = []Observation{{Account: "bank-a", Asset: "USD", Amount: "4.99", Revision: 1, Proof: "external-1"}, {Account: "bank-b", Asset: "USD", Amount: "0.01", Revision: 1}}
	p = mustBoard(t, f)
	if p.Checks[8].Differences != "2" {
		t.Fatal("offsetting accounts hidden")
	}
	l, ok := p.Bank("bank-a", "USD")
	if !ok || l.State != Difference || l.Severity != Red || *l.Difference != "-0.01" {
		t.Fatal(l)
	}
	c := Correction{Entity: "issuer", Verifier: "finance", Proof: "correct", Batch: p.Batch, FindingID: l.ID, ExpectedVersion: l.Version, Venue: l.Venue, Account: l.Account, Asset: l.Asset, Reference: l.Reference, Field: l.Field, Observed: l.Observed, Corrected: l.Expected}
	if !c.Matches(l) || l.Binding() == "" {
		t.Fatal(l)
	}
	for _, change := range []func(*Correction){
		func(x *Correction) { x.Batch = "B-8" }, func(x *Correction) { x.Field = "FEE" }, func(x *Correction) { x.Asset = "EUR" },
		func(x *Correction) { x.Account = "bank-b" }, func(x *Correction) { x.Venue = "other" }, func(x *Correction) { x.Reference = "other" }, func(x *Correction) { x.Proof = l.Proof },
		func(x *Correction) { x.ExpectedVersion = "2" }, func(x *Correction) { x.Corrected = x.Observed },
	} {
		bad := c
		change(&bad)
		if bad.Matches(l) {
			t.Fatal(bad)
		}
	}
	f.Verified["K-7-4/1"] = Resolution{Reason: "reviewed", Proof: c.Proof}
	p = mustBoard(t, f)
	l, _ = p.Bank("bank-a", "USD")
	if p.Checks[8].Differences != "2" || p.Checks[8].Unexplained != "1" || l.Verification == nil || c.Matches(l) {
		t.Fatal(l)
	}
	f.Observations[0].Revision++
	p = mustBoard(t, f)
	l, _ = p.Bank("bank-a", "USD")
	if l.Verification != nil || p.Checks[8].Unexplained != "2" {
		t.Fatal("stale verification reused")
	}
	f.BankSnapshot.Scope.Limits = []Tolerance{{Code: Bank, Venue: "wire", Account: "bank-a", Asset: "USD", Amount: "0.01"}}
	p = mustBoard(t, f)
	l, _ = p.Bank("bank-a", "USD")
	if l.Reason != "TOLERATED" || l.State != Match || l.Severity != None || *l.Difference != "-0.01" || p.Checks[8].Differences != "1" {
		t.Fatal(l)
	}
	f.Observations[0].Amount = "4.98"
	p = mustBoard(t, f)
	l, _ = p.Bank("bank-a", "USD")
	if l.State != Difference || p.Checks[8].Differences != "2" {
		t.Fatal(l)
	}
	f.Observations[0].Amount = "5"
	f.Observations[1].Amount = "0"
	p = mustBoard(t, f)
	if p.Checks[8].State != Match || p.Checks[8].Missing != "0" {
		t.Fatal(p.Checks)
	}
}
func TestIntegrityAndUnavailableSources(t *testing.T) {
	for _, change := range []func(*Frame){
		func(f *Frame) { f.RunID++ }, func(f *Frame) { f.Report.Cut.Entity = "other" }, func(f *Frame) { f.Report.Cut.Zone = "invalid-zone" },
		func(f *Frame) { f.Report.Findings[0].ID++ }, func(f *Frame) { f.Report.Findings[0].Expected = "false" }, func(f *Frame) { f.Report.Findings[2].Expected = "bad-value" },
		func(f *Frame) { f.Metrics[0].Compare = "100" }, func(f *Frame) { f.Metrics[0].Check = "nonexistent" }, func(f *Frame) { f.Report.Checks[0].Count++ },
		func(f *Frame) { f.Observations = []Observation{{Revision: 0}} }, func(f *Frame) { f.Observations = []Observation{{Revision: 1, Account: "other"}} },
		func(f *Frame) {
			f.Observations = []Observation{{Account: "bank-a", Asset: "USD", Amount: "1.001", Revision: 1}}
		},
		func(f *Frame) { f.Verified["K-7-4/0"] = Resolution{Reason: "missing"} },
		func(f *Frame) {
			f.Observations = []Observation{{Account: "bank-a", Asset: "USD", Amount: "1", Revision: 1}}
			f.BankSnapshot.Scope.Limits = []Tolerance{{Code: Bank, Venue: "wire", Account: "bank-a", Asset: "USD", Amount: "bogus"}}
		},
	} {
		f := fixture(t)
		change(&f)
		if _, e := f.Build("issuer", 7); !errors.Is(e, ErrInvalid) {
			t.Fatal(f)
		}
	}
	f := fixture(t)
	f.BankSnapshot.Accounts[0].Bound = false
	p := mustBoard(t, f)
	if _, ok := p.Bank("bank-a", "USD"); ok {
		t.Fatal("unbound account")
	}
	f.BankSnapshot = nil
	if p = mustBoard(t, f); p.BankScope != "NO_SNAPSHOT" || p.Checks[8].State != Unknown {
		t.Fatal(p)
	}
	f.BankSnapshot = &Snapshot{}
	if p = mustBoard(t, f); p.BankScope != "UNCONFIRMED" || p.Checks[8].Missing != "1" {
		t.Fatal(p)
	}
	f.BankSnapshot.Scope = SignedScope{NoBanks: true, Proof: "signed"}
	if p = mustBoard(t, f); p.BankScope != "NO_ENABLED_BANKS" || p.Checks[8].State != Empty {
		t.Fatal(p)
	}
}
func TestCursorAndFilteredCounts(t *testing.T) {
	f := fixture(t)
	p := mustBoard(t, f)
	q := Query{Batch: p.Batch, View: "issues", Limit: 2}
	first, e := p.Select(q, "manager", 7)
	if e != nil || len(first.Items) != 2 || first.Items[0].Severity != Red || first.Items[1].Severity != Red || first.NextCursor == "" {
		t.Fatal(first, e)
	}
	q.Cursor = first.NextCursor
	next, e := p.Select(q, "manager", 7)
	if e != nil || len(next.Items) != 2 || next.Items[0].Severity != Yellow || next.Items[1].Severity != Yellow {
		t.Fatal(next, e)
	}
	for _, bad := range []Query{{Batch: p.Batch, View: "issues", Limit: 101}, {Batch: "B-5"}, {Batch: p.Batch, View: "x"}, {Batch: p.Batch, Asset: "bad"}, {Batch: p.Batch, Layer: "bad"},
		{Batch: p.Batch, View: "layer", Limit: 2, Cursor: q.Cursor}, {Batch: p.Batch, View: "issues", Limit: 2, Cursor: "999" + q.Cursor}} {
		if _, e := p.Select(bad, "manager", 7); !errors.Is(e, ErrInvalid) {
			t.Fatal(bad)
		}
	}
	if _, e := p.Select(q, "other", 7); e == nil {
		t.Fatal("different actor")
	}
	if _, e := p.Select(q, "manager", 8); e == nil {
		t.Fatal("revoked")
	}
	f.Observations = []Observation{{Account: "bank-a", Asset: "USD", Amount: "5", Revision: 1}}
	if _, e := mustBoard(t, f).Select(q, "manager", 7); e == nil {
		t.Fatal("changed board")
	}
	all, e := p.Select(Query{Batch: p.Batch}, "manager", 7)
	if e != nil || len(all.Items) != 9 || all.Items[0].Layer != Trial {
		t.Fatal(all, e)
	}
	filtered, e := p.Select(Query{Batch: p.Batch, View: "currency", Asset: "USD", Layer: External}, "manager", 7)
	if e != nil || len(filtered.Items) != 2 || filtered.Checks[8].Missing != "2" {
		t.Fatal(filtered, e)
	}
	empty, e := p.Select(Query{Batch: p.Batch, Asset: "GBP"}, "manager", 7)
	if e != nil || empty.Items == nil || len(empty.Items) != 0 {
		t.Fatal(empty, e)
	}
	q.Cursor = ""
	binding := digest([]any{p, "manager", int64(7), q})
	q.Cursor = "999-" + digest([]any{binding, int64(999)})
	if _, e := p.Select(q, "manager", 7); e == nil {
		t.Fatal("offset beyond page")
	}
}

func TestVenueToleranceIsShared(t *testing.T) {
	f := Frame{BankSnapshot: &Snapshot{Scope: SignedScope{Limits: []Tolerance{{Code: recon.Stock, Venue: "spot", Account: "main", Asset: "USD", Amount: "0.01"}}}}}
	delta := "0.01"
	available := Line{Code: recon.Stock, Venue: "spot", Account: "main", Asset: "USD", Expected: "10", Observed: "10.01", Difference: &delta, Field: "AVAILABLE", Reason: Difference}
	frozen := available
	frozen.Field = "FROZEN"
	rows := []Line{available, frozen}
	if e := f.classify(rows); e != nil || rows[0].Severity != Red || rows[1].Severity != Red {
		t.Fatal(rows, e)
	}
	frozen.Observed = "not-a-number"
	if f.classify([]Line{frozen}) == nil {
		t.Fatal("malformed observation")
	}
	frozen.Observed = "9.99"
	reversed := "-0.01"
	frozen.Difference = &reversed
	rows = []Line{available, frozen}
	if e := f.classify(rows); e != nil || rows[0].Reason != "TOLERATED" || rows[1].Reason != "TOLERATED" {
		t.Fatal(rows, e)
	}
}

func TestReconCorrectionKinds(t *testing.T) {
	p := mustBoard(t, fixture(t))
	correction := func(l Line) Correction {
		return Correction{Entity: p.Entity, Verifier: "independent", Proof: "source-correction", Batch: p.Batch, FindingID: l.ID, ExpectedVersion: l.Version, Venue: l.Venue, Account: l.Account, Asset: l.Asset, Reference: l.Reference, Field: l.Field, Observed: l.Observed, Corrected: l.Expected}
	}
	line, ok := p.Issue("D-7-1")
	if !ok || line.Layer != Trading {
		t.Fatal(line)
	}
	for _, group := range []string{Trial, Trading, Settlement} {
		line.Layer = group
		witness := correction(line)
		if !witness.Matches(line) {
			t.Fatal("missing independent review", group)
		}
		witness.Corrected = line.Observed
		if witness.Matches(line) {
			t.Fatal("no correction", group)
		}
	}
	extra, ok := p.Issue("D-7-4")
	if !ok || extra.Layer != Order || extra.Reason != "MISSING_INTERNAL" {
		t.Fatal(extra)
	}
	witness := correction(extra)
	if witness.Matches(extra) {
		t.Fatal("omission is not an explicit withdrawal")
	}
	witness.Corrected = "ABSENT"
	if !witness.Matches(extra) {
		t.Fatal("independent withdrawal rejected")
	}
	extra.Severity = Yellow
	if witness.Matches(extra) {
		t.Fatal("missing external observation")
	}
}

func TestBoundedReconciliation(t *testing.T) {
	p := mustBoard(t, fixture(t))
	q := Query{Batch: p.Batch, Limit: 100}
	row := p.Items[0]
	row.Proof = strings.Repeat("p", 30000)
	p.Items = []Line{row, row}
	p.Items[1].ID += "-end"
	first, e := p.Select(q, "op", 1)
	if e != nil || len(first.Items) != 1 || first.NextCursor == "" {
		t.Fatal(e)
	}
	q.Cursor = first.NextCursor
	second, e := p.Select(q, "op", 1)
	if e != nil || len(second.Items) != 1 || first.Items[0].ID == second.Items[0].ID || second.NextCursor != "" {
		t.Fatal(e)
	}
	q.Cursor = ""
	p.Items[0].Proof += row.Proof
	if _, e = p.Select(q, "op", 1); e == nil {
		t.Fatal("oversized single item accepted")
	}
}

func TestStatementReferencePrivacy(t *testing.T) {
	ok := Verification{OperationID: "verify-check", Batch: "B-2", FindingID: "K-2-1", ExpectedVersion: "1", Proof: "wire-2026-07-05", Reason: "report verified"}
	if _, e := Prepare("issuer", ok); e != nil {
		t.Fatal(e)
	}
	for _, bad := range []string{"12345678", "bank-1234567890"} {
		x := ok
		x.Proof = bad
		if _, e := Prepare("issuer", x); e == nil {
			t.Fatal("raw account number in proof")
		}
		x = ok
		x.Reason = "核对" + bad
		if _, e := Prepare("issuer", x); e == nil {
			t.Fatal("raw account number in explanation")
		}
	}
}

func TestFrozenSourceScope(t *testing.T) {
	f := Frame{Verified: map[string]Resolution{"D-1-3/1": {JournalID: "J-CASH-2"}}}
	delta := "0.01"
	line := Line{ID: "D-1-3", Version: "1", Code: recon.Stock, Field: "FROZEN", Asset: "BTC", Expected: "0", Observed: delta, Difference: &delta, Reason: Difference}
	for _, c := range []struct {
		field, journal string
		accepted       bool
	}{
		{"FROZEN", "J-CASH-2", false}, {"AVAILABLE", "J-CASH-2", true}, {"FROZEN", "", true},
	} {
		v := f.Verified["D-1-3/1"]
		v.JournalID = c.journal
		f.Verified["D-1-3/1"] = v
		line.Field = c.field
		rows := []Line{line}
		if e := f.classify(rows); e != nil || (rows[0].Verification != nil) != c.accepted {
			t.Fatal(c, rows, e)
		}
	}
}
