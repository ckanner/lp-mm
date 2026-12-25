//go:build simulation

package bootstrap

import (
	"bytes"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

// Change each scalar in place. Re-encoding an unordered map would only
// exercise canonical key order, masking missing financial comparisons.
func (p *reconProbe) rejectAltered(stage, document string, count int) {
	p.t.Helper()
	previous := p.transactions
	matches := regexp.MustCompile(`"\w+":("[^"]*"|[0-9]+|true)`).FindAllStringSubmatchIndex(document, -1)
	if len(matches) != count {
		p.t.Fatal("uncovered fields", stage, len(matches))
	}
	for _, m := range matches {
		value := document[m[2]:m[3]]
		altered := `"wrong"`
		switch value[0] {
		case '"':
			if value == `"0"` || value == `"2.03"` || value == `"2.02"` {
				altered = strings.TrimSuffix(value, `"`)
				if value == `"0"` {
					altered += "."
				}
				altered += `0"`
			}
		case 't':
			altered = "false"
		default:
			n, e := strconv.ParseInt(value, 10, 64)
			checkLocal(p.t, e)
			altered = strconv.FormatInt(n+1, 10)
		}
		p.expect(stage, document[:m[2]]+altered+document[m[3]:], "DENIED")
	}
	for _, bad := range []string{
		"", "{}", " " + document, document + " ", document + "{}", document[:len(document)-1] + `,"Other":"x"}`,
		"{" + document[matches[0][0]:matches[0][1]] + "," + document[1:],
		document[:matches[0][0]] + document[matches[0][1]+1:],
	} {
		p.expect(stage, bad, "DENIED")
	}
	p.expect("VENUE_CHECK", document, "DENIED")
	p.expect("RESUME_PROOF", document, "DENIED")
	if p.transactions != previous || p.r.peer.venue.next != stage {
		p.t.Fatal("rejected document reached storage")
	}
}

func TestReconRejectDocuments(t *testing.T) {
	p := reconFixture(t)
	p.expect("RECON_SHEET", p.document(), "DENIED")
	p.expect("RECON_CORRECTION", sampleCorrection, "DENIED")
	p.rejectAltered("RECON_CUT", sampleScope, 8)
	p.cut()
	p.expect("RECON_CUT", sampleScope, "DENIED")
	p.expect("RECON_CORRECTION", sampleCorrection, "DENIED")
	p.rejectAltered("RECON_SHEET", p.document(), 24)
	p.batch()
	p.expect("RECON_SHEET", p.document(), "DENIED")
	p.rejectAltered("RECON_CORRECTION", sampleCorrection, 12)
	p.expect("RECON_CORRECTION", sampleCorrection, "CORRECTED")
	p.rejectAltered("RECON_CORRECTION", sampleCorrection, 12)
}

func TestReconRejectClock(t *testing.T) {
	p := reconFixture(t)
	boundary := time.Date(2026, 12, 12, 16, 0, 0, 0, time.UTC)
	if reconDay(boundary, "Asia/Hong_Kong") != "2026-12-13" || reconDay(boundary.Add(-time.Microsecond), "Asia/Hong_Kong") != "2026-12-12" || reconDay(boundary, "Invalid/Zone") != "" {
		t.Fatal("incorrect business calendar")
	}
	v := p.r.peer.venue
	before := v.sending.FilledUS
	v.sending.FilledUS = boundary.UnixMicro() - 1
	p.expect("RECON_CUT", sampleScope, "DENIED")
	v.sending.FilledUS = before
	original := v.fill.At
	v.fill.At = boundary.Add(-time.Microsecond)
	p.expect("RECON_CUT", sampleScope, "DENIED")
	v.fill.At = original
	v.afterMS = boundary.UnixMilli() - 2
	n := materialNote{Run: p.r.peer.run, Entity: "issuer", Purpose: "RECON_CUT", Document: sampleScope, IssuedMS: boundary.UnixMilli() - 1}
	if reply, e := p.r.acceptVenue(t.Context(), n, p.at); reply != "DENIED" || e != nil {
		t.Fatal("yesterday's evidence crossed midnight")
	}
	v.afterMS = p.at.UnixMilli() + 1
	p.expect("RECON_CUT", sampleScope, "DENIED")
	v.afterMS = p.at.UnixMilli()
	v.next = "RECON_UNKNOWN"
	p.expect("RECON_UNKNOWN", sampleScope, "DENIED")
	if p.transactions != 0 {
		t.Fatal("out-of-scope material hit the database")
	}
}

func TestReconSignedScope(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := reconFixture(t)
		// Rehearse all three trusted frames on the same authenticated
		// channel, including the real post-commit millisecond checks.
		time.Sleep(time.Until(p.c.At))
		key, _, _ := exampleNote(t)
		run := reconCommitment(key)
		sign := func(domain string, seq int64, purpose, doc string, ms int64) string {
			n := materialNote{Run: domain, Sequence: seq, Entity: "issuer", Purpose: purpose, Document: doc, IssuedMS: ms}
			return sealFrame(key, textJSON(t, n)) + "\n"
		}
		ms := time.Now().UnixMilli()
		before := sign(venueCommitment(key), 1, "RECON_CUT", sampleScope, ms)
		good := sign(run, 1, "RECON_CUT", sampleScope, ms)
		stale := sign(run, 2, "RECON_SHEET", p.document(), ms-1)
		statement := sign(run, 3, "RECON_SHEET", p.document(), ms)
		early := sign(run, 4, "RECON_CORRECTION", sampleCorrection, ms-1)
		correction := sign(run, 5, "RECON_CORRECTION", sampleCorrection, ms)
		conn := &scriptedMaterial{in: bytes.NewReader([]byte(before + good + good + stale + statement + early + correction))}
		peer := p.r.peer
		peer.Conn, peer.run, peer.key = conn, run, key
		defer peer.release()
		err := peer.serve(t.Context(), p.r.acceptMaterial, time.Now)
		lines := strings.Split(conn.out.String(), "\n")
		if !errors.Is(err, errIsolation) || len(lines) != 8 || lines[0] != "DENIED" || !strings.HasPrefix(lines[1], "CUT ") ||
			lines[2] != "DENIED" || lines[3] != "DENIED" || lines[4] != "BATCH "+sampleBatch || lines[5] != "DENIED" || lines[6] != "CORRECTED" || p.transactions != 3 {
			t.Fatal("replay, stale frame, wrong domain, or channel ordering")
		}
	})
}

func (p *reconProbe) aborted(stage, document string, expected error) {
	p.t.Helper()
	v := p.r.peer.venue
	initial, after := *v.recon, v.afterMS
	reply, err := p.call(stage, document)
	if reply != "" || !errors.Is(err, expected) || v.next != stage || *v.recon != initial || v.afterMS != after {
		p.t.Fatal("provisional data escaped failed transaction", stage, p.fail)
	}
}

func TestReconRejectCut(t *testing.T) {
	p := reconFixture(t)
	for _, stage := range []string{"scope", "cut", "commit"} {
		p.fail, p.err = stage, errStep
		expected := errStep
		if stage == "commit" {
			expected = postgres.ErrCommitUnknown
		}
		p.aborted("RECON_CUT", sampleScope, expected)
	}
	p.fail = ""
	for _, result := range []postgres.Result{{ID: 2, Replay: true}, {}} {
		p.scopeResult = result
		p.aborted("RECON_CUT", sampleScope, errIsolation)
	}
	p.scopeResult = postgres.Result{ID: 2}
	base := p.c
	for _, change := range []func(c *recon.Cut){
		func(c *recon.Cut) { c.ID = 0 }, func(c *recon.Cut) { c.Snapshot = "" },
		func(c *recon.Cut) { c.Entity = "other" }, func(c *recon.Cut) { c.Zone = "Asia/Shanghai" },
		func(c *recon.Cut) { c.At = p.at.Truncate(time.Millisecond).Add(-time.Microsecond) },
		func(c *recon.Cut) { c.At = time.UnixMicro(p.r.approval.UntilUS) },
		func(c *recon.Cut) { c.LastTrade++ }, func(c *recon.Cut) { c.LastFill = 0 },
		func(c *recon.Cut) { c.LastEvent = 0 }, func(c *recon.Cut) { c.LastJournal = 0 },
		func(c *recon.Cut) { c.LastAllocation = 1 },
	} {
		p.c = base
		change(&p.c)
		p.aborted("RECON_CUT", sampleScope, errIsolation)
	}
	p.r.approval.UntilUS = p.at.Add(48 * time.Hour).UnixMicro()
	p.c = base
	p.c.At = p.at.Add(24 * time.Hour)
	p.aborted("RECON_CUT", sampleScope, errIsolation)
}

func TestReconRejectReport(t *testing.T) {
	p := reconFixture(t)
	p.cut()
	p.fail, p.err = "sheet", errStep
	p.aborted("RECON_SHEET", p.document(), errStep)
	p.fail = "commit"
	p.aborted("RECON_SHEET", p.document(), postgres.ErrCommitUnknown)
	p.fail = ""
	for _, change := range []func(*recon.Report){
		func(r *recon.Report) { r.ID = 0 }, func(r *recon.Report) { r.Cut.ID++ },
		func(r *recon.Report) { r.Cut.At = r.Cut.At.Add(time.Microsecond) },
		func(r *recon.Report) { r.Reference = "other" }, func(r *recon.Report) { r.Actor = "finance" },
		func(r *recon.Report) { r.Owner = "other" }, func(r *recon.Report) { r.Cursors = nil },
		func(r *recon.Report) { r.Cursors[0].Cursor = "unrelated" },
		func(r *recon.Report) { r.Cursors[0].Account = "other" },
		func(r *recon.Report) { r.Findings = nil },
		func(r *recon.Report) { r.Findings = append(r.Findings, r.Findings[0]) },
	} {
		p.alter = change
		p.aborted("RECON_SHEET", p.document(), errIsolation)
	}
	for _, change := range []func(*recon.Finding){
		func(d *recon.Finding) { d.ID++ }, func(d *recon.Finding) { d.Version++ },
		func(d *recon.Finding) { d.Check = recon.Order }, func(d *recon.Finding) { d.Trace = "desk" },
		func(d *recon.Finding) { d.Venue = "beta" }, func(d *recon.Finding) { d.Account = "other" },
		func(d *recon.Finding) { d.Kind = "FILL" }, func(d *recon.Finding) { d.Asset = "USDT" },
		func(d *recon.Finding) { d.Reference = "inventory" }, func(d *recon.Finding) { d.Field = "FROZEN" },
		func(d *recon.Finding) { d.Expected = "2.03" }, func(d *recon.Finding) { d.Observed = "2.01" },
		func(d *recon.Finding) { d.Difference = "-0.01" }, func(d *recon.Finding) { d.Reason = "MISSING_INTERNAL" },
	} {
		p.alter = func(r *recon.Report) { change(&r.Findings[0]) }
		p.aborted("RECON_SHEET", p.document(), errIsolation)
	}
}
func TestReconRejectCorrection(t *testing.T) {
	p := reconFixture(t)
	p.cut()
	p.batch()
	p.fail, p.err = "correct", errStep
	p.aborted("RECON_CORRECTION", sampleCorrection, errStep)
	p.err = errors.Join(postgres.ErrInvalid, errStep)
	p.aborted("RECON_CORRECTION", sampleCorrection, errStep)
	p.fail = "commit"
	p.aborted("RECON_CORRECTION", sampleCorrection, postgres.ErrCommitUnknown)
	p.fail = ""
	for _, result := range []postgres.Result{{ID: 0}, {ID: 15, Replay: true}} {
		p.correctionResult = result
		p.aborted("RECON_CORRECTION", sampleCorrection, errIsolation)
	}
	p.correctionResult = postgres.Result{ID: 15}
	p.expect("RECON_CORRECTION", sampleCorrection, "CORRECTED")
	p.aborted("RECON_CORRECTION", sampleCorrection, errIsolation)
	p.correctionResult = postgres.Result{ID: 16, Replay: true}
	p.aborted("RECON_CORRECTION", sampleCorrection, errIsolation)
}
