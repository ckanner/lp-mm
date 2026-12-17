//go:build integration && pgrestart

package bootstrap

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The existing worker role already holds INSERT and UPDATE on the old
// positions table. Exercise the real runtime upgrade, including its grants,
// on a private 00035 cluster rather than resetting a developer installation.
func testPositionUpgrade(t *testing.T) {
	ctx := t.Context()
	rt := Runtime{Root: trialCluster(t), Action: "migrate"}
	cfg, err := rt.connection()
	checkLocal(t, err)
	owner, err := pgxpool.NewWithConfig(ctx, cfg)
	checkLocal(t, err)
	defer owner.Close()
	scripts, err := embeddedMigrations()
	checkLocal(t, err)
	if len(scripts) < 36 || scripts[35].Name != "00036_position_lots.sql" {
		t.Fatal("position migration missing")
	}
	tx, err := owner.Begin(ctx)
	checkLocal(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, runtimeInstall)
	checkLocal(t, err)
	for i, m := range scripts[:35] {
		_, err = tx.Exec(ctx, m.Up)
		checkLocal(t, err)
		_, err = tx.Exec(ctx, "INSERT INTO lpmm_runtime_versions VALUES ($1,$2,$3)", i+1, m.Name, m.Digest)
		checkLocal(t, err)
	}
	_, err = tx.Exec(ctx, `
		GRANT SELECT,INSERT,UPDATE ON ALL TABLES IN SCHEMA public TO lpmm_app;
		CREATE FUNCTION lpmm_check_schema() RETURNS boolean LANGUAGE sql AS 'SELECT true';
		INSERT INTO risk_books VALUES ('issuer');
		INSERT INTO positions(entity_id,instrument) VALUES ('issuer','BTC/USDT')`)
	checkLocal(t, err)
	if !errors.Is(checkRuntimeSchema(ctx, tx, false, scripts), errRuntime) {
		t.Fatal("worker accepted a legacy schema before maintenance")
	}
	checkLocal(t, tx.Commit(ctx))
	for range 2 { // The second startup must recheck, without reinstalling.
		_, err = rt.prepare(ctx, owner, runtimeDeps{})
		checkLocal(t, err)
	}
	rt.Action = "worker"
	cfg, err = rt.connection()
	checkLocal(t, err)
	worker, err := pgxpool.NewWithConfig(ctx, cfg)
	checkLocal(t, err)
	defer worker.Close()
	var ok bool
	checkLocal(t, worker.QueryRow(ctx, `SELECT lpmm_check_schema()
		AND (SELECT count(*)=1 FROM positions WHERE instrument='BTC/USDT' AND lots='[]')
		AND NOT EXISTS (SELECT FROM position_lots)
		AND NOT has_any_column_privilege('position_lots','INSERT,UPDATE')
		AND NOT has_table_privilege('position_lots','DELETE,TRUNCATE')`).Scan(&ok))
	if !ok {
		t.Fatal("position state or worker privileges changed on upgrade")
	}
	_, err = worker.Exec(ctx, "INSERT INTO positions(entity_id,instrument) VALUES ('issuer','ETH/USDT') ON CONFLICT DO NOTHING")
	checkLocal(t, err)
	checkLocal(t, worker.QueryRow(ctx, "UPDATE positions SET wake_us=1 WHERE instrument='ETH/USDT' RETURNING wake_us=1").Scan(&ok))
	if !ok {
		t.Fatal("worker cannot wake a position through the compatibility view")
	}
	_, err = worker.Exec(ctx, "UPDATE position_lots SET quantity=1")
	var denied *pgconn.PgError
	if !errors.As(err, &denied) || denied.Code != "42501" {
		t.Fatalf("expected permission denial for direct lot writes, got %v", err)
	}
	for _, change := range []string{
		"GRANT UPDATE(quantity) ON position_lots TO lpmm_app",
		"GRANT EXECUTE ON FUNCTION replay_position_lots() TO lpmm_app",
		"ALTER TABLE position_heads DISABLE TRIGGER position_lots_guard",
		"ALTER FUNCTION project_position_lots() RESET search_path",
		"ALTER TABLE position_heads DROP CONSTRAINT position_lots_balance",
		"DROP INDEX position_lots_fifo",
	} {
		tx, err := owner.Begin(ctx)
		checkLocal(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		_, err = tx.Exec(ctx, change)
		checkLocal(t, err)
		checkLocal(t, tx.QueryRow(ctx, "SELECT lpmm_check_schema() IS TRUE").Scan(&ok))
		checkLocal(t, tx.Rollback(ctx))
		if ok {
			t.Fatalf("worker accepted unsafe schema: %s", change)
		}
	}
}
