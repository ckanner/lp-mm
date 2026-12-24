package bootstrap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/books"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Simulate only the primary's durable cuts. The actual gate, simulator,
// order reconciliation and recovery policy run unmodified.
type wheelDB struct {
	*seedTrace
	hedge.ControlStore
	w                            *localWheel
	control                      hedge.Control
	signal                       ops.Signal
	history                      []string
	fail                         string
	position                     risk.Position
	result                       postgres.HedgeResult
	intent                       hedge.Intent
	dueList                      []postgres.RiskWake
	queue                        []hedge.Unsent
	open, noLease, tx            bool
	checkErr, claimErr, finalErr error
	permit                       hedge.Permit
	probe                        hedge.Probe
	observed                     []hedge.Observation
	workers                      []string
	btc, usdt                    string
	nextQty                      string
	nextSide                     venue.Side
	prior                        hedge.Prior
	nextGeneration               int64
}

func (d *wheelDB) stage(step string, tx bool) error {
	d.t.Helper()
	if tx != d.tx {
		d.t.Fatal("wrong transaction", step)
	}
	d.history = append(d.history, step)
	if step == d.fail {
		return errStep
	}
	return nil
}
func (d *wheelDB) change(ctx context.Context, fn func(context.Context, localFacts) error) error {
	if d.tx {
		d.t.Fatal("nested")
	}
	d.tx = true
	defer func() { d.tx = false }()
	return fn(ctx, d)
}
func (d *wheelDB) decide(_ context.Context, fn func(wheelFacts) error) error {
	if d.tx {
		d.t.Fatal("nested")
	}
	d.tx = true
	err := fn(d)
	d.tx = false
	if err == nil && d.fail == "commit" {
		return postgres.ErrCommitUnknown
	}
	return err
}
func (d *wheelDB) ExecutionState(_ context.Context, entity string) (hedge.Control, error) {
	if entity != issuer {
		d.t.Fatal("control scope")
	}
	return d.control, d.stage("control", d.tx)
}
func (d *wheelDB) AckHalt(_ context.Context, c hedge.Control, id, writer string) error {
	if c != d.control || id != worker || writer != d.w.writer {
		d.t.Fatal("ack scope")
	}
	return d.stage("ack", false)
}
func (d *wheelDB) ReadBalances(_ context.Context, s ops.Operator, q books.BalanceQuery) (books.BalancePage, error) {
	if !s.Valid() || !s.EntityWide() || s.Entity != issuer || s.Actor != venueActor || !slices.Equal(s.Grants, []string{"BALANCE_READ"}) || q != (books.BalanceQuery{Tab: "balances", Category: "VENUE"}) {
		d.t.Fatal("wallet scope")
	}
	return books.BalancePage{Entity: issuer, Tab: "balances", Items: []books.Balance{{Venue: "alpha", Category: "VENUE", LedgerKey: "inventory", Currency: "BTC", Amount: d.btc}, {Venue: "alpha", Category: "VENUE", LedgerKey: "inventory", Currency: "USDT", Amount: d.usdt}}}, d.stage("ledger", true)
}
func (d *wheelDB) ConfirmStockPair(context.Context, [2]postgres.Stock, int64) (bool, error) {
	d.t.Fatal("unexpected inventory recovery")
	return false, errStep
}
func (d *wheelDB) OpenFeed(_ context.Context, k market.Source) (int64, error) {
	if k != feed() {
		d.t.Fatal("open scope")
	}
	d.nextGeneration++
	return d.nextGeneration, d.stage("open", false)
}
func (d *wheelDB) CloseFeed(_ context.Context, k market.Source, id int64) error {
	if k != feed() || id != d.nextGeneration {
		d.t.Fatal("close scope")
	}
	return d.stage("close", false)
}
func (d *wheelDB) PublishBook(_ context.Context, b market.Snapshot) error {
	if b.Source != feed() || b.Session != d.nextGeneration || !b.Complete(5) || b.At.After(time.Now()) {
		d.t.Fatal("published book")
	}
	d.books = append(d.books, b)
	return d.stage("depth", false)
}
func (d *wheelDB) DueRisk(_ context.Context, entity string, at time.Time, after postgres.RiskWake, max int32) ([]postgres.RiskWake, error) {
	if entity != issuer || at.IsZero() || after != (postgres.RiskWake{}) || max != 2 {
		d.t.Fatal("due scope")
	}
	return d.dueList, d.stage("due", false)
}
func (d *wheelDB) UnsentHedges(_ context.Context, entity string, after int64, max int32) ([]hedge.Unsent, error) {
	if entity != issuer || after != 0 || max != 2 {
		d.t.Fatal("queue scope")
	}
	return d.queue, d.stage("unsent", false)
}
func (d *wheelDB) HasOpenProbes(_ context.Context, entity string) (bool, error) {
	if entity != issuer {
		d.t.Fatal("probe scope")
	}
	return d.open, d.stage("pending", false)
}
func (d *wheelDB) LockPosition(_ context.Context, k risk.Key) (risk.Position, error) {
	if k != wheelKey() {
		d.t.Fatal("position scope")
	}
	return d.position, d.stage("lock", true)
}
func (d *wheelDB) ReserveHedge(_ context.Context, r postgres.HedgeRequest) (postgres.HedgeResult, error) {
	if d.w.view.Load() != nil || len(r.Routes) != 1 || !r.Routes[0].Valid(wheelKey()) || r.Routes[0].Trading != "desk" || r.Routes[0].Inventory != "inventory" || r.Routes[0].Expense != "expense" ||
		r.Routes[0].FeeBasis != hedge.QuoteFee || r.Routes[0].Session != d.nextGeneration || r.Routes[0].Revision != 1 || r.Routes[0].SendInterval != time.Millisecond ||
		r.Marks[symbol].Short.Cmp(r.Risk.Ask) <= 0 || r.Risk.USDPerBase != r.Marks[symbol] || r.Risk.USDPerQuote != fixed("1.0001") || r.Risk.Bid != d.w.book.Bids[0].Price || r.Risk.Ask != d.w.book.Asks[0].Price ||
		r.Risk.Config.Short.Band != fixed("0.1") || r.Risk.Config.Long.Band != fixed("0.1") || !r.Risk.VenueAvailable {
		d.t.Fatal("reservation scope")
	}
	d.intent = r.Intent
	if d.result.ID != 0 {
		d.queue = []hedge.Unsent{{ID: d.result.ID, Intent: r.Intent}}
	}
	return d.result, d.stage("reserve", true)
}
func (d *wheelDB) WithdrawHedge(_ context.Context, i hedge.Intent, actor, reason string) (postgres.Result, error) {
	if len(d.queue) != 1 || i != d.queue[0].Intent || actor != worker || reason != "STALE_PLAN" || d.open {
		d.t.Fatal("withdraw scope")
	}
	d.queue = nil
	return postgres.Result{ID: 1}, d.stage("withdraw", true)
}
func (d *wheelDB) check(_ context.Context, c hedge.Control, node string, p hedge.Permit) error {
	if c != d.control || node != worker || p.Intent != d.intent {
		d.t.Fatal("permit scope")
	}
	if p.OrderID == 0 {
		checkLocal(d.t, d.stage("admit", false))
		return d.checkErr
	}
	if p != d.permit || !d.open {
		d.t.Fatal("missing committed claim")
	}
	checkLocal(d.t, d.stage("enter", false))
	return d.finalErr
}
func (d *wheelDB) AcquireHedge(_ context.Context, r postgres.HedgeRequest) (hedge.Permit, error) {
	if len(d.queue) != 1 || r.Intent != d.queue[0].Intent || d.open || d.w.view.Load() != nil {
		d.t.Fatal("invalid acquisition")
	}
	checkLocal(d.t, d.stage("acquire", false))
	if d.claimErr != nil {
		return hedge.Permit{}, d.claimErr
	}
	price := r.Risk.Ask
	if d.nextSide == venue.Sell {
		price = r.Risk.Bid
	}
	o := venue.Order{Key: venue.Key{Venue: "alpha", Account: "demo", Pair: symbol, ClientID: r.Intent.ClientID()}, Side: d.nextSide, Quantity: fixed(d.nextQty), Limit: price}
	now := time.Now().UTC().Truncate(time.Microsecond)
	d.permit = hedge.Permit{Intent: r.Intent, Order: o, OrderID: d.queue[0].ID, ControlID: 3, RouteRevision: 1, Claimed: now, Deadline: now.Add(time.Minute)}
	if d.fail == "expired" {
		d.permit.Claimed, d.permit.Deadline = now.Add(-2*time.Millisecond), now.Add(-time.Millisecond)
	}
	d.probe = hedge.Probe{Intent: r.Intent, OrderID: d.permit.OrderID, Order: o, Dispatched: d.permit.Claimed}
	d.prior = hedge.Prior{}
	d.queue, d.open, d.dueList = nil, true, nil
	if d.fail == "claim-commit" {
		return hedge.Permit{}, postgres.ErrCommitUnknown
	}
	return d.permit, nil
}
func (d *wheelDB) ClaimProbe(_ context.Context, entity, id string, lease time.Duration) (hedge.Probe, error) {
	if entity != issuer || lease != 3*time.Second {
		d.t.Fatal("lease")
	}
	if err := d.stage("lease", false); err != nil {
		return hedge.Probe{}, err
	}
	if !d.open || d.noLease {
		return hedge.Probe{}, nil
	}
	p := &d.probe
	p.ID++
	p.Attempt++
	p.Worker = id
	p.Started = p.Dispatched.Add(time.Second)
	d.workers = append(d.workers, id)
	return *p, nil
}
func (d *wheelDB) FinishProbe(_ context.Context, p hedge.Probe, o hedge.Observation) (hedge.ProbeResult, error) {
	if p != d.probe {
		d.t.Fatal("probe changed")
	}
	d.observed = append(d.observed, o)
	r, err := p.Report(o)
	checkLocal(d.t, err)
	a := hedge.Assess(hedge.Plan{Intent: p.Intent, Order: p.Order, FeeBasis: hedge.QuoteFee}, d.prior, r)
	d.prior = hedge.Prior{Progress: a.Progress, State: a.State, Filled: a.Filled, Fills: append(d.prior.Fills, a.Fresh...)}
	d.open = !a.State.Terminal()
	return hedge.ProbeResult{Probe: p, Reason: o.Reason, Assessment: a, Manual: o.Escalated}, d.stage("finish", false)
}

func wheelTest(t *testing.T, mode string) (*localSites, *wheelDB) {
	t.Helper()
	seed := &seedTrace{t: t}
	r := testSites(t, seed)
	w, err := configureWheel(r.localScenario, t.TempDir(), mode, "")
	checkLocal(t, err)
	r.wheel = w
	d := &wheelDB{seedTrace: seed, w: w, btc: "2", usdt: "200000", nextQty: "0.05", nextSide: venue.Buy, nextGeneration: 42,
		control:  hedge.Control{Entity: issuer, Revision: 1, ID: "initialize", Writer: r.writer, ChangedAt: time.Now().Add(-time.Second)},
		position: risk.Position{Key: wheelKey(), Revision: 3, ControlID: 11},
		result:   postgres.HedgeResult{Result: postgres.Result{ID: 1}},
	}
	r.source, r.syncSource = d, d
	r.inputs = r.localScenario.snapshot(d.nextGeneration)
	g := hedge.NewGate(issuer, worker, r.writer)
	t.Cleanup(g.Revoke)
	checkLocal(t, g.Sync(t.Context(), d))
	w.bind(g, r.inputs, d, d.check, func(entity, key string, s ops.Signal) bool {
		if key != "sweep" || entity != issuer || s.Until.Sub(s.At) != 15*time.Second {
			t.Fatal("signal")
		}
		d.signal = s
		return true
	})
	d.history = nil
	return r, d
}
func (d *wheelDB) tick() { d.t.Helper(); checkLocal(d.t, d.w.tick(d.t.Context(), time.Time{})) }
func (d *wheelDB) due() {
	d.dueList = []postgres.RiskWake{{Key: wheelKey(), At: time.Now().UTC().Add(-time.Second)}}
}
func (d *wheelDB) halt() {
	d.control = hedge.Control{Entity: issuer, Revision: 2, ID: "stop", ChangedAt: time.Now().UTC(), Halted: true}
	checkLocal(d.t, d.w.gate.Sync(d.t.Context(), d))
}
func (d *wheelDB) note(expected wheelNote) {
	d.t.Helper()
	file := filepath.Join(d.w.root, "hedge.json")
	b, err := os.ReadFile(file)
	checkLocal(d.t, err)
	stat, err := os.Stat(file)
	checkLocal(d.t, err)
	writes := 0
	for _, e := range d.w.sim.Trace() {
		if e.Kind != "WRITE" {
			continue
		}
		writes++
		expected.WriteUs = e.At.UnixMicro()
		content := strings.Join([]string{e.Key.Venue, e.Key.Account, e.Key.Pair, e.Key.ClientID, string(e.Side), e.Quantity, e.Limit, strconv.FormatInt(expected.WriteUs, 10)}, "|")
		digest := sha256.Sum256([]byte(content))
		expected.WriteHash = hex.EncodeToString(digest[:])
	}
	if writes != expected.Writes {
		d.t.Fatal("wrong write count")
	}
	want, err := json.Marshal(expected)
	checkLocal(d.t, err)
	if stat.Mode().Perm() != 0600 || string(b) != string(want)+"\n" || expected != d.w.note {
		d.t.Fatal("incorrect evidence")
	}
}

func TestWheelIsolation(t *testing.T) {
	x := localExample(t)
	w, err := configureWheel(x, t.TempDir(), "", "")
	if err != nil || w != nil || x.approval.Limits[0].ShortBand != "0" {
		t.Fatal("implicit trading")
	}
	for _, mode := range []string{"auto ", "bogus", "AUTO", "lost", "partial", "auto"} {
		materials := ""
		if mode == "auto" || mode == "lost" || mode == "partial" {
			materials = "bound"
		}
		if v, err := configureWheel(x, t.TempDir(), mode, materials); v != nil || !errors.Is(err, errIsolation) {
			t.Fatal("not isolated")
		}
	}
	localHedge = "unknown"
	t.Cleanup(func() { localHedge = "" })
	if assemble(t.Context(), localSetup{}, localCluster{}, secret(), secret()) != errIsolation {
		t.Fatal("unknown option")
	}
	r, d := wheelTest(t, "auto")
	limit := r.approval.Limits[0]
	if limit.LongBand != "0.1" || limit.ShortBand != "0.1" || limit.ShortWaitMS != "8000" || limit.LongWaitMS != "8000" || limit.Minimum != "0.0001" || limit.MaxExcessMS != "10000" {
		t.Fatal("approval")
	}
	if _, _, ok := limit.Control(issuer, 1); !ok {
		t.Fatal("invalid risk policy")
	}
	active := localStore{postgres.New(&fakeDatabase{t: t})}
	called := false
	checkLocal(t, active.decide(t.Context(), func(f wheelFacts) error { called = f != nil; return nil }))
	if !called {
		t.Fatal("transaction")
	}
	jobs := r.jobs(func(ctx context.Context, _ time.Time) error { return d.w.gate.Sync(ctx, d) })
	if len(jobs) != 3 || jobs[0].period != 250*time.Millisecond || !jobs[0].monitor || jobs[1].period != 250*time.Millisecond || !jobs[1].monitor || jobs[2].period != time.Minute || !jobs[2].monitor {
		t.Fatal("ticker")
	}
	for _, job := range jobs {
		checkLocal(t, job.work(t.Context(), time.Now()))
	}
	if d.signal.State != "ONLINE" || d.signal.Pending || !reflect.DeepEqual(r.snapshot(issuer).Live, r.inputs.Live) || r.snapshot("other").Live != nil {
		t.Fatal("missing fresh feed")
	}
	d.note(wheelNote{Mode: "auto"})
	d.fail = "control"
	if !errors.Is(r.run(t.Context(), nil), errStep) {
		t.Fatal("started before successful heartbeat")
	}
}
