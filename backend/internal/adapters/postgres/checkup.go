package postgres

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/checkup"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

// ReadCheckup must use a single database statement. A partially authorized
// checklist could falsely report that an entire legal entity is ready.
func (f *Facts) ReadCheckup(ctx context.Context, s ops.Operator, q ops.Query) (checkup.Report, error) {
	if !s.Valid() || !s.EntityWide() || !s.Has("OPS_CONTEXT") || !s.Has("CHECKS_READ") || !s.Has("REGISTRY_READ") || !s.Has("CONFIG_READ") || !s.Has("BENEFICIARY_READ") {
		return checkup.Report{}, opForbidden()
	}
	if q.Resource != "checkup" || q.ID != "" || q.Section != "" && q.Section != "RED" && q.Section != "YELLOW" {
		return checkup.Report{}, opInvalid()
	}
	if _, err := amount.FiatScale(q.Currency); q.Currency != "" && err != nil {
		return checkup.Report{}, opInvalid()
	}
	c, size, e := pageFor(s, q)
	if e != nil {
		return checkup.Report{}, e
	}
	row, e := f.q.InspectSettings(ctx, s.Entity)
	if e != nil {
		return checkup.Report{}, e
	}
	var cut struct {
		checkup.Snapshot
		RouteBooks []json.RawMessage
	}
	if json.Unmarshal(row.Snapshot, &cut) != nil || cut.Entity != s.Entity {
		return checkup.Report{}, ErrInvalid
	}
	cut.InvalidBooks = checkRouteBooks(cut.Profile.Routes, cut.RouteBooks, row.Captured)
	report, e := checkup.Evaluate(checkup.Input{Snapshot: cut.Snapshot, Prices: quotePrices(cut.RouteBooks, row.Captured), AsOf: time.UnixMicro(row.Captured).UTC(), SimulatedCurrency: q.Currency})
	if e == checkup.ErrNotCandidate {
		if c.Last != "" {
			return checkup.Report{}, opError("VERSION_CONFLICT")
		}
		return checkup.Report{}, opInvalid()
	}
	if e != nil {
		return checkup.Report{}, ErrInvalid
	}
	// The configuration can remain unchanged while a specification expires.
	// Pin both the configuration and the resulting set of diagnoses.
	ids := []string{"checkup", report.Revision, opNumber(int64(size))}
	filtered := report.Items[:0]
	for _, item := range report.Items {
		ids = append(ids, item.ID)
		if q.Section == "" || q.Section == item.Severity {
			filtered = append(filtered, item)
		}
	}
	key := strings.TrimPrefix(cashReference("checkup", ids...), "checkup:")
	var start int64
	if c.Last != "" {
		if c.Last != key {
			return checkup.Report{}, opError("VERSION_CONFLICT")
		}
		start = c.At
	}
	var end int64
	report.Items, end, e = boardSlice(filtered, start, int64(size))
	if e != nil {
		return checkup.Report{}, e
	}
	if end > 0 {
		c.Last, c.At = key, end
		report.NextCursor = c.encode()
	}
	return report, nil
}
