package bootstrap

import (
	"context"
	"reflect"
	"slices"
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

// hedgeDB simulates only the primary's durable cuts. The actual gate, order
// reconciliation and recovery policy run unmodified, in every build. The tests
// of the simulated venue put its own checks on top.
type hedgeDB struct {
	*seedTrace
	hedge.ControlStore
	scope                        func(postgres.HedgeRequest) bool // is this the reservation expected?
	busy                         func() bool                      // still showing a price while an order is claimed
	writer                       string
	control                      hedge.Control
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

func (d *hedgeDB) stage(step string, tx bool) error {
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
func (d *hedgeDB) change(ctx context.Context, fn func(context.Context, localFacts) error) error {
	if d.tx {
		d.t.Fatal("nested")
	}
	d.tx = true
	defer func() { d.tx = false }()
	return fn(ctx, d)
}
func (d *hedgeDB) decide(_ context.Context, fn func(wheelFacts) error) error {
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
func (d *hedgeDB) ExecutionState(_ context.Context, entity string) (hedge.Control, error) {
	if entity != issuer {
		d.t.Fatal("control scope")
	}
	return d.control, d.stage("control", d.tx)
}
func (d *hedgeDB) AckHalt(_ context.Context, c hedge.Control, id, writer string) error {
	if c != d.control || id != worker || writer != d.writer {
		d.t.Fatal("ack scope")
	}
	return d.stage("ack", false)
}
func (d *hedgeDB) ReadBalances(_ context.Context, s ops.Operator, q books.BalanceQuery) (books.BalancePage, error) {
	if !s.Valid() || !s.EntityWide() || s.Entity != issuer || s.Actor != venueActor || !slices.Equal(s.Grants, []string{"BALANCE_READ"}) || q != (books.BalanceQuery{Tab: "balances", Category: "VENUE"}) {
		d.t.Fatal("wallet scope")
	}
	return books.BalancePage{Entity: issuer, Tab: "balances", Items: []books.Balance{{Venue: "alpha", Category: "VENUE", LedgerKey: "inventory", Currency: "BTC", Amount: d.btc}, {Venue: "alpha", Category: "VENUE", LedgerKey: "inventory", Currency: "USDT", Amount: d.usdt}}}, d.stage("ledger", true)
}
func (d *hedgeDB) ConfirmStockPair(context.Context, [2]postgres.Stock, int64) (bool, error) {
	d.t.Fatal("unexpected inventory recovery")
	return false, errStep
}
func (d *hedgeDB) OpenFeed(_ context.Context, k market.Source) (int64, error) {
	if k != feed() {
		d.t.Fatal("open scope")
	}
	d.nextGeneration++
	return d.nextGeneration, d.stage("open", false)
}
func (d *hedgeDB) CloseFeed(_ context.Context, k market.Source, id int64) error {
	if k != feed() || id != d.nextGeneration {
		d.t.Fatal("close scope")
	}
	return d.stage("close", false)
}
func (d *hedgeDB) PublishBook(_ context.Context, b market.Snapshot) error {
	if b.Source != feed() || b.Session != d.nextGeneration || !b.Complete(5) || b.At.After(time.Now()) {
		d.t.Fatal("published book")
	}
	d.books = append(d.books, b)
	return d.stage("depth", false)
}
func (d *hedgeDB) DueRisk(_ context.Context, entity string, desk risk.Desk, at time.Time, after postgres.RiskWake, max int32) ([]postgres.RiskWake, error) {
	if entity != issuer || desk != risk.TradingDesk || at.IsZero() || after != (postgres.RiskWake{}) || max != 2 {
		d.t.Fatal("due scope")
	}
	return d.dueList, d.stage("due", false)
}

// ownScope accepts the account of the institutions' hedges and no other.
func ownScope(s hedge.Scope) bool { return reflect.DeepEqual(s, tradingDesk()) }

func (d *hedgeDB) UnsentHedges(_ context.Context, scope hedge.Scope, after int64, max int32) ([]hedge.Unsent, error) {
	if !ownScope(scope) || after != 0 || max != 2 {
		d.t.Fatal("queue scope")
	}
	return d.queue, d.stage("unsent", false)
}
func (d *hedgeDB) HasOpenProbes(_ context.Context, scope hedge.Scope) (bool, error) {
	if !ownScope(scope) {
		d.t.Fatal("probe scope")
	}
	return d.open, d.stage("pending", false)
}
func (d *hedgeDB) LockPosition(_ context.Context, k risk.Key) (risk.Position, error) {
	if k != wheelKey() {
		d.t.Fatal("position scope")
	}
	return d.position, d.stage("lock", true)
}
func (d *hedgeDB) ReserveHedge(_ context.Context, r postgres.HedgeRequest) (postgres.HedgeResult, error) {
	if d.scope == nil || !d.scope(r) {
		d.t.Fatal("reservation scope")
	}
	d.intent = r.Intent
	if d.result.ID != 0 {
		d.queue = []hedge.Unsent{{ID: d.result.ID, Intent: r.Intent}}
	}
	return d.result, d.stage("reserve", true)
}
func (d *hedgeDB) WithdrawHedge(_ context.Context, i hedge.Intent, actor, reason string) (postgres.Result, error) {
	if len(d.queue) != 1 || i != d.queue[0].Intent || actor != worker || reason != "STALE_PLAN" || d.open {
		d.t.Fatal("withdraw scope")
	}
	d.queue = nil
	return postgres.Result{ID: 1}, d.stage("withdraw", true)
}
func (d *hedgeDB) check(_ context.Context, c hedge.Control, node string, p hedge.Permit) error {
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
func (d *hedgeDB) AcquireHedge(_ context.Context, r postgres.HedgeRequest) (hedge.Permit, error) {
	if len(d.queue) != 1 || r.Intent != d.queue[0].Intent || d.open || d.busy != nil && d.busy() {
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
func (d *hedgeDB) ClaimProbe(_ context.Context, scope hedge.Scope, id string, lease time.Duration) (hedge.Probe, error) {
	if !ownScope(scope) || lease != 3*time.Second {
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
func (d *hedgeDB) FinishProbe(_ context.Context, p hedge.Probe, o hedge.Observation) (hedge.ProbeResult, error) {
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

// hedgeStore is a primary with one flat position, a fresh permission to send
// and one plan waiting for it. The venue account holds what its ledger says.
func hedgeStore(t *testing.T, writer string) *hedgeDB {
	t.Helper()
	return &hedgeDB{seedTrace: &seedTrace{t: t}, writer: writer, btc: "2", usdt: "200000", nextQty: "0.05", nextSide: venue.Buy, nextGeneration: 42,
		control:  hedge.Control{Entity: issuer, Revision: 1, ID: "initialize", Writer: writer, ChangedAt: time.Now().Add(-time.Second)},
		position: risk.Position{Key: wheelKey(), Revision: 3, ControlID: 11},
		result:   postgres.HedgeResult{Result: postgres.Result{ID: 1}},
	}
}
func (d *hedgeDB) due() {
	d.dueList = []postgres.RiskWake{{Key: wheelKey(), At: time.Now().UTC().Add(-time.Second)}}
}

// pricedBook is a book with prices of the test's own. A release has none.
func pricedBook(session, version int64, at time.Time) market.Snapshot {
	level := func(price, quantity string) market.Level {
		return market.Level{Price: fixed(price), Quantity: fixed(quantity)}
	}
	return market.Snapshot{Source: feed(), Origin: "testnet", Session: session, Version: version, At: at,
		Bids: []market.Level{level("69990", "1")}, Asks: []market.Level{level("70000", "0.05"), level("70039.96", "0.05"), level("70079.96", "1")},
		Peg: market.Peg{Bid: fixed("0.9999"), Ask: fixed("1.0001"), At: at, Until: at.Add(time.Minute), Version: version, Sources: "kraken"}}
}
