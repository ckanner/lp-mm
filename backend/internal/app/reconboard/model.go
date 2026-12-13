// Package reconboard builds a read-only view of one captured ledger cut,
// its external observations and independently verified explanations.
package reconboard

// Query selects one sealed batch. Filters apply to Items, never to rollups.
type Query struct {
	Batch  string
	View   string
	Layer  string
	Asset  string
	Cursor string
	Limit  int32
}
type Page struct {
	Entity     string    `json:"entity"`
	Batch      string    `json:"batch"`
	AsOf       string    `json:"asOf"`
	Day        string    `json:"day"`
	Zone       string    `json:"zone"`
	Owner      string    `json:"owner"`
	State      string    `json:"state"`
	BankScope  string    `json:"bankScope"`
	Layers     []Summary `json:"layers"`
	Checks     []Summary `json:"checks"`
	Items      []Line    `json:"items"`
	NextCursor string    `json:"nextCursor"`
}
type Summary struct {
	Layer       string `json:"layer"`
	Code        string `json:"code"`
	State       string `json:"state"`
	Count       string `json:"count"`
	Missing     string `json:"missing"`
	Differences string `json:"differences"`
	Unexplained string `json:"unexplained"`
}
type Line struct {
	ID           string      `json:"id"`
	Version      string      `json:"version"`
	Layer        string      `json:"layer"`
	Code         string      `json:"code"`
	Asset        string      `json:"asset"`
	Venue        string      `json:"venue"`
	Account      string      `json:"account"`
	Reference    string      `json:"reference"`
	OrderKind    string      `json:"orderKind,omitempty"`
	Field        string      `json:"field"`
	Expected     string      `json:"expected"`
	Observed     string      `json:"observed"`
	Difference   *string     `json:"difference"`
	identityDiff *string     `json:"-"`
	Tolerance    string      `json:"tolerance"`
	State        string      `json:"state"`
	Severity     string      `json:"severity"`
	Reason       string      `json:"reason"`
	Proof        string      `json:"proof"`
	RecordedBy   string      `json:"recordedBy"`
	RecordedAt   string      `json:"recordedAt"`
	Verification *Resolution `json:"verification"`
}
type Resolution struct {
	Actor     string `json:"actor"`
	At        string `json:"at"`
	Proof     string `json:"proof"`
	Reason    string `json:"reason"`
	JournalID string `json:"journalId"`
}
type BankEntry struct {
	OperationID     string `json:"operationId"`
	Batch           string `json:"batch"`
	Account         string `json:"account"`
	Asset           string `json:"asset"`
	Day             string `json:"day"`
	AsOf            string `json:"asOf"`
	ExpectedVersion string `json:"expectedVersion"`
	Amount          string `json:"amount"`
	Proof           string `json:"proof"`
	Reason          string `json:"reason"`
}
type Verification struct {
	OperationID     string `json:"operationId"`
	Batch           string `json:"batch"`
	FindingID       string `json:"findingId"`
	ExpectedVersion string `json:"expectedVersion"`
	Proof           string `json:"proof"`
	JournalID       string `json:"journalId,omitempty"`
	Reason          string `json:"reason"`
}
type Result struct {
	Section, ResourceID, OldValue, NewValue, Version, Currency string
	Party, AccountKey                                          string
	Global                                                     bool
}
type Command interface {
	CommandID() string
}

func (p Page) Bank(account, asset string) (Line, bool) {
	for _, l := range p.Items {
		if l.Code == Bank && l.Field == "BALANCE" && l.Account == account && l.Asset == asset {
			return l, true
		}
	}
	return Line{}, false
}
func (p Page) Issue(id string) (Line, bool) {
	for _, l := range p.Items {
		if l.ID == id && l.Severity == Red && l.Verification == nil {
			return l, true
		}
	}
	return Line{}, false
}
