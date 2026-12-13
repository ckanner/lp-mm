//go:build integration

package integration

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/checkup"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/jackc/pgx/v5"
)

// The fixture defines BG05's read projection and versioned depth caps. Other inputs
// are real account registrations, ledger dimensions and trading policy tables.
// Running the BG05 view against its authoritative writer is a separate check.
func checkBench(t *testing.T) *registryBench {
	t.Helper()
	d := regBench(t)
	d.op.Grants = append(d.op.Grants, "CONFIG_READ", "CHECKS_READ", "OPS_CONTEXT")
	execute(t, d.a, `CREATE TABLE ops_check_settings(entity_id text PRIMARY KEY,revision text NOT NULL,payload jsonb NOT NULL);
 DELETE FROM capacity_usage WHERE entity_id='issuer' AND institution_id='other';
 INSERT INTO budget_heads(entity_id,institution_id,asset,revision,actor,policy)
 VALUES ('issuer','client','',1,'local','{"Mode":"CREDIT","CreditLine":"100","Currency":"USD"}'::jsonb);
 INSERT INTO fiat_versions(entity_id,currency,revision,enabled,actor) VALUES('issuer','USD',1,true,'local');
 INSERT INTO instrument_versions(entity_id,institution_id,pair,revision,actor,definition)
 VALUES('issuer','client','BTC/USD',1,'local','{"Enabled":true,"Spot":"BTC/USDT","Settlement":{"Asset":"USDT","Rate":"1","Lower":"0.99","Upper":"1.01","PermitAnchor":true}}'::jsonb);`)
	d.save(t, regBank())
	d.save(t, regTarget())
	d.save(t, registry.DictionaryChange{Edit: regEdit("usdt"), Code: "USDT", Kind: "CURRENCY", Name: "USDT"})
	spot := regSpot()
	spot.Assets = []string{"BTC", "USDT"}
	d.save(t, spot)
	accounts, e := spot.Accounts("issuer")
	requireOK(t, e)
	execute(t, d.a, `INSERT INTO trading_policies(entity_id,institution_id,subject_id,pair,revision,actor,definition)
 VALUES ('issuer','client','subject','BTC/USD',1,'local',jsonb_build_object('GlobalBPS','0','Routes',
 jsonb_build_array(jsonb_build_object('Venue','spot','Pair','BTC/USDT','Account','alias','Inventory',$1::text))))`, accounts[0].LedgerKey)
	now := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	profile := checkup.Profile{
		Venues:     []checkup.Venue{{Venue: "spot", Enabled: true, FeeRate: "0"}},
		Routes:     []checkup.Source{{Venue: "spot", Instrument: "BTC/USDT", Enabled: true, Available: true, FeeRate: "0", SpecAt: now}},
		Limits:     []checkup.Limit{{Instrument: "BTC/USDT", Enabled: true, LongBand: "0", ShortBand: "0", LongLimit: "2", ShortLimit: "2"}},
		AnchorRate: "1", DepegLower: "0.99", DepegUpper: "1.01",
	}
	raw, e := json.Marshal(profile)
	requireOK(t, e)
	execute(t, d.a, "INSERT INTO ops_check_settings VALUES ('issuer','1',$1::jsonb),('neighbor','2','{}'::jsonb)", raw)
	// The isolated BG06 schema predates the board writer. Seed the same
	// revision and selected schedule that the live depth query consumes.
	execute(t, d.a, `CREATE TABLE ops_policy_versions(entity_id text, revision bigint, profile jsonb,PRIMARY KEY(entity_id,revision))`)
	key := market.Source{Venue: "spot", Pair: "BTC/USDT"}
	feed := feedPolicy()
	feed.TTL = time.Minute
	src := board.Source{Venue: key.Venue, Instrument: key.Pair, ExternalID: spot.ID, Account: spot.AccountAlias, Inventory: accounts[0].LedgerKey,
		SpecUS: orderClock(t, d.database).UnixMicro(), Revision: 1, Enabled: "true", FeeRate: "0", FeeBasis: "QUOTE", TTLMS: "60000",
		Schedule: "normal", Schedules: map[string]market.Policy{"normal": feed}}
	approval, e := json.Marshal(board.Runtime{BankCurrencies: []string{"USD"}, Approval: board.Approval{
		AnchorRate: "1", DepegLower: "0.99", DepegUpper: "1.01",
		UntilUS: src.SpecUS + time.Hour.Microseconds(), Sources: []board.Source{src}}})
	requireOK(t, e)
	execute(t, d.a, "INSERT INTO ops_policy_versions SELECT 'issuer',n,$1::jsonb FROM generate_series(1,3) n", approval)
	apply(t.Context(), d.a, configureMarket(key, feed, 0)).check(t, nil, false)
	session, e := postgres.New(d.a).OpenFeed(t.Context(), key)
	requireOK(t, e)
	publishOrderBook(t, d.database, key, session, 1, "69990", [2]string{"70000", "1"})
	// Registering the account does not fund it. Both the statement and
	// the journal must show usable stock before this read-only cut.
	capital := postgres.Account{Entity: d.op.Entity, Key: "capital", Category: "EQUITY", Owner: d.op.Entity, Subaccount: "main", Currency: "USDT"}
	apply(t.Context(), d.a, openAccount(capital)).check(t, nil, false)
	apply(t.Context(), d.a, post(postgres.Journal{Entity: d.op.Entity, Kind: "OPENING", Reference: "initial-USDT", Purpose: "fixture", Actor: "operator", Lines: []postgres.Entry{
		{Account: src.Inventory, Currency: "USDT", Side: "D", Amount: "100000"},
		{Account: capital.Key, Currency: "USDT", Side: "C", Amount: "100000"},
	}})).check(t, nil, false)
	stock := postgres.Stock{Entity: d.op.Entity, Venue: key.Venue, Account: src.Account, LedgerKey: src.Inventory,
		Asset: "USDT", Available: units(t, "100000"), Observed: orderClock(t, d.database)}
	stock.Expires = stock.Observed.Add(time.Minute)
	apply(t.Context(), d.a, stockChange(stock, 0)).check(t, nil, false)
	// Enforce read-only at the server. The application cannot silently insert a
	// workflow, run, refresh or audit as a side effect of checking.
	execute(t, d.a, "SET default_transaction_read_only=on")
	return d
}

func (d *registryBench) inspect(t *testing.T, q ops.Query) (checkup.Report, error) {
	t.Helper()
	var out checkup.Report
	err := postgres.New(d.a).WithinFacts(t.Context(), func(f *postgres.Facts) error {
		var e error
		out, e = f.ReadCheckup(t.Context(), d.op, q)
		return e
	})
	return out, err
}

func TestCheckupReadOnlySnapshot(t *testing.T) {
	d := checkBench(t)
	const unchanged = "NOT EXISTS(SELECT FROM ops_commands) AND NOT EXISTS(SELECT FROM registry_movements)" +
		" AND (SELECT count(*)=1 AND bool_and(entity_id='issuer' AND event_kind='OPENING' AND reference='initial-USDT') FROM journals)" +
		" AND (SELECT count(*)=2 AND bool_and(currency='USDT' AND amount=100000) FROM entries)"
	expect(t, d.b, unchanged)
	q := ops.Query{Resource: "checkup"}
	first, e := d.inspect(t, q)
	requireOK(t, e)
	if !first.Complete || len(first.Items) != 0 || len(first.Guides) != 5 {
		t.Fatal(first)
	}
	tx, e := d.b.BeginTx(t.Context(), pgx.TxOptions{})
	requireOK(t, e)
	defer func() { _ = tx.Rollback(t.Context()) }()
	// Expose one canonical fault from each severity class, through real SQL.
	_, e = tx.Exec(t.Context(), `UPDATE ops_check_settings SET revision='2',
 payload='{"venues":[{"venue":"spot","enabled":true}],"routes":[{"venue":"spot","instrument":"BTC/USDT",
 "enabled":true,"available":false,"specAt":"2020-01-01T00:00:00Z"}],"limits":[]}'::jsonb WHERE entity_id='issuer';
 INSERT INTO trading_policies(entity_id,institution_id,subject_id,pair,revision,actor,definition)
  SELECT entity_id,institution_id,subject_id,pair,2,actor,definition-'GlobalBPS' FROM trading_policies;
 INSERT INTO fiat_versions(entity_id,currency,revision,enabled,actor) VALUES ('issuer','JPY',1,true,'local');
 INSERT INTO registry_externals(entity_id,id,kind,provider,account_alias,display_name,
   bank_holder,bank_name,region,bank_last4,bank_index,key_id,protected_number)
  SELECT entity_id,'orphan',kind,provider,'orphan','Historical unbound account',
   bank_holder,bank_name,region,bank_last4,repeat('a',64),key_id,protected_number FROM registry_externals WHERE kind='BANK';
 UPDATE registry_recipients SET active=false,revision=2,disabled_at=clock_timestamp() WHERE id='payee';
 UPDATE budget_heads SET revision=2,policy=policy-'CreditLine' WHERE institution_id='client';`)
	requireOK(t, e)
	during, e := d.inspect(t, q)
	requireOK(t, e)
	if !during.Complete || during.Revision != first.Revision {
		t.Fatal("mixed committed and pending settings")
	}
	requireOK(t, tx.Commit(t.Context()))
	report, e := d.inspect(t, q)
	requireOK(t, e)
	if report.Red != 7 || report.Yellow != 5 || report.Complete || report.Revision == first.Revision || report.SettingsRevision != "2" {
		t.Fatal(report)
	}
	codes := []string{}
	for _, v := range report.Items {
		if v.AsOf != report.AsOf || v.Revision != report.Revision || v.Section == "" {
			t.Fatal("missing reference")
		}
		codes = append(codes, v.Code)
	}
	slices.Sort(codes)
	if strings.Join(codes, ",") != "ACCOUNT_BINDING,ANCHOR_RATE,CUSTOMER_LIMIT,DEPEG_THRESHOLD,FIAT_BANK,MISSING_SPREAD,NO_RECIPIENT,NO_ROUTE,POSITION_BAND,POSITION_LIMIT,STALE_SPEC,VENUE_FEE" {
		t.Fatal(codes)
	}
	raw, _ := json.Marshal(report)
	if strings.Contains(string(raw), regTarget().Bank.Number) || strings.Contains(string(raw), regBank().Bank.Number) {
		t.Fatal("account details in report")
	}
	p := ops.Query{Resource: "checkup", Section: "RED", Limit: 2}
	page, e := d.inspect(t, p)
	requireOK(t, e)
	if page.Red != 7 || len(page.Items) != 2 || page.NextCursor == "" {
		t.Fatal(page)
	}
	p.Cursor = page.NextCursor
	execute(t, d.b, "UPDATE ops_check_settings SET revision='3' WHERE entity_id='issuer'")
	_, e = d.inspect(t, p)
	var conflict *ops.Failure
	if !errors.As(e, &conflict) || conflict.Code != "VERSION_CONFLICT" {
		t.Fatal("old snapshot accepted", e)
	}
	execute(t, d.b, "DELETE FROM ops_check_settings WHERE entity_id='issuer'")
	missing, e := d.inspect(t, q)
	requireOK(t, e)
	if missing.Complete || missing.SettingsRevision != "" || missing.Red == 0 {
		t.Fatal("empty settings accepted")
	}
	expect(t, d.b, unchanged)
}
