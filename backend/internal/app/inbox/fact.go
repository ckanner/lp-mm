// Package inbox consumes authenticated provider events exactly once and merges
// every observation about one subject, whichever way it arrived.
package inbox

import (
	"maps"
	"slices"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Stage orders the facts of one subject. A final fact is never replaced.
type Stage uint8

const (
	None    Stage = iota
	Planned       // The platform has registered what it is about to request.
	Open
	Final
)

// Channel is the way an observation reached the platform.
type Channel string

const (
	Request   Channel = "REQUEST"  // The platform's own intent, before it is sent.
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
	case Request, Response, Query, Statement:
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
	// Progress is the amount already paid, which can only grow.
	Progress amount.Decimal
	// Registered means that the platform's own Intent is part of Content.
	Registered bool
	// Unverified means that the receiver behind this state has not been compared
	// with the registered one, because the report did not name it or nothing was
	// registered. It is no contradiction, and it is not a successful check
	// either: query the payout by its number.
	Unverified bool
	At         time.Time // When this state was observed.

	// Content seals what can never change about the subject, by name. A name that
	// is missing has not been reported yet.
	Content map[string]Seal

	// Cost is what the channel charges the platform in total. The zero Money has
	// not been reported. It alone may be corrected, by the later observation.
	Cost   ports.Money
	CostAt time.Time

	Source Source // The last observation that changed anything.
}

// Equal compares every field.
func (f Fact) Equal(o Fact) bool {
	return f.Subject == o.Subject && f.Stage == o.Stage && f.Outcome == o.Outcome && f.Progress == o.Progress && f.Registered == o.Registered && f.Unverified == o.Unverified && f.At.Equal(o.At) &&
		maps.Equal(f.Content, o.Content) && f.Cost == o.Cost && f.CostAt.Equal(o.CostAt) && f.Source == o.Source
}

type Disposition string

const (
	Applied   Disposition = "APPLIED"   // The state moved on.
	Unchanged Disposition = "UNCHANGED" // Another observation already reported the same fact.
	Stale     Disposition = "STALE"     // Late or empty. Recorded and otherwise ignored.
	// CostAdjusted changes the channel cost and leaves the state alone.
	CostAdjusted Disposition = "COST_ADJUSTED"
	// Completed adds content that was missing, registers the intent, or confirms the receiver of an
	// unverified state. The state and the cost stay.
	Completed Disposition = "COMPLETED"
	// Divergent contradicts what is known, for example a failure after a proven
	// payment, or another amount for the same transfer. The known fact stays and
	// a person has to look.
	Divergent Disposition = "DIVERGENT"
	// Unreadable is a genuine event that cannot be interpreted. A person has to
	// look, and trying again would not help.
	Unreadable Disposition = "UNREADABLE"
)

// Merged is the result of one comparison. After is the fact to store. Only for
// DIVERGENT it is the contradicting report, and Differs names what it contradicts.
type Merged struct {
	Disposition Disposition
	After       Fact
	Differs     []string
}

// Merge decides what an observation may change, whatever order observations
// arrive in. State, content and cost are judged one by one: a late state may
// still bring the first cost, and a new state may bring an outdated one.
func (s *Sealer) Merge(known Fact, e Evidence) (Merged, error) {
	next := e.Fact
	if next.Stage == None {
		return Merged{Disposition: Stale, After: known}, nil
	}
	var differs []string
	next.Content = make(map[string]Seal)
	content, added, incomparable := make(map[string]Seal), false, false
	maps.Copy(content, known.Content)
	for _, name := range slices.Sorted(maps.Keys(e.Content)) {
		value := e.Content[name]
		if value == (ports.Secret{}) {
			continue // Missing is not different.
		}
		next.Content[name], _ = s.seal(s.current, next.Subject, name, value)
		if old, reported := known.Content[name]; reported {
			again, ok := s.seal(old.Version, next.Subject, name, value)
			incomparable = incomparable || !ok
			if ok && again != old {
				differs = append(differs, name)
			}
		} else {
			added = true
		}
		content[name] = next.Content[name]
	}
	d := advance(known, next)
	if d == Divergent {
		differs = append(differs, "state")
	}
	cost, at, contradiction := charge(known, next)
	if contradiction {
		differs = append(differs, "cost")
	}
	if len(differs) > 0 {
		return Merged{Divergent, next, differs}, nil
	}
	if incomparable {
		return Merged{}, ErrIncomparable
	}
	if _, named := next.Content["target"]; named && known.Registered {
		next.Unverified = false // It was compared above.
	}
	added = added || next.Registered && !known.Registered
	after := known
	confirmed := d == Unchanged && known.Unverified && !next.Unverified
	switch {
	case d == Applied:
		after = next
	case cost != known.Cost:
		d = CostAdjusted
	case added || confirmed:
		d = Completed
	}
	if confirmed {
		after.Unverified = false
	}
	if d != Unchanged && d != Stale {
		after.Source = next.Source
	}
	after.Content, after.Cost, after.CostAt = content, cost, at
	after.Registered = known.Registered || next.Registered
	return Merged{Disposition: d, After: after}, nil
}

// advance judges the state alone.
func advance(known, next Fact) Disposition {
	grown := next.Progress.Cmp(known.Progress)
	switch {
	case known.Stage == None:
		return Applied
	case next.Stage == known.Stage && next.Outcome == known.Outcome && grown == 0:
		return Unchanged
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
	case known.Stage < next.Stage || grown > 0:
		return Applied
	}
	return Stale
}

// charge keeps the cost with the latest observation time, independent of the
// state it came with. The first reported cost counts whatever its time is.
func charge(known, next Fact) (cost ports.Money, at time.Time, contradiction bool) {
	none := ports.Money{}
	newer := next.At.After(known.CostAt)
	switch {
	case next.Cost == none:
		return known.Cost, known.CostAt, false
	case known.Cost == none:
		return next.Cost, next.At, false
	case next.Cost.Asset != known.Cost.Asset, next.Cost != known.Cost && next.At.Equal(known.CostAt):
		return known.Cost, known.CostAt, true
	case newer:
		return next.Cost, next.At, false
	}
	return known.Cost, known.CostAt, false
}
