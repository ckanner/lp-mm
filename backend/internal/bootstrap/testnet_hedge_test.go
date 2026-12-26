package bootstrap

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

type testnetFixture struct {
	batch           string
	readonly        bool
	wallets         []venue.Balance
	rules           spot.Rules
	validated, sent []venue.Order
	failure         string
	lookups         int
	trade           venue.Fill   // of the latest order
	past            []venue.Fill // of the orders before it
	fee             amount.Decimal
	until           time.Time
	pausing         sync.Mutex // the account and the reconciliation are read side by side
	paused          time.Time
	pause           time.Duration // asked for by a refusal
	snapshots       int
	refuseAt        int // the number of the account call that gets a 429
	statement       func(context.Context, time.Time) (recon.Sheet, error)
	dollars         func(context.Context, uint64, func(venue.Book) error) error
}

func newFixture() *testnetFixture {
	return &testnetFixture{
		batch:   "batch-a",
		fee:     fixed("0.0007"),
		until:   time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond),
		wallets: []venue.Balance{{Asset: "BTC", Available: fixed("2")}, {Asset: "USDT", Available: fixed("200000")}},
		rules:   spot.Rules{Pair: symbol, Quantity: spot.Grid{Min: fixed("0.00001"), Max: fixed("10"), Step: fixed("0.00001")}, Price: spot.Grid{Min: fixed("0.01"), Max: fixed("200000"), Step: fixed("0.01")}, MinNotional: fixed("5")},
	}
}
func (s *testnetFixture) UID() int64       { return 101 }
func (s *testnetFixture) ExpiresUS() int64 { return s.until.UnixMicro() }
func (s *testnetFixture) OrderExpiryUS() int64 {
	if s.readonly {
		return 0
	}
	return time.Now().Add(time.Hour).UnixMicro()
}
func (s *testnetFixture) Batch() string { return s.batch }
func (s *testnetFixture) OrdersEnabled() bool {
	return !s.readonly && !time.Now().Before(s.PausedUntil())
}
func (s *testnetFixture) PausedUntil() time.Time {
	s.pausing.Lock()
	defer s.pausing.Unlock()
	return s.paused
}
func (s *testnetFixture) PauseUntil(end time.Time) {
	s.pausing.Lock()
	defer s.pausing.Unlock()
	if end.After(s.paused) {
		s.paused = end
	}
}

// refused is a 429 to the call of this name.
func (s *testnetFixture) refused(call string) bool {
	if s.failure != "throttled "+call {
		return false
	}
	s.PauseUntil(time.Now().Add(s.pause))
	return true
}
func (s *testnetFixture) PreflightOnly() bool { return s.readonly }
func (s *testnetFixture) Snapshot(context.Context) (spot.Rules, []venue.Balance, amount.Decimal, error) {
	s.snapshots++
	if s.snapshots == s.refuseAt {
		s.failure = "throttled snapshot"
		defer func() { s.failure = "" }()
	}
	if s.refused("snapshot") {
		return spot.Rules{}, nil, amount.Decimal{}, venue.ErrUnavailable
	}
	if s.failure == "paused snapshot" {
		s.PauseUntil(time.Now().Add(s.pause)) // the public book was refused meanwhile
	}
	if strings.HasSuffix(s.failure, "snapshot") {
		return spot.Rules{}, nil, amount.Decimal{}, errStep
	}
	return s.rules, s.wallets, s.fee, nil
}
func (s *testnetFixture) Statement(ctx context.Context, opened time.Time) (recon.Sheet, error) {
	if s.statement == nil {
		return recon.Sheet{}, venue.ErrUnavailable
	}
	return s.statement(ctx, opened)
}
func (s *testnetFixture) Validate(_ context.Context, o venue.Order) error {
	s.validated = append(s.validated, o)
	if s.refused("validate") {
		return venue.ErrUnavailable
	}
	if s.failure == "validate" {
		return errStep
	}
	return nil
}

// find returns the order sent under this client number with its own fill.
func (s *testnetFixture) find(k venue.Key) (venue.Order, venue.Fill, bool) {
	fills := append(slices.Clone(s.past), s.trade)
	for i, o := range s.sent {
		if o.Key == k {
			return o, fills[i], true
		}
	}
	return venue.Order{}, venue.Fill{}, false
}
func (s *testnetFixture) SendOnce(_ context.Context, o venue.Order) (venue.Evidence, error) {
	_, _, known := s.find(o.Key)
	s.sent = append(s.sent, o)
	n, last := len(s.sent), len(s.validated)
	// Preflight checks come before the first order. Then each has its own.
	if s.readonly || known || last < n || s.validated[last-1] != o || slices.Contains(s.validated[:last-1], o) {
		return venue.Evidence{}, venue.ErrInvalid
	}
	if n > 1 {
		s.past = append(s.past, s.trade)
	}
	s.trade = venue.Fill{Key: o.Key, OrderID: strconv.Itoa(566 + n), TradeID: strconv.Itoa(653 + n), Quantity: o.Quantity, Price: o.Limit, At: time.Now().UTC().Truncate(time.Microsecond)}
	return venue.Evidence{Order: o}, venue.ErrUnknown
}
func (s *testnetFixture) Depth(_ context.Context, session uint64, send func(venue.Book) error) error {
	return send(venue.Book{Pair: symbol, Session: session})
}
func (s *testnetFixture) DollarDepth(ctx context.Context, session uint64, send func(venue.Book) error) error {
	if s.dollars != nil {
		return s.dollars(ctx, session, send)
	}
	<-ctx.Done()
	return venue.ErrUnavailable
}
func (s *testnetFixture) Lookup(_ context.Context, k venue.Key) (venue.Evidence, error) {
	s.lookups++
	if s.refused("lookup") {
		return venue.Evidence{Order: venue.Order{Key: k}}, venue.ErrUnavailable
	}
	if s.failure == "empty" {
		return venue.Evidence{Order: venue.Order{Key: k}}, nil
	}
	o, fill, ok := s.find(k)
	if !ok {
		return venue.Evidence{}, venue.ErrConflict
	}
	return venue.Evidence{Order: o, OrderID: fill.OrderID, State: venue.Filled, Filled: fill.Quantity, At: fill.At}, nil
}
func (s *testnetFixture) Fills(_ context.Context, k venue.Key) ([]venue.Fill, error) {
	_, fill, ok := s.find(k)
	if !ok {
		return nil, venue.ErrConflict
	}
	return []venue.Fill{fill}, nil
}

type trialStore struct {
	*hedgeDB
	cut      testnetCut
	cuts     int
	snapshot postgres.HedgeRequest
}

func (d *trialStore) state(context.Context) (testnetCut, error) {
	d.cuts++
	if d.fail == "cut" || d.fail == "latecut" && d.cuts > 1 {
		return testnetCut{}, errStep
	}
	if d.fail == "lost" && d.cuts >= 3 {
		d.cut.leader = false
	}
	return d.cut, nil
}
func (d *trialStore) LoadBook(_ context.Context, k market.Source, id int64) (market.Snapshot, error) {
	if k != feed() || id != d.nextGeneration {
		d.t.Fatal("wrong market")
	}
	b := pricedBook(id, 4, d.cut.at)
	if d.fail == "origin" || d.fail == "late-origin" && d.snapshot.Intent.Valid() {
		b.Origin = "binance"
	}
	if d.fail == "expired-range" || d.fail == "late-expired" && d.snapshot.Intent.Valid() {
		// The book itself is still live, its USDT/USD range has just ended.
		b.Peg.Until = time.Now()
	}
	if d.fail == "no-range" || d.fail == "late-range" && d.snapshot.Intent.Valid() {
		b.Peg = market.Peg{}
	}
	return b, d.stage("book", false)
}
func (d *trialStore) ReserveHedge(_ context.Context, r postgres.HedgeRequest) (postgres.HedgeResult, error) {
	d.snapshot = r
	d.intent = r.Intent
	if d.fail == "reserve-unpriced" {
		return postgres.HedgeResult{}, risk.ErrUnpriced
	}
	if d.result.ID > 0 && !d.result.Replay {
		d.queue = []hedge.Unsent{{ID: d.result.ID, Intent: r.Intent}}
		d.result.Order = venue.Order{Key: venue.Key{Venue: feed().Venue, Account: "demo", Pair: symbol, ClientID: r.Intent.ClientID()}, Side: venue.Buy, Quantity: fixed("0.05"), Limit: r.Risk.Ask}
	}
	return d.result, d.stage("reserve", true)
}
func (d *trialStore) AcquireHedge(ctx context.Context, r postgres.HedgeRequest) (hedge.Permit, error) {
	if d.fail == "acquire-unpriced" {
		return hedge.Permit{}, risk.ErrUnpriced
	}
	if d.fail == "late-expired" || !time.Now().Before(r.PricedUntil) || r.Intent != d.intent || len(r.Routes) != 1 {
		d.t.Fatal("claimed without a live price", r)
	}
	return d.hedgeDB.AcquireHedge(ctx, r)
}
func (d *trialStore) decide(ctx context.Context, fn func(wheelFacts) error) error {
	return d.hedgeDB.decide(ctx, func(wheelFacts) error { return fn(d) })
}
func (d *trialStore) ClaimProbe(ctx context.Context, scope hedge.Scope, id string, lease time.Duration) (hedge.Probe, error) {
	if lease != 40*time.Second {
		d.t.Fatal("query lease")
	}
	return d.hedgeDB.ClaimProbe(ctx, scope, id, 3*time.Second)
}
func (d *trialStore) RecordDecline(context.Context, hedge.Permit, venue.Evidence) error {
	d.t.Fatal("unproved refusal")
	return errStep
}

func trialTest(t *testing.T) (testnetWorker, *trialStore, *testnetFixture) {
	t.Helper()
	r := testSites(t, &seedTrace{t: t})
	db := hedgeStore(t, r.writer)
	db.due()
	r.inputs = r.snapshot(db.nextGeneration)
	gate := hedge.NewGate(issuer, worker, r.writer)
	t.Cleanup(gate.Revoke)
	checkLocal(t, gate.Sync(t.Context(), db))
	db.history = nil
	d := &trialStore{hedgeDB: db, cut: testnetCut{revision: 17, at: time.Now().UTC().Truncate(time.Microsecond), leader: true}}
	v := newFixture()
	return testnetWorker{db: d, client: v, gate: gate, check: d.check, inputs: r.inputs, cut: d.state, fee: v.fee}, d, v
}

func TestTestnetInitialWallet(t *testing.T) {
	ctx := t.Context()
	cfg := persistentExample(t)
	cfg.Market = "testnet"
	v := newFixture()
	if !errors.Is(persistentSeed(ctx, cfg, nil), errIsolation) {
		t.Fatal("no isolated client")
	}
	cfg.Sandbox = v
	// Nothing stands in for a rate or an end the account did not report.
	for _, bad := range []testnetTerms{{}, {FeeRate: "0.0007"}, {UntilUS: v.ExpiresUS()}, {FeeRate: "0.00070", UntilUS: v.ExpiresUS()}, {FeeRate: "0.0007", UntilUS: cfg.SeedTime.UnixMicro()}} {
		cfg.Testnet = &bad
		if _, err := persistentScenario(cfg); err != errConfig {
			t.Fatal("approved without the account's own terms", bad)
		}
	}
	v.failure = "snapshot"
	if !errors.Is(persistentSeed(ctx, cfg, nil), errStep) {
		t.Fatal("wallet failure")
	}
	v.failure = ""
	v.wallets[1].Frozen = fixed("1")
	if _, err := readTestnet(ctx, v); !errors.Is(err, errIsolation) {
		t.Fatal("frozen balance")
	}
	v.wallets[1].Frozen = amount.Decimal{}
	v.wallets[0].Available = fixed("1.234")
	v.wallets[1].Available = fixed("8123")
	terms, err := readTestnet(ctx, v)
	checkLocal(t, err)
	cfg.Testnet = &terms
	x, err := persistentScenario(cfg)
	checkLocal(t, err)
	a := x.approval.Sources[0]
	if a.FeeBasis != "RECEIVED" || a.FeeRate != "0.0007" || a.Market().TTL != 5*time.Second || x.approval.UntilUS != v.ExpiresUS() ||
		x.approval.Limits[0].LongUSD != "5000" || x.approval.Limits[0].ShortLimit != "0.05" {
		t.Fatal("incorrect testnet policy", a, x.approval.Limits)
	}
	x.opening = terms.opening
	s := &seedTrace{t: t}
	checkLocal(t, initialHoldings(ctx, s, x.opening))
	if s.posted["BTC"] != "1.234" || s.posted["USDT"] != "8123" {
		t.Fatal("synthetic inventory")
	}
	guarded := &fakeDatabase{start: errStep}
	if !errors.Is(persistentSeed(ctx, cfg, guarded), errStep) {
		t.Fatal("wrong seed connection")
	}
	db := &persistentDB{}
	r := persistentService{localSites: testSites(t, s), db: localCluster{control: db}}
	if err = r.testnetWorker(nil).cycle(ctx, time.Now()); !errors.Is(err, errIsolation) {
		t.Fatal("missing testnet")
	}
	r.trading = postgres.New(guarded)
	r.sandbox = v
	r.mode = "testnet"
	if err = r.recoverPending(ctx); !errors.Is(err, errStep) {
		t.Fatal("pre-feed probe omitted", err)
	}
	if err = r.testnetWorker(hedge.NewGate(issuer, worker, r.writer)).cycle(ctx, time.Now()); !errors.Is(err, errStep) {
		t.Fatal("missing DB guard", err)
	}
	if _, err = r.testnetState(ctx); !errors.Is(err, errStep) || db.last != testnetInventory() {
		t.Fatal("wrong DB cut", err)
	}
}

func TestTestnetWorker(t *testing.T) {
	ctx := t.Context()
	w, d, v := trialTest(t)
	checkLocal(t, w.step(ctx, time.Now(), true))
	if len(v.sent) != 0 {
		t.Fatal("premature send")
	}
	checkLocal(t, w.step(ctx, time.Now(), false))
	if !d.open || len(v.sent) != 1 || len(v.validated) != 1 || v.validated[0] != d.permit.Order || d.cuts != 4 || d.snapshot.Routes[0].FeeBasis != hedge.ReceiptFee || d.snapshot.Routes[0].FeeRate != fixed("0.0007") || d.snapshot.Risk.Ask != fixed("70000") || d.snapshot.Risk.Bid != fixed("69990") || len(d.stocks) != 4 || d.expected[0] != 17 {
		t.Fatal("dispatch cut", d.history)
	}
	v.failure = "empty"
	checkLocal(t, w.step(ctx, time.Now(), false))
	if !d.open || len(v.sent) != 1 || len(d.stocks) != 4 || v.lookups != 1 {
		t.Fatal("uncertain order was released or resent")
	}
	v.failure = ""
	v.readonly = true
	checkLocal(t, w.step(ctx, time.Now(), false))
	if d.open || len(v.sent) != 1 || v.lookups != 2 || len(d.stocks) != 6 || len(d.observed) != 2 || d.observed[1].Reason != hedge.Received {
		t.Fatal("missing recovery")
	}
	// A cheaper account may trade. A dearer one stops everything new: no
	// balance is renewed, nothing is reserved and nothing is sent.
	for rate, sent := range map[string]int{"0": 1, "0.0007": 1, "0.00070001": 0, "0.001": 0} {
		w, d, v := trialTest(t)
		v.fee = fixed(rate)
		checkLocal(t, w.step(ctx, time.Now(), false))
		if len(v.sent) != sent || (len(d.stocks) == 0) != (sent == 0) {
			t.Fatal("wrong decision at rate", rate, len(v.sent), len(d.stocks))
		}
	}
	old := d.intent.ClientID()
	w, d, v = trialTest(t)
	v.batch = "batch-b"
	checkLocal(t, w.step(ctx, time.Now(), false))
	if old == d.intent.ClientID() {
		t.Fatal("cross-reset duplicate")
	}
	// The round is part of the ID. A restart inside one round repeats the ID,
	// so the store answers with the original plan and nothing is sent twice.
	for round, same := range map[int64]bool{0: true, 1: false} {
		w, d, v = trialTest(t)
		d.cut.round = round
		checkLocal(t, w.step(ctx, time.Now(), false))
		if (old == d.intent.ClientID()) != same || len(v.sent) != 1 {
			t.Fatal("round and order ID disagree", round, d.intent)
		}
	}
}

func TestTestnetReadOnly(t *testing.T) {
	ctx := t.Context()
	for _, fail := range []string{"", "book", "origin", "validate", "rules"} {
		w, d, v := trialTest(t)
		v.readonly = true
		d.fail, v.failure = fail, fail
		if fail == "rules" {
			v.rules.Quantity.Max = fixed("0.00001")
		}
		err := w.step(ctx, time.Now(), true)
		if fail == "" {
			checkLocal(t, err)
			checkLocal(t, w.step(ctx, time.Now(), false))
			if len(v.validated) != 2 || v.validated[0].Side != venue.Buy || v.validated[1].Side != venue.Sell || v.validated[0].Limit != fixed("70000") || v.validated[1].Limit != fixed("69990") || v.validated[0].Quantity != fixed("0.00008") || v.validated[0].Key == v.validated[1].Key {
				t.Fatal("wrong preflight", v.validated)
			}
		} else if err == nil {
			t.Fatal("accepted", fail)
		}
		if len(v.sent) != 0 || d.open || len(d.queue) != 0 {
			t.Fatal("preflight dispatched")
		}
	}
}

// A new process does not remember the numbers of the book. After the testnet was
// emptied its first round still compares the balances with the ledger and ends
// the worker. An order of the old batch comes first: it is never found again, so
// the balances are not read, but not renewed either.
func TestTestnetResetRestart(t *testing.T) {
	w, d, v := trialTest(t)
	v.wallets[0].Available = fixed("9")
	if err := w.step(t.Context(), time.Now(), true); !errors.Is(err, errIsolation) || len(d.stocks) != 0 || len(v.validated) != 0 {
		t.Fatal("other balances accepted", err, d.stocks)
	}
	w, d, v = trialTest(t)
	checkLocal(t, w.step(t.Context(), time.Now(), false))
	before := len(d.stocks)
	v.wallets[0].Available, v.failure = fixed("9"), "empty"
	if err := w.step(t.Context(), time.Now(), true); err != nil || !d.open || len(d.stocks) != before || len(v.sent) != 1 {
		t.Fatal("order released, sent again, or balances renewed", err, len(d.stocks))
	}
}

func TestTestnetFailClosed(t *testing.T) {
	ctx := t.Context()
	for _, fail := range []string{"lease", "pending", "unsent", "cut", "latecut", "snapshot", "wallet", "ledger", "mismatch", "due", "wrong-pair", "origin", "book", "lock", "control", "reserve", "commit", "validate", "late-origin", "claim-commit", "lost", "stop", "denied", "replay", "stale", "excess", "no-range", "late-range", "expired-range", "late-expired", "reserve-unpriced", "acquire-unpriced"} {
		t.Run(fail, func(t *testing.T) {
			w, d, v := trialTest(t)
			d.fail, v.failure = fail, fail
			var silent bool
			switch fail {
			case "wallet":
				v.wallets = nil
			case "mismatch":
				v.wallets[0].Available = fixed("9")
			case "wrong-pair":
				d.dueList[0].Instrument = "X/Y"
			case "stop":
				d.control.Halted = true
				silent = true
			case "lost", "no-range", "late-range", "expired-range", "late-expired", "reserve-unpriced", "acquire-unpriced":
				silent = true
			case "denied":
				d.result.ID = 0
				silent = true
			case "replay":
				d.result.Replay = true
				silent = true
			case "stale":
				d.queue = []hedge.Unsent{{ID: 1, Intent: hedge.Intent{Key: wheelKey(), Trigger: "old"}}}
				silent = true
			case "excess":
				d.queue = []hedge.Unsent{{}, {}}
			}
			err := w.step(ctx, time.Now(), false)
			if (err == nil) != silent || len(v.sent) > 0 || fail == "stale" && len(d.queue) > 0 || fail == "lost" && !d.open || (fail == "no-range" || fail == "expired-range") && d.snapshot.Intent.Valid() {
				t.Fatal("unexpected write or status", err, d.history)
			}
		})
	}
}
