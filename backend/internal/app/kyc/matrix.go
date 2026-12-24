// Package kyc decides which answers and documents an application needs. The rules
// are data that both ends share: the browser previews with the same matrix, and
// only the answer of this package counts. It reports the names of fields and
// never a value. The clock is an argument.
package kyc

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	Individual = "INDIVIDUAL"
	Business   = "BUSINESS"
)

// Form is what a customer has filled in. The documents are the current ones.
type Form struct {
	Type      string
	Fields    map[string]string
	Owners    []Owner
	Documents []Document
}

type Owner struct {
	ID     string            `json:"id"`
	Fields map[string]string `json:"fields"`
}

// Document serves one purpose, for the applicant or for one of the owners.
type Document struct{ Slot, Owner string }

type condition struct {
	Field   string
	In      []string
	Any     []condition
	AtLeast string
}

// need is true, false, or a condition.
type need struct {
	always *bool
	when   *condition
}

func (n *need) UnmarshalJSON(raw []byte) error {
	if json.Unmarshal(raw, &n.always) == nil {
		return nil
	}
	return strict(raw, &n.when)
}

// strict refuses a member that has no field here, at any depth. A decoder does
// not hand this on to the methods it calls.
func strict(raw []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(out)
}

type field struct {
	ID, Type, Tier string
	Required       need
	Otherwise      string
	TypeWhen       []struct {
		When condition
		Type string
	}
}

type section struct {
	Fields      []field
	Attachments attachments
}

type attachments []struct {
	Slot     string
	Required need
}

// rule binds the owners to each other. Reports is the field that has to change.
type rule struct {
	ID, Reports                  string
	When, Each, AtLeastOne, None *condition
}

type kind struct {
	Max, Scale                   int
	Pattern, Algorithm, NotAfter string
	Values                       []string
	pattern                      *regexp.Regexp
}

type owners struct {
	section
	Min, Max  int
	IDPattern string
	Rules     []rule
}

// Matrix is one version of the shared table. Nothing here follows its notes nor
// what it says about restricted countries.
type Matrix struct {
	Version            int32
	Blank              string
	OwnershipThreshold string
	UsStates           []string
	Types              map[string]kind
	Individual         section
	Business           struct {
		section
		Owners owners
	}
	Upload struct {
		MaxBytes   int
		MediaTypes []string
	}
	Recovery struct {
		Attachments attachments
	}
	Notes, RestrictedCountries json.RawMessage

	blank, ids *regexp.Regexp
	countries  []string
}

const threshold = "ownershipThreshold"

// ErrMatrix means that this build cannot follow the shared table.
var ErrMatrix = errors.New("the shared field matrix has a rule that is not known here")

// Parse refuses a table with anything that this package would have to ignore.
func Parse(matrix, countries string) (*Matrix, error) {
	var m Matrix
	var iso struct{ Codes []string }
	if err := errors.Join(strict([]byte(matrix), &m), json.Unmarshal([]byte(countries), &iso)); err != nil {
		return nil, err
	}
	m.countries = iso.Codes
	var bad [3]error
	m.blank, bad[0] = regexp.Compile(m.Blank)
	m.ids, bad[1] = regexp.Compile(m.Business.Owners.IDPattern)
	for name, k := range m.Types {
		k.pattern, bad[2] = regexp.Compile(k.Pattern)
		if bad[2] != nil || k.Algorithm != "" && algorithms[k.Algorithm] == nil || k.NotAfter != "" && k.NotAfter != "today" || k.Scale != 0 && (name != "percent" || k.Scale != 2) {
			return nil, ErrMatrix
		}
		m.Types[name] = k
	}
	if errors.Join(bad[:]...) != nil || m.Version < 1 || m.Blank == "" || m.Business.Owners.IDPattern == "" || len(m.countries) == 0 || m.Types["text"].Max < 1 ||
		m.hundredths(m.OwnershipThreshold) < 0 || !m.known() || !m.readable() {
		return nil, ErrMatrix
	}
	return &m, nil
}

func (m *Matrix) known() bool {
	body, own := m.Business.section, m.Business.Owners
	for _, s := range []section{m.Individual, body, own.section} {
		for _, f := range s.Fields {
			names := []string{f.Type}
			for _, w := range f.TypeWhen {
				if names = append(names, w.Type); !m.follows(s, &w.When) {
					return false
				}
			}
			if f.Otherwise != "" && f.Otherwise != "optional" || !m.needed(s, f.Required) || slices.ContainsFunc(names, func(name string) bool { _, ok := m.Types[name]; return !ok }) {
				return false
			}
		}
		for _, a := range s.Attachments {
			if a.Slot == "" || !m.needed(s, a.Required) {
				return false
			}
		}
	}
	return !slices.ContainsFunc(own.Rules, func(r rule) bool {
		where, parts := body, 0
		if r.Each != nil {
			where = own.section
		}
		for _, c := range []*condition{r.Each, r.AtLeastOne, r.None} {
			if c != nil {
				if parts++; !m.follows(own.section, c) {
					return true
				}
			}
		}
		return parts != 1 || r.When != nil && !m.follows(body, r.When) || where.kind(r.Reports) == "" && (r.Each != nil || r.Reports != "owners")
	})
}

func (m *Matrix) needed(s section, n need) bool {
	if n.when != nil {
		return m.follows(s, n.when)
	}
	return n.always != nil
}

// follows says whether a condition is of one kind, and asks about a field of the
// section for values that this field can have.
func (m *Matrix) follows(s section, c *condition) bool {
	name := s.kind(c.Field)
	switch {
	case c.Any != nil:
		return len(c.Any) > 0 && c.Field == "" && c.In == nil && c.AtLeast == "" && !slices.ContainsFunc(c.Any, func(c condition) bool { return !m.follows(s, &c) })
	case c.AtLeast != "":
		return c.AtLeast == threshold && c.In == nil && name == "percent"
	}
	return name != "" && len(c.In) > 0 && !slices.ContainsFunc(c.In, func(value string) bool { return !m.valid(m.Types[name], value, "") })
}

// kind is the type of a field, or nothing if there is no such field.
func (s section) kind(id string) string {
	for _, f := range s.Fields {
		if f.ID == id {
			return f.Type
		}
	}
	return ""
}

// Check returns the fields of a complete application that need a correction.
func (m *Matrix) Check(f Form, now time.Time) []string {
	body, own, ok := m.parts(f.Type)
	out := m.CheckDraft(f)
	if !ok {
		return out
	}
	today := now.UTC().Format(time.DateOnly)
	out = append(out, m.answers("", body, f.Fields, today)...)
	out = append(out, m.documents("", body, f.Fields, "", f.Documents)...)
	if slices.ContainsFunc(f.Documents, func(d Document) bool {
		s := body
		if d.Owner != "" {
			s = own.section
		}
		return !s.Attachments.has(d.Slot) || d.Owner != "" && !slices.ContainsFunc(f.Owners, func(o Owner) bool { return o.ID == d.Owner })
	}) {
		out = append(out, "attachments")
	}
	if len(f.Owners) < own.Min {
		out = append(out, "owners")
	}
	if m.named(f.Owners) {
		for _, o := range f.Owners {
			prefix := "owners." + o.ID + "."
			out = append(out, m.answers(prefix, own.section, o.Fields, today)...)
			out = append(out, m.documents(prefix, own.section, o.Fields, o.ID, f.Documents)...)
		}
		out = append(out, m.together(own.Rules, f)...)
	}
	return once(out)
}

// CheckDraft lets a draft be as incomplete as the customer likes. It has only
// fields that exist, none of them too long, and owners that can be told apart.
func (m *Matrix) CheckDraft(f Form) (out []string) {
	body, own, ok := m.parts(f.Type)
	if !ok {
		return []string{"applicantType"}
	}
	out = m.loose("", "fields", body, f.Fields)
	if len(f.Owners) > own.Max || !m.named(f.Owners) {
		return append(out, "owners")
	}
	for _, o := range f.Owners {
		out = append(out, m.loose("owners."+o.ID+".", "owners."+o.ID, own.section, o.Fields)...)
	}
	return out
}

// Current keeps the answers of an older draft that this version still asks for.
func (m *Matrix) Current(f Form) Form {
	body, own, _ := m.parts(f.Type)
	f.Fields = body.keep(f.Fields)
	kept := make([]Owner, len(f.Owners))
	for i, o := range f.Owners {
		kept[i] = Owner{o.ID, own.keep(o.Fields)}
	}
	f.Owners = kept
	return f
}

func (m *Matrix) parts(applicant string) (section, owners, bool) {
	switch applicant {
	case Individual:
		return m.Individual, owners{}, true
	case Business:
		return m.Business.section, m.Business.Owners, true
	}
	return section{}, owners{}, false
}

func (s section) keep(values map[string]string) map[string]string {
	out := map[string]string{}
	for _, f := range s.Fields {
		if value, ok := values[f.ID]; ok {
			out[f.ID] = value
		}
	}
	return out
}

func (all attachments) has(slot string) bool {
	for _, a := range all {
		if a.Slot == slot {
			return true
		}
	}
	return false
}

// named tells the owners apart. The numbers come from the browser and appear in
// answers and logs, so they are never anything but a UUID.
func (m *Matrix) named(all []Owner) bool {
	seen := map[string]bool{}
	for _, o := range all {
		if seen[o.ID] || !m.ids.MatchString(o.ID) {
			return false
		}
		seen[o.ID] = true
	}
	return true
}

// loose never repeats a name that it does not know.
func (m *Matrix) loose(prefix, whole string, s section, values map[string]string) (out []string) {
	if len(s.keep(values)) != len(values) {
		out = append(out, whole)
	}
	for _, f := range s.Fields {
		most := m.Types[f.Type].Max
		if most == 0 {
			most = m.Types["text"].Max
		}
		if utf8.RuneCountInString(values[f.ID]) > most {
			out = append(out, prefix+f.ID)
		}
	}
	return out
}

// needs says whether something must be there, and whether it must not.
func (m *Matrix) needs(n need, values map[string]string) (must, never bool) {
	if n.when == nil {
		return *n.always, false
	}
	met := m.holds(*n.when, values)
	return met, !met
}

func (m *Matrix) answers(prefix string, s section, values map[string]string, today string) (out []string) {
	for _, f := range s.Fields {
		value := values[f.ID]
		given := !m.blank.MatchString(value)
		must, never := m.needs(f.Required, values)
		name := f.Type
		for _, w := range f.TypeWhen {
			if m.holds(w.When, values) {
				name = w.Type
			}
		}
		if must && !given || given && (never && f.Otherwise == "" || !m.valid(m.Types[name], value, today)) {
			out = append(out, prefix+f.ID)
		}
	}
	return out
}

func (m *Matrix) documents(prefix string, s section, values map[string]string, owner string, all []Document) (out []string) {
	for _, a := range s.Attachments {
		n := 0
		for _, d := range all {
			if d == (Document{a.Slot, owner}) {
				n++
			}
		}
		if must, never := m.needs(a.Required, values); must && n == 0 || never && n > 0 || n > 1 {
			out = append(out, prefix+"attachments."+a.Slot)
		}
	}
	return out
}

func (m *Matrix) together(rules []rule, f Form) (out []string) {
	for _, r := range rules {
		if r.When != nil && !m.holds(*r.When, f.Fields) {
			continue
		}
		met := func(c *condition) bool {
			return slices.ContainsFunc(f.Owners, func(o Owner) bool { return m.holds(*c, o.Fields) })
		}
		switch {
		case r.Each != nil:
			for _, o := range f.Owners {
				if !m.holds(*r.Each, o.Fields) {
					out = append(out, "owners."+o.ID+"."+r.Reports)
				}
			}
		case r.AtLeastOne != nil && !met(r.AtLeastOne), r.None != nil && met(r.None):
			out = append(out, r.Reports)
		}
	}
	return out
}

func (m *Matrix) holds(c condition, values map[string]string) bool {
	switch {
	case c.Any != nil:
		return slices.ContainsFunc(c.Any, func(c condition) bool { return m.holds(c, values) })
	case c.AtLeast == threshold:
		return m.hundredths(values[c.Field]) >= m.hundredths(m.OwnershipThreshold)
	}
	return slices.Contains(c.In, values[c.Field])
}

// hundredths of a percentage, or less than nothing if it is none. Shares are
// compared as integers.
func (m *Matrix) hundredths(percent string) int {
	k, ok := m.Types["percent"]
	if !ok || !k.pattern.MatchString(percent) {
		return -1
	}
	whole, part, _ := strings.Cut(percent, ".")
	n := 0
	for _, digit := range whole + (part + "00")[:2] {
		n = 10*n + int(digit-'0')
	}
	return n
}

func (m *Matrix) valid(k kind, value, today string) bool {
	return (k.Max == 0 || utf8.RuneCountInString(value) <= k.Max) && k.pattern.MatchString(value) && (k.Values == nil || slices.Contains(k.Values, value)) &&
		(k.Algorithm == "" || algorithms[k.Algorithm](m, value)) && (k.NotAfter == "" || value <= today)
}

func once(names []string) (out []string) {
	for _, name := range names {
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}
