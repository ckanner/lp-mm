//go:build integration

package integration

import (
	"os"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/jackc/pgx/v5"
)

// Run the distributed script in an explicitly read-only snapshot. A temporary
// copy models an old deployment without modifying the actual position.
func auditLotAge(t *testing.T, d *database, old risk.Lot, revision int64) {
	t.Helper()
	ctx := t.Context()
	sql, err := os.ReadFile("../../../scripts/audit_lot_order.sql")
	requireOK(t, err)
	check := func(want string, rev int64) {
		t.Helper()
		tx, e := d.b.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		requireOK(t, e)
		defer func() { requireOK(t, tx.Rollback(ctx)) }()
		rows, e := tx.Query(ctx, string(sql), pgx.QueryExecModeExec)
		requireOK(t, e)
		defer rows.Close()
		if want != "" {
			if !rows.Next() {
				t.Fatal("audit missed a legacy exposure", rows.Err())
			}
			var entity, pair, issue string
			var v int64
			requireOK(t, rows.Scan(&entity, &pair, &v, &issue))
			if entity != btcRisk.Entity || pair != btcRisk.Instrument || v != rev || issue != want {
				t.Fatal(entity, pair, v, issue)
			}
		}
		if rows.Next() {
			t.Fatal("unexpected historical lot alert")
		}
		requireOK(t, rows.Err())
	}
	check("", 0)
	execute(t, d.b, "CREATE TEMP TABLE positions AS TABLE positions")
	// The old implementation depleted the newer customer lot first.
	// Its remaining 0.10 would look chronologically sorted on its own.
	execute(t, d.b, `UPDATE pg_temp.positions SET lots=jsonb_build_array(jsonb_build_object(
        'ID',$3::bigint,'Opened',$4::bigint,'Due',$5::bigint,'Quantity',trim_scale(abs(net))::text))
        WHERE entity_id=$1 AND instrument=$2`, btcRisk.Entity, btcRisk.Instrument, old.EventID, old.OpenedAt.UnixMicro(), old.DueAt.UnixMicro())
	check("LOT_ORDER_MISMATCH", revision)
	// Flip from long to short. The first late lot is removed on the third
	// short-side event. Alternate reductions and additions so that the
	// last two openings survive at exactly 1,024 revisions after the flip.
	execute(t, d.b, "TRUNCATE pg_temp.positions")
	execute(t, d.b, `CREATE TEMP TABLE risk_events AS SELECT $1::text AS entity_id,n::bigint AS id,
        (1000000+CASE WHEN n=3 THEN 1 WHEN n=1 THEN 0 ELSE n END)::bigint AS confirmed_us
        FROM generate_series(1,1025) n`, btcRisk.Entity)
	execute(t, d.b, `CREATE TEMP TABLE risk_legs AS
        SELECT entity_id,$1::text AS instrument,id AS revision,id AS event_id,
        CASE WHEN id=1 THEN 1 WHEN id=2 THEN -2 WHEN id%2=1 THEN -1 ELSE 1 END::numeric AS quantity,
        CASE WHEN id=1 THEN 1 WHEN id%2=0 THEN -1 ELSE -2 END::numeric AS net,
        1 AS window_revision,100 AS long_us,300 AS short_us FROM pg_temp.risk_events`, btcRisk.Instrument)
	execute(t, d.b, `INSERT INTO pg_temp.positions(entity_id,instrument,revision,net,lots)
        VALUES ($1,$2,1025,-2,'[{"ID":1023,"Opened":1001023,"Due":1001323,"Quantity":"1"},
        {"ID":1025,"Opened":1001025,"Due":1001325,"Quantity":"1"}]')`, btcRisk.Entity, btcRisk.Instrument)
	check("", 0)
	execute(t, d.b, `UPDATE pg_temp.positions SET lots=lots - 0`)
	check("LOT_ORDER_MISMATCH", 1025)
	// The next reduction leaves the correct last lot, but the bounded
	// diagnostic must still defer this longer history to a full replay.
	execute(t, d.b, `INSERT INTO pg_temp.risk_events VALUES ($1,1026,1001026)`, btcRisk.Entity)
	execute(t, d.b, `INSERT INTO pg_temp.risk_legs VALUES ($1,$2,1026,1026,1,-1,1,100,300)`, btcRisk.Entity, btcRisk.Instrument)
	execute(t, d.b, "UPDATE pg_temp.positions SET revision=1026,net=-1")
	check("LOT_REPLAY_REQUIRED", 1026)
	// A closed direction can no longer affect today's remaining exposure.
	execute(t, d.b, `INSERT INTO pg_temp.risk_events VALUES ($1,1027,1001027)`, btcRisk.Entity)
	execute(t, d.b, `INSERT INTO pg_temp.risk_legs VALUES ($1,$2,1027,1027,1,0,1,100,300)`, btcRisk.Entity, btcRisk.Instrument)
	execute(t, d.b, "UPDATE pg_temp.positions SET revision=1027,net=0,lots='[]'")
	check("", 0)
	execute(t, d.b, "DROP TABLE pg_temp.risk_events,pg_temp.risk_legs,pg_temp.positions")
	check("", 0)
}
