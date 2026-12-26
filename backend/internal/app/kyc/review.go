package kyc

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Action is what a member of the staff decides about one version.
type Action string

const (
	Approve Action = "APPROVE"
	Reject  Action = "REJECT"
	Suspend Action = "SUSPEND"
	Resume  Action = "RESUME"
	Close   Action = "CLOSE"
	Retry   Action = "RETRY"   // The request to the provider goes again, under its number.
	Release Action = "RELEASE" // The customer may try again after a final refusal.
)

// The statuses behind the first one. An account that is being set up waits for
// a person in ProvisioningReview.
const (
	ApprovedInternal   = "APPROVED_INTERNAL"
	RejectedInternal   = "REJECTED_INTERNAL"
	PendingVendor      = "PENDING_KYC_VENDOR"
	ApprovedVendor     = "APPROVED_KYC_VENDOR"
	RejectedVendor     = "REJECTED_KYC_VENDOR"
	Opened             = "VA_OPENED"
	ProvisioningReview = "PROVISIONING_REVIEW"
	Active             = "ACTIVE"
	Suspended          = "SUSPENDED"
	Renewed            = "RENEWED" // Ends a renewal, which the customer never sees.
)

// Codes for the staff, beside the shared ones.
const (
	Conflict     = "CONFLICT"
	RequestOpen  = "KYC_REQUEST_OPEN"      // Nobody knows yet what became of a request.
	BankOpen     = "KYC_BANK_OPEN"         // The bank still has an account.
	Disputed     = "KYC_DISPUTED"          // The provider contradicts itself about this customer.
	Lost         = "REFERENCE_LOST"        // The provider does not know its own number any more.
	Awaited      = "SECOND_REVIEW_PENDING" // Another review waits for its second person.
	SamePerson   = "SAME_PERSON"           // Nobody agrees with himself.
	Unopened     = "KYC_UNREADABLE"        // This process cannot open what has to be read or kept.
	NoPreview    = "PREVIEW_UNAVAILABLE"   // Nobody can look at the documents here.
	ManyViews    = "VIEW_LIMITED"          // This person has looked too often within an hour or a day.
	Lapsed       = "FIRST_REVIEW_LAPSED"   // Whoever agreed first does not review any more.
	HalfReviewed = "KYC_REVIEW_INCOMPLETE" // Somebody approves before he has gone through everything.
)

// unviewed was the word of an approval while the staff could not look at the
// documents. Nobody writes it any more, and the database refuses it as well.
const unviewed = "ATTACHMENTS_NOT_VIEWED"

var moves = map[Action]map[string]string{
	Approve: {Submitted: ApprovedInternal},
	Reject:  {Submitted: RejectedInternal},
	Suspend: {Active: Suspended, Opened: ProvisioningReview},
	Resume:  {Suspended: Active},
	Close: {ApprovedInternal: Closed, PendingVendor: Closed, ApprovedVendor: Closed, Opened: Closed,
		ProvisioningReview: Closed},
	Retry:   {PendingVendor: PendingVendor},
	Release: {RejectedVendor: RejectedVendor},
}

// Paired actions need two people. The first one opens a review, and a second one
// agrees within a week. Any one of them ends it by refusing.
func (a Action) Paired() bool { return a == Resume || a == Release }

// From gives the status after the action, or nothing where it does not apply.
func (a Action) From(status string) string { return moves[a][status] }

// Order is one decision about the version as it was at this revision. The same
// order again, under its number, gets the first answer.
type Order struct {
	ports.Redacted
	RequestID     string
	By, Reference string // Who decides, and the case that says why.
	ID            string
	Version       int64
	Revision      int64
	Action        Action
	Code          string // Why, in one word.
	Reason        string // What the customer reads after a refusal.
	Note          string // Stays inside, and is sealed.
	Pair          string // The review by two people that this decides. Without one it is opened.
	Refuse        bool   // The second person, or the first one again, does not agree.
	Checklist     int64  // The version of the list that was gone through before an approval.
	Checked       string // Everything on it, as Items puts it.
}

// What has become of a review by two people. Without an outcome the action was carried out.
const (
	SecondWaits   = "SECOND_REVIEW_AWAITED"
	SecondRefused = "SECOND_REVIEW_REFUSED"
	SecondExpired = "SECOND_REVIEW_EXPIRED"
)

// Verdict is what an order has done.
type Verdict struct {
	Status   string
	Revision int64
	At       time.Time
	// Of a review by two people.
	Pair, Outcome string
}

var (
	number = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$")
	staff  = regexp.MustCompile("^[a-z0-9][a-z0-9_.-]{0,119}$")
	word   = regexp.MustCompile("^[A-Z][A-Z0-9_]{0,63}$")
)

func plain(text string, most int) bool {
	return utf8.ValidString(text) && !strings.ContainsRune(text, 0) && utf8.RuneCountInString(text) <= most
}

// Check names what is missing or wrong. Only an approval needs no word, and only
// a refusal has something to tell the customer. Two people both say why, in the note.
// The staff have one spelling, so that nobody is two people.
func (o Order) Check() error {
	var wrong []string
	for _, field := range []struct {
		name string
		good bool
	}{
		{"request_id", number.MatchString(o.RequestID)}, {"by", staff.MatchString(o.By)}, {"reference", number.MatchString(o.Reference)},
		{"application_id", number.MatchString(o.ID)}, {"version", o.Version > 0}, {"revision", o.Revision > 0}, {"action", moves[o.Action] != nil},
		{"reason_code", o.Code != unviewed && word.MatchString(o.Code) || o.Code == "" && o.Action == Approve},
		{"customer_reason", plain(o.Reason, 500) && (o.Action == Reject) == (strings.TrimSpace(o.Reason) != "") && (o.Action == Reject || o.Reason == "")},
		{"note", plain(o.Note, 2000) && (!o.Action.Paired() || strings.TrimSpace(o.Note) != "")},
		{"checklist", o.Action == Approve && o.Checklist > 0 && listed(o.Checked) || o.Action != Approve && o.Checklist == 0 && o.Checked == ""},
		{"pair", o.Pair == "" && !o.Refuse || o.Action.Paired() && number.MatchString(o.Pair) && o.Pair != o.RequestID},
	} {
		if !field.good {
			wrong = append(wrong, field.name)
		}
	}
	if wrong != nil {
		return Refusal{Invalid, wrong}
	}
	return nil
}

// refusals tell the customer why the provider has declined, by language and by
// the reasons that an adapter may give. Its own words are never shown.
var refusals = map[string]map[string]string{
	"zh-CN": {"DOCUMENT_UNREADABLE": "证件照片无法辨认，请重新上传清晰、完整的证件。", "": "身份核验未通过，请核对所填资料与证件是否一致。"},
	"en-US": {"DOCUMENT_UNREADABLE": "Your document could not be read. Please upload a clear and complete copy.",
		"": "Your identity could not be verified. Please check that your details match your documents."},
}

// Declined is the text for a customer with this language.
func Declined(locale, reason string) string {
	texts, ok := refusals[locale]
	if !ok {
		texts = refusals["en-US"]
	}
	if text, known := texts[reason]; known {
		return text
	}
	return texts[""]
}
