package postgres

import (
	"errors"
	"io"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
)

func controlTx(t *testing.T, names ...string) *hedgeTx {
	tx := mockHedge(t, names...)
	us := sampleTime.UnixMicro()
	tx.values["LockExecution"] = []any{"desk"}
	tx.values["ExecutionState"] = []any{"start", int64(1), "slot", false, us}
	tx.values["ExecutionCommand"] = []any{"desk", int64(1), "start", "manager", "", "slot", false, int64(0), []string{"a", "b"}, us}
	tx.values["AppendExecution"] = []any{int64(1), us}
	tx.rows = [][]any{{"a", us}}
	return tx
}
func TestExecutionReads(t *testing.T) {
	ctx := t.Context()
	want := hedge.Control{Entity: "desk", ID: "start", Revision: 1, Writer: "slot", ChangedAt: sampleTime}
	for _, e := range []error{nil, pgx.ErrNoRows, io.EOF} {
		tx := controlTx(t, "ExecutionState")
		tx.steps[0].err = e
		c, err := New(tx).ExecutionState(ctx, "desk")
		if (err != nil) != (e == io.EOF) || (e == nil && c != want) || c.Halted != (e != nil) {
			t.Fatal(c, err)
		}
	}
	if c, err := New(controlTx(t)).ExecutionState(ctx, ""); !errors.Is(err, ErrInvalid) || !c.Halted {
		t.Fatal(c, err)
	}
	if _, err := New(controlTx(t)).ExecutionProgress(ctx, "desk", ""); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	for i := range 3 {
		tx := controlTx(t, "ExecutionCommand", "ExecutionAcks")
		if i < 2 {
			tx.failed(i, io.EOF)
		}
		got, err := New(tx).ExecutionProgress(ctx, "desk", "start")
		if errors.Is(err, io.EOF) != (i < 2) || (i == 2 && (got.Control != want || len(got.Acks) != 1 || got.Acks[0].ID != "a")) {
			t.Fatal(got, err)
		}
	}
	if err := New(controlTx(t)).AckHalt(ctx, want, "a", "session"); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	want.Halted = true
	if err := New(controlTx(t, "AckHalt")).AckHalt(ctx, want, "b", "session"); err != nil {
		t.Fatal(err)
	}
}
func TestExecutionCommands(t *testing.T) {
	ctx := t.Context()
	start := hedge.Command{Entity: "desk", ID: "start", Actor: "manager", Writer: "slot", Required: []string{"b", "a"}, CanResume: true, Reconciled: true}
	stop := hedge.Command{Entity: "desk", ID: "stop", Actor: "trader", Halt: true, CanHalt: true}
	if !validCommand(stop) {
		t.Fatal(stop)
	}
	for _, change := range []func(*hedge.Command){
		func(c *hedge.Command) { c.Entity = "" }, func(c *hedge.Command) { c.Reason = "secret message" },
		func(c *hedge.Command) { c.Reconciled = false }, func(c *hedge.Command) { c.CanResume = false },
		func(c *hedge.Command) { c.Required = []string{"a", "a"} }, func(c *hedge.Command) { c.Required = nil },
		func(c *hedge.Command) { *c = stop; c.CanHalt = false }, func(c *hedge.Command) { *c = stop; c.Expected = 1 },
	} {
		c := start
		change(&c)
		if state, e := New(controlTx(t)).ChangeExecution(ctx, c); !errors.Is(e, ErrInvalid) || !state.Halted {
			t.Fatal(state, e)
		}
	}
	names := []string{"EnsureExecutionLock", "LockExecution", "ExecutionCommand", "AppendExecution"}
	for i := range len(names) + 1 {
		tx := controlTx(t, names...)
		tx.steps[2].err = pgx.ErrNoRows
		if i < len(names) {
			tx.failed(i, io.EOF)
		}
		c, e := New(tx).ChangeExecution(ctx, start)
		if errors.Is(e, io.EOF) != (i < len(names)) || c.Halted != (e != nil) || (e == nil && (c.Revision != 1 || c.Writer != "slot" || c.ChangedAt != sampleTime)) {
			t.Fatal(c, e)
		}
	}
	tx := controlTx(t, "EnsureExecutionLock", "LockExecution", "ExecutionCommand", "ExecutionState")
	if state, err := New(tx).ChangeExecution(ctx, start); err != nil || state.Revision != 1 || start.Required[0] != "b" {
		t.Fatal(state, err)
	}
	tx = controlTx(t, names[:3]...)
	if state, err := New(tx).ChangeExecution(ctx, stop); !errors.Is(err, ErrConflict) || !state.Halted {
		t.Fatal(state, err)
	}
	tx = controlTx(t, names...)
	tx.steps[2].err = pgx.ErrNoRows
	tx.commitErr = io.EOF
	if state, err := New(tx).ChangeExecution(ctx, start); !errors.Is(err, ErrCommitUnknown) || !state.Halted {
		t.Fatal(state, err)
	}
}
