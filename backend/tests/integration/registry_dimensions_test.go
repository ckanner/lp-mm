//go:build integration

package integration

import (
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
)

func TestRegistryLegacyManualClose(t *testing.T) {
	d := regBench(t)
	execute(t, d.a, `INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency)
 VALUES ('issuer','suspense','CLIENT','client','UNALLOCATED','USD'),
        ('issuer','suspense','CLIENT','client','UNALLOCATED','BTC'),
        ('issuer','another','CLIENT','client','SETTLEMENT','USD')`)
	x := registry.AccountChange{Edit: regClose("stop-manual"), Dimensions: registry.Dimensions{Role: "CLIENT", Owner: "client", Subaccount: "UNALLOCATED", Currency: "USD"}}
	r := d.save(t, x)
	if r.ResourceID != "suspense:USD" || r.AccountKey != "suspense" || r.Version != "2" || r.Party != "client" {
		t.Fatal(r)
	}
	expect(t, d.a, `(SELECT count(*)=1 FROM ledger_accounts WHERE NOT registry_active)
 AND EXISTS(SELECT FROM registry_events WHERE resource_id='suspense:USD' AND operation_id='stop-manual')
 AND EXISTS(SELECT FROM ledger_accounts WHERE account_key='suspense' AND currency='USD' AND NOT registry_active)`)
	x.Edit = regClose("again")
	d.reject(t, x)
}

func TestRegistryCurrencyScope(t *testing.T) {
	d := regBench(t)
	account := func(currency string, close bool) registry.AccountChange {
		c := registry.AccountChange{Edit: regEdit("new-" + currency), Dimensions: registry.Dimensions{Role: "TRADING", Owner: "issuer", Subaccount: "sales", Currency: currency}}
		if close {
			c.Edit = regClose("close-" + currency)
		}
		return c
	}
	key := d.save(t, account("BTC", false)).AccountKey
	d.save(t, account("USD", false))
	d.save(t, account("EUR", false))
	d.save(t, account("JPY", false))
	d.save(t, account("JPY", true))
	// An approval on BTC cannot block another currency or revive the inactive one.
	execute(t, d.a, "INSERT INTO registry_pending VALUES ('issuer','approval',$1,'BTC')", key)
	d.reject(t, account("BTC", true))
	_, e := d.a.Exec(t.Context(), "INSERT INTO registry_pending VALUES ('issuer','other',$1,'JPY')", key)
	code(t, e, "LP005")
	add := func(pair string, n int, route string) error {
		_, e := d.a.Exec(t.Context(), `INSERT INTO trading_policies(entity_id,institution_id,subject_id,pair,revision,definition,actor)
       VALUES('issuer','client','client',$1,$2,jsonb_build_object('TradingAccount',$3::text,'Routes',
        jsonb_build_array(jsonb_build_object('Venue','spot','Inventory',$3::text,'Pair',$4::text))),'controller')`, pair, n, key, route)
		return e
	}
	requireOK(t, add("BTC/USD", 1, "BTC/USD"))
	code(t, add("BTC/JPY", 1, "BTC/USD"), "LP005")
	code(t, add("BTC/USD", 2, "USD/JPY"), "LP005")
	d.save(t, account("EUR", true))
	d.reject(t, account("USD", true))
	expect(t, d.a, "(SELECT count(*)=2 FROM ledger_accounts WHERE account_key=$1 AND registry_active)", key)
}

func TestRegistryHedgeCurrency(t *testing.T) {
	d := regBench(t)
	ctx := t.Context()
	stockFixture(t, d.database, "100")
	execute(t, d.a, `INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency)
 VALUES('issuer','expense','FEE','issuer','main','USD')`)
	x := registry.AccountChange{Edit: regClose("close-fee"), Dimensions: registry.Dimensions{Role: "FEE", Owner: "issuer", Subaccount: "main", Currency: "USD"}}
	d.save(t, x)
	hedgePosition(t, d.database, btcRisk, 1, "0.18")
	r := hedgeRequest(t, d.database, btcRisk)
	var result postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(r, &result)).check(t, nil, false)
	if result.Decision.Sendable.String() != "-0.08" {
		t.Fatal(result)
	}
	x.Edit = regClose("in-use")
	x.Currency = "BTC"
	d.reject(t, x)
	expect(t, d.a, "(SELECT count(*)=1 FROM pending_hedges) AND (SELECT count(*)=1 FROM ledger_accounts WHERE account_key='expense' AND NOT registry_active)")
}
