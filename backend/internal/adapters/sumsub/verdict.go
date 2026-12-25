package sumsub

import (
	"slices"

	"github.com/ckanner/lp-mm/backend/internal/ports/kyc"
)

type result struct {
	Answer string   `json:"reviewAnswer"`
	Reject string   `json:"reviewRejectType"`
	Labels []string `json:"rejectLabels"`
}

// verdict counts an answer only once the review is complete: the provider also
// shows one while somebody still looks at the applicant.
func verdict(status string, r result) (kyc.State, string) {
	switch status {
	case "pending", "prechecked", "queued", "onHold", "awaitingService", "awaitingUser":
		return kyc.Pending, ""
	case "completed":
		switch {
		case r.Answer == "GREEN":
			return kyc.Approved, ""
		case r.Answer == "RED" && r.Reject == "RETRY":
			return kyc.Rejected, r.reason()
		case r.Answer == "RED" && r.Reject == "FINAL":
			return kyc.RejectedFinal, r.reason()
		}
	}
	return kyc.Unknown, ""
}

// reasons in the order in which the first one counts. What touches the law comes
// first and says no more than that, so that nobody learns which list he is on.
var reasons = []struct {
	code   string
	labels []string
}{
	{"COMPLIANCE", []string{"ADVERSE_MEDIA", "BLOCKLIST", "COMPROMISED_PERSONS", "CRIMINAL", "DOCUMENT_TEMPLATE", "DUPLICATE", "FORGERY", "FRAUDULENT_LIVENESS", "FRAUDULENT_PATTERNS",
		"GRAPHIC_EDITOR", "HIGH_RISK", "INCONSISTENT_PROFILE", "PEP", "REGULATIONS_VIOLATIONS", "RESTRICTED_PERSON", "SANCTIONS", "SCAM_VICTIM", "SPONSORED_VERIFICATION", "STOLEN_DOCS",
		"SUSPICIOUS_DOCUMENT", "THIRD_PARTY_GUIDANCE", "THIRD_PARTY_INVOLVED", "WRONG_USER_REGION", "FOREIGNER"}},
	{"DOCUMENT_EXPIRED", []string{"EXPIRATION_DATE"}},
	{"DATA_MISMATCH", []string{"DB_DATA_MISMATCH", "PROBLEMATIC_APPLICANT_DATA", "REQUESTED_DATA_MISMATCH"}},
	{"SELFIE_MISMATCH", []string{"BAD_FACE_MATCHING", "SELFIE_MISMATCH"}},
	{"ADDRESS_PROOF_INVALID", []string{"BAD_PROOF_OF_ADDRESS", "WRONG_ADDRESS"}},
	{"DOCUMENT_INCOMPLETE", []string{"ADDITIONAL_DOCUMENT_REQUIRED", "BACK_SIDE_MISSING", "DOCUMENT_MISSING", "DOCUMENT_PAGE_MISSING", "FRONT_SIDE_MISSING", "INCOMPLETE_DOCUMENT"}},
	{"DOCUMENT_UNREADABLE", []string{"BAD_PROOF_OF_IDENTITY", "BAD_SELFIE", "BLACK_AND_WHITE", "DIGITAL_DOCUMENT", "DOCUMENT_DAMAGED", "LOW_QUALITY", "SCREENSHOTS", "UNSATISFACTORY_PHOTOS"}},
}

// reason gives one word of ours. The provider adds labels at any time, and none
// of its own words goes any further.
func (r result) reason() string {
	for _, known := range reasons {
		if slices.ContainsFunc(r.Labels, func(label string) bool { return slices.Contains(known.labels, label) }) {
			return known.code
		}
	}
	return "OTHER"
}
