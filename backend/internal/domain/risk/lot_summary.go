package risk

import (
	"slices"
	"strconv"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

var lotUnit, _ = amount.ParsePositive("0.000000000000000001", amount.MaxScale)

// LotSummary describes the open lots of one locked position. FirstImmediate
// and FirstDelayed are the earliest deadlines for zero and positive waits
// respectively (zero means absent). Pending contains exactly the lots due
// strictly after LastOpened, the earliest admissible decision time.
type LotSummary struct {
	Count                                    int64
	Total                                    amount.Decimal
	FirstImmediate, FirstDelayed, LastOpened time.Time
	Pending                                  []Lot
}

// A copy with a different owner, revision or side cannot reuse the summary.
type boundLots struct {
	LotSummary
	key      Key
	revision int64
	net      amount.Decimal
}

// WithLotSummary binds snapshot evidence for decisions and accounting only.
// The caller must obtain the complete Pending set and all aggregates from
// the same locked snapshot. No individual expired lot can be reconstructed.
func (p Position) WithLotSummary(s LotSummary) (Position, error) {
	if p.summary != nil || len(p.Lots) != 0 || s.Count <= 0 || s.Count > p.Revision || s.Total.Sign() <= 0 || s.Total != p.Net.Abs() || !s.valid() {
		return Position{}, ErrInvalid
	}
	s.Pending = slices.Clone(s.Pending)
	p.summary = &boundLots{s, p.Key, p.Revision, p.Net}
	if !p.Valid() {
		return Position{}, ErrInvalid
	}
	return p, nil
}

func (s LotSummary) valid() bool {
	last := s.LastOpened
	if !instant(last) || !s.FirstImmediate.IsZero() && (!instant(s.FirstImmediate) || s.FirstImmediate.After(last)) ||
		!s.FirstDelayed.IsZero() && !instant(s.FirstDelayed) || int64(len(s.Pending)) > s.Count {
		return false
	}
	remaining := s.Total
	latestKnown := s.FirstImmediate.Equal(last)
	seen := make(map[int64]bool, len(s.Pending))
	var earliest time.Time
	for _, l := range s.Pending {
		if l.EventID <= 0 || seen[l.EventID] || l.Quantity.Sign() <= 0 || !bounded(l.Quantity) ||
			!instant(l.OpenedAt) || l.OpenedAt.After(last) || !instant(l.DueAt) || !l.DueAt.After(last) {
			return false
		}
		seen[l.EventID] = true
		latestKnown = latestKnown || l.OpenedAt.Equal(last)
		earliest = earlier(earliest, l.DueAt)
		remaining, _ = remaining.Sub(l.Quantity)
	}
	// An expired delayed lot opened strictly before LastOpened. The
	// latest opening must be pending or immediate. Count the minimum
	// distinct expired rows required by the two extrema and LastOpened.
	var required int64
	if !s.FirstImmediate.IsZero() {
		required++
		if !latestKnown {
			required++
		}
	} else if !latestKnown {
		return false
	}
	if !s.FirstDelayed.IsZero() && !s.FirstDelayed.After(last) {
		required++
	} else if !s.FirstDelayed.Equal(earliest) {
		return false
	}
	expired := s.Count - int64(len(s.Pending))
	if required == 0 {
		return expired == 0 && remaining.Sign() == 0
	}
	if expired < required || remaining.Sign() <= 0 {
		return false
	}
	if expired == 1 {
		return bounded(remaining)
	}
	// Every omitted row must represent at least one unit at scale 18.
	count, _ := amount.ParsePositive(strconv.FormatInt(expired, 10), 0)
	minimum, _ := count.Mul(lotUnit)
	return remaining.Cmp(minimum) >= 0
}

func (s LotSummary) due(at time.Time, band amount.Decimal) (time.Time, amount.Decimal) {
	due := s.FirstDelayed
	if band.Sign() == 0 {
		// All units are targeted already. Only a positive wait can
		// escalate the mode and its earliest deadline suffices.
		if !due.IsZero() && !at.Before(due) {
			return due, s.Total
		}
		return due, amount.Decimal{}
	}
	if !s.FirstImmediate.IsZero() {
		due = earlier(due, s.FirstImmediate)
	}
	expired := s.Total
	for _, l := range s.Pending {
		if at.Before(l.DueAt) {
			expired, _ = expired.Sub(l.Quantity)
		}
	}
	return due, expired
}
