// Package inbox consumes authenticated provider events exactly once and merges
// every observation about one subject, whichever way it arrived.
package inbox

import (
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Stage orders the facts of one subject. A final fact is never replaced.
type Stage uint8

const (
	None Stage = iota
	Open
	Final
)

// Channel is the way an observation reached the platform.
type Channel string

const (
	Response  Channel = "RESPONSE" // The synchronous answer to a request.
	Webhook   Channel = "WEBHOOK"
	Query     Channel = "QUERY"
	Statement Channel = "STATEMENT"
)

// Source says where an observation comes from. Reference is the event number of
// a webhook. The other channels have no such number and may leave it empty.
type Source struct {
	Channel   Channel
	Reference string
}

func (s Source) valid() bool {
	switch s.Channel {
	case Response, Query, Statement:
		return true
	case Webhook:
		return s.Reference != ""
	}
	return false
}

// Fact is the latest accepted knowledge about one subject, such as a payout.
type Fact struct {
	Subject string
	Stage   Stage
	Outcome string
	// Content covers what can never change about the subject. For a payout that
	// is the asset, network, requested amount and receiver.
	Content ports.Digest
	// Proof covers what only a final fact has: the external transaction number,
	// or the bank details of an opened account.
	Proof ports.Digest
	// Progress is the amount already paid, which can only grow.
	Progress amount.Decimal
	// Cost is what the channel charges the platform. It alone may be corrected.
	Cost ports.Money

	// Source and At describe the observation and are not compared.
	Source Source
	At     time.Time
}

// essence drops what may differ between two reports of the same fact.
func (f Fact) essence() Fact {
	f.Source, f.At = Source{}, time.Time{}
	return f
}

type Disposition string

const (
	Applied   Disposition = "APPLIED"
	Unchanged Disposition = "UNCHANGED" // Another observation already reported the same fact.
	Stale     Disposition = "STALE"     // Late or empty. Recorded and otherwise ignored.
	// CostAdjusted changes the channel cost and nothing else.
	CostAdjusted Disposition = "COST_ADJUSTED"
	// Divergent contradicts what is known, for example a failure after a proven
	// payment, or another amount for the same transfer. The known fact stays and
	// a person has to look.
	Divergent Disposition = "DIVERGENT"
	// Unreadable is a genuine event that cannot be interpreted. A person has to
	// look, and trying again would not help.
	Unreadable Disposition = "UNREADABLE"
)

// Merge decides what an observation may change, whatever order observations
// arrive in. Changed content is divergent even if the observation is late.
func Merge(known, next Fact) Disposition {
	known, next, older := known.essence(), next.essence(), next.At.Before(known.At)
	grown := next.Progress.Cmp(known.Progress)
	charged := known
	charged.Cost = next.Cost
	switch {
	case next.Stage == None:
		return Stale
	case known.Stage == None:
		return Applied
	case next.Content != known.Content:
		return Divergent
	case next == known:
		return Unchanged
	case next == charged:
		if older {
			return Stale // The corrected cost is known already.
		}
		return CostAdjusted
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
