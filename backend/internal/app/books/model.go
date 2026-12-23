// Package books projects immutable journal facts for the operations console.
// Reporting has no posting, release, transfer or export-audit privileges.
package books

type JournalQuery struct {
	Kind, From, Until, Currency, LedgerKey, Party string
	ReferenceType, Reference, Cursor              string
	Limit                                         int32
}
type BalanceQuery struct {
	Tab      string `json:"tab"`
	Category string `json:"category,omitempty"`
	Currency string `json:"currency,omitempty"`
	Party    string `json:"party,omitempty"`
	Venue    string `json:"venue,omitempty"`
	From     string `json:"from,omitempty"`
	Until    string `json:"until,omitempty"`
	Snapshot string `json:"snapshot,omitempty"`
	Cursor   string `json:"cursor,omitempty"`
	Limit    int32  `json:"limit,omitempty"`
}
type JournalPage struct {
	Entity     string    `json:"entity"`
	AsOf       string    `json:"asOf"`
	Zone       string    `json:"zone"`
	Items      []Journal `json:"items"`
	NextCursor string    `json:"nextCursor"`
}
type Journal struct {
	ID             string  `json:"id"`
	Kind           string  `json:"kind"`
	Status         string  `json:"status"`
	At             string  `json:"at"`
	Source         string  `json:"source"`
	Version        string  `json:"version"`
	Reversible     bool    `json:"reversible"`
	BlockedReason  string  `json:"blockedReason"`
	Reverses       string  `json:"reverses"`
	ReversedBy     string  `json:"reversedBy"`
	Links          []Link  `json:"links"`
	LinkCount      int     `json:"linkCount,omitzero"`
	NextLinkCursor string  `json:"nextLinkCursor,omitzero"`
	Entries        []Entry `json:"entries"`
}
type Link struct {
	Type      string `json:"type"`
	Reference string `json:"reference"`
	Party     string `json:"party"`
}
type Entry struct {
	LedgerKey string `json:"ledgerKey"`
	Category  string `json:"category"`
	Currency  string `json:"currency"`
	Side      string `json:"side"`
	Amount    string `json:"amount"`
}
type BalancePage struct {
	Entity     string    `json:"entity"`
	AsOf       string    `json:"asOf"`
	Zone       string    `json:"zone"`
	Tab        string    `json:"tab"`
	Snapshot   string    `json:"snapshot"`
	Items      []Balance `json:"items"`
	NextCursor string    `json:"nextCursor"`
}
type Balance struct {
	Kind           string  `json:"kind"`
	LedgerKey      string  `json:"ledgerKey"`
	Category       string  `json:"category"`
	Party          string  `json:"party"`
	Venue          string  `json:"venue"`
	Currency       string  `json:"currency"`
	Amount         string  `json:"amount"`
	Day            string  `json:"day"`
	OpenIn         *string `json:"openIn"`
	OpenOut        *string `json:"openOut"`
	Unallocated    *string `json:"unallocated"`
	OldestAt       *string `json:"oldestAt"`
	AgeDays        *string `json:"ageDays"`
	LimitAsset     string  `json:"limitAsset"`
	Limit          *string `json:"limit"`
	Used           *string `json:"used"`
	UtilizationPct *string `json:"utilizationPct"`
	ShadowRelease  *string `json:"shadowRelease"`
	ShadowState    string  `json:"shadowState"`
}
type Export struct {
	Filename, ContentType, SHA256 string
	Data                          []byte
	Rows                          int
}

func ValidCategory(v string) bool {
	switch v {
	case "VENUE", "CLIENT", "TRADING", "FEE", "EQUITY", "BANK", "BROKER", "MARGIN", "CUSTODY":
		return true
	}
	return false
}
