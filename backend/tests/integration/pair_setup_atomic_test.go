//go:build integration

package integration

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/jackc/pgx/v5"
)

// PostgreSQL sequences survive rollback. Only trip after the first policy
// exists in this transaction or after the full archive has been inserted.
func TestPairSetupRollback(t *testing.T) {
	d := setupInputs(t, "USD", false)
	requireOK(t, d.importPolicy(t, d.approval))
	run := d.session(t, d.a, setupProfile("installer", d.permissions...))
	c := reviewedChange(d.review(t, run), d.seed.ID)
	before := lifecycleMoney(t, d.database)
	execute(t, d.a, `CREATE SEQUENCE reached_setup;
 CREATE FUNCTION abort_setup() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
  IF (SELECT count(*) FROM instrument_versions WHERE pair='BTC/USD')<>1
   OR (SELECT count(*) FROM fiat_versions WHERE currency='USD' AND NOT enabled)<>1
   OR NOT EXISTS(SELECT FROM trading_policies WHERE pair='BTC/USD' AND subject_id='client') THEN
   RAISE EXCEPTION 'unexpected order of setup writes';
  END IF;
  IF TG_TABLE_NAME='ops_receipts' AND (
   NOT EXISTS(SELECT FROM trading_policies WHERE pair='BTC/USD' AND subject_id='dealer')
   OR NOT EXISTS(SELECT FROM ops_policy_versions WHERE revision=2 AND NOT imported)
   OR NOT EXISTS(SELECT FROM ops_receipts WHERE receipt ? '_ruleHistory')) THEN
   RAISE EXCEPTION 'archive not ready';
  END IF;
  PERFORM nextval('reached_setup');
  RAISE EXCEPTION USING ERRCODE='P9801',MESSAGE='injected setup failure';
 END $$;
 CREATE TRIGGER fail_subject BEFORE INSERT ON trading_policies FOR EACH ROW
 WHEN (NEW.subject_id='dealer') EXECUTE FUNCTION abort_setup()`)
	for i := 1; i <= 2; i++ {
		out, err := run(ops.Request{Command: c})
		code(t, err, "P9801")
		if out != nil || lifecycleMoney(t, d.database) != before {
			t.Fatal("provisional result escaped rollback")
		}
		d.absent(t)
		expect(t, d.b, `(SELECT is_called AND last_value=$1 FROM reached_setup)
 AND (SELECT ops_policy->>'Revision'='1' FROM risk_books WHERE entity_id='issuer')
 AND (SELECT count(*)=$1 FROM access_events WHERE action='CONFIGURE' AND outcome='REJECTED')`, i)
		if d.review(t, run).Detail.Fingerprint != c.DetailFingerprint {
			t.Fatal("failed attempt changed review")
		}
		if i == 1 {
			execute(t, d.a, `DROP TRIGGER fail_subject ON trading_policies;
 CREATE TRIGGER fail_archive AFTER INSERT ON ops_receipts FOR EACH ROW EXECUTE FUNCTION abort_setup()`)
		}
	}
	execute(t, d.a, "DROP TRIGGER fail_archive ON ops_receipts")
	run.write(t, c)
	d.installed(t, "installer", c.OperationID)
}

// contend verifies through pg_blocking_pids that the first session holds
// a lock the second session actually needs before allowing commit.
func TestPairSetupDependencies(t *testing.T) {
	for _, name := range []string{"switch", "bank", "customer", "direction", "withdrawal"} {
		t.Run(name, func(t *testing.T) {
			d := setupInputs(t, "USD", name == "switch")
			requireOK(t, d.importPolicy(t, d.approval))
			c := reviewedChange(d.detail(t, d.resource), d.seed.ID)
			var change operation
			switch name {
			case "switch":
				change = d.switchFiat(true, 1)
			case "bank":
				change = d.write(t, registry.ExternalChange{Edit: regClose("disable-bank"), ID: "b"})
			case "customer":
				change = limitsFor("client", 1, credit("199999"))
			case "direction":
				v := grant("BTC")
				v.Long = "2"
				change = limitsFor("client", 1, v)
			case "withdrawal":
				a := d.approval
				a.Expected, a.Proof, a.PairSetups = 1, "withdrawn", nil
				change = func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
					return f.ApprovePolicyBoard(ctx, a)
				}
			}
			_, loser := d.contend(t, change, d.pending(t, c), false)
			opsWant(t, loser.err, "VERSION_CONFLICT")
			expect(t, d.b, `NOT EXISTS(SELECT FROM instrument_versions WHERE pair='BTC/USD')
 AND NOT EXISTS(SELECT FROM trading_policies WHERE pair='BTC/USD')
 AND NOT EXISTS(SELECT FROM ops_policy_versions WHERE NOT imported)`)
			if name == "switch" {
				expect(t, d.a, "(SELECT count(*)=2 AND bool_and(enabled=(revision=2)) FROM fiat_versions)")
				// The switch revision alone invalidates the old confirmation.
				// Check a fresh read too, so an authorized operator cannot
				// obtain a new confirmation while this currency is enabled.
				for _, q := range []ops.Query{{Resource: "rules", Section: "pairs"}, {Resource: "rules", ID: d.resource}} {
					p := d.query(t, q)
					if p.NextCursor != "" || slices.ContainsFunc(p.Items.([]board.Rule), func(r board.Rule) bool { return r.ResourceID == d.resource }) {
						t.Fatal("offered new setup after opening the currency", q)
					}
				}
			} else {
				d.absent(t)
			}
			if name == "customer" || name == "direction" {
				fresh := d.detail(t, d.resource)
				if fresh.Version != c.ExpectedVersion || fresh.Detail.Fingerprint == c.DetailFingerprint || !fresh.Editable {
					t.Fatal("budget change should require fresh confirmation at the same board version")
				}
			}
		})
	}
}

// Hook the boundary between the committed access admission and the start
// of the actual business transaction. Both grants are read by production code.
type setupAdmission struct {
	*pgx.Conn
	armed  int
	revoke func()
}

func (c *setupAdmission) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	if c.armed > 0 {
		c.armed--
		if c.armed == 0 {
			c.revoke()
		}
	}
	return c.Conn.BeginTx(ctx, opts)
}

func TestPairSetupRevocation(t *testing.T) {
	d := setupInputs(t, "USD", false)
	requireOK(t, d.importPolicy(t, d.approval))
	p := setupProfile("installer", d.permissions...)
	hook := &setupAdmission{Conn: d.a}
	run := d.session(t, hook, p)
	c := reviewedChange(d.review(t, run), d.seed.ID)
	hook.armed = 2
	hook.revoke = func() {
		expect(t, d.b, `(SELECT count(*)=1 FROM access_events WHERE principal='installer' AND outcome='ADMITTED' AND action='CONFIGURE')
 AND NOT EXISTS(SELECT FROM ops_commands)`)
		p.Grants = slices.DeleteFunc(p.Grants, func(g string) bool { return g == d.resource })
		requireOK(t, postgres.New(d.b).WithinFacts(t.Context(), func(f *postgres.Facts) error {
			r := id.Request{Surface: id.Operations, Organization: "issuer", Address: "127.0.0.2", RequestID: "revoke-setup"}
			_, err := f.PutIdentity(t.Context(), r, "admin", postgres.IdentityChange{Profile: p, Expected: 1, Enabled: true})
			return err
		}))
	}
	out, err := run(ops.Request{Command: c})
	if out != nil || !errors.Is(err, id.ErrLogin) || hook.armed != 0 {
		t.Fatal("revocation after admission failed to fence setup", err)
	}
	d.absent(t)
	expect(t, d.b, `(SELECT array_agg(outcome ORDER BY id)=ARRAY['ADMITTED','REJECTED'] FROM access_events WHERE principal='installer' AND action='CONFIGURE')`)
}

// Stop the winner at receipt insertion. The contender must wait on the
// winner itself, not on the test connection. Check that no provisional
// switch, product, subject policy or board revision has escaped.
func TestPairSetupConcurrent(t *testing.T) {
	for _, name := range []string{"independent", "retry"} {
		t.Run(name, func(t *testing.T) {
			d := setupInputs(t, "USD", false)
			requireOK(t, d.importPolicy(t, d.approval))
			first := d.login(t, setupProfile("installer", d.permissions...))
			clients := [2]financeConsole{first(d.a), first(d.b)}
			if name == "independent" {
				clients[1] = d.session(t, d.b, setupProfile("other", d.permissions...))
			}
			var req [2]ops.Request
			for i, run := range clients {
				c := reviewedChange(d.review(t, run), d.seed.ID)
				if name == "independent" && i == 1 {
					c.OperationID = "other-intent"
				}
				req[i] = ops.Request{Command: c}
			}
			if (req[0].Command == req[1].Command) != (name == "retry") {
				t.Fatal("wrong contender intent")
			}
			type response struct {
				data any
				err  error
			}
			var out [2]response
			func() {
				ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
				defer cancel()
				guard := connect(t, d.cfg)
				tx, err := guard.Begin(ctx)
				requireOK(t, err)
				var writers sync.WaitGroup
				defer writers.Wait()
				defer func() { requireOK(t, tx.Rollback(t.Context())) }()
				_, err = tx.Exec(ctx, "LOCK TABLE ops_receipts IN SHARE MODE")
				requireOK(t, err)
				blocker := int32(guard.PgConn().PID())
				for i, conn := range []*pgx.Conn{d.a, d.b} {
					pid := int32(conn.PgConn().PID())
					done := make(chan struct{})
					writers.Go(func() {
						defer close(done)
						out[i].data, out[i].err = clients[i](req[i])
					})
					for {
						select {
						case <-done:
							t.Fatalf("writer %d exited before the lock barrier: %v", i, out[i].err)
						default:
						}
						var waiting bool
						requireOK(t, tx.QueryRow(ctx, "SELECT $1::int=ANY(pg_blocking_pids($2::int))", blocker, pid).Scan(&waiting))
						if waiting {
							break
						}
					}
					if i == 0 || name == "independent" {
						var n int
						requireOK(t, tx.QueryRow(ctx, `SELECT count(DISTINCT relation) FROM pg_locks WHERE granted AND pid=$1
 AND mode='RowExclusiveLock' AND relation IN ('quote_guards'::regclass,'fiat_versions'::regclass,
 'instrument_versions'::regclass,'trading_policies'::regclass,'ops_policy_versions'::regclass)`, pid).Scan(&n))
						if (i == 0 && n != 5) || (i == 1 && n != 1) {
							t.Fatalf("writer %d did not reach the expected transaction stage: %d", i, n)
						}
					}
					blocker = pid
				}
				expect(t, guard, `NOT EXISTS(SELECT FROM ops_commands) AND NOT EXISTS(SELECT FROM ops_receipts)
 AND NOT EXISTS(SELECT FROM fiat_versions) AND NOT EXISTS(SELECT FROM instrument_versions WHERE pair='BTC/USD')
 AND NOT EXISTS(SELECT FROM trading_policies WHERE pair='BTC/USD')
 AND (SELECT count(*)=1 AND bool_and(imported) FROM ops_policy_versions)`)
			}()
			requireOK(t, out[0].err)
			winner := out[0].data.(ops.Receipt)
			if name == "independent" {
				opsWant(t, out[1].err, "VERSION_CONFLICT")
				if out[1].data != nil {
					t.Fatal("loser obtained a receipt")
				}
				expect(t, d.a, `(SELECT array_agg(outcome ORDER BY id)=ARRAY['ADMITTED','REJECTED'] FROM access_events
 WHERE action='CONFIGURE' AND principal='other')`)
			} else {
				requireOK(t, out[1].err)
				sameReceipt(t, winner, out[1].data.(ops.Receipt))
			}
			d.installed(t, "installer", req[0].Command.CommandID())
			expect(t, d.b, `(SELECT count(*)=2 FROM ops_policy_versions) AND (SELECT count(*)=1 FROM ops_commands)
 AND (SELECT count(*)=1 FROM ops_receipts)`)
		})
	}
}

// The client's credit expires in the middle of a successful-looking
// transaction. Measure both sides of its actual deadline on PostgreSQL.
func TestPairSetupExpiry(t *testing.T) {
	d := setupInputs(t, "USD", false)
	execute(t, d.a, `CREATE SEQUENCE reached_deadline;
 CREATE FUNCTION delay_last_subject() RETURNS trigger LANGUAGE plpgsql AS $$
 DECLARE cutoff timestamptz := (SELECT timestamptz 'epoch'+((policy->>'UntilUS')||' microseconds')::interval FROM budget_heads
  WHERE entity_id=NEW.entity_id AND institution_id=NEW.institution_id AND asset='');
 BEGIN
  IF cutoff<=clock_timestamp() OR cutoff>clock_timestamp()+interval '6 seconds' THEN RAISE EXCEPTION 'outside test window'; END IF;
  PERFORM pg_sleep_until(cutoff+interval '1 millisecond');
  IF cutoff<=clock_timestamp() THEN PERFORM nextval('reached_deadline'); END IF;
  RETURN NEW;
 END $$;
 CREATE TRIGGER wait_for_expiry AFTER INSERT ON trading_policies FOR EACH ROW
 WHEN (NEW.subject_id='dealer') EXECUTE FUNCTION delay_last_subject()`)
	until := orderClock(t, d.database).Add(5 * time.Second).UnixMicro()
	d.endCredit(t, until)
	requireOK(t, d.importPolicy(t, d.approval))
	c := reviewedChange(d.detail(t, d.resource), d.seed.ID)
	_, err := d.call(t, c)
	opsWant(t, err, "VERSION_CONFLICT")
	expect(t, d.b, "(SELECT is_called AND last_value=1 FROM reached_deadline)")
	d.absent(t)
	if slices.ContainsFunc(d.query(t, ops.Query{Resource: "rules", ID: d.resource}).Items.([]board.Rule), func(v board.Rule) bool { return v.Editable }) {
		t.Fatal("a client without current credit can still be set up")
	}
}
