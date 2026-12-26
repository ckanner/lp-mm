package operations

type DifferenceSummary struct {
	Batch        string `json:"batch"`
	FindingCount string `json:"findingCount"`
}
type Risk struct {
	DifferenceSummary *DifferenceSummary `json:"differenceSummary,omitempty"`
	Revision          string             `json:"revision"`
	ServerTime        string             `json:"serverTime"`
	AsOf              string             `json:"asOf"`
	ExpiresAt         string             `json:"expiresAt"`
	Aggregate         Aggregate          `json:"aggregate"`
	Positions         []Position         `json:"positions"`
	Balances          []Balance          `json:"balances"`
	Source            string             `json:"source"`
	Halted            bool               `json:"halted"`
	Alerts            []Alert            `json:"alerts"`
	Differences       []Difference       `json:"differences"`
}

// Aggregate limits what the institutions hold. Combined adds the conversions of
// the wallet, which have a limit of their own.
type Aggregate struct {
	Asset    string  `json:"asset"`
	Exposure *string `json:"exposure"`
	Limit    *string `json:"limit"`
	Combined *string `json:"combined"`
}
type Position struct {
	Pair            string  `json:"pair"`
	Net             string  `json:"net"`
	Band            *string `json:"band"`
	Pending         string  `json:"pending"`
	Side            string  `json:"side"`
	Sendable        *string `json:"sendable"`
	AveragePrice    string  `json:"averagePrice"`
	Unrealized      *string `json:"unrealized"`
	Realized        string  `json:"realized"`
	Limit           *string `json:"limit"`
	Reason          string  `json:"reason"`
	Since           *string `json:"since"`
	DueAt           *string `json:"dueAt"`
	ExternalOrderID string  `json:"externalOrderId"`
}

// Bank, Venue, Broker, Custody and Client less Margin add up to Net. Both
// books are included, so a wallet deposit moves two parts and never the net.
type Balance struct {
	Asset   string  `json:"asset"`
	Net     *string `json:"net"`
	Bank    *string `json:"bank"`
	Venue   *string `json:"venue"`
	Broker  *string `json:"broker"`
	Margin  *string `json:"margin"`
	Custody *string `json:"custody"`
	Client  *string `json:"client"`
}
type Alert struct {
	ObservedOnly bool   `json:"observedOnly,omitempty"`
	ID           string `json:"id"`
	Source       string `json:"source"`
	Text         string `json:"text"`
	Since        string `json:"since"`
	Reference    string `json:"reference"`
}
type Difference struct {
	Asset      string  `json:"asset"`
	Source     string  `json:"source"`
	Difference *string `json:"difference"`
	Reason     string  `json:"reason"`
}

// TracePage indexes the ordered visible facts, not bytes. Each external
// order contributes one row per fill, or a single row if it has no fills.
// Journal pairs and vouchers then each contribute one row.
type TracePage struct {
	Snapshot      string `json:"snapshot"`
	Offset        int    `json:"offset"`
	Take          int    `json:"take"`
	Total         int    `json:"total"`
	OrderCount    int    `json:"orderCount"`
	FillCount     int    `json:"fillCount"`
	EntryCount    int    `json:"entryCount"`
	EvidenceCount int    `json:"evidenceCount"`
	NextCursor    string `json:"nextCursor"`
}

type Trace struct {
	Page         *TracePage `json:"page,omitempty"`
	OrderID      string     `json:"orderId"`
	QuoteID      string     `json:"quoteId"`
	Party        string     `json:"party"`
	Side         string     `json:"side"`
	Quantity     string     `json:"quantity"`
	Price        string     `json:"price"`
	Amount       string     `json:"amount"`
	Pair         string     `json:"pair"`
	FilledAt     string     `json:"filledAt"`
	ObligationID string     `json:"obligationId"`
	Revision     string     `json:"revision"`
	AsOf         string     `json:"asOf"`
	ServerTime   string     `json:"serverTime"`
	ExpiresAt    string     `json:"expiresAt"`
	Legs         []Leg      `json:"legs"`
	Entries      []Entry    `json:"entries"`
	Evidence     []Voucher  `json:"evidence"`
	Batch        *Batch     `json:"batch"`
}
type Leg struct {
	ID       string     `json:"id"`
	Type     string     `json:"type"`
	Pair     string     `json:"pair"`
	Quantity string     `json:"quantity"`
	Price    string     `json:"price"`
	External []External `json:"external"`
}
type External struct {
	ID        string  `json:"id"`
	Revision  string  `json:"revision"`
	Venue     string  `json:"venue"`
	Side      string  `json:"side"`
	Requested string  `json:"requested"`
	Confirmed string  `json:"confirmed"`
	Held      string  `json:"held"`
	State     string  `json:"state"`
	LastEvent *string `json:"lastEvent"`
	Fills     []Fill  `json:"fills"`
}
type Fill struct {
	FillID   string `json:"fillId"`
	Quantity string `json:"quantity"`
	Price    string `json:"price"`
	At       string `json:"at"`
	Proof    string `json:"proof"`
}
type Entry struct {
	ID     string `json:"id"`
	Asset  string `json:"asset"`
	Amount string `json:"amount"`
	Debit  string `json:"debit"`
	Credit string `json:"credit"`
	Source string `json:"source"`
}
type Voucher struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	Asset  string `json:"asset"`
	Amount string `json:"amount"`
}

// ReviewPreview is the latest independently verified full report for this
// version. Its proposed fills may conflict with the separately booked facts.
type ReviewPreview struct {
	RemoteID string       `json:"remoteId"`
	Status   string       `json:"status"`
	Filled   string       `json:"filled"`
	At       string       `json:"at"`
	Fills    []ReviewFill `json:"fills"`
}
type ReviewFill struct {
	Comparison string `json:"comparison"`
	FillID     string `json:"fillId"`
	Quantity   string `json:"quantity"`
	Price      string `json:"price"`
	Fee        string `json:"fee"`
	FeeAsset   string `json:"feeAsset"`
	At         string `json:"at"`
}

// ReviewPage is present only for oversized outer responses. The two
// independently ordered arrays use the same offset and may end on different pages.
type ReviewPage struct {
	Source       string `json:"source"`
	Snapshot     string `json:"snapshot"`
	Offset       int    `json:"offset"`
	Take         int    `json:"take"`
	BookedCount  int    `json:"bookedCount"`
	PreviewCount int    `json:"previewCount"`
	NextCursor   string `json:"nextCursor"`
}

// ReviewResume is present once a hedge has ended short of its quantity and
// nothing about that end is still open. Until it is confirmed, quotes stop.
type ReviewResume struct {
	Status   string `json:"status"`
	Terminal string `json:"terminal"`
}
type ReviewCase struct {
	Page       *ReviewPage    `json:"page,omitempty"`
	Resume     *ReviewResume  `json:"resume,omitempty"`
	ClientID   string         `json:"clientId"`
	Preview    *ReviewPreview `json:"preview"`
	AsOf       string         `json:"asOf"`
	ExternalID string         `json:"externalId"`
	Revision   string         `json:"revision"`
	Venue      string         `json:"venue"`
	Account    string         `json:"account"`
	Pair       string         `json:"pair"`
	Side       string         `json:"side"`
	State      string         `json:"state"`
	Requested  string         `json:"requested"`
	Confirmed  string         `json:"confirmed"`
	Held       string         `json:"held"`
	Released   string         `json:"released"`
	Sendable   *string        `json:"sendable"`
	CheckedAt  *string        `json:"checkedAt"`
	LastEvent  *string        `json:"lastEvent"`
	Fills      []Fill         `json:"fills"`
	Proof      string         `json:"proof"`
	Reason     string         `json:"reason"`
}

// The platform exposes no finance-only exception details.
func (r Risk) Platform() Risk {
	r.Differences = nil
	r.Alerts = nil
	r.Source = ""
	return r
}
