package operations

import (
	"fmt"
	"strings"
	"testing"

	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func TestRecoveryDecision(t *testing.T) {
	good := RecoveryDecision{OperationID: "agree-1", RecoveryID: "REC1", Consent: "AGREE", Reason: "It is the same passport."}
	for name, c := range map[string]struct {
		change func(*RecoveryDecision)
		valid  bool
	}{
		"complete": {func(*RecoveryDecision) {}, true}, "a refusal": {func(c *RecoveryDecision) { c.Consent = "REFUSE" }, true}, "wide letters": {func(c *RecoveryDecision) { c.Reason = strings.Repeat("证", 500) }, true},
		"no number": {func(c *RecoveryDecision) { c.OperationID = "" }, false}, "no request": {func(c *RecoveryDecision) { c.RecoveryID = "" }, false}, "no consent": {func(c *RecoveryDecision) { c.Consent = "" }, false}, "another one": {func(c *RecoveryDecision) { c.Consent = "MAYBE" }, false},
		"no reason": {func(c *RecoveryDecision) { c.Reason = "" }, false}, "an empty one": {func(c *RecoveryDecision) { c.Reason = " \n\t" }, false}, "a novel": {func(c *RecoveryDecision) { c.Reason = strings.Repeat("a", 501) }, false},
		"no text": {func(c *RecoveryDecision) { c.Reason = "a\xff" }, false}, "what no table takes": {func(c *RecoveryDecision) { c.Reason = "a\x00" }, false},
	} {
		in := good
		c.change(&in)
		if in.Valid() != c.valid {
			t.Error(name)
		}
	}

	want := good.Intent("issuer")
	if want.CommandID() != "agree-1" || good.CommandID() != "agree-1" || want.Action() != "WALLET_RECOVERY_AGREE" || want.Reason() != "AGREE" || want.ReadGrant() != id.WalletCompliance || len(want.Fingerprint()) != 64 {
		t.Fatal(want)
	}
	for name, c := range map[string]struct {
		same   bool
		change func(*RecoveryDecision)
	}{"reason": {true, func(c *RecoveryDecision) { c.Reason = "Another." }}, "request": {false, func(c *RecoveryDecision) { c.RecoveryID = "REC2" }}, "consent": {false, func(c *RecoveryDecision) { c.Consent = "REFUSE" }}} {
		other := good
		c.change(&other)
		got := other.Intent("issuer")
		if (got.Fingerprint() == want.Fingerprint()) != c.same {
			t.Error("wrong fingerprint for another", name)
		}
		if strings.Contains(fmt.Sprintf("%+v", got), other.Reason) {
			t.Error("a reason in the records", name)
		}
	}
	if good.Intent("other").Fingerprint() == want.Fingerprint() {
		t.Error("the same for another entity")
	}
	for action, want := range map[string]string{"WALLET_RECOVERY_AGREE": id.WalletCompliance, "WALLET_KYC_REJECT": id.WalletCompliance, "WALLET_POLICY_PROPOSE": id.WalletPolicies, "WALLET_POLICY_APPROVE": id.WalletPolicies,
		"WALLET_POLICY_REJECT": id.WalletPolicies, "WALLET_POLICY_STOP": id.WalletStops, "RULE_MANAGE": "", "": ""} {
		if got := WalletGrant(action); got != want {
			t.Error(action, got)
		}
	}
}
