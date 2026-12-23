package bootstrap

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/cloudwego/hertz/pkg/common/hlog"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func checkLocal(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func privateFolder(t *testing.T) string {
	t.Helper()
	// MkdirTemp appends a variable-length number. The valid fixture must
	// always meet the same suffix bound as the Python launcher.
	root, err := os.MkdirTemp("/tmp", "lpmm-demo-fixture-")
	checkLocal(t, err)
	t.Cleanup(func() { checkLocal(t, os.RemoveAll(root)) })
	return root
}
func ephemeralCert(t *testing.T, dir string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	checkLocal(t, err)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour)}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	checkLocal(t, err)
	data, err := x509.MarshalPKCS8PrivateKey(key)
	checkLocal(t, err)
	for name, b := range map[string]pem.Block{"crt": {Type: "CERTIFICATE", Bytes: cert}, "key": {Type: "PRIVATE KEY", Bytes: data}} {
		checkLocal(t, os.WriteFile(filepath.Join(dir, name), pem.EncodeToMemory(&b), 0600))
	}
}

func TestLocalRootLength(t *testing.T) {
	for _, n := range []int{1, 7, 8, 32, 33} {
		if demoRoot.MatchString("/tmp/lpmm-demo-"+strings.Repeat("2", n)) != (n >= 8 && n <= 32) {
			t.Fatal("unexpected isolation boundary for suffix length", n)
		}
	}
}

func TestLocalInputOneUse(t *testing.T) {
	cfg := Config{"127.0.0.1:8080", "127.0.0.1:8081", true}
	t.Cleanup(func() { hlog.SetOutput(os.Stderr) })
	if Run(t.Context(), cfg) != errIsolation {
		t.Fatal("ordinary build accepted demo")
	}
	const script = "SELECT 1;"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(script)))
	for _, tc := range []struct {
		name, platform, ops, env, sql string
		private, cert, ok             bool
	}{
		{"valid", cfg.Platform, cfg.Ops, "LANG=C", script, true, true, true},
		{"feature switch", cfg.Platform, cfg.Ops, deskSwitch + "=true", script, true, true, true},
		{"other switch", cfg.Platform, cfg.Ops, deskSwitch + "S=true", script, true, true, false},
		{"changed SQL", cfg.Platform, cfg.Ops, "", script + ";", true, true, false},
		{"empty", cfg.Platform, cfg.Ops, "", "", true, true, false},
		{"platform override", "127.0.0.2:8080", cfg.Ops, "", script, true, true, false},
		{"operations override", cfg.Platform, "127.0.0.1:8181", "", script, true, true, false},
		{"connection override", cfg.Platform, cfg.Ops, "PGSERVICE=x", script, true, true, false},
		{"test DSN", cfg.Platform, cfg.Ops, "LPMM_TEST_DSN=unexpected", script, true, true, false},
		{"proxy", cfg.Platform, cfg.Ops, "https_proxy=x", script, true, true, false},
		{"permissive", cfg.Platform, cfg.Ops, "", script, false, true, false},
		{"missing keypair", cfg.Platform, cfg.Ops, "", script, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := privateFolder(t)
			if !tc.private {
				checkLocal(t, os.Chmod(root, 0750))
			}
			if tc.cert {
				ephemeralCert(t, root)
			}
			got, err := localInput(Config{tc.platform, tc.ops, true}, root, digest, []string{tc.env}, strings.NewReader(tc.sql))
			if !tc.ok {
				if !errors.Is(err, errIsolation) {
					t.Fatal("accepted unsafe input")
				}
				return
			}
			if err != nil || got.root != root || got.sql != script || got.cert.PrivateKey == nil {
				t.Fatal("missing verified input")
			}
			if _, err = localInput(cfg, root, digest, nil, strings.NewReader(script)); err != errIsolation {
				t.Fatal("reused boot")
			}
		})
	}
	real := privateFolder(t)
	link := privateFolder(t)
	checkLocal(t, os.Remove(link))
	checkLocal(t, os.Symlink(real, link))
	if _, err := localInput(cfg, link, digest, nil, strings.NewReader(script)); err != errIsolation {
		t.Fatal("symlink accepted")
	}
	if _, err := os.Stat(filepath.Join(real, "claimed")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("followed symlink")
	}
}

type fakeDatabase struct {
	t                          *testing.T
	fresh, ready               bool
	query, exec, start, schema error
	closed, queries, writes    int
	root, sql                  string
}

func (db *fakeDatabase) Close() { db.closed++ }
func (db *fakeDatabase) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	return &testLocalTx{db: db}, db.start
}
func (tx *testLocalTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	db := tx.db
	db.queries++
	if db.queries == 2 {
		if db.writes != 1 || len(args) != 0 {
			db.t.Fatal("schema check outside migration")
		}
		for _, item := range []string{
			"ops_recon_explanations", "ops_book_exports", "ops_pending_payments",
			"to_regprocedure('public.recon_spot_net_v33(text,jsonb)') IS NOT NULL",
			"to_regprocedure('public.recon_spot_net(text,jsonb)') IS NOT NULL",
			"tgname='trading_policy_scope' AND tgenabled='O'",
			"venue_egresses", "venue_batches", "venue_uids", "venue_aliases", "venue_window_accounts", "venue_rest_calls",
			"observed_us blocked_until_us live_ticket", "c.relowner=current_user::regrole", "c.relpersistence='p'",
			"pg_get_serial_sequence('public.venue_rest_calls','ticket')", "venue_rest_calls_ticket_seq",
			"to_regprocedure('public.venue_window_now()') IS NOT NULL", "venue_current_window", "convalidated AND condeferrable AND condeferred",
			"indisunique AND indisvalid AND indisready", "venue_once_per_uid", "venue_active_batch", "venue_uid_immutable", "venue_call_immutable",
			"information_schema.view_table_usage", "view_schema='public'", "table_schema='public'",
			"view_name='ops_recon_movement_proofs'", "count(*)=7", "'ops_movements'", "'ops_movement_legs'",
			"ops_movement_proofs", "registry_movements", "registry_bindings", "ops_movement_reversals", "ops_movement_correction_proofs",
			"verify_registered_payment", "require_registered_payment", "require_registered_correction", "tgdeferrable", "tginitdeferred", "tgenabled='O'", "count(*)=3",
		} {
			if !strings.Contains(sql, item) {
				db.t.Fatal("missing post-migration check", item)
			}
		}
		return db
	}
	for _, item := range []string{
		"lpmm_test", "current_database()", "inet_server_addr() IS NULL", "listen_addresses", "190000",
		"data_directory", "unix_socket_directories", "lpmm.demo", "pg_postmaster_start_time",
		"pg_database", "pg_namespace", "pg_class", "pg_proc", "NOT EXISTS(SELECT FROM pg_depend",
		"refclassid='pg_namespace'::regclass", "refobjid='public'::regnamespace",
		"pg_roles", "rolname <> current_user AND (rolcanlogin OR rolname !~ '^pg_')",
	} {
		if !strings.Contains(sql, item) {
			db.t.Fatalf("missing database isolation check %s", item)
		}
	}
	if len(args) != 1 || args[0] != db.root {
		db.t.Fatal("wrong root")
	}
	return db
}
func (db *fakeDatabase) Scan(dest ...any) error {
	if db.queries == 2 {
		*dest[0].(*bool) = db.ready
		return db.schema
	}
	*dest[0].(*bool) = db.fresh
	return db.query
}
func (tx *testLocalTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	db := tx.db
	db.writes++
	if !db.fresh || db.queries != 1 || sql != db.sql || len(args) > 0 {
		db.t.Fatal("unverified migration")
	}
	return pgconn.CommandTag{}, db.exec
}

type testLocalTx struct {
	pgx.Tx
	db *fakeDatabase
}

func (tx *testLocalTx) Commit(context.Context) error {
	if tx.db.sql != "" && (tx.db.queries != 2 || !tx.db.ready || tx.db.schema != nil) {
		tx.db.t.Fatal("committed incomplete local schema")
	}
	return nil
}
func (tx *testLocalTx) Rollback(context.Context) error { return nil }

func TestLocalDatabaseGate(t *testing.T) {
	ctx := t.Context()
	const dir = "/tmp/lpmm-demo-testonly"
	fault := errors.New("private failure")
	for _, name := range []string{"start", "ops-pool", "existing", "query", "migration", "incomplete", "schema-error", "launch", "begin"} {
		t.Run(name, func(t *testing.T) {
			var opened []*fakeDatabase
			served := false
			setup := localSetup{root: dir, sql: "SELECT 1;"}
			open := func(c context.Context, cfg *pgxpool.Config) (localDB, error) {
				x := cfg.ConnConfig
				if cfg.MaxConns != 5 || x.Host != dir || x.Port != 59871 || x.User != "lpmm_test" || x.Database != "postgres" || len(x.Fallbacks) > 0 || x.ConnectTimeout != 5*time.Second || x.RuntimeParams["lock_timeout"] != "5s" {
					t.Fatal("unsafe pool")
				}
				halted, cancel := context.WithCancel(c)
				cancel()
				socket := dir + "/.s.PGSQL.59871"
				for _, bad := range [][2]string{{"tcp", socket}, {"unix", socket + "2"}} {
					if _, e := x.DialFunc(halted, bad[0], bad[1]); e != errIsolation {
						t.Fatal("outside socket")
					}
				}
				if _, e := x.DialFunc(halted, "unix", socket); !errors.Is(e, context.Canceled) {
					t.Fatalf("unexpected dial %v", e)
				}
				if len(opened) == 2 && name == "ops-pool" {
					return nil, fault
				}
				db := &fakeDatabase{t: t, fresh: name != "existing", ready: name != "incomplete", root: dir, sql: setup.sql}
				if name == "schema-error" {
					db.schema = fault
				}
				if name == "begin" {
					db.start = fault
				}
				if name == "query" {
					db.query = fault
				}
				if name == "migration" {
					db.exec = fault
				}
				opened = append(opened, db)
				return db, nil
			}
			start := func(_ context.Context, v localSetup, db localCluster) error {
				if db.trading == db.ops || db.control == db.trading || db.ops == db.control || v.root != dir {
					t.Fatal("pools not isolated")
				}
				served = true
				if name == "launch" {
					return fault
				}
				return nil
			}
			err := launch(ctx, setup, nil, open, start)
			if name == "start" && err != nil || name != "start" && err != errIsolation || served != (name == "start" || name == "launch") {
				t.Fatal("lost failure or leaked diagnostics")
			}
			for i, db := range opened {
				canWrite := i == 0 && (served || name == "migration" || name == "incomplete" || name == "schema-error")
				if db.closed != 1 || (db.writes == 1) != canWrite || (i > 0 && db.queries != 0) {
					t.Fatal("pool leak or write before verification")
				}
			}
		})
	}
	if e := runIsolated(ctx, localSetup{root: "bad' pool_max_conns='0"}, nil, nil); e != errIsolation {
		t.Fatal("accepted invalid DSN")
	}
	cfg, err := pgxpool.ParseConfig("host=/tmp user=lpmm_test database=postgres sslmode=disable")
	checkLocal(t, err)
	pool, err := localPool(ctx, cfg)
	checkLocal(t, err)
	pool.Close()
}
func TestLocalAssemblyNoPersistenceOnFailure(t *testing.T) {
	ctx := t.Context()
	db := &fakeDatabase{start: errIsolation}
	if err := assemble(ctx, localSetup{}, localCluster{}, nil, secret()); err == nil {
		t.Fatal("empty key")
	}
	root := t.TempDir()
	if err := startSites(ctx, localSetup{root: root}, localCluster{trading: db}); !errors.Is(err, errIsolation) {
		t.Fatal("ignored transaction error")
	}
	if err := startSites(ctx, localSetup{root: root}, localCluster{trading: db}); !errors.Is(err, os.ErrExist) {
		t.Fatal("overwrote enrollment file")
	}
	db.start = nil
	s := localStore{postgres.New(db)}
	received := false
	checkLocal(t, s.change(ctx, func(c context.Context, f localFacts) error {
		_, received = f.(*postgres.Facts)
		if c != ctx {
			t.Fatal("lost transaction context")
		}
		return nil
	}))
	if !received {
		t.Fatal("transaction not started")
	}
}
