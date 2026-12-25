package kyc

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"
)

// How much of a field the staff see before they ask for it.
const (
	Basic     = "BASIC"
	Personal  = "PII"
	Sensitive = "SENSITIVE"
)

// Archive has every table of fields that a customer can have filled in. An
// application is read by its own one, never by a later one.
type Archive map[int32]outline

type outline struct {
	Version              int32
	Individual, Business struct{ Fields, owners []entry }
}

type entry struct{ ID, Tier string }

// ReadArchive refuses a table that does not say how each of its fields is shown.
func ReadArchive(tables ...string) (Archive, error) {
	out := Archive{}
	for _, text := range tables {
		var in outline
		var beside struct {
			Business struct{ Owners struct{ Fields []entry } }
		}
		if err := errors.Join(json.Unmarshal([]byte(text), &in), json.Unmarshal([]byte(text), &beside)); err != nil {
			return nil, err
		}
		in.Business.owners = beside.Business.Owners.Fields
		if _, twice := out[in.Version]; twice || in.Version < 1 {
			return nil, ErrMatrix
		}
		for _, fields := range [][]entry{in.Individual.Fields, in.Business.Fields, in.Business.owners} {
			if len(fields) == 0 || slices.ContainsFunc(fields, func(e entry) bool {
				return e.ID == "" || e.Tier != Basic && e.Tier != Personal && e.Tier != Sensitive
			}) {
				return nil, ErrMatrix
			}
		}
		out[in.Version] = in
	}
	return out, nil
}

// IdentityPapers are the documents that say who somebody is. One that comes with a
// request for recovery is compared with them.
var IdentityPapers = []string{"passport", "chinaIdFront", "ownerId"}

// Shown is one answer as far as the staff see it at first.
type Shown struct{ ID, Tier, Value string }

// Fields masks what an applicant has filled in, in the order of the form. It
// does not show anything of a form that has answers unknown to its table.
func (a Archive) Fields(schema int32, applicant string, values map[string]string) ([]Shown, bool) {
	switch applicant {
	case Individual:
		return shown(a[schema].Individual.Fields, values)
	case Business:
		return shown(a[schema].Business.Fields, values)
	}
	return nil, false
}

// Owner does the same for one owner of a business.
func (a Archive) Owner(schema int32, values map[string]string) ([]Shown, bool) {
	return shown(a[schema].Business.owners, values)
}

func shown(fields []entry, values map[string]string) (out []Shown, _ bool) {
	seen := 0
	for _, e := range fields {
		if value, given := values[e.ID]; given {
			out, seen = append(out, Shown{e.ID, e.Tier, masked(e, value)}), seen+1
		}
	}
	return out, len(fields) > 0 && seen == len(values)
}

// masked never tells how long the value is.
func masked(e entry, value string) string {
	switch {
	case e.Tier == Basic:
		return value
	case e.Tier == Sensitive:
		return ending(value, 4, 8)
	case strings.HasSuffix(strings.ToLower(e.ID), "name"):
		return initial(value)
	}
	return "***"
}

// initial leaves the first character of a name, unless that is all of it.
func initial(name string) string {
	name = strings.TrimSpace(name)
	first, size := utf8.DecodeRuneInString(name)
	if size == len(name) {
		return "***"
	}
	return string(first) + "***"
}

// ending leaves the last characters of a number that has at least so many.
func ending(number string, last, least int) string {
	all := []rune(number)
	if len(all) < least {
		return "****"
	}
	return "****" + string(all[len(all)-last:])
}

// Remote is the number that the provider has given, to compare it by its end.
func Remote(number string) string {
	if number == "" {
		return ""
	}
	return ending(number, 6, 12)
}

// Caption is how the list calls an applicant, and the country that he names. A
// company is masked like a person, because the list is for more people than the form.
func (a Archive) Caption(schema int32, applicant string, values map[string]string) (name, country string, ok bool) {
	if _, ok = a.Fields(schema, applicant, values); !ok {
		return "", "", false
	}
	if applicant == Business {
		return initial(values["companyName"]), values["registrationCountry"], true
	}
	if own := values["nativeName"]; own != "" {
		return initial(own), values["residenceCountry"], true
	}
	return initial(values["firstName"]) + " " + initial(values["lastName"]), values["residenceCountry"], true
}

// Groups of the list. Nobody has anything to do about a customer who has not
// submitted yet, so he does not wait among the others.
const (
	GroupNone     = "UNSUBMITTED"
	GroupPending  = "PENDING"
	GroupApproved = "APPROVED"
	GroupRejected = "REJECTED"
	GroupOther    = "OTHER"
)

var groups = map[string][]string{
	GroupNone:    {Unsubmitted},
	GroupPending: {Submitted},
	GroupApproved: {ApprovedInternal, PendingVendor, ApprovedVendor, "PENDING_VA_PROVIDER", Opened, "ALLOCATING_ADDRESSES",
		ProvisioningReview, Active},
	GroupRejected: {RejectedInternal, RejectedVendor, "REJECTED_VA_PROVIDER"},
	GroupOther:    {Suspended, Closed, Renewed},
}

// Statuses of a group. Without a name it is every group.
func Statuses(group string) ([]string, bool) {
	if group == "" {
		return nil, true
	}
	out, ok := groups[group]
	return out, ok
}

// Group is where a status belongs.
func Group(status string) string {
	for name, all := range groups {
		if slices.Contains(all, status) {
			return name
		}
	}
	return GroupOther
}
