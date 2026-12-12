package postgres

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// ExecutionState defaults to stopped during bootstrap. A database failure
// must also block new risk and cannot be interpreted as a running snapshot.
func (f *Facts) ExecutionState(ctx context.Context, entity string) (hedge.Control, error) {
	stopped := hedge.Control{Entity: entity, Halted: true}
	if !identifier.MatchString(entity) {
		return stopped, ErrInvalid
	}
	v, err := f.q.ExecutionState(ctx, entity)
	if errors.Is(err, pgx.ErrNoRows) {
		return stopped, nil
	}
	if err != nil {
		return stopped, err
	}
	return hedge.Control{Entity: entity, ID: v.CommandID, Writer: v.Writer, Revision: v.Revision, Halted: v.Halted, ChangedAt: time.UnixMicro(v.ChangedUs).UTC()}, nil
}

func (s *Store) ExecutionState(ctx context.Context, entity string) (hedge.Control, error) {
	var state hedge.Control
	err := s.WithinFacts(ctx, func(f *Facts) error {
		var err error
		state, err = f.ExecutionState(ctx, entity)
		return err
	})
	if err != nil {
		return hedge.Control{Entity: entity, Halted: true}, err
	}
	return state, nil
}

// A halt cannot rely on client-supplied revision or sender lists. Resume
// needs separate approval, reconciliation and the exact halted version.
func validCommand(c hedge.Command) bool {
	if !validKeys(c.Entity, c.ID, c.Actor) || (c.Reason != "" && !kind.MatchString(c.Reason)) {
		return false
	}
	if c.Halt {
		return c.CanHalt && c.Expected == 0 && c.Writer == "" && len(c.Required) == 0
	}
	if !c.CanResume || !c.Reconciled || !identifier.MatchString(c.Writer) || c.Expected < 0 || len(c.Required) == 0 {
		return false
	}
	for i, node := range c.Required {
		if !identifier.MatchString(node) || (i > 0 && node == c.Required[i-1]) {
			return false
		}
	}
	return true
}

// ChangeExecution serializes only operator commands. Identical old commands
// return the current state and never re-activate a superseded writer.
func (f *Facts) ChangeExecution(ctx context.Context, c hedge.Command) (hedge.Control, error) {
	var state hedge.Control
	_, err := f.record(func() (Result, error) {
		c.Required = slices.Clone(c.Required)
		slices.Sort(c.Required)
		if !validCommand(c) {
			return Result{}, ErrInvalid
		}
		if err := f.q.EnsureExecutionLock(ctx, c.Entity); err != nil {
			return Result{}, err
		}
		if _, err := f.q.LockExecution(ctx, c.Entity); err != nil {
			return Result{}, err
		}
		prev, err := f.q.ExecutionCommand(ctx, db.ExecutionCommandParams{EntityID: c.Entity, CommandID: c.ID})
		if err == nil {
			if prev.Actor != c.Actor || prev.Reason != c.Reason || prev.Halted != c.Halt || prev.Expected != c.Expected ||
				prev.Writer != c.Writer || (!c.Halt && !slices.Equal(c.Required, prev.Required)) {
				return Result{}, ErrConflict
			}
			state, err = f.ExecutionState(ctx, c.Entity)
			return Result{ID: prev.Revision, Replay: true}, err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return Result{}, err
		}
		v, err := f.q.AppendExecution(ctx, db.AppendExecutionParams{Entity: c.Entity, CommandID: c.ID, Actor: c.Actor, Reason: c.Reason,
			Writer: c.Writer, Halted: c.Halt, Expected: c.Expected, Required: c.Required})
		if err != nil {
			return changed(0, err)
		}
		state = hedge.Control{Entity: c.Entity, ID: c.ID, Writer: c.Writer, Halted: c.Halt, Revision: v.Revision, ChangedAt: time.UnixMicro(v.ChangedUs).UTC()}
		return Result{ID: v.Revision}, nil
	})
	if err != nil {
		return hedge.Control{Entity: c.Entity, Halted: true}, err
	}
	return state, nil
}
func (s *Store) ChangeExecution(ctx context.Context, c hedge.Command) (hedge.Control, error) {
	var state hedge.Control
	err := s.WithinFacts(ctx, func(f *Facts) error {
		var err error
		state, err = f.ChangeExecution(ctx, c)
		return err
	})
	if err != nil {
		return hedge.Control{Entity: c.Entity, Halted: true}, err
	}
	return state, nil
}

func (f *Facts) ExecutionProgress(ctx context.Context, entity, id string) (hedge.ProgressSnapshot, error) {
	var snapshot hedge.ProgressSnapshot
	if !identifier.MatchString(entity) || !identifier.MatchString(id) {
		return snapshot, ErrInvalid
	}
	c, err := f.q.ExecutionCommand(ctx, db.ExecutionCommandParams{EntityID: entity, CommandID: id})
	if err != nil {
		return snapshot, err
	}
	rows, err := f.q.ExecutionAcks(ctx, db.ExecutionAcksParams{EntityID: entity, Revision: c.Revision})
	if err != nil {
		return snapshot, err
	}
	snapshot.Control = hedge.Control{Entity: entity, ID: id, Writer: c.Writer, Halted: c.Halted, Revision: c.Revision, ChangedAt: time.UnixMicro(c.ChangedUs).UTC()}
	snapshot.Required = c.Required
	for _, a := range rows {
		snapshot.Acks = append(snapshot.Acks, hedge.NodeAck{ID: a.NodeID, At: time.UnixMicro(a.AckUs).UTC()})
	}
	return snapshot, nil
}

func (s *Store) ExecutionProgress(ctx context.Context, entity, id string) (hedge.ProgressSnapshot, error) {
	var snapshot hedge.ProgressSnapshot
	err := s.WithinFacts(ctx, func(f *Facts) error {
		var err error
		snapshot, err = f.ExecutionProgress(ctx, entity, id)
		return err
	})
	if err != nil {
		return hedge.ProgressSnapshot{}, err
	}
	return snapshot, nil
}

// AckHalt is called by a trusted sender only after closing admission and
// draining in-progress writes. Duplicate confirmations keep their first time.
func (s *Store) AckHalt(ctx context.Context, c hedge.Control, node, writer string) error {
	if !c.Halted || !identifier.MatchString(writer) || c.Revision <= 0 || !validKeys(c.Entity, c.ID, node) {
		return ErrInvalid
	}
	return s.WithinFacts(ctx, func(f *Facts) error {
		_, err := changed(f.q.AckHalt(ctx, db.AckHaltParams{Entity: c.Entity, Command: c.ID, Revision: c.Revision, Node: node, Writer: writer}))
		return err
	})
}
