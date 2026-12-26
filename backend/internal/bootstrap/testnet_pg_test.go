//go:build integration && pgrestart

package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Run only against a cluster made by this test. Do not open an existing
// service directory, load credentials, or use the network for trade reports.
func trialCluster(t *testing.T, base string) string {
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
	if base == "" {
		checkLocal(t, run("initdb", "-D", data, "-U", "lpmm_test", "--locale=C", "--encoding=UTF8", "--auth-local=trust", "--auth-host=reject"))
	} else {
		checkLocal(t, os.CopyFS(data, os.DirFS(base)))
		checkLocal(t, os.Chmod(data, 0700))
	}
	settings := fmt.Sprintf("listen_addresses=''\nunix_socket_directories='%s'\nunix_socket_permissions=0700\nport=59871\nlpmm.runtime='%s'\nshared_buffers='16MB'\nmax_connections=16\nlog_error_verbosity=terse\n", root, root)
	checkLocal(t, os.WriteFile(filepath.Join(data, "postgresql.conf"), []byte(settings), 0600))
	checkLocal(t, run("pg_ctl", "-D", data, "-w", "-l", filepath.Join(root, "cluster.log"), "start"))
	return root
}

// migratedCluster installs every migration into a new cluster once, stops it
// and returns its files. Each trial then starts a private copy instead of
// repeating the same empty installation. The upgrade trials start from nothing.
func migratedCluster(t *testing.T) string {
	t.Helper()
	root := trialCluster(t, "")
	rt := Runtime{Root: root, Action: "migrate"}
	config, err := rt.connection()
	checkLocal(t, err)
	owner, err := pgxpool.NewWithConfig(t.Context(), config)
	checkLocal(t, err)
	_, err = rt.prepare(t.Context(), owner, runtimeDeps{})
	owner.Close()
	checkLocal(t, err)
	data := filepath.Join(root, "data")
	checkLocal(t, exec.CommandContext(t.Context(), filepath.Join(os.Getenv("LPMM_TEST_PG_BIN"), "pg_ctl"), "-D", data, "-w", "-m", "fast", "stop").Run())
	return data
}

func TestSpotTestnetPostgres(t *testing.T) {
	base := migratedCluster(t)
	t.Run("upgrade_00036", testPositionUpgrade)
	t.Run("upgrade_00037", testWalletUpgrade)
	t.Run("upgrade_00041", testWalletTablesUpgrade)
	t.Run("upgrade_00043", testWalletConvertUpgrade)
	t.Run("unknown_inventory", func(t *testing.T) { testUnknownInventory(t, base) })
	t.Run("public_seed", func(t *testing.T) { testPublicSeed(t, base) })
	t.Run("dollar_market", func(t *testing.T) { testDollarMarket(t, base) })
	for _, trial := range []struct {
		name     string
		side     venue.Side
		terminal venue.State
		cap      string
	}{
		{"buy", venue.Buy, venue.Filled, "100"},
		{"sell", venue.Sell, venue.Filled, "100"},
		{"partial_cancel", venue.Buy, venue.Canceled, "100"},
		{"reject", venue.Sell, venue.Rejected, "100"},
		{"evidence", venue.Buy, venue.Filled, "100"},
		{"split", venue.Buy, venue.Filled, "50"},
		{"split_sell", venue.Sell, venue.Filled, "50"},
	} {
		t.Run(trial.name, func(t *testing.T) {
			trialDirection(t, base, trial.side, trial.terminal, trial.cap, trial.name == "evidence")
		})
	}
}

// These are exact replies to original-ID read requests. No exchange client,
// external network or additional send permission is involved.
type trialEvidence struct {
	*testnetFixture
	state venue.State
	fills []venue.Fill
	// done says that every batch is settled, so new quotes may return.
	done bool
}

func (v *trialEvidence) Lookup(ctx context.Context, key venue.Key) (venue.Evidence, error) {
	e, err := v.testnetFixture.Lookup(ctx, key)
	if err != nil || v.state == venue.Unknown {
		return e, err
	}
	e.State = v.state
	switch v.state {
	case venue.Partial:
		e.Filled = fixed("0.0004")
	case venue.Canceled:
		e.Filled = fixed("0.0006")
	case venue.Rejected:
		e.Filled = fixed("0")
		e.Reason = "VENUE_REJECTED"
	}
	return e, nil
}

func (v *trialEvidence) Fills(ctx context.Context, key venue.Key) ([]venue.Fill, error) {
	if v.state == venue.Unknown {
		return v.testnetFixture.Fills(ctx, key)
	}
	if v.trade.Key != key {
		return nil, venue.ErrConflict
	}
	return v.fills, nil
}

// Statement is the account as this simulated exchange holds it. It knows its
// own orders, fills and wallets and nothing of the database under test.
func (v *trialEvidence) Statement(ctx context.Context, opened time.Time) (recon.Sheet, error) {
	if v.statement != nil {
		return v.testnetFixture.Statement(ctx, opened)
	}
	s := recon.Sheet{Cursor: "testnet-trial", Source: recon.Source{Venue: "alpha", Account: "demo"},
		Origin: &recon.Origin{SinceUS: opened.UnixMicro(), Reads: []recon.Read{{Query: "/api/v3/account", Rows: 2}}}}
	add := func(kind, asset, reference string, fields ...string) {
		for i := 0; i < len(fields); i += 2 {
			s.Rows = append(s.Rows, recon.Datum{Key: recon.Key{Kind: kind, Asset: asset, Reference: reference, Field: fields[i]}, Value: fields[i+1]})
		}
	}
	for _, w := range v.wallets {
		add("BALANCE", w.Asset, w.Asset, "AVAILABLE", w.Available.String(), "FROZEN", "0")
	}
	o, f := v.sent[0], v.trade
	add("ORDER", symbol, o.Key.ClientID, "STATE", "FILLED", "SIDE", string(o.Side), "QUANTITY", o.Quantity.String(), "FILLED", f.Quantity.String(), "REMOTE_ID", f.OrderID)
	add("FILL", symbol, f.TradeID, "ORDER_ID", o.Key.ClientID, "QUANTITY", f.Quantity.String(), "PRICE", f.Price.String(), "FEE", f.Fee.String(), "FEE_ASSET", f.FeeAsset, "EXECUTED_US", fmt.Sprint(f.At.UnixMicro()))
	return s, nil
}

// exported is what the exporter reports of the reconciliation, asked with its
// own query: the differences of the latest batch, and how many batches saw one
// that is in no stored evidence.
func exported(t *testing.T, pool *pgxpool.Pool) [2]int64 {
	t.Helper()
	source, err := os.ReadFile("../../../scripts/metrics.py")
	checkLocal(t, err)
	_, query, found := strings.Cut(string(source), "\nWITH q AS")
	query, _, ended := strings.Cut(query, ";")
	if !found || !ended {
		t.Fatal("the exporter asks differently now")
	}
	rows, err := pool.Query(t.Context(), "WITH q AS"+query)
	checkLocal(t, err)
	defer rows.Close()
	if !rows.Next() {
		t.Fatal("the exporter sees no database", rows.Err())
	}
	values, err := rows.Values()
	checkLocal(t, err)
	if len(values) != 14 {
		t.Fatal(values)
	}
	differences, ok := values[3].(int32)
	unconfirmed, known := values[11].(int64)
	// Nobody converts here, so that limit is not in use.
	exposure, summed := values[8].(int64)
	if state, read := values[9].(int32); !ok || !known || !summed || exposure < -1 || !read || state != 0 {
		t.Fatal(values)
	}
	return [2]int64{int64(differences), unconfirmed}
}

// reconTrial holds the books of the trial against its exchange, one batch per
// step. The alert has to clear by itself once the exchange confirms the books,
// and only then. Nothing here writes a comparison by hand.
type reconTrial struct {
	*testing.T
	owner, pool *pgxpool.Pool
	r           persistentService
	v           *trialEvidence
	at          time.Time
	unconfirmed int64
}

func (x *reconTrial) next() { x.at = x.at.Add(time.Minute) }
func (x *reconTrial) step(name string, asked int, want int64, change func(int, *recon.Sheet) error) {
	x.Helper()
	n := 0
	x.v.statement = func(ctx context.Context, opened time.Time) (recon.Sheet, error) {
		// Whatever an earlier look found, nothing of it was kept.
		var left int
		checkLocal(x.T, x.pool.QueryRow(ctx, "SELECT (SELECT count(*) FROM recon_cuts WHERE reference=$1)+(SELECT count(*) FROM recon_runs WHERE reference=$1)", scheduledCut(x.at).Reference).Scan(&left))
		if left != 0 {
			x.Fatal(name, "left a cut without evidence")
		}
		n++
		own := *x.v
		own.testnetFixture = &testnetFixture{sent: x.v.sent, trade: x.v.trade, wallets: x.v.wallets}
		s, err := own.Statement(ctx, opened)
		if err == nil {
			err = change(n, &s)
		}
		return s, err
	}
	defer func() { x.v.statement = nil }()
	signal, err := venueRecon{x.r}.read(x.Context(), x.at)
	if got := exported(x.T, x.pool); err != nil || signal.State != "ONLINE" || n != asked || got != [2]int64{want, x.unconfirmed} {
		x.Fatal(name, "asked", n, "exported", got, err)
	}
}

// aged dates the open order back for as long as fn runs.
func (x *reconTrial) aged(fn func()) {
	x.Helper()
	shift := func(by string) {
		checkLocal(x.T, pgx.BeginFunc(x.Context(), x.owner, func(tx pgx.Tx) error {
			_, e1 := tx.Exec(x.Context(), "SET LOCAL session_replication_role=replica")
			_, e2 := tx.Exec(x.Context(), "UPDATE venue_orders SET sending_at=sending_at+$1::interval", by)
			return errors.Join(e1, e2)
		}))
	}
	shift("-4 minutes")
	fn()
	shift("4 minutes")
}

func same(int, *recon.Sheet) error { return nil }

// The reply was lost. Whatever the exchange lists now is no evidence: four
// balances and five items of the order stay without. After some minutes it is
// compared all the same, and what differs is told and counted.
func (x *reconTrial) open(book func()) {
	x.step("open", 0, 9, same)
	x.next()
	x.aged(func() {
		x.unconfirmed++
		x.step("open for long", 1, 9, same)
		x.next()
		// Another connection books the fill while the exchange is read. That
		// batch takes nothing from the first look and is equal at the second.
		x.step("fill during the read", 2, 0, func(n int, _ *recon.Sheet) error {
			if n == 1 {
				book()
			}
			return nil
		})
	})
	x.next()
}

func (x *reconTrial) booked() {
	first := scheduledCut(x.at).Reference
	x.step("no answer", 1, 15, func(int, *recon.Sheet) error { return cex.ErrTestnetHistory })
	x.next()
	equal := scheduledCut(x.at).Reference
	x.step("equal", 1, 0, same)
	x.step("same minute", 0, 0, func(_ int, s *recon.Sheet) error { s.Rows = s.Rows[:1]; return nil })
	x.next()
	x.step("balance and order of a stranger", 2, 2, func(_ int, s *recon.Sheet) error {
		s.Rows[0].Value += "1"
		s.Rows = append(s.Rows, recon.Datum{Key: recon.Key{Kind: "ORDER", Asset: symbol, Reference: "order/9", Field: "STATE"}, Value: "CANCELED"})
		return nil
	})
	x.next()
	x.unconfirmed++
	x.step("list behind", 2, 0, func(n int, s *recon.Sheet) error {
		if n == 1 {
			s.Rows = s.Rows[:len(s.Rows)-1]
		}
		return nil
	})
	var ok bool
	checkLocal(x.T, x.pool.QueryRow(x.Context(), `SELECT count(*)=4 AND count(*) FILTER (WHERE jsonb_typeof(evidence)='null')=1
 AND bool_and(jsonb_typeof(evidence)='null' OR evidence#>>'{0,Origin,Reads,0,Query}'='/api/v3/account' AND evidence#>>'{0,CutUS}'=c.captured_us::text)
 AND bool_and((result->>'Findings' IS NULL OR jsonb_array_length(result->'Findings')=0)=(r.reference=ANY($2)))
 FROM recon_runs r JOIN recon_cuts c ON (r.entity_id,r.cut_id)=(c.entity_id,c.id) WHERE r.reference>=$1`,
		first, []string{equal, scheduledCut(x.at).Reference}).Scan(&ok))
	if !ok {
		x.Fatal("evidence or result not stored with its cut")
	}
}

// Each of the four readings notices a change that the other three cannot see.
func (x *reconTrial) moved() {
	x.next()
	ctx := x.Context()
	for i, change := range []string{
		"DELETE FROM venue_orders",
		"DELETE FROM hedge_reports WHERE id=(SELECT max(id) FROM hedge_reports)",
		"DELETE FROM venue_fills",
		"UPDATE ledger_accounts SET balance=balance+1 WHERE account_key=(SELECT max(account_key) FROM ledger_accounts WHERE category='VENUE')",
	} {
		if err := pgx.BeginFunc(ctx, x.owner, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "SET LOCAL session_replication_role=replica")
			checkLocal(x.T, err)
			r := venueRecon{x.r}
			r.db.control = trialTx{tx}
			meta := scheduledCut(x.at)
			before, err := r.venueBooks(ctx, meta.Reference)
			checkLocal(x.T, err)
			_, err = tx.Exec(ctx, change)
			checkLocal(x.T, err)
			after, err := r.venueBooks(ctx, meta.Reference)
			checkLocal(x.T, err)
			a, b := strings.Split(before.state, "/"), strings.Split(after.state, "/")
			for j := range a {
				if len(a) != 4 || len(b) != 4 || (a[j] != b[j]) != (i == j) {
					x.Fatal("not the one reading", change, before, after)
				}
			}
			sheet, err := x.v.Statement(ctx, r.seeded)
			checkLocal(x.T, err)
			if _, err = r.settle(ctx, meta, before, sheet, false); !errors.Is(err, errBooksMoved) {
				x.Fatal("stored beside a change", change, err)
			}
			var left int
			checkLocal(x.T, x.pool.QueryRow(ctx, "SELECT count(*) FROM recon_cuts WHERE reference=$1", meta.Reference).Scan(&left))
			if left != 0 {
				x.Fatal("left a cut", change)
			}
			return errStep // nothing of the change stays
		}); err != errStep {
			x.Fatal(err)
		}
	}
}

// trialTx answers from inside a transaction that is given up in the end.
type trialTx struct{ pgx.Tx }

func (x trialTx) BeginTx(ctx context.Context, _ pgx.TxOptions) (pgx.Tx, error) { return x.Begin(ctx) }
func (trialTx) Close()                                                         {}

func trialDirection(t *testing.T, base string, side venue.Side, terminal venue.State, limit string, compare bool) {
	root := trialCluster(t, base)
	ctx := t.Context()
	rt := Runtime{Root: root, Action: "migrate"}
	ownerCfg, err := rt.connection()
	checkLocal(t, err)
	owner, err := pgxpool.NewWithConfig(ctx, ownerCfg)
	checkLocal(t, err)
	defer owner.Close()
	_, err = rt.prepare(ctx, owner, runtimeDeps{})
	checkLocal(t, err)
	v := &trialEvidence{testnetFixture: newFixture()}
	v.wallets[0].Available = fixed("1.5")
	v.wallets[1].Available = fixed("10000")
	v.rules.MaxNotional = fixed(limit)
	cfg := persistentExample(t)
	cfg.Market, cfg.Sandbox = "testnet", v
	checkLocal(t, persistentSeed(ctx, cfg, owner))
	// A due stable coin position waits for the conversion workflow. The BTC
	// hedge below still has to run beside it, valued with it. No journal explains
	// this position, so the trial that compares the books goes without it.
	positions := 1
	if !compare {
		positions++
		checkLocal(t, postgres.New(owner).WithinFacts(ctx, func(f *postgres.Facts) error {
			coin := risk.Key{Entity: issuer, Instrument: market.StableDollar}
			_, err := f.ApplyExecution(ctx, risk.Fill{Key: coin, ID: 1 << 40, Quantity: fixed("7"), Price: fixed("1"), At: time.Unix(1000, 0).UTC(), Window: risk.Window{Key: coin, Revision: 1, LongWait: time.Second, ShortWait: time.Second}})
			return err
		}))
	}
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
	r := persistentService{mode: "testnet", sandbox: v, seeded: cfg.SeedTime, localSites: &localSites{localScenario: x, trading: db, control: db, source: localStore{db}}, db: localCluster{control: pool, trading: pool, ops: pool}}
	var early orders.Quote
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
		b := pricedBook(id, 1, time.Now().UTC().Truncate(time.Microsecond))
		b.Peg.Until = b.At.Add(market.PegTTL)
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
				early, err = f.RequestQuote(ctx, trialScope(ctx, r), orders.Request{Pair: symbol, Side: string(side), Quantity: "0.001"})
				return err
			}); err != nil {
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
		if open := r.marketInputs(ctx)(issuer).Live[feed()] != 0; open != v.done {
			return fmt.Errorf("new quotes %t with pending order, exposure or read-only permission", open)
		}
		if v.readonly && early.QuoteID != "" {
			// Without permission to hedge there is no customer business either,
			// not even on a quote given while the permission was there.
			_, err := trialCustomer(ctx, r, side)
			placed := r.trading.WithinFacts(ctx, func(f *postgres.Facts) error {
				_, err := f.PlaceOrder(ctx, trialScope(ctx, r), orders.Intent{ClientOrderID: "testnet-late", QuoteID: early.QuoteID, SeenPrice: early.Levels[0].Price, Quantity: "0.0002"})
				return err
			})
			if desk.Rejection(err) != "NO_QUOTE" || desk.Rejection(placed) != "NO_QUOTE" {
				return fmt.Errorf("read-only worker: quote %v, order %v", err, placed)
			}
			early = orders.Quote{}
		}
		return nil
	}
	checkLocal(t, singleton(ctx, pool, start))
	// The grant's cap takes a part, never more than the position.
	quantity := map[string]string{"100": "0.001", "50": "0.00071"}[limit]
	if len(v.sent) != 1 || len(v.validated) != 1 || v.sent[0] != v.validated[0] || v.sent[0].Side != side || v.sent[0].Quantity != fixed(quantity) || v.sent[0].Limit != fixed(map[venue.Side]string{venue.Buy: "70000", venue.Sell: "69990"}[side]) {
		t.Fatalf("missing IOC or duplicate write: %+v / %+v", v.validated, v.sent)
	}
	if open, err := db.HasOpenProbes(ctx, tradingDesk()); err != nil || !open {
		t.Fatal("lost reply released dispatch", err)
	}
	if terminal != venue.Filled {
		restart := func() error { return singleton(ctx, pool, start) }
		terminalRecovery(t, pool, v, terminal, func() { checkLocal(t, restart()) })
		resumeRemainder(t, pool, v, terminal, restart)
		return
	}
	v.trade.Fee, v.trade.FeeAsset = fixed("0.0000007"), "BTC"
	v.wallets[0].Available = fixed("1.5009993")
	v.wallets[1].Available = fixed("9930")
	net := "-0.0000007"
	if side == venue.Sell {
		v.trade.Fee, v.trade.FeeAsset = fixed("0.048993"), "USDT"
		v.wallets[0].Available = fixed("1.499")
		v.wallets[1].Available = fixed("10069.941007")
		net = "0"
	}
	if limit == "50" && side == venue.Buy {
		v.trade.Fee = fixed("0.000000497")
		v.wallets[0].Available = fixed("1.500709503")
		v.wallets[1].Available = fixed("9950.3")
		net = "-0.000290497"
	} else if limit == "50" {
		v.trade.Fee = fixed("0.03478503")
		v.wallets[0].Available = fixed("1.49929")
		v.wallets[1].Available = fixed("10049.65811497")
		net = "0.00029"
	}
	// Recreate the worker with no submit permission. Only an original-ID
	// lookup can recover the first, ambiguous attempt.
	v.readonly = true
	time.Sleep(550 * time.Millisecond)
	book := func() { checkLocal(t, singleton(ctx, pool, start)) }
	match := &reconTrial{T: t, owner: owner, pool: pool, r: r, v: v, at: time.Now()}
	if compare {
		match.open(book)
	} else {
		book()
	}
	if len(v.sent) != 1 || v.lookups != 1 {
		t.Fatal("recovery failed", v.lookups, len(v.sent))
	}
	var ok bool
	checkLocal(t, pool.QueryRow(ctx, `SELECT
 (SELECT count(*)=1 AND bool_and(state='FILLED' AND filled=$4::text::numeric) FROM venue_orders)
 AND (SELECT count(*)=1 FROM venue_fills)
 AND (SELECT count(*)=1 AND bool_and(closed) FROM hedge_recovery_queue)
 AND (SELECT count(*)=$5 AND bool_and(net=CASE WHEN instrument='USDT/USD' THEN 7 ELSE $1::text::numeric END) FROM positions)
 AND (SELECT count(*)=2 AND bool_and(NOT refresh_required AND available=CASE WHEN asset='BTC' THEN $2::text::numeric ELSE $3::text::numeric END) FROM hedge_inventory)
 AND NOT EXISTS(SELECT FROM hedge_holds WHERE held>0) AND (SELECT count(*)=1 FROM hedge_dispatches) AND (SELECT count(*)=1 FROM customer_trades) AND (SELECT count(*)=1 FROM journals WHERE event_kind='VENUE_FILL')`, net, v.wallets[0].Available.String(), v.wallets[1].Available.String(), quantity, positions).Scan(&ok))
	if !ok {
		t.Fatal("trade details, fee, position, holds or balances do not reconcile")
	}
	due, err := db.DueRisk(ctx, issuer, risk.TradingDesk, time.Now(), postgres.RiskWake{}, 2)
	if err != nil || limit == "50" && (len(due) != 1 || due[0].Key != wheelKey()) {
		t.Fatal("the rest of a split position was forgotten", due, err)
	}
	if limit == "50" {
		splitRemainder(t, pool, v, func() { checkLocal(t, singleton(ctx, pool, start)) })
	}
	if compare {
		match.booked()
		match.moved()
	}
}

// The order ended short and quotes stay closed. Only an operator who confirms
// that exact end lets hedges out again, for what is open now, under a new ID.
func resumeRemainder(t *testing.T, pool *pgxpool.Pool, v *trialEvidence, terminal venue.State, restart func() error) {
	t.Helper()
	ctx, db, first := t.Context(), postgres.New(pool), v.sent[0]
	quantity, filled, held, net := "0.001", "0", "0.001", "0"
	if terminal == venue.Canceled {
		quantity, filled, held, net = "0.0004", "0.0006", "28", "-0.0000007"
	}
	users := persistentProfiles(false)
	lead := users[slices.IndexFunc(users, func(p id.Profile) bool { return p.TradingLead })]
	who := ops.Scope(id.Session{Profile: lead, Revision: 1})
	var external string
	checkLocal(t, pool.QueryRow(ctx, "SELECT 'H-'||id FROM venue_orders").Scan(&external))
	read := func(q ops.Query) any {
		t.Helper()
		var data any
		checkLocal(t, db.WithinFacts(ctx, func(f *postgres.Facts) error {
			var err error
			data, err = f.ReadOperations(ctx, who, q)
			return err
		}))
		return data
	}
	stopped := func() bool {
		return slices.ContainsFunc(read(ops.Query{Resource: "risk"}).(ops.Risk).Alerts, func(a ops.Alert) bool { return a.Reference == external && strings.HasPrefix(a.ID, "HR-") })
	}
	seen := read(ops.Query{Resource: "review", ID: external}).(ops.ReviewCase)
	if seen.Resume == nil || *seen.Resume != (ops.ReviewResume{Status: "REQUIRED", Terminal: string(terminal)}) || seen.Confirmed != filled || seen.Held != "0" || !stopped() {
		t.Fatalf("the operator cannot read the final state: %+v", seen)
	}
	confirm := ops.HedgeResume{OperationID: "resume-trial", ExternalID: external, ExpectedVersion: seen.Revision, Terminal: seen.Resume.Terminal, Filled: seen.Confirmed, Reason: "checked against the venue"}
	write := func(c ops.HedgeResume) error {
		return db.WithinFacts(ctx, func(f *postgres.Facts) error { _, err := f.WriteOperations(ctx, who, c); return err })
	}
	for code, change := range map[string]func(*ops.HedgeResume){
		"VERSION_CONFLICT":  func(c *ops.HedgeResume) { c.ExpectedVersion = "1" },
		"EVIDENCE_MISMATCH": func(c *ops.HedgeResume) { c.Filled = "0.0007" },
	} {
		c := confirm
		change(&c)
		if err := write(c); err == nil || err.Error() != code {
			t.Fatal("confirmed something the venue did not say", code, err)
		}
	}
	checkLocal(t, restart())
	if len(v.sent) != 1 {
		t.Fatal("sent without a confirmation")
	}
	checkLocal(t, write(confirm))
	checkLocal(t, write(confirm)) // The same number returns the same receipt.
	if stopped() {
		t.Fatal("the alert outlived the confirmation")
	}

	// The venue refuses the test order, so this plan is never sent. The next
	// round withdraws it and needs no further confirmation.
	time.Sleep(time.Until(v.trade.At.Add(time.Second)))
	v.failure = "validate"
	if err := restart(); !errors.Is(err, errStep) || len(v.sent) != 1 || len(v.validated) != 2 {
		t.Fatal("unchecked order", err, len(v.sent), len(v.validated))
	}
	v.failure, v.state = "", venue.Unknown
	checkLocal(t, restart())
	if len(v.sent) != 2 || len(v.validated) != 3 {
		t.Fatal("the confirmed remainder was not hedged once", len(v.sent), len(v.validated))
	}
	next := v.sent[1]
	if next.Key.ClientID == first.Key.ClientID || next.Key.ClientID == v.validated[1].Key.ClientID || next.Side != first.Side || next.Quantity != fixed(quantity) || next.Limit != first.Limit {
		t.Fatalf("not a new order for the open remainder at the same limit: %+v", next)
	}
	var ok bool
	checkLocal(t, pool.QueryRow(ctx, `SELECT
   (SELECT count(*)=2 AND count(*) FILTER (WHERE client_order_id=$1 AND state=$2 AND filled=$3::text::numeric)=1 FROM venue_orders)
   AND (SELECT count(*)=2 FROM hedge_dispatches) AND (SELECT count(*)=3 FROM hedge_plans) AND (SELECT count(*)=1 FROM hedge_withdrawals)
   AND (SELECT count(*)=1 FROM hedge_dispatches d JOIN hedge_plans p ON p.id=d.plan_id JOIN venue_orders o ON o.id=d.order_id WHERE o.client_order_id=$1)
   AND (SELECT sum(held)=$4::text::numeric FROM hedge_holds)
   AND (SELECT count(*)=1 FROM ops_receipts WHERE receipt#>>'{audit,kind}'='HEDGE_RESUME')`, first.Key.ClientID, string(terminal), filled, held).Scan(&ok))
	if !ok {
		t.Fatal("the original order was reused or its record changed")
	}

	v.readonly = true
	v.trade.TradeID = "656" // The canceled order already used the next number.
	if terminal == venue.Canceled {
		v.trade.Fee, v.trade.FeeAsset = fixed("0.00000028"), "BTC"
		v.wallets[0].Available, v.wallets[1].Available = fixed("1.5009993"), fixed("9930")
	} else {
		v.trade.Fee, v.trade.FeeAsset = fixed("0.048993"), "USDT"
		v.wallets[0].Available, v.wallets[1].Available = fixed("1.499"), fixed("10069.941007")
	}
	waitProbe(t, pool)
	checkLocal(t, restart())
	v.readonly, v.done = false, true
	checkLocal(t, restart()) // Quotes are open again and nothing is left to send.
	checkLocal(t, pool.QueryRow(ctx, "SELECT net=$1::text::numeric FROM positions WHERE instrument='BTC/USDT'", net).Scan(&ok))
	if !ok || len(v.sent) != 2 {
		t.Fatal("the remainder was not closed by the new order", len(v.sent))
	}
}

// The second batch has its own number and its own unknown reply. Nothing is
// sent again and nothing is released until that number itself has an answer.
func splitRemainder(t *testing.T, pool *pgxpool.Pool, v *trialEvidence, restart func()) {
	t.Helper()
	ctx, first, sell := t.Context(), v.sent[0], v.sent[0].Side == venue.Sell
	held, spent, net := "20.3", "49.7", "-0.000290497"
	if sell {
		held, spent, net = "0.00029", "0.00071", "0.00029"
	}
	pending := func(stage string, lookups int) {
		t.Helper()
		var ok bool
		checkLocal(t, pool.QueryRow(ctx, `SELECT
   (SELECT count(*)=2 AND count(DISTINCT client_order_id)=2 AND count(*) FILTER (WHERE state='FILLED' AND client_order_id=$1)=1
     AND count(*) FILTER (WHERE state NOT IN ('FILLED','CANCELED','REJECTED') AND client_order_id=$2 AND filled=0)=1 FROM venue_orders)
   AND (SELECT count(*)=2 FROM hedge_dispatches) AND (SELECT count(*)=1 FROM venue_fills)
   AND (SELECT count(*)=2 AND count(*) FILTER (WHERE NOT closed AND NOT manual)=1 FROM hedge_recovery_queue)
   AND (SELECT sum(held)=$3::text::numeric AND sum(spent)=$4::text::numeric FROM hedge_holds)
   AND (SELECT net=$5::text::numeric FROM positions WHERE instrument='BTC/USDT')`,
			first.Key.ClientID, v.sent[1].Key.ClientID, held, spent, net).Scan(&ok))
		if !ok || len(v.sent) != 2 || v.lookups != lookups {
			t.Fatal("the second batch was sent again, released or booked early", stage, len(v.sent), v.lookups)
		}
	}
	// Two writes to one account keep their distance. A real batch waits for a
	// probe of at least that long.
	time.Sleep(time.Until(v.trade.At.Add(time.Second)))
	v.readonly = false
	restart()
	if len(v.sent) != 2 || v.sent[1].Key.ClientID == first.Key.ClientID || v.sent[1].Side != first.Side || v.sent[1].Quantity != fixed("0.00029") || v.sent[1].Limit != first.Limit {
		t.Fatalf("missing second batch: %+v", v.sent)
	}
	pending("sent", 1)
	// The venue does not know the number yet. The worker may send and does not.
	waitProbe(t, pool)
	v.failure = "empty"
	restart()
	pending("not found", 2)
	waitProbe(t, pool)
	v.failure, v.readonly = "", true
	net = "-0.0000007"
	if sell {
		net = "0"
		v.trade.Fee, v.trade.FeeAsset = fixed("0.01420797"), "USDT"
		v.wallets[0].Available, v.wallets[1].Available = fixed("1.499"), fixed("10069.941007")
	} else {
		v.trade.Fee, v.trade.FeeAsset = fixed("0.000000203"), "BTC"
		v.wallets[0].Available, v.wallets[1].Available = fixed("1.5009993"), fixed("9930")
	}
	restart()
	// With permission to send again there is nothing left to send. A buy keeps
	// the fee it was charged in BTC, far below the smallest order.
	v.readonly, v.done = false, true
	restart()
	var ok bool
	checkLocal(t, pool.QueryRow(ctx, `SELECT
   (SELECT count(*)=2 AND bool_and(state='FILLED') AND sum(filled)=0.001 FROM venue_orders)
   AND (SELECT count(*)=2 FROM hedge_dispatches) AND (SELECT count(*)=2 AND count(DISTINCT trade_id)=2 FROM venue_fills)
   AND (SELECT count(*)=2 AND bool_and(closed) FROM hedge_recovery_queue) AND NOT EXISTS(SELECT FROM hedge_holds WHERE held>0)
   AND (SELECT net=$1::text::numeric FROM positions WHERE instrument='BTC/USDT')
   AND (SELECT count(*)=2 FROM journals WHERE event_kind='VENUE_FILL') AND (SELECT count(*)=1 FROM customer_trades)`, net).Scan(&ok))
	if !ok || len(v.sent) != 2 || v.lookups != 3 {
		t.Fatal("two batches do not add up to the position", len(v.sent), v.lookups)
	}
}

func trialScope(ctx context.Context, r persistentService) orders.Scope {
	in := r.marketInputs(ctx)(issuer)
	return orders.Scope{Entity: issuer, Institution: "client", Actor: "buyer", Subject: "client", Channel: orders.Customer, AuthorizationRevision: 1, CanRead: true, CanTrade: true, CanQuote: true, Live: in.Live, Observations: in.Observations, Controls: in.Controls}
}

// The seeded tiers price a request without a quantity in full. The last tier
// is also the most a customer can ask for, one tick more is refused.
func trialLadder(ctx context.Context, r persistentService, side venue.Side) error {
	ask := func(quantity string) (string, error) {
		var q orders.Quote
		err := r.trading.WithinFacts(ctx, func(f *postgres.Facts) error {
			var err error
			q, err = f.RequestQuote(ctx, trialScope(ctx, r), orders.Request{Pair: symbol, Side: string(side), Quantity: quantity})
			return err
		})
		var out []string
		for _, l := range q.Levels {
			out = append(out, l.Quantity)
		}
		return strings.Join(out, " "), err
	}
	for quantity, want := range map[string]string{"": "0.0002 0.0005 0.001", "0.001": "0.0002 0.0005 0.001", "0.0003": "0.0002 0.0003 0.0005 0.001"} {
		if got, err := ask(quantity); err != nil || got != want {
			return fmt.Errorf("quantity %q: %q, %v", quantity, got, err)
		}
	}
	if got, err := ask("0.0011"); desk.Rejection(err) != "NO_QUOTE" {
		return fmt.Errorf("above the last tier: %q, %v", got, err)
	}
	return nil
}

func trialCustomer(ctx context.Context, r persistentService, side venue.Side) (func(*postgres.Facts) error, error) {
	scope := trialScope(ctx, r)
	var q orders.Quote
	err := r.trading.WithinFacts(ctx, func(f *postgres.Facts) error {
		var err error
		q, err = f.RequestQuote(ctx, scope, orders.Request{Pair: symbol, Side: string(side), Quantity: "0.001"})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("request quote: %w", err)
	}
	for _, level := range q.Levels {
		if level.Quantity != "0.001" {
			continue
		}
		return func(f *postgres.Facts) error {
			_, err := f.PlaceOrder(ctx, scope, orders.Intent{ClientOrderID: "testnet-one", QuoteID: q.QuoteID, SeenPrice: level.Price, Quantity: "0.001"})
			return err
		}, nil
	}
	return nil, fmt.Errorf("missing quantity: %+v", q.Levels)
}

// Wait for the actual primary's probe deadline. Never shift the due time or
// edit a pending order just to make recovery run.
func waitProbe(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for {
		var due bool
		checkLocal(t, pool.QueryRow(ctx, `SELECT due_us <= (extract(epoch FROM clock_timestamp())*1000000)::bigint
    FROM hedge_recovery_queue WHERE NOT closed AND NOT manual`).Scan(&due))
		if due {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func terminalRecovery(t *testing.T, pool *pgxpool.Pool, v *trialEvidence, terminal venue.State, restart func()) {
	t.Helper()
	ctx := t.Context()
	v.readonly = true
	net, filled, spent := "0.001", "0", "0"
	attempts, trades := 1, 0
	waitProbe(t, pool)
	if terminal == venue.Canceled {
		first := v.trade
		first.Quantity, first.Fee, first.FeeAsset = fixed("0.0004"), fixed("0.00000028"), "BTC"
		v.fills = []venue.Fill{first, first}
		// The second lookup claims a terminal cumulative 0.0006 BTC but
		// returns only 0.0004 BTC in distinct fills. Keep the previous
		// position and reservation until the missing trade is confirmed.
		for i, state := range []venue.State{venue.Partial, venue.Canceled} {
			v.state = state
			restart()
			var ok bool
			checkLocal(t, pool.QueryRow(ctx, `SELECT
   (SELECT count(*)=1 AND bool_and(state='PARTIAL' AND filled=0.0004) FROM venue_orders)
   AND (SELECT count(*)=1 FROM venue_fills)
   AND (SELECT count(*)=1 AND bool_and(NOT closed AND NOT manual) FROM hedge_recovery_queue)
   AND (SELECT count(*)=2 AND bool_and(net=CASE WHEN instrument='USDT/USD' THEN 7 ELSE -0.00060028 END) FROM positions)
   AND (SELECT count(*)=1 AND bool_and(spent=28 AND held=42) FROM hedge_holds WHERE asset='USDT')
   AND (SELECT count(*)=1 FROM journals WHERE event_kind='VENUE_FILL')`).Scan(&ok))
			if !ok || v.lookups != i+1 || len(v.sent) != 1 {
				t.Fatal("partial fill lost hold, incorrect position or repeated dispatch")
			}
			waitProbe(t, pool)
		}
		second := first
		second.TradeID, second.Quantity, second.Fee = "655", fixed("0.0002"), fixed("0.00000014")
		v.fills = []venue.Fill{second, first, second}
		v.wallets[0].Available, v.wallets[1].Available = fixed("1.50059958"), fixed("9958")
		net, filled, spent = "-0.00040042", "0.0006", "42"
		attempts, trades = 3, 2
	}
	v.state = terminal
	restart()
	// Even a replacement worker configured with the original simulated
	// permissions must not reopen quotes or hedge the outstanding remainder.
	v.readonly = false
	restart()
	if len(v.sent) != 1 || len(v.validated) != 1 || v.lookups != attempts {
		t.Fatal("repeated dispatch or missing lookup", len(v.sent), len(v.validated), v.lookups)
	}
	var ok bool
	checkLocal(t, pool.QueryRow(ctx, `SELECT
   (SELECT count(*)=1 AND bool_and(state=$1 AND filled=$2::text::numeric) FROM venue_orders)
   AND (SELECT count(*)=$3 FROM venue_fills)
   AND (SELECT count(*)=$3 FROM journals WHERE event_kind='VENUE_FILL')
   AND (SELECT count(*)=1 AND bool_and(closed) FROM hedge_recovery_queue)
   AND (SELECT count(*)=2 AND bool_and(net=CASE WHEN instrument='USDT/USD' THEN 7 ELSE $4::text::numeric END) FROM positions)
   AND (SELECT count(*)=2 AND bool_and(NOT refresh_required AND available=CASE WHEN asset='BTC' THEN $5::text::numeric ELSE $6::text::numeric END) FROM hedge_inventory)
   AND (SELECT count(*)=1 AND bool_and(held=0 AND spent=$7::text::numeric) FROM hedge_holds)
   AND (SELECT count(*)=1 FROM hedge_dispatches) AND (SELECT count(*)=1 FROM customer_trades)`,
		string(terminal), filled, trades, net, v.wallets[0].Available.String(), v.wallets[1].Available.String(), spent).Scan(&ok))
	if !ok {
		t.Fatal("terminal fill, fee, position, holds or balances do not reconcile")
	}
}
