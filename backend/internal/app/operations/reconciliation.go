package operations

type BatchPage struct {
	AsOf       string    `json:"asOf"`
	Items      []Summary `json:"items"`
	NextCursor string    `json:"nextCursor"`
}
type Summary struct {
	ID           string  `json:"id"`
	Owner        string  `json:"owner"`
	Entity       string  `json:"entity"`
	AsOf         string  `json:"asOf"`
	Zone         string  `json:"zone"`
	Checks       []Check `json:"checks"`
	FindingCount string  `json:"findingCount"`
}
type Check struct {
	Code  string `json:"code"`
	State string `json:"state"`
	Count string `json:"count"`
}
type Batch struct {
	Summary
	NextCursor  string    `json:"nextCursor,omitempty"`
	SummaryOnly bool      `json:"summaryOnly,omitzero"`
	Cursors     []Cursor  `json:"cursors"`
	Findings    []Finding `json:"findings"`
}
type Cursor struct {
	Venue   string `json:"venue"`
	Account string `json:"account"`
	Cursor  string `json:"cursor"`
}
type Finding struct {
	ID         string  `json:"id"`
	Batch      string  `json:"batch"`
	Code       string  `json:"code"`
	Asset      string  `json:"asset"`
	Source     string  `json:"source"`
	Reference  string  `json:"reference"`
	Expected   string  `json:"expected"`
	Observed   string  `json:"observed"`
	Difference *string `json:"difference"`
	Reason     string  `json:"reason"`
	Version    string  `json:"version"`
	Proof      string  `json:"proof"`
	Owner      string  `json:"owner"`
	State      string  `json:"state"`
	Notes      []Note  `json:"notes"`
}
type Note struct {
	OperationID string `json:"operationId"`
	Proof       string `json:"proof"`
	Actor       string `json:"actor"`
	At          string `json:"at"`
	Reason      string `json:"reason"`
}

// Notes request a new independent check. They cannot close the old finding.
func (f *Finding) AddNote(n Note) {
	f.Notes = append(f.Notes, n)
	f.State = "RECHECK"
	f.Proof = n.Proof
}
