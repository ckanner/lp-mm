//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/broker"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/fx"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const venueTime = "2006-01-02T15:04:05.000000Z"

func statusFor(t *testing.T, d *database, s ops.Operator, id string) board.Venue {
	t.Helper()
	p := opsGet(t, d, s, ops.Query{Resource: "venue-status", ID: id}, "").(board.Page)
	v := p.Items.([]board.Venue)
	if len(v) != 1 || v[0].ExternalID != id || v[0].LastMarketAt > p.AsOf || v[0].LastHealthyAt > p.AsOf {
		t.Fatal("unexpected status or future evidence", p)
	}
	return v[0]
}

// routeTo lets an entity route BTC/USDT to one more market.
func routeTo(t *testing.T, d *database, entity string, key market.Source) {
	t.Helper()
	execute(t, d.a, `INSERT INTO trading_policies(entity_id,institution_id,subject_id,pair,revision,definition,actor)
	 SELECT '`+entity+`',institution_id,subject_id,pair,(SELECT coalesce(max(revision),0)+1 FROM trading_policies WHERE entity_id='`+entity+`'),
	 jsonb_set(definition,'{Routes}',definition->'Routes'||jsonb_build_array(jsonb_build_object('Venue','`+key.Venue+`','Pair','`+key.Pair+`','Account','extra','Inventory','inventory'))),actor
	 FROM trading_policies WHERE entity_id='issuer' ORDER BY revision DESC LIMIT 1`)
}

func statusInstant(t *testing.T, d *database, query string) string {
	t.Helper()
	var at time.Time
	requireOK(t, d.b.QueryRow(t.Context(), query).Scan(&at))
	return at.UTC().Format(venueTime)
}

func TestBoardVenueMarket(t *testing.T) {
	d := boardSetup(t)
	// configureOrders published the first book before registerExternal.
	latest := func(id string) string { return statusFor(t, d.database, d.op, id).LastMarketAt }
	if v := latest("alpha-demo"); v != "" {
		t.Fatal("pre-account public book inherited", v)
	}
	d.save(t, registry.DictionaryChange{Edit: regEdit("provider"), Kind: "VENUE", Code: "beta", Name: "Beta"})
	ctx := t.Context()
	key := market.Source{Venue: "beta", Pair: btcRisk.Instrument}
	store := postgres.New(d.a)
	open := func(k market.Source) int64 {
		t.Helper()
		apply(ctx, d.a, configureMarket(k, feedPolicy(), 0)).check(t, nil, false)
		gen, e := store.OpenFeed(ctx, k)
		requireOK(t, e)
		return gen
	}
	gen := open(key)
	publish := func(seq int64, query string) string {
		t.Helper()
		var at time.Time
		requireOK(t, d.a.QueryRow(ctx, query).Scan(&at))
		quote := market.Snapshot{Origin: market.SyntheticOrigin, Peg: evenPeg(t, at), Source: key, Session: gen, Version: seq, At: at.UTC(),
			Bids: []market.Level{{Price: units(t, "99.99"), Quantity: units(t, "1")}},
			Asks: []market.Level{{Price: units(t, "100.01"), Quantity: units(t, "1")}}}
		requireOK(t, store.PublishBook(ctx, quote))
		return quote.At.Format(venueTime)
	}
	x := regSpot()
	x.Edit, x.Provider, x.ID = regEdit("add-first"), "beta", "first"
	d.save(t, x)
	// The accepted public clock interval is [created_at, disabled_at).
	at := publish(1, "SELECT created_at FROM registry_externals WHERE id='first'")
	if v := latest("first"); v != "" {
		t.Fatal("no route leads to this market", v)
	}
	routeTo(t, d.database, "issuer", key)
	if latest("first") != at || latest("alpha-demo") != "" {
		t.Fatal("quote crossed providers", at)
	}
	// A second synthetic pair has a clock far ahead of the database.
	other := market.Source{Venue: "beta", Pair: "ETH/USDT"}
	routeTo(t, d.database, "issuer", other)
	publishOrderBook(t, d.database, other, open(other), 1, "99.99", [2]string{"100.01", "1"})
	execute(t, d.a, "UPDATE market_heads SET captured_us=captured_us+86400000000 WHERE pair='ETH/USDT'")
	if latest("first") != at {
		t.Fatal("future quote hid valid book")
	}
	// Retire one external alias and enroll another on the same provider.
	d.save(t, registry.ExternalChange{Edit: regClose("retire"), ID: x.ID})
	x.Edit, x.AccountAlias, x.ID = regEdit("replace"), "second", "replacement"
	d.save(t, x)
	if latest("first") != at || latest("replacement") != "" {
		t.Fatal("market time crossed account lifetime")
	}
	publish(2, "SELECT disabled_at FROM registry_externals WHERE id='first'")
	if latest("first") != "" || latest("replacement") != "" {
		t.Fatal("disable boundary was counted as an active observation")
	}
	current := publish(3, "SELECT clock_timestamp()")
	if latest("first") != "" || latest("replacement") != current {
		t.Fatal("retired account received replacement quote")
	}
	// The market of the wallets lies at the same venue. No institution is routed there.
	dollars := market.Source{Venue: "beta", Pair: market.StableDollar}
	publishOrderBook(t, d.database, dollars, open(dollars), 1, "0.9999", [2]string{"1.0001", "1"})
	if latest("replacement") != current {
		t.Fatal("wallet market counted for the institutions")
	}
}

func statusDispatch(t *testing.T, d *boardBench) hedge.Report {
	t.Helper()
	requireOK(t, d.importPolicy(t, d.approval))
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	publishOrderBook(t, d.database, key, 1, 2, "99.99", [2]string{"100.01", "1"})
	hedgePosition(t, d.database, btcRisk, 1, "1")
	req := hedgeContract(t, btcRisk, 1)
	req.Routes[0].Revision = 1
	req.Routes[0].FeeRate = riskUnits(t, "0")
	apply(t.Context(), d.a, reserveHedge(req, &postgres.HedgeResult{})).check(t, nil, false)
	r := hedgeReport(t, d.database, req)
	r.Fills[0].Fee, r.Fills[0].FeeAsset = riskUnits(t, "0"), ""
	return r
}

func TestBoardVenueSpot(t *testing.T) {
	d := boardSetup(t)
	// Same account alias in a different entity, and at a different venue.
	foreign := &registryBench{database: d.database, op: d.op, key: d.key}
	foreign.op.Entity = "other"
	for _, v := range [][2]string{{"ENTITY", "other"}, {"VENUE", "alpha"}, {"CURRENCY", "BTC"}} {
		foreign.save(t, registry.DictionaryChange{Edit: regEdit("add-" + v[1]), Kind: v[0], Code: v[1], Name: v[1]})
	}
	peer := regSpot()
	peer.AccountAlias, peer.ID, peer.Provider, peer.Edit = "demo", "peer-account", "alpha", regEdit("outside")
	foreign.save(t, peer)
	d.save(t, registry.DictionaryChange{Edit: regEdit("another"), Kind: "VENUE", Code: "beta", Name: "Second"})
	peer.Provider = "beta"
	d.save(t, peer)
	latest := func() string { return statusFor(t, d.database, d.op, "alpha-demo").LastHealthyAt }
	stamp := func() string {
		return statusInstant(t, d.database, "SELECT received_at FROM hedge_reports ORDER BY id DESC LIMIT 1")
	}
	r := statusDispatch(t, d)
	if latest() != "" {
		t.Fatal("sending alone is not evidence of communication")
	}
	q := ops.Query{Resource: "venue-status", Limit: 1}
	q.Cursor = d.query(t, q).NextCursor
	if q.Cursor == "" {
		t.Fatal("missing account cursor")
	}
	ack := r
	ack.Evidence.State, ack.Evidence.Filled, ack.Fills = venue.Accepted, riskUnits(t, "0"), nil
	reported(t, d.b, ack, hedge.Acknowledged)
	first := stamp()
	if latest() != first {
		t.Fatal("ACK missing", first)
	}
	opsGet(t, d.database, d.op, q, "VERSION_CONFLICT")
	if v := statusFor(t, d.database, foreign.op, peer.ID); v.LastMarketAt != "" {
		t.Fatal("route of another entity", v)
	}
	routeTo(t, d.database, "other", market.Source{Venue: "alpha", Pair: btcRisk.Instrument})
	for _, s := range []ops.Operator{d.op, foreign.op} {
		v := statusFor(t, d.database, s, peer.ID)
		if v.LastHealthyAt != "" || (v.LastMarketAt != "") != (v.Venue == "alpha") {
			t.Fatal("public quote or private reply crossed its allowed scope", v)
		}
	}
	r.Sequence = 3
	reported(t, d.a, r, hedge.Verify)
	if latest() != first {
		t.Fatal("sequence gap refreshed health")
	}
	r.Channel, r.Sequence = hedge.Query, 0
	reported(t, d.a, r, hedge.Applied)
	second := stamp()
	if second <= first || latest() != second {
		t.Fatal("accepted query missing")
	}
	reported(t, d.a, r, hedge.Duplicate)
	if latest() != second {
		t.Fatal("duplicate refreshed health")
	}
	bad := r
	bad.Evidence.OrderID = "wrong"
	alert := reported(t, d.b, bad, hedge.Alert)
	if latest() != second {
		t.Fatal("conflict changed the last accepted observation")
	}
	r.Evidence.State = venue.Canceled
	id := externalID(t, d.database)
	apply(t.Context(), d.a, importExternal(id, "checker", "manual-status", r)).check(t, nil, false)
	result, err := useProof(t.Context(), d.b, "operator", id, "manual-status", alert.Version+1)
	requireOK(t, err)
	if result.Outcome != hedge.Applied || latest() != second {
		t.Fatal("manual correction is not interface activity", result)
	}
	// Malformed future evidence and an unresolved receipt can never mask the
	// earlier successful reply. Fault injection is confined to this schema.
	execute(t, d.a, `INSERT INTO hedge_reports(entity_id,order_id,actor,evidence_ref,channel,input_seq,proof_hash,outcome,reason,
	 trusted_seq,remote_id,announced,terminal,review,applied_state,booked,received_at)
	 SELECT r.entity_id,r.order_id,r.actor,r.evidence_ref,r.channel,r.input_seq,r.proof_hash,r.outcome,r.reason,
	 r.trusted_seq,r.remote_id,r.announced,r.terminal,v.review,r.applied_state,r.booked,clock_timestamp()+v.delay
	 FROM hedge_reports r CROSS JOIN (VALUES(false,interval '1 day'),(true,interval '0')) v(review,delay) WHERE r.outcome='ACK'`)
	if latest() != second {
		t.Fatal("future or pending review replaced accepted receipt")
	}
}

func TestBoardVenueDeclined(t *testing.T) {
	d := boardSetup(t)
	r := statusDispatch(t, d)
	r.Evidence.State, r.Evidence.Filled, r.Fills = venue.Rejected, riskUnits(t, "0"), nil
	r.Evidence.Reason = "LIMIT"
	reported(t, d.a, r, hedge.Applied)
	if v := statusFor(t, d.database, d.op, "alpha-demo"); v.LastHealthyAt != "" {
		t.Fatal("rejection is not healthy evidence", v)
	}
}

// Upgrade the isolated FIX replay in its actual lifecycle. The first session
// pre-dates registration. A new order is admitted by the historical schema,
// then the policy board is installed before receiving any execution reports.
func statusBroker(t *testing.T) (*brokerTrial, *registryBench) {
	t.Helper()
	b := newBroker(t, "1")
	for _, name := range []string{
		"00006_capacity", "00011_identity", "00012_orders", "00013_funding", "00014_settlement", "00016_recon", "00017_statements",
		"00019_external_proofs", "00020_direct_declines", "00021_operations", "00022_operations_cash", "00023_operations_views",
		"00024_policy_choices", "00026_ops_system", "00027_registry", "00028_recipients", "00029_ops_movements",
	} {
		extendSchema(t, b.d, name)
	}
	k, e := registry.NewProtector("local", make([]byte, 32))
	requireOK(t, e)
	d := boardDirectory(t, b.d, k)
	d.save(t, registry.DictionaryChange{Edit: regEdit("add-fx"), Kind: "VENUE", Code: "fx", Name: "Local FX"})
	d.save(t, registry.DictionaryChange{Edit: regEdit("add-EUR"), Kind: "CURRENCY", Code: "EUR", Name: "EUR"})
	d.save(t, registry.ExternalChange{Edit: regEdit("add-broker"), ID: "broker", Kind: "BROKER", Name: "Broker", Provider: "fx", AccountAlias: "paper1", Assets: []string{"EUR", "USD"}})
	b.submit()
	extendSchema(t, b.d, "00030_policy_board")
	extendSchema(t, b.d, "00044_hedge_endings")
	return b, d
}

func TestBoardVenueBroker(t *testing.T) {
	b, d := statusBroker(t)
	latest := func() string { return statusFor(t, d.database, d.op, "broker").LastHealthyAt }
	stamp := func() string {
		return statusInstant(t, d.database, "SELECT recorded_at FROM fx_trade_received ORDER BY id DESC LIMIT 1")
	}
	if latest() != "" {
		t.Fatal("pre-enrollment logon carried over")
	}
	b.connect(2)
	logon := stamp()
	if latest() != logon {
		t.Fatal("logon not visible")
	}
	at := brokerNow()
	b.apply(b.exec(3, "F1", "F", "2", "0", "1000", "1000", "0.10", at, false))
	fill := stamp()
	if fill <= logon || latest() != fill {
		t.Fatal("execution missing")
	}
	b.apply(b.exec(3, "F1", "F", "2", "0", "1000", "1000", "0.10", at, true))
	if latest() != fill {
		t.Fatal("replay changed broker status")
	}
	b.lookup()
	b.apply(b.exec(4, "0", "I", "2", "0", "1000", "", "", brokerNow(), false))
	confirmed := stamp()
	if confirmed <= fill || latest() != confirmed {
		t.Fatal("status reply missing")
	}
	b.connect(6)
	b.expect("2", map[string]string{"7": "5", "16": "5"})
	if latest() != confirmed {
		t.Fatal("unresolved gap counted as a healthy logon")
	}
	// A conflicting retransmission can advance next_in across the reserved
	// Logon. That does not retrospectively validate the original handshake.
	b.send(b.exec(5, "F1", "F", "2", "0", "1000", "1000", "0.09", at, true))
	if e := b.link.Read(t.Context()); !errors.Is(e, venue.ErrConflict) {
		t.Fatal(e)
	}
	expect(t, d.a, "(SELECT review AND next_in=7 FROM fx_trade_heads)")
	if latest() != confirmed {
		t.Fatal("protocol conflict retroactively refreshed broker health")
	}
}

func TestBoardVenueBrokerDeclined(t *testing.T) {
	b, d := statusBroker(t)
	b.apply(b.exec(2, "R1", "8", "8", "0", "0", "", "", brokerNow(), false))
	b.lookup()
	b.apply(b.exec(3, "0", "I", "8", "0", "0", "", "", brokerNow(), false))
	if v := statusFor(t, d.database, d.op, "broker"); v.LastHealthyAt != "" {
		t.Fatal("rejected status refreshed broker activity", v)
	}
	// Orders at a broker are not hedges of a customer trade. Their end needs no
	// confirmation, and nothing can be added to it.
	expect(t, b.d.a, "(SELECT state='REJECTED' FROM venue_orders) AND NOT EXISTS(SELECT FROM hedge_endings)")
	_, err := b.d.a.Exec(t.Context(), "UPDATE venue_orders SET state='CANCELED',filled=1")
	code(t, err, "LP003")
}

// A retired alias may still deliver an inbound message. It must not update
// either the closed registration or the current account on that provider.
func TestBoardVenueBrokerWindow(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	d.save(t, registry.DictionaryChange{Edit: regEdit("add-fx"), Kind: "VENUE", Code: "fx", Name: "Local FX"})
	d.save(t, registry.DictionaryChange{Edit: regEdit("add-EUR"), Kind: "CURRENCY", Code: "EUR", Name: "EUR"})
	x := registry.ExternalChange{Edit: regEdit("open-old"), ID: "old", Kind: "BROKER", Name: "Broker", Provider: "fx", AccountAlias: "old", Assets: []string{"EUR", "USD"}}
	d.save(t, x)
	a := broker.Account{Binding: fx.Binding{Source: market.Source{Venue: "fx", Pair: "EUR/USD"}, Sender: "LOCAL", Target: "DESK"}, Entity: d.op.Entity, Alias: x.AccountAlias, Trading: "desk", Expense: "expense"}
	requireOK(t, d.a.QueryRow(ctx, `SELECT max(account_key) FILTER (WHERE role='BROKER_POSITION'),
	  max(account_key) FILTER (WHERE role='BROKER_MARGIN') FROM registry_bindings
	  WHERE entity_id='issuer' AND external_id='old'`).Scan(&a.Position, &a.Collateral))
	apply(ctx, d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.ConfigureBroker(ctx, a, false, 0, "operator")
	}).check(t, nil, false)
	store := postgres.New(d.a)
	logon := func(seq int64, at time.Time) {
		t.Helper()
		out, e := store.OpenBroker(ctx, a)
		requireOK(t, e)
		_, e = store.ReceiveBroker(ctx, broker.Inbound{Session: out.Session, Kind: broker.Admin, Sequence: seq, SentAt: at})
		requireOK(t, e)
	}
	latest := func(id string) string { return statusFor(t, d.database, d.op, id).LastHealthyAt }
	logon(1, orderClock(t, d.database).Add(-time.Hour))
	if latest("old") != "" {
		t.Fatal("pre-registration FIX message counted on arrival")
	}
	logon(2, orderClock(t, d.database))
	before := latest("old")
	if before == "" {
		t.Fatal("missing current logon")
	}
	d.save(t, registry.ExternalChange{Edit: regClose("retire"), ID: x.ID})
	x.Edit, x.ID, x.AccountAlias = regEdit("open-new"), "new", "new"
	d.save(t, x)
	logon(3, orderClock(t, d.database))
	if latest("old") != before || latest("new") != "" {
		t.Fatal("late FIX logon crossed account window")
	}
}
