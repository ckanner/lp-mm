package postgres

import (
	"context"
	"encoding/json"
	"math"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

func opSummary(id int64, r recon.Report, count int) ops.Summary {
	x := ops.Summary{ID: "B-" + opNumber(id), Owner: r.Owner, Entity: r.Cut.Entity, Zone: r.Cut.Zone, AsOf: opTime(r.Cut.At), Checks: []ops.Check{}, FindingCount: opNumber(int64(count))}
	for _, c := range r.Checks {
		x.Checks = append(x.Checks, ops.Check{Code: c.Code, State: c.State, Count: opNumber(int64(c.Count))})
	}
	return x
}
func opFinding(id int64, owner string, x recon.Finding) ops.Finding {
	f := ops.Finding{ID: "D-" + opNumber(id) + "-" + opNumber(x.ID), Batch: "B-" + opNumber(id), Code: x.Check, Asset: x.Asset,
		Reference: x.Trace, Expected: x.Expected, Observed: x.Observed, Reason: x.Reason, Version: opNumber(x.Version), Owner: owner, State: "OPEN", Notes: []ops.Note{}, Source: x.Venue}
	if f.Source == "" {
		f.Source = "LEDGER"
	}
	if x.Difference != "" && !reconboard.IsOrderIdentifier(x) {
		f.Difference = &x.Difference
	}
	for _, n := range x.Notes {
		f.AddNote(ops.Note{OperationID: opDisplayRef(n.Actor, n.OperationID), Actor: n.Actor, Proof: n.Proof, At: opTime(n.At), Reason: n.Reason})
	}
	return f
}

// Old receipts predate the ID projection. Recover the type only from the
// sealed finding named by this operation's own note. Never substitute newer
// notes, version, proof, values or a finding with a similar reference.
func (f *Facts) projectFollowup(ctx context.Context, s ops.Operator, r *ops.Receipt) error {
	line := r.Finding
	if line == nil || line.Code != recon.Order || line.Difference == nil {
		return nil
	}
	row, err := f.q.OriginalFollowupFinding(ctx, db.OriginalFollowupFindingParams{
		EntityID: s.Entity, Actor: s.Actor, OperationID: opRef(s.Actor, r.OperationID),
	})
	if err != nil {
		return err
	}
	var original recon.Finding
	if json.Unmarshal(row.Original, &original) != nil || original.ID != row.FindingID ||
		original.Difference != *line.Difference || line.Version != opNumber(row.Revision) || line.Proof != row.Proof ||
		r.Audit.Actor != s.Actor || r.Audit.ResourceID != line.ID || r.Audit.Version != line.Version ||
		r.Audit.OperationID != r.OperationID || r.Audit.Kind != "RECON_FOLLOWUP" {
		return ErrInvalid
	}
	view := opFinding(row.RunID, row.OwnerKey, original)
	if line.ID != view.ID || line.Batch != view.Batch || line.Code != view.Code || line.Asset != view.Asset ||
		line.Source != view.Source || line.Reference != view.Reference || line.Owner != view.Owner ||
		line.Expected != view.Expected || line.Observed != view.Observed || line.Reason != view.Reason {
		return ErrInvalid
	}
	line.Difference = view.Difference
	return nil
}

func (f *Facts) opReports(ctx context.Context, s ops.Operator, c opCursor, size int32) (ops.BatchPage, error) {
	last := int64(math.MaxInt64)
	if c.Last != "" {
		last = opID(c.Last, "B-")
		if last == 0 {
			return ops.BatchPage{}, opInvalid()
		}
	}
	row, e := f.q.ListReconReports(ctx, db.ListReconReportsParams{Entity: s.Entity, BeforeUs: c.At, BeforeID: last, MaxRows: size + 1})
	if e != nil {
		return ops.BatchPage{}, e
	}
	var items []struct {
		ID    int64
		Body  recon.Report
		Count int
	}
	if json.Unmarshal(row.Reports, &items) != nil {
		return ops.BatchPage{}, ErrInvalid
	}
	page := ops.BatchPage{AsOf: opStamp(row.NowUs), Items: []ops.Summary{}}
	bytes := encodedSize(page)
	for i, item := range items {
		summary := opSummary(item.ID, item.Body, item.Count)
		bytes += encodedSize(summary) + 1
		if i == int(size) || bytes > batchMaxBytes {
			page.NextCursor = c.encode()
			break
		}
		page.Items = append(page.Items, summary)
		c.At, c.Last = item.Body.Cut.At.UnixMicro(), summary.ID
	}
	return page, nil
}
func (f *Facts) opReport(ctx context.Context, s ops.Operator, id string) (ops.Batch, error) {
	r, e := f.ReadRecon(ctx, s.Entity, opID(id, "B-"))
	if e != nil {
		return ops.Batch{}, e
	}
	batch := ops.Batch{Summary: opSummary(r.ID, r, len(r.Findings)), Findings: []ops.Finding{}, Cursors: []ops.Cursor{}}
	for _, c := range r.Cursors {
		batch.Cursors = append(batch.Cursors, ops.Cursor{Venue: c.Venue, Account: c.Account, Cursor: c.Cursor})
	}
	for _, x := range r.Findings {
		batch.Findings = append(batch.Findings, opFinding(r.ID, r.Owner, x))
	}
	return batch, nil
}
func (f *Facts) opFollow(ctx context.Context, s ops.Operator, x ops.Followup) (opResult, error) {
	if !s.EntityWide() {
		return opResult{}, opForbidden()
	}
	id := opID(x.Batch, "B-")
	idx := opID(x.FindingID, "D-"+opNumber(id)+"-")
	n := recon.Note{Entity: s.Entity, Actor: s.Actor, OperationID: opRef(s.Actor, x.OperationID), ReportID: id, FindingID: idx, Proof: x.Proof, Reason: x.Reason, Expected: opID(x.ExpectedVersion, "")}
	if !n.Valid() {
		return opResult{}, opInvalid()
	}
	if _, e := f.NoteRecon(ctx, n); e != nil {
		return opResult{}, e
	}
	batch, e := f.opReport(ctx, s, x.Batch)
	if e != nil {
		return opResult{}, e
	}
	if idx > int64(len(batch.Findings)) {
		return opResult{}, ErrInvalid
	}
	line := batch.Findings[idx-1]
	a := ops.Audit{Section: "reconciliations", Kind: "RECON_FOLLOWUP", ResourceID: x.FindingID, Version: line.Version, OldValue: x.ExpectedVersion, NewValue: line.Version}
	return opResult{global: true, Receipt: ops.Receipt{Finding: &line, Audit: &a}}, nil
}
func (f *Facts) opRisk(ctx context.Context, s ops.Operator) (ops.Risk, error) {
	r, e := f.readRiskFrame(ctx, s.Entity, true)
	if e != nil || !s.Has("RECON_READ") {
		return r, e
	}
	raw, e := f.q.LatestReconProblems(ctx, s.Entity)
	if e != nil {
		return ops.Risk{}, e
	}
	var issues struct {
		ID    int64
		Count int
		Items []recon.Finding
	}
	if json.Unmarshal(raw, &issues) != nil {
		return ops.Risk{}, ErrInvalid
	}
	if issues.Count < 0 || issues.Count > 0 && issues.ID <= 0 || issues.Count <= 100 && issues.Count != len(issues.Items) {
		return ops.Risk{}, ErrInvalid
	}
	for _, issue := range issues.Items {
		x := opFinding(0, "", issue)
		r.Differences = append(r.Differences, ops.Difference{Asset: x.Asset, Source: x.Source, Reason: x.Reason, Difference: x.Difference})
	}
	if issues.Count > 100 || issues.Count > 0 && encodedSize(r) > batchMaxBytes {
		r.Differences = []ops.Difference{}
		r.DifferenceSummary = &ops.DifferenceSummary{Batch: "B-" + opNumber(issues.ID), FindingCount: opNumber(int64(issues.Count))}
	}
	return r, nil
}
