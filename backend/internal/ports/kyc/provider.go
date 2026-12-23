// Package kyc describes the external identity review of one immutable
// application version.
package kyc

import (
	"context"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Provider is safe to call again with the same RequestID: it returns the
// original receipt and never opens a second review.
type Provider interface {
	SubmitApplication(context.Context, Submission) (VendorReceipt, error)
	QueryStatus(ctx context.Context, vendorRef string) (Decision, error)
	VerifyWebhook(ports.SignedPayload) (WebhookEvent, error)
}

// Submission carries personal data. Keep it out of logs and traces.
type Submission struct {
	ports.Redacted
	RequestID     string
	ApplicationID string
	Version       int
	ApplicantType string // INDIVIDUAL or BUSINESS
	Fields        map[string]string
	Owners        []Owner
	Documents     []Document
}

type Owner struct {
	ports.Redacted
	OwnerID string
	Fields  map[string]string
}

// Document refers to a file that has already passed the quarantine scan.
type Document struct {
	DocumentID, Slot, OwnerID, SHA256 string
}

func (s Submission) Valid() bool {
	return orders.ValidID(s.RequestID) && orders.ValidID(s.ApplicationID) && s.Version > 0 &&
		(s.ApplicantType == "INDIVIDUAL" || s.ApplicantType == "BUSINESS") && len(s.Fields) > 0
}

type VendorReceipt struct {
	RequestID, VendorRef string
	At                   time.Time
}

type State string

// The zero value is Unknown. A timeout or an empty query is never a rejection.
const (
	Unknown  State = ""
	Pending  State = "PENDING"
	Approved State = "APPROVED"
	Rejected State = "REJECTED"
)

func (s State) Final() bool { return s == Approved || s == Rejected }

// Decision names the application version it judges, so that a late reply
// cannot decide a newer version.
type Decision struct {
	VendorRef, ApplicationID string
	Version                  int
	State                    State
	Reason                   string
	At                       time.Time
}

type WebhookEvent struct {
	Delivery ports.Delivery
	Kind     ports.EventKind // Always DECISION.
	Decision Decision
}
