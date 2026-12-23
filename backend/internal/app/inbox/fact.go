// Package inbox consumes authenticated provider events exactly once.
package inbox

import (
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

// Stage orders the facts of one subject. A final fact is never replaced.
type Stage uint8

const (
	None Stage = iota
	Open
	Final
)

// Fact is the latest accepted knowledge about one subject, such as a payout.
// Progress is the amount already paid, which can only grow.
type Fact struct {
	Subject  string
	Stage    Stage
	Outcome  string
	Progress amount.Decimal
}

type Disposition string

const (
	Applied   Disposition = "APPLIED"
	Unchanged Disposition = "UNCHANGED" // Another event already reported the same fact.
	Stale     Disposition = "STALE"     // Late or empty. Recorded and otherwise ignored.
	// Divergent contradicts what is known, for example a failure after a proven
	// payment. The known fact stays and a person has to look.
	Divergent Disposition = "DIVERGENT"
)

// Merge decides what an event may change, whatever order events arrive in.
func Merge(known, next Fact) Disposition {
	grown := next.Progress.Cmp(known.Progress)
	switch {
	case next.Stage == None:
		return Stale
	case next == known:
		return Unchanged
	case known.Stage == None:
		return Applied
	case known.Stage == Final:
		if next.Stage == Final || grown > 0 {
			return Divergent
		}
		return Stale
	case next.Stage == Final:
		if grown < 0 {
			return Divergent
		}
		return Applied
	case grown > 0:
		return Applied
	}
	return Stale
}
