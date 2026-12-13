package policyboard

import "regexp"

var detailDigest = regexp.MustCompile("^[0-9a-f]{64}$")

// Empty proofs remain decodable for pre-upgrade receipt lookups. The locked
// resource decides which new commands require a matching non-empty proof.
func (x Change) validDetailProof() bool {
	return x.DetailFingerprint == "" || detailDigest.MatchString(x.DetailFingerprint)
}

// RuleDetail is attached only to a single-resource query. The caller sends
// just the fingerprint back, never the calendar or proposed prices.
type RuleDetail struct {
	Fingerprint string      `json:"fingerprint"`
	Current     Selection   `json:"current"`
	Options     []Selection `json:"options"`
}

// An unnamed current ladder is a custom policy, including former five-tier
// products. Candidates have approved IDs and at most four tiers.
type Selection struct {
	Multiplier string `json:"multiplier,omitempty"`
	Value      string `json:"value"`
	Tiers      []Tier `json:"tiers,omitempty"`
	*Schedule
}

type Tier struct {
	Through  string `json:"through"`
	ExtraBPS string `json:"extraBps"`
}

// Calendar windows are UTC instants approved upstream, inclusive at Start
// and exclusive at End. An always-open calendar can still contain pauses.
type Schedule struct {
	Zone      string   `json:"zone"`
	Always    bool     `json:"always"`
	Sessions  []Window `json:"sessions"`
	Pauses    []Window `json:"pauses"`
	MaxLevels int      `json:"maxLevels"`
}
type Window struct {
	Start string `json:"start"`
	End   string `json:"end"`
}
