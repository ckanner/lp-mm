//go:build integration && pgrestart

package integration

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/jackc/pgx/v5"
)

// Only a stopped, private cluster may be copied. Tablespaces, links, sockets
// and other special files are outside this offline drill's recovery model.
func coldDigest(root string) (string, error) {
	st, e := os.Lstat(root)
	if e != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return "", errors.New("not a private cluster")
	}
	if _, e := os.Lstat(filepath.Join(root, "postmaster.pid")); !errors.Is(e, os.ErrNotExist) {
		return "", errors.New("cluster is not fenced")
	}
	sum := sha256.New()
	e = fs.WalkDir(os.DirFS(root), ".", func(name string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() {
			_, e = fmt.Fprintf(sum, "directory %q\n", name)
			return e
		}
		if !d.Type().IsRegular() {
			return errors.New("unexpected file type")
		}
		in, e := os.Open(filepath.Join(root, name))
		if e != nil {
			return e
		}
		hash := sha256.New()
		n, e := io.Copy(hash, in)
		e = errors.Join(e, in.Close())
		if e == nil {
			_, e = fmt.Fprintf(sum, "file %q %d %x\n", name, n, hash.Sum(nil))
		}
		return e
	})
	return fmt.Sprintf("%x", sum.Sum(nil)), e
}

func verifyCold(path, want string) error {
	got, err := coldDigest(path)
	if err != nil {
		return err
	}
	if got != want {
		return errors.New("backup integrity mismatch")
	}
	return nil
}

func copyCold(src, dst, want string) error {
	if e := verifyCold(src, want); e != nil {
		return e
	}
	if e := os.Mkdir(dst, 0700); e != nil {
		return e
	}
	if e := os.CopyFS(dst, os.DirFS(src)); e != nil {
		return e
	}
	return verifyCold(dst, want)
}

func TestInfraBackupRejectsUnsafeInputs(t *testing.T) {
	dir := t.TempDir()
	requireOK(t, os.Chmod(dir, 0700))
	content := filepath.Join(dir, "synthetic")
	requireOK(t, os.WriteFile(content, []byte("reference"), 0600))
	digest, e := coldDigest(dir)
	requireOK(t, e)
	if !errors.Is(copyCold(dir, dir, digest), os.ErrExist) {
		t.Fatal("existing target accepted")
	}
	requireOK(t, os.WriteFile(content, []byte("tampered!"), 0600))
	if verifyCold(dir, digest) == nil {
		t.Fatal("changed file accepted")
	}
	requireOK(t, os.Symlink("synthetic", filepath.Join(dir, "external")))
	if _, e := coldDigest(dir); e == nil {
		t.Fatal("link accepted")
	}
	requireOK(t, os.Remove(filepath.Join(dir, "external")))
	requireOK(t, os.Chmod(dir, 0755))
	if _, e := coldDigest(dir); e == nil {
		t.Fatal("shared directory accepted")
	}
}

func infraSnapshot(t *testing.T, c *pgx.Conn, n int) string {
	t.Helper()
	expect(t, c, `(SELECT count(*) FROM order_receipts)=$1
       AND (SELECT count(*) FROM customer_trades)=$1
       AND (SELECT count(*) FROM obligations)=$1
       AND (SELECT count(*) FROM budget_decisions)=$1
       AND (SELECT used FROM capacity_usage)=3503.5*$1
       AND (SELECT count(*) FROM risk_events)=$1 AND (SELECT sum(net) FROM positions)=-0.05*$1
       AND (SELECT count(*) FROM hedge_tasks)=$1 AND (SELECT count(*) FROM entries)>0
       AND NOT EXISTS (SELECT FROM entries GROUP BY entity_id,journal_id,currency
            HAVING sum(CASE side WHEN 'D' THEN amount ELSE -amount END)<>0)
       AND NOT EXISTS (SELECT FROM venue_orders)`, int64(n))
	h := sha256.New()
	// Compare exact receipts, journals and audit rows, not only totals.
	for _, table := range []string{"order_receipts", "customer_trades", "position_events", "risk_events", "risk_legs", "positions", "hedge_tasks",
		"budget_decisions", "capacity_usage", "capacity_holds", "obligations", "journals", "entries", "ledger_accounts", "audit_events"} {
		var body string
		sql := "SELECT jsonb_agg(to_jsonb(r) ORDER BY to_jsonb(r))::text FROM " + pgx.Identifier{table}.Sanitize() + " r"
		requireOK(t, c.QueryRow(t.Context(), sql).Scan(&body))
		_, err := fmt.Fprintf(h, "%s:%s\n", table, body)
		requireOK(t, err)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func infraHalt(t *testing.T, d *database, id string) hedge.Control {
	t.Helper()
	ctx := t.Context()
	s := postgres.New(d.a)
	before, e := s.ExecutionState(ctx, "issuer")
	requireOK(t, e)
	stop := stopExecution()
	stop.ID = id
	halted, e := s.ChangeExecution(ctx, stop)
	requireOK(t, e)
	requireOK(t, s.AckHalt(ctx, halted, "spot-1", before.Writer))
	p, e := s.ExecutionProgress(ctx, "issuer", id)
	requireOK(t, e)
	if !halted.Halted || !p.AllStopped() {
		t.Fatal("sender is still active")
	}
	return halted
}

// Both fixtures use the same offline copy, fencing and restart sequence.
func coldDirectory(t *testing.T, d *database) string {
	t.Helper()
	base := d.cfg.Host
	if !filepath.IsAbs(base) || !strings.HasPrefix(filepath.Base(base), "lpmm-") || d.cfg.Port != 59871 {
		t.Fatal("expected a disposable private socket")
	}
	data := filepath.Join(base, "pg")
	expect(t, d.a, `inet_server_addr() IS NULL AND current_setting('data_directory')=$1
        AND current_setting('listen_addresses')='' AND current_setting('fsync')='on'
        AND current_setting('synchronous_commit')='on'`, data)
	if _, e := coldDigest(data); e == nil {
		t.Fatal("live copy allowed")
	}
	return data
}

type coldCopy struct {
	path, digest string
	start        time.Time
}

func restoreReadOnly(t *testing.T, d *database, data string, ctl func(string, ...string) error) coldCopy {
	t.Helper()
	ctx, base := t.Context(), d.cfg.Host
	requireOK(t, ctl("stop", "-m", "fast"))
	unavailable, e := postgres.New(d.b).ExecutionState(ctx, "issuer")
	if e == nil || !unavailable.Halted {
		t.Fatal("database loss must block the writer")
	}
	start := time.Now()
	digest, e := coldDigest(data)
	requireOK(t, e)
	backup := filepath.Join(base, "cold")
	requireOK(t, copyCold(data, backup, digest))
	requireOK(t, os.Rename(data, filepath.Join(base, "fenced")))
	requireOK(t, copyCold(backup, data, digest))
	requireOK(t, ctl("start", "-o", "-c default_transaction_read_only=on"))
	d.a, d.b = connect(t, d.cfg), connect(t, d.cfg)
	expect(t, d.a, "current_setting('transaction_read_only')='on' AND current_setting('data_directory')=$1", data)
	_, e = d.b.Exec(ctx, "INSERT INTO execution_locks VALUES('forbidden')")
	code(t, e, "25006")
	return coldCopy{backup, digest, start}
}

func reopenCold(t *testing.T, d *database, ctl func(string, ...string) error) {
	t.Helper()
	requireOK(t, ctl("stop", "-m", "fast"))
	requireOK(t, ctl("start"))
	d.a, d.b = connect(t, d.cfg), connect(t, d.cfg)
	expect(t, d.a, "current_setting('transaction_read_only')='off'")
}

func TestInfraColdRestoreAndRollback(t *testing.T) {
	// The fixture always creates a new disposable cluster. Its own private
	// socket directory is the only source and target of this drill.
	dsn, ctl := crashCluster(t)
	t.Setenv("LPMM_TEST_DSN", dsn)
	d, down := orderSchema(t)
	data := coldDirectory(t, d)
	scope, _ := configureOrders(t, d)
	req := orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}
	ctx := t.Context()
	place := func(id string) (orders.Intent, orders.Receipt) {
		q := orderQuote(t, d, scope, req, nil)
		x := orders.Intent{ClientOrderID: id, QuoteID: q.QuoteID, Quantity: "0.05", SeenPrice: "70070"}
		var r orders.Receipt
		apply(ctx, d.a, executeOrder(scope, x, &r)).check(t, nil, false)
		return x, r
	}
	first, original := place("before-backup")
	halted := infraHalt(t, d, "before-backup-halt")
	expected := infraSnapshot(t, d.a, 1)
	restored := restoreReadOnly(t, d, data, ctl)
	if got := infraSnapshot(t, d.a, 1); got != expected {
		t.Fatal("restored finance differs")
	}
	t.Logf("T43 LOCAL_COLD_RESTORE sha256=%s elapsed_ms=%d read_only=true", restored.digest, time.Since(restored.start).Milliseconds())
	reopenCold(t, d, ctl)
	store := postgres.New(d.a)
	current, e := store.ExecutionState(ctx, "issuer")
	requireOK(t, e)
	if current != halted {
		t.Fatal("previous stop lost")
	}
	orderQuote(t, d, scope, req, orders.ErrUnavailable)
	var replay orders.Receipt
	apply(ctx, d.a, executeOrder(scope, first, &replay)).check(t, nil, true)
	if replay.FillID != original.FillID || replay.Mismatch || infraSnapshot(t, d.a, 1) != expected {
		t.Fatal("replay did not recover the same trade")
	}
	source := market.Source{Venue: "alpha", Pair: req.Pair}
	generation, e := store.OpenFeed(ctx, source)
	requireOK(t, e)
	if generation <= scope.Live[source] {
		t.Fatal("old generation reused")
	}
	resume := hedge.Command{Entity: "issuer", ID: "recover", Actor: "manager", Writer: "session-2", CanResume: true, Reconciled: true,
		Required: []string{"spot-1"}, Expected: halted.Revision - 1}
	if _, e = store.ChangeExecution(ctx, resume); !errors.Is(e, postgres.ErrConflict) {
		t.Fatal("stale resume accepted", e)
	}
	resume.Expected = halted.Revision
	_, e = store.ChangeExecution(ctx, resume)
	requireOK(t, e)
	orderQuote(t, d, scope, req, orders.ErrUnavailable)
	scope.Live[source] = generation
	orderQuote(t, d, scope, req, orders.ErrUnavailable)
	publishOrderBook(t, d, source, generation, 1, "69990", [2]string{"70000", "1"})

	// Roll back a drill-only release projection after another order, never
	// restore the old backup over business facts created after its cut.
	const old = `CREATE OR REPLACE VIEW drill_projection AS SELECT 'baseline'::text AS build,count(*) AS trades FROM order_receipts`
	execute(t, d.a, old)
	execute(t, d.a, strings.Replace(old, "baseline", "candidate", 1))
	second, confirmation := place("after-backup")
	expect(t, d.b, "(SELECT build='candidate' AND trades=2 FROM drill_projection)")
	infraHalt(t, d, "before-rollback-halt")
	after := infraSnapshot(t, d.a, 2)
	code(t, d.migrate(ctx, down), "LP007")
	execute(t, d.a, old)
	requireOK(t, ctl("stop", "-m", "fast"))
	requireOK(t, ctl("start"))
	d.a, d.b = connect(t, d.cfg), connect(t, d.cfg)
	expect(t, d.a, "(SELECT build='baseline' AND trades=2 FROM drill_projection)")
	orderQuote(t, d, scope, req, orders.ErrUnavailable)
	apply(ctx, d.a, executeOrder(scope, second, &replay)).check(t, nil, true)
	if replay.FillID != confirmation.FillID || replay.Mismatch || infraSnapshot(t, d.a, 2) != after {
		t.Fatal("rollback lost post-cut facts")
	}
	requireOK(t, verifyCold(restored.path, restored.digest))
	t.Log("T43 LOCAL_ROLLBACK scope=DRILL_PROJECTION_ONLY retained_trades=2 stopped=true external_sends=0")
}

type managedFingerprint struct {
	all, rows string
}

// Include every private base table (even empty ones) and sequence. An ordered
// aggregate makes the digest independent of scan plans and heap row ordering.
// This single-writer fixture is quiescent at each cut. No row data is logged.
func managedDigest(t *testing.T, c *pgx.Conn) managedFingerprint {
	t.Helper()
	ctx := t.Context()
	rows, err := c.Query(ctx, `SELECT relname, relkind='S' FROM pg_class
		WHERE relnamespace=current_schema()::regnamespace AND relkind IN ('r','p','S')
		ORDER BY relname COLLATE "C"`)
	requireOK(t, err)
	type relation struct {
		Name     string
		Sequence bool
	}
	rels, err := pgx.CollectRows(rows, pgx.RowToStructByPos[relation])
	requireOK(t, err)
	if len(rels) == 0 {
		t.Fatal("missing managed schema")
	}
	h, facts := sha256.New(), sha256.New()
	schema := c.Config().RuntimeParams["search_path"]
	for _, rel := range rels {
		var body string
		table := pgx.Identifier{schema, rel.Name}.Sanitize()
		sql := "SELECT COALESCE(jsonb_agg(to_jsonb(r) ORDER BY to_jsonb(r))::text,'[]') FROM " + table + " r"
		if rel.Sequence {
			sql = "SELECT jsonb_build_array(last_value,log_cnt,is_called)::text FROM " + table
		}
		requireOK(t, c.QueryRow(ctx, sql).Scan(&body))
		var dst io.Writer = h
		if !rel.Sequence {
			dst = io.MultiWriter(h, facts)
		}
		_, err = fmt.Fprintf(dst, "%q:%s\n", rel.Name, body)
		requireOK(t, err)
	}
	return managedFingerprint{fmt.Sprintf("%x", h.Sum(nil)), fmt.Sprintf("%x", facts.Sum(nil))}
}

const managedMigrationCount = 44

// Both managed profiles apply the same ordered tail. The historical fixtures
// keep their own schema and must never stand in for this profile.
func managedMigrations(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob("../../db/migrations/*.sql")
	requireOK(t, err)
	if len(paths) != managedMigrationCount {
		t.Fatal("update managed profiles for changed migration set")
	}
	names := make([]string, len(paths))
	for i, path := range paths {
		file, err := os.Lstat(path)
		requireOK(t, err)
		names[i] = strings.TrimSuffix(filepath.Base(path), ".sql")
		if !file.Mode().IsRegular() || !strings.HasPrefix(names[i], fmt.Sprintf("%05d_", i+1)) {
			t.Fatalf("invalid managed migration %q", names[i])
		}
	}
	if names[0] != "00001_facts" || !slices.Equal(names[29:], []string{
		"00030_policy_board", "00031_ops_recon", "00032_ops_ledger", "00033_ops_payments",
		"00034_recon_exchange", "00035_venue_windows", "00036_position_lots", "00037_wallet_ledger",
		"00038_wallet_auth", "00039_wallet_kyc", "00040_wallet_channels", "00041_wallet_cashflows",
		"00042_wallet_convert", "00043_wallet_recon", "00044_hedge_endings",
	}) {
		t.Fatal("unexpected managed migration names")
	}
	return names
}

// A file count alone cannot prove the migrations ran. Require both generations
// of the exchange comparator and the durable venue tables in this private schema.
func managedVenueTables(t *testing.T, c *pgx.Conn) int {
	t.Helper()
	var tables int
	requireOK(t, c.QueryRow(t.Context(), `WITH required(name, needed) AS (VALUES
		('venue_egresses','venue egress revision'),
		('venue_uids','venue uid account'),
		('venue_aliases','venue account egress batch uid entity_id'),
		('venue_windows','venue egress revision batch from_us until_us raw_total weight_total raw_left weight_left reserve_raw reserve_weight observed_us blocked_until_us live_ticket'),
		('venue_window_accounts','venue egress revision account uid orders_left orders_total gap_us'),
		('venue_batches','venue batch egress retired'),
		('venue_rest_calls','ticket venue egress revision batch account uid kind reference raw_cost weight_cost orders_cost claimed_us next_us')
	)
	SELECT count(*) FROM required r JOIN pg_class c ON c.relname::text=r.name
	WHERE c.relnamespace=current_schema()::regnamespace AND c.relkind='r' AND c.relpersistence='p'
	  AND string_to_array(r.needed,' ') <@ ARRAY(
		SELECT attname::text FROM pg_attribute WHERE attrelid=c.oid AND attnum>0 AND NOT attisdropped)
	  AND EXISTS (SELECT 1 FROM pg_class s WHERE s.relnamespace=current_schema()::regnamespace
		  AND s.relkind='S' AND s.relpersistence='p' AND s.relname='venue_rest_calls_ticket_seq'
		  AND s.oid=pg_get_serial_sequence('venue_rest_calls','ticket')::regclass)
	  AND to_regprocedure('venue_window_now()') IS NOT NULL
	  AND to_regprocedure('recon_spot_net_v33(text,jsonb)') IS NOT NULL
	  AND to_regprocedure('recon_spot_net(text,jsonb)') IS NOT NULL`).Scan(&tables))
	if tables != 7 {
		t.Fatalf("missing managed migration facts, got %d venue tables", tables)
	}
	return tables
}

// Reconcile the durable FIFO rows with their heads after the run, outside
// the timed workload. The compatibility view alone could mask an old schema.
func managedPositionTables(t *testing.T, c *pgx.Conn) int {
	t.Helper()
	var tables int
	requireOK(t, c.QueryRow(t.Context(), `SELECT count(*) FROM pg_class
		WHERE relnamespace=current_schema()::regnamespace AND relkind='r' AND relpersistence='p'
		AND relname IN ('position_heads','position_lots')
		AND EXISTS (SELECT FROM pg_class WHERE relnamespace=current_schema()::regnamespace
			AND relkind='v' AND relname='positions')`).Scan(&tables))
	if tables != 2 {
		t.Fatalf("missing durable position tables or compatibility view, got %d tables", tables)
	}
	expect(t, c, `NOT EXISTS (
		SELECT FROM position_heads h FULL JOIN (
			SELECT entity_id,instrument,count(*) AS n,sum(quantity) AS total
			FROM position_lots GROUP BY entity_id,instrument
		) l USING (entity_id,instrument)
		WHERE h.lot_count IS DISTINCT FROM coalesce(l.n,0)
		   OR h.lot_total IS DISTINCT FROM coalesce(l.total,0)
		   OR abs(h.net) IS DISTINCT FROM h.lot_total)`)
	return tables
}

func managedFacts(t *testing.T, d *database, a postgres.ClientAccounts) managedFingerprint {
	t.Helper()
	managedVenueTables(t, d.a)
	managedPositionTables(t, d.a)
	ctx := t.Context()
	s := postgres.New(d.a)
	state, err := s.ExecutionState(ctx, "issuer")
	requireOK(t, err)
	progress, err := s.ExecutionProgress(ctx, "issuer", "stop")
	requireOK(t, err)
	if !state.Halted || !progress.AllStopped() {
		t.Fatal("managed halt or acknowledgement lost")
	}
	expect(t, d.b, `(SELECT count(*)=1 AND bool_and(imported AND revision=1) FROM ops_policy_versions)
 AND (SELECT count(*)=1 AND bool_and(snapshot->>'BoardRevision'='1') FROM order_quotes)
 AND (SELECT count(*)=1 FROM order_receipts)
 AND (SELECT count(*)=1 FROM customer_trades)
 AND (SELECT count(*)=1 FROM positions WHERE instrument='BTC/USDT' AND net=-0.05 AND config_revision=1
      AND jsonb_array_length(lots)=1)
 AND (SELECT count(*)=1 FROM position_lots l JOIN risk_legs r USING(entity_id,instrument,revision,event_id)
      JOIN risk_events e ON e.entity_id=l.entity_id AND e.id=l.event_id
      WHERE l.entity_id='issuer' AND l.instrument='BTC/USDT' AND l.revision=1 AND l.quantity=0.05
        AND r.quantity=-0.05 AND l.opened_us=e.confirmed_us AND l.due_us=e.confirmed_us+r.short_us)
 AND (SELECT count(*)=1 FROM hedge_tasks)
 AND NOT EXISTS (SELECT FROM venue_orders)
 AND (SELECT count(*)=1 FROM obligations WHERE client_order_id='both-sides'
      AND receive_currency='USDT' AND receivable=3503.5 AND pay_currency='BTC' AND payable=0.05)
 AND (SELECT count(*)=2 AND count(*) FILTER(WHERE action='RECEIVE' AND delta=3503.5 AND effect='HOLD')=1
      AND count(*) FILTER(WHERE action='DELIVER' AND delta=0.05 AND effect='RELEASE')=1 FROM settlement_actions)
 AND (SELECT count(*)=1 FROM capacity_usage WHERE institution_id='client' AND used=0)
 AND (SELECT count(*)=2 FROM ops_movements)
 AND (SELECT count(*)=2 AND count(DISTINCT currency)=2 AND count(DISTINCT proof)=2 FROM ops_recon_movement_proofs)
 AND (SELECT count(*)=1 FROM recon_cuts) AND (SELECT count(*)=1 FROM recon_runs)
 AND to_regprocedure('recon_spot_net_v33(text,jsonb)') IS NOT NULL
 AND (SELECT count(*)=1 AND bool_and(m->>'value'='0.05' AND m->>'compare'='0.05' AND NOT (m ? 'exchangeTrading'))
      FROM jsonb_array_elements(recon_spot_net('issuer',recon_material('issuer','[]'::jsonb))->'Metrics') AS m
      WHERE m->>'Check'='RECON-05' AND m->>'asset'='BTC/USDT')
 AND (SELECT count(*)=4 AND bool_and(balance=0 AND registry_active)
      FROM ledger_accounts WHERE category='CLIENT' AND owner_key='client')
 AND (SELECT count(*)=4 AND count(*) FILTER(WHERE e.account_key=$1)=2 AND count(*) FILTER(WHERE e.account_key=$2)=2
      FROM entries e JOIN journals j ON e.entity_id=j.entity_id AND e.journal_id=j.id WHERE j.event_kind='ALLOCATION')
 AND NOT EXISTS (SELECT FROM entries GROUP BY entity_id,journal_id,currency
      HAVING sum(CASE side WHEN 'D' THEN amount ELSE -amount END)<>0)`, a.Settlement, a.Unallocated)
	return managedDigest(t, d.a)
}

// Keep the managed settlement profile intact. A second schema in the
// same cold copy holds an equal-total, wrong-desk exchange. Verify both
// the retained report and a fresh comparison after each restart.
func coldExchange(t *testing.T) func() {
	t.Helper()
	d := payments(t)
	extendSchema(t, d.database, "00034_recon_exchange")
	ctx := t.Context()
	execute(t, d.a, `INSERT INTO risk_books(entity_id) VALUES('issuer') ON CONFLICT DO NOTHING;
 INSERT INTO positions(entity_id,instrument) VALUES('issuer','EUR/USD')`)
	apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: "desk2", Category: "TRADING", Owner: "issuer", Subaccount: "desk2", Currency: "EUR"})).check(t, nil, false)
	target, to := d.secondBank(t)
	cmd, v := d.transfer(t, target, to, "EXCHANGE", "cold-fx")
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	d.submit(t, d.confirmed(t, cmd), "")
	exchangeShift(t, d.database, "EUR", "exchange", "desk2", "18")
	r := exchangeMismatch(t, d.database, "cold-shift", "EUR/USD", "-18", "-18", deskDifference{"desk2", "0", "-18", "-18"}, deskDifference{"exchange", "-18", "0", "18"})
	before := managedDigest(t, d.a)
	items := boardGet(t, d.database, boardOperator(), r, "").Items
	return func() {
		t.Helper()
		d.a = connect(t, d.cfg)
		if before != managedDigest(t, d.a) || !reflect.DeepEqual(items, boardGet(t, d.database, boardOperator(), r, "").Items) {
			t.Fatal("restored exchange facts or findings differ")
		}
		expect(t, d.a, `(WITH frames AS (
 SELECT c.material AS saved, recon_spot_net('issuer',recon_material('issuer','[]')) AS replay
 FROM recon_cuts c WHERE c.id=$1
 ), checks AS (
 SELECT name,jsonb_agg(m ORDER BY seq) AS entries
 FROM frames CROSS JOIN LATERAL (VALUES ('saved',saved),('replay',replay)) AS f(name,frame)
 CROSS JOIN LATERAL jsonb_array_elements(frame->'Metrics') WITH ORDINALITY AS l(m,seq)
 WHERE m->>'Check'='RECON-05' AND m->>'asset'='EUR/USD'
 GROUP BY name)
 SELECT count(*)=2 AND count(DISTINCT entries)=1
 AND bool_and(jsonb_array_length(entries)=2 AND entries#>>'{0,account}'='desk2' AND entries#>>'{1,account}'='exchange') FROM checks)`, r.Cut.ID)
	}
}

// Commit two synthetic admissions before the cut. The first receives a
// simulated 429 with a 25 ms delay, the second has no known outcome. Only
// the venue clock in this disposable schema is frozen across reconnects.
func coldVenueWindows(t *testing.T, d *database) func(readOnly bool) {
	t.Helper()
	ctx := t.Context()
	execute(t, d.a, `CREATE OR REPLACE FUNCTION venue_window_now() RETURNS bigint LANGUAGE sql VOLATILE AS
 $$ SELECT 1000000::bigint $$`)
	banned, pending := venueApproval(), venueApproval()
	banned.Accounts[0].GapUS, pending.Accounts[0].GapUS = 1000, 1000
	pending.Egress, pending.Batch = "second", "batch-b"
	pending.Accounts[0].Account, pending.Accounts[0].UID = "three", 303
	pending.Accounts[1].Account, pending.Accounts[1].UID = "four", 404
	s := postgres.New(d.a)
	requireOK(t, s.ApproveVenueWindow(ctx, banned))
	requireOK(t, s.ApproveVenueWindow(ctx, pending))
	p, q := windowScope(banned, 0), windowScope(pending, 0)
	done := windowClaim(t, s, p, "NEW", "cold-429", nil)
	windowFinish(t, s, p, done, 25, true, nil)
	open := windowClaim(t, s, q, "NEW", "cold-pending", nil)
	expect(t, d.b, `(SELECT count(*)=2 AND bool_and(w.revision=1 AND raw_total=20 AND raw_left=19
      AND weight_total=400 AND weight_left=399 AND reserve_raw=2 AND reserve_weight=5
      AND observed_us=1000000 AND claimed_us=observed_us AND next_us=1001000
      AND kind='NEW' AND raw_cost=1 AND weight_cost=1 AND orders_cost=1)
 AND count(*) FILTER(WHERE w.egress='shared' AND w.batch='batch-a' AND uid=101 AND reference='cold-429'
      AND ticket=$1 AND live_ticket=0 AND blocked_until_us=1025000)=1
 AND count(*) FILTER(WHERE w.egress='second' AND w.batch='batch-b' AND uid=303 AND reference='cold-pending'
      AND ticket=$2 AND live_ticket=$2 AND blocked_until_us=0)=1
 FROM venue_windows w JOIN venue_rest_calls USING(venue,egress,revision,batch))
 AND (SELECT count(*)=4 AND bool_and(orders_total=5 AND orders_left=CASE WHEN uid IN (101,303) THEN 4 ELSE 5 END)
      FROM venue_window_accounts)
 AND (SELECT is_called AND last_value=$2 FROM venue_rest_calls_ticket_seq)`, done, open)
	return func(readOnly bool) {
		t.Helper()
		store := postgres.New(d.b)
		expect(t, d.b, "venue_window_now()=1000000")
		for _, a := range []spot.WindowApproval{banned, pending} {
			// A sibling has its own unused order quota and no per-UID gap.
			peer := windowScope(a, 1)
			requireOK(t, store.CheckVenueInbound(ctx, peer))
			if readOnly {
				ticket, err := store.ClaimVenueWindow(ctx, peer, spot.WindowUse{Kind: "NEW", Reference: "cold-peer"})
				code(t, err, "25006")
				if ticket != 0 {
					t.Fatal("read-only recovery issued a ticket")
				}
				continue
			}
			windowClaim(t, store, peer, "NEW", "cold-peer", postgres.ErrCapacity)
			windowClaim(t, store, peer, "LOOKUP", "", postgres.ErrCapacity)
		}
		if readOnly {
			return
		}
		// Advance only after comparing all cut and replay digests. At the
		// cooldown boundary the original reference alone prevents reissue.
		execute(t, d.a, `CREATE OR REPLACE FUNCTION venue_window_now() RETURNS bigint LANGUAGE sql VOLATILE AS
 $$ SELECT 1025000::bigint $$`)
		windowClaim(t, store, p, "NEW", "cold-429", postgres.ErrConflict)
		windowClaim(t, store, q, "NEW", "cold-pending", postgres.ErrCapacity)
	}
}

func TestInfraManagedColdRestore(t *testing.T) {
	dsn, ctl := crashCluster(t)
	t.Setenv("LPMM_TEST_DSN", dsn)
	d := openDatabase(t)
	data := coldDirectory(t, d)
	ctx := t.Context()
	// 00001 is applied by openDatabase. paymentBothSides applies 31..33
	// and uses the actual managed order, movement and allocation paths.
	names := managedMigrations(t)
	var down string
	for _, name := range names[1:30] {
		_, down = extendSchema(t, d, name)
	}
	// Admission reads the last one, so it has to be there before the first quote.
	extendSchema(t, d, names[managedMigrationCount-1])
	var material [32]byte
	_, err := rand.Read(material[:])
	requireOK(t, err)
	key, err := registry.NewProtector("local", material[:])
	requireOK(t, err)
	v := boardDirectory(t, d, key)
	client := clientImport("client")
	client.Assets = []string{"BTC", "USDT"}
	var accounts postgres.ClientAccounts
	apply(ctx, d.a, importClient(client, &accounts)).check(t, nil, false)
	scope, _ := configureOrderClient(t, d, accounts.Settlement)
	board := enrollBoardRules(t, v, scope, down)
	q := orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}
	orderQuote(t, d, scope, q, orders.ErrUnavailable)
	paymentBothSides(t, board, accounts.Unallocated)
	for _, name := range names[33 : managedMigrationCount-1] {
		extendSchema(t, d, name)
	}
	checkWindows := coldVenueWindows(t, d)
	board.stopAndAck(t)
	// Capture a real local reconciliation cut. No third-party statement
	// is supplied, so this proves retention, not independent agreement.
	boardCapture(t, d, "managed-cold")
	var original orders.Receipt
	requireOK(t, d.a.QueryRow(ctx, "SELECT receipt FROM order_receipts").Scan(&original))
	checkExchange := coldExchange(t)
	before := managedFacts(t, d, accounts)
	// Negative control: changing an otherwise unasserted fact changes the
	// fingerprint even when order counts and accounting totals match.
	execute(t, d.a, "BEGIN; INSERT INTO execution_locks VALUES('extra')")
	if managedDigest(t, d.a).rows == before.rows {
		t.Fatal("omitted unrelated business facts")
	}
	execute(t, d.a, "ROLLBACK")
	restored := restoreReadOnly(t, d, data, ctl)
	checkWindows(true)
	readOnly := managedFacts(t, d, accounts)
	checkExchange()
	if readOnly != before {
		t.Fatal("managed read-only restore differs")
	}
	ms := time.Since(restored.start).Milliseconds()
	reopenCold(t, d, ctl)
	reopened := managedFacts(t, d, accounts)
	checkExchange()
	if reopened != before {
		t.Fatal("managed read/write reopen differs")
	}
	orderQuote(t, d, scope, q, orders.ErrUnavailable)
	// Neither the backup nor a local reconciliation cut grants permission
	// to resume. A fresh independent approval is still mandatory.
	_, err = board.call(t, policyboard.Resume{OperationID: "resume", ExpectedVersion: "2", Proof: "not-approved", Reason: "local recovery check"})
	opsWant(t, err, "NOT_FOUND")
	var retry postgres.ClientAccounts
	apply(ctx, d.a, importClient(client, &retry)).check(t, nil, true)
	var r orders.Receipt
	x := orders.Intent{ClientOrderID: "both-sides", QuoteID: original.QuoteID, Quantity: "0.05", SeenPrice: "70070"}
	apply(ctx, d.a, executeOrder(scope, x, &r)).check(t, nil, true)
	original.Replay = true
	if retry.Settlement != accounts.Settlement || retry.Unallocated != accounts.Unallocated ||
		r.Mismatch || r.FillID == "" || !reflect.DeepEqual(r, original) {
		t.Fatal("managed retry changed ledger or execution identity")
	}
	// ON CONFLICT can consume sequence numbers on a replay. Business rows
	// must still be identical, including every ledger and evidence entry.
	afterReplay := managedFacts(t, d, accounts)
	if afterReplay.rows != before.rows {
		t.Fatal("managed retry changed business facts")
	}
	// Compute the expected full digest in a rolled-back fixture transaction.
	// Only the two observed timestamps may move, never a ticket or a debit.
	execute(t, d.a, "BEGIN; UPDATE venue_windows SET observed_us=1025000")
	expected := managedDigest(t, d.a)
	execute(t, d.a, "ROLLBACK")
	if managedDigest(t, d.a) != afterReplay {
		t.Fatal("clock expectation was not rolled back")
	}
	checkWindows(false)
	if managedDigest(t, d.a) != expected {
		t.Fatal("blocked venue retry changed facts beyond the clock observations")
	}
	requireOK(t, verifyCold(restored.path, restored.digest))
	t.Logf("T43 MANAGED_COLD_RESTORE migrations=%d venue_tables=%d position_tables=%d sha256=%s elapsed_ms=%d before=%s read_only=%s reopened=%s "+
		"rows_before=%s rows_after_replay=%s policy=1 trades=1 movements=2 allocations=2 recon_runs=1 "+
		"read_only_verified=true halted=true unapproved_resume_denied=true replay=true external_sends=0",
		len(names), managedVenueTables(t, d.a), managedPositionTables(t, d.a), restored.digest, ms,
		before.all, readOnly.all, reopened.all, before.rows, afterReplay.rows)
}
