//go:build integration

package integration

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

func (d *setupSite) absent(t *testing.T) {
	t.Helper()
	expect(t, d.b, `NOT EXISTS(SELECT FROM instrument_versions WHERE entity_id='issuer' AND pair=$1)
 AND NOT EXISTS(SELECT FROM trading_policies WHERE entity_id='issuer' AND pair=$1)
 AND NOT EXISTS(SELECT FROM fiat_versions WHERE entity_id='issuer' AND currency=$2)
 AND NOT EXISTS(SELECT FROM ops_commands) AND NOT EXISTS(SELECT FROM ops_receipts)
 AND NOT EXISTS(SELECT FROM ops_policy_versions WHERE NOT imported)`, d.seed.Pair, d.seed.Currency)
}

// Another bank also holds EUR. A currency match cannot stand in for
// the specific approved account. The new bank key is never public.
func TestPairSetupApproval(t *testing.T) {
	d := setupInputs(t, "EUR", false)
	second := regBank()
	second.Edit, second.ID, second.AccountAlias = regEdit("other-bank"), "second", "alias-two"
	second.Bank.Number = "192837465002"
	second.Assets = []string{"EUR"}
	d.save(t, second)
	var key string
	requireOK(t, d.a.QueryRow(t.Context(), `SELECT account_key FROM registry_bindings WHERE external_id='second' AND role='BANK' AND currency='EUR'`).Scan(&key))
	raw, err := json.Marshal(d.approval)
	requireOK(t, err)
	for _, bad := range []struct {
		name   string
		change func(*board.Approval, *board.PairSetup)
	}{
		{"other-bank", func(_ *board.Approval, x *board.PairSetup) { x.BankKey = key }},
		{"other-currency", func(_ *board.Approval, x *board.PairSetup) { x.Currency = "USD" }},
		{"withdrawn", func(a *board.Approval, _ *board.PairSetup) { delete(a.Choices, d.resource) }},
		{"already-authorized", func(a *board.Approval, _ *board.PairSetup) { a.Choices[d.gate] = []string{"false", "true"} }},
		{"same-alias", func(a *board.Approval, x *board.PairSetup) { a.PairSetups = append(a.PairSetups, *x) }},
		{"missing-client", func(_ *board.Approval, x *board.PairSetup) { x.Policies = x.Policies[1:] }},
		{"repeated-subject", func(_ *board.Approval, x *board.PairSetup) { x.Policies[1].Subject = "client" }},
		{"mismatched-anchor", func(_ *board.Approval, x *board.PairSetup) { x.Product.Settlement.Rate = "1.0" }},
		{"wrong-fx", func(_ *board.Approval, x *board.PairSetup) { x.Product.FX = "USD/EUR" }},
		{"unverified-account", func(_ *board.Approval, x *board.PairSetup) { x.Policies[1].Policy.Routes[0].Inventory = "other" }},
		{"missing-leg", func(_ *board.Approval, x *board.PairSetup) {
			x.Policies[1].Policy.Routes = x.Policies[1].Policy.Routes[:1]
		}},
		{"missing-limit", func(a *board.Approval, _ *board.PairSetup) { a.Limits = a.Limits[:1] }},
		{"five-tiers", func(_ *board.Approval, x *board.PairSetup) {
			p := &x.Policies[1].Policy
			p.Tiers = append(p.Tiers, orders.Tier{Through: "0.3", ExtraBPS: "1"}, orders.Tier{Through: "0.4", ExtraBPS: "2"})
		}},
	} {
		t.Run(bad.name, func(t *testing.T) {
			var a board.Approval
			requireOK(t, json.Unmarshal(raw, &a))
			bad.change(&a, &a.PairSetups[0])
			if err := d.importPolicy(t, a); !errors.Is(err, postgres.ErrInvalid) {
				t.Fatal("invalid independent approval accepted", err)
			}
		})
	}
	expect(t, d.a, "NOT EXISTS(SELECT FROM ops_policy_versions)")
	requireOK(t, d.importPolicy(t, d.approval))
	run := d.session(t, d.a, setupProfile("installer", d.permissions...))
	r := d.review(t, run)
	c := reviewedChange(r, d.seed.ID)
	deny := func(cmd ops.Command, code string) {
		t.Helper()
		result, err := run(ops.Request{Command: cmd})
		opsWant(t, err, code)
		if result != nil {
			t.Fatal("rejected edit exposed a result")
		}
	}
	bad := c
	bad.DetailFingerprint = ""
	deny(bad, "VERSION_CONFLICT")
	bad = c
	bad.Value = "not-approved"
	deny(bad, "INVALID_CONFIG")
	bad = c
	bad.OldValue = "old"
	deny(bad, "VERSION_CONFLICT")
	legacy := ops.Change{OperationID: c.OperationID, ResourceID: c.ResourceID, ExpectedVersion: "1", Reason: c.Reason, Value: c.Value}
	// The legacy catalogue does not list this resource. Even a direct
	// dispatch to the legacy writer must reject it before any mutation.
	deny(legacy, "NOT_FOUND")
	opsWant(t, postgres.New(d.b).WithinFacts(t.Context(), func(f *postgres.Facts) error {
		_, err := f.ApplyLegacyPolicy(t.Context(), d.op, legacy)
		return err
	}), "FORBIDDEN")
	// Replace only the hidden bank, keeping the displayed terms and alias.
	d.approval.Expected, d.approval.Proof = 1, "replacement"
	d.seed.BankID, d.seed.BankKey = "second", key
	requireOK(t, d.importPolicy(t, d.approval))
	next := d.review(t, run)
	if r.Detail.Fingerprint == next.Detail.Fingerprint || next.Version != "2" || !reflect.DeepEqual(r.Detail.Options, next.Detail.Options) {
		t.Fatal("same-name substitution did not preserve a distinct review")
	}
	deny(c, "VERSION_CONFLICT")
	c.ExpectedVersion = next.Version
	deny(c, "VERSION_CONFLICT")
	d.absent(t)
	run.write(t, reviewedChange(next, d.seed.ID))
	d.installed(t, "installer", c.OperationID)
}

// Check every exact permission against the same reviewed authority. A
// disabled control is not proof that the server refused the submitted ID.
func TestPairSetupAuthority(t *testing.T) {
	d := setupInputs(t, "EUR", false)
	requireOK(t, d.importPolicy(t, d.approval))
	expected := slices.Clone(d.permissions)
	slices.Sort(expected)
	if !slices.Equal(postgres.PairSetupGrants("issuer", *d.seed, true), expected) {
		t.Fatal("incomplete or excessive grant bundle")
	}
	r := d.detail(t, d.resource)
	cmd := reviewedChange(r, d.seed.ID)
	all := d.op
	for _, missing := range append(expected, "RULE_MANAGE", "REGISTRY_READ", "CONFIG_READ", "OPS_CONTEXT") {
		d.op.Grants = slices.DeleteFunc(slices.Clone(all.Grants), func(g string) bool { return g == missing })
		_, err := d.call(t, cmd)
		opsWant(t, err, "FORBIDDEN")
	}
	d.op = all
	lead := d.session(t, d.a, setupProfile("installer", d.permissions...))
	cmd = reviewedChange(d.review(t, lead), d.seed.ID)
	fx := d.seed.Policies[1].Policy.Routes[1]
	key := ops.VenueResourceID("issuer", "client", "dealer", d.seed.Pair, fx.Venue, fx.Pair, fx.Account, fx.Inventory)
	for i, who := range []string{"ordinary", "importer", "wrong-ledger", "no-registry", "partial"} {
		p := setupProfile(who, d.permissions...)
		drop := func(grant string) {
			p.Grants = slices.DeleteFunc(p.Grants, func(g string) bool { return g == grant })
		}
		switch who {
		case "ordinary":
			p.TradingLead = false
		case "wrong-ledger":
			drop(key)
			p.Grants = append(p.Grants, ops.VenueResourceID("issuer", "client", "dealer", d.seed.Pair, fx.Venue, fx.Pair, fx.Account, "another"))
		case "no-registry":
			drop("REGISTRY_READ")
		case "partial":
			drop("OPS_ALL_PARTIES")
		}
		run := d.session(t, d.a, p)
		data, e := run(ops.Request{Query: ops.Query{Resource: "rules", Section: "pairs"}})
		if who == "partial" {
			opsWant(t, e, "FORBIDDEN")
		} else {
			requireOK(t, e)
			found := false
			for _, v := range data.(board.Page).Items.([]board.Rule) {
				if v.ResourceID == d.resource {
					found = true
					if v.Editable {
						t.Fatal("unauthorized setup offered", who)
					}
				}
			}
			if found != (who != "no-registry") {
				t.Fatal("candidate visibility did not match read grants", who)
			}
		}
		input := cmd
		input.OperationID = fmt.Sprintf("blocked-%d", i)
		out, err := run(ops.Request{Command: input})
		opsWant(t, err, "FORBIDDEN")
		if out != nil {
			t.Fatal("unauthorized setup returned a receipt", who)
		}
	}
	d.absent(t)
	won := lead.write(t, cmd).(ops.Receipt)
	// Isolate the stored grant witness from the separate identity-version
	// guard. The current board no longer has an editable setup candidate.
	s := all
	s.Actor = "installer"
	get := ops.Query{Resource: "operations", ID: cmd.OperationID}
	sameReceipt(t, won, opsGet(t, d.database, s, get, "").(ops.Receipt))
	s.Grants = slices.DeleteFunc(slices.Clone(s.Grants), func(g string) bool { return g == key })
	opsGet(t, d.database, s, get, "FORBIDDEN")
	s.Grants = all.Grants
	s.Revision++
	opsGet(t, d.database, s, get, "FORBIDDEN")
}

// Both kinds of historical facts are permanent, including a withdrawn
// product or a trading policy for a subject outside today's template.
func TestPairSetupPriorFacts(t *testing.T) {
	for _, name := range []string{"withdrawn", "orphan"} {
		t.Run(name, func(t *testing.T) {
			d := setupInputs(t, "USD", false)
			requireOK(t, d.importPolicy(t, d.approval))
			cmd := reviewedChange(d.detail(t, d.resource), d.seed.ID)
			if name == "withdrawn" {
				k, _ := anchorDefinition()
				apply(t.Context(), d.a, instrumentWrite(k, d.seed.Product, 0, "existing")).check(t, nil, false)
				apply(t.Context(), d.a, instrumentWrite(k, catalog.Product{}, 1, "existing")).check(t, nil, false)
			} else {
				s := d.scope
				s.Subject = "other"
				apply(t.Context(), d.a, tradingRule(s, d.seed.Pair, d.seed.Policies[0].Policy, 0)).check(t, nil, false)
			}
			if rows := d.query(t, ops.Query{Resource: "rules", Section: "pairs"}).Items.([]board.Rule); slices.ContainsFunc(rows, func(r board.Rule) bool { return r.ResourceID == d.resource }) {
				t.Fatal("historical object was offered as a new pair")
			}
			_, e := d.call(t, cmd)
			opsWant(t, e, "VERSION_CONFLICT")
			expect(t, d.a, `NOT EXISTS(SELECT FROM fiat_versions) AND NOT EXISTS(SELECT FROM ops_policy_versions WHERE NOT imported)
 AND NOT EXISTS(SELECT FROM trading_policies WHERE pair='BTC/USD' AND subject_id IN ('client','dealer'))`)
		})
	}
}

// The trusted operator has approved these account keys. Neither that fact
// nor an existing account in another currency proves a posting path.
func TestPairSetupDependenciesMissing(t *testing.T) {
	for _, name := range []string{"clearing", "client", "trading", "frozen", "single"} {
		t.Run(name, func(t *testing.T) {
			var clearing []string
			if name == "clearing" {
				clearing = []string{"USDT"}
			}
			d := setupInputs(t, "USD", false, clearing...)
			var fixes []operation
			var category, owner, sub, key string
			switch name {
			case "clearing":
				category, owner, sub, key = "CLIENT", "client", "UNALLOCATED", "suspense"
			case "client":
				category, owner, sub, key = "CLIENT", "client", "other", "second-client"
				d.seed.Policies[1].Policy.ClientAccount = key
			case "trading":
				category, owner, sub, key = "TRADING", "issuer", "second", "second-desk"
				d.seed.Policies[1].Policy.TradingAccount = key
			case "frozen":
				p := credit("200000")
				p.Frozen = true
				apply(t.Context(), d.a, limitsFor("client", 1, p)).check(t, nil, false)
				fixes = append(fixes, limitsFor("client", 2, credit("200000")))
			case "single":
				apply(t.Context(), d.a, limitsFor("", 1, dailyRule("1000"))).check(t, nil, false)
				fixes = append(fixes, limitsFor("", 2, dailyRule("500000")))
			}
			if key != "" {
				for _, ccy := range []string{"USD", "BTC"} {
					fixes = append(fixes, openAccount(postgres.Account{Entity: "issuer", Key: key, Owner: owner, Category: category, Subaccount: sub, Currency: ccy}))
				}
			}
			requireOK(t, d.importPolicy(t, d.approval))
			for _, fix := range fixes {
				r := d.detail(t, d.resource)
				if r.Editable {
					t.Fatal("incomplete dependency marked ready")
				}
				_, e := d.call(t, reviewedChange(r, d.seed.ID))
				opsWant(t, e, "VERSION_CONFLICT")
				d.absent(t)
				apply(t.Context(), d.a, fix).check(t, nil, false)
			}
			if !d.detail(t, d.resource).Editable {
				t.Fatal("valid repaired candidate remained blocked")
			}
		})
	}
}

// An independently approved setup must not become a prerequisite of a
// pre-existing risk edit. The setup still needs a fresh review after it.
func TestPairSetupOtherRules(t *testing.T) {
	d := setupInputs(t, "USD", false)
	requireOK(t, d.importPolicy(t, d.approval))
	first := d.detail(t, d.resource)
	d.edit(t, "SHORT_BAND", "0.1", true)
	_, err := d.call(t, reviewedChange(first, d.seed.ID))
	opsWant(t, err, "VERSION_CONFLICT")
	expect(t, d.b, `NOT EXISTS(SELECT FROM instrument_versions WHERE pair='BTC/USD')
        AND NOT EXISTS(SELECT FROM trading_policies WHERE pair='BTC/USD')
        AND NOT EXISTS(SELECT FROM fiat_versions WHERE currency='USD')
        AND (SELECT count(*)=2 FROM ops_policy_versions)`)
	current := d.detail(t, d.resource)
	if current.Version != "2" || !current.Editable {
		t.Fatal("risk edit lost pending setup or stale version")
	}
	_, err = d.call(t, reviewedChange(current, d.seed.ID))
	requireOK(t, err)
	d.edit(t, "SHORT_BAND", "0.2", true)
	expect(t, d.b, `(SELECT count(*)=4 FROM ops_policy_versions)
        AND (SELECT bool_and(NOT enabled) FROM fiat_versions WHERE currency='USD')
        AND (SELECT count(*)=1 FROM instrument_versions WHERE pair='BTC/USD')
        AND (SELECT count(*)=2 FROM trading_policies WHERE pair='BTC/USD')`)
}

// The import must cover the entire PAIR_SETUP resource. Each calendar is
// valid in isolation, but all choices must fit one review and one command.
func TestPairSetupDetailBudget(t *testing.T) {
	d := setupInputs(t, "USD", false)
	sessions := make([]catalog.Window, 128)
	start := orderClock(t, d.database).UnixMicro()
	for i := range sessions {
		sessions[i] = catalog.Window{Start: start, End: start + 60_000_000}
		start += 120_000_000
	}
	d.seed.Product.Hours = catalog.Calendar{Sessions: sessions}
	requireOK(t, d.importPolicy(t, d.approval))
	previous := d.detail(t, d.resource)
	if !previous.Editable || len(previous.Detail.Options) != 1 || len(previous.Detail.Options[0].Setup.Sessions) != 128 {
		t.Fatal("valid full calendar lost")
	}
	a := d.approval
	a.Expected, a.Proof = 1, "oversized"
	a.Choices = make(map[string][]string)
	for k, values := range d.approval.Choices {
		a.Choices[k] = slices.Clone(values)
	}
	for i := 1; i < 16; i++ {
		x := *d.seed
		x.ID = fmt.Sprintf("other-%d", i)
		a.PairSetups = append(a.PairSetups, x)
		a.Choices[d.resource] = append(a.Choices[d.resource], x.ID)
	}
	if err := d.importPolicy(t, a); !errors.Is(err, postgres.ErrInvalid) {
		t.Errorf("oversized setup approval accepted: %v", err)
	}
	if current := d.detail(t, d.resource); !reflect.DeepEqual(current, previous) {
		t.Fatal("rejected replacement displaced the original review")
	}
	d.absent(t)
	expect(t, d.b, "(SELECT count(*)=1 AND max(revision)=1 FROM ops_policy_versions)")
	_, err := d.call(t, reviewedChange(previous, d.seed.ID))
	requireOK(t, err)
	expect(t, d.b, "(SELECT count(*)=1 AND bool_and(revision=1) FROM instrument_versions WHERE pair='BTC/USD')")
}
