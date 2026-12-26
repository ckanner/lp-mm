package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestFactClock(t *testing.T) {
	ctx := t.Context()
	for _, failure := range []error{nil, io.EOF} {
		tx := &fakeTx{t: t, steps: []step{{name: "HedgeClock", id: 123456789, err: failure}}}
		err := New(tx).WithinFacts(ctx, func(f *Facts) error {
			at, e := f.ClockUS(ctx)
			if e == nil && at != 123456789 {
				t.Fatal("did not use primary clock")
			}
			return e
		})
		if !errors.Is(err, failure) || len(tx.steps) != 0 {
			t.Fatal("clock error ignored", err)
		}
	}
}

type fakeTx struct {
	pgx.Tx
	t                                *testing.T
	beginErr, commitErr, rollbackErr error
	begin, commit, rollback          int
	steps                            []step
	lastWrite                        []any
	ends                             []time.Time // Deadlines of what it began and rolled back.
}
type step struct {
	name string
	id   int64
	err  error
}

func (s step) Scan(dst ...any) error {
	if s.err == nil {
		*dst[0].(*int64) = s.id
	}
	return s.err
}
func (tx *fakeTx) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx.begin++
	tx.until(ctx)
	if opts.IsoLevel != pgx.ReadCommitted {
		tx.t.Fatal(opts)
	}
	return tx, tx.beginErr
}
func (tx *fakeTx) until(ctx context.Context) {
	if end, ok := ctx.Deadline(); ok {
		tx.ends = append(tx.ends, end)
	}
}
func (tx *fakeTx) Commit(context.Context) error { tx.commit++; return tx.commitErr }
func (tx *fakeTx) Rollback(ctx context.Context) error {
	if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil {
		tx.t.Fatal("rollback needs a live deadline")
	}
	tx.rollback++
	tx.until(ctx)
	return tx.rollbackErr
}
func (tx *fakeTx) take(sql string, args []any) step {
	tx.t.Helper()
	if len(tx.steps) == 0 || !strings.HasPrefix(sql, "-- name: "+tx.steps[0].name+" ") {
		tx.t.Fatalf("unexpected statement %q remaining %#v", sql, tx.steps)
	}
	s := tx.steps[0]
	tx.steps = tx.steps[1:]
	for _, v := range args {
		switch v.(type) {
		case float64, float32:
			tx.t.Fatal("inexact amount bound")
		}
	}
	return s
}
func (tx *fakeTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	return tx.take(sql, args)
}
func (tx *fakeTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	s := tx.take(sql, args)
	tx.lastWrite = args
	return pgconn.NewCommandTag(fmt.Sprintf("INSERT 0 %d", s.id)), s.err
}

func TestWithinFacts(t *testing.T) {
	refused := errors.New("refused")
	rollback := errors.New("rollback failed")
	checks := []struct {
		name                           string
		begin, apply, commit, rollback error
		want                           error
		calls                          [3]int
	}{
		{"begin failure", refused, nil, nil, nil, refused, [3]int{1, 0, 0}},
		{"committed", nil, nil, nil, nil, nil, [3]int{1, 1, 0}},
		{"apply rejected", nil, refused, nil, nil, refused, [3]int{1, 0, 1}},
		{"rollback error", nil, refused, nil, rollback, rollback, [3]int{1, 0, 1}},
		{"commit lost", nil, nil, io.EOF, pgx.ErrTxClosed, ErrCommitUnknown, [3]int{1, 1, 1}},
		{"inconclusive", nil, nil, &pgconn.PgError{Code: "40003"}, nil, ErrCommitUnknown, [3]int{1, 1, 1}},
		{"rejected commit", nil, nil, pgx.ErrTxCommitRollback, nil, pgx.ErrTxCommitRollback, [3]int{1, 1, 1}},
		{"unbalanced", nil, nil, &pgconn.PgError{Code: "LP002"}, nil, ErrUnbalanced, [3]int{1, 1, 1}},
		{"order without its event", nil, nil, &pgconn.PgError{Code: "LP016"}, nil, ErrUnbalanced, [3]int{1, 1, 1}},
		{"invalid reversal", nil, nil, &pgconn.PgError{Code: "LP005"}, nil, ErrConflict, [3]int{1, 1, 1}},
		{"wallet overdraft", nil, nil, &pgconn.PgError{Code: "LP011"}, nil, ErrOverdraft, [3]int{1, 1, 1}},
		{"mixed books", nil, nil, &pgconn.PgError{Code: "LP012"}, nil, ErrConflict, [3]int{1, 1, 1}},
		{"already decided", nil, nil, &pgconn.PgError{Code: "LP013"}, nil, ErrConflict, [3]int{1, 1, 1}},
		{"another subject", nil, nil, &pgconn.PgError{Code: "LP014"}, nil, ErrInvalid, [3]int{1, 1, 1}},
		{"link expired", nil, nil, &pgconn.PgError{Code: "LP015"}, nil, ErrConflict, [3]int{1, 1, 1}},
		{"lock not given", nil, nil, &pgconn.PgError{Code: "55P03"}, nil, ErrBusy, [3]int{1, 1, 1}},
	}
	for _, tc := range checks {
		t.Run(tc.name, func(t *testing.T) {
			tx := &fakeTx{t: t, beginErr: tc.begin, commitErr: tc.commit, rollbackErr: tc.rollback}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			err := New(tx).WithinFacts(ctx, func(f *Facts) error {
				if f.tx != tx {
					t.Fatal("work escaped transaction")
				}
				if tc.apply != nil {
					cancel()
				}
				return tc.apply
			})
			if !errors.Is(err, tc.want) || [3]int{tx.begin, tx.commit, tx.rollback} != tc.calls {
				t.Fatalf("error=%v tx=%#v", err, tx)
			}
			if tc.rollback == rollback && !errors.Is(err, refused) {
				t.Fatal("lost original rejection")
			}
		})
	}
}

// What follows a transaction ends a second after the caller had to answer.
func TestSettle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		for name, c := range map[string]struct{ due, limit, want time.Duration }{
			"nobody waits":    {0, 5 * time.Second, 5 * time.Second},
			"time enough":     {8 * time.Second, 2 * time.Second, 2 * time.Second},
			"near the end":    {time.Second, 5 * time.Second, 2 * time.Second},
			"out of time now": {time.Nanosecond, 5 * time.Second, time.Second + time.Nanosecond},
		} {
			ctx, cancel := context.WithCancel(t.Context())
			if c.due > 0 {
				ctx, cancel = context.WithDeadline(t.Context(), start.Add(c.due))
			}
			cancel()
			rest, done := settle(ctx, c.limit)
			if end, ok := rest.Deadline(); !ok || end.Sub(start) != c.want || rest.Err() != nil {
				t.Error(name, end.Sub(start), rest.Err())
			}
			done()
		}
	})
}

func TestPanicRollsBack(t *testing.T) {
	tx := &fakeTx{t: t}
	defer func() {
		if recover() != "abort" || tx.rollback != 1 || tx.commit != 0 {
			t.Fatal("missing rollback or panic")
		}
	}()
	_ = New(tx).WithinFacts(t.Context(), func(*Facts) error { panic("abort") })
}

func TestFinancialFacts(t *testing.T) {
	validHold := Hold{"legal", "institution", "ref", "USD", "0.20", "trader"}
	validJournal := Journal{"legal", "FILL", "fill-17", "trade", "trader", []Entry{{"bank", "USD", "D", "0.20"}, {"client", "USD", "C", "0.2"}}}
	validReverse := Reversal{"legal", "undo-1", "trader", 42}
	hold := func(h Hold) func(*Facts) (Result, error) {
		return func(f *Facts) (Result, error) { return f.Reserve(t.Context(), h) }
	}
	post := func(j Journal) func(*Facts) (Result, error) {
		return func(f *Facts) (Result, error) { return f.Post(t.Context(), j) }
	}
	all := func(want []Result, journals ...Journal) func(*Facts) (Result, error) {
		return func(f *Facts) (Result, error) {
			got, err := f.PostAll(t.Context(), journals)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v, want %+v", got, want)
			}
			return Result{}, err
		}
	}
	reverse := func(r Reversal) func(*Facts) (Result, error) {
		return func(f *Facts) (Result, error) { return f.Reverse(t.Context(), r) }
	}
	invalidJournal := validJournal
	invalidJournal.Kind = "REVERSAL"
	short := validJournal
	short.Lines = short.Lines[:1]
	other, unnamed := validJournal, validJournal
	other.Entity, unnamed.Entity = "another", ""
	bad := validJournal
	bad.Lines = []Entry{{"bank", "USD", "D", "0"}, {"client", "USD", "C", "1"}}
	ok := func(name string) step { return step{name, 42, nil} }
	miss := func(name string) step { return step{name, 0, pgx.ErrNoRows} }
	fail := func(name string) step { return step{name, 0, io.EOF} }
	for _, tc := range []struct {
		name   string
		apply  func(*Facts) (Result, error)
		steps  []step
		result Result
		want   error
	}{
		{"invalid actor", hold(Hold{}), nil, Result{}, ErrInvalid},
		{"invalid kind", post(invalidJournal), nil, Result{}, ErrInvalid},
		{"missing leg", post(short), nil, Result{}, ErrInvalid},
		{"invalid amount", post(bad), nil, Result{}, ErrInvalid},
		{"missing reversal source", reverse(Reversal{}), nil, Result{}, ErrInvalid},
		{"hold", hold(validHold), []step{ok("ClaimHold"), ok("AuditHold")}, Result{ID: 42}, nil},
		{"hold replay", hold(validHold), []step{miss("ClaimHold"), ok("MatchHold")}, Result{42, true}, nil},
		{"hold conflict", hold(validHold), []step{miss("ClaimHold"), miss("MatchHold")}, Result{}, ErrConflict},
		{"hold unavailable", hold(validHold), []step{{"ClaimHold", 0, &pgconn.PgError{Code: "LP001"}}}, Result{}, ErrCapacity},
		{"hold audit failure", hold(validHold), []step{ok("ClaimHold"), fail("AuditHold")}, Result{}, io.EOF},
		{"journal", post(validJournal), []step{ok("ClaimJournal"), {"WriteEntries", 2, nil}, ok("AuditJournal")}, Result{ID: 42}, nil},
		{"journal replay", post(validJournal), []step{miss("ClaimJournal"), ok("MatchJournal")}, Result{42, true}, nil},
		{"journal conflict", post(validJournal), []step{miss("ClaimJournal"), miss("MatchJournal")}, Result{}, ErrConflict},
		{"journal SQL failure", post(validJournal), []step{fail("ClaimJournal")}, Result{}, io.EOF},
		{"short insert", post(validJournal), []step{ok("ClaimJournal"), {"WriteEntries", 1, nil}}, Result{}, ErrUnbalanced},
		{"entry rejection", post(validJournal), []step{ok("ClaimJournal"), {"WriteEntries", 0, &pgconn.PgError{Code: "23503"}}}, Result{}, ErrInvalid},
		{"journal audit failure", post(validJournal), []step{ok("ClaimJournal"), {"WriteEntries", 2, nil}, fail("AuditJournal")}, Result{}, io.EOF},
		{"no journals", all(nil), nil, Result{}, ErrInvalid},
		{"journals of two entities", all(nil, validJournal, other), nil, Result{}, ErrInvalid},
		{"journals of nobody", all(nil, unnamed), nil, Result{}, ErrInvalid},
		{"journals with a missing leg", all(nil, validJournal, short), nil, Result{}, ErrInvalid},
		{"journals not locked", all(nil, validJournal), []step{fail("LockLedgerAccounts")}, Result{}, io.EOF},
		{"journals", all([]Result{{ID: 42}, {42, true}}, validJournal, validJournal), []step{{"LockLedgerAccounts", 2, nil}, ok("ClaimJournal"), {"WriteEntries", 2, nil}, ok("AuditJournal"),
			miss("ClaimJournal"), ok("MatchJournal")}, Result{}, nil},
		{"journals with an account that is not open", all(nil, validJournal, validJournal), []step{{"LockLedgerAccounts", 1, nil}}, Result{}, ErrNoAccount},
		{"second journal refused", all(nil, validJournal, validJournal), []step{{"LockLedgerAccounts", 2, nil}, ok("ClaimJournal"), {"WriteEntries", 2, nil}, ok("AuditJournal"),
			miss("ClaimJournal"), miss("MatchJournal")}, Result{}, ErrConflict},
		{"reverse", reverse(validReverse), []step{ok("ClaimReversal"), ok("ReverseEntries"), ok("AuditJournal")}, Result{ID: 42}, nil},
		{"reverse replay", reverse(validReverse), []step{miss("ClaimReversal"), ok("MatchJournal")}, Result{42, true}, nil},
		{"reverse rejected", reverse(validReverse), []step{fail("ClaimReversal")}, Result{}, io.EOF},
		{"reverse entry SQL failure", reverse(validReverse), []step{ok("ClaimReversal"), fail("ReverseEntries")}, Result{}, io.EOF},
		{"reverse missing entries", reverse(validReverse), []step{ok("ClaimReversal"), {"ReverseEntries", 1, nil}}, Result{}, ErrUnbalanced},
		{"reverse audit failure", reverse(validReverse), []step{ok("ClaimReversal"), ok("ReverseEntries"), fail("AuditJournal")}, Result{}, io.EOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := &fakeTx{t: t, steps: tc.steps}
			err := New(tx).WithinFacts(t.Context(), func(f *Facts) error {
				result, err := tc.apply(f)
				if result != tc.result || !errors.Is(err, tc.want) {
					t.Fatalf("got %+v %v, want %+v %v", result, err, tc.result, tc.want)
				}
				if err != nil {
					if _, again := f.Post(t.Context(), validJournal); !errors.Is(again, err) {
						t.Fatalf("transaction not poisoned: %v", again)
					}
				}
				return nil // storage must veto a commit even on an ignored error
			})
			if len(tx.steps) != 0 || !errors.Is(err, tc.want) || (err == nil) != (tx.commit == 1) {
				t.Fatalf("remaining %v error %v commit %d", tx.steps, err, tx.commit)
			}
		})
	}
}

func TestDigest(t *testing.T) {
	a := []Entry{{"venue", "BTC", "D", "10.000"}, {"client", "BTC", "C", "10"}}
	want, err := digest(a)
	if err != nil {
		t.Fatal(err)
	}
	a[0].Amount = "10"
	same, err := digest(a)
	if err != nil || !reflect.DeepEqual(same, want) {
		t.Fatal("cosmetic scale changes identity")
	}
	a[1].Amount = "1"
	changed, err := digest(a)
	if err != nil || reflect.DeepEqual(changed, want) {
		t.Fatal("amount collision")
	}
}
