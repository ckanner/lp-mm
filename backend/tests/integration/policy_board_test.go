//go:build integration

package integration

import (
	"context"
	"errors"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type boardBench struct {
	*registryBench
	approval board.Approval
	scope    orders.Scope
	down     string
}

func boardSetup(t *testing.T) *boardBench {
	t.Helper()
	return boardWithClearing(t, "BTC", "USDT", "USD", "EUR")
}

func boardWithClearing(t *testing.T, currencies ...string) *boardBench {
	t.Helper()
	d := openDatabase(t)
	paths, e := filepath.Glob("../../db/migrations/*.sql")
	requireOK(t, e)
	var down string
	for _, p := range paths[1:] {
		name := strings.TrimSuffix(filepath.Base(p), ".sql")
		if name > "00030_policy_board" {
			break
		}
		up, undo := extendSchema(t, d, name)
		if name == "00030_policy_board" {
			requireOK(t, d.migrate(t.Context(), undo))
			requireOK(t, d.migrate(t.Context(), up))
			down = undo
		}
	}
	extendSchema(t, d, "00044_hedge_endings")
	scope, _ := configureOrders(t, d)
	for _, asset := range currencies {
		apply(t.Context(), d.a, openAccount(postgres.Account{Entity: scope.Entity, Key: "suspense", Category: "CLIENT", Owner: scope.Institution, Subaccount: "UNALLOCATED", Currency: asset})).check(t, nil, false)
	}
	k, e := registry.NewProtector("local", []byte("0123456789abcdef0123456789abcdef"))
	requireOK(t, e)
	return enrollBoard(t, d, scope, k, down)
}

func enrollBoard(t *testing.T, d *database, scope orders.Scope, k *registry.Protector, down string) *boardBench {
	t.Helper()
	return enrollBoardRules(t, boardDirectory(t, d, k), scope, down)
}

func boardDirectory(t *testing.T, d *database, k *registry.Protector) *registryBench {
	t.Helper()
	v := &registryBench{database: d, key: k, op: ops.Operator{Entity: "issuer", Actor: "console", Role: "operator", Revision: 1, AllParties: true, AllAccounts: true, TradingLead: true,
		Grants: []string{"CONFIG_READ", "REGISTRY_READ", "CHECKS_READ", "BENEFICIARY_READ", "OPS_CONTEXT", "DICTIONARY_MANAGE", "EXTERNAL_MANAGE", "RECIPIENT_MANAGE", "RULE_MANAGE", "HALT", "RESUME_SENDING", "RESUME_RISK"}}}
	for _, item := range [][3]string{{"ENTITY", "issuer", ""}, {"VENUE", "alpha", ""}, {"CURRENCY", "BTC", ""}, {"CURRENCY", "USDT", ""}, {"CURRENCY", "ETH", ""}, {"CURRENCY", "USD", ""}, {"CHANNEL", "wire", "BANK"}} {
		v.save(t, registry.DictionaryChange{Edit: regEdit("add-" + item[1]), Kind: item[0], Code: item[1], Name: item[1], ChannelType: item[2]})
	}
	return v
}

func enrollBoardRules(t *testing.T, v *registryBench, scope orders.Scope, down string) *boardBench {
	t.Helper()
	d := v.database
	x := regSpot()
	x.ID = "alpha-demo"
	x.Provider = "alpha"
	x.AccountAlias = "demo"
	x.Assets = []string{"BTC", "ETH", "USDT"}
	v.save(t, x)
	v.save(t, regTarget())
	now := orderClock(t, d)
	pair := btcRisk.Instrument
	a := board.Approval{Entity: "issuer", Proof: "verified-local", Verifier: "importer", FromUS: now.Add(-time.Hour).UnixMicro(), UntilUS: now.Add(time.Hour).UnixMicro(),
		AnchorRate: "1", DepegLower: "0.99", DepegUpper: "1.01", Marks: []board.Mark{{Pair: pair, BufferBPS: "500"}},
		Limits: []board.Limit{{Instrument: pair, LongBand: "0", ShortBand: "0", LongLimit: "2", ShortLimit: "2", LongUSD: "200000", ShortUSD: "200000",
			Minimum: "0.0001", MaxGrossUSD: "300000", MaxLossUSD: "1000", NormalTolerance: "0.01", ForcedTolerance: "0.02", MaxExcessMS: "10000", LongWaitMS: "0", ShortWaitMS: "0"}},
		Sources: []board.Source{{Venue: "alpha", Account: "demo", Inventory: "inventory", ExternalID: "alpha-demo", Instrument: pair, SpecUS: now.UnixMicro(), Revision: 1, Enabled: "true", FeeRate: "0", FeeBasis: "QUOTE", TTLMS: "60000", Schedule: "normal",
			Schedules: map[string]market.Policy{"normal": {Enabled: true, TTL: time.Minute, Hours: catalog.Calendar{Always: true}, MaxLevels: 5},
				"pause": {Enabled: true, TTL: time.Minute, Hours: catalog.Calendar{Always: true}, MaxLevels: 5, Pauses: []catalog.Window{{Start: now.Add(-time.Minute).UnixMicro(), End: now.Add(time.Hour).UnixMicro()}}}}}},
		Choices: map[string][]string{}}
	grant := func(kind, party, subject, key string, options ...string) {
		id := ops.ResourceID("issuer", kind, party, subject, key)
		a.Choices[id] = options
		v.op.Grants = append(v.op.Grants, id)
	}
	grant("CREDIT_LIMIT", "client", "", "", "199999", "200000")
	grant("SINGLE_LIMIT", "", "", "", "1000", "499999")
	grant("LONG_BAND", "", "", pair, "0", "0.1", "3")
	grant("SHORT_BAND", "", "", pair, "0", "0.1", "0.2")
	grant("GLOBAL_BPS", "client", "client", pair, "10", "20", "10000")
	grant("PAIR_BPS", "client", "client", pair, "5", "15")
	grant("QUOTE_TTL", "client", "client", pair, "900", "2000")
	grant("PAIR_ENABLED", "client", "", pair, "true", "false")
	grant("SOURCE_ENABLED", "", "", pair+"@alpha@demo", "true", "false")
	grant("FEE_RATE", "", "", pair+"@alpha@demo", "0", "0.001")
	grant("SCHEDULE", "", "", pair+"@alpha@demo", "normal", "pause")
	return &boardBench{v, a, scope, down}
}
func (d *boardBench) importPolicy(t *testing.T, a board.Approval) error {
	t.Helper()
	return postgres.New(d.a).WithinFacts(t.Context(), func(f *postgres.Facts) error { _, e := f.ApprovePolicyBoard(t.Context(), a); return e })
}
func (d *boardBench) query(t *testing.T, q ops.Query) board.Page {
	t.Helper()
	var p board.Page
	requireOK(t, postgres.New(d.b).WithinFacts(t.Context(), func(f *postgres.Facts) error { var e error; p, e = f.ReadPolicyBoard(t.Context(), d.op, q); return e }))
	return p
}
func (d *boardBench) rule(t *testing.T, kind string) board.Rule {
	t.Helper()
	for _, v := range d.query(t, ops.Query{Resource: "rules", Limit: 100}).Items.([]board.Rule) {
		if v.Kind == kind {
			return v
		}
	}
	t.Fatal(kind)
	return board.Rule{}
}
func (d *boardBench) call(t *testing.T, c board.Command) (board.Result, error) {
	t.Helper()
	p, e := board.Prepare(d.op.Entity, c)
	requireOK(t, e)
	var r board.Result
	e = postgres.New(d.a).WithinFacts(t.Context(), func(f *postgres.Facts) error { var e error; r, e = f.ApplyPolicyBoard(t.Context(), d.op, p); return e })
	return r, e
}
func (d *boardBench) edit(t *testing.T, kind, value string, want bool) {
	t.Helper()
	r := d.rule(t, kind)
	cmd := board.Change{OperationID: "edit-" + kind + "-" + r.Version, ResourceID: r.ResourceID, ExpectedVersion: r.Version, OldValue: r.Value, Value: value, Reason: "local policy review"}
	if detail := d.query(t, ops.Query{Resource: "rules", ID: r.ResourceID}).Items.([]board.Rule)[0].Detail; detail != nil {
		cmd.DetailFingerprint = detail.Fingerprint
	}
	result, e := d.call(t, cmd)
	if !r.Editable || !slices.Contains(r.Options, value) || (e == nil) != want {
		t.Fatal(kind, r, e)
	}
	if want && (result.Currency != r.Unit || result.NewValue != value || result.OldValue != r.Value || d.rule(t, kind).Value != value) {
		t.Fatal(result)
	}
}
func TestBoardRulesAndRealQuotes(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	req := orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}
	orderQuote(t, d.database, d.scope, req, orders.ErrUnavailable)
	denied := d.approval
	denied.Sources = slices.Clone(denied.Sources)
	denied.Sources[0].Account = "other"
	if e := d.importPolicy(t, denied); !errors.Is(e, postgres.ErrInvalid) {
		t.Fatal(e)
	}
	requireOK(t, d.importPolicy(t, d.approval))
	code(t, d.migrate(ctx, d.down), "LP007")
	p := d.query(t, ops.Query{Resource: "venue-status"}).Items.([]board.Venue)
	if len(p) != 1 || p[0].LastMarketAt != "" {
		t.Fatal("pre-registration quote leaked into account status")
	}
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	publishOrderBook(t, d.database, key, d.scope.Live[key], 2, "69990", [2]string{"70000", "0.05"}, [2]string{"70039.96", "0.05"}, [2]string{"70079.96", "1"})
	p = d.query(t, ops.Query{Resource: "venue-status"}).Items.([]board.Venue)
	if len(p) != 1 || p[0].LastMarketAt == "" || p[0].LastHealthyAt != "" || !p[0].Enabled {
		t.Fatal(p)
	}
	report, e := d.inspect(t, ops.Query{Resource: "checkup"})
	requireOK(t, e)
	if !report.Complete || report.SettingsRevision != "1" || len(report.Guides) != 5 {
		t.Fatal(report)
	}
	q := orderQuote(t, d.database, d.scope, req, nil)
	if q.Levels[0].Price != "70070" {
		t.Fatal(q)
	}
	active := d.query(t, ops.Query{Resource: "active-pairs"}).Items.([]board.Pair)
	if len(active) != 1 || !active[0].Quoting || active[0].Blocked {
		t.Fatal(active)
	}
	d.edit(t, "SINGLE_LIMIT", "1000", false)
	d.edit(t, "LONG_BAND", "3", false)
	d.edit(t, "GLOBAL_BPS", "10000", false)
	d.edit(t, "SHORT_BAND", "0.1", true)
	var receipt orders.Receipt
	intent := orders.Intent{ClientOrderID: "old", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: q.Levels[0].Price}
	apply(ctx, d.a, executeOrder(d.scope, intent, &receipt)).check(t, orders.ErrUnavailable, false)
	d.edit(t, "GLOBAL_BPS", "20", true)
	d.edit(t, "FEE_RATE", "0.001", true)
	q = orderQuote(t, d.database, d.scope, req, nil)
	if q.Levels[0].Price != "70210.14" {
		t.Fatal(q)
	}
	intent = orders.Intent{ClientOrderID: "new", QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: q.Levels[0].Price}
	apply(ctx, d.a, executeOrder(d.scope, intent, &receipt)).check(t, nil, false)
	expect(t, d.a, "(SELECT net=-0.05 AND config_revision=4 FROM positions WHERE instrument='BTC/USDT') AND (SELECT count(*)=1 FROM order_receipts)")
	d.edit(t, "SOURCE_ENABLED", "false", true)
	orderQuote(t, d.database, d.scope, req, orders.ErrUnavailable)
	apply(ctx, d.a, executeOrder(d.scope, intent, &receipt)).check(t, nil, true)
	report, e = d.inspect(t, ops.Query{Resource: "checkup"})
	requireOK(t, e)
	if report.Red == 0 || report.SettingsRevision != "5" {
		t.Fatal(report)
	}
	d.edit(t, "SOURCE_ENABLED", "true", true)
	d.edit(t, "SCHEDULE", "pause", true)
	orderQuote(t, d.database, d.scope, req, orders.ErrUnavailable)
	d.edit(t, "SCHEDULE", "normal", true)
	d.edit(t, "QUOTE_TTL", "900", true)
	q = orderQuote(t, d.database, d.scope, req, nil)
	if q.ExpiresAt.Sub(q.ServerTime) > 900*time.Millisecond {
		t.Fatal(q)
	}
	d.edit(t, "PAIR_ENABLED", "false", true)
	orderQuote(t, d.database, d.scope, req, orders.ErrUnavailable)
	d.edit(t, "PAIR_ENABLED", "true", true)
	orderQuote(t, d.database, d.scope, req, nil)
}

func TestBoardAuthorityAndLegacyRace(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	requireOK(t, d.importPolicy(t, d.approval))
	id := ops.ResourceID("issuer", "PAIR_BPS", "client", "client", btcRisk.Instrument)
	c := ops.Change{OperationID: "legacy1", ResourceID: id, ExpectedVersion: "1", Value: "70", Reason: "local review"}
	opsDo(t, d.database, d.op, c, "INVALID_CONFIG")
	c.Value = "5"
	limited := d.op
	limited.TradingLead = false
	opsDo(t, d.database, limited, c, "FORBIDDEN")
	limited = d.op
	limited.Grants = slices.DeleteFunc(slices.Clone(limited.Grants), func(v string) bool { return v == "RULE_MANAGE" })
	opsDo(t, d.database, limited, c, "FORBIDDEN")
	first := opsDo(t, d.database, d.op, c, "")
	if first.Audit.OldValue != "10" || first.Audit.NewValue != "5" || first.Audit.Version != "2" {
		t.Fatal(first)
	}
	sameReceipt(t, first, opsDo(t, d.database, d.op, c, ""))
	snap := d.rule(t, "SHORT_BAND")
	build := func(id, target string) operation {
		p, e := board.Prepare(d.op.Entity, board.Change{OperationID: id, ResourceID: snap.ResourceID, ExpectedVersion: snap.Version, OldValue: "0", Value: target, Reason: "operator checked"})
		requireOK(t, e)
		return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
			_, e := f.ApplyPolicyBoard(ctx, d.op, p)
			return postgres.Result{ID: 1}, e
		}
	}
	a, b := build("one", "0.1"), build("two", "0.2")
	_, wait := d.contend(t, a, b, false)
	opsWant(t, wait.err, "VERSION_CONFLICT")
	if d.rule(t, "SHORT_BAND").Value != "0.1" {
		t.Fatal("lost update")
	}
	expect(t, d.a, "(SELECT count(*)=3 FROM ops_policy_versions) AND (SELECT count(*)=1 FROM ops_receipts)")
	_, e := d.a.Exec(ctx, "DELETE FROM ops_policy_versions")
	code(t, e, "LP003")
}

func TestBoardStopAndIndependentResume(t *testing.T) {
	t.Run("TraderStopOnly", obTraderStopOnly)
	d := boardSetup(t)
	ctx := t.Context()
	requireOK(t, d.importPolicy(t, d.approval))
	store := postgres.New(d.a)
	req := orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}
	halt := board.Halt{OperationID: "stop", Reason: "测试中止"}
	r, e := d.call(t, halt)
	requireOK(t, e)
	if r.Version != "2" || r.OldValue != "RUNNING" || r.NewValue != "HALTED" {
		t.Fatal(r)
	}
	orderQuote(t, d.database, d.scope, req, orders.ErrUnavailable)
	resume := board.Resume{OperationID: "resume", ExpectedVersion: "2", Proof: "matched1", Reason: "核对完毕"}
	if _, e = d.call(t, resume); e == nil {
		t.Fatal("missing proof")
	}
	if _, e = d.captureResume(t); e == nil {
		t.Fatal("missing acknowledgement")
	}
	state, e := store.ExecutionState(ctx, "issuer")
	requireOK(t, e)
	requireOK(t, store.AckHalt(ctx, state, "spot-1", "session-1"))
	proof := d.resumeProof(t, resume.Proof)
	requireOK(t, d.importResume(t, proof))
	wrong := resume
	wrong.OperationID, wrong.Proof = "other-resume", "other-proof"
	if _, e = d.call(t, wrong); e == nil {
		t.Fatal("unrelated proof accepted when a valid one exists")
	}
	actor := d.op.Actor
	d.op.Actor = proof.Verifier
	if _, e = d.call(t, resume); e == nil {
		t.Fatal("self-verification")
	}
	d.op.Actor = actor
	d.op.TradingLead = false
	if _, e = d.call(t, resume); e == nil {
		t.Fatal("role bypass")
	}
	d.op.TradingLead = true
	r, e = d.call(t, resume)
	requireOK(t, e)
	if r.Version != "3" || r.NewValue != "RUNNING" {
		t.Fatal(r)
	}
	orderQuote(t, d.database, d.scope, req, nil)
	x := riskFill(t, btcRisk, 1001, "0.5", "70000", 0)
	x.At = orderClock(t, d.database)
	apply(ctx, d.a, riskPost(x)).check(t, nil, false)
	in := riskCase(t, btcRisk, 1)
	in.At = orderClock(t, d.database)
	in.USDPerBase = flat(t, "70000")
	var result risk.Decision
	apply(ctx, d.a, riskRun(in, nil, &result)).check(t, nil, false)
	if !result.StopLatched || result.ConfigRevision != 1 {
		t.Fatal(result)
	}
	v := d.rule(t, "RESUME_RISK")
	restore := board.Restore{OperationID: "restore", Instrument: btcRisk.Instrument, ExpectedVersion: v.Version, PositionVersion: v.PositionVersion, Reason: "价格已复核"}
	if _, e = d.call(t, restore); e == nil {
		t.Fatal("missing resource permission")
	}
	d.op.Grants = append(d.op.Grants, v.ResourceID)
	v2 := restore
	v2.PositionVersion = "0"
	if _, e = d.call(t, v2); e == nil {
		t.Fatal("stale position")
	}
	r, e = d.call(t, restore)
	requireOK(t, e)
	if r.Version == strconv.FormatInt(result.ControlID, 10) {
		t.Fatal(r)
	}
	expect(t, d.a, "(SELECT NOT stopped FROM positions WHERE instrument='BTC/USDT')")
}

func TestBoardRevokesClaimWithoutReleasing(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	requireOK(t, d.importPolicy(t, d.approval))
	store := postgres.New(d.a)
	state, e := store.ExecutionState(ctx, "issuer")
	requireOK(t, e)
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	publishOrderBook(t, d.database, key, 1, 2, "99.99", [2]string{"100.01", "1"})
	hedgePosition(t, d.database, btcRisk, 1, "1")
	request := hedgeContract(t, btcRisk, 1)
	request.Routes[0].Revision = 1
	request.Routes[0].FeeRate = riskUnits(t, "0")
	var plan postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(request, &plan)).check(t, nil, false)
	if plan.Decision.ConfigRevision != 1 || plan.Decision.Sendable.String() != "-1" {
		t.Fatal(plan)
	}
	permit, e := store.AcquireHedge(ctx, request)
	requireOK(t, e)
	requireOK(t, store.CheckHedgeWrite(ctx, state, "spot-1", permit))
	d.edit(t, "SHORT_BAND", "0.1", true)
	if e = store.CheckHedgeWrite(ctx, state, "spot-1", permit); !errors.Is(e, venue.ErrUnavailable) {
		t.Fatal(e)
	}
	assertPending(t, d.a, btcRisk, "0", "1")
	expect(t, d.a, "(SELECT count(*)=1 FROM venue_orders WHERE state='SENDING') AND (SELECT count(*)=1 FROM hedge_holds WHERE held>0)")
}

// An out-of-band position cannot wait for the pre-change lot deadline.
// Publication is only a scheduling hint. The risk engine still evaluates
// the actual position and the new authority under the portfolio lock.
func TestBoardRuleWakesOpenPosition(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	d.approval.Limits[0].ShortWaitMS = "120000"
	requireOK(t, d.importPolicy(t, d.approval))
	d.edit(t, "SHORT_BAND", "0.1", true)
	quote := orderQuote(t, d.database, d.scope, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, nil)
	intent := orders.Intent{ClientOrderID: "held", QuoteID: quote.QuoteID, Quantity: "0.05", SeenPrice: quote.Levels[0].Price}
	apply(ctx, d.a, executeOrder(d.scope, intent, &orders.Receipt{})).check(t, nil, false)
	var old string
	requireOK(t, d.a.QueryRow(ctx, "SELECT lots::text FROM positions WHERE entity_id='issuer' AND instrument='BTC/USDT' AND net=-0.05 AND wake_us>(extract(epoch FROM clock_timestamp())*1e6)::bigint").Scan(&old))
	due := func(n int) {
		rows, e := postgres.New(d.a).DueRisk(ctx, "issuer", risk.TradingDesk, orderClock(t, d.database), postgres.RiskWake{}, 8)
		requireOK(t, e)
		if len(rows) != n || n == 1 && rows[0].Key != btcRisk {
			t.Fatalf("pending policy reassessment: want %d, got %+v", n, rows)
		}
	}
	due(0)
	d.edit(t, "LONG_BAND", "3", false)
	due(0)

	// Failure after writing the new profile must also roll back its wake.
	r := d.rule(t, "SHORT_BAND")
	p, err := board.Prepare(d.op.Entity, board.Change{OperationID: "rolled-back", ResourceID: r.ResourceID, ExpectedVersion: r.Version, OldValue: r.Value, Value: "0", Reason: "rehearsal"})
	requireOK(t, err)
	cancelled := errors.New("roll back after publication")
	err = postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
		if _, e := f.ApplyPolicyBoard(ctx, d.op, p); e != nil {
			return e
		}
		return cancelled
	})
	if !errors.Is(err, cancelled) || d.rule(t, "SHORT_BAND").Value != "0.1" {
		t.Fatal(err)
	}
	due(0)

	// A second tenant and a flat local instrument must remain untouched.
	other := btcRisk
	other.Entity = "independent"
	fill := riskFill(t, other, 2001, "0.05", "100", 0)
	fill.At = orderClock(t, d.database)
	apply(ctx, d.a, riskPost(fill)).check(t, nil, false)
	// This separate tenant has no policy imported in the test. Seed only
	// its future scheduler cursor, not its fill, balances or lot facts.
	execute(t, d.a, "UPDATE positions SET wake_us=wake_us+30000000 WHERE entity_id='independent'")
	execute(t, d.a, "INSERT INTO positions(entity_id,instrument) VALUES('issuer','ETH/USDT') ON CONFLICT DO NOTHING")
	d.edit(t, "SHORT_BAND", "0", true)
	due(1)
	expect(t, d.a, "(SELECT wake_us>(extract(epoch FROM clock_timestamp())*1e6)::bigint FROM positions WHERE entity_id='independent') AND (SELECT wake_us=0 FROM positions WHERE entity_id='issuer' AND instrument='ETH/USDT')")
	// A second publication must not defer work already due.
	d.edit(t, "LONG_BAND", "0.1", true)
	expect(t, d.a, "(SELECT wake_us=(SELECT changed_us FROM ops_policy_versions WHERE entity_id='issuer' AND revision=3) FROM positions WHERE entity_id='issuer' AND instrument='BTC/USDT')")
	var after string
	requireOK(t, d.a.QueryRow(ctx, "SELECT lots::text FROM positions WHERE entity_id='issuer' AND instrument='BTC/USDT' AND config_revision=2 AND net=-0.05").Scan(&after))
	if after != old {
		t.Fatal("publication changed lot deadlines")
	}
	in := riskCase(t, btcRisk, 1)
	in.At = orderClock(t, d.database)
	in.Bid, in.Ask = units(t, "69999"), units(t, "70001")
	in.USDPerBase = flat(t, "70000")
	var result risk.Decision
	apply(ctx, d.a, riskRun(in, nil, &result)).check(t, nil, false)
	if result.ConfigRevision != 4 || result.Target.String() != "0.05" || result.Sendable.String() != "0.05" {
		t.Fatal(result)
	}
}
