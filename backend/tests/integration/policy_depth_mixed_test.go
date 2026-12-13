//go:build integration

package integration

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/checkup"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// Both sources are live, approved and funded. Only a malformed selected
// feed must block a quote that could otherwise use the healthy second venue.
func mixedDepth(t *testing.T, disabled bool) *boardBench {
	t.Helper()
	d := boardSetup(t)
	ctx := t.Context()
	a := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	b := market.Source{Venue: "beta", Pair: a.Pair}
	d.save(t, registry.DictionaryChange{Edit: regEdit("add-beta"), Kind: "VENUE", Code: b.Venue, Name: "Beta"})
	x := regSpot()
	x.Provider, x.ID, x.AccountAlias, x.Edit, x.Assets = b.Venue, "beta-demo", "demo", regEdit("open-beta"), []string{"BTC", "USDT"}
	d.save(t, x)
	accounts, err := x.Accounts(d.op.Entity)
	requireOK(t, err)
	key := accounts[0].LedgerKey
	stock := postgres.Stock{Entity: "issuer", Venue: b.Venue, Account: "demo", LedgerKey: key, Asset: "USDT", Available: units(t, "100000"), Observed: orderClock(t, d.database)}
	stock.Expires = stock.Observed.Add(time.Minute)
	apply(ctx, d.a, post(postgres.Journal{Entity: "issuer", Kind: "OPENING", Reference: "beta", Purpose: "fixture", Actor: "operator", Lines: []postgres.Entry{
		{Account: key, Currency: "USDT", Side: "D", Amount: "100000"}, {Account: "capital", Currency: "USDT", Side: "C", Amount: "100000"}}})).check(t, nil, false)
	apply(ctx, d.a, stockChange(stock, 0)).check(t, nil, false)
	apply(ctx, d.a, configureMarket(b, d.approval.Sources[0].Schedules["normal"], 0)).check(t, nil, false)
	store := postgres.New(d.a)
	d.scope.Live[b], err = store.OpenFeed(ctx, b)
	requireOK(t, err)
	publishOrderBook(t, d.database, b, d.scope.Live[b], 1, "70050", [2]string{"70100", "1"})
	row, err := db.New(d.a).TradingPolicy(ctx, db.TradingPolicyParams{EntityID: d.op.Entity, InstitutionID: d.scope.Institution, SubjectID: d.scope.Subject, Pair: b.Pair})
	requireOK(t, err)
	var p orders.Policy
	requireOK(t, json.Unmarshal(row.Definition, &p))
	p.Routes[0].Disabled = disabled
	p.Routes = append(p.Routes, orders.Route{Venue: b.Venue, Pair: b.Pair, Account: "demo", Inventory: key})
	apply(ctx, d.a, tradingRule(d.scope, a.Pair, p, row.Revision)).check(t, nil, false)
	other := d.approval.Sources[0]
	other.Venue, other.Inventory, other.ExternalID = b.Venue, key, x.ID
	d.approval.Sources = append(d.approval.Sources, other)
	d.approval.Sources[0].FeeBasis, d.approval.Sources[0].FeeRate = "RECEIVED", "0.001"
	selected := d.approval.Sources[0].Schedules["normal"]
	selected.MaxLevels = 3
	d.approval.Sources[0].Schedules["normal"] = selected
	requireOK(t, d.importPolicy(t, d.approval))
	return d
}

func (d *boardBench) mixedState(t *testing.T, invalid bool, want ...string) {
	t.Helper()
	d.mixedCheck(t, invalid, false, want...)
}
func (d *boardBench) mixedCheck(t *testing.T, invalid, missingFee bool, want ...string) {
	t.Helper()
	report, e := d.inspect(t, ops.Query{Resource: "checkup"})
	requireOK(t, e)
	var codes []string
	for _, f := range report.Items {
		if f.Severity != "RED" {
			continue
		}
		codes = append(codes, f.Code)
		if f.Code == "VENUE_FEE" && missingFee && f.Venue == "alpha" {
			continue
		}
		if f.Section != "pairs" || f.Party != d.scope.Institution || f.Subject != d.scope.Subject || f.Pair != btcRisk.Instrument || f.Instrument != btcRisk.Instrument || f.Venue != "alpha" || f.ResourceID != "" || f.Description == "" {
			t.Errorf("wrong diagnosis location: %+v", f)
		}
	}
	var expected []string
	if invalid {
		expected = append(expected, "BOOK_INVALID")
	}
	if missingFee {
		expected = append(expected, "VENUE_FEE")
	}
	if report.Complete != (len(expected) == 0) || report.Red != len(expected) || !slices.Equal(codes, expected) {
		t.Errorf("CHK: invalid=%t complete=%t red=%d %v", invalid, report.Complete, report.Red, codes)
	}
	pairs := d.query(t, ops.Query{Resource: "active-pairs"}).Items.([]board.Pair)
	if len(pairs) != 1 || len(pairs[0].Legs) != 1 {
		t.Fatal("invalid projection")
	}
	pair := pairs[0]
	leg := pair.Legs[0]
	if pair.Blocked != invalid || leg.Blocked != invalid || !slices.Equal(leg.Venues, want) {
		t.Errorf("VIEW: invalid=%t pair blocked=%t leg blocked=%t venues=%v", invalid, pair.Blocked, leg.Blocked, leg.Venues)
	}
	for _, row := range []any{pair, leg} {
		raw, e := json.Marshal(row)
		requireOK(t, e)
		var obj map[string]json.RawMessage
		requireOK(t, json.Unmarshal(raw, &obj))
		flag, present := obj["bookInvalid"]
		if present != invalid || present && string(flag) != "true" {
			t.Errorf("unexpected bookInvalid marker: present=%t flag=%s invalid=%t", present, flag, invalid)
		}
	}
}

func TestBoardDepthMixed(t *testing.T) {
	d := mixedDepth(t, false)
	a := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	req := orders.Request{Pair: a.Pair, Side: "BUY", Quantity: "0.05"}
	d.mixedState(t, false, "alpha", "beta")
	execute(t, d.a, `UPDATE market_books SET levels=jsonb_set(levels,'{Bids,0,Price}','"70001"') WHERE venue='alpha' AND pair='BTC/USDT'`)
	orderQuote(t, d.database, d.scope, req, market.ErrInvalid)
	expect(t, d.a, "NOT EXISTS(SELECT FROM order_quotes)")
	d.mixedState(t, true, "beta")
	// An entity source switch is enforced after loading a customer route.
	// A malformed live book can still abort decoding before that guard.
	off := d.approval
	off.Sources = slices.Clone(off.Sources)
	off.Expected, off.Proof, off.Sources[0].Enabled = 1, "off", "false"
	requireOK(t, d.importPolicy(t, off))
	orderQuote(t, d.database, d.scope, req, market.ErrInvalid)
	d.mixedState(t, true, "beta")
	gap := off
	gap.Expected, gap.Proof, gap.Sources = 2, "withdrawn", off.Sources[1:]
	requireOK(t, d.importPolicy(t, gap))
	orderQuote(t, d.database, d.scope, req, market.ErrInvalid)
	d.mixedCheck(t, true, true, "beta")
	on := d.approval
	on.Expected, on.Proof = 3, "on"
	requireOK(t, d.importPolicy(t, on))
	// A retained bad book on a retired generation cannot affect new quotes.
	store := postgres.New(d.a)
	requireOK(t, store.CloseFeed(t.Context(), a, d.scope.Live[a]))
	d.mixedState(t, false, "beta")
	beta := func() {
		t.Helper()
		q := orderQuote(t, d.database, d.scope, req, nil)
		if q.Levels[0].Price != "70170.1" {
			t.Fatal("expected beta price")
		}
	}
	beta()
	var err error
	d.scope.Live[a], err = store.OpenFeed(t.Context(), a)
	requireOK(t, err)
	d.mixedState(t, false, "beta")
	// Quantity rounds to zero at alpha, but that is a soft route rejection.
	publishOrderBook(t, d.database, a, d.scope.Live[a], 1, "69990", [2]string{"70000", "1"}, [2]string{"70001", "0.000000000000000001"})
	d.mixedState(t, false, "beta")
	beta()
	// Malformed arrays are a hard rejection even while beta still has depth.
	execute(t, d.a, `UPDATE market_books SET levels=jsonb_set(levels,'{Bids}','[]') WHERE venue='alpha' AND pair='BTC/USDT'`)
	orderQuote(t, d.database, d.scope, req, market.ErrInvalid)
	d.mixedState(t, true, "beta")
	publishOrderBook(t, d.database, a, d.scope.Live[a], 2, "69990", [2]string{"70000", "1"})
	d.mixedState(t, false, "alpha", "beta")

	// A sound book deeper than the approved schedule is skipped. A broken
	// one at the same depth still fails while decoding the feed first.
	publishOrderBook(t, d.database, a, d.scope.Live[a], 3, "69990", [2]string{"70000", "1"}, [2]string{"70001", "1"}, [2]string{"70002", "1"}, [2]string{"70003", "1"})
	d.mixedState(t, false, "beta")
	beta()
	execute(t, d.a, `UPDATE market_books SET levels=jsonb_set(levels,'{Asks,3,Price}','"69999"') WHERE venue='alpha' AND pair='BTC/USDT'`)
	orderQuote(t, d.database, d.scope, req, market.ErrInvalid)
	d.mixedState(t, true, "beta")
	// Neither spending side can be selected without a stock registration.
	execute(t, d.a, "DELETE FROM hedge_inventory WHERE entity_id='issuer' AND venue='alpha'")
	beta()
	d.mixedState(t, false, "beta")
	// A healthy feed does not restore the missing stock registration.
	publishOrderBook(t, d.database, a, d.scope.Live[a], 4, "69990", [2]string{"70000", "1"})
	beta()
	d.mixedState(t, false, "beta")

	t.Run("disabled customer route", func(t *testing.T) {
		d := mixedDepth(t, true)
		execute(t, d.a, `UPDATE market_books SET levels=jsonb_set(levels,'{Bids,0,Price}','"70001"') WHERE venue='alpha' AND pair='BTC/USDT'`)
		d.mixedState(t, false, "beta")
		orderQuote(t, d.database, d.scope, req, nil)
	})
}

func TestBoardDepthSpread(t *testing.T) {
	d := mixedDepth(t, false)
	a := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	req := orders.Request{Pair: a.Pair, Side: "BUY"}
	p := d.storedTradingPolicy(t)
	p.GlobalBPS, p.PairBPS = "", ""
	p.CustomerBPS = map[string]string{"alpha": "10"}
	apply(t.Context(), d.a, tradingRule(d.scope, a.Pair, p, 2)).check(t, nil, false)
	d.mixedState(t, false, "alpha", "beta")
	// Alpha is the sole source of a customer spread. Beta's book alone
	// cannot price this pair without a pair or global fallback.
	publishOrderBook(t, d.database, a, d.scope.Live[a], 2, "69990", [2]string{"70000", "1"}, [2]string{"70001", "0.000000000000000001"})
	r, e := d.inspect(t, ops.Query{Resource: "checkup"})
	requireOK(t, e)
	if r.Complete || r.Red != 1 || !slices.ContainsFunc(r.Items, func(f checkup.Finding) bool {
		return f.Code == "MISSING_SPREAD" && f.Pair == a.Pair && f.Severity == "RED"
	}) {
		t.Error("no spread on the only remaining venue")
	}
	rows := d.query(t, ops.Query{Resource: "active-pairs"}).Items.([]board.Pair)
	if len(rows) != 1 || !rows[0].Blocked || rows[0].BookInvalid || len(rows[0].Legs) != 1 || rows[0].Legs[0].Blocked || !slices.Equal(rows[0].Legs[0].Venues, []string{"beta"}) {
		t.Errorf("must distinguish unpriced pair from invalid book: %+v", rows)
	}
	orderQuote(t, d.database, d.scope, req, orders.ErrUnavailable)
	p.PairBPS = "0"
	apply(t.Context(), d.a, tradingRule(d.scope, a.Pair, p, 3)).check(t, nil, false)
	d.mixedState(t, false, "beta")
	orderQuote(t, d.database, d.scope, req, nil)
}
