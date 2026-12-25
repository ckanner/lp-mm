package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// A script drives real generated query methods and the real unit of work,
// including rollback, without using a network connection or test database.
type sqlStep struct {
	step
	values []any
}

func rowOf(name string, values ...any) sqlStep {
	return sqlStep{step: step{name: name}, values: values}
}
func countOf(name string, n int64) sqlStep    { return sqlStep{step: step{name: name, id: n}} }
func sqlError(name string, err error) sqlStep { return sqlStep{step: step{name: name, err: err}} }
func asJSON(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}

type scriptTx struct {
	*fakeTx
	script []sqlStep
	heard  map[string][]any // What the named statements were given, if anybody asks.
}

func (s *scriptTx) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	_, err := s.fakeTx.BeginTx(ctx, opts)
	return s, err
}
func (s *scriptTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	k := s.next(sql, args)
	if k.err != nil {
		return k.step
	}
	return typedRow{k.values}
}

// Query answers with one row for each of the values.
func (s *scriptTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	k := s.next(sql, args)
	rows := &riskRows{}
	for _, v := range k.values {
		rows.data = append(rows.data, v.([]any))
	}
	return rows, k.err
}
func (s *scriptTx) next(query string, args []any) sqlStep {
	s.t.Helper()
	_ = s.take(query, args)
	k := s.script[0]
	s.script = s.script[1:]
	if s.heard != nil {
		s.heard[k.name] = args
	}
	return k
}
func (s *scriptTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	k := s.next(sql, args)
	return pgconn.NewCommandTag(fmt.Sprintf("UPDATE %d", k.id)), k.err
}

type transactionCase func(*Facts) error

func runSQL(t *testing.T, steps []sqlStep, fn transactionCase, want error) {
	t.Helper()
	tx := &scriptTx{fakeTx: &fakeTx{t: t}, script: steps}
	for _, k := range steps {
		tx.steps = append(tx.steps, k.step)
	}
	err := New(tx).WithinFacts(t.Context(), fn)
	if !errors.Is(err, want) || len(tx.script) != 0 || tx.begin != 1 || tx.commit+tx.rollback != 1 || (tx.commit == 1) != (want == nil) {
		t.Fatalf("want %v, got %v, SQL left %d, committed %d, rolled back %d", want, err, len(tx.script), tx.commit, tx.rollback)
	}
}

// Break every statement on the successful path, including the last one.
// A transaction may not swallow the failure or continue on a partial result.
func interruptSQL(t *testing.T, steps []sqlStep, fn transactionCase) {
	t.Helper()
	for i, k := range steps {
		t.Run(fmt.Sprintf("%d-%s", i, k.name), func(t *testing.T) {
			runSQL(t, append(slices.Clone(steps[:i]), sqlError(k.name, io.EOF)), fn, io.EOF)
		})
	}
}
