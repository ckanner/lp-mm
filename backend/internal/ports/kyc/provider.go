// Package kyc describes the external identity review of one immutable
// application version.
package kyc

import (
	"context"
	"fmt"
	"maps"
	"slices"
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

// Submission carries personal data. Its default output is redacted, and an
// adapter reads each value with Reveal.
type Submission struct {
	ports.Redacted
	RequestID     string
	ApplicationID string
	Version       int
	ApplicantType string // INDIVIDUAL or BUSINESS
	Fields        map[string]ports.Secret
	Owners        []Owner
	Documents     []Document
}

type Owner struct {
	ports.Redacted
	OwnerID string
	Fields  map[string]ports.Secret
}

// Document refers to a file that has already passed the quarantine scan.
type Document struct {
	DocumentID, Slot, OwnerID, SHA256 string
}

func (s Submission) Valid() bool {
	return orders.ValidID(s.RequestID) && orders.ValidID(s.ApplicationID) && s.Version > 0 &&
		(s.ApplicantType == "INDIVIDUAL" || s.ApplicantType == "BUSINESS") && len(s.Fields) > 0
}

// Canonical covers the whole content, so that a repeated RequestID can be told
// from a changed one. It contains the applicant's data.
func (s Submission) Canonical() ports.Secret {
	parts := []string{s.RequestID, s.ApplicationID, fmt.Sprint(s.Version), s.ApplicantType}
	fields := func(m map[string]ports.Secret) {
		parts = append(parts, fmt.Sprint(len(m)))
		for _, name := range slices.Sorted(maps.Keys(m)) {
			parts = append(parts, name, m[name].Reveal())
		}
	}
	fields(s.Fields)
	parts = append(parts, fmt.Sprint(len(s.Owners)))
	for _, o := range s.Owners {
		parts = append(parts, o.OwnerID)
		fields(o.Fields)
	}
	for _, d := range s.Documents {
		parts = append(parts, d.DocumentID, d.Slot, d.OwnerID, d.SHA256)
	}
	return ports.Canonical(parts...)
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
	// RejectedFinal means that the provider takes no other attempt of this person.
	RejectedFinal State = "REJECTED_FINAL"
)

func (s State) Final() bool { return s == Approved || s == Rejected || s == RejectedFinal }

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
