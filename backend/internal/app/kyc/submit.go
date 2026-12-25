package kyc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// More codes of the shared problem table. Pending means that nothing is wrong,
// but the scanner has not judged every document yet.
const (
	Incomplete = "KYC_INCOMPLETE"
	Pending    = "ATTACHMENT_PENDING"
)

// Closed ends an application that was never opened.
const Closed = "CLOSED"

// Submitted is the first status of every version. Whatever comes after it is
// decided elsewhere. Unsubmitted is the answer while there is no version.
const (
	Unsubmitted = "UNSUBMITTED"
	Submitted   = "PENDING_INTERNAL"
)

// Request submits the draft of the application ID as it was at this revision.
// The browser chooses the key, and uses it again if the answer got lost.
type Request struct {
	Key, ID  string
	Revision int64
}

// Version is what an application submits. It never changes afterwards.
type Version struct {
	ports.Redacted
	Digest  string // Of everything in it. The content repeats it.
	Content []byte
	Owners  []Share
	Papers  []string
}

// Share is one owner of a business. The database checks the plain part.
type Share struct {
	ports.Redacted
	ID, Percent         string
	Principal, Controls bool
	Content             []byte
}

// Standing is the last version of an application and how far it has come.
type Standing struct {
	ID, Type, Status, Reason string
	Version                  int64
	SubmittedAt              time.Time
	Reached                  map[string]time.Time // Since when it had a status first.
	Again                    bool                 // Nothing is under way, and nobody has to release the next version.
}

// Stage is one of the steps that the customer sees.
type Stage struct {
	Name, Status string
	DecidedAt    time.Time
}

type Progress struct {
	Standing
	Stages  []Stage
	Banking bool // Whether anybody can get a bank account here.
}

// stages in their order, with the status that ends each of them.
var stages = []struct{ name, passed string }{
	{"INTERNAL", "APPROVED_INTERNAL"}, {"KYC_VENDOR", "APPROVED_KYC_VENDOR"}, {"VA_PROVIDER", "VA_OPENED"}, {"PROVISIONING", "ACTIVE"},
}

// position says how many stages are behind a status, and what the next one does.
// The later ones wait.
var position = map[string]struct {
	passed int
	next   string
}{
	Submitted: {0, "IN_PROGRESS"}, "REJECTED_INTERNAL": {0, "REJECTED"}, "APPROVED_INTERNAL": {1, "WAITING"},
	"PENDING_KYC_VENDOR": {1, "IN_PROGRESS"}, "REJECTED_KYC_VENDOR": {1, "REJECTED"}, "APPROVED_KYC_VENDOR": {2, "WAITING"},
	"PENDING_VA_PROVIDER": {2, "IN_PROGRESS"}, "REJECTED_VA_PROVIDER": {2, "REJECTED"}, "VA_OPENED": {3, "WAITING"},
	"ALLOCATING_ADDRESSES": {3, "IN_PROGRESS"}, "PROVISIONING_REVIEW": {3, "IN_PROGRESS"}, "ACTIVE": {4, ""}, "SUSPENDED": {4, ""},
	Closed: {0, "REJECTED"},
}

// Submit turns the draft into the next version. The same request again gives the
// first answer, whatever has happened to the version since.
func (s Service) Submit(ctx context.Context, who Customer, in Request) (Progress, error) {
	at, err := s.Store.Submit(ctx, who, in, s.version)
	return s.shown(at, err)
}

// ReadProgress answers with the last version.
func (s Service) ReadProgress(ctx context.Context, who Customer) (Progress, error) {
	at, err := s.Store.Standing(ctx, who.UID)
	return s.shown(at, err)
}

func (s Service) shown(at Standing, err error) (Progress, error) {
	if err != nil {
		return Progress{}, err
	}
	out := Progress{Standing: at, Banking: s.Banking}
	if at.Status == Unsubmitted {
		return out, nil
	}
	here, ok := position[at.Status]
	if !ok {
		return Progress{}, Refusal{Code: Unavailable}
	}
	// Both answers of the store may be of different moments.
	out.Again = at.Again && here.next == "REJECTED"
	for i, k := range stages {
		// It was closed at the first stage that it has not passed.
		if _, passed := at.Reached[k.passed]; at.Status == Closed && i == here.passed && passed {
			here.passed++
		}
		stage := Stage{Name: k.name, Status: "WAITING"}
		switch {
		case i < here.passed:
			stage.Status, stage.DecidedAt = "APPROVED", at.Reached[k.passed]
		case i == here.passed:
			// Only a refusal is a decision. Any other status began at its time.
			if stage.Status = here.next; here.next == "REJECTED" {
				stage.DecidedAt = at.Reached[at.Status]
			}
		}
		out.Stages = append(out.Stages, stage)
	}
	return out, nil
}

// version judges a draft with its current documents. It names everything that
// the customer has to change before it asks for patience.
func (s Service) version(r Record) (Version, error) {
	if r.Schema != s.Matrix.Version {
		return Version{}, Refusal{Code: Stale}
	}
	d, err := s.opened(r, nil)
	if err != nil {
		return Version{}, err
	}
	var harmful, waiting []string
	for _, p := range r.Papers {
		d.Form.Documents = append(d.Form.Documents, p.Document)
		switch p.Status {
		case "CLEAN":
		case "REJECTED":
			harmful = append(harmful, p.field())
		default:
			waiting = append(waiting, p.field())
		}
	}
	if wrong := once(append(s.Matrix.Check(d.Form, s.Now()), harmful...)); wrong != nil {
		return Version{}, Refusal{Incomplete, wrong}
	}
	if waiting != nil {
		return Version{}, Refusal{Pending, waiting}
	}
	parts := []string{"octoport-application/v1", r.Type, strconv.Itoa(int(r.Schema)), string(sealable(d.Form))}
	var out Version
	for _, p := range r.Papers {
		out.Papers = append(out.Papers, p.ID)
		parts = append(parts, p.ID, p.Slot, p.Owner, p.MediaType, p.SHA256)
	}
	sum := sha256.Sum256([]byte(ports.Canonical(parts...).Reveal()))
	out.Digest = hex.EncodeToString(sum[:])
	out.Content = written(struct {
		Digest string            `json:"digest"`
		Fields map[string]string `json:"fields"`
	}{out.Digest, d.Form.Fields})
	for _, o := range d.Form.Owners {
		share := Share{ID: o.ID, Principal: o.Fields["principal"] == "true", Controls: o.Fields["control"] == "true", Content: written(o.Fields)}
		// A share that nobody claims may still be there as a blank.
		if o.Fields["ownership"] == "true" {
			share.Percent = o.Fields["percent"]
		}
		out.Owners = append(out.Owners, share)
	}
	return out, nil
}

// LegalName is the name of the applicant in the content of a version, as the documents
// have it. It is empty if the content has none.
func LegalName(applicant string, content []byte) ports.Secret {
	var in answers
	_ = json.Unmarshal(content, &in) // Without fields there is no name.
	if applicant == "BUSINESS" {
		return ports.NewSecret(in.Fields["companyName"])
	}
	return ports.NewSecret(strings.Join(strings.Fields(in.Fields["firstName"]+" "+in.Fields["middleName"]+" "+in.Fields["lastName"]), " "))
}

// field is the name that the matrix gives to a missing document of this kind.
func (d Document) field() string {
	if d.Owner == "" {
		return "attachments." + d.Slot
	}
	return "owners." + d.Owner + ".attachments." + d.Slot
}
