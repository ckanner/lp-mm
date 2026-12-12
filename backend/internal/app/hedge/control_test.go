package hedge

import (
	"testing"
	"time"
)

func TestCompleteStopEvidence(t *testing.T) {
	now := time.Unix(123, 0)
	for _, change := range []func(*ProgressSnapshot){
		nil, func(s *ProgressSnapshot) { s.Acks = s.Acks[:1] }, func(s *ProgressSnapshot) { s.Required[0] = "fx" },
		func(s *ProgressSnapshot) { s.Acks[1].ID = "fx" }, func(s *ProgressSnapshot) { s.Acks[1].ID = "other" },
		func(s *ProgressSnapshot) { s.Acks[1].At = now.Add(-time.Microsecond) }, func(s *ProgressSnapshot) { s.Halted = false },
		func(s *ProgressSnapshot) { s.Revision = 0 }, func(s *ProgressSnapshot) { s.Acks = nil; s.Required = nil },
	} {
		x := ProgressSnapshot{Control: Control{ID: "halt", Revision: 1, Halted: true, ChangedAt: now}, Required: []string{"spot", "fx"},
			Acks: []NodeAck{{ID: "fx", At: now}, {ID: "spot", At: now}}}
		if change != nil {
			change(&x)
		}
		if x.AllStopped() != (change == nil) {
			t.Fatal(x)
		}
	}
}
