//go:build integration

package integration

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

func clientImport(party string) postgres.ClientOpening {
	return postgres.ClientOpening{Entity: "issuer", Party: party, Proof: "verified-" + party, Verifier: "review",
		Assets: []string{"BTC", "USD"}, Policy: credit("200000")}
}

func openingAuthority(x postgres.ClientOpening) ops.Operator {
	s := opsAdmin()
	kind := "CREDIT_LIMIT"
	if x.Policy.Mode == capacity.Deposit {
		kind = "DEPOSIT_LIMIT"
	}
	s.Grants = []string{"OPS_CONTEXT", "CONFIG_READ", "RULE_MANAGE", "ACCOUNT_MANAGE", "REGISTRY_READ", ops.ResourceID(s.Entity, kind, x.Party, "", "")}
	return s
}

func importClient(x postgres.ClientOpening, out *postgres.ClientAccounts) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		r, err := f.OpenClient(ctx, openingAuthority(x), x)
		if out != nil {
			*out = r
		}
		return postgres.Result{ID: 1, Replay: r.Replay}, err
	}
}

func TestClientOpeningTradeAndAllocation(t *testing.T) {
	d := registrySchema(t)
	extendSchema(t, d, "00029_ops_movements")
	_, down := extendSchema(t, d, "00030_policy_board")
	k, err := registry.NewProtector("local", []byte("0123456789abcdef0123456789abcdef"))
	requireOK(t, err)
	v := boardDirectory(t, d, k)
	x := clientImport("client")
	x.Assets = []string{"BTC", "USDT"}
	var accounts postgres.ClientAccounts
	apply(t.Context(), d.a, importClient(x, &accounts)).check(t, nil, false)
	if !strings.HasPrefix(accounts.Settlement, "A-") || !strings.HasPrefix(accounts.Unallocated, "A-") || accounts.Settlement == accounts.Unallocated {
		t.Fatal("expected two different registry accounts")
	}
	scope, _ := configureOrderClient(t, d, accounts.Settlement)
	board := enrollBoardRules(t, v, scope, down)
	// An approved client does not constitute a signed trading policy.
	orderQuote(t, d, scope, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, orders.ErrUnavailable)
	paymentBothSides(t, board, accounts.Unallocated)
	expect(t, d.b, `(SELECT count(*)=4 AND bool_and(balance=0 AND registry_active)
          FROM ledger_accounts WHERE category='CLIENT')
 AND (SELECT count(*)=2 AND bool_and(e.account_key=$1)
       FROM entries e JOIN journals h ON e.entity_id=h.entity_id AND e.journal_id=h.id
       JOIN ledger_accounts a ON a.entity_id=e.entity_id AND a.account_key=e.account_key AND a.currency=e.currency
       WHERE h.event_kind='CLIENT_TRADE' AND a.category='CLIENT')
 AND (SELECT count(*)=4 AND count(*) FILTER(WHERE e.account_key=$1)=2 AND count(*) FILTER(WHERE e.account_key=$2)=2
       FROM entries e JOIN journals h ON e.entity_id=h.entity_id AND e.journal_id=h.id WHERE h.event_kind='ALLOCATION')`, accounts.Settlement, accounts.Unallocated)
}

func TestClientOpeningReplayAndAuthority(t *testing.T) {
	d := regBench(t)
	x := clientImport("new-client")
	y := x
	y.Assets = []string{"USD", "BTC"}
	var first, replay postgres.ClientAccounts
	_, second := d.contend(t, importClient(x, &first), importClient(y, &replay), false)
	second.check(t, nil, true)
	if first.Replay || !replay.Replay || first.Settlement != replay.Settlement || first.Unallocated != replay.Unallocated {
		t.Fatal("concurrent retry changed posting keys")
	}
	expect(t, d.b, `(SELECT count(*)=1 FROM budget_versions WHERE institution_id=$1 AND revision=1)
 AND (SELECT count(*)=1 FROM capacity_usage WHERE institution_id=$1 AND ceiling=200000 AND used=0)
 AND (SELECT count(*)=4 AND count(DISTINCT account_key)=2 FROM ledger_accounts WHERE owner_key=$1 AND category='CLIENT')
 AND (SELECT count(*)=1 AND bool_and(resource_id=$1 AND actor='operator' AND reason='verified-by/review' AND length(new_value)=64) FROM registry_events WHERE proof=$2 AND action='OPEN_CLIENT')`, x.Party, x.Proof)
	// Prior success never relaxes current authorization.
	s := openingAuthority(x)
	s.Grants = slices.DeleteFunc(s.Grants, func(g string) bool { return g == "ACCOUNT_MANAGE" })
	opsWant(t, postgres.New(d.a).WithinFacts(t.Context(), func(f *postgres.Facts) error {
		_, err := f.OpenClient(t.Context(), s, x)
		return err
	}), "FORBIDDEN")
	for _, mutate := range []func(*postgres.ClientOpening){
		func(v *postgres.ClientOpening) { v.Party = "wrong-owner" },
		func(v *postgres.ClientOpening) { v.Assets = []string{"BTC"} },
		func(v *postgres.ClientOpening) { v.Policy = credit("100000") },
		func(v *postgres.ClientOpening) { v.Verifier = "other" },
		func(v *postgres.ClientOpening) { v.Proof = "another-proof" },
	} {
		bad := x
		mutate(&bad)
		opsWant(t, apply(t.Context(), d.a, importClient(bad, nil)).err, "VERSION_CONFLICT")
	}
	apply(t.Context(), d.a, limitsFor(x.Party, 1, credit("100000"))).check(t, nil, false)
	apply(t.Context(), d.a, importClient(x, &replay)).check(t, nil, true)
	expect(t, d.b, `(SELECT revision=2 AND policy->>'CreditLine'='100000' FROM budget_heads WHERE institution_id=$1 AND asset='')
 AND NOT EXISTS(SELECT FROM ledger_accounts WHERE owner_key='wrong-owner')
 AND (SELECT count(*)=1 FROM registry_events WHERE action='OPEN_CLIENT')`, x.Party)
}

func TestClientOpeningRollback(t *testing.T) {
	d := regBench(t)
	ctx := t.Context()
	x := clientImport("fresh")
	absent := func() {
		t.Helper()
		expect(t, d.b, `NOT EXISTS(SELECT FROM capacity_usage WHERE institution_id=$1)
 AND NOT EXISTS(SELECT FROM budget_versions WHERE institution_id=$1)
 AND NOT EXISTS(SELECT FROM budget_heads WHERE institution_id=$1)
 AND NOT EXISTS(SELECT FROM ledger_accounts WHERE owner_key=$1)
 AND NOT EXISTS(SELECT FROM registry_events WHERE action='OPEN_CLIENT')`, x.Party)
	}
	bad := x
	bad.Assets = []string{"BTC", "USDT"}
	apply(ctx, d.a, importClient(bad, nil)).check(t, postgres.ErrInvalid, false)
	absent()
	bad = x
	bad.Policy.UntilUS = 2
	apply(ctx, d.a, importClient(bad, nil)).check(t, postgres.ErrInvalid, false)
	absent()
	execute(t, d.a, `CREATE FUNCTION stop_opening() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'injected last write'; END $$;
 CREATE TRIGGER stop_opening BEFORE INSERT ON registry_events FOR EACH ROW EXECUTE FUNCTION stop_opening()`)
	code(t, apply(ctx, d.a, importClient(x, nil)).err, "P0001")
	absent()
	execute(t, d.a, "DROP TRIGGER stop_opening ON registry_events")
	x.Policy = depositPolicy()
	_, second := d.contend(t, importClient(x, nil), importClient(x, nil), true)
	second.check(t, nil, false)
	expect(t, d.b, `(SELECT count(*)=4 FROM ledger_accounts WHERE owner_key=$1)
 AND (SELECT ceiling=0 AND used=0 FROM capacity_usage WHERE institution_id=$1)
 AND (SELECT count(*)=1 FROM registry_events WHERE action='OPEN_CLIENT')`, x.Party)
}

func TestClientOpeningLegacy(t *testing.T) {
	d := regBench(t)
	ctx := t.Context()
	for _, party := range []string{"consistent", "mismatch", "disabled", "previous", "outside"} {
		x := clientImport(party)
		for _, c := range []string{"USD", "BTC"} {
			a := postgres.Account{Entity: x.Entity, Key: "old-" + party, Owner: party, Currency: c, Category: "CLIENT", Subaccount: "SETTLEMENT"}
			if party == "mismatch" && c == "BTC" {
				a.Key += "-other"
			}
			if party == "previous" {
				a.Subaccount = "trade"
			}
			apply(ctx, d.a, openAccount(a)).check(t, nil, false)
		}
		if party == "disabled" {
			execute(t, d.a, "UPDATE ledger_accounts SET registry_active=false,registry_revision=2 WHERE owner_key=$1 AND currency='USD'", party)
		}
		if party == "outside" {
			apply(ctx, d.a, openAccount(postgres.Account{Entity: x.Entity, Key: "split", Owner: party, Currency: "EUR", Category: "CLIENT", Subaccount: "SETTLEMENT"})).check(t, nil, false)
		}
		var got postgres.ClientAccounts
		r := apply(ctx, d.a, importClient(x, &got))
		if party == "consistent" {
			r.check(t, nil, false)
			if got.Settlement != "old-consistent" || !strings.HasPrefix(got.Unallocated, "A-") {
				t.Fatal("legacy posting key discarded")
			}
			continue
		}
		opsWant(t, r.err, "VERSION_CONFLICT")
		expect(t, d.b, `NOT EXISTS(SELECT FROM capacity_usage WHERE institution_id=$1)
 AND NOT EXISTS(SELECT FROM budget_heads WHERE institution_id=$1)
 AND NOT EXISTS(SELECT FROM ledger_accounts WHERE owner_key=$1 AND subaccount='UNALLOCATED')
 AND NOT EXISTS(SELECT FROM registry_events WHERE action='OPEN_CLIENT' AND resource_id=$1)`, party)
	}
}
