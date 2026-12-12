//go:build integration

package integration

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
)

func recoverySchema(t *testing.T) (*database, string) {
	d, _ := dispatchSchema(t)
	up, down := extendSchema(t, d, "00015_recovery")
	requireOK(t, d.migrate(t.Context(), down))
	expect(t, d.b, "to_regclass('execution_controls') IS NULL AND to_regclass('hedge_dispatches') IS NOT NULL")
	requireOK(t, d.migrate(t.Context(), up))
	return d, down
}
func startExecution() hedge.Command {
	return hedge.Command{Entity: btcRisk.Entity, ID: "start", Actor: "manager", Writer: "writer-1",
		CanResume: true, Reconciled: true, Required: []string{"spot-1", "fx-1"}}
}
func stopExecution() hedge.Command {
	return hedge.Command{Entity: btcRisk.Entity, ID: "stop", Actor: "trader", Halt: true, CanHalt: true}
}

func TestHedgeControlEpoch(t *testing.T) {
	ctx := t.Context()
	d, down := recoverySchema(t)
	s := postgres.New(d.a)
	start, stop := startExecution(), stopExecution()
	initial, err := s.ExecutionState(ctx, start.Entity)
	requireOK(t, err)
	if !initial.Halted || initial.Revision != 0 {
		t.Fatal(initial)
	}
	running, err := s.ChangeExecution(ctx, start)
	requireOK(t, err)
	if running.Halted || running.Revision != 1 || running.Writer != start.Writer {
		t.Fatal(running)
	}
	start.Required[0], start.Required[1] = start.Required[1], start.Required[0]
	repeated, err := s.ChangeExecution(ctx, start)
	requireOK(t, err)
	if repeated != running {
		t.Fatal(repeated)
	}
	unauthorized := start
	unauthorized.CanResume = false
	unauthorized.CanHalt = true
	if _, err = s.ChangeExecution(ctx, unauthorized); !errors.Is(err, postgres.ErrInvalid) {
		t.Fatal(err)
	}
	conflict := start
	conflict.Required = []string{"spot-1"}
	if _, err = s.ChangeExecution(ctx, conflict); !errors.Is(err, postgres.ErrConflict) {
		t.Fatal(err)
	}
	halted, err := s.ChangeExecution(ctx, stop)
	requireOK(t, err)
	if !halted.Halted || halted.Revision != 2 || halted.Writer != "" {
		t.Fatal(halted)
	}
	repeated, err = s.ChangeExecution(ctx, start)
	requireOK(t, err)
	if repeated != halted {
		t.Fatal("old command re-enabled sender", repeated)
	}
	resume := start
	resume.ID, resume.Writer, resume.Expected = "resume", "writer-2", 2
	if err = s.AckHalt(ctx, halted, "spot-1", "stale-writer"); !errors.Is(err, postgres.ErrConflict) {
		t.Fatal(err)
	}
	if err = s.AckHalt(ctx, halted, "desk", start.Writer); !errors.Is(err, postgres.ErrConflict) {
		t.Fatal(err)
	}
	requireOK(t, s.AckHalt(ctx, halted, "spot-1", start.Writer))
	requireOK(t, s.AckHalt(ctx, halted, "spot-1", start.Writer))
	partial, err := s.ExecutionProgress(ctx, start.Entity, stop.ID)
	requireOK(t, err)
	if len(partial.Acks) != 1 || !slices.Equal(partial.Required, start.Required) || partial.Acks[0].At.Before(halted.ChangedAt) {
		t.Fatal(partial)
	}
	if _, err = s.ChangeExecution(ctx, resume); !errors.Is(err, postgres.ErrConflict) {
		t.Fatal("partial stop allowed resume", err)
	}
	requireOK(t, s.AckHalt(ctx, halted, "fx-1", start.Writer))
	stale := resume
	stale.Expected = 0
	if _, err = s.ChangeExecution(ctx, stale); !errors.Is(err, postgres.ErrConflict) {
		t.Fatal(err)
	}
	previousWriter := resume
	previousWriter.Writer = start.Writer
	if _, err = s.ChangeExecution(ctx, previousWriter); !errors.Is(err, postgres.ErrConflict) {
		t.Fatal(err)
	}
	next, err := s.ChangeExecution(ctx, resume)
	requireOK(t, err)
	if next.Halted || next.Revision != 3 || next.Writer != resume.Writer {
		t.Fatal(next)
	}
	if err = s.AckHalt(ctx, halted, "fx-1", start.Writer); !errors.Is(err, postgres.ErrConflict) {
		t.Fatal(err)
	}
	snapshot, err := s.ExecutionProgress(ctx, start.Entity, stop.ID)
	requireOK(t, err)
	if snapshot.Control != halted || len(snapshot.Acks) != 2 || snapshot.Acks[1] != partial.Acks[0] {
		t.Fatal(snapshot)
	}
	other, err := s.ExecutionState(ctx, "other")
	requireOK(t, err)
	if !other.Halted || other.Revision != 0 {
		t.Fatal(other)
	}
	code(t, d.migrate(ctx, down), "LP007")
	t.Logf("entity=%s stopped=%s ack=%v resumed=%d", start.Entity, halted.ChangedAt.Format(time.RFC3339Nano), snapshot.Acks, next.Revision)
}
