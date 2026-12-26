// Package postgres persists financial facts. Use-case adapters choose which
// facts share a transaction. They must never call external venues inside it.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/sync/semaphore"
)

var (
	ErrInvalid    = errors.New("invalid financial fact")
	ErrConflict   = errors.New("conflicting fact or reversal")
	ErrCapacity   = errors.New("capacity unavailable")
	ErrUnbalanced = errors.New("incomplete or unbalanced journal")
	// ErrNoAccount means that an account was never opened. Nothing is posted until
	// somebody opens it.
	ErrNoAccount = fmt.Errorf("an account is not open: %w", ErrUnbalanced)
	ErrOverdraft = errors.New("insufficient wallet balance")
	// ErrBusy means that a lock was not given in time. Nothing was stored.
	ErrBusy          = errors.New("busy: nothing was stored")
	ErrCommitUnknown = errors.New("unknown commit result: look up original business key")
)

// Beginner is implemented by pgx.Conn and pgxpool.Pool.
type Beginner interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

type Store struct {
	source    Beginner
	decisions *semaphore.Weighted
	sessions  sessionSlots
	signals   ops.Signals
	protector *registry.Protector
	reviews   reviewDesk
	// late holds the sources of the market whose fences still have to move on, and
	// how often that has failed.
	late sync.Map
}

// ObserveSystem updates only the process-local read model. It never checks
// or modifies an account and cannot grant permission to quote or send.
func (s *Store) ObserveSystem(entity, key string, sample ops.Signal) bool {
	return s.signals.Observe(entity, key, sample)
}

// LabelTestnet names the monitored interfaces after the spot testnet. Call it
// before the store serves requests.
func (s *Store) LabelTestnet() { s.signals.Testnet = true }

func New(source Beginner) *Store { return &Store{source: source} }

// Facts is private to one callback, on one goroutine. Use-case adapters may
// add their own typed statements here without exposing pgx.Tx outside storage.
type Facts struct {
	signals        *ops.Signals
	tx             pgx.Tx
	q              *db.Queries
	failure        error
	lease          *marketLease
	band           pegBand
	profile        string
	normalizedLots bool
	// What the access record names, where that is only known after reading.
	opened string
}

// ClockUS reads the primary clock on this transaction's connection, after
// previous writes. Transaction and client clocks may predate their effects.
func (f *Facts) ClockUS(ctx context.Context) (int64, error) {
	return f.q.HedgeClock(ctx)
}

// WithinFacts only returns nil after COMMIT, including deferred SQL checks.
// Discard ALL provisional results on error. Never retry an unknown commit
// blindly: read the primary under the original identity first.
func (s *Store) WithinFacts(ctx context.Context, apply func(*Facts) error) error {
	_, err := s.within(ctx, apply)
	return err
}

// within also tells how long the commit took, from sending it to its answer.
func (s *Store) within(ctx context.Context, apply func(*Facts) error) (took time.Duration, err error) {
	tx, err := s.source.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, err
	}
	committed := false
	defer func() {
		if !committed {
			cleanup, cancel := settle(ctx, 5*time.Second)
			defer cancel()
			if rb := tx.Rollback(cleanup); rb != nil && !errors.Is(rb, pgx.ErrTxClosed) {
				err = errors.Join(err, rb)
			}
		}
	}()
	facts := &Facts{tx: tx, q: db.New(tx), signals: &s.signals}
	if err = apply(facts); err != nil {
		return 0, err
	}
	if facts.failure != nil {
		return 0, facts.failure
	}
	if facts.lease != nil {
		if err = facts.checkMarketLease(ctx); err != nil {
			return 0, err
		}
	}
	sent := time.Now()
	if err = tx.Commit(ctx); err != nil {
		var dbErr *pgconn.PgError
		// Only explicit server-side rejection proves nothing committed. A
		// disconnect or SQLSTATE 40003/08007 still requires a lookup. 55P03 is a
		// deferred check that waited too long, before anything became visible.
		if errors.Is(err, pgx.ErrTxCommitRollback) || (errors.As(err, &dbErr) &&
			(strings.HasPrefix(dbErr.Code, "LP") || strings.HasPrefix(dbErr.Code, "23") ||
				dbErr.Code == "40001" || dbErr.Code == "40P01" || dbErr.Code == "55P03")) {
			return 0, classify(err)
		}
		return 0, errors.Join(ErrCommitUnknown, err)
	}
	committed = true
	return time.Since(sent), nil
}

// settle gives the work after a transaction a time of its own, also when the caller has
// left or has run out of it. All of it together ends one second after the deadline of the
// caller, who still wants to answer.
func settle(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	end := time.Now().Add(limit)
	if due, ok := ctx.Deadline(); ok && due.Add(time.Second).Before(end) {
		end = due.Add(time.Second)
	}
	return context.WithDeadline(context.WithoutCancel(ctx), end)
}

// The first failure poisons this unit of work even if a caller accidentally
// ignores the returned error (e.g. an idempotency mismatch after a hold).
func (f *Facts) record(write func() (Result, error)) (Result, error) {
	if f.failure != nil {
		return Result{}, f.failure
	}
	result, err := write()
	if err != nil {
		f.failure = classify(err)
		return Result{}, f.failure
	}
	return result, nil
}

func classify(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "55P03":
			return errors.Join(ErrBusy, err)
		case "LP001":
			return errors.Join(ErrCapacity, err)
		// LP016 is an order that disagrees with its own events or actions.
		case "LP002", "LP016":
			return errors.Join(ErrUnbalanced, err)
		case "LP011":
			return errors.Join(ErrOverdraft, err)
		// LP012 is an institutional key on a wallet account or the reverse. LP013
		// is a state, version or one-time value already decided otherwise, and
		// LP015 a link used after its time.
		case "LP005", "LP012", "LP013", "LP015", "23505":
			return errors.Join(ErrConflict, err)
		// LP014 names a record of another subject or of the wrong kind.
		// 22021 is text with a null character or broken UTF-8, which no column holds.
		case "LP014", "23514", "23503", "23502", "22021":
			return errors.Join(ErrInvalid, err)
		}
	}
	return err
}
