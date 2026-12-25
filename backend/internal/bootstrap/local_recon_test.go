//go:build simulation

package bootstrap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	board "github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

func TestReconPeerRoles(t *testing.T) {
	key, ordinary, _ := exampleNote(t)
	run := fmt.Sprintf("%x", sha256.Sum256(append([]byte("lpmm/local/recon/v1\n"), key...)))
	for _, domain := range []string{run, venueCommitment(key), ordinary.Run, policyCommitment(key)} {
		r := demoSites(t, &seedTrace{t: t})
		r.peer = &materialPeer{Conn: &scriptedMaterial{in: bytes.NewReader(key)}, run: domain}
		defer r.peer.release()
		users := profiles()
		checkLocal(t, r.materialSetup(t.Context(), users))
		if domain != run {
			if r.peer.venue != nil && r.peer.venue.recon != nil || slices.Contains(users[4].Grants, board.Verify) {
				t.Fatal("unrelated peer has correction authority")
			}
			venueAnswer(t, r, "RECON_CUT", sampleScope, "DENIED")
			continue
		}
		want := profiles()
		want[4].TradingLead = false
		want[4].Grants = []string{"OPS_CONTEXT", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", "EXTERNAL_READ", "EXTERNAL_REVIEW", "AUDIT_READ", "RECON_READ", "RECON_VERIFY"}
		if !reflect.DeepEqual(users, want) || !users[4].Valid() || r.peer.venue == nil || r.peer.venue.recon == nil || r.peer.policy != nil || r.peer.venue.recon.started {
			t.Fatal("reconciliation role or domain mismatch")
		}
		for _, p := range []string{"RECON_CUT", "RECON_SHEET", "RECON_CORRECTION", "RESUME_PROOF", "SETTLEMENT_PAIR"} {
			venueAnswer(t, r, p, sampleScope, "DENIED")
		}
	}
	other := []id.Profile{{Organization: issuer, Principal: "someone", Role: id.Operator}, {Organization: "another", Principal: "finance", Role: id.Operator}}
	venueSetup(other, true)
	for _, p := range other {
		if slices.Contains(p.Grants, board.Verify) || slices.Contains(p.Grants, board.Read) {
			t.Fatal("another operator can verify")
		}
	}
}

func TestReconHandoff(t *testing.T) {
	r, s := venueFixture(t)
	v := r.peer.venue
	v.recon = &venueReconciliation{}
	sending := venueAnswer(t, r, "VENUE_DISPATCH", orderTrigger, "SENDING ")
	found := venueAnswer(t, r, "VENUE_LOOKUP", sending, "FOUND ")
	venueAnswer(t, r, "VENUE_PROOF", found, "VERIFIED")
	venueAnswer(t, r, "VENUE_CHECK", found, "DENIED")
	venueAnswer(t, r, "RECON_CUT", sampleScope, "DENIED")
	if v.recon.started || !v.stock.frozen {
		t.Fatal("unconfirmed venue authorized a cut")
	}
	s.reviewed()
	before := time.Now()
	venueAnswer(t, r, "VENUE_CHECK", found, "CHECKED")
	if !v.recon.started || v.next != "RECON_CUT" || v.afterMS < before.UnixMilli() || v.stock.frozen {
		t.Fatal("no committed handoff")
	}
	for _, p := range []string{"VENUE_DISPATCH", "VENUE_CHECK", "RECON_SHEET", "RECON_CORRECTION"} {
		venueAnswer(t, r, p, found, "DENIED")
	}
	checkLocal(t, r.publish(t.Context(), time.Now()))
	if v.stock.revision != 3 || v.sim.Stats().Writes != 1 || s.stocks[4].Available.String() != "2.02" || s.stocks[5].Available.String() != "198600" {
		t.Fatal("statement handoff blocked the observation or altered the balances")
	}
}

// These documents are independent of Go field order. Keep their byte layout
// identical to the issuer, including both the order key and the fill's link.
const sampleScope = `{"Day":"2026-12-13","Zone":"Asia/Hong_Kong","NoBanks":true,"Venue":"alpha","Account":"demo","BTC":"0","USDT":"0","Proof":"recon-scope"}`
const sampleCorrection = `{"Batch":"B-13","FindingID":"D-13-1","ExpectedVersion":"1","Venue":"alpha","Account":"demo","Asset":"BTC","Reference":"inventory","Field":"AVAILABLE","Observed":"2.03","Corrected":"2.02","Proof":"recon-corrected","Operator":"finance"}`
const sampleBatch = `{"Batch":"B-13","FindingID":"D-13-1","Version":"1"}`

type reconProbe struct {
	*seedTrace
	r                             *localSites
	at                            time.Time
	scope                         board.SignedScope
	c                             recon.Cut
	frame                         board.Frame
	scopeResult, correctionResult postgres.Result
	correction                    board.Correction
	err                           error
	fail                          string
	alter                         func(*recon.Report)
	building                      bool
	transactions                  int
	orderInTx                     []string
}

func reconFixture(t *testing.T) *reconProbe {
	t.Helper()
	seed := &seedTrace{t: t}
	r := demoSites(t, seed)
	// A controlled clock just after HK midnight (the preceding UTC day).
	at := time.Date(2026, 12, 12, 16, 0, 5, 123456000, time.UTC)
	r.approval = localApproval(at)
	v := newVenuePeer()
	v.next, v.afterMS = "RECON_CUT", at.UnixMilli()-1
	v.recon = &venueReconciliation{started: true}
	v.sending = sendingNote{OrderID: "O11", FilledUS: at.Add(-2 * time.Second).UnixMicro(), ClientID: expectedVenueClientID}
	v.fill.At = at.Add(-time.Second)
	r.peer = &materialPeer{venue: v, run: strings.Repeat("c", 64)}
	p := &reconProbe{seedTrace: seed, r: r, at: at, scopeResult: postgres.Result{ID: 2}, correctionResult: postgres.Result{ID: 15},
		c: recon.Cut{ID: 9, Entity: "issuer", Zone: "Asia/Hong_Kong", Snapshot: "snapshot", At: at.Add(100 * time.Microsecond), LastTrade: 11, LastFill: 3, LastEvent: 7, LastJournal: 5}}
	r.source = p
	return p
}

func (p *reconProbe) document() string {
	return fmt.Sprintf(`{"CutID":9,"CutUS":%d,"Day":"2026-12-13","Venue":"alpha","Account":"demo","Cursor":"venue-statement","Pair":"BTC/USDT","ClientID":"%s","State":"PARTIAL","Side":"BUY","Quantity":"0.05","Filled":"0.02","RemoteID":"sim-39-1","TradeID":"sim-39-1-1","OrderID":"%s","TradeQuantity":"0.02","Price":"70000","Fee":"0","FeeAsset":"NONE","ExecutedUS":%d,"BTCAvailable":"2.03","BTCFrozen":"0","USDTAvailable":"196500","USDTFrozen":"2100"}`,
		p.at.UnixMicro()+100, expectedVenueClientID, expectedVenueClientID, p.at.UnixMicro()-1000000)
}

func (p *reconProbe) change(ctx context.Context, fn func(context.Context, localFacts) error) error {
	if p.building {
		p.t.Fatal("nested transaction")
	}
	p.building = true
	p.transactions++
	p.orderInTx = nil
	err := fn(ctx, p)
	p.building = false
	if err == nil && p.fail == "commit" {
		return postgres.ErrCommitUnknown
	}
	return err
}
func (p *reconProbe) write(stage string) error {
	if !p.building || (stage == "cut" && !slices.Equal(p.orderInTx, []string{"scope"})) || stage != "cut" && len(p.orderInTx) > 0 {
		p.t.Fatal("incorrect reconciliation transaction boundary")
	}
	p.orderInTx = append(p.orderInTx, stage)
	if p.fail == stage {
		return p.err
	}
	return nil
}
func (p *reconProbe) TrustReconScope(_ context.Context, s board.SignedScope) (postgres.Result, error) {
	want := board.SignedScope{Entity: "issuer", Verifier: "local-recon", Proof: "recon-scope", Zone: "Asia/Hong_Kong", Day: "2026-12-13", NoBanks: true, Limits: []board.Tolerance{
		{Code: "RECON-03", Venue: "alpha", Account: "demo", Asset: "BTC", Amount: "0"}, {Code: "RECON-03", Venue: "alpha", Account: "demo", Asset: "USDT", Amount: "0"}}}
	if !s.Valid() || !reflect.DeepEqual(s, want) {
		p.t.Fatal("unsigned tolerance, day, identity or account")
	}
	p.scope = s
	return p.scopeResult, p.write("scope")
}
func (p *reconProbe) CaptureRecon(_ context.Context, c recon.Capture) (recon.Cut, error) {
	want := recon.Capture{Entity: "issuer", Reference: "venue-close", Actor: "local-recon", Owner: "finance", Zone: "Asia/Hong_Kong"}
	if !c.Valid() || !reflect.DeepEqual(c, want) {
		p.t.Fatal("unbound cut")
	}
	return p.c, p.write("cut")
}

func (p *reconProbe) RunRecon(_ context.Context, x recon.Request) (recon.Report, error) {
	if err := p.write("sheet"); err != nil {
		return recon.Report{}, err
	}
	if x.Entity != "issuer" || x.Actor != "local-recon" || x.Owner != "finance" || x.Reference != "venue-close" || x.CutID != 9 ||
		len(x.Sheets) != 1 || x.Sheets[0].Cursor != "venue-statement" || len(x.Sheets[0].Rows) != 15 {
		p.t.Fatal("incomplete or misrouted statement")
	}
	var metrics []recon.Metric
	ledger := func(kind, asset, ref, trace string, values ...string) {
		for i := 0; i < len(values); i += 2 {
			datum := recon.Datum{Key: recon.Key{Kind: kind, Asset: asset, Reference: ref, Field: values[i]}, Value: values[i+1]}
			metrics = append(metrics, recon.Metric{Check: datum.Check(), Trace: trace, Source: recon.Source{Venue: "alpha", Account: "demo"}, Datum: datum})
		}
	}
	ledger("ORDER", "BTC/USDT", expectedVenueClientID, "H23", "STATE", "PARTIAL", "SIDE", "BUY", "QUANTITY", "0.05", "FILLED", "0.02", "REMOTE_ID", "sim-39-1")
	ledger("FILL", "BTC/USDT", "sim-39-1-1", "H23/F3", "ORDER_ID", expectedVenueClientID, "QUANTITY", "0.02", "PRICE", "70000", "FEE", "0", "FEE_ASSET", "NONE", "EXECUTED_US", strconv.FormatInt(p.at.UnixMicro()-1000000, 10))
	ledger("BALANCE", "BTC", "BTC", "inventory", "AVAILABLE", "2.02", "FROZEN", "0")
	ledger("BALANCE", "USDT", "USDT", "inventory", "AVAILABLE", "196500", "FROZEN", "2100")
	for i, m := range metrics {
		if m.Key != x.Sheets[0].Rows[i].Key {
			p.t.Fatal("statement rows reordered or relabeled", i)
		}
	}
	report, err := recon.Compare(p.c, metrics, x)
	checkLocal(p.t, err)
	report.ID = 13
	p.frame = board.Frame{RunID: 13, Report: report, Metrics: metrics, BankSnapshot: &board.Snapshot{Scope: p.scope}}
	if p.alter != nil {
		p.alter(&report)
	}
	return report, nil
}

func (p *reconProbe) line() board.Line {
	p.t.Helper()
	page, err := p.frame.Build("issuer", 13)
	checkLocal(p.t, err)
	i := slices.IndexFunc(page.Items, func(l board.Line) bool { return l.ID == "D-13-1" })
	if i < 0 {
		p.t.Fatal("original difference removed")
	}
	l := page.Items[i]
	_, open := page.Issue(l.ID)
	if open != (l.Verification == nil) || page.Batch != "B-13" || page.Day != "2026-12-13" || page.BankScope != "NO_ENABLED_BANKS" || page.State != "DIFFERENCE" ||
		l.Severity != "RED" || l.Code != "RECON-03" || l.Layer != "EXTERNAL" || l.Tolerance != "0" || l.Difference == nil || *l.Difference != "0.01" ||
		page.Checks[2].Differences != "1" || page.Checks[2].Missing != "0" || page.Checks[2].Count != "4" || page.Checks[1].Count != "11" ||
		(l.Verification == nil && page.Checks[2].Unexplained != "1") || (l.Verification != nil && page.Checks[2].Unexplained != "0") {
		p.t.Fatal("incorrect board classification")
	}
	return l
}

func (p *reconProbe) TrustReconCorrection(_ context.Context, c board.Correction) (postgres.Result, error) {
	if err := p.write("correct"); err != nil {
		return postgres.Result{}, err
	}
	if c.Entity != "issuer" || c.Verifier != "local-recon" || c.Proof != "recon-corrected" || c.Batch != "B-13" || !c.Matches(p.line()) {
		p.t.Fatal("wrong source correction binding")
	}
	p.correction = c
	return p.correctionResult, nil
}

// The frame clock is injected. Match the post-commit release time to that
// clock after checking that each intermediate result was actually released.
func (p *reconProbe) call(purpose, doc string) (string, error) {
	n := materialNote{Run: p.r.peer.run, Entity: issuer, Sequence: 1, Purpose: purpose, Document: doc, IssuedMS: p.at.UnixMilli()}
	return p.r.acceptVenue(p.t.Context(), n, p.at)
}
func (p *reconProbe) expect(purpose, doc, reply string) {
	p.t.Helper()
	start := time.Now().UnixMilli()
	got, err := p.call(purpose, doc)
	if err != nil || got != reply {
		p.t.Fatal("unexpected response for", purpose)
	}
	if strings.Contains(reply, " ") {
		v := p.r.peer.venue
		if v.afterMS < start {
			p.t.Fatal("reply did not set a freshness fence")
		}
		v.afterMS = p.at.UnixMilli()
	}
}
func (p *reconProbe) cut() {
	p.expect("RECON_CUT", sampleScope, fmt.Sprintf(`CUT {"CutID":9,"CutUS":%d,"Day":"2026-12-13"}`, p.at.UnixMicro()+100))
}
func (p *reconProbe) batch() {
	p.expect("RECON_SHEET", p.document(), "BATCH "+sampleBatch)
}

func TestReconPeerStatement(t *testing.T) {
	p := reconFixture(t)
	p.cut()
	p.batch()
	before := p.line()
	p.expect("RECON_CORRECTION", sampleCorrection, "CORRECTED")
	p.correctionResult.Replay = true
	p.expect("RECON_CORRECTION", sampleCorrection, "REPLAY")
	if !p.correction.Matches(before) || !reflect.DeepEqual(p.line(), before) || p.transactions != 4 || p.r.peer.venue.recon.correction != 15 {
		t.Fatal("the import explained, rewrote, or doubled a finding")
	}
	p.frame.Verified = map[string]board.Resolution{"D-13-1/1": {Actor: "finance", Proof: "recon-corrected", Reason: "signed correction"}}
	now := p.line()
	if now.Verification == nil || now.Verification.Actor != "finance" || p.correction.Matches(now) {
		t.Fatal("correction usable twice")
	}
	now.Verification = nil
	if !reflect.DeepEqual(now, before) {
		t.Fatal("operator verification changed the original evidence")
	}
	p.fail, p.err = "correct", postgres.ErrInvalid
	p.expect("RECON_CORRECTION", sampleCorrection, "DENIED")
}
