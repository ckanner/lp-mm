//go:build integration

package integration

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

// Check the actual operations JSON boundary, including explicit null. The
// dealer reads exactly the same posted currency balances without finance data.
type riskCurrencyRows map[string]map[string]*string

func netReader(entity string) ops.Operator {
	return ops.Operator{Entity: entity, Actor: "observer", Role: "ops-reader", Revision: 1, AllAccounts: true, AllParties: true, Grants: []string{"RISK_READ"}}
}

func riskCurrencies(t *testing.T, d *database, entity string) riskCurrencyRows {
	t.Helper()
	reader := netReader(entity)
	data := opsGet(t, d, reader, ops.Query{Resource: "risk"}, "").(ops.Risk)
	dealer := ops.Operator{Entity: entity, Actor: "dealer", Role: "dealer", Revision: 1, Grants: []string{"RISK_READ"}}
	var trader ops.Risk
	requireOK(t, postgres.New(d.a).WithinFacts(t.Context(), func(f *postgres.Facts) error {
		var e error
		trader, e = f.TraderRisk(t.Context(), dealer)
		return e
	}))
	if data.Source != "LEDGER" || trader.Source != "" || trader.Differences != nil || trader.Alerts != nil || !reflect.DeepEqual(data.Balances, trader.Balances) {
		t.Fatal("risk sources disagree or operations-only details reached the platform")
	}
	wire, e := json.Marshal(data.Balances)
	requireOK(t, e)
	var rows []map[string]*string
	requireOK(t, json.Unmarshal(wire, &rows))
	result := riskCurrencyRows{}
	for _, row := range rows {
		if row["asset"] == nil || result[*row["asset"]] != nil {
			t.Fatal("missing or duplicate currency")
		}
		result[*row["asset"]] = row
	}
	return result
}

func (rows riskCurrencyRows) check(t *testing.T, asset, net, bank, venue, broker, margin string) {
	t.Helper()
	for field, want := range map[string]string{"net": net, "bank": bank, "venue": venue, "broker": broker, "margin": margin} {
		got, ok := rows[asset][field]
		if !ok || (got == nil) != (want == "") || got != nil && *got != want {
			display := "null"
			if got != nil {
				display = *got
			}
			t.Fatalf("%s.%s present=%v got %s, expected %q (empty means unknown)", asset, field, ok, display, want)
		}
	}
}

func checkSettlementNet(t *testing.T, d *database, btcVenue, usdtVenue string) {
	t.Helper()
	balances := riskCurrencies(t, d, "issuer")
	balances.check(t, "BTC", "1.95", "", btcVenue, "", "")
	balances.check(t, "USDT", "203503.5", "", usdtVenue, "", "")
}

func TestRiskCurrencyNet(t *testing.T) {
	d, _ := opsSchema(t)
	extendSchema(t, d, "00025_fix_execution")
	if len(riskCurrencies(t, d, "issuer")) != 0 {
		t.Fatal("empty ledger supplied balances")
	}
	// Pair each source with an independent equity offset so every journal
	// is balanced. Never seed ledger balances by mutating the accounts.
	add := func(entity, asset, key, category, side, n string) {
		t.Helper()
		ctx := t.Context()
		other := "equity-" + key
		for name, kind := range map[string]string{key: category, other: "EQUITY"} {
			a := postgres.Account{Entity: entity, Key: name, Category: kind, Owner: name, Subaccount: "main", Currency: asset}
			apply(ctx, d.a, openAccount(a)).check(t, nil, false)
		}
		offset := "C"
		if side == "C" {
			offset = "D"
		}
		j := postgres.Journal{Entity: entity, Kind: "OPENING", Reference: "source-" + key, Purpose: "fixture", Actor: "operator", Lines: []postgres.Entry{
			{Account: key, Currency: asset, Side: side, Amount: n}, {Account: other, Currency: asset, Side: offset, Amount: n},
		}}
		apply(ctx, d.a, post(j)).check(t, nil, false)
	}
	add("issuer", "USD", "cash", "BANK", "D", "100")
	add("issuer", "USD", "venue", "VENUE", "D", "15")
	add("issuer", "USD", "broker", "BROKER", "C", "40")
	add("issuer", "USD", "client", "CLIENT", "C", "65")
	add("issuer", "USD", "margin", "MARGIN", "C", "20")
	add("issuer", "USD", "desk", "TRADING", "C", "999")
	add("issuer", "USD", "expense", "FEE", "D", "1")
	add("issuer", "EUR", "internal", "TRADING", "D", "3")
	const exact = "9007199254740993.123456789123456789"
	add("issuer", "ETH", "client-eth", "CLIENT", "C", exact)
	add("issuer", "BTC", "btc-bank", "BANK", "D", "0.000000000000000001")
	add("issuer", "BTC", "btc-client", "CLIENT", "C", "0.000000000000000001")
	add("neighbor", "USD", "cash", "BANK", "D", "5")
	got := riskCurrencies(t, d, "issuer")
	got.check(t, "USD", "-10", "100", "15", "-40", "20")
	got.check(t, "ETH", "-"+exact, "", "", "", "")
	got.check(t, "BTC", "0", "0.000000000000000001", "", "", "")
	if len(got) != 3 {
		t.Fatal("unrelated categories introduced a false zero balance")
	}
	other := riskCurrencies(t, d, "neighbor")
	if len(other) != 1 {
		t.Fatal("foreign ledger leaked")
	}
	other.check(t, "USD", "5", "5", "", "", "")
	for _, deny := range []func(*ops.Operator){
		func(s *ops.Operator) { s.AllParties = false }, func(s *ops.Operator) { s.AllAccounts = false }, func(s *ops.Operator) { s.Grants = nil },
	} {
		s := netReader("issuer")
		deny(&s)
		opsGet(t, d, s, ops.Query{Resource: "risk"}, "FORBIDDEN")
	}
	// A wide operations grant is not a dealer identity. A dealer also
	// needs an explicit grant even with a valid entity and revision.
	for _, denied := range []ops.Operator{
		netReader("issuer"),
		{Entity: "issuer", Actor: "dealer", Role: "dealer", Revision: 1},
	} {
		var frame ops.Risk
		err := postgres.New(d.a).WithinFacts(t.Context(), func(f *postgres.Facts) error {
			var e error
			frame, e = f.TraderRisk(t.Context(), denied)
			return e
		})
		opsWant(t, err, "FORBIDDEN")
		if len(frame.Balances) != 0 {
			t.Fatal("denied role received balances")
		}
	}
	// Aggregates may exceed individual decimal limits. Do not round them or
	// make a single unavailable total invalidate the rest of the frame.
	const max = "99999999999999999999999999999999999999"
	add("issuer", "JPY", "big-bank", "BANK", "D", max)
	add("issuer", "JPY", "big-client", "CLIENT", "D", "1")
	add("issuer", "GBP", "large-a", "BANK", "D", max)
	add("issuer", "GBP", "large-b", "BANK", "D", "1")
	add("issuer", "GBP", "large-c", "CLIENT", "C", "1")
	wide := riskCurrencies(t, d, "issuer")
	wide.check(t, "JPY", "", max, "", "", "")
	wide.check(t, "GBP", max, "", "", "", "")
}
