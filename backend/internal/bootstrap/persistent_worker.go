package bootstrap

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// The owner of the DB lease is the only publisher. A new generation fences
// old books even after a crash. Execution state and stop acknowledgements
// are read from the primary, never reset on process startup.
func (r persistentService) worker(ctx context.Context, ready func(context.Context) error) error {
	if r.sandbox != nil {
		if err := r.awaitVenue(ctx); err != nil {
			return err
		}
	}
	if r.sandbox != nil && r.sandbox.OrdersEnabled() {
		var stop func()
		r.wake, stop = r.notices.start(ctx)
		defer stop()
	}
	return r.runFeed(ctx, ready, r.depth)
}

// Only the testnet's own client reads the testnet.
func (r persistentService) depth(ctx context.Context, mode string, generation uint64, consume func(venue.Book) error) error {
	if mode == "testnet" && r.sandbox != nil {
		return r.sandbox.Depth(ctx, generation, consume)
	}
	return r.public(ctx, mode, generation, consume)
}

func (r persistentService) runFeed(ctx context.Context, ready func(context.Context) error, read depthReader) error {
	var trade *tradeWatch
	if r.sandbox != nil {
		trade = &tradeWatch{testnetVenue: r.sandbox}
		r.sandbox = trade
		if err := r.recoverPending(ctx); err != nil {
			return err
		}
	}
	generation, err := r.source.OpenFeed(ctx, feed())
	if errors.Is(err, postgres.ErrBusy) {
		slog.WarnContext(ctx, "行情开启等锁超时，稍后重试", "error", err)
		return errDepthDisconnected
	}
	if err != nil {
		return err
	}
	// Close the book before draining readers. Flush their final disconnects
	// only while the database still identifies this generation as the owner.
	store := func(c context.Context, name string, s ops.Signal) error { return r.storeSignal(c, generation, name, s) }
	quotes := read
	read, stopMonitoring := watchPublic(ctx, r.mode, read, store)
	defer stopMonitoring()
	var readers sync.WaitGroup
	defer readers.Wait()
	watching, stopPegs := context.WithCancel(ctx)
	defer stopPegs()
	if r.mode != synthetic {
		r.pegs = watchPeg(watching, quotes, &readers)
	}
	if r.sandbox != nil {
		readers.Go(func() { r.followDollars(watching) })
	}
	defer func() {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		closeFeed(clean, func() error { return r.trading.CloseFeed(clean, feed(), generation) })
	}()
	r.inputs = r.snapshot(generation)
	gate := hedge.NewGate(issuer, worker, r.writer)
	defer gate.Revoke()
	control := r.syncSource
	if r.sandbox == nil {
		control = simulationControl{control, r.db.control}
	}
	jobs := []localJob{
		{period: 250 * time.Millisecond, work: func(c context.Context, _ time.Time) error { return gate.Sync(c, control) }},
	}
	// Public depth alone says nothing about a balance. Without a venue account
	// or the injected book, nobody renews the inventory and nothing is quoted.
	if r.sandbox != nil || r.mode == synthetic {
		jobs = append(jobs, r.inventoryTask(gate))
	}
	reconcile := localJob{period: time.Minute, monitor: true}
	compare := r.readReconciliation
	if r.sandbox != nil {
		// The exchange may take its time. Readiness, hedging and the answer to
		// a stop order never wait for it.
		compare = venueRecon{r}.read
		first := make(chan struct{}, 1)
		first <- struct{}{}
		reconcile.wake, reconcile.later = first, true
	}
	reconcile.work = func(c context.Context, at time.Time) error {
		s, err := compare(c, at)
		return errors.Join(err, store(c, "reconciliation", s))
	}
	jobs = append(jobs, []localJob{
		{period: 5 * time.Second, work: func(c context.Context, at time.Time) error {
			s, err := r.readSweep(c, at)
			return errors.Join(err, store(c, "sweep", s))
		}, monitor: true},
		reconcile,
	}...)
	if trade != nil {
		jobs = append(jobs, localJob{period: 5 * time.Second, work: func(c context.Context, _ time.Time) error { return trade.save(c, store) }, monitor: true})
	}
	start := func(ctx context.Context) error {
		return r.schedule(ctx, jobs, func(ctx context.Context) error {
			if err := r.pin(ctx, generation); err != nil {
				return err
			}
			return ready(ctx)
		})
	}
	if r.mode == synthetic {
		return start(ctx)
	}
	return r.streamBooks(ctx, generation, start, read, &readers)
}

// closeFeed tries again for as long as somebody holds the row of the market. After
// that the book ends by its age and the next generation takes its place.
func closeFeed(ctx context.Context, end func() error) {
	for pause := testnetFirstPause; errors.Is(end(), postgres.ErrBusy); pause *= 2 {
		select {
		case <-ctx.Done():
			slog.WarnContext(ctx, "行情关闭等锁超时，留待到期")
			return
		case <-time.After(jitter(pause)):
		}
	}
}

func (r persistentService) inventoryTask(gate *hedge.Gate) localJob {
	if r.sandbox == nil {
		return r.syntheticInventory()
	}
	w := r.testnetWorker(gate)
	period := 5 * time.Second
	if r.wake != nil {
		period = 250 * time.Millisecond
	}
	return localJob{period: period, work: w.cycle, wake: r.wake}
}

// Persist a bounded pair of records per sensor without changing the
// installation schema. A stale writer cannot advance either record.
const writeObservation = `WITH owner AS (
    SELECT generation FROM market_heads WHERE venue=$6 AND pair=$7 AND generation=$8 FOR SHARE
), accepted AS (
    INSERT INTO lpmm_runtime_signals(name,observed,state,pending) SELECT $1,$2,$3,$4 FROM owner
    ON CONFLICT (name) DO UPDATE SET observed=excluded.observed,state=excluded.state,pending=excluded.pending
    WHERE lpmm_runtime_signals.observed<excluded.observed
       OR (lpmm_runtime_signals.observed=excluded.observed
           AND lpmm_runtime_signals.state='ONLINE' AND excluded.state='DISCONNECTED')
    RETURNING name,observed,state
)
INSERT INTO lpmm_runtime_signals(name,observed,state,pending)
SELECT a.name||'-last-online',v.last_at,'ONLINE',false FROM accepted a
CROSS JOIN LATERAL (SELECT greatest(CASE WHEN a.state='ONLINE' THEN a.observed END,
    $5::timestamptz,(SELECT observed FROM lpmm_runtime_signals WHERE name=a.name AND state='ONLINE'))) v(last_at)
WHERE v.last_at<=a.observed
ON CONFLICT (name) DO UPDATE SET observed=excluded.observed
WHERE lpmm_runtime_signals.observed<excluded.observed`

const readObservation = `SELECT s.observed,s.state,s.pending,h.observed FROM lpmm_runtime_signals s
LEFT JOIN lpmm_runtime_signals h ON h.name=s.name||'-last-online' AND h.state='ONLINE' AND h.observed<=s.observed
WHERE s.name=$1`

func (r persistentService) storeSignal(ctx context.Context, generation int64, name string, s ops.Signal) error {
	var last *time.Time
	if !s.LastOnline.IsZero() {
		last = &s.LastOnline
	}
	return pgx.BeginTxFunc(ctx, r.db.ops, pgx.TxOptions{}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, writeObservation, name, s.At, s.State, s.Pending, last, feed().Venue, symbol, generation)
		return err
	})
}

// The monitors use the same expiration rules as the in-process ones.
// An operations API never makes an old observation fresh by re-reading it.
func (r persistentService) loadSignals(ctx context.Context) error {
	return pgx.BeginTxFunc(ctx, r.db.ops, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		for _, sensor := range []struct {
			name string
			ttl  time.Duration
		}{{"sweep", 15 * time.Second}, {"reconciliation", 90 * time.Second},
			{"binance-market", marketSignalTTL}, {"bitstamp-market", marketSignalTTL}, {"kraken-market", marketSignalTTL},
			{"binance-trade", tradeSignalTTL}} {
			var s ops.Signal
			var last *time.Time
			err := tx.QueryRow(ctx, readObservation, sensor.name).Scan(&s.At, &s.State, &s.Pending, &last)
			if last != nil {
				s.LastOnline = *last
			}
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			s.Until = s.At.Add(sensor.ttl)
			r.ops.ObserveSystem(issuer, sensor.name, s)
		}
		return nil
	})
}

// Only a lease-owning simulator without any sender can acknowledge on
// behalf of its previous simulated epoch. A testnet gate must always
// demonstrate its own writer identity. AckHalt performs the final CAS
// against the exact command, node and last running writer under DB control.
type simulationControl struct {
	hedge.ControlStore
	db localDB
}

const simulatorWriter = `SELECT writer FROM execution_controls
 WHERE entity_id=$1 AND NOT halted AND revision<$2 ORDER BY revision DESC LIMIT 1`

func (s simulationControl) AckHalt(ctx context.Context, c hedge.Control, node, original string) error {
	writer := original
	if c.Revision > 2 {
		err := pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, simulatorWriter, c.Entity, c.Revision).Scan(&writer)
		})
		if err != nil {
			return err
		}
	}
	return s.ControlStore.AckHalt(ctx, c, node, writer)
}
