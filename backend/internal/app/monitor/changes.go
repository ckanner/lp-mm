package monitor

import (
	"errors"
	"maps"
	"slices"
)

var ErrObservation = errors.New("invalid or out-of-order monitoring observation")

// Changes reports openings, clearances and previously unseen logins that
// were locked and unlocked between two observations. A clearance carries
// the original opening, so a later recurrence can never close the old one.
type Changes struct {
	Opened     []Fact `json:"opened"`
	Cleared    []Fact `json:"cleared"`
	Historical []Fact `json:"historical"`
}

// State is the immutable checkpoint of one observer for one entity. Start
// with the zero value. Keep the prior checkpoint on read or delivery error.
// This value contains no sessions or raw customer identifiers.
type State struct {
	last  Frame
	open  map[string]Fact
	locks map[string]occurrence
}

// Before a late occurrence arrives, firstSeen is an inclusive upper bound.
type occurrence struct {
	firstSeen, at int64
}

// Advance consumes a complete frame only. A failed, skipped or partially
// decoded read is never a signal to clear prior alerts. Use one writer per
// entity and publish the checkpoint together with its changes.
func (s State) Advance(f Frame) (State, Changes, error) {
	if !opaque(f.Entity) || f.AtUS <= 0 || f.Active == nil || f.Locks == nil ||
		(s.last.Entity != "" && f.Entity != s.last.Entity) || f.AtUS < s.last.AtUS {
		return s, Changes{}, ErrObservation
	}
	d := Changes{Opened: []Fact{}, Cleared: []Fact{}, Historical: []Fact{}}
	if f.AtUS == s.last.AtUS {
		if !slices.Equal(f.Active, s.last.Active) || !slices.Equal(f.Locks, s.last.Locks) {
			return s, Changes{}, ErrObservation
		}
		return s, d, nil
	}
	next := State{
		last: Frame{Entity: f.Entity, AtUS: f.AtUS, Active: slices.Clone(f.Active), Locks: slices.Clone(f.Locks)},
		open: make(map[string]Fact), locks: make(map[string]occurrence),
	}
	maps.Copy(next.locks, s.locks)
	for _, a := range f.Active {
		k := a.Reference
		_, duplicate := next.open[k]
		prior, live := s.open[k]
		_, knownLock := s.locks[k]
		if !valid(a, f.AtUS) || duplicate || (live && prior.Code != a.Code) || (knownLock && !live) {
			return s, Changes{}, ErrObservation
		}
		if live {
			next.open[k] = prior
		} else {
			next.open[k] = a
			d.Opened = append(d.Opened, a)
			if a.Code == "LOGIN_LOCK" {
				next.locks[k] = occurrence{firstSeen: f.AtUS}
			}
		}
	}
	seen := make(map[string]bool)
	for _, lock := range f.Locks {
		k := lock.Reference
		entry, known := next.locks[k]
		if lock.Code != "LOGIN_LOCK" || !opaque(k) || lock.AtUS <= 0 || lock.AtUS > f.AtUS || seen[k] ||
			(known && lock.AtUS > entry.firstSeen) || (entry.at != 0 && entry.at != lock.AtUS) ||
			(!known && (s.open[k].Code != "" || next.open[k].Code != "")) {
			return s, Changes{}, ErrObservation
		}
		if !known {
			d.Historical = append(d.Historical, lock)
			entry.firstSeen = f.AtUS
		}
		seen[k] = true
		entry.at = lock.AtUS
		next.locks[k] = entry
	}
	for _, a := range s.last.Active {
		if _, ok := next.open[a.Reference]; !ok {
			d.Cleared = append(d.Cleared, s.open[a.Reference])
		}
	}
	return next, d, nil
}
