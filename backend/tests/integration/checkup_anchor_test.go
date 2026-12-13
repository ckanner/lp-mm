//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/checkup"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

const anchoredPair = "BTC/USD"

func bankUSD(t *testing.T, d *boardBench) {
	t.Helper()
	bank := regBank()
	bank.Assets = []string{"USD"}
	d.save(t, bank)
}

func anchorDefinition() (catalog.Key, catalog.Product) {
	k := catalog.Key{Entity: "issuer", Institution: "client", Pair: anchoredPair}
	p := catalog.Product{Enabled: true, PrecisionSet: true, QuantityScale: 8, AmountScale: 2, PriceScale: 2, Spot: btcRisk.Instrument,
		Hours: catalog.Calendar{Always: true}, Settlement: catalog.Stable{Asset: "USDT", Approved: true, SettlementApproved: true, Source: "observed",
			HoldingLimit: "300000", PermitAnchor: true, Rate: "1", Lower: "0.99", Upper: "1.01"}}
	return k, p
}

// Use the same live spot source for the direct and anchored products.
// Their fiat and anchor prerequisites are intentionally different.
func anchorBench(t *testing.T, bank bool) *boardBench {
	t.Helper()
	d := prepareAnchor(t, bank)
	requireOK(t, d.importPolicy(t, d.approval))
	return d
}

func prepareAnchor(t *testing.T, bank bool) *boardBench {
	t.Helper()
	d := boardSetup(t)
	ctx := t.Context()
	if bank {
		bankUSD(t, d)
	}
	apply(ctx, d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.SetFiat(ctx, "issuer", "USD", true, 0, "local")
	}).check(t, nil, false)
	k, p := anchorDefinition()
	apply(ctx, d.a, instrumentWrite(k, p, 0, "operator")).check(t, nil, false)
	var raw []byte
	requireOK(t, d.a.QueryRow(ctx, "SELECT definition FROM trading_policies WHERE entity_id='issuer' AND institution_id='client' AND pair='BTC/USDT' ORDER BY revision DESC LIMIT 1").Scan(&raw))
	var policy orders.Policy
	requireOK(t, json.Unmarshal(raw, &policy))
	policy.Valuation.From = "USD"
	apply(ctx, d.a, tradingRule(d.scope, anchoredPair, policy, 0)).check(t, nil, false)
	d.approval.Marks = append(d.approval.Marks, board.Mark{Pair: anchoredPair, Ceiling: "80000"})
	for _, r := range []struct {
		kind, party, symbol string
		values              []string
	}{
		{"PAIR_ENABLED", "client", anchoredPair, []string{"false", "true"}},
		{"FIAT_ENABLED", "", "USD", []string{"false", "true"}},
		{"DEPEG_LOWER", "", "", []string{"0.99", "0.98"}},
		{"DEPEG_UPPER", "", "", []string{"1.01", "1.02"}},
	} {
		id := ops.ResourceID("issuer", r.kind, r.party, "", r.symbol)
		d.approval.Choices[id] = r.values
		d.op.Grants = append(d.op.Grants, id)
	}
	return d
}

func (d *boardBench) switchAnchor(t *testing.T, value string) {
	t.Helper()
	id := ops.ResourceID("issuer", "PAIR_ENABLED", "client", "", anchoredPair)
	r := d.query(t, ops.Query{Resource: "rules", ID: id}).Items.([]board.Rule)[0]
	if !r.Editable || !slices.Contains(r.Options, value) || r.ResourceID != id {
		t.Fatal("anchor pair switch not offered")
	}
	_, e := d.call(t, board.Change{OperationID: "anchor-" + r.Version, ResourceID: id, ExpectedVersion: r.Version, OldValue: r.Value, Value: value, Reason: "review the anchored product"})
	requireOK(t, e)
}

// A complete configuration need not promise a fill. For these controlled
// quotes all other prerequisites are held fixed, including both spending sides.
func (d *boardBench) anchorState(t *testing.T, code, currency string) {
	t.Helper()
	var want error
	if code != "" {
		want = orders.ErrUnavailable
	}
	for _, side := range []string{"BUY", "SELL"} {
		orderQuote(t, d.database, d.scope, orders.Request{Pair: anchoredPair, Side: side}, want)
		orderQuote(t, d.database, d.scope, orders.Request{Pair: btcRisk.Instrument, Side: side}, nil)
	}
	pairs := d.query(t, ops.Query{Resource: "active-pairs"}).Items.([]board.Pair)
	if len(pairs) != 2 {
		t.Fatal("missing direct or anchored product")
	}
	for _, p := range pairs {
		if !p.Enabled || p.Blocked != (p.Pair == anchoredPair && code != "") {
			t.Fatal("active-pair state inconsistent with quote", p.Pair, p.Blocked)
		}
	}
	report, e := d.inspect(t, ops.Query{Resource: "checkup"})
	requireOK(t, e)
	if code == "" {
		if !report.Complete || report.Red != 0 || len(report.Items) != 0 {
			t.Fatal("healthy anchor reported unavailable", report.Items)
		}
		return
	}
	if report.Complete || report.Red != 1 || len(report.Items) != 1 {
		t.Fatalf("CHK-03 %s required while BTC/USD quote refused, red=%d yellow=%d complete=%t", code, report.Red, report.Yellow, report.Complete)
	}
	row := report.Items[0]
	where := checkup.Location{Section: "pairs", Party: "client", Pair: anchoredPair, Currency: currency}
	if code == "FIAT_BANK" {
		where = checkup.Location{Section: "externals", Currency: currency}
	}
	if row.Severity != "RED" || row.Code != code || row.Location != where || row.AsOf != report.AsOf || row.Revision != report.Revision {
		t.Fatal("wrong target or timestamp", row)
	}
}

func TestCheckupAnchorBounds(t *testing.T) {
	for _, b := range []struct{ kind, value, restore string }{{"DEPEG_LOWER", "0.98", "0.99"}, {"DEPEG_UPPER", "1.02", "1.01"}} {
		t.Run(b.kind, func(t *testing.T) {
			d := anchorBench(t, true)
			d.anchorState(t, "", "")
			d.switchAnchor(t, "false")
			d.edit(t, b.kind, b.value, true)
			paused, e := d.inspect(t, ops.Query{Resource: "checkup"})
			requireOK(t, e)
			if !paused.Complete {
				t.Fatal("disabled product raised an anchor alarm")
			}
			d.switchAnchor(t, "true")
			d.anchorState(t, "ANCHOR_RATE", "")
			// Change the approved rule with the product enabled so the real
			// board writer updates the settlement terms in that transaction.
			d.edit(t, b.kind, b.restore, true)
			d.anchorState(t, "", "")
		})
	}
}

func TestCheckupAnchorFiat(t *testing.T) {
	d := anchorBench(t, true)
	d.anchorState(t, "", "")
	d.edit(t, "FIAT_ENABLED", "false", true)
	d.anchorState(t, "ANCHOR_RATE", "USD")
	d.edit(t, "FIAT_ENABLED", "true", true)
	d.anchorState(t, "", "")
}

func TestCheckupAnchorBank(t *testing.T) {
	d := anchorBench(t, false)
	d.anchorState(t, "FIAT_BANK", "USD")
	// Opening the bank after approval does not alter the approved list.
	bankUSD(t, d)
	d.anchorState(t, "FIAT_BANK", "USD")
	d.edit(t, "DEPEG_LOWER", "0.98", true)
	d.anchorState(t, "", "")
}

// A historical catalog writer accepts fixed-point text with trailing zeroes.
// guardQuote deliberately uses the approved strings rather than numeric equality.
func TestCheckupAnchorScale(t *testing.T) {
	d := anchorBench(t, true)
	k, p := anchorDefinition()
	p.Settlement.Rate = "1.0"
	apply(t.Context(), d.a, instrumentWrite(k, p, 1, "local")).check(t, nil, false)
	d.anchorState(t, "ANCHOR_RATE", "")
	p.Settlement.Rate = "1"
	apply(t.Context(), d.a, instrumentWrite(k, p, 2, "local")).check(t, nil, false)
	d.anchorState(t, "", "")
}

func TestCheckupAnchorCut(t *testing.T) {
	d := anchorBench(t, true)
	ctx := t.Context()
	q := ops.Query{Resource: "checkup", Section: "RED", Limit: 1}
	// An inspector cannot repair a stale approval while reading it.
	execute(t, d.a, "SET default_transaction_read_only=on")
	start, e := d.inspect(t, q)
	requireOK(t, e)
	k, product := anchorDefinition()
	product.Settlement.Lower = "0.98"
	var during checkup.Report
	e = postgres.New(d.b).WithinFacts(ctx, func(f *postgres.Facts) error {
		if _, err := f.SetFiat(ctx, "issuer", "USD", false, 1, "reviewer"); err != nil {
			return err
		}
		if _, err := f.PutInstrument(ctx, k, product, 1, "reviewer"); err != nil {
			return err
		}
		var err error
		during, err = d.inspect(t, q)
		return err
	})
	requireOK(t, e)
	if !start.Complete || !during.Complete || start.Revision != during.Revision {
		t.Fatal("saw uncommitted policy or fiat settings")
	}
	first, e := d.inspect(t, q)
	requireOK(t, e)
	if first.Complete || first.Red != 2 || first.NextCursor == "" || len(first.Items) != 1 || first.SettingsRevision != start.SettingsRevision || first.Revision == start.Revision {
		t.Fatal("two independent blockers must share one board version and cut")
	}
	q.Cursor = first.NextCursor
	second, e := d.inspect(t, q)
	requireOK(t, e)
	if second.Red != 2 || second.NextCursor != "" || len(second.Items) != 1 || second.Revision != first.Revision || second.Items[0].Currency == first.Items[0].Currency {
		t.Fatal("stale or duplicated anchor diagnosis")
	}
	// Same two blocked objects, new product source. A cursor is not a grant
	// to continue the previous inspection across the version change.
	product.Settlement.Upper = "1.02"
	apply(ctx, d.b, instrumentWrite(k, product, 2, "reviewer")).check(t, nil, false)
	_, e = d.inspect(t, q)
	opsWant(t, e, "VERSION_CONFLICT")
	expect(t, d.a, "NOT EXISTS(SELECT FROM ops_commands) AND NOT EXISTS(SELECT FROM order_quotes)")
}

// This fixture emulates historical projection rows, not a way to edit a
// signed policy. The selected version and entity must match even when the
// display projection and the profile differ or omit a previously optional key.
func TestCheckupAnchorProjection(t *testing.T) {
	d := checkBench(t)
	check := func(code, severity string, complete bool) {
		t.Helper()
		r, err := d.inspect(t, ops.Query{Resource: "checkup"})
		requireOK(t, err)
		if r.Complete != complete || len(r.Items) != 1 || r.Items[0].Code != code || r.Items[0].Severity != severity {
			t.Fatal("wrong profile used for diagnosis", r.Items)
		}
	}
	execute(t, d.b, `UPDATE ops_check_settings SET payload=payload-'depegLower' WHERE entity_id='issuer';
	 INSERT INTO ops_policy_versions SELECT 'neighbor',revision,profile-'AnchorRate' FROM ops_policy_versions WHERE entity_id='issuer'`)
	check("DEPEG_THRESHOLD", "YELLOW", true)
	execute(t, d.b, `UPDATE ops_check_settings SET revision='2',payload=payload||'{"depegLower":"0.99"}'::jsonb WHERE entity_id='issuer';
	 UPDATE ops_policy_versions SET profile=profile-'DepegUpper' WHERE entity_id='issuer' AND revision=2`)
	check("ANCHOR_RATE", "RED", false)
	execute(t, d.b, `UPDATE ops_check_settings SET revision='3' WHERE entity_id='issuer';
	 UPDATE ops_policy_versions SET profile=profile-'BankCurrencies' WHERE entity_id='issuer' AND revision=3`)
	check("FIAT_BANK", "RED", false)
}
