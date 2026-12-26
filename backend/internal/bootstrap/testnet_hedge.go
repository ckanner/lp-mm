package bootstrap

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// testnetTerms are what the venue account reported when the database was
// seeded. The balances open the books once and are never stored or reread.
type testnetTerms struct {
	FeeRate string
	UntilUS int64
	opening []postgres.Stock
}

func (t testnetTerms) valid(seeded time.Time) bool {
	rate, err := amount.Parse(t.FeeRate, amount.MaxScale)
	return err == nil && rate.String() == t.FeeRate && t.UntilUS > seeded.UnixMicro()
}

// This dedicated batch requires an unused testnet wallet with both assets.
// Establish the same opening balances for the journals and the stock CAS.
// Never top up the local ledger from later snapshots.
func readTestnet(ctx context.Context, client testnetVenue) (testnetTerms, error) {
	_, wallet, rate, err := client.Snapshot(ctx)
	if err != nil {
		return testnetTerms{}, err
	}
	rows, err := wheelWallet(wallet)
	if err != nil || rows[0].Available.Sign() <= 0 || rows[1].Available.Sign() <= 0 {
		return testnetTerms{}, errIsolation
	}
	return testnetTerms{FeeRate: rate.String(), UntilUS: client.ExpiresUS(), opening: rows}, nil
}

type testnetStore interface {
	hedge.ProbeStore
	HasOpenProbes(context.Context, hedge.Scope) (bool, error)
	UnsentHedges(context.Context, hedge.Scope, int64, int32) ([]hedge.Unsent, error)
	DueRisk(context.Context, string, risk.Desk, time.Time, postgres.RiskWake, int32) ([]postgres.RiskWake, error)
	LoadBook(context.Context, market.Source, int64) (market.Snapshot, error)
	AcquireHedge(context.Context, postgres.HedgeRequest) (hedge.Permit, error)
	RecordDecline(context.Context, hedge.Permit, venue.Evidence) error
	change(context.Context, func(context.Context, localFacts) error) error
	decide(context.Context, func(wheelFacts) error) error
}

type testnetWorker struct {
	next         time.Time
	warmRevision int64
	round        int64
	rules        spot.Rules
	fee          amount.Decimal // Approved ceiling for the account's taker rate.
	client       testnetVenue
	db           testnetStore
	gate         *hedge.Gate
	check        hedge.CheckWrite
	inputs       desk.Inputs
	cut          func(context.Context) (testnetCut, error)
	keep         func(context.Context, time.Time) error
}

type testnetCut struct {
	revision, round int64
	at              time.Time
	leader, stopped bool
}

// The singleton generation is pinned only after all first observations.
// A canceled IOC (including a partial) or a refusal needs operator review.
// Every confirmation, like every plan withdrawn before it was sent, starts a
// new round. Both numbers only grow, and an index gives the last of each.
// Within one round the same exposure keeps the same order ID.
func testnetInventory() string {
	return `SELECT b.revision,clock_timestamp(),
 EXISTS(SELECT 1 FROM (` + postgres.LeasedMarketHeads() + `) h WHERE h.venue=b.venue AND h.pair=$2 AND h.generation=$3
 AND h.origin='testnet' AND h.sandbox_until > (extract(epoch FROM clock_timestamp())*1000000)::bigint),
 ` + postgres.OpenEnding("b.entity_id", "b.venue", "b.venue_account") + `,
 coalesce((SELECT max(w.plan_id) FROM hedge_withdrawals w WHERE w.entity_id=b.entity_id),0)
  +coalesce((SELECT max(c.id) FROM ops_commands c WHERE c.entity_id=b.entity_id AND c.action='HEDGE_RESUME'),0)
 FROM hedge_inventory b JOIN hedge_inventory q USING(entity_id,venue,venue_account,ledger_key,revision)
 WHERE b.entity_id=$1 AND b.venue=$4 AND b.venue_account='` + hedgeAccount + `' AND b.ledger_key='inventory'
 AND b.asset='BTC' AND q.asset='USDT'`
}

func (r persistentService) testnetState(ctx context.Context) (testnetCut, error) {
	var cut testnetCut
	err := pgx.BeginTxFunc(ctx, r.db.control, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, testnetInventory(), issuer, symbol, r.inputs.Live[feed()], feed().Venue).Scan(&cut.revision, &cut.at, &cut.leader, &cut.stopped, &cut.round)
	})
	return cut, err
}

func (r persistentService) testnetWorker(gate *hedge.Gate) *testnetWorker {
	if r.mode != "testnet" || r.sandbox == nil || gate == nil {
		return nil
	}
	return &testnetWorker{client: r.sandbox, db: localStore{r.trading}, gate: gate, check: r.control.CheckHedgeWrite, inputs: r.inputs, cut: r.testnetState, keep: r.keepPause, fee: fixed(r.approval.Sources[0].FeeRate)}
}

// A pause the exchange asked for is no failure of the account, so it does not
// end the process. But the last balances stay valid for up to a minute, and no
// hedge can be sent. Close the feed at once, which stops quoting and trading.
// The worker opens it again after the pause. A first round is not done either.
func (w *testnetWorker) cycle(ctx context.Context, now time.Time) error {
	if w == nil {
		return errIsolation
	}
	var err error
	if !w.client.PausedUntil().After(now) {
		err = w.pass(ctx, now)
	}
	until := w.client.PausedUntil()
	if !until.After(now) || err != nil && !errors.Is(err, venue.ErrUnavailable) {
		return err
	}
	if err := w.keep(ctx, until); err != nil {
		return err
	}
	return errDepthDisconnected
}

// A single goroutine consumes both hints and ticks. A hint is never
// permission to dispatch, nor a reason to query the venue while idle.
func (w *testnetWorker) pass(ctx context.Context, now time.Time) error {
	if now.Before(w.next) {
		if w.warmRevision == 0 || !w.client.OrdersEnabled() {
			return nil
		}
		return w.due(ctx, now, true)
	}
	initial := w.next.IsZero()
	w.next = now.Add(5 * time.Second)
	return w.step(ctx, now, initial)
}

// A trusted /order acknowledgement never closes the dispatch. Use only
// original-ID REST evidence and reconciled trades to post to the ledger.
// Until that transaction has closed the probe, do not refresh free funds.
func (r persistentService) recoverPending(ctx context.Context) error {
	return recoverTestnet(ctx, r.trading, r.sandbox)
}

func recoverTestnet(ctx context.Context, db hedge.ProbeStore, reader venue.OrderLookup) error {
	read := hedge.Recovery{Store: db, Policy: hedge.ProbePolicy{
		Lease: 40 * time.Second, Initial: 5 * time.Second, Maximum: time.Minute,
		EscalateAfter: 2 * time.Minute, EscalateAttempts: 5,
	}, Resolve: func(venue.Key) (spot.Route, venue.OrderLookup, error) {
		route := spot.Route{Venue: feed().Venue, Account: hedgeAccount, Rules: spot.Rules{Pair: symbol}, Now: time.Now, AuthoritativeHistory: true}
		return route, probeReader{reader}, nil
	}}
	_, err := read.RunOne(ctx, tradingDesk(), worker)
	return err
}

func (w *testnetWorker) step(ctx context.Context, now time.Time, initial bool) error {
	w.warmRevision = 0
	if err := recoverTestnet(ctx, w.db, w.client); err != nil {
		return err
	}
	if open, err := w.db.HasOpenProbes(ctx, tradingDesk()); err != nil || open {
		return err
	}
	// Only a never-dispatched reservation can have survived to the next pass.
	// Withdraw under the plan lock. Never recycle it into a fresh send.
	pending, err := w.db.UnsentHedges(ctx, tradingDesk(), 0, 2)
	if err != nil {
		return err
	}
	if len(pending) > 1 || len(pending) == 1 && pending[0].Key != wheelKey() {
		return errIsolation
	}
	if len(pending) == 1 {
		err = w.db.decide(ctx, func(f wheelFacts) error {
			_, err := f.WithdrawHedge(ctx, pending[0].Intent, worker, "STALE_PLAN")
			return err
		})
		if err == nil {
			slog.Warn("已撤回一笔从未发送的对冲预留，敞口仍在。下一轮按当前持仓重算，换新编号", "order", pending[0].ClientID())
		}
		return err
	}
	cut, err := w.cut(ctx)
	if err != nil {
		return err
	}
	rules, wallet, rate, err := w.client.Snapshot(ctx)
	if !initial && errors.Is(err, venue.ErrUnavailable) {
		// One lost read closes the book at once. The next generation starts
		// with a full account check, and a failure there ends the process.
		if ctx.Err() == nil {
			slog.Warn("测试网账户读取失败，停报并重新核对账户")
		}
		return errors.Join(errDepthDisconnected, err)
	}
	if err != nil {
		return err
	}
	if rate.Cmp(w.fee) > 0 {
		// Quotes and hedges were approved at the lower rate. Leave the last
		// balances to expire, which refuses new business with its own reason.
		slog.Warn("测试网账户手续费率高于授权，库存停止刷新，报价与对冲暂停", "actual", rate.String(), "approved", w.fee.String())
		return nil
	}
	rows, err := wheelWallet(wallet)
	if err != nil {
		return err
	}
	err = w.db.change(ctx, func(ctx context.Context, f localFacts) error {
		if err := checkVenueLedger(ctx, f, rows); err != nil {
			return err
		}
		return observeLocal(ctx, f, rows, cut.at, cut.revision)
	})
	if err != nil {
		return err
	}
	w.warmRevision, w.round, w.rules = cut.revision+1, cut.round, rules
	if initial && w.client.PreflightOnly() && !cut.stopped {
		return w.preflight(ctx, rules)
	}
	if initial || !cut.leader || cut.stopped || !w.client.OrdersEnabled() {
		return nil
	}
	return w.due(ctx, now, false)
}

func (w *testnetWorker) due(ctx context.Context, now time.Time, fast bool) error {
	due, err := w.db.DueRisk(ctx, issuer, risk.TradingDesk, now, postgres.RiskWake{}, 2)
	if err != nil || len(due) == 0 {
		return err
	}
	if len(due) != 1 || due[0].Key != wheelKey() || due[0].At.After(now) {
		return errIsolation
	}
	if fast {
		cut, err := w.cut(ctx)
		if err != nil || !cut.leader || cut.stopped || cut.revision != w.warmRevision || cut.round != w.round || !cut.at.Before(w.next) {
			return err
		}
		if open, err := w.db.HasOpenProbes(ctx, tradingDesk()); err != nil || open {
			return err
		}
		if held, err := w.db.UnsentHedges(ctx, tradingDesk(), 0, 2); err != nil || len(held) != 0 {
			return err
		}
	}
	// Invalidate before attempting any reservation, including unknown commits.
	// A new attempt requires a reconciled snapshot and original-order recovery.
	w.warmRevision = 0
	book, err := w.book(ctx)
	if err != nil {
		return err
	}
	return w.reserve(ctx, w.rules, book)
}

func (w testnetWorker) book(ctx context.Context) (market.Snapshot, error) {
	book, err := w.db.LoadBook(ctx, feed(), w.inputs.Live[feed()])
	if err == nil && book.Origin != "testnet" {
		return market.Snapshot{}, errIsolation
	}
	return book, err
}

func (w testnetWorker) reserve(ctx context.Context, rules spot.Rules, book market.Snapshot) error {
	c := w.inputs.Controls[symbol]
	req, ok := hedgeInput(c.Config, book, time.Now())
	if !ok {
		// The position stays open and due. A later round tries again as soon
		// as the book carries a live USDT/USD range.
		return nil
	}
	route := spot.Route{Venue: feed().Venue, Account: hedgeAccount, Rules: rules, Enabled: true, AuthoritativeHistory: true, Starts: c.At, Ends: c.Until, Now: time.Now, MaxAge: 5 * time.Second}
	req.Routes = []hedge.Route{{Route: route, Revision: 1, Session: book.Session, Trading: "desk", Inventory: "inventory", Expense: "expense",
		FeeBasis: hedge.ReceiptFee, FeeRate: w.fee, SendInterval: time.Second}}
	var result postgres.HedgeResult
	err := w.db.decide(ctx, func(f wheelFacts) error {
		p, err := f.LockPosition(ctx, wheelKey())
		if err != nil {
			return err
		}
		c, err := f.ExecutionState(ctx, issuer)
		if err != nil || c.Halted {
			return err
		}
		// The same exposure in the same round of one isolated reset batch has
		// the same ID. Never use changing policy, time, feed or worker as an ID.
		scope := sha256.Sum256([]byte(fmt.Sprintf("%d/%s", w.client.UID(), w.client.Batch())))
		req.Intent = hedge.Intent{Key: p.Key, Trigger: fmt.Sprintf("testnet-%x-%d-%d", scope[:16], p.Revision, w.round)}
		result, err = f.ReserveHedge(ctx, req)
		return err
	})
	if errors.Is(err, risk.ErrUnpriced) {
		// The range ran out while the decision waited for its locks.
		slog.Warn("对冲预留时没有有效估值，敞口保留到下一轮")
		return nil
	}
	if err != nil || result.Replay || result.ID == 0 {
		return err
	}
	// Test the exact reserved order outside the transaction. AcquireHedge
	// rechecks risk, book and wallet under lock before the sole write permit.
	if err = w.client.Validate(ctx, result.Order); err != nil {
		return err
	}
	claim := func(ctx context.Context, _ hedge.Intent) (hedge.Permit, error) {
		// Validation can span several book updates. Refresh the reference
		// prices for the new risk decision, never the reserved IOC limit.
		current, err := w.book(ctx)
		if err != nil {
			return hedge.Permit{}, err
		}
		fresh, ok := hedgeInput(c.Config, current, time.Now())
		if !ok {
			return hedge.Permit{}, venue.ErrUnavailable
		}
		fresh.Intent, fresh.Routes = req.Intent, req.Routes
		return w.db.AcquireHedge(ctx, fresh)
	}
	d := w.gate.Bind(w.authorize, claim, w.client, time.Now)
	d.Decline = w.db.RecordDecline
	_, err = d.Dispatch(ctx, req.Intent)
	if errors.Is(err, venue.ErrUnknown) || errors.Is(err, venue.ErrUnavailable) || errors.Is(err, risk.ErrUnpriced) {
		if !errors.Is(err, venue.ErrUnknown) {
			slog.Warn("对冲未获准发送。从未发送的预留在下一轮撤回", "order", result.Order.Key.ClientID, "reason", err)
		}
		return nil
	}
	return err
}

func (w testnetWorker) authorize(ctx context.Context, c hedge.Control, node string, p hedge.Permit) error {
	cut, err := w.cut(ctx)
	if err != nil {
		return err
	}
	if !cut.leader || cut.stopped || !w.client.OrdersEnabled() {
		return venue.ErrUnavailable
	}
	return w.check(ctx, c, node, p)
}

// Validate both minimal IOC orders on a dedicated /order/test session. No
// reservation or position change and no dispatcher for these identifiers.
func (w testnetWorker) preflight(ctx context.Context, rules spot.Rules) error {
	book, err := w.book(ctx)
	if err != nil {
		return err
	}
	for _, side := range []venue.Side{venue.Buy, venue.Sell} {
		price := book.Asks[0].Price
		if side == venue.Sell {
			price = book.Bids[0].Price
		}
		step := rules.Quantity.Step
		value, _ := step.Mul(price)
		minCost, _ := rules.MinNotional.Div(value, 0, amount.Ceiling)
		minLot, _ := rules.Quantity.Min.Div(step, 0, amount.Ceiling)
		quantity, _ := minCost.Max(minLot).Mul(step)
		i := hedge.Intent{Key: wheelKey(), Trigger: "preflight-" + w.client.Batch() + "-" + string(side)}
		o := venue.Order{Key: venue.Key{Venue: feed().Venue, Account: hedgeAccount, Pair: symbol, ClientID: i.ClientID()}, Side: side, Quantity: quantity, Limit: price}
		if !rules.Accepts(o) {
			return venue.ErrInvalid
		}
		if err := w.client.Validate(ctx, o); err != nil {
			return err
		}
	}
	return nil
}
