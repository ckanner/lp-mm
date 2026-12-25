package kyc

import (
	"encoding/json"
	"os"
	"regexp"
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
	try := func(name, old, next string) error {
		t.Helper()
		broken := strings.Replace(matrix, old, next, 1)
		m, err := Parse(broken, countries)
		if broken == matrix || m != nil || err == nil {
			t.Error("accepted", name)
			return nil
		}
		return err
	}
	const principal = "\"field\": \"principal\",\n            \"in\": [\n              \"true\"\n            ]"
	for name, c := range map[string][2]string{
		"no version":              {`"version": 3`, `"version": 0`},
		"no blank":                {regexp.MustCompile(`"blank": "\^.*"`).FindString(matrix), `"blank": ""`},
		"broken blank":            {`"blank": "^[`, `"blank": "(^[`},
		"broken pattern":          {`"^[0-9]{3}-[0-9]{2}-[0-9]{4}$"`, `"("`},
		"unknown algorithm":       {`"ssnAssignedRange"`, `"ssnAreaTable"`},
		"unknown deadline":        {`"notAfter": "today"`, `"notAfter": "birthday"`},
		"another scale":           {`"scale": 2`, `"scale": 3`},
		"scale of a number":       {`"max": 20,`, `"max": 20, "scale": 2,`},
		"no owner numbers":        {regexp.MustCompile(`"idPattern": ".*"`).FindString(matrix), `"idPattern": ""`},
		"no text":                 {`"max": 200,`, `"max": 0,`},
		"no threshold":            {`"ownershipThreshold": "25.00"`, `"ownershipThreshold": "a quarter"`},
		"no percentages":          {`"percent": {`, `"share": {`},
		"unknown type":            {`"type": "gender"`, `"type": "sex"`},
		"unknown special type":    {`"type": "hanName"`, `"type": "nativeName"`},
		"unknown otherwise":       {`"otherwise": "optional"`, `"otherwise": "hidden"`},
		"nothing about a need":    {"\"required\": true,\n        \"tier\"", `"tier"`},
		"need of nothing":         {`"required": true`, `"required": null`},
		"document without a slot": {`"slot": "ownerId"`, `"slot": ""`},
		"document for nobody":     {"\"slot\": \"ownerId\",\n          \"required\": true", `"slot": "ownerId"`},
		"need of a ghost":         {`"field": "residenceCountry"`, `"field": "ghost"`},
		"part about a ghost":      {`"field": "nativeLanguageEnglish"`, `"field": "ghost"`},
		"type by a ghost":         {"\"when\": {\n              \"field\": \"nationality\"", `"when": { "field": "ghost"`},
		"rule about a ghost":      {`"field": "principal"`, `"field": "ghost"`},
		"rule when a ghost":       {"\"when\": {\n            \"field\": \"ownersAboveThreshold\"", `"when": { "field": "principal"`},
		"value of nobody":         {"\"in\": [\n                \"CN\"", `"in": [ "XX"`},
		"no value":                {principal, `"field": "principal", "in": []`},
		"no part":                 {principal, `"any": []`},
		"no condition":            {principal, ""},
		"field of a choice":       {`"any": [`, `"field": "nationality", "any": [`},
		"values of a choice":      {`"any": [`, `"in": ["CN"], "any": [`},
		"threshold of a choice":   {`"any": [`, `"atLeast": "ownershipThreshold", "any": [`},
		"unknown threshold":       {`"atLeast": "ownershipThreshold"`, `"atLeast": "usStates"`},
		"threshold with values":   {`"atLeast": "ownershipThreshold"`, `"atLeast": "ownershipThreshold", "in": ["25"]`},
		"threshold of an answer":  {"\"field\": \"percent\",\n                \"atLeast\"", `"field": "control", "atLeast"`},
		"rule without a part":     {"\"atLeastOne\": {\n            " + principal + "\n          }", `"when": null`},
		"rule of two parts":       {`"reports": "owners",`, `"reports": "owners", "none": { "field": "control", "in": ["true"] },`},
		"rule without a report":   {`"reports": "principal"`, `"reports": ""`},
		"report on no owner":      {`"reports": "principal"`, `"reports": "owners"`},
		"report on an owner":      {`"reports": "ownersAboveThreshold"`, `"reports": "percent"`},
		"no size":                 {`"maxBytes": 5242880`, `"maxBytes": 0`},
		"no media type":           {"\"mediaTypes\": [\n      \"image/jpeg\",\n      \"image/png\",\n      \"application/pdf\"\n    ]", `"mediaTypes": []`},
		"unknown media type":      {`"image/png"`, `"image/webp"`},
		"no proof":                {"\"attachments\": [\n      {\n        \"slot\": \"recoveryIdentity\",\n        \"required\": true\n      }\n    ]", `"attachments": []`},
		"proof without a slot":    {`"slot": "recoveryIdentity"`, `"slot": ""`},
	} {
		if err := try(name, c[0], c[1]); err != ErrMatrix {
			t.Error(name, err)
		}
	}
	// The name of a member decides what it means. An unknown one is a rule too.
	for next, old := range map[string]string{
		"notIn": "in", "atMost": "atLeast", "allOf": "any", "maximum": "max", "regexp": "pattern", "notBefore": "notAfter", "unless": "when", "exactlyOne": "atLeastOne",
		"report": "reports", "idFormat": "idPattern", "variant": "typeWhen", "mandatory": "required", "nobody": "none", "sanctions": "recovery",
	} {
		rules := matrix[strings.Index(matrix, `"types"`):]
		err := try(next, rules, strings.Replace(rules, `"`+old+`": `, `"`+next+`": `, 1))
		if err == nil || !strings.Contains(err.Error(), `unknown field "`+next+`"`) {
			t.Error(next, err)
		}
	}
	if err := try("another limit", `"maxBytes"`, `"minBytes"`); err == nil || !strings.Contains(err.Error(), "minBytes") {
		t.Error("limit", err)
	}
	if err := try("a word", `"required": true`, `"required": "yes"`); err == ErrMatrix {
		t.Error("read a word", err)
	}
	for _, c := range [][2]string{{"", countries}, {matrix, ""}, {matrix, "{}"}} {
		if m, err := Parse(c[0], c[1]); m != nil || err == nil {
			t.Error("accepted nothing", len(c[0]))
		}
	}
}
