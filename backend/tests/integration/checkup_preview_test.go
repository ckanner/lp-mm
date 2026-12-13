//go:build integration

package integration

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/checkup"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

func (d *registryBench) preview(t *testing.T, q ops.Query) checkup.Report {
	t.Helper()
	r, err := d.inspect(t, q)
	requireOK(t, err)
	if r.SimulatedCurrency != q.Currency || r.Candidates == nil || r.Complete != (r.Red == 0) {
		t.Fatal("incorrect inspection mode, choices or severity", r)
	}
	for _, f := range r.Items {
		if f.Revision != r.Revision || f.AsOf != r.AsOf || q.Section != "" && f.Severity != q.Section {
			t.Fatal("diagnosis outside the selected page", f)
		}
	}
	return r
}

// Only synthetic accounts, signed loopback spot and the local FX peer.
// A green preview must not put a closed currency back on the market.
func TestCheckupPreviewFiat(t *testing.T) {
	x := newFiatSite(t, time.Hour, "EUR")
	current := ops.Query{Resource: "checkup"}
	eur := ops.Query{Resource: "checkup", Currency: "EUR"}
	if live := x.preview(t, current); !live.Complete || len(live.Candidates) != 0 {
		t.Fatal("expected an enabled pair", live.Items)
	}
	_, err := x.inspect(t, eur)
	opsWant(t, err, "INVALID_CONFIG")
	quote := func(want error) {
		t.Helper()
		for _, side := range []string{"BUY", "SELL"} {
			orderQuote(t, x.database, x.scope, orders.Request{Pair: "BTC/EUR", Side: side, Quantity: "0.2"}, want)
		}
	}
	quote(nil)
	for _, cfg := range [][2]string{{"issuer", "JPY"}, {"issuer", "USD"}, {"neighbor", "CAD"}} {
		apply(t.Context(), x.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
			return f.SetFiat(ctx, cfg[0], cfg[1], false, 0, "operator")
		}).check(t, nil, false)
	}
	empty := x.preview(t, ops.Query{Resource: "checkup", Currency: "JPY"})
	if empty.Red != 1 || len(empty.Items) != 1 || empty.Items[0].Code != "NO_ROUTE" || empty.Items[0].Currency != "JPY" {
		t.Fatal("a healthy unrelated pair cannot stand in for a missing JPY product", empty.Items)
	}
	apply(t.Context(), x.a, fiatWrite("issuer", false, 1, "operator")).check(t, nil, false)
	quote(orders.ErrUnavailable)
	before := lifecycleMoney(t, x.database)
	execute(t, x.a, "SET default_transaction_read_only=on")
	live := x.preview(t, current)
	if live.Red != 1 || len(live.Items) != 1 || live.Items[0].Code != "ANCHOR_RATE" || live.Items[0].Currency != "EUR" || !slices.Equal(live.Candidates, []string{"EUR", "JPY", "USD"}) {
		t.Fatal("expected exactly the closed EUR switch", live.Items, live.Candidates)
	}
	granted := x.op
	x.op.Grants = slices.DeleteFunc(slices.Clone(granted.Grants), func(g string) bool { return g == "BENEFICIARY_READ" })
	_, err = x.inspect(t, eur)
	opsWant(t, err, "FORBIDDEN")
	x.op = granted
	approved := x.preview(t, eur)
	if !approved.Complete || len(approved.Items) != 0 || !slices.Equal(live.Candidates, approved.Candidates) || live.Revision == approved.Revision || live.SettingsRevision != approved.SettingsRevision {
		t.Fatal("only the fiat prerequisite may change", approved)
	}
	for _, bad := range []string{"eur", "EUR ", "USDT", "CAD"} {
		_, err := x.inspect(t, ops.Query{Resource: "checkup", Currency: bad})
		opsWant(t, err, "INVALID_CONFIG")
	}
	// A bound bank, approved settings and healthy direct pair are insufficient
	// for an unconfigured fiat. Keep the separate online EUR blocker too.
	jpy := ops.Query{Resource: "checkup", Currency: "JPY", Section: "RED", Limit: 1}
	first := x.preview(t, jpy)
	if first.Revision == approved.Revision || first.Red != 2 || len(first.Items) != 1 || first.Items[0].ID != live.Items[0].ID || first.NextCursor == "" {
		t.Fatal("unrelated blocker disappeared", first)
	}
	jpy.Cursor = first.NextCursor
	next := x.preview(t, jpy)
	if next.Red != 2 || len(next.Items) != 1 || next.Revision != first.Revision || next.NextCursor != "" || next.Items[0].Code != "NO_ROUTE" || next.Items[0].Location != (checkup.Location{Section: "pairs", Currency: "JPY"}) {
		t.Fatal("target without a configured product reported ready", next)
	}
	for _, target := range []string{"", "EUR", "USD"} {
		q := jpy
		q.Currency = target
		_, err := x.inspect(t, q)
		opsWant(t, err, "VERSION_CONFLICT")
	}
	if after := x.preview(t, current); after.Revision != live.Revision || after.Red != 1 || after.Items[0].ID != live.Items[0].ID || lifecycleMoney(t, x.database) != before {
		t.Fatal("preview changed the actual cut or financial facts")
	}
	expect(t, x.b, `(SELECT count(*)=2 FROM order_quotes) AND NOT EXISTS(SELECT FROM ops_commands)
 AND (SELECT count(*)=1 FROM ops_policy_versions)
 AND (SELECT count(*)=4 AND bool_and(NOT enabled OR (currency='EUR' AND revision=1)) FROM fiat_versions WHERE entity_id='issuer')`)
	execute(t, x.a, "SET default_transaction_read_only=off")
	quote(orders.ErrUnavailable)
	// Same diagnostics, different source version. The old page is invalid.
	apply(t.Context(), x.a, fiatWrite("issuer", false, 2, "operator")).check(t, nil, false)
	_, err = x.inspect(t, jpy)
	opsWant(t, err, "VERSION_CONFLICT")
	// A separate operator can also retire the entire preview target.
	apply(t.Context(), x.b, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.SetFiat(ctx, "issuer", "JPY", true, 1, "operator")
	}).check(t, nil, false)
	_, err = x.inspect(t, jpy)
	opsWant(t, err, "VERSION_CONFLICT")
	jpy.Cursor = ""
	_, err = x.inspect(t, jpy)
	opsWant(t, err, "INVALID_CONFIG")
	// The preview must not substitute the other healthy spot feed for the
	// customer's selected route when both stock observations need refresh.
	execute(t, x.b, "UPDATE hedge_inventory SET refresh_required=true WHERE entity_id='issuer' AND ledger_key='test-stock'")
	if r := x.preview(t, eur); r.Red != 1 || len(r.Items) != 1 || r.Items[0].Code != "NO_ROUTE" || r.Items[0].Pair != "BTC/EUR" || r.Items[0].Instrument != btcRisk.Instrument {
		t.Fatal("an unavailable spot route must still block a preview", r.Items)
	}
}

// One switch affects every customer and trading subject. Start with a second
// legacy customer whose original settlement keys predate the clearing slots.
func TestCheckupPreviewCustomers(t *testing.T) {
	d := anchorBench(t, true)
	d.edit(t, "FIAT_ENABLED", "false", true)
	ctx := t.Context()
	k, p := anchorDefinition()
	k.Institution = "second"
	apply(ctx, d.a, instrumentWrite(k, p, 0, "operator")).check(t, nil, false)
	open := func(key, sub, asset string) {
		t.Helper()
		apply(ctx, d.a, openAccount(postgres.Account{Entity: k.Entity, Key: key, Owner: k.Institution, Category: "CLIENT", Subaccount: sub, Currency: asset})).check(t, nil, false)
	}
	open("legacy", "trade", "BTC")
	open("legacy", "trade", "USD")
	rule := d.storedTradingPolicy(t)
	rule.ClientAccount, rule.Valuation.From = "legacy", "USD"
	s := d.scope
	s.Institution = k.Institution
	for _, subject := range []string{"second", "dealer"} {
		s.Subject = subject
		apply(ctx, d.a, tradingRule(s, k.Pair, rule, 0)).check(t, nil, false)
	}
	q := ops.Query{Resource: "checkup", Currency: "USD"}
	blocked := func() {
		t.Helper()
		r := d.preview(t, q)
		if r.Red != 2 || r.Yellow != 2 || len(r.Items) != 4 || r.Items[2].Code != "CUSTOMER_LIMIT" || r.Items[3].Code != "NO_RECIPIENT" {
			t.Fatal("missing second-customer diagnostics", r.Items)
		}
		seen := []string{}
		for _, row := range r.Items[:2] {
			if row.Party != k.Institution || row.Pair != k.Pair || row.Section != "pairs" || row.Code != "NO_ROUTE" || !strings.Contains(row.Description, "待分配") {
				t.Fatal("wrong customer or posting problem", row)
			}
			seen = append(seen, row.Subject)
		}
		slices.Sort(seen)
		if !slices.Equal(seen, []string{"dealer", "second"}) {
			t.Fatal("missing trading subject", seen)
		}
	}
	blocked()
	current := ops.Query{Resource: "checkup", Limit: 1}
	page := d.preview(t, current)
	if page.Red != 4 || page.NextCursor == "" {
		t.Fatal("expected two closed switches and two missing posting paths", page)
	}
	current.Cursor, current.Currency = page.NextCursor, "USD"
	_, err := d.inspect(t, current)
	opsWant(t, err, "VERSION_CONFLICT")
	open("clearing", "UNALLOCATED", "BTC")
	blocked()
	open("clearing", "UNALLOCATED", "USD")
	if r := d.preview(t, q); !r.Complete || r.Yellow != 2 || r.Items[0].Party != k.Institution || r.Items[1].Party != k.Institution {
		t.Fatal("repairing the posting path should keep unrelated warnings", r.Items)
	}
	orderQuote(t, d.database, d.scope, orders.Request{Pair: anchoredPair, Side: "BUY"}, orders.ErrUnavailable)
}

// Current physical binding and signed approval are different prerequisites.
func TestCheckupPreviewBank(t *testing.T) {
	d := anchorBench(t, false)
	d.edit(t, "FIAT_ENABLED", "false", true)
	q := ops.Query{Resource: "checkup", Currency: "USD"}
	missing := func(reason string) checkup.Report {
		t.Helper()
		r := d.preview(t, q)
		if r.Red != 1 || len(r.Items) != 1 || r.Items[0].Code != "FIAT_BANK" || r.Items[0].Location != (checkup.Location{Section: "externals", Currency: "USD"}) || !strings.Contains(r.Items[0].Description, reason) {
			t.Fatal("missed bank prerequisite", r.Items)
		}
		return r
	}
	first := missing("缺少")
	bankUSD(t, d)
	stale := missing("批准版")
	if stale.SettingsRevision != first.SettingsRevision || stale.Revision == first.Revision {
		t.Fatal("registering a bank must not change the current approval")
	}
	d.edit(t, "DEPEG_LOWER", "0.98", true)
	if r := d.preview(t, q); !r.Complete || r.SettingsRevision == stale.SettingsRevision || len(r.Items) != 0 {
		t.Fatal("approved bank did not clear the preview", r.Items)
	}
	d.anchorState(t, "ANCHOR_RATE", "USD")
}

// A historical settings projection can legitimately lack a band. Losing
// a position maximum is a separate blocking fault in the same snapshot.
func TestCheckupPreviewRisk(t *testing.T) {
	d := checkBench(t)
	q := ops.Query{Resource: "checkup", Currency: "USD"}
	execute(t, d.b, `INSERT INTO fiat_versions(entity_id,currency,revision,enabled,actor) VALUES('issuer','USD',2,false,'local');
 UPDATE ops_check_settings SET payload=payload#-'{limits,0,longBand}' WHERE entity_id='issuer';
 UPDATE budget_heads SET revision=2,policy=policy-'CreditLine' WHERE institution_id='client'`)
	warn := d.preview(t, q)
	if !warn.Complete || warn.Yellow != 2 || warn.Items[0].Code != "CUSTOMER_LIMIT" || warn.Items[1].Code != "POSITION_BAND" || warn.Items[1].Instrument != btcRisk.Instrument {
		t.Fatal("missing band should default to zero and warn", warn.Items)
	}
	execute(t, d.b, `UPDATE ops_check_settings SET payload=payload#-'{limits,0,longLimit}' WHERE entity_id='issuer'`)
	q.Section = "YELLOW"
	r := d.preview(t, q)
	if r.Complete || r.Red != 1 || r.Yellow != 2 || len(r.Items) != 2 || r.Revision == warn.Revision {
		t.Fatal("yellow filter masked a lost position maximum", r.Items)
	}
	q.Section = "RED"
	red := d.preview(t, q)
	if red.Revision != r.Revision || len(red.Items) != 1 || red.Items[0].Code != "POSITION_LIMIT" || red.Items[0].Location != (checkup.Location{Section: "risk", Instrument: btcRisk.Instrument}) {
		t.Fatal("missing position maximum not located", red.Items)
	}
	execute(t, d.b, `UPDATE ops_check_settings SET payload=jsonb_set(payload,'{limits,0,longLimit}','"2"') WHERE entity_id='issuer'`)
	q.Section = ""
	if repaired := d.preview(t, q); !repaired.Complete || repaired.Yellow != 2 || repaired.Revision != warn.Revision {
		t.Fatal("restoring the original ceiling should recover the original cut", repaired.Items)
	}
}
