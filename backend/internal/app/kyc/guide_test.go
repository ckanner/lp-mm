package kyc_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/gen/walletspec"
)

// The shared list covers every answer that is masked, in each version of the form.
func TestReviewGuide(t *testing.T) {
	g, err := kyc.ReadGuide(walletspec.KycReview, archive(t))
	if err != nil || g.Version != 1 || g.Confirmed {
		t.Fatal("compliance has not agreed to a list yet", g, err)
	}
	person, firm := g.Checklist(kyc.Individual), g.Checklist(kyc.Business)
	if len(person) != 5 || len(firm) != 6 || person[0].Text == "" {
		t.Fatal(person, firm)
	}
	ids := func(all []kyc.Check) (out []string) {
		for _, c := range all {
			out = append(out, c.ID)
		}
		return out
	}
	whole := ids(person)
	slices.Reverse(whole)
	if !g.Complete(kyc.Individual, 1, kyc.Items(whole)) || !g.Complete(kyc.Business, 1, kyc.Items(ids(firm))) {
		t.Error("all of it is not enough, in another order")
	}
	for name, ok := range map[string]bool{
		"one missing": g.Complete(kyc.Individual, 1, kyc.Items(whole[1:])), "one twice": g.Complete(kyc.Individual, 1, kyc.Items(append(slices.Clone(whole), whole[0]))),
		"another version": g.Complete(kyc.Individual, 2, kyc.Items(whole)), "another applicant": g.Complete(kyc.Business, 1, kyc.Items(whole)), "nothing": g.Complete(kyc.Individual, 1, ""),
		"no guide": kyc.Guide{}.Complete(kyc.Individual, 0, ""),
	} {
		if ok {
			t.Error("complete with", name)
		}
	}
	for field, want := range map[string]string{"firstName": "NAME", "passportNumber": "DOCUMENT", "nationality": "", "name": "", "registrationNumber": ""} {
		if got := g.Section(kyc.Individual, false, field); got != want {
			t.Error(field, got)
		}
	}
	if a, b, c := g.Section(kyc.Business, true, "idNumber"), g.Section(kyc.Business, false, "idNumber"), g.Section(kyc.Business, false, "registrationNumber"); a != "OWNER" || b != "" || c != "REGISTRATION" {
		t.Error(a, b, c)
	}
}

func TestViewRules(t *testing.T) {
	for used, want := range map[[2]int64]bool{{60, 200}: false, {61, 61}: true, {1, 201}: true, {0, 0}: false} {
		if kyc.StandardViews.Exceeded(used[0], used[1]) != want {
			t.Error(used)
		}
	}
	if !(kyc.ViewRules{}).Exceeded(1, 1) {
		t.Error("no rules let everybody look")
	}
}

func TestBrokenReviewGuides(t *testing.T) {
	const table = `{"version":1,"individual":{"fields":[{"id":"a","tier":"PII"},{"id":"b","tier":"BASIC"}]},"business":{"fields":[{"id":"c","tier":"SENSITIVE"}],"owners":{"fields":[{"id":"d","tier":"PII"}]}}}`
	const later = `{"version":2,"individual":{"fields":[{"id":"a","tier":"BASIC"},{"id":"e","tier":"PII"}]},"business":{"fields":[{"id":"c","tier":"SENSITIVE"}],"owners":{"fields":[{"id":"d","tier":"PII"}]}}}`
	const good = `{"version":1,"individual":{"checklist":[{"id":"x","text":"X"}],"sections":[{"id":"ONE","fields":["a","e"]}]},"business":{"checklist":[{"id":"y","text":"Y"}],"sections":[{"id":"TWO","fields":["c"]}],"ownerSections":[{"id":"THREE","fields":["d"]}]}}`
	forms, err := kyc.ReadArchive(table, later)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kyc.ReadGuide(good, forms); err != nil {
		t.Fatal(err)
	}
	many := []kyc.Check{}
	for n := range 31 {
		many = append(many, kyc.Check{ID: "x" + strings.Repeat("a", n), Text: "X"})
	}
	long, _ := json.Marshal(many)
	for name, change := range map[string][2]string{
		"no version": {`"version":1`, `"version":0`}, "no JSON": {good, "{"}, "no items": {`[{"id":"x","text":"X"}]`, "[]"}, "no words": {`"text":"Y"`, `"text":" "`}, "an odd item": {`"id":"y"`, `"id":"Y y"`},
		"an item twice": {`{"id":"x","text":"X"}`, `{"id":"x","text":"X"},{"id":"x","text":"Z"}`}, "too many": {`[{"id":"x","text":"X"}]`, string(long)},
		"an answer of a later form missing": {`["a","e"]`, `["a"]`}, "an answer of the firm missing": {`{"id":"TWO","fields":["c"]}`, ""}, "an answer of an owner missing": {`{"id":"THREE","fields":["d"]}`, ""},
		"an answer twice": {`["a","e"]`, `["a","e","a"]`}, "one that nobody hides": {`["a","e"]`, `["a","e","b"]`}, "a section twice": {`{"id":"ONE","fields":["a","e"]}`, `{"id":"ONE","fields":["a"]},{"id":"ONE","fields":["e"]}`},
		"an odd section": {`"ONE"`, `"one"`}, "a section of the staff": {`"ONE"`, `"NOTES"`}, "an empty section": {`{"id":"TWO",`, `{"id":"NONE","fields":[]},{"id":"TWO",`}, "owners of a person": {`["a","e"]}]`, `["a","e"]}],"ownerSections":[]`},
	} {
		bad := strings.Replace(good, change[0], change[1], 1)
		if bad == good {
			t.Fatal("nothing changed", name)
		}
		if g, err := kyc.ReadGuide(bad, forms); err == nil || g.Version != 0 {
			t.Error("accepted", name)
		}
	}
}
