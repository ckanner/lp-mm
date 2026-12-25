package kyc

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// Guide is how the staff go through an application: what one of them confirms
// before he approves it, and which answers he sees in full at a time.
type Guide struct {
	Version              int64
	Confirmed            bool // Whether compliance has agreed to this list.
	Individual, Business walk
}

type walk struct {
	Checklist []Check
	Sections  []Section
	// Of one owner of a business, not of the business itself.
	OwnerSections []Section
}

// Check is one thing to confirm, in words that keep their meaning under a version.
type Check struct{ ID, Text string }

// ViewRules is how often one person looks at the customers. All pages of a document
// are one look, and so is a section of the form.
type ViewRules struct{ Hour, Day int64 }

// StandardViews waits for what compliance says.
var StandardViews = ViewRules{Hour: 60, Day: 200}

// Exceeded says whether these are too many, the last one included.
func (r ViewRules) Exceeded(hour, day int64) bool { return hour > r.Hour || day > r.Day }

// Section names the answers that are shown together, because one look at a
// document compares all of them.
type Section struct {
	ID     string
	Fields []string
}

var (
	checkID   = regexp.MustCompile("^[a-z][a-zA-Z0-9]{0,39}$")
	sectionID = regexp.MustCompile("^[A-Z]{1,40}$")
)

// ReadGuide refuses one that leaves out an answer that the staff see masked, in
// any version of the form.
func ReadGuide(text string, forms Archive) (Guide, error) {
	var in Guide
	if err := json.Unmarshal([]byte(text), &in); err != nil {
		return Guide{}, err
	}
	var persons, firms, owners []entry
	for _, form := range forms {
		persons, firms, owners = append(persons, form.Individual.Fields...), append(firms, form.Business.Fields...), append(owners, form.Business.owners...)
	}
	if in.Version < 1 || !listed(in.Individual.items()) || !listed(in.Business.items()) || in.Individual.OwnerSections != nil ||
		!covers(in.Individual.Sections, persons) || !covers(in.Business.Sections, firms) || !covers(in.Business.OwnerSections, owners) {
		return Guide{}, ErrMatrix
	}
	return in, nil
}

// SectionNotes stands for what the staff has written about a version. No section of
// a form has this name.
const SectionNotes = "NOTES"

// covers says whether every masked answer is in one section, and nothing else is.
func covers(sections []Section, fields []entry) bool {
	masked, once := map[string]bool{}, map[string]bool{}
	for _, e := range fields {
		if e.Tier != Basic {
			masked[e.ID] = true
		}
	}
	for _, s := range sections {
		if !sectionID.MatchString(s.ID) || s.ID == SectionNotes || once[s.ID] || len(s.Fields) == 0 {
			return false
		}
		once[s.ID] = true
		for _, id := range s.Fields {
			if !masked[id] {
				return false
			}
			delete(masked, id)
		}
	}
	return len(masked) == 0
}

// items is the whole list in the one spelling that the records have.
func (w walk) items() string {
	ids := []string{}
	for _, c := range w.Checklist {
		if strings.TrimSpace(c.Text) == "" {
			return ""
		}
		ids = append(ids, c.ID)
	}
	return Items(ids)
}

// Items puts what somebody has confirmed into that spelling.
func Items(ids []string) string { return strings.Join(slices.Sorted(slices.Values(ids)), ",") }

// listed says whether this is such a list, without anything twice.
func listed(items string) bool {
	ids := strings.Split(items, ",")
	return len(ids) <= 30 && len(slices.Compact(slices.Clone(ids))) == len(ids) && slices.IsSorted(ids) &&
		!slices.ContainsFunc(ids, func(id string) bool { return !checkID.MatchString(id) })
}

func (g Guide) of(applicant string) walk {
	if applicant == Business {
		return g.Business
	}
	return g.Individual
}

// Checklist is what has to be confirmed about such an applicant.
func (g Guide) Checklist(applicant string) []Check { return g.of(applicant).Checklist }

// Complete says whether somebody has confirmed everything on the current list.
func (g Guide) Complete(applicant string, version int64, items string) bool {
	return g.Version > 0 && version == g.Version && items == g.of(applicant).items()
}

// Section is where an answer is shown, or nothing for one that is not masked.
func (g Guide) Section(applicant string, owner bool, field string) string {
	w := g.of(applicant)
	all := w.Sections
	if owner {
		all = w.OwnerSections
	}
	for _, s := range all {
		if slices.Contains(s.Fields, field) {
			return s.ID
		}
	}
	return ""
}
