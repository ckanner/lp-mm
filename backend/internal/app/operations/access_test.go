package operations

import (
	"testing"

	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func TestRegistryGrants(t *testing.T) {
	for grant, cmd := range map[string]Command{"DICTIONARY_MANAGE": registry.DictionaryChange{}, "ACCOUNT_MANAGE": registry.AccountChange{}, "EXTERNAL_MANAGE": registry.ExternalChange{}, "RECIPIENT_MANAGE": registry.RecipientChange{}, "BANK_REVEAL": registry.Reveal{}} {
		a, e := (Request{Command: cmd}).Access()
		if e != nil || a.Action != id.Configure || a.Resource != grant {
			t.Fatal(grant, a, e)
		}
	}
}

type unknown struct{}

func (unknown) CommandID() string { return "op" }
func TestConsoleAdmission(t *testing.T) {
	grants := []string{"USER_ADMIN", "LEDGER_bank", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"}
	s := Scope(id.Session{Revision: 1, Profile: id.Profile{Role: id.Operator, Organization: "issuer", Principal: "admin", Grants: grants, Accounts: []id.Account{{ID: "client"}, {ID: "other", Internal: true}}}})
	grants[0] = "removed"
	if !s.EntityWide() || !s.Manages("client") || s.Manages("other") || s.Manages("missing") || len(s.Accounts) != 1 || s.Accounts[0] != "bank" || len(s.Parties) != 2 {
		t.Fatal(s)
	}
	field := ResourceID("issuer", "CREDIT_LIMIT", "client", "", "")
	for _, tc := range []struct {
		r    Request
		want id.Access
	}{
		{Request{Query: Query{Resource: "risk"}}, id.Access{Action: id.OpsView, Resource: "risk"}},
		{Request{Query: Query{Resource: "customer-users", ID: "client"}}, id.Access{Action: id.UserAdmin, Account: "client"}},
		{Request{Command: UserChange{Party: "client", Principal: "p"}}, id.Access{Action: id.UserAdmin, Account: "client", Resource: "p"}},
		{Request{Command: Change{ResourceID: field}}, id.Access{Action: id.Configure, Resource: field}},
		{Request{Command: board.Change{}}, id.Access{Action: id.Configure, Resource: "RULE_MANAGE"}},
		{Request{Command: board.Halt{}}, id.Access{Action: id.Halt, Resource: "HALT"}},
		{Request{Command: board.Resume{}}, id.Access{Action: id.RestoreSending, Resource: "HALT"}},
		{Request{Command: board.Restore{}}, id.Access{Action: id.Resume, Resource: "RESUME_RISK"}},
		{Request{Command: CashEvent{}}, id.Access{Action: id.Configure, Resource: "CASH_REGISTER"}},
		{Request{Command: Reversal{}}, id.Access{Action: id.Configure, Resource: "CASH_REVERSE"}},
		{Request{Command: Followup{}}, id.Access{Action: id.Configure, Resource: "RECON_FOLLOWUP"}},
		{Request{Command: Review{}}, id.Access{Action: id.Configure, Resource: "EXTERNAL_REVIEW"}},
		{Request{Command: HedgeResume{}}, id.Access{Action: id.RestoreSending, Resource: "HEDGE_RESUME"}},
		{Request{Command: Allocation{}}, id.Access{Action: id.Configure, Resource: "SETTLEMENT_ALLOCATE"}},
		{Request{Command: WalletDecision{}}, id.Access{Action: id.Configure, Resource: id.WalletCompliance}},
		{Request{Command: FieldView{}}, id.Access{Action: id.Configure, Resource: id.WalletCompliance}},
		{Request{Command: PaperView{}}, id.Access{Action: id.Configure, Resource: id.WalletCompliance}},
		{Request{Command: RecoveryDecision{}}, id.Access{Action: id.Configure, Resource: id.WalletCompliance}},
		{Request{Command: PolicyProposal{}}, id.Access{Action: id.Configure, Resource: id.WalletPolicies}},
		{Request{Command: PolicyDecision{}}, id.Access{Action: id.Configure, Resource: id.WalletPolicies}},
		{Request{Command: PolicyStop{}}, id.Access{Action: id.Configure, Resource: id.WalletStops}},
		{Request{Query: Query{Resource: "wallet-application", ID: "A1", Version: "2"}}, id.Access{Action: id.OpsView, Resource: "wallet-application:A1"}},
		{Request{Query: Query{Resource: "wallet-recovery", ID: "REC1"}}, id.Access{Action: id.OpsView, Resource: "wallet-recovery:REC1"}},
		{Request{Query: Query{Resource: "wallet-customers"}}, id.Access{Action: id.OpsView, Resource: "wallet-customers"}},
	} {
		a, e := tc.r.Access()
		if a != tc.want || e != nil {
			t.Fatal(a, tc.want, e)
		}
	}
	for _, x := range []Request{{Query: Query{ID: "shadow"}, Command: Reversal{}}, {Command: unknown{}}, {Command: Change{ResourceID: "USER_ADMIN"}}, {Command: Change{ResourceID: "CASH_REGISTER"}}} {
		if _, e := x.Access(); e != id.ErrInvalid {
			t.Fatal(x, e)
		}
	}
	u := UserChange{Party: "client", OperationID: "id", Reason: "edit"}
	if p, r := u.UserAction(); p != "client" || r != "edit" || u.CommandID() != "id" {
		t.Fatal(u)
	}
}

func TestFinanceActions(t *testing.T) {
	for grant, cmd := range map[string]Command{"BALANCE_EXPORT": BalanceExport{OperationID: "action"}, "RECON_BANK": reconboard.BankEntry{OperationID: "action"}, "RECON_VERIFY": reconboard.Verification{OperationID: "action"}} {
		a, e := (Request{Command: cmd}).Access()
		if e != nil || a.Action != id.Configure || a.Resource != grant || cmd.CommandID() != "action" {
			t.Fatal(a, e)
		}
	}
}
