package reconboard

import (
	"maps"
	"slices"
	"strings"

	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

// OrderSource is an authorized, immutable dispatch identity. It is not a
// field on the imported statement or on the signed correction.
type OrderSource struct {
	OrderKind, Kind, Pair, Venue, Account, Reference string
}

// IsOrderIdentifier uses the original field, never the spelling of its value.
// An ID made entirely of digits does not acquire a monetary unit.
func IsOrderIdentifier(x recon.Finding) bool {
	return x.Check == recon.Order && (x.Kind == "ORDER" && x.Field == "REMOTE_ID" ||
		x.Kind == "FILL" && x.Field == "ORDER_ID")
}

// OrderKeys limits the lookup to canonical internal IDs in the sealed
// material. A statement-only finding never supplies a lookup key.
func (f *Frame) OrderKeys() ([]int64, []int64) {
	orders, fills := map[int64]struct{}{}, map[int64]struct{}{}
	for _, m := range f.Metrics {
		if m.Check != recon.Order {
			continue
		}
		h, part, hasFill := strings.Cut(m.Trace, "/")
		id := parse(h, "H", false)
		if id <= 0 {
			continue
		}
		if hasFill {
			fill := parse(part, "F", false)
			if fill <= 0 {
				continue
			}
			fills[fill] = struct{}{}
		}
		orders[id] = struct{}{}
	}
	return slices.Sorted(maps.Keys(orders)), slices.Sorted(maps.Keys(fills))
}

// Match the cut's original source, not a venue alias or a similarly
// named fill. Local checks never claim to identify an individual fill.
func (f *Frame) orderKind(m recon.Metric) string {
	x := f.OrderSources[m.Trace]
	if m.Check != recon.Order || x.OrderKind != "SPOT" && x.OrderKind != "FX" ||
		x.Pair == "" || x.Pair != m.Asset || x.Venue == "" || x.Account == "" || x.Reference == "" {
		return ""
	}
	if m.Kind == "LOCAL" {
		if x.Kind != "ORDER" || m.Source != (recon.Source{}) || m.Reference != m.Trace || m.Field != "SUM" && m.Field != "REVIEW" {
			return ""
		}
	} else if m.Kind != x.Kind || m.Venue != x.Venue || m.Account != x.Account || m.Reference != x.Reference {
		return ""
	}
	return x.OrderKind
}
