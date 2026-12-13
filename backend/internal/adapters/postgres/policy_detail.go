package postgres

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

func namedChoice(kind string) bool {
	return kind == "QUOTE_TEMPLATE" || kind == "RATING"
}

// describe uses the exact frame of the read or locked write. Only the
// selected resource and the intersection of approved names are projected.
// Source revision is essential when an importer reuses a template name.
func (f *boardField) describe(entity string) error {
	var selections []board.Selection
	var err error
	revision := f.original.Version
	switch f.Kind {
	case setupKind:
		g := f.original.setup
		selections = []board.Selection{{Value: f.Value}}
		for _, candidate := range g.Offers {
			selections = append(selections, candidate.detail(g.Fiat))
		}
	case "RATING":
		selections, err = f.ratingSelections()
	case "QUOTE_TEMPLATE":
		selections, err = f.priceSelections()
	case "SCHEDULE":
		if f.original.calendar == nil {
			return opInvalid()
		}
		revision = f.original.calendar.Revision
		selections, err = f.timeSelections()
	default:
		return nil
	}
	if err != nil {
		return err
	}
	parts := []any{entity, f.ResourceID, f.Version, revision, selections}
	if f.original.setup != nil {
		// The executable bindings are intentionally absent from the public
		// selection but must remain part of the reviewed fingerprint.
		parts = append(parts, f.original.setup)
	}
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	f.Detail = &board.RuleDetail{Fingerprint: hex.EncodeToString(sum[:]), Current: selections[0], Options: selections[1:]}
	// A locked write deliberately omits historical attribution. Use the
	// same conservative projection on both paths: a full public alias,
	// the UTC timestamp, a bigint revision and the longer read-only flag.
	// None of these placeholders is returned, stored or fingerprinted.
	budget := f.Rule
	budget.Actor, budget.UpdatedAt = strings.Repeat("a", 64), boardTime(1)
	budget.Version, budget.Editable = "9223372036854775807", false
	row, _ := json.Marshal(budget)
	if len(row)+1 > boardByteLimit {
		return opError("REPORT_TOO_LARGE")
	}
	return nil
}

func (f boardField) ratingSelections() ([]board.Selection, error) {
	var policy capacity.Policy
	var factors map[string]string
	if json.Unmarshal(f.original.Policy, &policy) != nil || policy.Mode != capacity.Deposit || policy.Rating != f.Value || json.Unmarshal(f.original.Choices, &factors) != nil {
		return nil, opInvalid()
	}
	out := make([]board.Selection, 0, len(f.Options)+1)
	for i, name := range append([]string{f.Value}, f.Options...) {
		factor := factors[name]
		if i == 0 {
			factor = policy.Multiplier
		}
		if _, err := amount.ParsePositive(factor, amount.MaxScale); err != nil {
			return nil, opInvalid()
		}
		out = append(out, board.Selection{Value: name, Multiplier: factor})
	}
	return out, nil
}

func (f boardField) priceSelections() ([]board.Selection, error) {
	var policy orders.Policy
	var templates map[string][]orders.Tier
	if json.Unmarshal(f.original.Policy, &policy) != nil || json.Unmarshal(f.original.Choices, &templates) != nil {
		return nil, opInvalid()
	}
	out := make([]board.Selection, 0, len(f.Options)+1)
	for i, name := range append([]string{f.Value}, f.Options...) {
		tiers, limit := templates[name], 4
		if i == 0 {
			tiers, limit = policy.Tiers, 5
		}
		if len(tiers) < 1 || len(tiers) > limit {
			return nil, opInvalid()
		}
		v := board.Selection{Value: name}
		for _, t := range tiers {
			v.Tiers = append(v.Tiers, board.Tier{Through: t.Through, ExtraBPS: t.ExtraBPS})
		}
		out = append(out, v)
	}
	return out, nil
}

func (f boardField) timeSelections() ([]board.Selection, error) {
	out := make([]board.Selection, 0, len(f.Options)+1)
	// Each window requires two 27-byte UTC values and field names. Bound
	// allocation first, then enforce the exact encoded byte count above.
	remaining := boardByteLimit / 64
	windows := func(in []catalog.Window) []board.Window {
		// The contract has a four-digit UTC year. Valid calendars are ordered.
		if len(in) > 0 && time.UnixMicro(in[len(in)-1].End).UTC().Year() > 9999 {
			return nil
		}
		spans := make([]board.Window, len(in))
		for i, w := range in {
			spans[i] = board.Window{Start: boardTime(w.Start), End: boardTime(w.End)}
		}
		return spans
	}
	for _, name := range append([]string{f.Value}, f.Options...) {
		p := f.original.calendar.Schedules[name]
		remaining -= len(p.Hours.Sessions) + len(p.Pauses)
		if remaining < 0 {
			return nil, opError("REPORT_TOO_LARGE")
		}
		if !p.Enabled || !p.Valid() {
			return nil, opInvalid()
		}
		s := &board.Schedule{Zone: "UTC", Always: p.Hours.Always, MaxLevels: p.MaxLevels, Sessions: windows(p.Hours.Sessions), Pauses: windows(p.Pauses)}
		if s.Sessions == nil || s.Pauses == nil {
			return nil, opInvalid()
		}
		out = append(out, board.Selection{Value: name, Schedule: s})
	}
	return out, nil
}
