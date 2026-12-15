//go:build integration && pgrestart

package bootstrap

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Run only against a cluster made by this test. Do not open an existing
// service directory, load credentials, or use the network for trade reports.
func trialCluster(t *testing.T) string {
	t.Helper()
	bin := os.Getenv("LPMM_TEST_PG_BIN")
	root, err := os.MkdirTemp("", "trial-")
	checkLocal(t, err)
	root, err = filepath.EvalSymlinks(root)
	checkLocal(t, err)
	if !filepath.IsAbs(bin) || len(root) > 85 || strings.ContainsAny(root, "'\n\r\\") {
		t.Fatal("need LPMM_TEST_PG_BIN and short private temporary directory")
	}
	data := filepath.Join(root, "data")
	run := func(tool string, args ...string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, filepath.Join(bin, tool), args...)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + root, "LC_ALL=C", "TMPDIR=" + root}
		return cmd.Run()
	}
	t.Cleanup(func() {
		if _, err := os.Stat(filepath.Join(data, "postmaster.pid")); err == nil {
			checkLocal(t, run("pg_ctl", "-D", data, "-w", "-m", "fast", "stop"))
		}
		checkLocal(t, os.RemoveAll(root))
	})
	checkLocal(t, run("initdb", "-D", data, "-U", "lpmm_test", "--locale=C", "--encoding=UTF8", "--auth-local=trust", "--auth-host=reject"))
	settings := fmt.Sprintf("listen_addresses=''\nunix_socket_directories='%s'\nunix_socket_permissions=0700\nport=59871\nlpmm.runtime='%s'\nshared_buffers='16MB'\nmax_connections=16\n", root, root)
	checkLocal(t, os.WriteFile(filepath.Join(data, "postgresql.conf"), []byte(settings), 0600))
	checkLocal(t, run("pg_ctl", "-D", data, "-w", "-l", filepath.Join(root, "cluster.log"), "start"))
	return root
}

func TestSpotTestnetPostgres(t *testing.T) {
	for _, side := range []venue.Side{venue.Buy, venue.Sell} {
		trialDirection(t, side)
	}
}

func trialDirection(t *testing.T, side venue.Side) {
	root := trialCluster(t)
	ctx := t.Context()
	rt := Runtime{Root: root, Action: "migrate"}
	ownerCfg, err := rt.connection()
	checkLocal(t, err)
	owner, err := pgxpool.NewWithConfig(ctx, ownerCfg)
	checkLocal(t, err)
	defer owner.Close()
	_, err = rt.prepare(ctx, owner, runtimeDeps{})
	checkLocal(t, err)
	v := newFixture()
	v.wallets[0].Available = fixed("1.5")
	v.wallets[1].Available = fixed("10000")
	cfg := persistentExample(t)
	cfg.Market, cfg.Sandbox = "testnet", v
	checkLocal(t, persistentSeed(ctx, cfg, owner))
	x, err := persistentScenario(cfg)
	checkLocal(t, err)
	rt.Action = "worker"
	workerCfg, err := rt.connection()
	checkLocal(t, err)
	pool, err := pgxpool.NewWithConfig(ctx, workerCfg)
	checkLocal(t, err)
	defer pool.Close()
	_, err = owner.Exec(ctx, "INSERT INTO lpmm_runtime_seed VALUES (true,'fixture','fixture')")
	checkLocal(t, err)
	listener := riskListener{config: workerCfg.ConnConfig, runtime: rt, fingerprint: "fixture"}
	wake, stop := listener.start(ctx)
	defer stop()
	// Wait for LISTEN to commit without generating extra hints.
	wait, done := context.WithTimeout(ctx, 4*time.Second)
	defer done()
	for {
		var ready bool
		checkLocal(t, owner.QueryRow(wait, "SELECT EXISTS(SELECT FROM pg_stat_activity WHERE state='idle' AND query='LISTEN lpmm_testnet_risk')").Scan(&ready))
		if ready {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	db := postgres.New(pool)
	r := persistentService{mode: "testnet", sandbox: v, localSites: &localSites{localScenario: x, trading: db, control: db, source: localStore{db}}, db: localCluster{control: pool, trading: pool, ops: pool}}
	start := func(ctx context.Context, pin pinGeneration) error {
		g := hedge.NewGate(issuer, worker, r.writer)
		defer g.Revoke()
		if err := g.Sync(ctx, db); err != nil {
			return err
		}
		id, err := db.OpenFeed(ctx, feed())
		if err != nil {
			return err
		}
		r.inputs = x.snapshot(id)
		b := localBook(id, 1, time.Now().UTC().Truncate(time.Microsecond))
		b.Origin = "testnet"
		b.SandboxUntil = v.OrderExpiryUS()
		if err = db.PublishBook(ctx, b); err != nil {
			return err
		}
		r.wake = wake
		job := r.inventoryTask(g)
		if err = job.work(ctx, time.Now()); err != nil {
			return err
		}
		if err = pin(ctx, id); err != nil {
			return err
		}
		if len(v.sent) == 0 {
			submit, err := trialCustomer(ctx, r, side)
			if err != nil {
				return err
			}
			if err = r.trading.WithinFacts(ctx, func(f *postgres.Facts) error {
				if err := submit(f); err != nil {
					return err
				}
				return errStep
			}); err != errStep {
				return fmt.Errorf("rollback: %v", err)
			}
			select {
			case <-wake:
				return fmt.Errorf("rollback notification")
			case <-time.After(50 * time.Millisecond):
			}
			before := time.Now()
			if err = r.trading.WithinFacts(ctx, submit); err != nil {
				return err
			}

			// BUY has no timer, SELL loses its notification. Both must dispatch
			// via the same production job, without another account snapshot.
			c, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			var ticks <-chan time.Time
			if side == venue.Sell {
				select {
				case <-wake:
				case <-c.Done():
					return fmt.Errorf("missing sell notification")
				}
				job.wake = nil
				ticks = time.After(job.period)
			}
			work := job.work
			job.work = func(ctx context.Context, at time.Time) error {
				if err := work(ctx, at); err != nil {
					return err
				}
				cancel()
				return nil
			}
			v.failure = "snapshot"
			err = job.periodic(c, ticks)
			v.failure = ""
			if err != nil {
				return err
			}
			if len(v.sent) != 1 || v.trade.At.Sub(before) > time.Second || v.trade.At.Before(before) {
				return fmt.Errorf("missing or late %s write", side)
			}
			t.Logf("%s transaction start to simulated send %s", side, v.trade.At.Sub(before))
			// Consume the real notification before replaying the same ID.
			if err = r.trading.WithinFacts(ctx, submit); err != nil {
				return err
			}
			select {
			case <-wake:
				return fmt.Errorf("replay notification")
			case <-time.After(25 * time.Millisecond):
			}
			if err = work(ctx, time.Now()); err != nil {
				return err
			}
		} else if err = job.work(ctx, time.Now().Add(5*time.Second)); err != nil {
			return err
		}
		if r.marketInputs(ctx)(issuer).Live[feed()] != 0 {
			return fmt.Errorf("new quote enabled with pending order or read-only permission")
		}
		return nil
	}
	checkLocal(t, singleton(ctx, pool, start))
	if len(v.sent) != 1 || len(v.validated) != 1 || v.sent[0] != v.validated[0] || v.sent[0].Side != side || v.sent[0].Quantity != fixed("0.05") || v.sent[0].Limit != fixed(map[venue.Side]string{venue.Buy: "70000", venue.Sell: "69990"}[side]) {
		t.Fatalf("missing IOC or duplicate write: %+v / %+v", v.validated, v.sent)
	}
	if open, err := db.HasOpenProbes(ctx, issuer); err != nil || !open {
		t.Fatal("lost reply released dispatch", err)
	}
	v.trade.Fee, v.trade.FeeAsset = fixed("0.00005"), "BTC"
	v.wallets[0].Available = fixed("1.54995")
	v.wallets[1].Available = fixed("6500")
	net := "-0.00005"
	if side == venue.Sell {
		v.trade.Fee, v.trade.FeeAsset = fixed("3.4995"), "USDT"
		v.wallets[0].Available = fixed("1.45")
		v.wallets[1].Available = fixed("13496.0005")
		net = "0"
	}
	// Recreate the worker with no submit permission. Only an original-ID
	// lookup can recover the first, ambiguous attempt.
	v.readonly = true
	time.Sleep(550 * time.Millisecond)
	checkLocal(t, singleton(ctx, pool, start))
	if len(v.sent) != 1 || v.lookups != 1 {
		t.Fatal("recovery failed", v.lookups, len(v.sent))
	}
	var ok bool
	checkLocal(t, pool.QueryRow(ctx, `SELECT
 (SELECT count(*)=1 AND bool_and(state='FILLED' AND filled=0.05) FROM venue_orders)
 AND (SELECT count(*)=1 FROM venue_fills)
 AND (SELECT count(*)=1 AND bool_and(closed) FROM hedge_recovery_queue)
 AND (SELECT count(*)=1 AND bool_and(net=$1::text::numeric) FROM positions)
 AND (SELECT count(*)=2 AND bool_and(NOT refresh_required AND available=CASE WHEN asset='BTC' THEN $2::text::numeric ELSE $3::text::numeric END) FROM hedge_inventory)
 AND NOT EXISTS(SELECT FROM hedge_holds WHERE held>0) AND (SELECT count(*)=1 FROM hedge_dispatches) AND (SELECT count(*)=1 FROM customer_trades) AND (SELECT count(*)=1 FROM journals WHERE event_kind='VENUE_FILL')`, net, v.wallets[0].Available.String(), v.wallets[1].Available.String()).Scan(&ok))
	if !ok {
		t.Fatal("trade details, fee, position, holds or balances do not reconcile")
	}
}

func trialCustomer(ctx context.Context, r persistentService, side venue.Side) (func(*postgres.Facts) error, error) {
	in := r.marketInputs(ctx)(issuer)
	scope := orders.Scope{Entity: issuer, Institution: "client", Actor: "buyer", Subject: "client", Channel: orders.Customer, AuthorizationRevision: 1, CanRead: true, CanTrade: true, CanQuote: true, Live: in.Live, Observations: in.Observations, Controls: in.Controls}
	var q orders.Quote
	err := r.trading.WithinFacts(ctx, func(f *postgres.Facts) error {
		var err error
		q, err = f.RequestQuote(ctx, scope, orders.Request{Pair: symbol, Side: string(side), Quantity: "0.05"})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("request quote: %w", err)
	}
	for _, level := range q.Levels {
		if level.Quantity != "0.05" {
			continue
		}
		return func(f *postgres.Facts) error {
			_, err := f.PlaceOrder(ctx, scope, orders.Intent{ClientOrderID: "testnet-one", QuoteID: q.QuoteID, SeenPrice: level.Price, Quantity: "0.05"})
			return err
		}, nil
	}
	return nil, fmt.Errorf("missing quantity: %+v", q.Levels)
}
