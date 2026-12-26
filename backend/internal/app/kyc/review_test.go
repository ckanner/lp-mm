package kyc

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestActions(t *testing.T) {
	all := slices.Collect(func(yield func(string) bool) {
		for status := range position {
			if !yield(status) {
				return
			}
		}
	})
	want := map[Action]map[string]string{
		Approve: {"PENDING_INTERNAL": "APPROVED_INTERNAL"}, Reject: {"PENDING_INTERNAL": "REJECTED_INTERNAL"},
		Suspend: {"ACTIVE": "SUSPENDED", "VA_OPENED": "PROVISIONING_REVIEW"}, Resume: {"SUSPENDED": "ACTIVE"},
		Close: {"APPROVED_INTERNAL": "CLOSED", "PENDING_KYC_VENDOR": "CLOSED", "APPROVED_KYC_VENDOR": "CLOSED", "VA_OPENED": "CLOSED", "PROVISIONING_REVIEW": "CLOSED"},
		Retry: {"PENDING_KYC_VENDOR": "PENDING_KYC_VENDOR"}, Release: {"REJECTED_KYC_VENDOR": "REJECTED_KYC_VENDOR"}, "OTHER": {},
	}
	for action, moves := range want {
		for _, from := range append(all, "") {
			if got := action.From(from); got != moves[from] {
				t.Errorf("%s from %s: %q", action, from, got)
			}
		}
	}
}

func TestOrders(t *testing.T) {
	good := Order{RequestID: "R1", By: "ops-1", Reference: "case-1", ID: "A1", Version: 1, Revision: 2, Action: Close, Code: "WITHDRAWN", Note: strings.Repeat("字", 2000)}
	for name, c := range map[string]struct {
		change func(*Order)
		wrong  []string
	}{
		"as it is":                 {func(*Order) {}, nil},
		"approval without a word":  {func(o *Order) { o.Action, o.Code, o.Checklist, o.Checked = Approve, "", 1, "a,b" }, nil},
		"approval with a word":     {func(o *Order) { o.Action, o.Checklist, o.Checked = Approve, 1, "a" }, nil},
		"the word of before":       {func(o *Order) { o.Code = "ATTACHMENTS_NOT_VIEWED" }, []string{"reason_code"}},
		"approval without a list":  {func(o *Order) { o.Action, o.Checked = Approve, "a" }, []string{"checklist"}},
		"approval of nothing":      {func(o *Order) { o.Action, o.Checklist = Approve, 1 }, []string{"checklist"}},
		"approval out of order":    {func(o *Order) { o.Action, o.Checklist, o.Checked = Approve, 1, "b,a" }, []string{"checklist"}},
		"a list for nothing":       {func(o *Order) { o.Checklist = 1 }, []string{"checklist"}},
		"items for nothing":        {func(o *Order) { o.Checked = "a" }, []string{"checklist"}},
		"approval with a phrase":   {func(o *Order) { o.Action, o.Code, o.Checklist, o.Checked = Approve, "looks good", 1, "a" }, []string{"reason_code"}},
		"closed without a word":    {func(o *Order) { o.Code = "" }, []string{"reason_code"}},
		"refusal":                  {func(o *Order) { o.Action, o.Reason = Reject, strings.Repeat("字", 500) }, nil},
		"refusal without a reason": {func(o *Order) { o.Action, o.Reason = Reject, " \n" }, []string{"customer_reason"}},
		"reason that nobody reads": {func(o *Order) { o.Reason = " " }, []string{"customer_reason"}},
		"long reason":              {func(o *Order) { o.Action, o.Reason = Reject, strings.Repeat("字", 501) }, []string{"customer_reason"}},
		"null in the reason":       {func(o *Order) { o.Action, o.Reason = Reject, "a\x00" }, []string{"customer_reason"}},
		"broken note":              {func(o *Order) { o.Note = "\xff" }, []string{"note"}},
		"long note":                {func(o *Order) { o.Note += "x" }, []string{"note"}},
		"nothing":                  {func(o *Order) { *o = Order{} }, []string{"request_id", "by", "reference", "application_id", "version", "revision", "action", "reason_code"}},
		"resume":                   {func(o *Order) { o.Action = Resume }, nil},
		"resume without a note":    {func(o *Order) { o.Action, o.Note = Resume, " " }, []string{"note"}},
		"release without a note":   {func(o *Order) { o.Action, o.Note = Release, "" }, []string{"note"}},
		"agreed":                   {func(o *Order) { o.Action, o.Pair = Release, "R0" }, nil},
		"refused":                  {func(o *Order) { o.Action, o.Pair, o.Refuse = Resume, "R0", true }, nil},
		"refused without a review": {func(o *Order) { o.Action, o.Refuse = Resume, true }, []string{"pair"}},
		"agreed with itself":       {func(o *Order) { o.Action, o.Pair = Resume, "R1" }, []string{"pair"}},
		"agreed to something else": {func(o *Order) { o.Action, o.Pair = Resume, "a b" }, []string{"pair"}},
		"closed by two people":     {func(o *Order) { o.Pair = "R0" }, []string{"pair"}},
		"closed and refused":       {func(o *Order) { o.Refuse = true }, []string{"pair"}},
		"another spelling":         {func(o *Order) { o.By = "Ops-1" }, []string{"by"}},
		"the system":               {func(o *Order) { o.By = "system:expiry" }, []string{"by"}},
		"spaces":                   {func(o *Order) { o.RequestID, o.By, o.Reference, o.ID = "a b", "a b", "a b", "a b" }, []string{"request_id", "by", "reference", "application_id"}},
	} {
		o := good
		c.change(&o)
		var want error
		if c.wrong != nil {
			want = Refusal{Invalid, c.wrong}
		}
		if err := o.Check(); !reflect.DeepEqual(err, want) {
			t.Errorf("%s: %+v", name, err)
		}
	}
}

func TestDeclined(t *testing.T) {
	seen := map[string]bool{}
	for _, locale := range []string{"zh-CN", "en-US"} {
		for _, reason := range []string{"", "DOCUMENT_UNREADABLE"} {
			text := Declined(locale, reason)
			if text == "" || seen[text] {
				t.Error("no text of its own", locale, reason)
			}
			seen[text] = true
		}
		// What the provider says itself may name somebody.
		if Declined(locale, "OTHER") != Declined(locale, "") {
			t.Error("another text", locale)
		}
	}
	if Declined("fr-FR", "DOCUMENT_UNREADABLE") != Declined("en-US", "DOCUMENT_UNREADABLE") {
		t.Error("no text for another language")
	}
}
