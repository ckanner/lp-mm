package inbox

import (
	"context"
	"fmt"
	"time"
)

// Retry says when a failed event is tried again and when a person has to look.
// The zero value tries again at once and never gives up, which suits only tests.
type Retry struct {
	Limit      int           // Failures before the event is suspended.
	First, Max time.Duration // The delay doubles with every attempt, up to Max.
	Lease      time.Duration // How long one attempt keeps the event to itself.
}

func (r Retry) Valid() bool { return r.Limit > 0 && r.First > 0 && r.Max >= r.First && r.Lease > 0 }

// Delay is the wait after that many attempts.
func (r Retry) Delay(attempts int) time.Duration {
	d := r.First
	for ; attempts > 1 && d < r.Max; attempts-- {
		d *= 2
	}
	return min(d, r.Max)
}

// Incomparable is the error behind ErrIncomparable. It names the key versions to
// configure, and neither the content nor a digest.
type Incomparable struct {
	Subject string
	Source  Source // Empty if the event itself could not be opened.
	Missing []int32
}

func (e *Incomparable) Error() string {
	return fmt.Sprintf("%v: %s needs %v", ErrIncomparable, e.Subject, e.Missing)
}
func (e *Incomparable) Unwrap() error { return ErrIncomparable }

type IncidentKind string

const (
	// KeyMissing repeats with every attempt until the old key is back. Nothing
	// has been decided and the funds stay reserved.
	KeyMissing IncidentKind = "KEY_MISSING"
	// NeedsPerson means that an event has failed too often and waits for Release, or
	// that it is about something that has ended here without an answer.
	NeedsPerson IncidentKind = "NEEDS_PERSON"
	// Refused means that the store could not hold what a genuine event says. Its
	// bytes are filed as unreadable, under the subject of the incident.
	Refused IncidentKind = "REFUSED"
	// Unfiled means that a genuine event was not stored at all. Only the provider has
	// it now. Subject is the digest of its bytes.
	Unfiled IncidentKind = "UNFILED"
	// Unheard means that a genuine event names something that nobody here has heard
	// of, and Crowded that too many questions are open already. Nobody asks the
	// provider about either.
	Unheard IncidentKind = "UNKNOWN_REFERENCE"
	Crowded IncidentKind = "OVERLOADED"
)

// Incident is safe to log and to count: it holds identifiers only.
type Incident struct {
	Kind    IncidentKind
	Subject string
	Source  Source
	Missing []int32
}

// Alarm must reach the people on duty. It is called while a transaction may be
// open, so it may not wait for anything.
type Alarm func(context.Context, Incident)

// Backlog counts the events that are not processed. Unlike an Alarm it survives a
// restart, so a monitor can read it at any time.
type Backlog struct {
	Waiting    int64 // Including those whose next attempt is not due.
	KeyMissing int64 // The part of Waiting that failed for want of a key.
	Suspended  int64
	Oldest     time.Time // When the oldest of all these arrived. Zero if there is none.
}
