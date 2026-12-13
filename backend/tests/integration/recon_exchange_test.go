//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Both the sealed cut and the operator's original report must show the
// actual ledger total. A missing comparison is never a successful match.
func exchangeCheck(t *testing.T, d *database, r recon.Report, pair, offset, want, observed, diff string) {
	t.Helper()
	var adjustment string
	requireOK(t, d.a.QueryRow(t.Context(), `SELECT coalesce(m->>'exchangeTrading','')
 FROM recon_cuts c CROSS JOIN LATERAL jsonb_array_elements(c.material->'Metrics') AS m
 WHERE c.id=$1 AND m->>'Check'='RECON-05' AND m->>'asset'=$2`, r.Cut.ID, pair).Scan(&adjustment))
	if adjustment != offset {
		t.Fatalf("%s %s conversion component %q, want %q", r.Reference, pair, adjustment, offset)
	}
	s := boardOperator()
	s.Entity = r.Cut.Entity
	n := 0
	for _, l := range boardGet(t, d, s, r, "").Items {
		if l.Code != recon.Trading || l.Asset != pair {
			continue
		}
		n++
		if l.Field != "TRADING" || l.Account != "" || l.Expected != want || l.Observed != observed ||
			(diff == "" && (l.State != board.Match || l.Severity != board.None || l.Difference != nil)) ||
			(diff != "" && (l.Severity != board.Red || l.Difference == nil || *l.Difference != diff)) {
			t.Fatalf("%s %s trading mismatch: %+v", r.Reference, pair, l)
		}
	}
	if n != 1 {
		t.Fatalf("%s %s trading comparisons: %d", r.Reference, pair, n)
	}
}

func TestReconExchangeTrading(t *testing.T) {
	d := payments(t)
	extendSchema(t, d.database, "00034_recon_exchange")
	ctx := t.Context()
	target, to := d.secondBank(t)
	execute(t, d.a, `INSERT INTO risk_books(entity_id) VALUES('issuer'),('peer') ON CONFLICT DO NOTHING;
 INSERT INTO positions(entity_id,instrument) VALUES('issuer','EUR/USD'),('issuer','USD/JPY'),('peer','EUR/USD')`)
	apply(ctx, d.a, openAccount(postgres.Account{Entity: "peer", Key: "exchange", Category: "TRADING", Owner: "peer", Subaccount: "main", Currency: "EUR"})).check(t, nil, false)
	cmd, v := d.transfer(t, target, to, "EXCHANGE", "fx-one")
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	// A second connection cannot see either leg until the entire payment,
	// including its fee, has committed. Compare that older cut afterwards.
	var prior recon.Cut
	_, err := paymentRun(ctx, d.b, d.op, d.confirmed(t, cmd), func(pgx.Tx) error {
		prior = capture(t, d.database, reconCapture("inflight"))
		return nil
	})
	requireOK(t, err)
	before := compare(t, d.database, recon.Request{Entity: prior.Entity, Reference: "before", Actor: "task", Owner: "finance", CutID: prior.ID}, nil)
	exchangeCheck(t, d.database, before, "EUR/USD", "", "0", "0", "")
	exchangeCheck(t, d.database, before, "USD/JPY", "", "0", "0", "")
	expect(t, d.a, `(SELECT balance=-18 FROM ledger_accounts WHERE entity_id='issuer' AND account_key='exchange' AND currency='EUR')
 AND (SELECT balance=1 FROM ledger_accounts WHERE account_key='expense' AND currency='USD')
 AND NOT EXISTS(SELECT FROM positions WHERE net<>0) AND (SELECT count(*) FROM entries)=6`)
	// All other checks, value representations and the metric order must
	// survive the migration byte for byte in the original JSONB cut.
	expect(t, d.a, `(WITH raw AS (SELECT recon_material('issuer','[]') AS cut),
	 frames AS (SELECT recon_spot_net_v33('issuer',cut) AS prev,recon_spot_net('issuer',cut) AS curr FROM raw)
	 SELECT (prev-'Metrics')=(curr-'Metrics') AND jsonb_array_length(prev->'Metrics')=jsonb_array_length(curr->'Metrics')
	   AND NOT EXISTS (SELECT FROM jsonb_array_elements(prev->'Metrics') WITH ORDINALITY AS t(m,n)
	      WHERE m->>'Check'<>'RECON-05' AND m IS DISTINCT FROM curr->'Metrics'->(n::int-1))
	 FROM frames)`)
	after := boardCapture(t, d.database, "after")
	exchangeCheck(t, d.database, after, "EUR/USD", "-18", "-18", "-18", "")
	exchangeCheck(t, d.database, after, "USD/JPY", "20", "20", "20", "")
	for _, f := range after.Findings {
		if f.Check == recon.Trial || f.Check == recon.Movement || f.Check == recon.Rolling {
			t.Fatalf("conversion changed independent checks: %+v", f)
		}
	}
	spec := reconCapture("other")
	spec.Entity = "peer"
	other := capture(t, d.database, spec)
	peer := compare(t, d.database, recon.Request{Entity: spec.Entity, Reference: spec.Reference, Actor: "task", Owner: "finance", CutID: other.ID}, nil)
	exchangeCheck(t, d.database, peer, "EUR/USD", "", "0", "0", "")

	// A balanced journal named EXCHANGE without the two verified legs
	// cancels the ledger balance exactly. It must still raise a red line.
	rogue := postgres.Journal{Entity: "issuer", Kind: "EXCHANGE", Reference: "unlinked", Purpose: "fixture", Actor: "operator", Lines: []postgres.Entry{
		{Account: "exchange", Currency: "EUR", Side: "D", Amount: "18"},
		{Account: "equity", Currency: "EUR", Side: "C", Amount: "18"},
	}}
	id := apply(ctx, d.a, post(rogue)).check(t, nil, false)
	exchangeMismatch(t, d.database, "unlinked", "EUR/USD", "-18", "0", deskDifference{"exchange", "-18", "0", "18"})
	apply(ctx, d.a, reverse("issuer", "remove-unlinked", id)).check(t, nil, false)
	exchangeCheck(t, d.database, boardCapture(t, d.database, "balanced"), "EUR/USD", "-18", "-18", "-18", "")

	// A currency aggregate shared by two instruments cannot be apportioned.
	execute(t, d.a, "INSERT INTO positions(entity_id,instrument) VALUES('issuer','EUR/GBP')")
	shared := boardCapture(t, d.database, "shared")
	exchangeCheck(t, d.database, shared, "USD/JPY", "20", "20", "20", "")
	expect(t, d.a, `(SELECT count(*)=2 AND bool_and(m->>'compare'='UNMAPPED' AND m->>'value'='0' AND NOT (m ? 'exchangeTrading'))
 FROM recon_cuts c CROSS JOIN LATERAL jsonb_array_elements(c.material->'Metrics') AS m
 WHERE c.id=$1 AND m->>'Check'='RECON-05' AND m->>'asset' IN ('EUR/USD','EUR/GBP'))`, shared.Cut.ID)
}

func TestReconExchangeUpgrade(t *testing.T) {
	d := payments(t)
	ctx := t.Context()
	target, to := d.secondBank(t)
	execute(t, d.a, `INSERT INTO risk_books(entity_id) VALUES('issuer') ON CONFLICT DO NOTHING;
 INSERT INTO positions(entity_id,instrument) VALUES('issuer','EUR/USD'),('issuer','USD/JPY')`)
	cmd, v := d.transfer(t, target, to, "EXCHANGE", "fx-original")
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	res := d.submit(t, d.confirmed(t, cmd), "")
	check := func(id string, reports ...recon.Report) {
		t.Helper()
		for _, r := range reports {
			if !reflect.DeepEqual(r, boardCapture(t, d.database, r.Reference)) {
				t.Fatalf("%s changed sealed run %s", id, r.Reference)
			}
		}
	}
	old := boardCapture(t, d.database, "legacy")
	exchangeCheck(t, d.database, old, "EUR/USD", "", "0", "-18", "-18")
	up, down := extendSchema(t, d.database, "00034_recon_exchange")
	check("upgrade", old)
	modern := boardCapture(t, d.database, "modern")
	exchangeCheck(t, d.database, modern, "EUR/USD", "-18", "-18", "-18", "")
	requireOK(t, d.migrate(ctx, down))
	check("downgrade", old, modern)
	exchangeCheck(t, d.database, boardCapture(t, d.database, "rolled-back"), "EUR/USD", "", "0", "-18", "-18")
	requireOK(t, d.migrate(ctx, up))

	x := ops.Reversal{OperationID: "undo-fx", JournalID: res.Current.JournalID, ExpectedVersion: "1", Proof: "fix-fx", Reason: "registered in error"}
	apply(ctx, d.a, paymentApproval(x.JournalID, x.Proof)).check(t, nil, false)
	exchangeCheck(t, d.database, boardCapture(t, d.database, "authorized"), "EUR/USD", "-18", "-18", "-18", "")
	d.submit(t, x, "")
	reversed := boardCapture(t, d.database, "reversed")
	exchangeCheck(t, d.database, reversed, "EUR/USD", "", "0", "0", "")
	exchangeCheck(t, d.database, reversed, "USD/JPY", "", "0", "0", "")
	fixed, verified := d.transfer(t, target, to, "EXCHANGE", "fx-fixed")
	verified.Replaces = x.JournalID
	fixed.Legs[1].Amount = "17.42"
	for i := range fixed.Legs {
		fixed.Legs[i].Reference = cmd.Legs[i].Reference
		verified.Legs[i].Leg.Reference = cmd.Legs[i].Reference
		verified.Legs[i].Leg.Amount = fixed.Legs[i].Amount
		verified.Legs[i].OccurredAt = v.Legs[i].OccurredAt
	}
	apply(ctx, d.a, paymentTrust(verified)).check(t, nil, false)
	d.submit(t, d.confirmed(t, fixed), "")
	corrected := boardCapture(t, d.database, "corrected")
	exchangeCheck(t, d.database, corrected, "EUR/USD", "-17.42", "-17.42", "-17.42", "")
	exchangeCheck(t, d.database, corrected, "USD/JPY", "20", "20", "20", "")
	// Two live conversions contribute once each. An unrelated verified
	// bank receipt increases cash and equity only, with no TRADING offset.
	capital, evidence := d.inbound(t, "CAPITAL_IN", "own-cash", "60")
	apply(ctx, d.a, paymentTrust(evidence)).check(t, nil, false)
	d.submit(t, d.confirmed(t, capital), "")
	next, proof := d.transfer(t, target, to, "EXCHANGE", "fx-extra")
	apply(ctx, d.a, paymentTrust(proof)).check(t, nil, false)
	d.submit(t, d.confirmed(t, next), "")
	aggregate := boardCapture(t, d.database, "aggregate")
	exchangeCheck(t, d.database, aggregate, "EUR/USD", "-35.42", "-35.42", "-35.42", "")
	exchangeCheck(t, d.database, aggregate, "USD/JPY", "40", "40", "40", "")
	check("correction", old, modern, reversed, corrected)
}

// The same BTC desk carries gross client and venue fills plus a later
// treasury conversion. Net exposure includes the venue's base commission.
// The conversion fee is paid in a third asset.
func TestReconExchangeCommission(t *testing.T) {
	t.Run("shared", func(t *testing.T) { exchangeCommission(t, false) })
	t.Run("split", func(t *testing.T) { exchangeCommission(t, true) })
}

func exchangeCommission(t *testing.T, split bool) {
	ctx := t.Context()
	db := registrySchema(t)
	s, policy := configureOrders(t, db)
	if split {
		for _, currency := range []string{"BTC", "USDT"} {
			a := postgres.Account{Entity: "issuer", Key: "desk2", Category: "TRADING", Owner: "issuer", Subaccount: "desk2", Currency: currency}
			apply(ctx, db.a, openAccount(a)).check(t, nil, false)
		}
		// The client uses desk2, while the hedge and exchange use desk.
		policy.TradingAccount = "desk2"
		apply(ctx, db.a, tradingRule(s, btcRisk.Instrument, policy, 1)).check(t, nil, false)
	}
	bookBinanceCommission(t, db, s)
	if split {
		// The current policy must never reassign a historical fill.
		policy.TradingAccount = "desk"
		apply(ctx, db.a, tradingRule(s, btcRisk.Instrument, policy, 2)).check(t, nil, false)
	}
	for _, name := range []string{"00029_ops_movements", "00030_policy_board", "00031_ops_recon", "00032_ops_ledger", "00033_ops_payments", "00034_recon_exchange"} {
		extendSchema(t, db, name)
	}
	key, err := registry.NewProtector("demo", []byte("0123456789abcdef0123456789abcdef"))
	requireOK(t, err)
	d := &paymentBench{registryBench: boardDirectory(t, db, key)}
	d.op.Grants = append(d.op.Grants, "CASH_READ", "CASH_REGISTER", "BANK_REVEAL")
	d.save(t, registry.DictionaryChange{Edit: regEdit("add-eur"), Kind: "CURRENCY", Code: "EUR", Name: "Euro"})
	d.save(t, registry.DictionaryChange{Edit: regEdit("add-spot-venue"), Kind: "VENUE", Code: "spot", Name: "spot"})
	d.save(t, registry.DictionaryChange{Edit: regEdit("add-bitcoin"), Kind: "CHANNEL", Code: "BITCOIN", ChannelType: "CHAIN", Name: "Bitcoin"})
	d.save(t, regBank())
	accounts, err := regBank().Accounts("issuer")
	requireOK(t, err)
	d.bank = accounts[0].LedgerKey
	target, _ := d.secondBank(t)
	venue := regSpot()
	venue.Assets = []string{"BTC", "USDT"}
	d.save(t, venue)
	var to string
	requireOK(t, d.a.QueryRow(ctx, "SELECT account_key FROM registry_bindings WHERE entity_id='issuer' AND external_id='v' AND currency='BTC'").Scan(&to))
	c, v := d.transfer(t, target, to, "EXCHANGE", "spot-fx")
	in := &c.Legs[1]
	in.ExternalID, in.Channel, in.Network, in.Currency, in.Amount, in.Reference = "v", "BITCOIN", "BITCOIN", "BTC", "0.00028", strings.Repeat("a", 64)
	v.Legs[1].Leg = *in
	v.Legs[0].Counter, v.Legs[1].Counter = "desk", "desk"
	c.Fee = &mv.Fee{LedgerKey: to, ExternalID: "v", ExternalVersion: "1", Currency: "USDT", Amount: "0.02"}
	v.Fee = c.Fee
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	exchangeCheck(t, db, boardCapture(t, db, "hedged"), "BTC/USDT", "", "0", "0", "")
	d.submit(t, d.confirmed(t, c), "")
	report := boardCapture(t, db, "combined")
	exchangeCheck(t, db, report, "BTC/USDT", "-0.00028", "-0.00028", "-0.00028", "")
	for _, f := range report.Findings {
		if f.Check == recon.Movement || f.Check == recon.Rolling || f.Check == recon.Trial {
			t.Fatalf("conversion changed trade reconciliation: %+v", f)
		}
	}
	expect(t, d.a, `(SELECT net=-0.00005 FROM positions) AND (SELECT quantity=0.05 FROM venue_fills)
 AND (SELECT balance=0.00005 FROM ledger_accounts WHERE account_key='expense' AND currency='BTC')
 AND (SELECT balance=0.02 FROM ledger_accounts WHERE account_key='expense' AND currency='USDT')`)
	if split {
		expect(t, db.a, `(SELECT balance=-0.05028 FROM ledger_accounts WHERE account_key='desk' AND currency='BTC')
 AND (SELECT balance=0.05 FROM ledger_accounts WHERE account_key='desk2' AND currency='BTC')`)
		// Moving the client gross amount to the current desk exactly masks
		// both trade balances under the current (wrong historical) policy.
		exchangeShift(t, db, "BTC", "desk", "desk2", "0.05")
		exchangeMismatch(t, db, "split-shift", "BTC/USDT", "-0.00028", "-0.00028", deskDifference{"desk", "-0.05028", "-0.00028", "0.05"}, deskDifference{"desk2", "0.05", "0", "-0.05"})
	}
	// USDT is the quote of the client and hedge fills, and the base of
	// an independent position. Include both real cash amounts and no fees.
	execute(t, d.a, `INSERT INTO positions(entity_id,instrument) VALUES('issuer','USDT/USD')`)
	d.save(t, registry.DictionaryChange{Edit: regEdit("add-eth-chain"), Kind: "CHANNEL", Code: "ETHEREUM", ChannelType: "CHAIN", Name: "Ethereum"})
	requireOK(t, d.a.QueryRow(ctx, "SELECT account_key FROM registry_bindings WHERE entity_id='issuer' AND external_id='v' AND currency='USDT'").Scan(&to))
	c, v = d.transfer(t, target, to, "EXCHANGE", "quote-fx")
	in = &c.Legs[1]
	in.ExternalID, in.Channel, in.Network, in.Currency, in.Amount, in.Reference = "v", "ETHEREUM", "ETHEREUM", "USDT", "19.98", strings.Repeat("4", 64)
	v.Legs[1].Leg = *in
	v.Legs[0].Counter, v.Legs[1].Counter = "desk", "desk"
	c.Fee = &mv.Fee{LedgerKey: to, ExternalID: "v", ExternalVersion: "1", Currency: "USDT", Amount: "0.03"}
	v.Fee = c.Fee
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	d.submit(t, d.confirmed(t, c), "")
	quoted := boardCapture(t, db, "quote-principal")
	exchangeCheck(t, db, quoted, "USDT/USD", "-19.98", "-23.48", "-23.48", "")
	expect(t, d.a, `(SELECT receivable=3503.5 AND receive_currency='USDT' FROM obligations)
	   AND (SELECT quantity*price=3500 FROM venue_fills)
	   AND (SELECT balance=0.05 FROM ledger_accounts WHERE account_key='expense' AND currency='USDT')
	   AND (SELECT m->>'otherPrincipal'='-3.5' AND m->>'clientRisk'='0' FROM recon_cuts c
	        CROSS JOIN LATERAL jsonb_array_elements(c.material->'Metrics') m WHERE c.id=$1
	        AND m->>'Check'='RECON-05' AND m->>'asset'='USDT/USD')`, quoted.Cut.ID)
	if split {
		exchangeShift(t, db, "USDT", "desk2", "desk", "3500")
		exchangeMismatch(t, db, "quote-swapped", "USDT/USD", "-23.48", "-23.48",
			deskDifference{"desk", "3480.02", "-19.98", "-3500"}, deskDifference{"desk2", "-3503.5", "-3.5", "3500"})
	}
}

func exchangeShift(t *testing.T, db *database, currency, debit, credit, amount string) int64 {
	t.Helper()
	j := postgres.Journal{Entity: "issuer", Kind: "EXCHANGE", Reference: "unlinked-" + amount, Purpose: "fixture", Actor: "operator", Lines: []postgres.Entry{
		{Account: debit, Currency: currency, Side: "D", Amount: amount},
		{Account: credit, Currency: currency, Side: "C", Amount: amount},
	}}
	return apply(t.Context(), db.a, post(j)).check(t, nil, false)
}

type deskDifference struct{ account, expected, observed, delta string }

// Each wrong desk must have its own finding, even when their total matches.
// Currency totals are context, not a third alarm to acknowledge.
func exchangeMismatch(t *testing.T, db *database, ref, pair, total, actual string, issues ...deskDifference) recon.Report {
	t.Helper()
	r := boardCapture(t, db, ref)
	var found []deskDifference
	for _, f := range r.Findings {
		if f.Check == recon.Trading && f.Asset == pair {
			found = append(found, deskDifference{f.Account, f.Expected, f.Observed, f.Difference})
		}
	}
	if !reflect.DeepEqual(found, issues) {
		t.Fatalf("%s wrong account comparison: %+v, want %+v", ref, found, issues)
	}
	remaining := map[string]deskDifference{}
	for _, item := range issues {
		remaining[item.account] = item
	}
	for _, l := range boardGet(t, db, boardOperator(), r, "").Items {
		if l.Code == recon.Trial && l.State != board.Match {
			t.Fatalf("unbalanced fixture %s %+v", ref, l)
		}
		if l.Code != recon.Trading || l.Asset != pair {
			continue
		}
		d, ok := remaining[l.Account]
		if !ok || l.Reference != d.account || l.Field != "TRADING" || l.Expected != d.expected || l.Observed != d.observed ||
			l.State != board.Difference || l.Severity != board.Red || l.Difference == nil || *l.Difference != d.delta {
			t.Fatalf("%s wrong desk detail: %+v", ref, l)
		}
		delete(remaining, d.account)
	}
	if len(remaining) != 0 {
		t.Fatalf("%s wrong desk missing: %+v", ref, remaining)
	}
	expect(t, db.a, `(SELECT count(*)=$5 AND bool_and((m->>'tradingExpected'=$3 AND m->>'tradingObserved'=$4 AND m->>'account'=m->>'reference') IS TRUE)
 FROM recon_cuts c CROSS JOIN LATERAL jsonb_array_elements(c.material->'Metrics') AS m
 WHERE c.id=$1 AND m->>'Check'='RECON-05' AND m->>'asset'=$2)`, r.Cut.ID, pair, total, actual, len(issues))
	return r
}

// Posting a correction to one desk cannot explain another desk or change
// the amount frozen in a previous cut.
func verifyExchangeDesk(t *testing.T, d *database, r recon.Report) {
	t.Helper()
	ctx, s := t.Context(), boardOperator()
	p := boardGet(t, d, s, r, "")
	// Verify the same two public rows used by the browser, including
	// finding identity, signs and attribution. No real financial data.
	data, err := os.ReadFile("../../../web/test/fixtures/exchange-desks.json")
	requireOK(t, err)
	var example board.Page
	requireOK(t, json.Unmarshal(data, &example))
	deskLines := func(b board.Page) []board.Line {
		var lines []board.Line
		for _, l := range b.Items {
			if l.Code == recon.Trading {
				lines = append(lines, l)
			}
		}
		return lines
	}
	if !reflect.DeepEqual(deskLines(p), deskLines(example)) || !reflect.DeepEqual(p.Checks, example.Checks) || !reflect.DeepEqual(p.Layers, example.Layers) {
		t.Fatal("per-desk browser example does not match the sealed report")
	}
	var first, second board.Line
	for _, l := range p.Items {
		if l.Code != recon.Trading || l.Asset != "EUR/USD" {
			continue
		}
		switch l.Account {
		case "desk2":
			first = l
		case "exchange":
			second = l
		}
	}
	if first.ID == "" || second.ID == "" || first.ID == second.ID {
		t.Fatal("missing independent desk findings")
	}
	proof := board.Correction{Entity: p.Entity, Verifier: "independent", Proof: "first-verified", Batch: p.Batch, FindingID: first.ID, ExpectedVersion: first.Version, Account: first.Account, Asset: first.Asset, Reference: first.Reference, Field: first.Field, Observed: first.Observed, Corrected: first.Expected}
	trust := func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.TrustReconCorrection(ctx, proof)
	}
	proof.Account = second.Account
	apply(ctx, d.a, trust).check(t, postgres.ErrInvalid, false)
	proof.Account = first.Account
	apply(ctx, d.a, trust).check(t, nil, false)
	x := board.Verification{OperationID: "wrong-desk", Batch: p.Batch, FindingID: second.ID, ExpectedVersion: second.Version, Proof: proof.Proof, Reason: "approved correction"}
	opsWant(t, apply(ctx, d.a, boardWrite(t, s, x)).err, "EVIDENCE_MISMATCH")
	x.OperationID, x.FindingID = "first-desk", first.ID
	secondTry := x
	secondTry.OperationID = "another-verifier"
	_, blocked := d.contend(t, boardWrite(t, s, x), boardWrite(t, s, secondTry), false)
	opsWant(t, blocked.err, "EVIDENCE_MISMATCH")
	after := boardGet(t, d, s, r, "")
	var approved, untouched bool
	for _, l := range after.Items {
		if l.ID == first.ID {
			approved = l.Verification != nil && l.Verification.Proof == proof.Proof && l.State == board.Difference && l.Difference != nil && *l.Difference == *first.Difference
		}
		if l.ID == second.ID {
			untouched = reflect.DeepEqual(l, second)
		}
	}
	if !approved || !untouched {
		t.Fatal("verification crossed desks or modified frozen difference")
	}
	counts := func(p board.Page, open string) {
		t.Helper()
		for _, c := range p.Checks {
			if c.Code == recon.Trading && c.Differences == "2" && c.Unexplained == open {
				return
			}
		}
		t.Fatalf("expected two desk differences and %s unexplained", open)
	}
	counts(p, "2")
	counts(after, "1")
	proof.FindingID, proof.Account, proof.Reference = second.ID, second.Account, second.Reference
	proof.Observed, proof.Corrected, proof.ExpectedVersion = second.Observed, second.Expected, second.Version
	proof.Proof = "second-verified"
	apply(ctx, d.a, trust).check(t, nil, false)
	x.OperationID, x.FindingID, x.Proof, x.ExpectedVersion = "second-desk", second.ID, proof.Proof, second.Version
	apply(ctx, d.a, boardWrite(t, s, x)).check(t, nil, false)
	counts(boardGet(t, d, s, r, ""), "0")
	if !reflect.DeepEqual(r, boardCapture(t, d, r.Reference)) {
		t.Fatal("review rewrote frozen findings")
	}
}

func TestReconExchangeSubaccounts(t *testing.T) {
	d := payments(t)
	extendSchema(t, d.database, "00034_recon_exchange")
	ctx := t.Context()
	target, to := d.secondBank(t)
	execute(t, d.a, `INSERT INTO risk_books(entity_id) VALUES('issuer') ON CONFLICT DO NOTHING;
 INSERT INTO positions(entity_id,instrument) VALUES('issuer','EUR/USD')`)
	apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: "desk2", Category: "TRADING", Owner: "issuer", Subaccount: "desk2", Currency: "EUR"})).check(t, nil, false)
	pay := func(kind, id, counter string) string {
		t.Helper()
		cmd, v := d.transfer(t, target, to, kind, id)
		v.Legs[1].Counter = counter
		apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
		return d.submit(t, d.confirmed(t, cmd), "").Current.JournalID
	}
	check := func(ref, total string) {
		t.Helper()
		exchangeCheck(t, d.database, boardCapture(t, d.database, ref), "EUR/USD", total, total, total, "")
	}
	pay("EXCHANGE", "one", "exchange")
	check("unused-desk", "-18")
	pay("TRANSFER", "banks", "")
	check("bank-transfer", "-18")
	shift := exchangeShift(t, d.database, "EUR", "exchange", "desk2", "18")
	r := exchangeMismatch(t, d.database, "one-shift", "EUR/USD", "-18", "-18", deskDifference{"desk2", "0", "-18", "-18"}, deskDifference{"exchange", "-18", "0", "18"})
	apply(ctx, d.a, reverse("issuer", "undo-rogue", shift)).check(t, nil, false)
	check("restored", "-18")
	if !reflect.DeepEqual(r, boardCapture(t, d.database, "one-shift")) {
		t.Fatal("changed sealed account mismatch")
	}
	second := pay("EXCHANGE", "two", "desk2")
	check("two-desks", "-36")
	shift = exchangeShift(t, d.database, "EUR", "exchange", "desk2", "10")
	r = exchangeMismatch(t, d.database, "two-shift", "EUR/USD", "-36", "-36", deskDifference{"desk2", "-18", "-28", "-10"}, deskDifference{"exchange", "-18", "-8", "10"})
	apply(ctx, d.a, reverse("issuer", "undo-second", shift)).check(t, nil, false)
	check("two-restored", "-36")
	verifyExchangeDesk(t, d.database, r)
	check("after-independent-review", "-36")
	x := ops.Reversal{OperationID: "undo-two", JournalID: second, ExpectedVersion: "1", Proof: "fix-two", Reason: "verified"}
	apply(ctx, d.a, paymentApproval(x.JournalID, x.Proof)).check(t, nil, false)
	d.submit(t, x, "")
	check("one-remaining", "-18")

	// A total shortfall and a misplaced balance coexist. Each account
	// counts once, with no extra issue for the currency-wide difference.
	drift := exchangeShift(t, d.database, "EUR", "equity", "desk2", "3")
	wrong := exchangeShift(t, d.database, "EUR", "exchange", "desk2", "2")
	exchangeMismatch(t, d.database, "desk-and-total", "EUR/USD", "-18", "-21",
		deskDifference{"desk2", "0", "-5", "-5"}, deskDifference{"exchange", "-18", "-16", "2"})
	apply(ctx, d.a, reverse("issuer", "undo-shortfall", drift)).check(t, nil, false)
	apply(ctx, d.a, reverse("issuer", "undo-wrong", wrong)).check(t, nil, false)
	check("renewed", "-18")

	// A risk leg with no immutable venue binding cannot be assigned by
	// inspecting which TRADING journal happened to carry the same quantity.
	hedgePosition(t, d.database, risk.Key{Entity: "issuer", Instrument: "EUR/USD"}, 3, "1")
	exchangeCheck(t, d.database, boardCapture(t, d.database, "unproven-total"), "EUR/USD", "-18", "-19", "-18", "1")
	exchangeShift(t, d.database, "EUR", "equity", "exchange", "1")
	unknown := boardCapture(t, d.database, "unproven-source")
	expect(t, d.a, `(SELECT m->>'compare'='UNMAPPED' AND m->>'value'='-19' AND m->>'tradingObserved'='-19'
 FROM recon_cuts c CROSS JOIN LATERAL jsonb_array_elements(c.material->'Metrics') AS m
 WHERE c.id=$1 AND m->>'Check'='RECON-05' AND m->>'asset'='EUR/USD')`, unknown.Cut.ID)
}

// Unlinked historical customer postings can be perfectly offset. Their
// G0 position records carry no independent order-to-desk mapping.
func TestReconExchangeLegacy(t *testing.T) {
	d := payments(t)
	extendSchema(t, d.database, "00034_recon_exchange")
	ctx := t.Context()
	target, to := d.secondBank(t)
	execute(t, d.a, `INSERT INTO risk_books(entity_id) VALUES('issuer') ON CONFLICT DO NOTHING;
 INSERT INTO positions(entity_id,instrument) VALUES('issuer','EUR/USD'),('issuer','USD/JPY');
 INSERT INTO capacity_usage(entity_id,institution_id,currency,ceiling) VALUES('issuer','legacy','USD',20)`)
	for _, a := range []postgres.Account{
		{Entity: "issuer", Key: "legacy", Category: "CLIENT", Owner: "legacy", Subaccount: "main", Currency: "EUR"},
		{Entity: "issuer", Key: "legacy", Category: "CLIENT", Owner: "legacy", Subaccount: "main", Currency: "USD"},
		{Entity: "issuer", Key: "desk2", Category: "TRADING", Owner: "issuer", Subaccount: "desk2", Currency: "EUR"},
		{Entity: "issuer", Key: "desk2", Category: "TRADING", Owner: "issuer", Subaccount: "desk2", Currency: "USD"},
	} {
		apply(ctx, d.a, openAccount(a)).check(t, nil, false)
	}
	for _, desk := range []string{"desk2", "exchange"} {
		trade := fixedTrade(t, desk)
		trade.Institution, trade.ClientAccount = "legacy", "legacy"
		trade.Pair, trade.TradingAccount = "EUR/USD", desk
		trade.Quantity, trade.Price, trade.CreditUsage = units(t, "1"), units(t, "1"), units(t, "1")
		if desk == "exchange" {
			trade.Side = venue.Sell
		}
		apply(ctx, d.a, submit(trade)).check(t, nil, false)
	}
	cmd, v := d.transfer(t, target, to, "EXCHANGE", "legacy-fx")
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	d.submit(t, d.confirmed(t, cmd), "")
	check := func(ref string) {
		t.Helper()
		report := boardCapture(t, d.database, ref)
		observed := map[string]string{}
		for _, l := range boardGet(t, d.database, boardOperator(), report, "").Items {
			if l.Code == recon.Trading && l.Account == "" && l.Observed == "UNMAPPED" && l.Difference == nil && l.State == board.Difference && l.Severity == board.Red {
				observed[l.Asset] = l.Expected
			}
		}
		if !reflect.DeepEqual(observed, map[string]string{"EUR/USD": "-18", "USD/JPY": "20"}) {
			t.Fatalf("unknown legacy desk was inferred from ledger balances at %s: %v", ref, observed)
		}
		expect(t, d.a, `(SELECT count(*)=2 FROM recon_cuts c CROSS JOIN LATERAL jsonb_array_elements(c.material->'Metrics') m
          WHERE c.id=$1 AND m->>'Check'='RECON-05' AND m->>'tradingObserved'=m->>'value')`, report.Cut.ID)
	}
	expect(t, d.a, `(SELECT balance=-1 FROM ledger_accounts WHERE account_key='desk2' AND currency='USD')
       AND (SELECT balance=21 FROM ledger_accounts WHERE account_key='exchange' AND currency='USD')`)
	check("legacy-net")
	// Matching the unproven attribution exactly cannot clear the warning.
	exchangeShift(t, d.database, "USD", "desk2", "exchange", "1")
	check("legacy-masked")
}

func TestReconExchangeZeroNet(t *testing.T) {
	for _, counter := range []string{"exchange", "desk2"} {
		t.Run(counter, func(t *testing.T) {
			ctx := t.Context()
			d := payments(t)
			extendSchema(t, d.database, "00034_recon_exchange")
			target, to := d.secondBank(t)
			execute(t, d.a, `INSERT INTO risk_books(entity_id) VALUES('issuer') ON CONFLICT DO NOTHING;
                INSERT INTO positions(entity_id,instrument) VALUES('issuer','EUR/USD'),('issuer','USD/JPY')`)
			apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: "desk2", Category: "TRADING", Owner: "issuer", Subaccount: "desk2", Currency: "EUR"})).check(t, nil, false)
			cmd, v := d.transfer(t, target, to, "EXCHANGE", "forward")
			apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
			d.submit(t, d.confirmed(t, cmd), "")
			eur := target
			eur.ID, eur.Edit, eur.Currency = "own-eur", regEdit("eur-recipient"), "EUR"
			d.save(t, eur)
			cmd, v = d.outbound(t, eur, "EXCHANGE", "back", "18")
			v.Legs[0].Counter = counter
			in := mv.Leg{LegID: "in", Proof: "arrival-back", ExternalID: "dest", ExternalVersion: "1", LedgerKey: to, Channel: "wire", Currency: "USD", Amount: "20", Source: "treasury", Reference: "arrival-statement-back"}
			cmd.Legs = append(cmd.Legs, in)
			v.Legs = append(v.Legs, mv.Evidence{Leg: in, Counter: "exchange", OccurredAt: d.paymentAt(t)})
			cmd.Fee = &mv.Fee{LedgerKey: d.bank, ExternalID: "b", ExternalVersion: "1", Currency: "EUR", Amount: "0.25"}
			v.Fee, v.Expense = cmd.Fee, "expense"
			apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
			d.submit(t, d.confirmed(t, cmd), "")
			report := boardCapture(t, d.database, "net-zero")
			exchangeCheck(t, d.database, report, "EUR/USD", "0", "0", "0", "")
			exchangeCheck(t, d.database, report, "USD/JPY", "0", "0", "0", "")
			expect(t, d.a, `(SELECT balance=0.25 FROM ledger_accounts WHERE account_key='expense' AND currency='EUR')
               AND (SELECT balance=1 FROM ledger_accounts WHERE account_key='expense' AND currency='USD')`)
			if counter == "desk2" {
				expect(t, d.a, `(SELECT balance=18 FROM ledger_accounts WHERE account_key='desk2' AND currency='EUR')
                  AND (SELECT balance=-18 FROM ledger_accounts WHERE account_key='exchange' AND currency='EUR')`)
				exchangeShift(t, d.database, "EUR", "exchange", "desk2", "18")
				exchangeMismatch(t, d.database, "zero-masked", "EUR/USD", "0", "0", deskDifference{"desk2", "18", "0", "-18"}, deskDifference{"exchange", "-18", "0", "18"})
			}
		})
	}
}
