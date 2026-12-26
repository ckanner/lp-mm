package operations

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

// WalletDecision is what one of the compliance staff decides about a version of
// an application as the page has shown it. PairID and Consent answer a review by
// two people. Without them such an action opens one. An approval says what was
// confirmed, by the list with this version.
type WalletDecision struct {
	OperationID      string   `json:"operationId"`
	ApplicationID    string   `json:"-"`
	Version          string   `json:"version"`
	ExpectedVersion  string   `json:"expectedVersion"`
	Action           string   `json:"action"`
	Consent          string   `json:"consent"`
	PairID           string   `json:"pairId"`
	ReasonCode       string   `json:"reasonCode"`
	Reference        string   `json:"reference"`
	CustomerReason   string   `json:"customerReason"`
	Note             string   `json:"note"`
	ChecklistVersion string   `json:"checklistVersion"`
	Checklist        []string `json:"checklist"`
}

// The answers to a review by two people.
const (
	Agree  = "AGREE"
	Refuse = "REFUSE"
)

// ReviewPrefix begins the name of each of these actions in the records.
const ReviewPrefix = "WALLET_KYC_"

func (c WalletDecision) CommandID() string { return c.OperationID }

func count(raw string) int64 {
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || strconv.FormatInt(n, 10) != raw {
		return 0
	}
	return n
}

// Order is the decision in the words of the applications. What it leaves open
// the application checks itself.
func (c WalletDecision) Order(actor string) (kyc.Order, error) {
	out := kyc.Order{RequestID: c.OperationID, By: actor, Reference: c.Reference, ID: c.ApplicationID, Version: count(c.Version), Revision: count(c.ExpectedVersion), Action: kyc.Action(c.Action),
		Code: c.ReasonCode, Reason: c.CustomerReason, Note: c.Note, Pair: c.PairID, Refuse: c.Consent == Refuse, Checklist: count(c.ChecklistVersion), Checked: kyc.Items(c.Checklist)}
	if !id.ValidID(c.OperationID) || !id.ValidID(c.Reference) || len(c.ReasonCode) > 48 || out.Action == kyc.Approve && c.ReasonCode != "" || out.Checklist == 0 && c.ChecklistVersion != "" || (c.PairID == "") != (c.Consent == "") || c.Consent != "" && c.Consent != Agree && c.Consent != Refuse {
		return kyc.Order{}, kyc.Refusal{Code: kyc.Invalid}
	}
	if err := out.Check(); err != nil {
		return kyc.Order{}, err
	}
	return out, nil
}

// Intent is the decision as the common records know it. They get neither what
// the customer reads nor the note: a short text could be guessed from its digest.
func (c WalletDecision) Intent(entity string) WalletIntent {
	fixed, _ := json.Marshal([]string{entity, c.ApplicationID, c.Version, c.ExpectedVersion, c.Action, c.Consent, c.PairID, c.ReasonCode, c.Reference, c.ChecklistVersion, kyc.Items(c.Checklist)}) // Strings always fit.
	sum := sha256.Sum256(fixed)
	return WalletIntent{c.OperationID, ReviewPrefix + c.Action, strings.TrimSpace(c.ReasonCode + " " + c.Reference), hex.EncodeToString(sum[:])}
}

// WalletIntent has no texts. A proposal says that it is one, and its reasons
// stay with the review until a second person has decided.
type WalletIntent struct{ operation, action, reason, fingerprint string }

func (i WalletIntent) CommandID() string   { return i.operation }
func (i WalletIntent) Action() string      { return i.action }
func (i WalletIntent) ReadGrant() string   { return WalletGrant(i.action) }
func (i WalletIntent) Reason() string      { return i.reason }
func (i WalletIntent) Fingerprint() string { return i.fingerprint }

// Proposal hides the reasons of a review that waits for its second person.
func (i WalletIntent) Proposal() WalletIntent {
	i.reason = kyc.SecondWaits
	return i
}

// ReadsCustomers says who sees the list. Whoever reviews applications does too.
func (s Operator) ReadsCustomers() bool {
	return s.Valid() && s.Has(id.WalletCustomers) || s.ReviewsCustomers()
}

// ReviewsCustomers says who sees an application and decides about it.
func (s Operator) ReviewsCustomers() bool { return s.CanWrite(id.WalletCompliance) }

// Whether the content of an application can be shown, and why not.
const (
	ContentShown      = "SHOWN"
	ContentNone       = "NONE"       // Nothing has been submitted.
	ContentLocked     = "LOCKED"     // This process has no keys at all.
	ContentUnreadable = "UNREADABLE" // It does not open under the keys that are here.
	ContentUnknown    = "UNKNOWN"    // Nobody knows the table that it was filled in by.
)

// WalletCustomerPage is one page of the list, the newest customers first.
type WalletCustomerPage struct {
	AsOf       string           `json:"asOf"`
	Items      []WalletCustomer `json:"items"`
	NextCursor string           `json:"nextCursor"`
}

// WalletCustomer shows the name and the address masked. The balance is missing
// without an account, and without the right to read it.
type WalletCustomer struct {
	UID           string  `json:"uid"`
	ApplicationID string  `json:"applicationId"`
	Version       string  `json:"version"`
	Kind          string  `json:"kind"`
	Name          string  `json:"name"`
	Content       string  `json:"content"`
	Country       string  `json:"country"`
	Email         string  `json:"email"`
	Balance       *string `json:"balance"`
	Status        string  `json:"status"`
	Group         string  `json:"group"`
	RegisteredAt  string  `json:"registeredAt"`
}

// WalletApplication is one version for the people who decide about it. All
// personal values in it are masked. Checklist is what an approval has to confirm, and
// Unseen are the documents that whoever reads this has to see in full before.
// Disputed is why an account cannot be used again that otherwise could: the provider
// contradicts itself. A review of that can still be refused.
type WalletApplication struct {
	AsOf          string          `json:"asOf"`
	UID           string          `json:"uid"`
	ApplicationID string          `json:"applicationId"`
	Version       string          `json:"version"`
	LatestVersion string          `json:"latestVersion"`
	SchemaVersion string          `json:"schemaVersion"`
	Kind          string          `json:"kind"`
	Purpose       string          `json:"purpose"`
	Status        string          `json:"status"`
	Group         string          `json:"group"`
	Revision      string          `json:"revision"`
	SubmittedAt   string          `json:"submittedAt"`
	StatusAt      string          `json:"statusAt"`
	RegisteredAt  string          `json:"registeredAt"`
	Email         string          `json:"email"`
	UserStatus    string          `json:"userStatus"`
	AccountStatus string          `json:"accountStatus"`
	FinalRefusal  bool            `json:"finalRefusal"`
	Released      bool            `json:"released"`
	Content       string          `json:"content"`
	Fields        []WalletField   `json:"fields"`
	Owners        []WalletOwner   `json:"owners"`
	Papers        []WalletPaper   `json:"papers"`
	Events        []WalletEvent   `json:"events"`
	Reviews       []WalletReview  `json:"reviews"`
	Steps         []WalletStep    `json:"steps"`
	Channel       WalletChannel   `json:"channel"`
	Actions       []string        `json:"actions"`
	Disputed      bool            `json:"disputed"`
	Checklist     WalletChecklist `json:"checklist"`
	Preview       string          `json:"preview"`
	Unseen        []string        `json:"unseen"`
}

// WalletChecklist is Confirmed once compliance has agreed to its words.
type WalletChecklist struct {
	Version   string        `json:"version"`
	Confirmed bool          `json:"confirmed"`
	Items     []WalletCheck `json:"items"`
}
type WalletCheck struct {
	CheckID string `json:"checkId"`
	Text    string `json:"text"`
}

// WalletField is one answer. A masked one belongs to a section, which is shown in
// full as a whole.
type WalletField struct {
	Field   string `json:"field"`
	Tier    string `json:"tier"`
	Section string `json:"section"`
	Value   string `json:"value"`
}
type WalletOwner struct {
	OwnerID   string        `json:"ownerId"`
	Principal bool          `json:"principal"`
	Controls  bool          `json:"controls"`
	Percent   string        `json:"percent"`
	Fields    []WalletField `json:"fields"`
}

// WalletPaper is a document without its content, its place in the store and its digest.
type WalletPaper struct {
	AttachmentID string  `json:"attachmentId"`
	Slot         string  `json:"slot"`
	OwnerID      string  `json:"ownerId"`
	MediaType    string  `json:"mediaType"`
	SizeBytes    string  `json:"sizeBytes"`
	State        string  `json:"state"`
	UploadedAt   string  `json:"uploadedAt"`
	ScannedAt    *string `json:"scannedAt"`
	PurgedAt     *string `json:"purgedAt"`
}
type WalletEvent struct {
	Revision         string   `json:"revision"`
	At               string   `json:"at"`
	Actor            string   `json:"actor"`
	Source           string   `json:"source"`
	From             string   `json:"from"`
	To               string   `json:"to"`
	ReasonCode       string   `json:"reasonCode"`
	Reference        string   `json:"reference"`
	CustomerReason   string   `json:"customerReason"`
	HasNote          bool     `json:"hasNote"`
	PairID           string   `json:"pairId"`
	ChecklistVersion string   `json:"checklistVersion"`
	Checklist        []string `json:"checklist"`
}

// WalletReview is a review by two people. While it waits it only says who has
// asked, so that the second person comes to an own view.
type WalletReview struct {
	PairID            string  `json:"pairId"`
	Action            string  `json:"action"`
	State             string  `json:"state"`
	Revision          string  `json:"revision"`
	ProposedBy        string  `json:"proposedBy"`
	ProposedAt        string  `json:"proposedAt"`
	DueAt             string  `json:"dueAt"`
	ReasonCode        string  `json:"reasonCode"`
	Reference         string  `json:"reference"`
	DecidedBy         string  `json:"decidedBy"`
	DecidedAt         *string `json:"decidedAt"`
	DecisionCode      string  `json:"decisionCode"`
	DecisionReference string  `json:"decisionReference"`
}

// WalletStep is a request to a provider. Of the number there only the end is shown.
type WalletStep struct {
	Step      string  `json:"step"`
	Status    string  `json:"status"`
	Attempts  string  `json:"attempts"`
	Applicant string  `json:"applicant"`
	ErrorCode string  `json:"errorCode"`
	SentAt    *string `json:"sentAt"`
	NextAt    *string `json:"nextAt"`
}

// WalletChannel is the last look at the provider of identity reviews.
type WalletChannel struct {
	Status      string  `json:"status"`
	Code        string  `json:"code"`
	LastCheckAt *string `json:"lastCheckAt"`
}
