package bootstrap

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func checkLocal(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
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
