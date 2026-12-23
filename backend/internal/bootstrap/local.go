package bootstrap

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/cloudwego/hertz/pkg/common/hlog"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
)

// Both values are deliberately empty in every ordinary build. The local
// harness binds one temporary binary to one private directory and one set of
// migrations. Neither a DSN nor an arbitrary SQL script is a runtime option.
var localRoot, localDigest string
var errIsolation = errors.New("本地演示未启动或隔离条件不满足，请用 scripts/local_demo.py 新建一次性环境")
var demoRoot = regexp.MustCompile(`^(/private)?/tmp/lpmm-demo-[A-Za-z0-9_-]{8,32}$`)

type localSetup struct {
	enabled features
	root    string
	sql     string
	cert    tls.Certificate
}

func localBootstrap(ctx context.Context, cfg Config, enabled features) error {
	// Do not print connection diagnostics, private paths, payloads or SQL.
	hlog.SetOutput(io.Discard)
	setup, err := localInput(cfg, localRoot, localDigest, os.Environ(), os.Stdin)
	setup.enabled = enabled
	return launch(ctx, setup, err, localPool, startSites)
}
func launch(ctx context.Context, setup localSetup, err error, open poolMaker, start func(context.Context, localSetup, localCluster) error) error {
	if err != nil || runIsolated(ctx, setup, open, start) != nil {
		return errIsolation
	}
	return nil
}

func localInput(cfg Config, root, digest string, env []string, in io.Reader) (localSetup, error) {
	var v localSetup
	if cfg != (Config{Platform: "127.0.0.1:8080", Ops: "127.0.0.1:8081", LocalDemo: true}) || !demoRoot.MatchString(root) {
		return v, errIsolation
	}
	for _, item := range env {
		k, _, _ := strings.Cut(item, "=")
		if slices.Contains(featureSwitches, k) {
			continue
		}
		k = strings.ToUpper(k)
		if strings.HasPrefix(k, "PG") || strings.HasPrefix(k, "LPMM_") || strings.HasSuffix(k, "_PROXY") {
			return v, errIsolation
		}
	}
	st, err := os.Lstat(root)
	if err != nil || !st.IsDir() || st.Mode().Perm() != 0700 || os.Mkdir(filepath.Join(root, "claimed"), 0700) != nil {
		return v, errIsolation
	}
	body, err := io.ReadAll(io.LimitReader(in, 8<<20))
	if err != nil || len(body) == 0 || fmt.Sprintf("%x", sha256.Sum256(body)) != digest {
		return v, errIsolation
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(root, "crt"), filepath.Join(root, "key"))
	if err != nil {
		return v, errIsolation
	}
	return localSetup{root: root, sql: string(body), cert: cert}, nil
}

type localDB interface {
	postgres.Beginner
	Close()
}

type localCluster struct {
	trading, control, ops localDB
}
type poolMaker func(context.Context, *pgxpool.Config) (localDB, error)

func localPool(ctx context.Context, config *pgxpool.Config) (localDB, error) {
	return pgxpool.NewWithConfig(ctx, config)
}

// Refuse any pre-existing schema or server, even on localhost. Both the
// effective data directory and the startup marker must match this process.
const freshDB = `SELECT current_user='lpmm_test' AND current_database()='postgres'
 AND inet_server_addr() IS NULL AND current_setting('listen_addresses')=''
 AND current_setting('server_version_num')='190000'
 AND current_setting('data_directory')=$1||'/data'
 AND current_setting('unix_socket_directories')=$1
 AND current_setting('lpmm.demo',true)=$1
 AND pg_postmaster_start_time() >= now()-interval '1 minute'
 AND NOT EXISTS(SELECT FROM pg_database WHERE datname NOT IN ('postgres','template0','template1'))
 AND NOT EXISTS(SELECT FROM pg_namespace WHERE nspname !~ '^pg_' AND nspname NOT IN ('public','information_schema'))
 AND NOT EXISTS(SELECT FROM pg_class WHERE relnamespace='public'::regnamespace)
 AND NOT EXISTS(SELECT FROM pg_proc WHERE pronamespace='public'::regnamespace)
 -- Empty public also excludes standalone types, domains and collations.
 AND NOT EXISTS(SELECT FROM pg_depend
                WHERE refclassid='pg_namespace'::regclass AND refobjid='public'::regnamespace)
 AND NOT EXISTS(SELECT FROM pg_roles WHERE rolname <> current_user AND (rolcanlogin OR rolname !~ '^pg_'))`

// File names and a per-build digest alone cannot establish that a migration
// reached its final statements. Check the reporting schema and the deferred
// payment and correction guards before committing the disposable cluster.
const localSchema = `SELECT to_regclass('public.ops_recon_explanations') IS NOT NULL
 AND to_regclass('public.ops_book_exports') IS NOT NULL
 AND to_regclass('public.ops_pending_payments') IS NOT NULL
 -- 00034 preserves the earlier comparator and installs the desk-aware one.
 AND to_regprocedure('public.recon_spot_net_v33(text,jsonb)') IS NOT NULL
 AND to_regprocedure('public.recon_spot_net(text,jsonb)') IS NOT NULL
 -- 00037 keeps customer wallets out of every trading route.
 AND EXISTS (SELECT FROM pg_trigger WHERE tgrelid='public.trading_policies'::regclass AND tgname='trading_policy_scope' AND tgenabled='O')
 -- The migration principal owns seven venue and two position tables.
 -- Partial schema or missing fences cannot authorize a run.
 AND (WITH required(name, needed) AS (VALUES
      ('venue_egresses','venue egress revision'),
      ('venue_batches','venue batch egress retired'),
      ('venue_windows','venue egress revision batch from_us until_us raw_total weight_total raw_left weight_left reserve_raw reserve_weight observed_us blocked_until_us live_ticket'),
      ('venue_uids','venue uid account'),
      ('venue_aliases','venue account egress batch uid entity_id'),
      ('venue_window_accounts','venue egress revision account uid orders_left orders_total gap_us'),
      ('venue_rest_calls','ticket venue egress revision batch account uid kind reference raw_cost weight_cost orders_cost claimed_us next_us'),
      ('position_heads','entity_id instrument revision net average open_cost realized stopped route_blocked config_revision control_id excess_us wake_us reason lot_count lot_total'),
      ('position_lots','entity_id instrument revision event_id quantity opened_us due_us'))
      SELECT count(*)=9 FROM required r JOIN pg_class c ON r.name=c.relname::text
      WHERE c.relnamespace='public'::regnamespace AND c.relkind='r' AND c.relpersistence='p'
        AND c.relowner=current_user::regrole AND string_to_array(r.needed,' ') <@ ARRAY(
          SELECT attname::text FROM pg_attribute WHERE attrelid=c.oid AND attnum>0 AND NOT attisdropped))
 -- The old shape is a view. Only a fixed-path owner trigger may project the FIFO rows.
 AND EXISTS (SELECT FROM pg_class c WHERE c.oid=to_regclass('public.positions')
      AND c.relkind='v' AND c.relowner=current_user::regrole AND ARRAY(
        SELECT attname::text FROM pg_attribute WHERE attrelid=c.oid AND attnum>0 AND NOT attisdropped ORDER BY attnum)
      = string_to_array('entity_id instrument revision net average open_cost realized lots stopped route_blocked config_revision control_id excess_us wake_us reason',' '))
 AND EXISTS (SELECT FROM pg_trigger t JOIN pg_proc p ON p.oid=t.tgfoid
      WHERE t.tgrelid='public.position_heads'::regclass AND t.tgname='position_lots_guard'
        AND t.tgenabled='O' AND t.tgtype=23 -- BEFORE INSERT OR UPDATE FOR EACH ROW
        AND p.oid=to_regprocedure('public.project_position_lots()')
        AND p.prosecdef AND p.proowner=current_user::regrole
        AND 'search_path=pg_catalog, public, pg_temp'=ANY(p.proconfig))
 AND EXISTS (SELECT FROM pg_proc WHERE oid=to_regprocedure(
        'public.advance_position_lots(public.risk_legs,bigint,numeric,bigint,numeric)')
      AND NOT prosecdef AND proowner=current_user::regrole
      AND 'search_path=pg_catalog, public, pg_temp'=ANY(proconfig))
 AND EXISTS (SELECT FROM pg_proc WHERE oid=to_regprocedure('public.replay_position_lots()')
      AND NOT prosecdef AND proowner=current_user::regrole
      AND 'search_path=pg_catalog, public, pg_temp'=ANY(proconfig))
 AND EXISTS (SELECT FROM pg_constraint WHERE conrelid='public.position_heads'::regclass
      AND conname='position_lots_balance' AND contype='c' AND convalidated AND conenforced)
 AND EXISTS (SELECT FROM pg_trigger WHERE tgrelid='public.position_heads'::regclass
      AND tgname='resume_position' AND tgenabled='O')
 AND (SELECT count(*)=3 FROM pg_index WHERE indisvalid AND indisready AND indrelid='public.position_lots'::regclass
      AND indexrelid IN (to_regclass('public.position_lots_fifo'),to_regclass('public.position_lots_deferred'),
                       to_regclass('public.position_lots_immediate')))
 AND pg_get_serial_sequence('public.venue_rest_calls','ticket')::regclass=to_regclass('public.venue_rest_calls_ticket_seq')
 AND to_regprocedure('public.venue_window_now()') IS NOT NULL
 AND EXISTS(SELECT FROM pg_constraint WHERE conrelid='public.venue_egresses'::regclass
      AND conname='venue_current_window' AND confrelid='public.venue_windows'::regclass
      AND contype='f' AND convalidated AND condeferrable AND condeferred)
 AND (SELECT count(*)=2 FROM pg_index WHERE indisunique AND indisvalid AND indisready
      AND (indrelid,indexrelid) IN (
        ('public.venue_batches'::regclass,to_regclass('public.venue_active_batch')),
        ('public.venue_rest_calls'::regclass,to_regclass('public.venue_once_per_uid'))))
 AND (SELECT count(*)=2 FROM pg_trigger WHERE tgenabled='O' AND (tgrelid,tgname::text) IN (
        ('public.venue_uids'::regclass,'venue_uid_immutable'),
        ('public.venue_rest_calls'::regclass,'venue_call_immutable')))
 -- 00031 creates an empty placeholder. The final 00033 view binds actual
 -- posting legs, fee accounts and reversal proofs before we can proceed.
 AND (SELECT count(*)=7 FROM information_schema.view_table_usage
      WHERE view_schema='public' AND view_name='ops_recon_movement_proofs' AND table_schema='public'
        AND table_name IN ('ops_movements','ops_movement_legs','ops_movement_proofs','registry_movements',
                           'registry_bindings','ops_movement_reversals','ops_movement_correction_proofs'))
 AND (SELECT count(*)=3 FROM pg_trigger
      WHERE tgenabled='O' AND tgdeferrable AND tginitdeferred AND (tgrelid, tgname::text) IN (
        ('public.ops_movements'::regclass,'verify_registered_payment'),
        ('public.cash_evidence'::regclass,'require_registered_payment'),
        ('public.journals'::regclass,'require_registered_correction')))`

func runIsolated(ctx context.Context, v localSetup, open poolMaker, start func(context.Context, localSetup, localCluster) error) error {
	config, err := pgxpool.ParseConfig("host='" + v.root + "' port=59871 user=lpmm_test dbname=postgres sslmode=disable connect_timeout=5")
	if err != nil {
		return errIsolation
	}
	config.MaxConns = postgres.TradingConnections
	config.ConnConfig.RuntimeParams = map[string]string{"statement_timeout": "10s", "lock_timeout": "5s"}
	config.ConnConfig.Fallbacks = nil
	socket := filepath.Join(v.root, ".s.PGSQL.59871")
	config.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network != "unix" || addr != socket {
			return nil, errIsolation
		}
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}

	var dbs localCluster
	for _, slot := range []*localDB{&dbs.trading, &dbs.control, &dbs.ops} {
		db, err := open(ctx, config.Copy())
		if err != nil {
			return errIsolation
		}
		defer db.Close()
		*slot = db
	}
	if err = migrateLocal(ctx, dbs.trading, v); err != nil {
		return errIsolation
	}
	return start(ctx, v, dbs)
}

// Pin the empty-cluster proof and every migration to a single transaction.
// Never retry if the bootstrap commit cannot be confirmed.
func migrateLocal(ctx context.Context, db postgres.Beginner, v localSetup) error {
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var fresh bool
	if tx.QueryRow(ctx, freshDB, v.root).Scan(&fresh) != nil || !fresh {
		return errIsolation
	}
	if _, err = tx.Exec(ctx, v.sql); err != nil {
		return err
	}
	var ready bool
	if tx.QueryRow(ctx, localSchema).Scan(&ready) != nil || !ready {
		return errIsolation
	}
	return tx.Commit(ctx)
}
