package identity_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func profile(role id.Role) id.Profile {
	p := id.Profile{Organization: "issuer", Principal: "alice", Role: role, Accounts: []id.Account{{ID: "client", Name: "客户"}}}
	if role == id.Customer || role == id.CustomerReader {
		p.Account = "client"
	} else {
		p.Accounts = append(p.Accounts, id.Account{ID: "internal", Name: "自营", Internal: true})
	}
	if role == id.Operator {
		p.TradingLead = true
		p.Grants = []string{"HALT", "RULE1", "USER_ADMIN", "RESUME_RISK", "RESUME_SENDING", "CASH_REGISTER", "CASH_REVERSE", "SETTLEMENT_ALLOCATE", "RECON_FOLLOWUP", "EXTERNAL_REVIEW"}
	}
	return p
}

func TestFiveRoles(t *testing.T) {
	all := []id.Action{id.Read, id.Export, id.Quote, id.Trade, id.Manual, id.Halt, id.Desk, id.OpsView, id.Configure, id.UserAdmin, id.Resume, id.RestoreSending,
		id.CashRegister, id.CashReverse, id.CashAllocate, id.Reconcile, id.Investigate, id.Current, id.Logout, id.Renew, "ADMIN"}
	cases := map[id.Role][]id.Action{
		id.Customer:       {id.Read, id.Export, id.Quote, id.Trade},
		id.CustomerReader: {id.Read, id.Export},
		id.Trader:         {id.Read, id.Export, id.Quote, id.Trade, id.Manual, id.Halt, id.Desk},
		id.OpsReader:      {id.OpsView},
		id.Operator:       {id.Halt, id.OpsView, id.Configure, id.UserAdmin, id.Resume, id.RestoreSending, id.CashRegister, id.CashReverse, id.CashAllocate, id.Reconcile, id.Investigate},
	}
	for role, actions := range cases {
		p := profile(role)
		actions = append(actions, id.Current, id.Logout, id.Renew)
		for _, site := range []id.Surface{id.Platform, id.Operations, id.Wallet, ""} {
			for _, target := range []string{"client", "internal", "outside"} {
				for _, action := range all {
					granted, err := p.Authorize(site, id.Access{Account: target, Action: action, Resource: "RULE1"})
					allowed := site == p.Surface() && slices.Contains(actions, action) && (target == "client" || target == "internal" && p.Account == "")
					if allowed && (err != nil || granted != target) || !allowed && (!errors.Is(err, id.ErrDenied) || granted != "") {
						t.Fatalf("%s %s %s %s = %s %v", role, site, target, action, granted, err)
					}
				}
			}
		}
	}
	p := profile(id.Customer)
	if account, err := p.Authorize(id.Platform, id.Access{Action: id.Read}); err != nil || account != "client" {
		t.Fatal(account, err)
	}
	o := profile(id.Operator)
	o.TradingLead = false
	for _, x := range []id.Access{{Action: id.Halt}, {Action: id.Configure, Resource: "MISSING"}, {Action: id.Resume}, {Action: id.RestoreSending}, {Action: id.CashRegister}} {
		if _, e := o.Authorize(id.Operations, x); e == nil {
			t.Fatal(x)
		}
	}
}

func TestProfileAndSecrets(t *testing.T) {
	for _, edit := range []func(*id.Profile){
		func(p *id.Profile) { p.Role = "owner" },
		func(p *id.Profile) { p.Principal = "path/name" },
		func(p *id.Profile) { p.Role = id.Trader; p.Accounts = nil; p.TradingLead = false; p.Grants = nil },
		func(p *id.Profile) { p.Accounts[0].Name = " " },
		func(p *id.Profile) { p.Accounts[1].ID = "client" },
		func(p *id.Profile) { p.Accounts[1].Name = "x\u202ey" },
		func(p *id.Profile) { p.Role = id.OpsReader },
		func(p *id.Profile) { p.Account = "client" },
		func(p *id.Profile) { p.Grants = append(p.Grants, p.Grants[0]) },
	} {
		p := profile(id.Operator)
		edit(&p)
		if p.Valid() {
			t.Fatal(p)
		}
	}
	p := profile(id.Customer)
	p.Accounts[0].Internal = true
	if p.Valid() {
		t.Fatal("internal client")
	}
	r := id.Request{Surface: id.Platform, Organization: "issuer", Address: "::1", RequestID: "req"}
	if !r.Valid() || id.ValidID(strings.Repeat("x", 65)) {
		t.Fatal("validation")
	}
	x := id.Rules{Failures: 4, LoginPerMinute: 5, UserPerSecond: 10, ClientPerSecond: 20, Idle: time.Minute, Absolute: time.Hour}
	if !x.Valid() {
		t.Fatal(x)
	}
	x.Idle = 2 * time.Hour
	if x.Valid() {
		t.Fatal("idle exceeds lifetime")
	}
	c := id.Credential{Salt: make([]byte, 16), Hash: make([]byte, 32), Box: make([]byte, 60)}
	data, err := json.Marshal(c)
	if err != nil || string(data) != "{}" || !c.Valid() || fmt.Sprintf("%v %#v", c, c) != "[credential] [credential]" {
		t.Fatal("credential disclosure")
	}
}
func TestReadGrants(t *testing.T) {
	p := profile(id.OpsReader)
	p.Accounts = nil
	p.Grants = []string{"CONFIG_READ", "RISK_READ", "CASH_READ", "RECON_READ", "EXTERNAL_READ", "SETTLEMENT_READ", "LEDGER_bank", "OPS_ALL_ACCOUNTS", "OPS_ALL_PARTIES"}
	if !p.Valid() {
		t.Fatal("read-only")
	}
	for _, g := range []string{"LEDGER_", "CASH_REGISTER", "USER_ADMIN", "RISK_WRITE", "SETTLEMENT_ALLOCATE"} {
		p.Grants = []string{g}
		if p.Valid() {
			t.Fatal(g)
		}
	}
	p.Grants = []string{"OPS_CONTEXT", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", "BALANCE_READ"}
	if !p.Valid() {
		t.Fatal("reader can inspect balances across all accounts")
	}
	p.Grants = append(p.Grants, "BALANCE_EXPORT")
	if p.Valid() {
		t.Fatal("balance export cannot be assigned to a read-only profile")
	}
	p.Role = id.Operator
	if !p.Valid() {
		t.Fatal("operator can be granted balance export")
	}
	p = profile(id.Trader)
	p.Grants = []string{"RISK_READ"}
	if !p.Valid() {
		t.Fatal("trader risk")
	}
	p.Grants = []string{"CONFIG_READ"}
	if p.Valid() {
		t.Fatal("cross-site grant")
	}
	p = profile(id.Customer)
	p.Grants = []string{"RISK_READ"}
	if p.Valid() {
		t.Fatal("risk data for customer")
	}
}

// Only an operator reviews applicants, under a number that no other spelling
// shares, and never together with the approval of payments.
func TestWalletGrants(t *testing.T) {
	for _, c := range []struct {
		role   id.Role
		who    string
		grants []string
		want   bool
	}{
		{id.OpsReader, "alice", []string{"WALLET_CUSTOMER_READ"}, true},
		{id.OpsReader, "alice", []string{"WALLET_COMPLIANCE"}, false},
		{id.OpsReader, "alice", []string{"WALLET_PAYOUT_APPROVER"}, false},
		{id.Operator, "alice", []string{"WALLET_COMPLIANCE", "WALLET_CUSTOMER_READ"}, true},
		{id.Operator, "Alice", []string{"WALLET_CUSTOMER_READ"}, true},
		{id.Operator, "Alice", []string{"WALLET_COMPLIANCE"}, false},
		{id.Operator, "Alice", []string{"WALLET_PAYOUT_APPROVER"}, true},
		{id.Operator, "alice", []string{"WALLET_COMPLIANCE", "WALLET_PAYOUT_APPROVER"}, false},
		{id.Operator, "alice", []string{"WALLET_PAYOUT_APPROVER", "HALT", "WALLET_COMPLIANCE"}, false},
		{id.Trader, "alice", []string{"WALLET_CUSTOMER_READ"}, false},
		{id.OpsReader, "Alice", []string{"WALLET_PAYOUT_READ"}, true},
		{id.OpsReader, "alice", []string{"WALLET_POLICY_ADMIN"}, false},
		{id.OpsReader, "alice", []string{"WALLET_STOP"}, false},
		{id.Operator, "alice", []string{"WALLET_POLICY_ADMIN", "WALLET_STOP", "WALLET_PAYOUT_READ"}, true},
		{id.Operator, "Alice", []string{"WALLET_POLICY_ADMIN"}, false},
		{id.Operator, "Alice", []string{"WALLET_STOP"}, false},
		{id.Operator, "alice", []string{"WALLET_POLICY_ADMIN", "WALLET_COMPLIANCE"}, true},
		{id.Operator, "alice", []string{"WALLET_POLICY_ADMIN", "WALLET_PAYOUT_APPROVER"}, false},
		{id.Operator, "alice", []string{"WALLET_STOP", "WALLET_PAYOUT_APPROVER"}, true},
	} {
		p := profile(c.role)
		p.Principal, p.Grants = c.who, c.grants
		if p.Valid() != c.want {
			t.Fatalf("%s %s with %v is not %v", c.role, c.who, c.grants, c.want)
		}
	}
	lead := profile(id.Operator)
	if _, err := lead.Authorize(id.Operations, id.Access{Action: id.Configure, Resource: "WALLET_COMPLIANCE"}); !errors.Is(err, id.ErrDenied) {
		t.Fatal("leading the desk is no right to review customers", err)
	}
}

func TestSwitchGrantsIndependent(t *testing.T) {
	for _, allowed := range []id.Action{id.Halt, id.Resume, id.RestoreSending} {
		p := profile(id.Operator)
		p.Grants = []string{string(allowed)}
		for _, a := range []id.Action{id.Halt, id.Resume, id.RestoreSending} {
			if _, e := p.Authorize(id.Operations, id.Access{Action: a}); (e == nil) != (allowed == a) {
				t.Fatalf("grant %v, attempted action %v, error %v", allowed, a, e)
			}
		}
	}
}
