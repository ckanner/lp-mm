package operations

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func walletSample() WalletDecision {
	return WalletDecision{OperationID: "reject-1", ApplicationID: "APP1", Version: "2", ExpectedVersion: "3", Action: "REJECT", ReasonCode: "BLURRED", Reference: "CASE-1", CustomerReason: "Send it again.", Note: "The edge is missing."}
}

func TestWalletDecision(t *testing.T) {
	good := walletSample()
	got, err := good.Order("ops-1")
	if want := (kyc.Order{RequestID: "reject-1", By: "ops-1", Reference: "CASE-1", ID: "APP1", Version: 2, Revision: 3, Action: kyc.Reject, Code: "BLURRED", Reason: "Send it again.", Note: "The edge is missing."}); err != nil || got != want {
		t.Fatal(got, err)
	}
	pair := WalletDecision{OperationID: "agree-1", ApplicationID: "APP1", Version: "2", ExpectedVersion: "3", Action: "RESUME", ReasonCode: "CLEARED", Reference: "CASE-1", Note: "Agreed.", PairID: "ask-1", Consent: "AGREE"}
	if got, err = pair.Order("ops-2"); err != nil || got.Pair != "ask-1" || got.Refuse {
		t.Fatal(got, err)
	}
	approve := WalletDecision{OperationID: "approve-1", ApplicationID: "APP1", Version: "2", ExpectedVersion: "3", Action: "APPROVE", Reference: "CASE-1", ChecklistVersion: "1", Checklist: []string{"b", "a"}}
	if got, err = approve.Order("ops-1"); err != nil || got.Code != "ATTACHMENTS_NOT_VIEWED" || got.Checklist != 1 || got.Checked != "a,b" {
		t.Fatal("an approval that does not say what is missing", got, err)
	}
	if why := approve.Intent("issuer").Reason(); why != "ATTACHMENTS_NOT_VIEWED CASE-1" {
		t.Fatal(why)
	}
	pair.Consent = "REFUSE"
	if got, err = pair.Order("ops-2"); err != nil || got.Pair != "ask-1" || !got.Refuse {
		t.Fatal(got, err)
	}
	for name, change := range map[string]func(*WalletDecision){
		"no number": func(c *WalletDecision) { c.OperationID = "" }, "no case": func(c *WalletDecision) { c.Reference = "" }, "a long word": func(c *WalletDecision) { c.ReasonCode = strings.Repeat("A", 49) },
		"no version": func(c *WalletDecision) { c.Version = "" }, "a version with a sign": func(c *WalletDecision) { c.Version = "+2" }, "a padded one": func(c *WalletDecision) { c.ExpectedVersion = "03" },
		"a negative one": func(c *WalletDecision) { c.ExpectedVersion = "-3" }, "a huge one": func(c *WalletDecision) { c.Version = "9223372036854775808" }, "another action": func(c *WalletDecision) { c.Action = "DELETE" },
		"consent alone": func(c *WalletDecision) { c.Consent = "AGREE" }, "a review alone": func(c *WalletDecision) { c.PairID = "ask-1" }, "another consent": func(c *WalletDecision) { *c = pair; c.Consent = "MAYBE" }, "an answer to itself": func(c *WalletDecision) { *c = pair; c.PairID = c.OperationID },
		"nothing for the customer": func(c *WalletDecision) { c.CustomerReason = "" }, "nobody": func(c *WalletDecision) { c.ApplicationID = "" },
		"an approval without a list": func(c *WalletDecision) { *c = approve; c.ChecklistVersion = "" }, "an approval of nothing": func(c *WalletDecision) { *c = approve; c.Checklist = nil },
		"a list for something else": func(c *WalletDecision) { c.ChecklistVersion = "x" }, "items for something else": func(c *WalletDecision) { c.Checklist = []string{"a"} },
		"an approval with a word": func(c *WalletDecision) { *c = approve; c.ReasonCode = "SEEN" },
	} {
		bad := good
		change(&bad)
		if got, err := bad.Order("ops-1"); err == nil || got != (kyc.Order{}) {
			t.Error("accepted", name, got, err)
		}
		var refusal kyc.Refusal
		if _, err := bad.Order("ops-1"); !errors.As(err, &refusal) || refusal.Code != kyc.Invalid {
			t.Error("another refusal", name, err)
		}
	}
}

// The common records keep their digests for good. A short text could be guessed
// from one, so neither text goes in.
func TestWalletIntent(t *testing.T) {
	good := walletSample()
	want := good.Intent("issuer")
	if want.CommandID() != "reject-1" || want.Action() != "WALLET_KYC_REJECT" || want.Reason() != "BLURRED CASE-1" || want.ReadGrant() != id.WalletCompliance || len(want.Fingerprint()) != 64 || good.CommandID() != "reject-1" {
		t.Fatal(want)
	}
	asked := want.Proposal()
	if asked.Reason() != "SECOND_REVIEW_AWAITED" || want.Reason() != "BLURRED CASE-1" || asked.Fingerprint() != want.Fingerprint() || asked.Action() != want.Action() || asked.CommandID() != want.CommandID() {
		t.Error("the second person would know why", asked)
	}
	for name, c := range map[string]struct {
		same   bool
		change func(*WalletDecision)
	}{
		"note": {true, func(c *WalletDecision) { c.Note = "Another." }}, "reason": {true, func(c *WalletDecision) { c.CustomerReason = "Another." }}, "application": {false, func(c *WalletDecision) { c.ApplicationID = "APP2" }},
		"version": {false, func(c *WalletDecision) { c.Version = "3" }}, "revision": {false, func(c *WalletDecision) { c.ExpectedVersion = "2" }}, "action": {false, func(c *WalletDecision) { c.Action = "APPROVE" }},
		"consent": {false, func(c *WalletDecision) { c.Consent = "AGREE" }}, "pair": {false, func(c *WalletDecision) { c.PairID = "ask-1" }}, "word": {false, func(c *WalletDecision) { c.ReasonCode = "OTHER" }},
		"case": {false, func(c *WalletDecision) { c.Reference = "CASE-2" }}, "list": {false, func(c *WalletDecision) { c.ChecklistVersion = "1" }}, "items": {false, func(c *WalletDecision) { c.Checklist = []string{"a"} }}, "shifted": {false, func(c *WalletDecision) { c.ReasonCode, c.Reference = "BLURRED CASE-1", "" }},
	} {
		other := good
		c.change(&other)
		got := other.Intent("issuer")
		if (got.Fingerprint() == want.Fingerprint()) != c.same {
			t.Error("wrong fingerprint for another", name)
		}
		if text := fmt.Sprintf("%+v", got); strings.Contains(text, other.Note) || strings.Contains(text, other.CustomerReason) {
			t.Error("a text in the records", name)
		}
	}
	if good.Intent("other").Fingerprint() == want.Fingerprint() {
		t.Error("the same for another entity")
	}
}

func TestWalletGrants(t *testing.T) {
	who := func(role string, grants ...string) Operator {
		return Operator{Entity: "issuer", Actor: "someone", Role: role, Revision: 1, Grants: grants}
	}
	for name, c := range map[string]struct {
		s             Operator
		reads, decide bool
	}{
		"reader": {who("ops-reader", id.WalletCustomers), true, false}, "reviewer": {who("operator", id.WalletCompliance), true, true}, "an operator who reads": {who("operator", id.WalletCustomers), true, false},
		"a reader with too much": {who("ops-reader", id.WalletCompliance), false, false}, "payouts": {who("operator", id.WalletPayouts), false, false}, "finance": {who("operator", "CASH_REGISTER", "USER_ADMIN"), false, false},
		"nobody": {Operator{Grants: []string{id.WalletCustomers, id.WalletCompliance}}, false, false},
	} {
		if c.s.ReadsCustomers() != c.reads || c.s.ReviewsCustomers() != c.decide {
			t.Error(name, c.s.ReadsCustomers(), c.s.ReviewsCustomers())
		}
	}
}
