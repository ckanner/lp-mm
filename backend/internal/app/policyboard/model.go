package policyboard

import (
	"encoding/hex"

	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

type Page struct {
	Revision   string `json:"revision"`
	AsOf       string `json:"asOf"`
	Items      any    `json:"items"`
	NextCursor string `json:"nextCursor"`
}
type Rule struct {
	Detail          *RuleDetail `json:"detail,omitempty"`
	PositionVersion string      `json:"positionVersion,omitempty"`
	ResourceID      string      `json:"resourceId"`
	Section         string      `json:"section"`
	Kind            string      `json:"kind"`
	Name            string      `json:"name"`
	Value           string      `json:"value"`
	Unit            string      `json:"unit"`
	Source          string      `json:"source"`
	Description     string      `json:"description"`
	Version         string      `json:"version"`
	Actor           string      `json:"actor"`
	UpdatedAt       string      `json:"updatedAt"`
	Sensitive       bool        `json:"sensitive"`
	Editable        bool        `json:"editable"`
	Options         []string    `json:"options"`
	Party           string      `json:"party"`
	Subject         string      `json:"subject"`
	Pair            string      `json:"pair"`
	Venue           string      `json:"venue"`
	Instrument      string      `json:"instrument"`
	Account         string      `json:"account"`
}
type Pair struct {
	BookInvalid bool   `json:"bookInvalid,omitempty"`
	Party       string `json:"party"`
	Subject     string `json:"subject"`
	Pair        string `json:"pair"`
	Version     string `json:"version"`
	Enabled     bool   `json:"enabled"`
	Quoting     bool   `json:"quoting"`
	Blocked     bool   `json:"blocked"`
	Legs        []Leg  `json:"legs"`
	Section     string `json:"section"`
}
type Leg struct {
	BookInvalid bool     `json:"bookInvalid,omitempty"`
	Instrument  string   `json:"instrument"`
	Venues      []string `json:"venues"`
	Blocked     bool     `json:"blocked"`
}
type Venue struct {
	ExternalID    string `json:"externalId"`
	Venue         string `json:"venue"`
	Account       string `json:"account"`
	Kind          string `json:"kind"`
	Enabled       bool   `json:"enabled"`
	LastMarketAt  string `json:"lastMarketAt"`
	LastHealthyAt string `json:"lastHealthyAt"`
	Version       string `json:"version"`
	Section       string `json:"section"`
}

// ResumeCut is an internal reconciliation snapshot. Only the verifier reads
// it. A read alone is never an approval, and the control API has no such field.
type ResumeCut struct {
	Fingerprint string
	CapturedUS  int64
	Facts       []byte
}

// ResumeProof is supplied only by a trusted reconciliation process. The
// browser cannot supply the writer, fleet, validity period or approval flag.
type ResumeProof struct {
	Entity, Verifier, Proof, Writer string
	Revision                        int64
	Nodes                           []string
	Fingerprint                     string
	CapturedUS, VerifiedUS, UntilUS int64
}

func (v ResumeProof) ValidReference() bool {
	_, err := hex.DecodeString(v.Fingerprint)
	return err == nil && len(v.Fingerprint) == 64 && recon.ValidRef(v.Proof) && catalog.ValidSubject(v.Verifier) &&
		v.Revision >= 1 && v.CapturedUS > 0 && v.VerifiedUS >= v.CapturedUS && v.VerifiedUS < v.UntilUS
}
