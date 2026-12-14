//go:build integration

package integration

import (
	"context"
	"errors"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/settlement"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Keep alpha's customer pricing source separate from the execution account.
// The latter needs a registry binding and its own approved fee agreement.
func incomeVenue(t *testing.T, b *boardBench, window cex.WindowStore, mode string) (postgres.HedgeRequest, *cex.Client, *simvenue.Simulator) {
	t.Helper()
	bridge := &fixtureBridge{feeAsset: "USDT", fee: units(t, "2.80")}
	srv := httptest.NewUnstartedServer(bridge)
	t.Cleanup(srv.Close)
	rules := startTrial(t, false, simvenue.Match, "desk", 0).r.Rules
	a := venueApproval()
	a.Batch = "income"
	at := orderClock(t, b.database)
	a.FromUS, a.UntilUS = at.Add(-time.Minute).UnixMicro(), at.Add(time.Hour).UnixMicro()
	a.Accounts = []spot.WindowAccount{{Account: "desk", Entity: b.scope.Entity, UID: 101, Orders: 1, GapUS: 1}}
	// Recover reads status and Fills resolves the original ID afresh. Both
	// lookups, the fill list and the account read have protected capacity.
	if mode == "foreign" {
		a.Accounts[0].Entity = "another"
	}
	a.Raw, a.Weight, a.ReserveRaw, a.ReserveWeight = 5, 49, 4, 48
	requireOK(t, postgres.New(b.a).ApproveVenueWindow(t.Context(), a))
	api, err := (cex.Window{Store: window, Scope: windowScope(a, 0)}).Client("http://"+srv.Listener.Addr().String(), rules, time.Now)
	requireOK(t, err)
	intent := hedge.Intent{Key: btcRisk, Trigger: "income-buy"}
	key := api.Key(intent.ClientID())
	r := fixtureAccount(t, b.database, b.scope, key, rules)
	r.Intent = intent
	r.Routes[0].FeeBasis, r.Routes[0].FeeRate = hedge.QuoteFee, units(t, "0.0002")
	b.save(t, registry.DictionaryChange{Edit: regEdit("income-venue"), Kind: "VENUE", Code: key.Venue, Name: "Local loopback"})
	ext := regSpot()
	ext.Edit, ext.ID, ext.Provider, ext.AccountAlias = regEdit("income-spot"), "income-spot", key.Venue, key.Account
	ext.Assets = []string{"BTC", "USDT"}
	b.save(t, ext)
	source := b.approval.Sources[0]
	source.Venue, source.Account, source.Inventory, source.ExternalID = key.Venue, key.Account, "test-stock", ext.ID
	source.Revision, source.FeeBasis, source.FeeRate = r.Routes[0].Revision, "QUOTE", "0.0002"
	b.approval.Sources = append(b.approval.Sources, source)
	requireOK(t, b.importPolicy(t, b.approval))

	cfg := simvenue.Fixture(94)
	cfg.Venue, cfg.Account, cfg.Start, cfg.Now = key.Venue, key.Account, time.Now().UTC().Truncate(time.Millisecond), time.Now
	bridge.key = key
	bridge.s, err = simvenue.New(cfg)
	requireOK(t, err)
	srv.Start()
	return r, api, bridge.s
}

// X07, §6.1. Use the sample quote-currency fee agreement on a local
// counterparty. Flattening the trading position does not settle the client.
func TestLedgerIncome(t *testing.T) { incomeDispatch(t, "") }

// Model a committed primary halt while quota was being acquired. The local
// cancellation fan-out has not run yet, so only a fresh primary read can see it.
type haltAtWindow struct {
	cex.WindowStore
	other *postgres.Store
	mode  string
	t     *testing.T
	d     *database
	fired bool
}

func (h *haltAtWindow) CheckVenueWindow(ctx context.Context, p spot.WindowScope, id int64) error {
	if err := h.WindowStore.CheckVenueWindow(ctx, p, id); err != nil {
		return err
	}
	h.fired = true
	switch h.mode {
	case "retire":
		return h.other.RetireVenueBatch(ctx, p)
	case "expire":
		execute(h.t, h.d.b, "CREATE OR REPLACE FUNCTION venue_window_now() RETURNS bigint LANGUAGE sql VOLATILE AS $$ SELECT until_us FROM venue_windows $$")
		return nil
	case "late":
		// The initial observation in ConfirmVenueWrite succeeds. Advance the
		// database clock at that statement's end, before the primary gate
		// returns. No sleep or real lock wait competes with the 500ms lease.
		execute(h.t, h.d.b, `CREATE TABLE final_clock AS SELECT observed_us AS at_us FROM venue_windows;
		 CREATE OR REPLACE FUNCTION venue_window_now() RETURNS bigint LANGUAGE sql VOLATILE AS $$ SELECT at_us FROM final_clock $$;
		 CREATE FUNCTION cross_deadline() RETURNS trigger LANGUAGE plpgsql AS $$
		 BEGIN UPDATE final_clock SET at_us=NEW.until_us; RETURN NEW; END $$;
		 CREATE TRIGGER across_gate AFTER UPDATE OF observed_us ON venue_windows FOR EACH ROW EXECUTE FUNCTION cross_deadline()`)
		return nil
	case "halt":
		c, err := h.other.ChangeExecution(ctx, stopExecution())
		h.fired = c.Halted
		return err
	default:
		return nil
	}
}

func TestVenueWindowHalt(t *testing.T) {
	for _, mode := range []string{"halt", "retire", "expire", "late", "foreign"} {
		t.Run(mode, func(t *testing.T) { incomeDispatch(t, mode) })
	}
}

func incomeDispatch(t *testing.T, mode string) {
	t.Helper()
	ctx := t.Context()
	b := boardSetup(t)
	d, s := b.database, b.scope
	for _, name := range []string{"00031_ops_recon", "00032_ops_ledger", "00033_ops_payments", "00034_recon_exchange", "00035_venue_windows"} {
		extendSchema(t, d, name)
	}
	windowDB := connect(t, d.cfg)
	var window cex.WindowStore = postgres.New(windowDB)
	stopper := &haltAtWindow{WindowStore: window, other: postgres.New(connect(t, d.cfg)), mode: mode, t: t, d: d}
	var drain *venueWindowDrain
	if mode == "drain" {
		drain = newVenueWindowDrain(window, int32(windowDB.PgConn().PID()))
		window = drain
	} else if mode != "" {
		window = stopper
	}
	r, api, sim := incomeVenue(t, b, window, mode)
	session := "session-1"
	if drain != nil {
		session = drain.start(t, b)
	}
	buyer := lifecycleBuyer(t, d, s)
	src := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	publishOrderBook(t, d, src, s.Live[src], 2, "69990", [2]string{"70000", "1"})
	q := buyer(desk.Input{Task: desk.Quote, Quote: orders.Request{Pair: src.Pair, Side: "BUY", Quantity: "0.2"}}).Quote
	if len(q.Levels) == 0 || q.Levels[len(q.Levels)-1] != (orders.Level{Quantity: "0.2", Price: "70070"}) {
		t.Fatal(q)
	}
	intent := orders.Intent{ClientOrderID: "income", QuoteID: q.QuoteID, Quantity: "0.2", SeenPrice: "70070"}
	buy := desk.Input{Task: desk.Place, Intent: intent}
	customer := buyer(buy).Receipt
	if customer.Replay || customer.Mismatch || customer.ClientOrderID != intent.ClientOrderID || customer.QuoteID != q.QuoteID || customer.Side != "BUY" ||
		customer.Quantity != "0.2" || customer.Price != "70070" || customer.Amount != "14014" || customer.RemainingQuantity != "0" {
		t.Fatal(customer)
	}
	riskCheck(t, d.b, btcRisk, "-0.2", "70070", "0")

	// An unapproved lower fee must not let this account claim stock.
	wrong := r
	wrong.Routes = []hedge.Route{r.Routes[0]}
	wrong.Routes[0].FeeRate = units(t, "0.0001")
	var blocked postgres.HedgeResult
	requireOK(t, apply(ctx, d.a, reserveHedge(wrong, &blocked)).err)
	if blocked.ID != 0 || blocked.Reason != "NO_MARKET" || blocked.Decision.Sendable.Sign() != 0 {
		t.Fatal("managed commission fence missing", blocked)
	}
	expect(t, d.b, "NOT EXISTS(SELECT FROM hedge_holds) AND NOT EXISTS(SELECT FROM hedge_plans)")
	store := postgres.New(d.b)
	gate := hedge.NewGate(s.Entity, "spot-1", session)
	requireOK(t, gate.Sync(ctx, store))
	var plan postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(r, &plan)).check(t, nil, false)
	expect(t, d.b, `(SELECT p.fee_basis='QUOTE' AND p.fee_rate=0.0002 AND p.fee_cap=2.8
 AND h.asset='USDT' AND h.original=14002.8 AND h.held=h.original AND h.spent=0
 AND a.source->>'ExternalID'='income-spot' AND a.source->>'FeeBasis'=p.fee_basis
 AND (a.source->>'FeeRate')::numeric=p.fee_rate AND (a.source->>'Revision')::bigint=p.route_revision
 FROM hedge_plans p JOIN hedge_holds h ON (p.entity_id,p.id)=(h.entity_id,h.plan_id)
 JOIN ops_policy_versions v ON (v.entity_id,v.revision)=(p.entity_id,p.config_revision) AND v.imported
 JOIN LATERAL jsonb_array_elements(v.profile->'Sources') a(source)
   ON (a.source->>'Venue',a.source->>'Instrument',a.source->>'Account',a.source->>'Inventory')
      =(p.venue,p.instrument,p.venue_account,p.inventory_account)
 WHERE p.id=$1)`, plan.ID)
	writer := gate.Bind(store.CheckHedgeWrite, dispatchFixture(d.a, r, api).Claim, api, time.Now)
	var sent venue.Evidence
	var err error
	if drain != nil {
		sent, err = drain.dispatch(t, d, gate, writer, r.Intent, sim)
	} else {
		sent, err = writer.Dispatch(ctx, r.Intent)
	}
	if mode != "" && drain == nil {
		if stopper.fired != (mode != "foreign") || !errors.Is(err, venue.ErrUnknown) || sent.State != venue.Unknown || sim.Stats().Sends != 0 || sim.Stats().Writes != 0 {
			t.Fatalf("halt after quota: halted=%t writes=%d state=%v err=%v", stopper.fired, sim.Stats().Writes, sent.State, err)
		}
		expect(t, d.b, `(SELECT count(*)=1 AND bool_and(original=held AND held=14002.8 AND spent=0) FROM hedge_holds)
		 AND (SELECT count(*)=1 AND bool_and(state='SENDING') FROM venue_orders)
		  AND NOT EXISTS(SELECT FROM venue_fills)`)
		if mode == "foreign" {
			expect(t, d.b, `NOT EXISTS(SELECT FROM venue_rest_calls)
		    AND (SELECT orders_left=1 FROM venue_window_accounts) AND (SELECT raw_left=5 AND weight_left=49 FROM venue_windows)`)
			return
		}
		expect(t, d.b, `(SELECT count(*)=1 AND bool_and(reference=$1 AND kind='NEW') FROM venue_rest_calls)
		 AND (SELECT live_ticket=0 AND raw_left=4 AND weight_left=48 FROM venue_windows)
		 AND (SELECT orders_left=0 FROM venue_window_accounts) AND NOT EXISTS(SELECT FROM venue_fills)`, r.Intent.ClientID())
		if mode == "late" || mode == "expire" {
			expect(t, d.b, "(SELECT observed_us=until_us FROM venue_windows)")
		}
		requireOK(t, gate.Sync(ctx, store))
		return
	}
	requireOK(t, err)
	verified, fills, err := rWithClock(r).Recover(ctx, api, sent.Order)
	requireOK(t, err)
	if verified != sent || verified.State != venue.Filled || verified.Order.Side != venue.Buy ||
		verified.Order.Key != api.Key(r.Intent.ClientID()) || len(fills) != 1 || fills[0].Quantity.String() != "0.2" ||
		fills[0].Price.String() != "70000" || fills[0].FeeAsset != "USDT" || fills[0].Fee.String() != "2.8" {
		t.Fatal(verified, fills)
	}
	reported(t, d.a, hedge.Report{Intent: r.Intent, Channel: hedge.Query, Actor: "rest", Reference: "trades",
		Evidence: verified, Fills: fills}, hedge.Applied)
	// Redelivery through the other channel and client retries must not
	// duplicate either journal or the commission.
	notice := binanceTradeNotice(t, api, verified, fills[0])
	reported(t, d.b, hedge.Report{Intent: r.Intent, Channel: hedge.Push, Actor: "stream", Reference: "message",
		Sequence: 1, Evidence: notice.Summary, Fills: []venue.Fill{*notice.Last}}, hedge.Duplicate)
	replay := buyer(buy).Receipt
	if !replay.Replay {
		t.Fatal("missing original client replay")
	}
	replay.Replay = false
	found := buyer(desk.Input{Task: desk.Lookup, Reference: intent.ClientOrderID}).Receipt
	if !reflect.DeepEqual(customer, replay) || !reflect.DeepEqual(customer, found) || sim.Stats().Sends != 1 || sim.Stats().Writes != 1 {
		t.Fatal("different receipt or repeated hedge", replay, found, sim.Stats())
	}
	// The signed account read includes the actual USDT commission. Compare
	// both balances to the booked venue subledger after redelivery.
	wallet, err := api.ObserveAccount(ctx)
	requireOK(t, err)
	expect(t, d.b, `(SELECT array_agg(kind ORDER BY ticket)=ARRAY['NEW','LOOKUP','LOOKUP','FILLS','BALANCE'] AND
	  count(*) FILTER(WHERE reference=$1 AND kind='NEW')=1 FROM venue_rest_calls)
	  AND (SELECT live_ticket=0 AND raw_left=0 AND weight_left=0 FROM venue_windows)
	  AND (SELECT orders_left=0 FROM venue_window_accounts)`, r.Intent.ClientID())
	if wallet.Account != "windowed:income:desk" || wallet.Venue != verified.Order.Key.Venue || len(wallet.Balances) != 2 {
		t.Fatal(wallet)
	}
	for i, want := range []struct{ asset, balance string }{{"BTC", "10.2"}, {"USDT", "985997.2"}} {
		got := wallet.Balances[i]
		if got.Asset != want.asset || got.Available.String() != want.balance || got.Frozen.Sign() != 0 {
			t.Fatal(got)
		}
		expect(t, d.b, `(SELECT balance=$1::text::numeric FROM ledger_accounts WHERE account_key='test-stock'
 AND category='VENUE' AND owner_key=$2 AND subaccount=$3 AND currency=$4)`, want.balance, wallet.Venue, wallet.Account, got.Asset)
	}
	riskCheck(t, d.b, btcRisk, "0", "0", "14")
	assertPending(t, d.b, btcRisk, "0", "0")
	k := settlement.Key{Entity: s.Entity, Institution: s.Institution}
	requireOK(t, d.b.QueryRow(ctx, `SELECT o.id FROM obligations o JOIN journals j ON (j.entity_id,j.id)=(o.entity_id,o.journal_id)
 WHERE o.client_order_id=$1 AND 'O'||o.trade_id=$2 AND j.event_kind='CLIENT_TRADE' AND j.reference=o.trade_id::text`,
		intent.ClientOrderID, customer.OrderID).Scan(&k.ObligationID))
	state := settledState(t, d, k, 0, "WAIT_RECEIPT", "14014", "0.2")
	if state.ReceiveCurrency != "USDT" || state.PayCurrency != "BTC" || state.Released || state.OriginalNotional != "14014" || state.CapacityCurrency != "USD" {
		t.Fatal(state)
	}
	expect(t, d.b, `(SELECT count(*)=1 FROM customer_trades) AND (SELECT count(*)=1 FROM order_receipts)
 AND (SELECT count(*)=1 FROM obligations) AND (SELECT used=14014 FROM capacity_usage)
 AND (SELECT count(*)=1 AND sum(amount)=14014 FROM capacity_holds)
 AND (SELECT held=0 AND spent=14002.8 FROM hedge_holds)
 AND (SELECT count(*)=1 AND bool_and(trade_id=$1 AND fee=quantity*price*0.0002 AND asset='USDT')
 FROM venue_fills v JOIN hedge_fill_costs c ON (v.entity_id,v.id)=(c.entity_id,c.fill_id))
 AND (SELECT p.net=0 AND p.realized=14 AND f.total=2.8 AND p.realized-f.total=11.2
 FROM positions p JOIN position_fees f USING(entity_id,instrument) WHERE f.fee_currency='USDT')`, fills[0].TradeID)
	checkIncomeLedger(t, d)
}

func checkIncomeLedger(t *testing.T, d *database) {
	t.Helper()
	trial, err := postgres.New(d.b).TrialBalance(t.Context(), "issuer")
	requireOK(t, err)
	if !trial.Balanced {
		t.Fatal(trial)
	}
	expect(t, d.b, `(WITH actual AS (
 SELECT j.event_kind,e.account_key,e.currency,e.side,e.amount FROM entries e
 JOIN journals j ON (j.entity_id,j.id)=(e.entity_id,e.journal_id) WHERE j.event_kind<>'OPENING'
 ) SELECT count(*)=10 AND NOT EXISTS (
 VALUES ('CLIENT_TRADE','desk','BTC','D',0.2), ('CLIENT_TRADE','settle','BTC','C',0.2),
        ('CLIENT_TRADE','settle','USDT','D',14014), ('CLIENT_TRADE','desk','USDT','C',14014),
        ('VENUE_FILL','test-stock','BTC','D',0.2), ('VENUE_FILL','desk','BTC','C',0.2),
        ('VENUE_FILL','desk','USDT','D',14000), ('VENUE_FILL','test-stock','USDT','C',14000),
        ('VENUE_FILL','expense','USDT','D',2.8), ('VENUE_FILL','test-stock','USDT','C',2.8)
 EXCEPT ALL SELECT * FROM actual) FROM actual)
 AND (SELECT count(*)=2 FROM journals WHERE event_kind<>'OPENING')
 AND (SELECT balance=0 FROM ledger_accounts WHERE account_key='desk' AND currency='BTC')
 AND (SELECT -d.balance=14 AND e.balance=2.8 AND -d.balance-e.balance=11.2 FROM ledger_accounts d
 JOIN ledger_accounts e USING(entity_id,currency) WHERE d.account_key='desk' AND e.account_key='expense' AND d.currency='USDT')`)
}
