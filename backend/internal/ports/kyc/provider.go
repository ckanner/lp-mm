// Package kyc describes the external identity review of one immutable
// application version.
package kyc

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

var (
	// ErrLevel means that the provider reviews this applicant at another level than
	// the request was sent for. Whatever it says then is no answer to the request.
	ErrLevel = fmt.Errorf("%w: reviewed at another level", ports.ErrUnknown)
	// ErrHidden means that the provider has numbered this request before and does not
	// show it now. It may only keep it from this account, so it is not missing.
	ErrHidden = fmt.Errorf("%w: known, and not shown to this account", ports.ErrUnknown)
)

// number is what the database takes as the number of a request or a provider.
var number = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$")

// Provider is safe to call again with the same RequestID: it returns the
// original receipt and never opens a second review. A Trouble says that this
// call has handed nothing in. After any other failure the outcome is open.
type Provider interface {
	// Ready proves, without any applicant, that this account can take one.
	Ready(context.Context) error
	SubmitApplication(context.Context, Submission) (VendorReceipt, error)
	// FindReview looks a request up by its own number, after an answer got lost.
	// ErrNotFound means only that the provider shows none now, and has never given us
	// a number for it.
	FindReview(context.Context, Review) (VendorReceipt, error)
	QueryStatus(context.Context, Review) (Decision, error)
	VerifyWebhook(ports.SignedPayload) (WebhookEvent, error)
}

// Review names a request that may be at the provider. All three together say which
// answer counts: SubmitApplication, FindReview and QueryStatus return ErrLevel for a
// review at any other level, and ErrHidden if VendorRef is known there no more.
type Review struct {
	RequestID string
	VendorRef string // Missing until the provider has numbered it.
	Level     string // As the account named it when the request was first sent.
}

// Trouble is a failure with a certain consequence: whatever the provider has got
// so far, it does not review it. Code is one word that is safe to log.
type Trouble struct {
	Code    string
	Again   bool          // The same request may go again. Otherwise a person has to look.
	Channel bool          // Every other request would fail in the same way.
	Wait    time.Duration // The provider wants to hear nothing for so long.
}

func (t Trouble) Error() string { return "the provider has not taken the request: " + t.Code }

// Request reads the application version that a request number names.
func Request(id string) (application string, version int, ok bool) {
	at := strings.LastIndexByte(id, ':')
	if at < 0 {
		return "", 0, false
	}
	application = id[:at]
	version, err := strconv.Atoi(id[at+1:])
	if err != nil || version < 1 || id != fmt.Sprintf("%s:%d", application, version) || !number.MatchString(application) {
		return "", 0, false
	}
	return application, version, true
}

// Submission carries personal data. Its default output is redacted, and an
// adapter reads each value with Reveal.
type Submission struct {
	ports.Redacted
	RequestID     string
	ApplicationID string
	Version       int
	ApplicantType string // INDIVIDUAL or BUSINESS
	Level         string // What the provider has to verify. It never changes for one request.
	Fields        map[string]ports.Secret
	Owners        []Owner
	Documents     []Document
	// VendorRef is what the provider has called this request before. With it no
	// other review is opened, even if the provider does not know it any more.
	VendorRef string
	// Open reads one document. Whoever calls it clears the bytes after their use.
	Open func(ctx context.Context, documentID string) ([]byte, error)
	// Hold is asked before each request that leaves, with the number of the
	// provider as soon as there is one. After an error of Hold or Open nothing else
	// may leave, and SubmitApplication returns that error.
	Hold func(ctx context.Context, vendorRef string) error
}

type Owner struct {
	ports.Redacted
	OwnerID string
	Fields  map[string]ports.Secret
}

// Document refers to a file that has already passed the quarantine scan.
type Document struct {
	DocumentID, Slot, OwnerID, SHA256, MediaType string
}

func (s Submission) Valid() bool {
	return number.MatchString(s.RequestID) && number.MatchString(s.ApplicationID) && s.Version > 0 &&
		(s.ApplicantType == "INDIVIDUAL" || s.ApplicantType == "BUSINESS") && len(s.Fields) > 0 && s.Level != "" && s.Hold != nil && (s.Open != nil || len(s.Documents) == 0)
}

// Canonical covers the whole content, so that a repeated RequestID can be told
// from a changed one. It contains the applicant's data.
func (s Submission) Canonical() ports.Secret {
	parts := []string{s.RequestID, s.ApplicationID, fmt.Sprint(s.Version), s.ApplicantType, s.Level}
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
		parts = append(parts, d.DocumentID, d.Slot, d.OwnerID, d.SHA256, d.MediaType)
	}
	return ports.Canonical(parts...)
}

// VendorReceipt is what the provider knows about a request. Until it is Filed the
// provider has only opened it, and waits for the rest.
type VendorReceipt struct {
	RequestID, VendorRef string
	Filed                bool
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
// cannot decide a newer version, and the level at which it was judged.
type Decision struct {
	VendorRef, ApplicationID string
	Version                  int
	Level                    string
	State                    State
	Reason                   string
	At                       time.Time
}

type WebhookEvent struct {
	Delivery ports.Delivery
	Kind     ports.EventKind // Always DECISION.
	Decision Decision
}
