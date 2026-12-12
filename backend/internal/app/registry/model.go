// Package registry validates the console's account directory. It never holds
// transfer credentials or initiates a transfer. Wire amounts are decimal text.
package registry

import "time"

type Edit struct {
	OperationID     string `json:"operationId"`
	Action          string `json:"action"`
	ExpectedVersion string `json:"expectedVersion"`
	Reason          string `json:"reason"`
	Proof           string `json:"proof"`
}

func (e Edit) CommandID() string { return e.OperationID }

type Command interface {
	CommandID() string
}

type DictionaryChange struct {
	Edit
	Kind        string `json:"kind"`
	Code        string `json:"code"`
	Name        string `json:"name,omitempty"`
	ChannelType string `json:"channelType,omitempty"`
}
type Bank struct {
	Holder   string `json:"holder"`
	Number   string `json:"number"`
	BankName string `json:"bankName"`
	Region   string `json:"region"`
}
type ExternalChange struct {
	Edit
	ID           string   `json:"id"`
	Kind         string   `json:"kind,omitempty"`
	Name         string   `json:"name,omitempty"`
	Provider     string   `json:"provider,omitempty"`
	AccountAlias string   `json:"accountAlias,omitempty"`
	Assets       []string `json:"assets,omitempty"`
	Bank         *Bank    `json:"bank,omitempty"`
}
type Dimensions struct {
	Role       string `json:"role"`
	Owner      string `json:"owner"`
	Subaccount string `json:"subaccount"`
	Currency   string `json:"currency"`
}
type AccountChange struct {
	Edit
	Dimensions
}
type RecipientChange struct {
	Edit
	ID        string `json:"id"`
	OwnerKind string `json:"ownerKind,omitempty"`
	Party     string `json:"party,omitempty"`
	Currency  string `json:"currency,omitempty"`
	Channel   string `json:"channel,omitempty"`
	Network   string `json:"network,omitempty"`
	Address   string `json:"address,omitempty"`
	Tag       string `json:"tag,omitempty"`
	Bank      *Bank  `json:"bank,omitempty"`
}
type Reveal struct {
	Edit
	Target           string `json:"target"`
	ID               string `json:"id"`
	MovementID       string `json:"movementId,omitempty"`
	LegID            string `json:"legId,omitempty"`
	Currency         string `json:"currency,omitempty"`
	Amount           string `json:"amount,omitempty"`
	LedgerKey        string `json:"ledgerKey,omitempty"`
	ExternalID       string `json:"externalId,omitempty"`
	ExternalRevision string `json:"externalRevision,omitempty"`
}
type Disclosure struct {
	RevealID  string `json:"revealId"`
	ExpiresAt string `json:"expiresAt"`
	Number    string `json:"number"`
}

// The disclosure is transient. Persist only the audit fields and receipt.
type Result struct {
	Section, ResourceID, OldValue, NewValue, Version string
	Party, AccountKey                                string
	Global                                           bool
	Disclosure                                       *Disclosure `json:"-"`
}

type Query struct {
	Resource, ID, Kind, Status, Search, OwnerKind, Party, Currency, Channel, Cursor string
	Limit                                                                           int32
}
type State struct {
	Status    string `json:"status"`
	Version   string `json:"version"`
	UpdatedAt string `json:"updatedAt"`
}
type Dictionary struct {
	State
	Kind        string `json:"kind"`
	Code        string `json:"code"`
	Name        string `json:"name"`
	ChannelType string `json:"channelType,omitempty"`
}
type BankView struct {
	Holder   string `json:"holder"`
	Last4    string `json:"last4"`
	BankName string `json:"bankName"`
	Region   string `json:"region"`
}
type External struct {
	State
	ID           string    `json:"id"`
	Kind         string    `json:"kind"`
	Name         string    `json:"name"`
	Provider     string    `json:"provider"`
	AccountAlias string    `json:"accountAlias"`
	Bank         *BankView `json:"bank,omitempty"`
	Accounts     []Account `json:"accounts"`
}
type Account struct {
	State
	Dimensions
	LedgerKey  string `json:"ledgerKey"`
	Category   string `json:"category"`
	Name       string `json:"name"`
	ExternalID string `json:"externalId,omitempty"`
	Balance    string `json:"balance"`
}
type Recipient struct {
	State
	ID        string    `json:"id"`
	OwnerKind string    `json:"ownerKind"`
	Party     string    `json:"party"`
	Currency  string    `json:"currency"`
	Channel   string    `json:"channel"`
	Network   string    `json:"network,omitempty"`
	Address   string    `json:"address,omitempty"`
	Tag       string    `json:"tag,omitempty"`
	Bank      *BankView `json:"bank,omitempty"`
}
type Page struct {
	Entity     string `json:"entity"`
	AsOf       string `json:"asOf"`
	NextCursor string `json:"nextCursor"`
	Items      any    `json:"items"`
}

// Movement is supplied by a verified server-side importer and authorized
// workflow, never directly by an HTTP payload. Proof is the target fingerprint.
type Movement struct {
	OperationID, LegID, Direction, OwnerKind, Party, Currency, Amount              string
	Channel, Network, LedgerKey, ExternalID, RecipientID, Proof, RevealID, Session string
	ExternalRevision, RecipientRevision                                            int64
	At                                                                             time.Time
}
type Binding struct {
	LedgerKey, Category, Venue, AccountAlias, Currency, Party, RecipientID, TargetRef string
	RecipientRevision                                                                 int64
}
