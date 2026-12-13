package monitor

import (
	"encoding/hex"
	"strings"
)

// Frame is an internal, single-entity observation. Replace an active
// set only on a successful complete read. Locks are immutable events from an
// inclusive lookback window and must never be treated as current lock state.
// Both entity and references are opaque. Deduplicate by reference, not time.
type Frame struct {
	Entity string `json:"entity"`
	AtUS   int64  `json:"atUs"`
	Active []Fact `json:"active"`
	Locks  []Fact `json:"locks"`
}

// AtUS is the observation time in Active and the original event time in Locks.
type Fact struct {
	Code      string `json:"code"`
	Reference string `json:"reference"`
	AtUS      int64  `json:"atUs"`
}

func opaque(s string) bool {
	_, err := hex.DecodeString(s)
	return len(s) == 64 && err == nil && strings.ToLower(s) == s
}

func valid(f Fact, at int64) bool {
	switch f.Code {
	case "LOGIN_LOCK", "HALTED", "USD_LIMIT", "LATE_DELIVER", "LATE_RECEIVE", "NEAR_LIMIT", "DOWNGRADE_GAP":
		return f.AtUS == at && opaque(f.Reference)
	}
	return false
}
