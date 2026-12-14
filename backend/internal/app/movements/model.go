// Package movements plans registrations of independently confirmed payments.
// No type in this package can trigger a transfer, exchange or withdrawal.
package movements

import (
	"github.com/ckanner/lp-mm/backend/internal/app/books"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

type Command struct {
	OperationID string  `json:"operationId"`
	Kind        string  `json:"kind"`
	Party       string  `json:"party"`
	Legs        []Leg   `json:"legs"`
	Fee         *Fee    `json:"fee,omitempty"`
	Broker      *Broker `json:"broker,omitempty"`
	Memo        string  `json:"memo"`
	Reason      string  `json:"reason"`
	Snapshot    string  `json:"snapshot,omitempty"`
}

func (c Command) CommandID() string { return c.OperationID }

func (c Command) PreviewOnly() bool { return c.Snapshot == "" }

type Leg struct {
	LegID            string `json:"legId"`
	ExternalID       string `json:"externalId"`
	ExternalVersion  string `json:"externalVersion"`
	LedgerKey        string `json:"ledgerKey"`
	Channel          string `json:"channel"`
	Network          string `json:"network"`
	Currency         string `json:"currency"`
	Amount           string `json:"amount"`
	Reference        string `json:"reference"`
	Proof            string `json:"proof"`
	Source           string `json:"source"`
	RecipientID      string `json:"recipientId"`
	RecipientVersion string `json:"recipientVersion"`
	RevealID         string `json:"revealId"`
}
type Fee struct {
	ExternalID      string `json:"externalId"`
	ExternalVersion string `json:"externalVersion"`
	LedgerKey       string `json:"ledgerKey"`
	Currency        string `json:"currency"`
	Amount          string `json:"amount"`
}
type Broker struct {
	ExternalID      string `json:"externalId"`
	ExternalVersion string `json:"externalVersion"`
	Pair            string `json:"pair"`
	Quantity        string `json:"quantity"`
	Price           string `json:"price"`
	PnL             string `json:"pnl"`
	Fee             string `json:"fee"`
	Currency        string `json:"currency"`
	Reference       string `json:"reference"`
}
type Preview struct {
	AsOf         string        `json:"asOf"`
	OperationID  string        `json:"operationId"`
	Kind         string        `json:"kind"`
	Party        string        `json:"party"`
	CanSubmit    bool          `json:"canSubmit"`
	Snapshot     string        `json:"snapshot"`
	Warnings     []string      `json:"warnings"`
	Legs         []View        `json:"legs"`
	Entries      []books.Entry `json:"entries"`
	NetBefore    string        `json:"netBefore"`
	NetAfter     string        `json:"netAfter"`
	Rate         string        `json:"rate"`
	MarketRate   string        `json:"marketRate"`
	ThresholdBPS string        `json:"thresholdBps"`
}
type View struct {
	LegID       string `json:"legId"`
	ExternalID  string `json:"externalId"`
	LedgerKey   string `json:"ledgerKey"`
	Channel     string `json:"channel"`
	Network     string `json:"network"`
	Currency    string `json:"currency"`
	Amount      string `json:"amount"`
	Source      string `json:"source"`
	RecipientID string `json:"recipientId"`
	OccurredAt  string `json:"occurredAt"`
}
type Current struct {
	JournalID string `json:"journalId"`
	Reverses  string `json:"reverses"`
	Kind      string `json:"kind"`
	Status    string `json:"status"`
}
type Result struct {
	Party, AccountKey string
	Global            bool
	Audit             ops.Audit
	Current           Current
	Journal           *ops.Journal
}
type Page struct {
	AsOf       string `json:"asOf"`
	NextCursor string `json:"nextCursor"`
	Items      []Item `json:"items"`
}
type Item struct {
	OperationID string `json:"operationId"`
	JournalID   string `json:"journalId"`
	Kind        string `json:"kind"`
	Party       string `json:"party"`
	Status      string `json:"status"`
	At          string `json:"at"`
	Legs        []View `json:"legs"`
	Fee         *Fee   `json:"fee,omitempty"`
}

type PendingPage struct {
	AsOf       string        `json:"asOf"`
	NextCursor string        `json:"nextCursor"`
	Items      []PendingItem `json:"items"`
}

type PendingItem struct {
	PendingID  string       `json:"pendingId"`
	Kind       string       `json:"kind"`
	Party      string       `json:"party"`
	RecordedAt string       `json:"recordedAt"`
	Legs       []PendingLeg `json:"legs"`
}

type PendingLeg struct {
	LegID      string `json:"legId"`
	ExternalID string `json:"externalId"`
	LedgerKey  string `json:"ledgerKey"`
	Channel    string `json:"channel"`
	Network    string `json:"network"`
	Currency   string `json:"currency"`
	Amount     string `json:"amount"`
	OccurredAt string `json:"occurredAt"`
}
