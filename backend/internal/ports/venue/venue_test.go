package venue

import "testing"

func TestTerminalEvidence(t *testing.T) {
	var empty Evidence
	if empty.State != Unknown {
		t.Fatal("zero evidence must be unknown")
	}
	for state, terminal := range map[State]bool{
		Unknown: false, Accepted: false, Partial: false, Rejected: true, Filled: true, Canceled: true, "unmapped": false,
	} {
		if state.Terminal() != terminal {
			t.Fatalf("terminal %s", state)
		}
	}
}
