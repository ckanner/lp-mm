package operations

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

type Catalogue struct {
	Revision   string     `json:"revision"`
	AsOf       string     `json:"asOf"`
	Items      []Resource `json:"items"`
	Audit      []Audit    `json:"audit"`
	NextCursor string     `json:"nextCursor"`
}
type Resource struct {
	ResourceID  string   `json:"resourceId"`
	Section     string   `json:"section"`
	Kind        string   `json:"kind"`
	Version     string   `json:"version"`
	DisplayName string   `json:"displayName"`
	Value       string   `json:"value"`
	Currency    string   `json:"currency"`
	PartyID     string   `json:"partyId"`
	Pair        string   `json:"pair"`
	Used        string   `json:"used"`
	Mode        string   `json:"mode"`
	Enabled     bool     `json:"enabled"`
	Scale       int      `json:"scale"`
	Editable    bool     `json:"editable"`
	Reason      string   `json:"reason"`
	Minimum     string   `json:"minimum"`
	Maximum     string   `json:"maximum"`
	Options     []string `json:"options"`
}

func (q Query) Category() bool {
	switch q.Section {
	case "parties", "settings", "prices", "risk", "pairs", "positions":
		return true
	}
	return false
}

// ResourceID binds an operator grant to one policy attribute, owner and
// subject. A revision change leaves the grant stable, never the value.
func ResourceID(entity, kind, party, subject, symbol string) string {
	digest := sha256.Sum256([]byte(strings.Join([]string{entity, kind, party, subject, symbol}, "|")))
	return kind + "-" + hex.EncodeToString(digest[:12])
}

// VenueResourceID grants a single configured source. Moving either its venue
// account or inventory account requires a new explicit permission.
func VenueResourceID(entity, party, subject, pair, venue, routePair, account, inventory string) string {
	return ResourceID(entity, "VENUE_ENABLED", party, subject, strings.Join([]string{pair, venue, routePair, account, inventory}, "@"))
}
