// Package inbox consumes authenticated provider events exactly once and merges
// every observation about one subject, whichever way it arrived.
package inbox

import (
	"cmp"
	"fmt"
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
	Webhook   Channel = "WEBHOOK"  // Only in an Incident and for an unreadable event. No fact comes from it.
	Query     Channel = "QUERY"
	Statement Channel = "STATEMENT"
	Operator  Channel = "OPERATOR" // Something that people have decided here.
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
	}
	return false // A message is no source. See Listener.
}

// Fact is the latest accepted knowledge about one subject, such as a payout.
type Fact struct {
	Subject string
	Stage   Stage
	Outcome string
	// Progress is the amount already paid, which can only grow.
	Progress amount.Decimal
	// Registered means that Content has the receiver of the platform's own Intent.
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
	// CostAt, CostStage and CostProgress say which observation it came with,
	// which need not be the one behind the state.
	Cost         ports.Money
	CostAt       time.Time
	CostStage    Stage
	CostProgress amount.Decimal
	// CostConflicts are the IDs that a handler has already been told about.
	CostConflicts []string

	Source Source // The last observation that changed anything.
}

// Equal compares every field.
func (f Fact) Equal(o Fact) bool {
	return f.Subject == o.Subject && f.Stage == o.Stage && f.Outcome == o.Outcome && f.Progress == o.Progress && f.Registered == o.Registered && f.Unverified == o.Unverified && f.At.Equal(o.At) &&
		maps.Equal(f.Content, o.Content) && f.Cost == o.Cost && f.CostAt.Equal(o.CostAt) && f.CostStage == o.CostStage && f.CostProgress == o.CostProgress &&
		slices.Equal(f.CostConflicts, o.CostConflicts) && f.Source == o.Source
}

type Disposition string

const (
	Applied   Disposition = "APPLIED"   // The state moved on.
	Unchanged Disposition = "UNCHANGED" // Another observation already reported the same fact.
	Stale     Disposition = "STALE"     // Late or empty. Recorded and otherwise ignored.
	// CostAdjusted changes the channel cost and leaves the state alone.
	CostAdjusted Disposition = "COST_ADJUSTED"
	// CostDivergent brings a cost that contradicts the known one, and nothing
	// else. Together with progress the disposition is APPLIED. Either way
	// Change.CostConflict is set.
	CostDivergent Disposition = "COST_DIVERGENT"
	// Completed adds content that was missing, registers the intent, or confirms
	// the receiver of an unverified state. The state and the cost stay.
	Completed Disposition = "COMPLETED"
	// Divergent contradicts what is known, for example a failure after a proven
	// payment, or another amount for the same transfer. The known fact stays and
	// a person has to look.
	Divergent Disposition = "DIVERGENT"
	// Unreadable is a genuine event that cannot be interpreted. A person has to
	// look, and trying again would not help.
	Unreadable Disposition = "UNREADABLE"

	// The other events end in one of these, because a message is no observation.
	// Triggered means that the provider is asked about it.
	Triggered Disposition = "TRIGGERED"
	// UnknownReference names nothing that belongs to the platform.
	UnknownReference Disposition = "UNKNOWN_REFERENCE"
	// Overloaded means that too many questions are open already.
	Overloaded Disposition = "OVERLOADED"
	// Unasked names something of ours that has ended without an answer. Nobody asks
	// about it, and a person is told.
	Unasked Disposition = "ENDED"
)

// CostConflict is a cost in another currency, or two values for the same state at
// the same moment. The known cost stays until a person has decided. It never
// holds back the state or the amount paid.
type CostConflict struct {
	ID                  string // The same for every repetition of this report.
	Known, Reported     ports.Money
	KnownAt, ReportedAt time.Time
}

// Merged is the result of one comparison. After is the fact to store. Only for
// DIVERGENT it is the contradicting report, and Differs names what it contradicts.
type Merged struct {
	Disposition Disposition
	After       Fact
	Differs     []string
	// CostConflict is set the first time. ConflictID is also set for repetitions.
	CostConflict *CostConflict
	ConflictID   string
}

// Merge decides what an observation may change, whatever order observations
// arrive in. State, content and cost are judged one by one: a late state may
// still bring the first cost, and a new state may bring an outdated one.
func (s *Sealer) Merge(known Fact, e Evidence) (Merged, error) {
	if !s.usable() {
		return Merged{}, ErrUnconfigured
	}
	next := e.Fact
	if next.Registered && e.Content["target"] == (ports.Secret{}) {
		return Merged{}, ErrInvalid // An intent without a receiver would vouch for any.
	}
	if next.Stage == None {
		return Merged{Disposition: Stale, After: known}, nil
	}
	var differs []string
	next.Content = make(map[string]Seal)
	content, added := make(map[string]Seal), false
	var missing []int32
	maps.Copy(content, known.Content)
	for _, name := range slices.Sorted(maps.Keys(e.Content)) {
		value := e.Content[name]
		if value == (ports.Secret{}) {
			continue // Missing is not different.
		}
		next.Content[name] = seal(s.current, s.keys[s.current], next.Subject, name, value)
		if old, reported := known.Content[name]; !reported {
			added = true
		} else if key, ok := s.keys[old.Version]; !ok {
			missing = append(missing, old.Version)
		} else if seal(old.Version, key, next.Subject, name, value) != old {
			differs = append(differs, name)
		}
		content[name] = next.Content[name]
	}
	d := advance(known, next)
	if d == Divergent {
		differs = append(differs, "state")
	}
	if len(differs) > 0 {
		return Merged{Disposition: Divergent, After: next, Differs: differs}, nil
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return Merged{}, &Incomparable{Subject: next.Subject, Missing: slices.Compact(missing)}
	}
	// The mark alone proves nothing: the registered receiver has to be there too.
	_, sealed := known.Content["target"]
	registered := known.Registered && sealed
	if _, named := next.Content["target"]; named && registered {
		next.Unverified = false // It was compared above.
	}
	added = added || next.Registered && !registered
	confirmed := d == Unchanged && known.Unverified && !next.Unverified
	after, conflict := charge(known, next)
	out := Merged{}
	if conflict != nil {
		out.ConflictID = conflict.ID
		if !slices.Contains(known.CostConflicts, conflict.ID) {
			out.CostConflict = conflict
			after.CostConflicts = append(slices.Clone(known.CostConflicts), conflict.ID)
		}
	}
	switch {
	case d == Applied:
		after.Stage, after.Outcome, after.Progress, after.Unverified, after.At = next.Stage, next.Outcome, next.Progress, next.Unverified, next.At
	case after.Cost != known.Cost:
		d = CostAdjusted
	case added || confirmed:
		d = Completed
	case out.CostConflict != nil:
		d = CostDivergent
	}
	if confirmed {
		after.Unverified = false
	}
	if d != Unchanged && d != Stale {
		after.Source = next.Source
	}
	after.Subject, after.Content, after.Registered = next.Subject, content, registered || next.Registered
	out.Disposition, out.After = d, after
	return out, nil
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

// charge returns the known fact with the cost to keep. That is the one with the
// latest observation time. Provider clocks often count whole seconds, so within
// one moment the cost of the more advanced state counts, because costs are
// totals. The first reported cost counts whatever its time is.
func charge(known, next Fact) (Fact, *CostConflict) {
	none := ports.Money{}
	if next.Cost == none {
		return known, nil
	}
	order := cmp.Or(next.At.Compare(known.CostAt), cmp.Compare(next.Stage, known.CostStage), next.Progress.Cmp(known.CostProgress))
	id := next.Subject + "#cost:" + next.Cost.Asset + ":" + next.Cost.Value.String()
	conflict := &CostConflict{Known: known.Cost, Reported: next.Cost, KnownAt: known.CostAt, ReportedAt: next.At}
	switch {
	case known.Cost == none:
	case next.Cost.Asset != known.Cost.Asset:
		conflict.ID = id // Queries repeat it with a new time each.
		return known, conflict
	case order == 0 && next.Cost != known.Cost:
		conflict.ID = fmt.Sprintf("%s@%s/%d/%s", id, next.At.UTC().Format(time.RFC3339Nano), next.Stage, next.Progress)
		return known, conflict
	case order < 0:
		return known, nil
	}
	known.Cost, known.CostAt, known.CostStage, known.CostProgress = next.Cost, next.At, next.Stage, next.Progress
	return known, nil
}
