package operations

type CashPage struct {
	Revision   string     `json:"revision"`
	AsOf       string     `json:"asOf"`
	Sources    []Evidence `json:"sources"`
	Journal    []Journal  `json:"journal"`
	NextCursor string     `json:"nextCursor"`
}
type Evidence struct {
	ID         string `json:"id"`
	Entity     string `json:"entity"`
	Account    string `json:"account"`
	Party      string `json:"party"`
	Statement  string `json:"statement"`
	Line       string `json:"line"`
	Proof      string `json:"proof"`
	Asset      string `json:"asset"`
	Scale      int    `json:"scale"`
	Amount     string `json:"amount"`
	Direction  string `json:"direction"`
	Purpose    string `json:"purpose"`
	At         string `json:"at"`
	Related    string `json:"related"`
	Correction string `json:"correction"`
}
type Journal struct {
	ID          string `json:"id"`
	Source      string `json:"source"`
	OperationID string `json:"operationId"`
	Actor       string `json:"actor"`
	Reason      string `json:"reason"`
	At          string `json:"at"`
	Proof       string `json:"proof"`
	Version     string `json:"version"`
	Reverses    string `json:"reverses"`
	Amount      string `json:"amount"`
	Asset       string `json:"asset"`
	Debit       string `json:"debit"`
	Credit      string `json:"credit"`
}
type PartyCapacity struct {
	Party         string   `json:"party"`
	PolicyVersion string   `json:"policyVersion"`
	CashVersion   string   `json:"cashVersion"`
	AsOf          string   `json:"asOf"`
	Mode          string   `json:"mode"`
	Asset         string   `json:"asset"`
	Capacity      Capacity `json:"capacity"`
}
type Capacity struct {
	Limit     string   `json:"limit"`
	Line      string   `json:"line"`
	Used      string   `json:"used"`
	Available string   `json:"available"`
	Gap       string   `json:"gap"`
	Daily     string   `json:"daily"`
	Status    string   `json:"status"`
	Deposit   *Deposit `json:"deposit,omitempty"`
}

// DepositLot is one unreversed posting in its native asset, before haircut.
// Paid and frozen amounts are disjoint and already reflected in the aggregate.
type DepositLot struct {
	Journal string `json:"journal"`
	Asset   string `json:"asset"`
	Amount  string `json:"amount"`
	Paid    string `json:"paid"`
	Frozen  string `json:"frozen"`
}

// Verified, Withdrawal and Offset are one breakdown. When an intermediate
// or difference exceeds wire precision, all three are null. The approved
// net principal and original journal amounts are still independent facts.
type Deposit struct {
	Count      string       `json:"count"`
	Items      []DepositLot `json:"items,omitempty"`
	NextCursor string       `json:"nextCursor,omitempty"`
	Verified   *string      `json:"verified"`
	Principal  string       `json:"principal"`
	Multiple   string       `json:"multiple"`
	Withdrawal *string      `json:"withdrawal"`
	Offset     *string      `json:"offset"`
	Proof      string       `json:"proof"`
}

// Obligation includes the immutable deadline in all current views. Older
// receipts may predate both dueAt and reviewReason. Never infer either.
type Obligation struct {
	AllocationOnly bool       `json:"allocationOnly,omitzero"`
	ID             string     `json:"id"`
	Party          string     `json:"party"`
	UsageID        string     `json:"usageId"`
	Reserve        string     `json:"reserve"`
	Version        string     `json:"version"`
	CashVersion    string     `json:"cashVersion"`
	PolicyVersion  string     `json:"policyVersion"`
	State          string     `json:"state"`
	DueAt          string     `json:"dueAt,omitempty"`
	ReviewReason   string     `json:"reviewReason,omitempty"`
	AsOf           string     `json:"asOf"`
	Incoming       Side       `json:"incoming"`
	Outgoing       Side       `json:"outgoing"`
	Sources        []Source   `json:"sources"`
	Allocations    []Assigned `json:"allocations"`
	NextCursor     string     `json:"nextCursor"`
}
type Side struct {
	Asset     string `json:"asset"`
	Requested string `json:"requested"`
	Settled   string `json:"settled"`
	Open      string `json:"open"`
	Scale     int    `json:"scale"`
}

// Source identifies the authorized ledger by its alias. Pre-upgrade receipts may omit it.
type Source struct {
	Purpose    string `json:"purpose,omitempty"`
	Account    string `json:"account,omitempty"`
	ID         string `json:"id"`
	Direction  string `json:"direction"`
	Asset      string `json:"asset"`
	Proof      string `json:"proof"`
	Journal    string `json:"journal"`
	Correction string `json:"correction"`
	Amount     string `json:"amount"`
	Remaining  string `json:"remaining"`
	Maximum    string `json:"maximum"`
	Scale      int    `json:"scale"`
}
type Assigned struct {
	OperationID string `json:"operationId"`
	Source      string `json:"source"`
	Journal     string `json:"journal"`
	Amount      string `json:"amount"`
}

// A customer payment and a verified delivery are never interchangeable.
func (x CashEvent) DirectionValid() bool {
	return x.Direction == "IN" && (x.Purpose == "RECEIPT" || x.Purpose == "DEPOSIT") || x.Direction == "OUT" && x.Purpose == "DELIVERY"
}
