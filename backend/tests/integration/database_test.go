//go:build integration

package integration

import (
	"context"
	"crypto/rand"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

// Every book in this package is fixed. A release has no such origin.
func init() { market.SyntheticOrigin = "fixture" }

// Never fall back to the user's PostgreSQL configuration. Only an explicit
// disposable test endpoint is allowed. This package must not use t.Parallel.
var socketDSN = regexp.MustCompile(`^host='(/[^'\n\r\\]+)' port=[1-9][0-9]{0,4} user=lpmm_test dbname=postgres sslmode=disable connect_timeout=5$`)

func isolatedConfig(t *testing.T, dsn string) (*pgx.ConnConfig, error) {
	t.Helper()
	denied := errors.New("explicit isolated LPMM_TEST_DSN required")
	host := "127.0.0.1"
	if parts := socketDSN.FindStringSubmatch(dsn); parts != nil {
		host = parts[1]
		st, err := os.Lstat(host)
		if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 || filepath.Clean(host) != host {
			return nil, denied
		}
	} else {
		u, err := url.Parse(dsn)
		if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.User.Username() != "lpmm_test" || u.Hostname() != host || u.Port() == "" || u.Host != host+":"+u.Port() || u.Path != "/postgres" || u.RawQuery != "sslmode=disable" || u.Fragment != "" {
			return nil, denied
		}
	}
	for _, env := range os.Environ() {
		name, _, _ := strings.Cut(env, "=")
		if strings.HasPrefix(name, "PG") {
			t.Setenv(name, "")
		}
	}
	t.Setenv("HOME", t.TempDir())
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil || cfg.Host != host || len(cfg.Fallbacks) > 0 || cfg.Database != "postgres" || cfg.User != "lpmm_test" || cfg.TLSConfig != nil || cfg.Port == 0 {
		return nil, denied
	}
	cfg.ConnectTimeout = 5 * time.Second
	cfg.RuntimeParams = map[string]string{"statement_timeout": "10000", "lock_timeout": "8000", "search_path": "pg_catalog"}
	return cfg, nil
}

func TestEndpointIsolation(t *testing.T) {
	t.Setenv("PGHOST", "untrusted.invalid")
	t.Setenv("PGHOSTADDR", "192.0.2.2")
	t.Setenv("PGSERVICE", "unused")
	t.Setenv("PGOPTIONS", "-c search_path=public")
	for _, bad := range []string{"", "host=pg.example.org", "postgres://lpmm_test@192.0.2.1:5444/postgres?sslmode=disable", "postgres://lpmm_test@127.0.0.1:5444/postgres?sslmode=disable&hostaddr=192.0.2.1", "postgres://lpmm_test@127.0.0.1:5444,192.0.2.1:5432/postgres?sslmode=disable", "postgres://admin@127.0.0.1:5444/postgres?sslmode=disable"} {
		if _, err := isolatedConfig(t, bad); err == nil {
			t.Fatal("unprotected test connection")
		}
	}
	cfg, err := isolatedConfig(t, "postgres://lpmm_test@127.0.0.1:5444/postgres?sslmode=disable")
	if err != nil || cfg.Host != "127.0.0.1" || cfg.Port != 5444 || len(cfg.Fallbacks) > 0 || cfg.RuntimeParams["search_path"] != "pg_catalog" {
		t.Fatalf("polluted endpoint: %v", err)
	}
}

func connect(t *testing.T, cfg *pgx.ConnConfig) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(t.Context(), cfg.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	var verified bool
	err = conn.QueryRow(t.Context(), `SELECT current_user = 'lpmm_test' AND current_database()='postgres'
   AND current_setting('server_version_num')::int = 190000`).Scan(&verified)
	if err != nil || !verified {
		t.Fatalf("expected isolated PostgreSQL 19.0: %v", err)
	}
	return conn
}

type database struct {
	cfg      *pgx.ConnConfig
	a, b     *pgx.Conn
	up, down string
}

func openDatabase(t *testing.T) *database {
	t.Helper()
	return fresh(t, os.Getenv("LPMM_TEST_DSN"))
}

func fresh(t *testing.T, dsn string) *database {
	t.Helper()
	cfg, err := isolatedConfig(t, dsn)
	if err != nil {
		t.Fatal(err)
	}
	admin := connect(t, cfg)
	schema := "lpmm_test_" + strings.ToLower(rand.Text())
	quoted := pgx.Identifier{schema}.Sanitize()
	execute(t, admin, "CREATE SCHEMA "+quoted)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		// Reconnect for cleanup because a persistence test may have restarted PG.
		conn, err := pgx.ConnectConfig(ctx, cfg.Copy())
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.Close(ctx) }()
		if _, err = conn.Exec(ctx, "DROP SCHEMA "+quoted+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	active := cfg.Copy()
	active.RuntimeParams["search_path"] = schema
	text, err := os.ReadFile("../../db/migrations/00001_facts.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, down, ok := strings.Cut(string(text), "-- +goose Down")
	if !ok || !strings.Contains(up, "-- +goose Up") {
		t.Fatal("invalid migration")
	}
	d := &database{cfg: active, a: connect(t, active), b: connect(t, active), up: up, down: down}
	if err = d.migrate(t.Context(), up); err != nil {
		t.Fatal(err)
	}
	return d
}
func (d *database) migrate(ctx context.Context, migration string) error {
	return pgx.BeginFunc(ctx, d.a, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, migration)
		return err
	})
}

func execute(t *testing.T, c *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := c.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}
func expect(t *testing.T, c *pgx.Conn, condition string, args ...any) {
	t.Helper()
	var yes bool
	if err := c.QueryRow(t.Context(), "SELECT "+condition, args...).Scan(&yes); err != nil || !yes {
		t.Fatalf("assertion failed: %s (%v)", condition, err)
	}
}
func code(t *testing.T, err error, want string) {
	t.Helper()
	var dbErr *pgconn.PgError
	if !errors.As(err, &dbErr) || dbErr.Code != want {
		t.Fatalf("want %s, got %v", want, err)
	}
}
func (d *database) seed(t *testing.T) {
	t.Helper()
	execute(t, d.a, `INSERT INTO capacity_usage (entity_id,institution_id,currency,ceiling)
 VALUES ('issuer','client','USD',20), ('issuer','other','USD',20), ('neighbor','client','USD',20);
 INSERT INTO ledger_accounts (entity_id,account_key,category,owner_key,subaccount,currency)
 SELECT 'issuer', account, category, account, 'main', currency
 FROM (VALUES ('trading','TRADING'),('client','CLIENT')) AS a(account,category)
 CROSS JOIN (VALUES ('USD'),('BTC')) AS c(currency);`)
}

func TestEmptyRollbackAndDataProtection(t *testing.T) {
	d := openDatabase(t)
	if err := d.migrate(t.Context(), d.down); err != nil {
		t.Fatal(err)
	}
	expect(t, d.b, "to_regclass('journals') IS NULL")
	if err := d.migrate(t.Context(), d.up); err != nil {
		t.Fatal(err)
	}
	d.seed(t)
	code(t, d.migrate(t.Context(), d.down), "LP007")
	expect(t, d.b, "(SELECT count(*) FROM ledger_accounts)=4")
	for _, n := range []string{"-1", "NaN", "Infinity", "-Infinity", "0.0000000000000000001", strings.Repeat("1", 39)} {
		_, err := d.a.Exec(t.Context(), "UPDATE capacity_usage SET ceiling=$1::text::numeric WHERE entity_id='issuer'", n)
		code(t, err, "23514")
	}
	expect(t, d.b, "(SELECT max(ceiling) FROM capacity_usage)=20")
	// What was refused above belongs in no log, see tests/test_pg_logs.py.
	expect(t, d.b, "current_setting('log_error_verbosity')='terse'")
}
