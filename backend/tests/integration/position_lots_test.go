//go:build integration

package integration

import (
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/db"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	queries "github.com/ckanner/lp-mm/backend/internal/gen/db"
)

func beforePositionLots(t *testing.T) *database {
	t.Helper()
	d := openDatabase(t)
	migrations, err := db.Migrations()
	requireOK(t, err)
	for _, m := range migrations[1:35] {
		requireOK(t, d.migrate(t.Context(), m.Up))
	}
	return d
}

// Start with real old-format writes including a late report and a tie. Lots
// are consumed by (confirmation, revision), but displayed by revision.
func TestPositionLotsMigration(t *testing.T) {
	ctx := t.Context()
	d := beforePositionLots(t)
	post := func(id int64, quantity string, sec int) operation {
		x := riskFill(t, btcRisk, id, quantity, "100", sec)
		if id == 1 {
			x.Window = risk.Window{}
		}
		return riskPost(x)
	}
	first := apply(ctx, d.a, post(1, "0.5", 7)).check(t, nil, false)
	apply(ctx, d.a, post(2, "0.3", 2)).check(t, nil, false)
	third := apply(ctx, d.a, post(3, "0.2", 2)).check(t, nil, false)
	apply(ctx, d.a, post(4, "-0.4", 11)).check(t, nil, false)
	execute(t, d.a, `
        INSERT INTO execution_locks VALUES ('issuer');
        INSERT INTO execution_controls VALUES ('issuer',1,'hold','operator','reason','',true,0,ARRAY['node'],1);
        INSERT INTO execution_acks VALUES ('issuer',1,'node',2);
        UPDATE risk_books SET ops_policy='{"Blocked":false,"Revision":1,"ChangedUS":1,"FromUS":1,"UntilUS":253402300799999999}';
        INSERT INTO positions(entity_id,instrument) VALUES ('issuer','ETH/USDT');`)
	resume := func() string {
		t.Helper()
		var hash string
		requireOK(t, d.b.QueryRow(ctx, `SELECT ops_resume_hash(facts,3) FROM ops_resume_state
            WHERE entity_id='issuer' AND facts->'positions'=(SELECT jsonb_agg(to_jsonb(p) ORDER BY instrument) FROM positions p)`).Scan(&hash))
		return hash
	}
	before := resume()
	up, down := extendSchema(t, d, "00036_position_lots")
	if resume() != before {
		t.Fatal("resume hash changed across projection upgrade")
	}
	p := riskCheck(t, d.b, btcRisk, "0.6", "100", "0")
	if len(p.Lots) != 2 || p.Lots[0].EventID != first || p.Lots[0].Quantity != units(t, "0.5") ||
		p.Lots[1].EventID != third || p.Lots[1].Quantity != units(t, "0.1") {
		t.Fatal("wrong migration order or partial remainder", p)
	}
	expect(t, d.b, `(SELECT array_agg(revision ORDER BY revision)=ARRAY[1,3]::bigint[] FROM position_lots)
        AND (SELECT lot_count=2 AND lot_total=0.6 FROM position_heads WHERE instrument='BTC/USDT')
        AND (SELECT lot_count=0 AND lot_total=0 FROM position_heads WHERE instrument='ETH/USDT')`)

	// Untouched rows must never be rewritten, including by a late append.
	execute(t, d.a, `CREATE TRIGGER untouched BEFORE UPDATE OR DELETE ON position_lots
        FOR EACH ROW WHEN (OLD.revision=1) EXECUTE FUNCTION reject_fact_mutation()`)
	_, after := d.contend(t, post(5, "0.25", 1), post(6, "-0.3", 12), false)
	after.check(t, nil, false)
	p = riskCheck(t, d.b, btcRisk, "0.55", "100", "0")
	if len(p.Lots) != 2 || p.Lots[0].EventID != first || p.Lots[1].EventID != third || p.Lots[1].Quantity != units(t, "0.05") {
		t.Fatal("late lot was not consumed first", p)
	}
	execute(t, d.a, "DROP TRIGGER untouched ON position_lots")
	flip := post(7, "-0.8", 13)
	id, replay := d.contend(t, flip, flip, false)
	if replay.check(t, nil, true) != id {
		t.Fatal("duplicate flip")
	}
	p = riskCheck(t, d.b, btcRisk, "-0.25", "100", "0")
	if len(p.Lots) != 1 || p.Lots[0].EventID != id || !p.Lots[0].DueAt.Equal(riskAt.Add(58*time.Second)) {
		t.Fatal("flip did not retain the new short window", p)
	}
	current := resume()
	requireOK(t, d.migrate(ctx, down))
	if current == before || current != resume() {
		t.Fatal("resume hash did not follow the live open lots")
	}
	expect(t, d.b, `to_regclass('position_lots') IS NULL AND to_regclass('position_heads') IS NULL
        AND (SELECT attname='lots' FROM pg_attribute WHERE attrelid='positions'::regclass AND attnum=8)`)
	riskCheck(t, d.b, btcRisk, "-0.25", "100", "0")
	requireOK(t, d.migrate(ctx, up))
	if current != resume() {
		t.Fatal("reinstall changed historical facts")
	}
	_, waiter := d.contend(t, post(8, "0.8", 14), post(9, "0.25", 15), true)
	waiter.check(t, nil, false)
	riskCheck(t, d.b, btcRisk, "0", "0", "0")
	expect(t, d.b, `NOT EXISTS(SELECT FROM position_lots)
        AND (SELECT revision=8 AND lot_count=0 AND lot_total=0 FROM position_heads WHERE instrument='BTC/USDT')
        AND (SELECT count(*)=8 FROM risk_events) AND (SELECT count(*)=8 FROM risk_legs)`)
}

func TestPositionLotsRefuseDrift(t *testing.T) {
	ctx := t.Context()
	d := beforePositionLots(t)
	for i, q := range []string{"1", "2", "-0.5"} {
		apply(ctx, d.a, riskPost(riskFill(t, btcRisk, int64(i+1), q, "100", i))).check(t, nil, false)
	}
	up, down := extendSchema(t, d, "00036_position_lots")
	for _, change := range []string{
		"UPDATE position_lots SET due_us=due_us+1",
		"UPDATE position_lots SET quantity=quantity+0.01",
		// Both per-leg ceilings and the total still match, but the older lot
		// incorrectly survived the close at the newer lot's expense.
		"UPDATE position_lots SET quantity=CASE WHEN revision=1 THEN 1 ELSE 1.5 END",
	} {
		code(t, d.migrate(ctx, change+";\n"+down), "LP005")
	}
	requireOK(t, d.migrate(ctx, down))
	for _, change := range []string{
		"UPDATE positions SET revision=revision+1",
		"UPDATE positions SET net=net+1",
		"UPDATE positions SET realized=1",
		"UPDATE positions SET lots=jsonb_build_array(lots->1,lots->0)",
		"UPDATE positions SET lots=jsonb_set(lots,'{0,ID}',lots->1->'ID')",
		"UPDATE positions SET lots=jsonb_set(lots,'{0,Opened}','1')",
		"UPDATE positions SET lots=jsonb_set(lots,'{0,Due}','1')",
		// Keep the count, net and event IDs identical while changing FIFO attribution.
		`UPDATE positions SET lots=jsonb_set(jsonb_set(lots,'{0,Quantity}','"1"'),'{1,Quantity}','"1.5"')`,
		`ALTER TABLE risk_legs DISABLE TRIGGER risk_leg_immutable;
           UPDATE risk_legs SET net=5 WHERE revision=1`,
	} {
		code(t, d.migrate(ctx, change+";\n"+up), "LP005")
		expect(t, d.b, `to_regclass('position_heads') IS NULL AND to_regclass('position_lots') IS NULL`)
	}
	requireOK(t, d.migrate(ctx, up))
	riskCheck(t, d.b, btcRisk, "2.5", "100", "0")
	for _, change := range []string{
		"UPDATE positions SET net=3",
		"UPDATE position_heads SET lot_count=lot_count+1",
		"UPDATE position_heads SET lot_total=3",
		"UPDATE position_heads SET revision=revision+2",
		"INSERT INTO position_heads(entity_id,instrument,revision) VALUES('issuer','ETH/USDT',1)",
	} {
		_, err := d.a.Exec(ctx, change)
		code(t, err, "LP005")
	}
	riskCheck(t, d.b, btcRisk, "2.5", "100", "0")
}

// A suppressed or altered write must abort the event, its leg and all
// preceding consumption. Sequence increments survive rollback and prove
// that each injected fault was actually reached by the application.
func TestPositionLotsAtomicWrites(t *testing.T) {
	ctx := t.Context()
	d := beforePositionLots(t)
	extendSchema(t, d, "00036_position_lots")
	apply(ctx, d.a, riskPost(riskFill(t, btcRisk, 1, "0.5", "100", 0))).check(t, nil, false)
	for _, tc := range []struct{ name, table, op, body, qty string }{
		{"missing reverse open", "position_lots", "INSERT", "RETURN NULL", "-1"},
		{"wrong opening deadline", "position_lots", "INSERT", "NEW.due_us:=NEW.due_us+1; RETURN NEW", "1"},
		{"missing partial close", "position_lots", "UPDATE", "RETURN NULL", "-0.2"},
		{"extra partial close", "position_lots", "UPDATE", "NEW.quantity:=NEW.quantity-0.1; RETURN NEW", "-0.2"},
		{"missing full close", "position_lots", "DELETE", "RETURN NULL", "-0.5"},
		{"missing head", "position_heads", "UPDATE", "RETURN NULL", "1"},
		{"wrong leg", "risk_legs", "INSERT", "NEW.quantity:=NEW.quantity+1; RETURN NEW", "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			execute(t, d.a, `CREATE SEQUENCE hit;
                CREATE FUNCTION fail_lot() RETURNS trigger LANGUAGE plpgsql AS $$
                BEGIN PERFORM nextval('hit'); `+tc.body+`; END $$;
                CREATE TRIGGER zz_fault BEFORE `+tc.op+" ON "+tc.table+` FOR EACH ROW EXECUTE FUNCTION fail_lot();`)
			got := apply(ctx, d.a, riskPost(riskFill(t, btcRisk, 2, tc.qty, "100", 1)))
			if got.err == nil || got.result.ID != 0 {
				t.Fatalf("fault acknowledged as a fill: %+v", got)
			}
			expect(t, d.b, `(SELECT is_called FROM hit) AND (SELECT count(*)=1 FROM risk_events)
                AND (SELECT count(*)=1 FROM risk_legs) AND (SELECT count(*)=1 FROM position_lots)
                AND (SELECT revision=1 AND lot_count=1 AND lot_total=0.5 FROM position_heads)`)
			riskCheck(t, d.b, btcRisk, "0.5", "100", "0")
			execute(t, d.a, "DROP TRIGGER zz_fault ON "+tc.table+"; DROP FUNCTION fail_lot(); DROP SEQUENCE hit")
		})
	}
	apply(ctx, d.a, riskPost(riskFill(t, btcRisk, 2, "-1", "100", 1))).check(t, nil, false)
	riskCheck(t, d.b, btcRisk, "-0.5", "100", "0")
}

// Cross page boundaries in one FIFO range. The first booked lot opens
// latest, the penultimate lot opens earliest and the rest share an instant.
func TestPositionLotsBulkClose(t *testing.T) {
	ctx := t.Context()
	d := beforePositionLots(t)
	extendSchema(t, d, "00036_position_lots")
	execute(t, d.a, `
        INSERT INTO risk_books(entity_id) VALUES ('issuer');
        INSERT INTO positions(entity_id,instrument) VALUES ('issuer','BTC/USDT');
        DO $$
        DECLARE
            event bigint;
            qty numeric;
            running numeric := 0;
        BEGIN
            FOR i IN 1..1029 LOOP
                qty := CASE i WHEN 1 THEN 5 WHEN 1027 THEN 2 WHEN 1028 THEN 3 ELSE 1 END;
                running := running+qty;
                INSERT INTO risk_events(entity_id,kind,reference,confirmed_us,payload)
                 VALUES ('issuer','VENUE',i::text,CASE i WHEN 1 THEN 20 WHEN 1028 THEN 2 ELSE 10 END,'{}')
                 RETURNING id INTO event;
                INSERT INTO risk_legs VALUES ('issuer','BTC/USDT',i,event,qty,1,-qty,0,'',0,0,0,running,1,running,0);
                UPDATE position_heads SET revision=i,net=running,average=1,open_cost=running;
            END LOOP;
        END $$;
        CREATE TABLE lot_writes(op text, rows_changed bigint);
        CREATE FUNCTION count_lot_writes() RETURNS trigger LANGUAGE plpgsql AS $$
        BEGIN INSERT INTO lot_writes SELECT TG_OP,count(*) FROM touched; RETURN NULL; END $$;
        CREATE TRIGGER count_removed AFTER DELETE ON position_lots REFERENCING OLD TABLE AS touched
            FOR EACH STATEMENT EXECUTE FUNCTION count_lot_writes();
        CREATE TRIGGER count_updated AFTER UPDATE ON position_lots REFERENCING OLD TABLE AS touched
            FOR EACH STATEMENT EXECUTE FUNCTION count_lot_writes();`)

	// An exact boundary removes only the late lot and leaves the next lot untouched.
	apply(ctx, d.a, riskPost(riskFill(t, btcRisk, 1030, "-3", "1", 0))).check(t, nil, false)
	expect(t, d.b, `NOT EXISTS(SELECT FROM position_lots WHERE revision=1028)
        AND (SELECT count(*)=1 AND bool_and(op='DELETE' AND rows_changed=1) FROM lot_writes)
        AND (SELECT lot_count=1028 AND lot_total=1033 FROM position_heads)`)

	// Losing one whole row could be masked by consuming an extra unit of
	// the two-unit boundary lot, even though the ending net still balances.
	execute(t, d.a, `TRUNCATE lot_writes;
        CREATE SEQUENCE suppressed;
        CREATE FUNCTION skip_lot() RETURNS trigger LANGUAGE plpgsql AS $$
        BEGIN PERFORM nextval('suppressed'); RETURN NULL; END $$;
        CREATE TRIGGER skip_lot BEFORE DELETE ON position_lots
            FOR EACH ROW WHEN (OLD.revision=513) EXECUTE FUNCTION skip_lot()`)
	closePrefix := riskPost(riskFill(t, btcRisk, 1031, "-1025.25", "1", 1))
	if got := apply(ctx, d.a, closePrefix); got.err == nil || got.result.ID != 0 {
		t.Fatal("suppressed FIFO deletion was acknowledged")
	}
	expect(t, d.b, `(SELECT is_called FROM suppressed) AND NOT EXISTS(SELECT FROM lot_writes)
        AND (SELECT count(*)=1028 AND sum(quantity)=1033 FROM position_lots)
        AND (SELECT count(*)=1030 FROM risk_events) AND (SELECT count(*)=1030 FROM risk_legs)
        AND (SELECT revision=1030 AND lot_count=1028 AND lot_total=1033 FROM position_heads)`)
	execute(t, d.a, "DROP TRIGGER skip_lot ON position_lots")
	apply(ctx, d.a, closePrefix).check(t, nil, false)
	expect(t, d.b, `(SELECT count(*)=2 AND count(DISTINCT op)=2 AND bool_and((op,rows_changed) IN (('DELETE',1025),('UPDATE',1))) FROM lot_writes)
        AND (SELECT array_agg(revision ORDER BY revision)=ARRAY[1,1027,1029]::bigint[]
             AND array_agg(quantity ORDER BY revision)=ARRAY[5,1.75,1] FROM position_lots)
        AND (SELECT revision=1031 AND lot_count=3 AND lot_total=7.75 FROM position_heads)`)
	riskCheck(t, d.b, btcRisk, "7.75", "1", "0")
	execute(t, d.a, "TRUNCATE lot_writes")
	apply(ctx, d.a, riskPost(riskFill(t, btcRisk, 1032, "-2.75", "1", 2))).check(t, nil, false)
	expect(t, d.b, `(SELECT count(*)=1 AND bool_and(op='DELETE' AND rows_changed=2) FROM lot_writes)
        AND (SELECT revision=1 AND quantity=5 FROM position_lots)
        AND (SELECT revision=1032 AND lot_count=1 AND lot_total=5 FROM position_heads)`)
}

// Delayed lots remain visible to the decision path only if still pending
// after the latest opening. Keep the earliest deadline in each class.
func TestPositionLotsBoundedDecision(t *testing.T) {
	d := beforePositionLots(t)
	extendSchema(t, d, "00036_position_lots")
	ctx := t.Context()
	for i, step := range []struct{ at, wait int }{
		{1, 0}, {2, 1}, {4, 6}, {5, 30}, {7, 8}, {10, 0},
	} {
		x := riskFill(t, btcRisk, int64(i+1), "0.1", "100", step.at)
		x.Window.LongWait = time.Duration(step.wait) * time.Second
		apply(ctx, d.a, riskPost(x)).check(t, nil, false)
	}
	q := queries.New(d.a)
	row, err := q.LockDecisionPosition(ctx, queries.LockDecisionPositionParams{EntityID: btcRisk.Entity, Instrument: btcRisk.Instrument})
	requireOK(t, err)
	us := func(sec int) int64 { return riskAt.Add(time.Duration(sec) * time.Second).UnixMicro() }
	if row.LotCount != 6 || row.Total != "0.6" || row.FirstImmediate != us(1) || row.FirstDelayed != us(3) || row.LastOpened != us(10) {
		t.Fatal("lost decision boundary", row)
	}
	expect(t, d.b, `(SELECT $1::jsonb=jsonb_build_array(p.lots->4,p.lots->3) FROM positions p)`, row.Pending)
	p := riskCheck(t, d.b, btcRisk, "0.6", "100", "0")
	if len(p.Lots) != 6 {
		t.Fatal("audit projection omitted expired lots")
	}
	// An entire-side delete must stay inside both dimensions of the lock.
	others := []risk.Key{{Entity: "other", Instrument: btcRisk.Instrument}, {Entity: btcRisk.Entity, Instrument: "ETH/USDT"}}
	for i, k := range others {
		apply(ctx, d.a, riskPost(riskFill(t, k, int64(i+20), "0.3", "100", 2))).check(t, nil, false)
	}
	apply(ctx, d.a, riskPost(riskFill(t, btcRisk, 22, "-0.6", "100", 11))).check(t, nil, false)
	riskCheck(t, d.b, btcRisk, "0", "0", "0")
	for _, k := range others {
		riskCheck(t, d.b, k, "0.3", "100", "0")
	}
}

// Draining a tiny lot first can produce a 39-digit remainder even when
// both signed movements and the new net fit the 38-digit input bound.
func TestPositionLotsRejectOversizedRemainder(t *testing.T) {
	d := beforePositionLots(t)
	extendSchema(t, d, "00036_position_lots")
	ctx := t.Context()
	for i, step := range []struct {
		qty string
		at  int
	}{
		{"0.000000000000000001", 1}, {"0.999999999999999999", 3}, {"1000000000000000000000", 2},
	} {
		apply(ctx, d.a, riskPost(riskFill(t, btcRisk, int64(i+1), step.qty, "1", step.at))).check(t, nil, false)
	}
	got := apply(ctx, d.a, riskPost(riskFill(t, btcRisk, 4, "-1", "1", 4)))
	if got.err == nil {
		t.Fatal("accepted oversized remainder")
	}
	expect(t, d.b, `(SELECT count(*)=3 FROM risk_events) AND (SELECT count(*)=3 FROM risk_legs)
        AND (SELECT count(*)=3 FROM position_lots)`)
	riskCheck(t, d.b, btcRisk, "1000000000000000000001", "1", "0")
}
