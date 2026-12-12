package hedge

import "time"

// Control fences an entire entity. A writer is a fresh, non-reusable
// process incarnation assigned by the operator, never a client identifier.
type Control struct {
	Entity, ID, Writer string
	Revision           int64
	Halted             bool
	ChangedAt          time.Time
}

// Command is server-side. Permissions, worker identities and reconciliation
// approval must come from independently authenticated operator state.
type Command struct {
	Entity, ID, Actor, Writer, Reason string
	Halt                              bool
	Expected                          int64
	Required                          []string
	CanHalt, CanResume, Reconciled    bool
}

type NodeAck struct {
	ID string
	At time.Time
}

// ProgressSnapshot is historical evidence for one command. Always use the
// latest ExecutionState separately to decide if new work can be accepted.
type ProgressSnapshot struct {
	Control
	Required []string
	Acks     []NodeAck
}

// AllStopped is true only for a complete historical stop proof. A stale
// snapshot must not be mistaken for the entity's current authority.
func (s ProgressSnapshot) AllStopped() bool {
	if !s.Halted || s.Revision <= 0 || s.ID == "" || s.ChangedAt.IsZero() || len(s.Required) == 0 || len(s.Acks) != len(s.Required) {
		return false
	}
	missing := make(map[string]bool, len(s.Required))
	for _, node := range s.Required {
		if !token.MatchString(node) || missing[node] {
			return false
		}
		missing[node] = true
	}
	for _, a := range s.Acks {
		if !missing[a.ID] || a.At.Before(s.ChangedAt) {
			return false
		}
		delete(missing, a.ID)
	}
	return len(missing) == 0
}
