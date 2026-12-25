package sumsub

import (
	"slices"

	"github.com/ckanner/lp-mm/backend/internal/ports/kyc"
)

// level is what the account asks of an applicant, as far as it matters here.
type level struct {
	Name     string `json:"name"`
	Kind     string `json:"applicantType"`
	Type     string `json:"type"`
	Required struct {
		Sets []step `json:"docSets"`
	} `json:"requiredIdDocs"`
}

type step struct {
	Kind  string   `json:"idDocSetType"`
	Types []string `json:"types"`
	Video string   `json:"videoRequired"`
	Input struct {
		Type string `json:"inputType"`
	} `json:"captureParams"`
	Fields []field `json:"fields"`
	Custom []field `json:"customFields"`
}

type field struct {
	Name     string `json:"name"`
	Required bool   `json:"required"`
}

// scope is what leaves for a level, beside the passport and the selfie. A home
// address and its proof stay here unless the level asks for them.
type scope struct{ address, proof bool }

// Whatever else a level requires is not sent to this provider, so an applicant
// could never pass it.
var (
	person = []string{"firstName", "middleName", "lastName", "dob", "gender", "nationality", "residenceCountry"}
	home   = []string{"address", "addresses", "street", "town", "state", "postCode"}
)

// scope says whether the level can be passed with documents that were uploaded
// before. It has to compare them with the name that the customer has given: without
// that step the passport of somebody else would do.
func (l level) scope() (out scope, ok bool) {
	if l.Kind != "individual" || l.Type != "" && l.Type != "standalone" {
		return scope{}, false
	}
	seen := map[string]bool{}
	for _, s := range l.Required.Sets {
		wanted := map[string]string{"IDENTITY": "PASSPORT", "SELFIE": "SELFIE", "PROOF_OF_RESIDENCE": "UTILITY_BILL", "APPLICANT_DATA": ""}
		paper, known := wanted[s.Kind]
		if !known || seen[s.Kind] || paper != "" && !slices.Contains(s.Types, paper) {
			return scope{}, false
		}
		// Anything but these asks for a camera or a check of a living person, which only
		// the software of the provider can do. A level says it in one way or the other.
		if s.Video != "" && s.Video != "disabled" || s.Input.Type != "" && s.Input.Type != "fileUpload" {
			return scope{}, false
		}
		for _, f := range slices.Concat(s.Fields, s.Custom) {
			at := slices.Contains(home, f.Name)
			if f.Required && !at && !slices.Contains(person, f.Name) {
				return scope{}, false
			}
			out.address = out.address || f.Required && at
		}
		out.proof = out.proof || s.Kind == "PROOF_OF_RESIDENCE"
		seen[s.Kind] = true
	}
	out.address = out.address || out.proof
	return out, seen["IDENTITY"] && seen["SELFIE"] && seen["APPLICANT_DATA"]
}

type profile struct {
	Request string `json:"externalUserId"`
	Type    string `json:"type"`
	Fixed   fixed  `json:"fixedInfo"`
}

type fixed struct {
	First       string    `json:"firstName"`
	Middle      string    `json:"middleName,omitempty"`
	Last        string    `json:"lastName"`
	Birth       string    `json:"dob"`
	Gender      string    `json:"gender"`
	Nationality string    `json:"nationality"`
	Residence   string    `json:"residenceCountry"`
	Addresses   []address `json:"addresses,omitempty"`
}

type address struct {
	Street  string `json:"street"`
	Town    string `json:"town"`
	State   string `json:"state,omitempty"`
	Code    string `json:"postCode,omitempty"`
	Country string `json:"country"`
}

// paper is one document with what the provider has to know about it. Its name
// there is our number of it, which tells later what has arrived.
type paper struct {
	kyc.Document
	name string
	meta meta
}

type meta struct {
	Kind    string `json:"idDocType"`
	Country string `json:"country"`
	Number  string `json:"number,omitempty"`
}

var (
	genders  = map[string]string{"MALE": "M", "FEMALE": "F", "OTHER": "X"}
	suffixes = map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "application/pdf": ".pdf"}
)

// translate picks what this provider gets. Social security and identity card
// numbers, phone, email, wealth, politics and everything else the customer has said
// stays with the internal review.
func translate(in kyc.Submission, want scope) (profile, []paper, bool) {
	get := func(name string) string { return in.Fields[name].Reveal() }
	nation, a := alpha3(get("nationality"))
	residence, b := alpha3(get("residenceCountry"))
	issuer, c := alpha3(get("idIssuingCountry"))
	gender, d := genders[get("gender")]
	out := profile{Request: in.RequestID, Type: "individual", Fixed: fixed{First: get("firstName"), Middle: get("middleName"), Last: get("lastName"), Birth: get("birthDate"),
		Gender: gender, Nationality: nation, Residence: residence}}
	number := get("passportNumber")
	if !a || !b || !c || !d || out.Fixed.First == "" || out.Fixed.Last == "" || out.Fixed.Birth == "" || number == "" {
		return profile{}, nil, false
	}
	if want.address {
		out.Fixed.Addresses = []address{{Street: get("street"), Town: get("city"), State: get("state"), Code: get("postalCode"), Country: residence}}
	}
	wanted := []struct {
		slot string
		meta
	}{{"passport", meta{"PASSPORT", issuer, number}}, {"selfieWithNote", meta{"SELFIE", issuer, ""}}}
	if want.proof {
		wanted = append(wanted, struct {
			slot string
			meta
		}{"addressProof", meta{"UTILITY_BILL", residence, ""}})
	}
	var papers []paper
	for _, w := range wanted {
		at := slices.IndexFunc(in.Documents, func(d kyc.Document) bool { return d.Slot == w.slot && d.OwnerID == "" })
		if at < 0 || suffixes[in.Documents[at].MediaType] == "" {
			return profile{}, nil, false
		}
		d := in.Documents[at]
		papers = append(papers, paper{d, d.DocumentID + suffixes[d.MediaType], w.meta})
	}
	return out, papers, true
}
