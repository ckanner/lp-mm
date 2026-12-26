package operations

import (
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/walletpolicy"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

// Two commands are the same when they say the same. The common records keep nothing of
// them but the action, the reason and the digest.
func TestPolicyIntent(t *testing.T) {
	one, two := "1", "2"
	ask := PolicyProposal{OperationID: "op-1", Kind: "WITHDRAW_LIMITS", Key: "USD", ExpectedVersion: "3", Content: walletpolicy.Columns{"single_limit": &one, "review_single_limit": nil}, Reason: "case 1"}
	say := PolicyDecision{OperationID: "op-1", ProposalID: "P-1", Consent: Agree, Reason: "case 1"}
	halt := PolicyStop{OperationID: "op-1", Kind: "WITHDRAW_LIMITS", Key: "USD", Reason: "case 1"}
	change := func(edit func(*PolicyProposal)) WalletIntent {
		c := ask
		edit(&c)
		return c.Intent("issuer")
	}
	no, other, late := say, say, halt
	no.Consent, other.ProposalID, late.Key = Refuse, "P-2", "USDT"
	seen := map[string]bool{}
	for name, x := range map[string]struct {
		intent WalletIntent
		action string
	}{
		"proposal": {ask.Intent("issuer"), PolicyPropose}, "another issuer": {ask.Intent("other"), PolicyPropose},
		"another kind": {change(func(c *PolicyProposal) { c.Kind = "WITHDRAW_FEES" }), PolicyPropose}, "another series": {change(func(c *PolicyProposal) { c.Key = "USDT" }), PolicyPropose},
		"another version": {change(func(c *PolicyProposal) { c.ExpectedVersion = "4" }), PolicyPropose}, "another reason": {change(func(c *PolicyProposal) { c.Reason = "case 2" }), PolicyPropose},
		"another number": {change(func(c *PolicyProposal) {
			c.Content = walletpolicy.Columns{"single_limit": &two, "review_single_limit": nil}
		}), PolicyPropose},
		"a number for none": {change(func(c *PolicyProposal) {
			c.Content = walletpolicy.Columns{"single_limit": &one, "review_single_limit": &one}
		}), PolicyPropose},
		"agreement": {say.Intent("issuer"), PolicyApprove}, "another proposal": {other.Intent("issuer"), PolicyApprove}, "stop": {halt.Intent("issuer"), PolicyHalt}, "stop of another": {late.Intent("issuer"), PolicyHalt},
	} {
		digest := x.intent.Fingerprint()
		if x.intent.CommandID() != "op-1" || x.intent.Action() != x.action || len(digest) != 64 || seen[digest] {
			t.Error(name, x.intent)
		}
		seen[digest] = true
	}
	if got := no.Intent("issuer"); got.Action() != PolicyReject {
		t.Error("a refusal", got)
	}
	if ask.CommandID() != "op-1" || say.CommandID() != "op-1" || halt.CommandID() != "op-1" {
		t.Error("another number")
	}
}

func TestPolicyReaders(t *testing.T) {
	for name, x := range map[string]struct {
		role  id.Role
		grant string
		reads bool
	}{
		"payout reader": {id.OpsReader, id.WalletPayoutsRead, true}, "payout reviewer": {id.Operator, id.WalletPayouts, true}, "policy admin": {id.Operator, id.WalletPolicies, true}, "duty": {id.Operator, id.WalletStops, true},
		"admin without the role": {id.OpsReader, id.WalletPolicies, false}, "compliance": {id.Operator, id.WalletCompliance, false}, "customers": {id.OpsReader, id.WalletCustomers, false}, "configuration": {id.Operator, "CONFIG_READ", false},
	} {
		s := Operator{Entity: "issuer", Actor: "ops-1", Role: string(x.role), Revision: 1, Grants: []string{x.grant}}
		if s.ReadsPolicies() != x.reads {
			t.Error(name)
		}
	}
	nobody := Operator{Role: string(id.OpsReader), Grants: []string{id.WalletPayoutsRead}}
	if nobody.ReadsPolicies() {
		t.Error("nobody reads")
	}
}
