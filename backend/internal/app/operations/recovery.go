package operations

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode/utf8"

	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

// RecoveryDecision is what one of the compliance staff says about a request for
// recovery. Whoever agrees first is recorded, and the second one releases the
// account. One is enough to refuse. ExpectedVersion is the revision of the request
// that he has seen. Only an agreement depends on it: one that arrives late must not
// be the second without him knowing.
type RecoveryDecision struct {
	OperationID     string `json:"operationId"`
	RecoveryID      string `json:"-"`
	ExpectedVersion string `json:"expectedVersion"`
	Consent         string `json:"consent"`
	Reason          string `json:"reason"`
}

// Why nobody can agree to a request at the moment. Refusing is always possible.
const (
	RecoveryUnchecked = "ATTACHMENT_NOT_READY" // The document has not passed the scanner.
	RecoveryUnmatched = "NO_ENROLLED_DOCUMENT" // There is nothing to compare the document with.
	RecoveryUnseen    = "DOCUMENTS_NOT_VIEWED" // This person has not seen all documents.
	recoveryPrefix    = "WALLET_RECOVERY_"
)

// RecoveryStale refuses an agreement to something else than what the page has shown:
// somebody has agreed meanwhile, or that agreement does not hold any more.
const RecoveryStale = "RECOVERY_STALE"

func (c RecoveryDecision) CommandID() string { return c.OperationID }

// Valid says whether the decision is complete. Everybody gives a reason.
func (c RecoveryDecision) Valid() bool {
	return id.ValidID(c.OperationID) && id.ValidID(c.RecoveryID) && c.Seen() > 0 && (c.Consent == Agree || c.Consent == Refuse) &&
		strings.TrimSpace(c.Reason) != "" && utf8.ValidString(c.Reason) && !strings.ContainsRune(c.Reason, 0) && utf8.RuneCountInString(c.Reason) <= 500
}

// Seen is the revision of the request that the page has shown.
func (c RecoveryDecision) Seen() int64 { return count(c.ExpectedVersion) }

// Intent leaves the reason out of the common records.
func (c RecoveryDecision) Intent(entity string) WalletIntent {
	fixed, _ := json.Marshal([]string{entity, c.RecoveryID, c.ExpectedVersion, c.Consent}) // Strings always fit.
	sum := sha256.Sum256(fixed)
	return WalletIntent{c.OperationID, recoveryPrefix + c.Consent, c.Consent, hex.EncodeToString(sum[:])}
}

// Compliance says whether this action of the records belongs to the compliance staff.
func Compliance(action string) bool {
	return strings.HasPrefix(action, ReviewPrefix) || strings.HasPrefix(action, recoveryPrefix) || strings.HasPrefix(action, viewPrefix)
}

// RecoveryStatus is where a request stands. Two of them end without the staff.
var RecoveryStatus = []string{"PENDING_REVIEW", "APPROVED", "REJECTED", "EXPIRED", "SUPERSEDED"}

// WalletRecoveryPage is one page of the requests, the newest first.
type WalletRecoveryPage struct {
	AsOf       string               `json:"asOf"`
	Items      []WalletRecoveryItem `json:"items"`
	NextCursor string               `json:"nextCursor"`
}

// WalletRecoveryItem says that somebody has agreed. Who that was and why is not
// for everybody who sees the list.
type WalletRecoveryItem struct {
	RecoveryID  string  `json:"recoveryId"`
	UID         string  `json:"uid"`
	Email       string  `json:"email"`
	Kind        string  `json:"kind"`
	Status      string  `json:"status"`
	Agreed      bool    `json:"agreed"`
	SubmittedAt string  `json:"submittedAt"`
	DueAt       string  `json:"dueAt"`
	DecidedAt   *string `json:"decidedAt"`
}

// WalletRecovery is a request for the people who decide about it. The reason of
// the first one appears with the decision. Enrolled are the documents that the one
// of the request is compared with, from the version that is named here. An agreement
// lapses with another version, and when whoever gave it may not review any more.
// Unseen are the documents that whoever reads this has to see in full before he
// agrees. Revision grows with every agreement, and with every one that lapses.
type WalletRecovery struct {
	AsOf              string        `json:"asOf"`
	RecoveryID        string        `json:"recoveryId"`
	UID               string        `json:"uid"`
	Email             string        `json:"email"`
	UserStatus        string        `json:"userStatus"`
	Kind              string        `json:"kind"`
	Status            string        `json:"status"`
	Revision          string        `json:"revision"`
	SubmittedAt       string        `json:"submittedAt"`
	DueAt             string        `json:"dueAt"`
	Papers            []WalletPaper `json:"papers"`
	ApplicationID     string        `json:"applicationId"`
	Version           string        `json:"version"`
	ApplicationStatus string        `json:"applicationStatus"`
	Enrolled          []WalletPaper `json:"enrolled"`
	AgreedBy          string        `json:"agreedBy"`
	AgreedAt          *string       `json:"agreedAt"`
	AgreedReason      string        `json:"agreedReason"`
	AgreementLapsed   bool          `json:"agreementLapsed"`
	DecidedBy         string        `json:"decidedBy"`
	DecidedAt         *string       `json:"decidedAt"`
	Reason            string        `json:"reason"`
	Actions           []string      `json:"actions"`
	Blocked           string        `json:"blocked"`
	Preview           string        `json:"preview"`
	Unseen            []string      `json:"unseen"`
}
