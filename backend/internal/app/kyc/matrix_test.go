package kyc

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

type sampleForm struct {
	ApplicantType string
	Fields        map[string]string
	Owners        []struct {
		OwnerID string
		Fields  map[string]string
	}
	Documents []sampleDocument
}

type sampleDocument struct{ Slot, OwnerID string }

// A case changes one complete form. A null takes an answer away.
type sampleCase struct {
	Name, Form, ApplicantType string
	Fields, Owner             map[string]*string
	Without                   []string
	Extra                     []sampleDocument
	Want, Draft               []string
}

func shared(t *testing.T) *Matrix {
	t.Helper()
	m, err := Parse(source(t, "kyc-fields.json"), source(t, "countries.json"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func source(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("../../../../contracts/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func change(values map[string]string, by map[string]*string) {
	for name, value := range by {
		if delete(values, name); value != nil {
			values[name] = *value
		}
	}
}

// Both ends run the same samples and must report the same names in the same order.
func TestSharedSamples(t *testing.T) {
	m := shared(t)
	var samples struct {
		Today string
		Forms map[string]json.RawMessage
		Cases []json.RawMessage
	}
	if err := json.Unmarshal([]byte(source(t, "examples/kyc.json")), &samples); err != nil || len(samples.Cases) < 150 {
		t.Fatal(err, len(samples.Cases))
	}
	// Late in the evening of that day it is the next one further east.
	now, err := time.Parse(time.DateTime, samples.Today+" 23:59:59")
	if err != nil {
		t.Fatal(err)
	}
	now = now.In(time.FixedZone("east", 14*3600))
	for _, raw := range samples.Cases {
		var c sampleCase
		var form sampleForm
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		// The parts that a case names replace those of the complete form.
		var parts struct {
			Owners, Documents json.RawMessage
		}
		if err := json.Unmarshal(raw, &parts); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(samples.Forms[c.Form], &form); err != nil {
			t.Fatal(c.Name, err)
		}
		if parts.Owners != nil {
			form.Owners = nil
			if err := json.Unmarshal(parts.Owners, &form.Owners); err != nil {
				t.Fatal(err)
			}
		}
		if parts.Documents != nil {
			form.Documents = nil
			if err := json.Unmarshal(parts.Documents, &form.Documents); err != nil {
				t.Fatal(err)
			}
		}
		t.Run(c.Name, func(t *testing.T) {
			f := Form{Type: form.ApplicantType, Fields: form.Fields}
			if c.ApplicantType != "" {
				f.Type = c.ApplicantType
			}
			change(f.Fields, c.Fields)
			for i, o := range form.Owners {
				if i == 0 {
					change(o.Fields, c.Owner)
				}
				f.Owners = append(f.Owners, Owner{o.OwnerID, o.Fields})
			}
			for _, d := range append(form.Documents, c.Extra...) {
				if !slices.Contains(c.Without, d.Slot) {
					f.Documents = append(f.Documents, Document{d.Slot, d.OwnerID})
				}
			}
			if got := m.CheckDraft(f); !slices.Equal(got, c.Draft) {
				t.Errorf("draft: want %v, got %v", c.Draft, got)
			}
			got := m.Check(f, now)
			if c.Want == nil {
				if !slices.Contains(got, "owners") {
					t.Error("accepted", got)
				}
				return
			}
			if !slices.Equal(got, c.Want) {
				t.Errorf("want %v, got %v", c.Want, got)
			}
		})
	}
}

// An older draft keeps what this version still asks for, and nothing else.
func TestCurrent(t *testing.T) {
	m := shared(t)
	fields := map[string]string{"companyName": "Sample", "fax": "1"}
	got := m.Current(Form{Type: Business, Fields: fields, Owners: []Owner{{"O1", map[string]string{"name": "Pat", "shoeSize": "42"}}}})
	if len(got.Fields) != 1 || got.Fields["companyName"] != "Sample" || len(got.Owners) != 1 || got.Owners[0].ID != "O1" || len(got.Owners[0].Fields) != 1 || got.Owners[0].Fields["name"] != "Pat" {
		t.Fatal(got)
	}
	if len(fields) != 2 {
		t.Fatal("changed the form of the caller")
	}
}

// A rule that this build would have to ignore stops it before it answers anybody.
func TestParseRefuses(t *testing.T) {
	matrix, countries := source(t, "kyc-fields.json"), source(t, "countries.json")
	for name, c := range map[string][2]string{
		"not JSON":              {matrix, ""},
		"no version":            {`"version": 3`, `"version": 0`},
		"no blank":              {`"blank": "^[\\p{Zs}\\t\\n\\r]*$"`, `"blank": ""`},
		"broken blank":          {`"blank": "^[`, `"blank": "(^[`},
		"broken pattern":        {`"^[0-9]{3}-[0-9]{2}-[0-9]{4}$"`, `"("`},
		"unknown algorithm":     {`"ssnAssignedRange"`, `"ssnAreaTable"`},
		"unknown deadline":      {`"notAfter": "today"`, `"notAfter": "birthday"`},
		"no owner numbers":      {`"idPattern": "`, `"idFormat": "`},
		"no text":               {"\"text\": {\n      \"max\": 200", "\"text\": {\n      \"most\": 200"},
		"no threshold":          {`"ownershipThreshold": "25.00"`, `"ownershipThreshold": "a quarter"`},
		"no percentages":        {`"percent": {`, `"share": {`},
		"unknown type":          {`"type": "gender"`, `"type": "sex"`},
		"unknown special type":  {`"type": "hanName"`, `"type": "nativeName"`},
		"unknown otherwise":     {`"otherwise": "optional"`, `"otherwise": "hidden"`},
		"rule without a part":   {`"atLeastOne": {`, `"exactlyOne": {`},
		"rule without a report": {`"reports": "principal"`, `"report": "principal"`},
		"broken need":           {`"required": true`, `"required": "yes"`},
	} {
		broken := strings.Replace(matrix, c[0], c[1], 1)
		if m, err := Parse(broken, countries); broken == matrix || m != nil || err == nil {
			t.Error("accepted", name)
		}
	}
	if m, err := Parse(matrix, "{}"); m != nil || err != ErrMatrix {
		t.Error("accepted no countries", err)
	}
}
