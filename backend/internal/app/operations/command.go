// Package operations defines the authenticated console command and read models.
package operations

import (
	"slices"
	"strings"

	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
)

type Operator struct {
	Entity      string
	Actor       string
	Role        string
	Revision    int64
	Grants      []string
	Parties     []string
	Customers   []string
	Accounts    []string
	RequestID   string
	Peer        string
	TradingLead bool
	AllParties  bool
	AllAccounts bool
}
type Query struct {
	FindingID                                                                          string
	Tab, BookCategory, Venue, LedgerKey, ReferenceType, Reference, Layer, View, Asset  string
	Kind, Status, Search, OwnerKind, Party, Currency, Channel, Role, Owner, Subaccount string
	Scope                                                                              string
	Actor                                                                              string
	Action                                                                             string
	ResourceID                                                                         string
	From                                                                               string
	Until                                                                              string
	Resource                                                                           string
	ID                                                                                 string
	Version                                                                            string
	Section                                                                            string
	Cursor                                                                             string
	Limit                                                                              int32
}
type Failure struct {
	OperationID    string `json:"operationId,omitempty"`
	Code           string `json:"code"`
	CurrentVersion string `json:"currentVersion"`
}
type Change struct {
	OperationID     string `json:"operationId"`
	ResourceID      string `json:"resourceId"`
	ExpectedVersion string `json:"expectedVersion"`
	Value           string `json:"value"`
	Reason          string `json:"reason"`
}
type CashEvent struct {
	OperationID string `json:"operationId"`
	EventID     string `json:"eventId"`
	Account     string `json:"account"`
	Party       string `json:"party"`
	Statement   string `json:"statement"`
	Line        string `json:"line"`
	Asset       string `json:"asset"`
	Amount      string `json:"amount"`
	Direction   string `json:"direction"`
	Purpose     string `json:"purpose"`
	At          string `json:"at"`
	Proof       string `json:"proof"`
	Reason      string `json:"reason"`
}
type Reversal struct {
	OperationID     string `json:"operationId"`
	JournalID       string `json:"journalId"`
	ExpectedVersion string `json:"expectedVersion"`
	Proof           string `json:"proof"`
	Reason          string `json:"reason"`
}
type Followup struct {
	OperationID     string `json:"operationId"`
	Batch           string `json:"-"`
	FindingID       string `json:"findingId"`
	ExpectedVersion string `json:"expectedVersion"`
	Proof           string `json:"proof"`
	Reason          string `json:"reason"`
}
type Review struct {
	OperationID     string `json:"operationId"`
	ExternalID      string `json:"-"`
	ExpectedVersion string `json:"expectedVersion"`
	Proof           string `json:"proof"`
	Reason          string `json:"reason"`
}

// HedgeResume confirms the final state of one original order. It names what
// the operator read, so evidence that has moved on since then refuses it.
type HedgeResume struct {
	OperationID     string `json:"operationId"`
	ExternalID      string `json:"-"`
	ExpectedVersion string `json:"expectedVersion"`
	Terminal        string `json:"terminal"`
	Filled          string `json:"filled"`
	Reason          string `json:"reason"`
}
type Allocation struct {
	OperationID     string `json:"operationId"`
	Source          string `json:"source"`
	Journal         string `json:"journal"`
	ObligationID    string `json:"obligationId"`
	Amount          string `json:"amount"`
	ExpectedVersion string `json:"expectedVersion"`
	CashVersion     string `json:"cashVersion"`
	PolicyVersion   string `json:"policyVersion"`
	Reason          string `json:"reason"`
}
type Receipt struct {
	OperationID string   `json:"operationId"`
	Revision    string   `json:"revision"`
	Status      string   `json:"status,omitempty"`
	Notice      string   `json:"notice,omitempty"`
	Audit       *Audit   `json:"audit,omitempty"`
	Journal     *Journal `json:"journal,omitempty"`
	Finding     *Finding `json:"finding,omitempty"`
	Current     any      `json:"current,omitempty"`
}
type Audit struct {
	Section     string `json:"section"`
	OperationID string `json:"operationId"`
	ResourceID  string `json:"resourceId"`
	Kind        string `json:"kind"`
	OldValue    string `json:"oldValue"`
	NewValue    string `json:"newValue"`
	Currency    string `json:"currency"`
	Version     string `json:"version"`
	Actor       string `json:"actor"`
	EffectiveAt string `json:"effectiveAt"`
	Reason      string `json:"reason"`
}

func (f *Failure) Error() string { return f.Code }

type Command interface{ CommandID() string }

func (x Change) CommandID() string      { return x.OperationID }
func (x CashEvent) CommandID() string   { return x.OperationID }
func (x Reversal) CommandID() string    { return x.OperationID }
func (x Followup) CommandID() string    { return x.OperationID }
func (x Review) CommandID() string      { return x.OperationID }
func (x Allocation) CommandID() string  { return x.OperationID }
func (x HedgeResume) CommandID() string { return x.OperationID }

func (s Operator) Valid() bool {
	return catalog.ValidSubject(s.Entity) && catalog.ValidSubject(s.Actor) && s.Revision > 0 && (s.Role == "operator" || s.Role == "ops-reader")
}
func (s Operator) Has(grant string) bool { return slices.Contains(s.Grants, grant) }
func (s Operator) Within(party, account string) bool {
	return (party == "" || s.AllParties || slices.Contains(s.Parties, party)) && (account == "" || s.AllAccounts || slices.Contains(s.Accounts, account))
}
func (s Operator) EntityWide() bool { return s.AllAccounts && s.AllParties }
func (s Operator) CanWrite(grant string) bool {
	if !s.Valid() || s.Role != "operator" || !s.Has(grant) {
		return false
	}
	kind, _, _ := strings.Cut(grant, "-")
	switch kind {
	case "CREDIT_LIMIT", "DEPOSIT_LIMIT", "NEAR_LIMIT", "SINGLE_LIMIT", "DAILY_LIMIT", "LONG_LIMIT", "SHORT_LIMIT",
		"QUANTITY_THRESHOLD", "RATING", "PAIR_BPS", "QUOTE_TEMPLATE", "PAIR_ENABLED", "VENUE_ENABLED", "PAIR_SETUP":
		return s.TradingLead
	}
	return true
}
func (q Query) PageSize() (int32, error) {
	if q.Limit < 0 || q.Limit > 100 || len(q.Cursor) > 512 {
		return 0, &Failure{Code: "INVALID_CONFIG"}
	}
	if q.Limit == 0 {
		return 50, nil
	}
	return q.Limit, nil
}

// UserCommand is supplied by the identity use case. All material request
// fields must be represented in its JSON payload. Credentials are never sent.
type UserCommand interface {
	Command
	UserAction() (party, reason string)
}
