//go:build integration

package integration

import (
	"crypto/rand"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Establish one managed account directory, budget, venue stock and execution
// epoch. The only position in this schema will come from the customer order.
func lifecycleSetup(t *testing.T) (*paymentBench, orders.Scope, postgres.ClientAccounts, string) {
	t.Helper()
	d := registrySchema(t)
	extendSchema(t, d, "00029_ops_movements")
	_, down := extendSchema(t, d, "00030_policy_board")
	k, err := registry.NewProtector("local", []byte("0123456789abcdef0123456789abcdef"))
	requireOK(t, err)
	v := boardDirectory(t, d, k)
	client := clientImport("client")
	client.Assets = []string{"BTC", "USDT"}
	var accounts postgres.ClientAccounts
	apply(t.Context(), d.a, importClient(client, &accounts)).check(t, nil, false)
	s, _ := configureOrderClient(t, d, accounts.Settlement)
	b := enrollBoardRules(t, v, s, down)
	for _, name := range []string{"00031_ops_recon", "00032_ops_ledger", "00033_ops_payments", "00034_recon_exchange", "00044_hedge_endings"} {
		extendSchema(t, d, name)
	}
	explainTrades(t, d)
	b.approval.Sources[0].FeeRate = "0.001"
	requireOK(t, b.importPolicy(t, b.approval))
	for _, chain := range []string{"BITCOIN", "ETHEREUM"} {
		v.save(t, registry.DictionaryChange{Edit: regEdit("add-chain-" + chain), Kind: "CHANNEL", Code: chain, Name: chain, ChannelType: "CHAIN"})
	}
	target := registry.RecipientChange{Edit: regEdit("destination"), ID: "wallet", OwnerKind: "CUSTOMER", Party: "client",
		Currency: "BTC", Channel: "BITCOIN", Network: "BITCOIN", Address: "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4"}
	v.save(t, target)
	ref, err := registry.TargetProof(s.Entity, nil, target)
	requireOK(t, err)
	// Only receipt and beneficiary reads are needed from the registry
	// after setup. Do not give the cashier the setup operator's edit grants.
	v.op.Grants = []string{"REGISTRY_READ", "BENEFICIARY_READ", "JOURNAL_READ"}
	return &paymentBench{registryBench: v}, s, accounts, ref
}

func lifecycleBuyer(t *testing.T, d *database, s orders.Scope) func(desk.Input) desk.Output {
	t.Helper()
	buyer := consoleClient()
	buyer.Role = id.Customer
	run := lifecycleActor(t, d, &s, buyer)
	return func(in desk.Input) desk.Output {
		t.Helper()
		out, err := run(in)
		requireOK(t, err)
		return out
	}
}

// Every call reads the scope again, as a restarted site reads its switches.
func lifecycleActor(t *testing.T, d *database, s *orders.Scope, p id.Profile) func(desk.Input) (desk.Output, error) {
	t.Helper()
	user := consoleSubject(t, d, p, true)
	ticket := user.login(t)
	trading := postgres.Desk{Trading: postgres.New(d.a), Control: postgres.New(d.b), Snapshot: func(entity string) desk.Inputs {
		if entity != s.Entity {
			return desk.Inputs{}
		}
		return desk.Inputs{Live: s.Live, Observations: s.Observations, Controls: s.Controls, BrokerLimits: s.BrokerLimits, DepositOnly: s.DepositOnly}
	}}
	return func(in desk.Input) (desk.Output, error) {
		if in.Task != desk.Halt && in.Task != desk.Inspect && in.Task != desk.Control {
			in.Target = "client"
		}
		r := user.request
		r.RequestID = rand.Text()
		return trading.Run(t.Context(), r, user.Rules, ticket, in)
	}
}

// The local matching engine has zero fees. Model a separate synthetic
// commission notice for the first fill, identically on every delivery.
func lifecycleFee(t *testing.T, fill venue.Fill) venue.Fill {
	t.Helper()
	if fill.Fee.Sign() != 0 || fill.FeeAsset != "USDT" || fill.Price.String() != "100" || fill.Quantity.String() != "0.08" {
		t.Fatal("first commission sample requires a 0.08 BTC match at 100")
	}
	fill.Fee = units(t, "0.008")
	return fill
}

func lifecycleDispatch(t *testing.T, d *database, req postgres.HedgeRequest, order orders.Receipt) (*simvenue.Simulator, func() hedge.Report) {
	t.Helper()
	ctx := t.Context()
	control := postgres.New(d.b)
	wakes, err := control.DueRisk(ctx, btcRisk.Entity, risk.TradingDesk, orderClock(t, d), postgres.RiskWake{}, 2)
	requireOK(t, err)
	if len(wakes) != 1 || wakes[0].Key != btcRisk || !wakes[0].At.Equal(order.FilledAt) {
		t.Fatal("expected the immediate wake of the customer fill")
	}
	gate := hedge.NewGate(btcRisk.Entity, "spot-1", "session-1")
	requireOK(t, gate.Sync(ctx, control))
	var plan postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(req, &plan)).check(t, nil, false)
	if plan.ID <= 0 || plan.Decision.Sendable.String() != "0.2" {
		t.Fatal("managed hedge failed to reserve the full short position")
	}
	cfg := simvenue.Fixture(67)
	cfg.Venue, cfg.Account, cfg.Mode, cfg.EmptyLookups = "alpha", "demo", simvenue.PartialDisconnect, 1
	cfg.Start, cfg.Now, cfg.FillStep = time.Now(), time.Now, req.Routes[0].Rules.Quantity.Step
	cfg.BaseBalance, cfg.QuoteBalance = units(t, "2"), units(t, "200000")
	cfg.Book.Bids = []venue.Level{{Price: req.Risk.Bid, Quantity: units(t, "1000000")}}
	cfg.Book.Asks = []venue.Level{{Price: req.Risk.Ask, Quantity: units(t, "1")}}
	sim, err := simvenue.New(cfg)
	requireOK(t, err)
	sender := gate.Bind(control.CheckHedgeWrite, dispatchFixture(d.a, req, sim).Claim, sim, time.Now)
	sent, err := sender.Dispatch(ctx, req.Intent)
	if !errors.Is(err, venue.ErrUnknown) || sent.Order.Key.ClientID != req.Intent.ClientID() || sent.Order.Side != venue.Buy ||
		sent.Order.Quantity.String() != "0.2" || sent.Order.Limit.String() != "100" {
		t.Fatal("expected one lost response to the reserved buy")
	}
	sim.Reconnect()
	route := rWithClock(req)
	if _, _, err := route.Recover(ctx, sim, sent.Order); !errors.Is(err, venue.ErrUnknown) {
		t.Fatal("first query should be inconclusive")
	}
	assertPending(t, d.b, btcRisk, "0.2", "0")
	lifecycleProbe(t, d, sent.Order.Key.ClientID, true)
	expect(t, d.b, `(SELECT state='SENDING' AND client_order_id=$1 AND filled=0 FROM venue_orders)
 AND (SELECT original=20.02 AND held=original AND spent=0 FROM hedge_holds)
 AND NOT EXISTS(SELECT FROM venue_fills) AND (SELECT net=-0.2 FROM positions)`, sent.Order.Key.ClientID)
	return sim, func() hedge.Report {
		t.Helper()
		e, fills, err := route.Recover(ctx, sim, sent.Order)
		requireOK(t, err)
		if len(fills) != 1 || e.Filled.String() != "0.08" || fills[0].At.Before(order.FilledAt) {
			t.Fatal("unexpected original-order history")
		}
		fills[0] = lifecycleFee(t, fills[0])
		return hedge.Report{Intent: req.Intent, Channel: hedge.Query, Actor: "receiver", Reference: "lookup", Evidence: e, Fills: fills}
	}
}

// A direct lookup can succeed even when a restarted worker has lost its job.
// Read the persisted queue from a new store, including the original order key.
func lifecycleProbe(t *testing.T, d *database, clientID string, open bool) {
	t.Helper()
	active, err := postgres.New(d.b).HasOpenProbes(t.Context(), demoDesk(btcRisk.Entity))
	requireOK(t, err)
	if active != open {
		t.Fatalf("wrong persisted recovery state: open=%v", active)
	}
	expect(t, d.b, `(SELECT count(*)=1 AND bool_and(o.client_order_id=$1 AND q.closed=$2)
	FROM hedge_recovery_queue q JOIN venue_orders o ON (o.entity_id,o.id)=(q.entity_id,q.order_id))`, clientID, !open)
}

// Cancellation must wake the remaining short position even after settlement.
// Exercise the actual reservation path, deliberately rolling back before any
// send, so this check never commits a second plan or consumes another slot.
func lifecycleResidual(t *testing.T, d *database, req postgres.HedgeRequest) {
	t.Helper()
	ctx := t.Context()
	store := postgres.New(d.b)
	wakes, err := store.DueRisk(ctx, btcRisk.Entity, risk.TradingDesk, orderClock(t, d), postgres.RiskWake{}, 2)
	requireOK(t, err)
	if len(wakes) != 1 || wakes[0].Key != btcRisk {
		t.Fatal("canceled remainder did not wake the original instrument")
	}
	req.Intent.Trigger = "after-cancel"
	rollback := errors.New("discard provisional reservation")
	err = store.WithinFacts(ctx, func(f *postgres.Facts) error {
		plan, err := f.ReserveHedge(ctx, req)
		if err != nil {
			return err
		}
		if plan.ID <= 0 || plan.Replay || plan.Decision.Sendable.String() != "0.12" {
			return errors.New("only the remaining 0.12 BTC should be sendable")
		}
		pending, err := f.PendingHedges(ctx, btcRisk)
		if err != nil {
			return err
		}
		if pending.Buy.String() != "0.12" || pending.Sell.Sign() != 0 {
			return errors.New("wrong provisional hedge quantity")
		}
		return rollback
	})
	if err != rollback {
		t.Fatalf("residual reservation or rollback failed: %v", err)
	}
	assertPending(t, d.b, btcRisk, "0", "0")
}

func lifecycleCash(t *testing.T, d *paymentBench, run financeConsole, counter, targetRef string) (mv.Command, ops.Receipt) {
	t.Helper()
	leg := mv.Leg{ExternalID: "alpha-demo", ExternalVersion: "1", LegID: "in", Proof: "verified-in", Source: "user-credit",
		Currency: "USDT", Channel: "ETHEREUM", Amount: "20.05", Reference: strings.Repeat("a", 64)}
	kind := "RECEIPT"
	if targetRef != "" {
		kind = "DELIVERY"
		leg.LegID, leg.Proof, leg.Source, leg.RecipientID, leg.RecipientVersion = "out", "verified-out", "", "wallet", "1"
		leg.Currency, leg.Channel, leg.Amount, leg.Reference = "BTC", "BITCOIN", "-0.2", strings.Repeat("b", 64)
	}
	leg.Network = leg.Channel
	requireOK(t, d.a.QueryRow(t.Context(), `SELECT account_key FROM registry_bindings
 WHERE entity_id='issuer' AND external_id=$1 AND currency=$2`, leg.ExternalID, leg.Currency).Scan(&leg.LedgerKey))
	if leg.LedgerKey != "inventory" {
		t.Fatal("customer cash and venue fill must use the same venue account")
	}
	c := mv.Command{OperationID: "book-" + leg.LegID, Kind: kind, Party: "client", Reason: "confirmed on chain", Legs: []mv.Leg{leg}}
	v := mv.Verification{Entity: "issuer", Kind: kind, Party: c.Party, Verifier: "auditor",
		Legs: []mv.Evidence{{Leg: leg, Counter: counter, TargetRef: targetRef, OccurredAt: d.paymentAt(t)}}}
	posted, receipt := obPost(t, d, run, c, v)
	if receipt.Journal == nil || receipt.Journal.Source != leg.Proof {
		t.Fatal("expected an allocatable customer journal for this proof")
	}
	return posted, receipt
}

// Assert the stock actually available to another hedge, independently of
// the ledger balance and of the risk screen's signed net currency amount.
func lifecycleStock(t *testing.T, d *database, btc, usdt string) {
	t.Helper()
	for asset, n := range map[string]string{"BTC": btc, "USDT": usdt} {
		stock, err := db.New(d.b).HedgeFreeStock(t.Context(), db.HedgeFreeStockParams{
			Entity: "issuer", Venue: "alpha", Account: "demo", Asset: asset, LedgerKey: "inventory", AtUs: orderClock(t, d).UnixMicro(),
		})
		requireOK(t, err)
		if stock.Free != n {
			t.Fatalf("spendable %s %s, want %s", asset, stock.Free, n)
		}
	}
}

func TestLifecycleFundsAndHedge(t *testing.T) {
	lifecycleFundsAndHedge(t, venue.Canceled, nil)
}

func TestLifecycleLateFillAndRecon(t *testing.T) {
	lifecycleFundsAndHedge(t, venue.Filled, nil)
}

// With a switch, institution credit goes off while the external order is
// unknown and the customer still owes everything. The remaining path and all
// of its assertions stay the same.
func lifecycleFundsAndHedge(t *testing.T, terminal venue.State, off *creditOff) {
	p, scope, accounts, wallet := lifecycleSetup(t)
	d, ctx := p.database, t.Context()
	if off != nil {
		p.op.Grants = append(p.op.Grants, "HALT")
	}
	zone, err := time.LoadLocation("Asia/Hong_Kong")
	requireOK(t, err)
	if terminal == venue.Filled {
		p.op.Grants = append(p.op.Grants, board.Verify)
		lifecycleScope(t, d, zone)
	}
	var cuts []lifecycleCut
	checkpoint := func(ref string) {
		t.Helper()
		if terminal == venue.Filled {
			c := capture(t, d, recon.Capture{Entity: scope.Entity, Reference: ref, Actor: "collector", Owner: "finance", Zone: zone.String()})
			cuts = append(cuts, lifecycleCut{c, lifecycleDigest(t, d, c)})
		}
	}
	client, run := lifecycleBuyer(t, d, scope), paymentConsole(t, p)
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	publishOrderBook(t, d, key, scope.Live[key], 2, "99.9", [2]string{"100", "1"})
	q := client(desk.Input{Task: desk.Quote, Quote: orders.Request{Pair: key.Pair, Side: "BUY", Quantity: "0.2"}}).Quote
	buy := desk.Input{Task: desk.Place, Intent: orders.Intent{ClientOrderID: "life-buy", QuoteID: q.QuoteID, Quantity: "0.2", SeenPrice: "100.21"}}
	order := client(buy).Receipt
	if q.QuoteID == "" || order.ClientOrderID != buy.Intent.ClientOrderID || order.QuoteID != q.QuoteID || order.Side != "BUY" || order.Quantity != "0.2" ||
		order.Price != "100.21" || order.Amount != "20.05" || order.Replay || order.Mismatch {
		t.Fatal("unexpected customer execution")
	}
	trace := func(ref string) ops.Trace {
		t.Helper()
		tr := run.get(t, ops.Query{Resource: "traces", ID: ref}).(ops.Trace)
		if tr.OrderID != order.OrderID || tr.QuoteID != order.QuoteID || tr.Party != "client" || tr.Pair != key.Pair ||
			tr.Side != order.Side || tr.Price != order.Price || tr.Quantity != order.Quantity || tr.Amount != order.Amount || tr.ObligationID == "" || len(tr.Legs) != 1 {
			t.Fatal("trace is not the original customer execution")
		}
		return tr
	}
	obligation := trace(order.OrderID).ObligationID
	check := func(state, used, due, owed string) ops.Obligation {
		t.Helper()
		o := run.get(t, ops.Query{Resource: "obligations", ID: obligation}).(ops.Obligation)
		c := run.get(t, ops.Query{Resource: "capacity", ID: "client"}).(ops.PartyCapacity)
		// The live daily counter follows the read's business day. The
		// original day's consumed amount is asserted in lifecycleBooks.
		asOf, err := time.Parse(time.RFC3339Nano, c.AsOf)
		requireOK(t, err)
		daily := "20.05"
		if asOf.In(zone).Format(time.DateOnly) != order.FilledAt.In(zone).Format(time.DateOnly) {
			daily = "0"
		}
		// Credit consumption is valued in USD. USDT is the payment
		// asset, even though the approved fixture marks it at parity.
		if c.Mode != "CREDIT" || c.Asset != "USD" {
			t.Fatalf("expected credit in USD, got %s in %s", c.Mode, c.Asset)
		}
		available := "199979.95"
		if used == "0" {
			available = "200000"
		}
		if c.Capacity.Status != "READY" || c.Capacity.Limit != "200000" || c.Capacity.Available != available || c.Capacity.Gap != "0" {
			t.Fatalf("wrong client credit available at %s: %s", state, c.Capacity.Available)
		}
		if o.ID != obligation || o.Party != c.Party || c.Party != "client" || o.State != state || o.Reserve != "20.05" ||
			o.Incoming.Asset != "USDT" || o.Incoming.Requested != "20.05" || o.Incoming.Open != due ||
			o.Outgoing.Asset != "BTC" || o.Outgoing.Requested != "0.2" || o.Outgoing.Open != owed ||
			c.Capacity.Used != used || c.Capacity.Daily != daily {
			t.Fatalf("want %s, observed %s, open %s/%s, used %s, daily %s", state, o.State, o.Incoming.Open, o.Outgoing.Open, c.Capacity.Used, c.Capacity.Daily)
		}
		return o
	}
	check("RECEIVABLE", "20.05", "20.05", "0.2")
	initial := riskCurrencies(t, d, scope.Entity)
	initial.check(t, "BTC", "1.8", "", "2", "", "")
	initial.check(t, "USDT", "200020.05", "", "200000", "", "")
	req := hedgeContract(t, btcRisk, scope.Live[key])
	req.Intent.Trigger = order.ClientOrderID
	req.Routes[0].Revision = 1
	req.Risk.Bid, req.Risk.Ask = units(t, "99.9"), units(t, "100")
	sim, observe := lifecycleDispatch(t, d, req, order)
	off.begin(t, d, &scope, order)
	lifecycleStock(t, d, "2", "199979.98")
	report := observe()
	// Before the two independent cash transfers the simulator reflects
	// principal only. The fee notice and remaining fee cap are separate.
	balances, err := sim.Balances(ctx)
	requireOK(t, err)
	if len(balances) != 2 || balances[0].Asset != "BTC" || balances[0].Available.String() != "2.08" || balances[0].Frozen.Sign() != 0 ||
		balances[1].Asset != "USDT" || balances[1].Available.String() != "199980" || balances[1].Frozen.String() != "12" {
		t.Fatal("unexpected principal or frozen balance on the original venue")
	}
	external := externalID(t, d)
	review := ops.Query{Resource: "review", ID: external}
	prior := run.get(t, review).(ops.ReviewCase)
	if report.Evidence.State != venue.Partial || prior.ClientID != report.ClientID() || prior.State != "UNVERIFIED" ||
		prior.Held != "0.2" || prior.Confirmed != "0" || prior.Proof != "" {
		t.Fatal("unconfirmed partial response released the hold")
	}
	approve := ops.Review{OperationID: "verify-life", ExternalID: external, ExpectedVersion: prior.Revision, Proof: "life-proof", Reason: "checked original order"}
	obCashDenied(t, run, approve, "EVIDENCE_MISMATCH")
	apply(ctx, d.a, importExternal(external, "independent", approve.Proof, report)).check(t, nil, false)
	waiting := run.get(t, review).(ops.ReviewCase)
	fill := report.Fills[0]
	if waiting.Proof != approve.Proof || waiting.Preview == nil || waiting.Preview.RemoteID != report.Evidence.OrderID ||
		len(waiting.Preview.Fills) != 1 || waiting.Preview.Fills[0].FillID != fill.TradeID ||
		waiting.Preview.Fills[0].Fee != "0.008" || waiting.Preview.Fills[0].FeeAsset != "USDT" ||
		waiting.Preview.Fills[0].Comparison != "NEW" || waiting.Held != "0.2" || len(waiting.Fills) != 0 {
		t.Fatal("the independent proof must be visible but not booked")
	}
	expect(t, d.b, "NOT EXISTS(SELECT FROM venue_fills) AND NOT EXISTS(SELECT FROM journals WHERE event_kind='VENUE_FILL')")
	verified := run.write(t, approve).(ops.Receipt)
	if verified.Status != "APPLIED" || verified.Current.(ops.ReviewCase).Held != "0.12" {
		t.Fatal("operator did not confirm the partial fill")
	}
	partial := func(btc, usdt, freeBTC string) {
		t.Helper()
		assertPending(t, d.b, btcRisk, "0.12", "0")
		lifecycleStock(t, d, freeBTC, "199979.98")
		expect(t, d.b, `(SELECT state='PARTIAL' AND filled=0.08 AND in_flight=0.12 FROM venue_orders)
 AND (SELECT held=12.012 AND spent=8.008 FROM hedge_holds)
 AND (SELECT net=-0.12 AND revision=2 FROM positions)
 AND (SELECT count(*)=1 FROM journals WHERE event_kind='VENUE_FILL')`)
		rows := riskCurrencies(t, d, scope.Entity)
		rows.check(t, "BTC", "1.88", "", btc, "", "")
		rows.check(t, "USDT", "200012.042", "", usdt, "", "")
	}
	check("RECEIVABLE", "20.05", "20.05", "0.2")
	partial("2.08", "199991.992", "2")
	lifecycleProbe(t, d, report.ClientID(), true)
	checkpoint("before-receipt")
	in, received := lifecycleCash(t, p, run, accounts.Unallocated, "")
	collect := opsClaim(check("RECEIVABLE", "20.05", "20.05", "0.2"), *received.Journal, "collect-life", order.Amount)
	collected := run.write(t, collect).(ops.Receipt)
	check("DELIVERY", "20.05", "0", "0.2")
	partial("2.08", "200012.042", "2")
	checkpoint("collected")
	out, paid := lifecycleCash(t, p, run, accounts.Unallocated, wallet)
	deliver := opsClaim(check("DELIVERY", "20.05", "0", "0.2"), *paid.Journal, "deliver-life", order.Quantity)
	partial("1.88", "200012.042", "1.88")
	delivered := run.write(t, deliver).(ops.Receipt)
	check("CLOSED", "0", "0", "0")
	partial("1.88", "200012.042", "1.88")
	off.refuse(t)
	checkpoint("delivered")
	req.Intent.Trigger = "while-pending"
	var blocked postgres.HedgeResult
	requireOK(t, apply(ctx, d.b, reserveHedge(req, &blocked)).err)
	if blocked.ID != 0 || blocked.Decision.Sendable.Sign() != 0 || blocked.Reason != "PENDING" {
		t.Fatal("closing a customer obligation made the held quantity sendable")
	}

	// A verified correction cannot erase an allocated source. Replay the
	// actual customer and operator commands after both allocations.
	undo := ops.Reversal{OperationID: "undo-life", JournalID: received.Journal.ID, Proof: "verified-undo", ExpectedVersion: "1", Reason: "correction"}
	apply(ctx, d.a, paymentApproval(undo.JournalID, undo.Proof)).check(t, nil, false)
	obCashDenied(t, run, undo, "VERSION_CONFLICT")
	for _, item := range []struct {
		command ops.Command
		receipt ops.Receipt
	}{{approve, verified}, {in, received}, {collect, collected}, {out, paid}, {deliver, delivered}} {
		samePayment(t, item.receipt, run.write(t, item.command).(ops.Receipt))
		samePayment(t, item.receipt, run.get(t, ops.Query{Resource: "operations", ID: item.command.CommandID()}).(ops.Receipt))
	}
	replayed := client(buy).Receipt
	if !replayed.Replay || replayed.Mismatch {
		t.Fatal("customer replay lost the original receipt")
	}
	replayed.Replay = false
	if !reflect.DeepEqual(order, replayed) || !reflect.DeepEqual(order, client(desk.Input{Task: desk.Lookup, Reference: order.ClientOrderID}).Receipt) {
		t.Fatal("original customer order changed after settlement")
	}
	raw, err := sim.Redeliver(fill.Key, fill.TradeID)
	requireOK(t, err)
	late := report
	late.Channel, late.Sequence, late.Reference = hedge.Push, 1, "late-push"
	late.Fills = []venue.Fill{lifecycleFee(t, raw)}
	if late.Fills[0] != fill {
		t.Fatal("late delivery changed the original fill")
	}
	reported(t, d.b, late, hedge.Duplicate)
	partial("1.88", "200012.042", "1.88")

	var final hedge.Report
	state, confirmed, released := "CANCELLED", "0.08", "0.12"
	if terminal == venue.Filled {
		final = lifecycleComplete(t, d, req, sim, report, func() {
			check("CLOSED", "0", "0", "0")
			partial("1.88", "200012.042", "1.88")
		})
		checkpoint("filled")
		state, confirmed, released = "FILLED", "0.2", "0"
	} else {
		// Cancellation at the simulator alone has no authority to release a
		// local reservation. Confirm the original number with its full history.
		_, err = sim.Cancel(ctx, fill.Key)
		requireOK(t, err)
		partial("1.88", "200012.042", "1.88")
		lifecycleProbe(t, d, report.ClientID(), true)
		final = observe()
		if final.Evidence.State != venue.Canceled || final.Evidence.OrderID != report.Evidence.OrderID || final.Fills[0] != fill {
			t.Fatal("cancellation did not preserve the original match")
		}
		reported(t, d.a, final, hedge.Applied)
		lifecycleProbe(t, d, report.ClientID(), false)
		reported(t, d.b, observe(), hedge.Duplicate)
		lifecycleProbe(t, d, report.ClientID(), false)
		if sim.Stats() != (simvenue.Stats{Sends: 1, Writes: 1, Lookups: 4, FillQueries: 3, Cancels: 1}) {
			t.Fatal(sim.Stats())
		}
		assertPending(t, d.b, btcRisk, "0", "0")
		lifecycleResidual(t, d, req)
		lifecycleStock(t, d, "1.88", "199991.992")
	}
	closed := check("CLOSED", "0", "0", "0")
	current := run.get(t, review).(ops.ReviewCase)
	if current.ExternalID != external || current.ClientID != report.ClientID() || current.Pair != order.Pair ||
		current.State != state || current.Venue != "alpha" || current.Account != "demo" || current.Side != "BUY" ||
		current.Requested != "0.2" || current.Held != "0" || current.Released != released || current.Confirmed != confirmed ||
		len(current.Fills) != len(final.Fills) || current.Fills[0].Proof != approve.Proof || current.Fills[0].FillID != fill.TradeID ||
		current.Fills[0].Quantity != "0.08" || current.Fills[0].Price != "100" {
		t.Fatal("terminal review lost the confirmed fill")
	}
	refs := []string{external, fill.TradeID, received.Journal.ID, paid.Journal.ID}
	if terminal == venue.Filled {
		tail := current.Fills[1]
		if tail.FillID != final.Fills[1].TradeID || tail.Proof != final.Reference || tail.Quantity != "0.12" || tail.Price != "100" {
			t.Fatal("late fill is missing or attributed to the first proof")
		}
		refs = append(refs, tail.FillID)
	}
	verifyLinks := lifecycleLinks(t, d, accounts, order, closed, final.Fills, collect, deliver)
	for _, ref := range refs {
		tr := trace(ref)
		if tr.ObligationID != obligation || len(tr.Legs[0].External) != 1 {
			t.Fatal("incomplete statement of customer, venue and settlement facts")
		}
		verifyLinks(tr)
		h := tr.Legs[0].External[0]
		if h.ID != external || h.State != current.State || h.Venue != current.Venue || h.Side != current.Side ||
			h.Requested != current.Requested || h.Confirmed != current.Confirmed || h.Held != current.Held ||
			!slices.Equal(h.Fills, current.Fills) {
			t.Fatal("trace lost the confirmed venue fill")
		}
	}
	lifecycleBooks(t, d, accounts, order, closed, final)
	off.halt(t, run, req, sim)
	if terminal == venue.Filled {
		lifecycleReconcile(t, d, run, order, closed, cuts, report, final)
	}
}

// Derive the public identifiers from the underlying facts, independently
// of the trace query. The receipt journal and its allocation are distinct
// entries which both point back to the same original cash voucher.
func lifecycleLinks(t *testing.T, d *database, accounts postgres.ClientAccounts, order orders.Receipt, closed ops.Obligation, fills []venue.Fill, collect, deliver ops.Allocation) func(ops.Trace) {
	t.Helper()
	if closed.AllocationOnly || closed.NextCursor != "" || len(closed.Sources) != 2 || len(closed.Allocations) != 2 {
		t.Fatal("incomplete settlement history")
	}
	assignment := func(cmd ops.Allocation, action, direction, asset string) string {
		t.Helper()
		var journal string
		requireOK(t, d.b.QueryRow(t.Context(), `SELECT 'J-'||a.journal_id
 FROM settlement_actions a JOIN cash_evidence e ON (e.entity_id,e.id)=(a.entity_id,a.evidence_id)
 WHERE a.entity_id='issuer' AND a.institution_id='client' AND a.actor='finance'
 AND 'S-'||a.obligation_id=$1 AND 'J-CASH-'||e.journal_id=$2 AND a.action=$3
 AND e.currency=$4 AND e.amount=a.delta AND a.delta=$5::text::numeric`,
			closed.ID, cmd.Journal, action, asset, cmd.Amount).Scan(&journal))
		if !slices.Contains(closed.Allocations, ops.Assigned{OperationID: cmd.OperationID, Source: cmd.Source, Journal: journal, Amount: cmd.Amount}) ||
			!slices.ContainsFunc(closed.Sources, func(src ops.Source) bool {
				return src.ID == cmd.Source && src.Proof == cmd.Source && src.Journal == cmd.Journal &&
					src.Account == "inventory" && src.Asset == asset && src.Direction == direction && src.Amount == cmd.Amount &&
					src.Remaining == "0" && src.Maximum == "0" && src.Correction == ""
			}) {
			t.Fatal("wrong allocated source, journal or remaining balance", action)
		}
		return journal
	}
	collected := assignment(collect, "RECEIVE", "IN", "USDT")
	delivered := assignment(deliver, "DELIVER", "OUT", "BTC")
	var trade string
	requireOK(t, d.b.QueryRow(t.Context(), `SELECT 'J-'||journal_id FROM obligations
 WHERE entity_id='issuer' AND 'S-'||id=$1 AND 'O'||trade_id=$2`, closed.ID, order.OrderID).Scan(&trade))
	cashIn := "J-" + strings.TrimPrefix(collect.Journal, "J-CASH-")
	cashOut := "J-" + strings.TrimPrefix(deliver.Journal, "J-CASH-")
	want := []ops.Entry{
		{ID: trade, Source: order.OrderID, Asset: "USDT", Amount: "20.05", Debit: accounts.Settlement, Credit: "desk"},
		{ID: trade + "-3", Source: order.OrderID, Asset: "BTC", Amount: "0.2", Debit: "desk", Credit: accounts.Settlement},
		{ID: cashIn, Source: collect.Journal, Asset: "USDT", Amount: "20.05", Debit: "inventory", Credit: accounts.Unallocated},
		{ID: collected, Source: collect.Journal, Asset: "USDT", Amount: "20.05", Debit: accounts.Unallocated, Credit: accounts.Settlement},
		{ID: cashOut, Source: deliver.Journal, Asset: "BTC", Amount: "0.2", Debit: accounts.Unallocated, Credit: "inventory"},
		{ID: delivered, Source: deliver.Journal, Asset: "BTC", Amount: "0.2", Debit: accounts.Settlement, Credit: accounts.Unallocated},
	}
	proofs := []ops.Voucher{
		{ID: collect.Journal, Source: closed.ID, Asset: "USDT", Amount: "20.05"},
		{ID: deliver.Journal, Source: closed.ID, Asset: "BTC", Amount: "0.2"},
	}
	for _, fill := range fills {
		var execution, voucher string
		requireOK(t, d.b.QueryRow(t.Context(), `SELECT 'J-'||p.journal_id,'V-'||f.id
 FROM venue_fills f JOIN position_events p ON (p.entity_id,p.venue_fill_id)=(f.entity_id,f.id)
 WHERE f.entity_id='issuer' AND f.venue=$1 AND f.venue_account=$2 AND f.pair=$3 AND f.trade_id=$4`,
			fill.Key.Venue, fill.Key.Account, fill.Key.Pair, fill.TradeID).Scan(&execution, &voucher))
		principal, err := fill.Quantity.Mul(fill.Price)
		requireOK(t, err)
		want = append(want,
			ops.Entry{ID: execution, Source: fill.TradeID, Asset: "BTC", Amount: fill.Quantity.String(), Debit: "inventory", Credit: "desk"},
			ops.Entry{ID: execution + "-3", Source: fill.TradeID, Asset: "USDT", Amount: principal.String(), Debit: "desk", Credit: "inventory"},
			ops.Entry{ID: execution + "-5", Source: fill.TradeID, Asset: "USDT", Amount: fill.Fee.String(), Debit: "expense", Credit: "inventory"})
		proofs = append(proofs, ops.Voucher{ID: voucher, Source: fill.TradeID, Asset: "BTC", Amount: fill.Quantity.String()})
	}
	return func(tr ops.Trace) {
		t.Helper()
		if len(tr.Entries) != len(want) || len(tr.Evidence) != len(proofs) {
			t.Fatal("incomplete or duplicate linked journals and vouchers")
		}
		for _, e := range want {
			if !slices.Contains(tr.Entries, e) {
				t.Fatal("wrong journal source, amount or accounts", e.ID)
			}
		}
		for _, v := range proofs {
			if !slices.Contains(tr.Evidence, v) {
				t.Fatal("wrong voucher origin or amount", v.ID)
			}
		}
	}
}

func lifecycleBooks(t *testing.T, d *database, accounts postgres.ClientAccounts, order orders.Receipt, closed ops.Obligation, report hedge.Report) {
	t.Helper()
	// Each execution joins the original customer order, hold, plan, venue
	// order, fee and risk event. Sharing a pair and a timestamp is insufficient.
	full := report.Evidence.State == venue.Filled
	type match struct{ proof, quantity, fee string }
	rows := []match{{"life-proof", "0.08", "0.008"}}
	if full {
		rows = append(rows, match{"lookup-final", "0.12", "0.012"})
	}
	if len(rows) != len(report.Fills) {
		t.Fatal("unexpected number of matches")
	}
	for i, row := range rows {
		expect(t, d.b, `(SELECT count(*)=1 FROM order_receipts r
 JOIN customer_trades c ON (c.entity_id,c.id)=(r.entity_id,r.trade_id)
 JOIN obligations o ON (o.entity_id,o.trade_id)=(r.entity_id,r.trade_id)
 JOIN budget_decisions b ON (b.entity_id,b.id,b.hold_id)=(o.entity_id,o.decision_id,o.hold_id)
 JOIN daily_limits dl ON (dl.entity_id,dl.business_day)=(b.entity_id,b.business_day)
 JOIN budget_currencies bc ON bc.entity_id=b.entity_id AND bc.currency='USD'
 JOIN risk_legs l ON (l.entity_id,l.event_id)=(r.entity_id,r.fill_id)
 JOIN hedge_plans p ON (p.entity_id,p.instrument,p.position_revision)=(l.entity_id,l.instrument,l.revision)
 JOIN venue_orders v ON (v.entity_id,v.plan_id)=(p.entity_id,p.id)
 JOIN venue_fills f ON (f.entity_id,f.order_id)=(v.entity_id,v.id)
 JOIN hedge_fill_costs fee ON (fee.entity_id,fee.fill_id)=(f.entity_id,f.id)
 JOIN hedge_reports a ON (a.entity_id,a.order_id)=(v.entity_id,v.id) AND a.outcome='APPLIED'
    AND a.evidence_ref=$10 AND a.remote_id=v.external_id
    AND a.booked=CASE WHEN $13::integer=2 THEN 0.08 ELSE 0.2 END
 JOIN risk_legs h ON (h.entity_id,h.event_id)=(f.entity_id,fee.risk_event_id)
 WHERE r.entity_id='issuer' AND r.institution_id='client' AND r.subject_id='client'
 AND 'O'||c.id=$1 AND c.client_order_id=$2 AND r.quote_id=$3 AND 'F'||r.fill_id=$4
 AND o.client_order_id=c.client_order_id AND 'S-'||o.id=$5 AND 'U-'||b.hold_id=$6
 AND b.notional=20.05 AND dl.consumed=20.05 AND l.quantity=-0.2 AND l.revision=1
 AND v.client_order_id=$7 AND v.external_id=$8 AND v.venue='alpha' AND v.venue_account='demo'
 AND v.state=CASE WHEN $14::boolean THEN 'FILLED' ELSE 'CANCELED' END AND v.in_flight=0 AND v.quantity=0.2
 AND v.filled=CASE WHEN $14 THEN 0.2 ELSE 0.08 END
 AND f.trade_id=$9 AND f.price=100 AND f.quantity=$11::text::numeric AND fee.asset='USDT' AND fee.fee=$12::text::numeric
 AND h.instrument=l.instrument AND h.revision=$13 AND h.quantity=f.quantity)`,
			order.OrderID, order.ClientOrderID, order.QuoteID, order.FillID, closed.ID, closed.UsageID,
			report.ClientID(), report.Evidence.OrderID, report.Fills[i].TradeID, row.proof, row.quantity, row.fee, i+2, full)
	}
	expect(t, d.b, `(SELECT count(*)=1 FROM order_receipts) AND (SELECT count(*)=1 FROM budget_decisions)
 AND (SELECT count(*)=1 FROM hedge_plans) AND (SELECT count(*)=1 FROM venue_orders) AND (SELECT count(*)=1+$1::boolean::integer FROM venue_fills)
 AND (SELECT count(*)=5 FROM ops_commands WHERE actor='finance')
 AND (SELECT held=0 AND spent=CASE WHEN $1 THEN 20.02 ELSE 8.008 END FROM hedge_holds)
 AND (SELECT count(*)=2 FROM ops_movements) AND NOT EXISTS(SELECT FROM ops_movement_reversals)
 AND (SELECT count(*)=2 AND count(*) FILTER (WHERE action='RECEIVE' AND effect='HOLD' AND delta=20.05)=1
    AND count(*) FILTER (WHERE action='DELIVER' AND effect='RELEASE' AND delta=0.2)=1 FROM settlement_actions)
 AND (SELECT count(*)=4 AND bool_and(balance=0) FROM ledger_accounts WHERE category='CLIENT')
 AND (SELECT balance=CASE WHEN $1 THEN 0.02 ELSE 0.008 END FROM ledger_accounts WHERE account_key='expense' AND currency='USDT')
 AND (SELECT count(*)=9+$1::integer FROM journals) AND (SELECT count(*)=24+6*$1::integer FROM entries)
 AND NOT EXISTS(SELECT FROM ledger_accounts GROUP BY entity_id,currency HAVING sum(balance)<>0)`, full)
	// Compare multisets so a second balanced booking, a fee folded into
	// principal or a debit on the wrong client subaccount is observable.
	expect(t, d.b, `NOT EXISTS (
 WITH actual AS (
   SELECT j.event_kind,e.account_key,e.currency,e.side,e.amount FROM journals j
   JOIN entries e ON (e.entity_id,e.journal_id)=(j.entity_id,j.id)
   WHERE j.entity_id='issuer' AND j.event_kind<>'OPENING'
 ), wanted AS (VALUES
   ('CLIENT_TRADE',$1::text,'USDT','D',20.05),('CLIENT_TRADE','desk','USDT','C',20.05),
   ('CLIENT_TRADE','desk','BTC','D',0.2),('CLIENT_TRADE',$1,'BTC','C',0.2),
   ('VENUE_FILL','inventory','BTC','D',0.08),('VENUE_FILL','desk','BTC','C',0.08),
   ('VENUE_FILL','desk','USDT','D',8),('VENUE_FILL','inventory','USDT','C',8),
   ('VENUE_FILL','expense','USDT','D',0.008),('VENUE_FILL','inventory','USDT','C',0.008),
   ('RECEIPT','inventory','USDT','D',20.05),('RECEIPT',$2::text,'USDT','C',20.05),
   ('DELIVERY',$2,'BTC','D',0.2),('DELIVERY','inventory','BTC','C',0.2),
   ('ALLOCATION',$2,'USDT','D',20.05),('ALLOCATION',$1,'USDT','C',20.05),
   ('ALLOCATION',$1,'BTC','D',0.2),('ALLOCATION',$2,'BTC','C',0.2)
   UNION ALL SELECT * FROM (VALUES
   ('VENUE_FILL','inventory','BTC','D',0.12),('VENUE_FILL','desk','BTC','C',0.12),
   ('VENUE_FILL','desk','USDT','D',12),('VENUE_FILL','inventory','USDT','C',12),
   ('VENUE_FILL','expense','USDT','D',0.012),('VENUE_FILL','inventory','USDT','C',0.012)
   ) AS late WHERE $3::boolean
 )
 (TABLE actual EXCEPT ALL TABLE wanted) UNION ALL (TABLE wanted EXCEPT ALL TABLE actual))`, accounts.Settlement, accounts.Unallocated, full)
	if full {
		return
	}
	check, err := postgres.New(d.b).RebuildRisk(t.Context(), btcRisk)
	requireOK(t, err)
	if !check.Matches || check.Rebuilt.Revision != 2 || check.Rebuilt.Net.String() != "-0.12" {
		t.Fatal("settlement or cancellation changed the residual market position")
	}
}
