//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/jackc/pgx/v5"
)

type operation func(context.Context, *postgres.Facts) (postgres.Result, error)
type outcome struct {
	result postgres.Result
	err    error
}

func apply(ctx context.Context, conn *pgx.Conn, op operation) outcome {
	var result postgres.Result
	err := postgres.New(conn).WithinFacts(ctx, func(f *postgres.Facts) error {
		var err error
		result, err = op(ctx, f)
		return err
	})
	if err != nil {
		return outcome{err: err}
	}
	return outcome{result: result}
}
func reserve(ref, amount string) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.Reserve(ctx, postgres.Hold{Entity: "issuer", Institution: "client", Reference: ref, Currency: "USD", Amount: amount, Actor: "operator"})
	}
}
func journal(ref, amount string) postgres.Journal {
	return postgres.Journal{Entity: "issuer", Kind: "FILL", Reference: ref, Purpose: "trade", Actor: "operator",
		Lines: []postgres.Entry{
			{Account: "trading", Currency: "BTC", Side: "D", Amount: "0.10"},
			{Account: "client", Currency: "BTC", Side: "C", Amount: "0.10"},
			{Account: "client", Currency: "USD", Side: "D", Amount: amount},
			{Account: "trading", Currency: "USD", Side: "C", Amount: amount},
		}}
}
func post(j postgres.Journal) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) { return f.Post(ctx, j) }
}
func reverse(entity, ref string, id int64) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.Reverse(ctx, postgres.Reversal{Entity: entity, Reference: ref, OriginalID: id, Actor: "controller"})
	}
}
func (o outcome) check(t *testing.T, want error, replay bool) int64 {
	t.Helper()
	if !errors.Is(o.err, want) || o.result.Replay != replay || (o.result.ID > 0) != (want == nil) {
		t.Fatalf("got %+v %v, expected error=%v replay=%v", o.result, o.err, want, replay)
	}
	return o.result.ID
}

// Wait for the database itself to identify A as blocking B. Neither ordering
// nor a successful contention test may be inferred from goroutine scheduling.
func (d *database) contend(t *testing.T, first, second operation, rollback bool) (int64, outcome) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	waiterPID := d.b.PgConn().PID()
	done := make(chan outcome, 1)
	rollbackCause := errors.New("injected rollback")
	var acquired int64
	var launched bool
	var raced *outcome
	err := postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
		winner, err := first(ctx, f)
		if err != nil {
			return err
		}
		acquired = winner.ID
		launched = true
		go func() { done <- apply(ctx, d.b, second) }()
		for {
			select {
			case out := <-done:
				raced = &out
				return fmt.Errorf("waiter finished before lock check: %v", out.err)
			default:
			}
			var blocked bool
			if err := d.a.QueryRow(ctx, "SELECT pg_backend_pid()=ANY(pg_blocking_pids($1::int))", int32(waiterPID)).Scan(&blocked); err != nil {
				return err
			}
			if blocked {
				if rollback {
					return rollbackCause
				}
				return nil
			}
		}
	})
	var out outcome
	if launched && raced == nil {
		out = <-done
	}
	if rollback && !errors.Is(err, rollbackCause) || !rollback && err != nil {
		t.Fatalf("holder failed: %v", err)
	}
	return acquired, out
}

func TestLastCapacityUnderContention(t *testing.T) {
	for _, tc := range []struct {
		name     string
		second   operation
		rollback bool
		want     error
		replay   bool
	}{
		{"different orders", reserve("B", "15"), false, postgres.ErrCapacity, false},
		{"rollback unblocks waiter", reserve("B", "15"), true, nil, false},
		{"same id same amount", reserve("A", "15.00"), false, nil, true},
		{"same id different amount", reserve("A", "14.99"), false, postgres.ErrConflict, false},
		{"rejected id can be reused", reserve("A", "15"), true, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := openDatabase(t)
			d.seed(t)
			first, second := d.contend(t, reserve("A", "15"), tc.second, tc.rollback)
			id := second.check(t, tc.want, tc.replay)
			if tc.replay && first != id {
				t.Fatal("replay changed hold")
			}
			expect(t, d.a, `(SELECT used FROM capacity_usage WHERE entity_id='issuer' AND institution_id='client')=15
      AND (SELECT sum(used) FROM capacity_usage)=15 AND (SELECT count(*) FROM capacity_holds)=1
      AND (SELECT count(*) FROM audit_events)=1`)
			if tc.rollback {
				expect(t, d.a, "NOT EXISTS (SELECT FROM capacity_holds WHERE id=$1)", first)
			}
		})
	}
}

func TestJournalClaimAndReversal(t *testing.T) {
	d := openDatabase(t)
	d.seed(t)
	ctx := t.Context()
	original, other := d.contend(t, post(journal("m", "10.010")), post(journal("m", "10.01")), false)
	if other.check(t, nil, true) != original {
		t.Fatal("lost original receipt")
	}
	apply(ctx, d.b, post(journal("m", "10.02"))).check(t, postgres.ErrConflict, false)
	expect(t, d.a, `(SELECT count(*) FROM journals)=1 AND (SELECT count(*) FROM entries)=4
   AND (SELECT balance FROM ledger_accounts WHERE account_key='trading' AND currency='BTC')=0.10
   AND (SELECT balance FROM ledger_accounts WHERE account_key='trading' AND currency='USD')=-10.01`)
	apply(ctx, d.b, reverse("neighbor", "back", original)).check(t, postgres.ErrConflict, false)
	reversal, loser := d.contend(t, reverse("issuer", "reverse-1", original), reverse("issuer", "reverse-2", original), false)
	loser.check(t, postgres.ErrConflict, false)
	if apply(ctx, d.b, reverse("issuer", "reverse-1", original)).check(t, nil, true) != reversal {
		t.Fatal("lost original reversal")
	}
	apply(ctx, d.b, reverse("issuer", "reverse-3", reversal)).check(t, postgres.ErrConflict, false)
	expect(t, d.b, `(SELECT count(*) FROM journals)=2 AND (SELECT count(*) FROM entries)=8
   AND (SELECT count(*) FROM audit_events)=2 AND (SELECT count(*) FROM ledger_accounts WHERE balance<>0)=0
   AND (SELECT count(*) FROM journals WHERE reverses_journal_id=$1)=1`, original)
	for _, sql := range []string{"UPDATE journals SET purpose='changed'", "DELETE FROM entries", "UPDATE audit_events SET actor='other'"} {
		_, err := d.a.Exec(ctx, sql)
		code(t, err, "LP003")
	}
}

func TestRollbackAndLedgerConstraints(t *testing.T) {
	d := openDatabase(t)
	d.seed(t)
	ctx := t.Context()
	// These two amounts cancel globally. They do not balance by currency.
	bad := journal("wrong", "0.1")
	bad.Lines = []postgres.Entry{bad.Lines[0], bad.Lines[3]}
	err := postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
		if _, err := reserve("one", "15")(ctx, f); err != nil {
			return err
		}
		_, err := f.Post(ctx, bad)
		return err
	})
	if !errors.Is(err, postgres.ErrUnbalanced) {
		t.Fatalf("expected unbalanced facts, got %v", err)
	}
	bad = journal("under", "1.000000000000000001")
	bad.Lines[2].Amount = "1"
	apply(ctx, d.a, post(bad)).check(t, postgres.ErrUnbalanced, false)
	bad = journal("foreign", "10")
	bad.Entity = "neighbor"
	apply(ctx, d.a, post(bad)).check(t, postgres.ErrInvalid, false)
	_, err = d.a.Exec(ctx, `INSERT INTO capacity_holds (entity_id,institution_id,reference,currency,amount) VALUES ('issuer','client','noaudit','USD',15)`)
	code(t, err, "LP004")
	_, err = d.a.Exec(ctx, `WITH missing AS (
    INSERT INTO journals (entity_id,event_kind,reference,purpose,content_hash,line_count)
    VALUES ('issuer','FILL','missing','trade',decode(repeat('00',32),'hex'),2) RETURNING id
 ) INSERT INTO audit_events (entity_id,actor,journal_id) SELECT 'issuer','operator',id FROM missing`)
	code(t, err, "LP002")
	expect(t, d.b, `(SELECT sum(used) FROM capacity_usage)=0
   AND NOT EXISTS (SELECT FROM capacity_holds)
   AND NOT EXISTS (SELECT FROM ledger_accounts WHERE balance<>0)
   AND NOT EXISTS (SELECT FROM journals) AND NOT EXISTS (SELECT FROM entries)
   AND NOT EXISTS (SELECT FROM audit_events)`)
}

func TestHoldAndJournalCommitTogether(t *testing.T) {
	d := openDatabase(t)
	d.seed(t)
	ctx := t.Context()
	settle := func(f *postgres.Facts) error {
		if _, err := reserve("order", "20")(ctx, f); err != nil {
			return err
		}
		_, err := f.Post(ctx, journal("trade", "20"))
		return err
	}
	for range 2 {
		if err := postgres.New(d.a).WithinFacts(ctx, settle); err != nil {
			t.Fatal(err)
		}
	}
	// A downgrade below current usage keeps all pending obligations.
	execute(t, d.a, "UPDATE capacity_usage SET ceiling=1 WHERE entity_id='issuer' AND institution_id='client'")
	apply(ctx, d.b, reserve("new", "0.01")).check(t, postgres.ErrCapacity, false)
	apply(ctx, d.b, reserve("order", "20.0")).check(t, nil, true)
	expect(t, d.b, `(SELECT sum(used) FROM capacity_usage)=20 AND (SELECT count(*) FROM capacity_holds)=1
 AND (SELECT count(*) FROM journals)=1 AND (SELECT count(*) FROM entries)=4 AND (SELECT count(*) FROM audit_events)=2`)
	_, err := d.a.Exec(ctx, "DELETE FROM capacity_holds")
	code(t, err, "LP003")
}

// PostgreSQL addition inherits the largest operand scale. A previous amount
// with trailing zeros must not limit unrelated valid future balances.
func TestAggregateScaleAfterReversal(t *testing.T) {
	d := openDatabase(t)
	d.seed(t)
	ctx := t.Context()
	execute(t, d.a, "UPDATE capacity_usage SET ceiling=1000000000000000000001")
	apply(ctx, d.a, reserve("small", "1.000000000000000000")).check(t, nil, false)
	id := apply(ctx, d.a, post(journal("small", "1.000000000000000000"))).check(t, nil, false)
	apply(ctx, d.a, reverse("issuer", "restore", id)).check(t, nil, false)
	const large = "1000000000000000000000"
	apply(ctx, d.a, reserve("large", large)).check(t, nil, false)
	apply(ctx, d.a, post(journal("large", large))).check(t, nil, false)
	expect(t, d.b, `(SELECT used=ceiling FROM capacity_usage WHERE entity_id='issuer' AND institution_id='client')
	AND (SELECT balance=-1000000000000000000000 FROM ledger_accounts WHERE account_key='trading' AND currency='USD')
	AND (SELECT scale(amount)=18 FROM capacity_holds WHERE reference='small')`)
}
