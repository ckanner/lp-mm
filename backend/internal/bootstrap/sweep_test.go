package bootstrap

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

// No writable methods are wired. A monitoring read must not acknowledge,
// dispatch or otherwise modify a hedge, even on an observation failure.
type sweepReads struct {
	localSource
	t      *testing.T
	ctx    context.Context
	at     time.Time
	calls  []string
	due    bool
	unsent bool
	open   bool
	faults [3]error
}

func (s *sweepReads) record(ctx context.Context, entity, name string) {
	if entity != issuer || ctx != s.ctx {
		s.t.Error("incorrect monitor scope", name)
	}
	s.calls = append(s.calls, name)
}

func (s *sweepReads) DueRisk(ctx context.Context, entity string, desk risk.Desk, through time.Time, after postgres.RiskWake, limit int32) ([]postgres.RiskWake, error) {
	s.record(ctx, entity, "due")
	if desk != risk.TradingDesk || through != s.at || after != (postgres.RiskWake{}) || limit != 1 {
		s.t.Error("incorrect risk cutoff")
	}
	if s.due {
		return []postgres.RiskWake{{At: through}}, nil
	}
	return nil, s.faults[0]
}

func (s *sweepReads) UnsentHedges(ctx context.Context, scope hedge.Scope, after int64, limit int32) ([]hedge.Unsent, error) {
	s.record(ctx, scope.Entity, "unsent")
	if !slices.Equal(scope.Accounts, tradingDesk().Accounts) || after != 0 || limit != 1 {
		s.t.Error("incorrect plan cursor")
	}
	if s.unsent {
		return []hedge.Unsent{{ID: 1}}, nil
	}
	return nil, s.faults[1]
}

func (s *sweepReads) HasOpenProbes(ctx context.Context, scope hedge.Scope) (bool, error) {
	s.record(ctx, scope.Entity, "open")
	if !slices.Equal(scope.Accounts, tradingDesk().Accounts) {
		s.t.Error("incorrect accounts")
	}
	return s.open, s.faults[2]
}

func TestSweepObservations(t *testing.T) {
	when := time.Date(2026, 12, 15, 10, 1, 2, 123456789, time.FixedZone("local", 8*60*60))
	at := when.UTC().Truncate(time.Microsecond)
	dueErr, unsentErr, openErr := errors.New("risk"), errors.New("plans"), errors.New("queue")
	for _, tc := range []struct {
		name   string
		source sweepReads
		state  string
	}{
		{"idle", sweepReads{}, "ONLINE"},
		{"due risk", sweepReads{due: true}, "UNKNOWN"},
		{"unsent plan", sweepReads{unsent: true}, "UNKNOWN"},
		{"unresolved order", sweepReads{open: true}, "UNKNOWN"},
		{"risk read failed", sweepReads{open: true, faults: [3]error{dueErr, nil, nil}}, "DISCONNECTED"},
		{"plan read failed", sweepReads{open: true, faults: [3]error{nil, unsentErr, nil}}, "DISCONNECTED"},
		{"probe read failed", sweepReads{faults: [3]error{nil, nil, openErr}}, "DISCONNECTED"},
		{"probe read failed with work", sweepReads{due: true, unsent: true, faults: [3]error{nil, nil, openErr}}, "DISCONNECTED"},
		{"all reads failed", sweepReads{faults: [3]error{dueErr, unsentErr, openErr}}, "DISCONNECTED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &tc.source
			s.t, s.ctx, s.at = t, t.Context(), at
			r := localSites{source: s}
			got, err := r.readSweep(s.ctx, when)
			want := ops.Signal{At: at, Until: at.Add(15 * time.Second), State: tc.state, Pending: tc.state == "UNKNOWN"}
			if got != want || (err != nil) != (tc.state == "DISCONNECTED") || !slices.Equal(s.calls, []string{"due", "unsent", "open"}) {
				t.Fatal(got, err, s.calls)
			}
			for _, fault := range s.faults {
				if fault != nil && !errors.Is(err, fault) {
					t.Fatal("lost observation error", fault, err)
				}
			}
			var signals ops.Signals
			if !signals.Observe(issuer, "sweep", got) {
				t.Fatal("health page discarded monitor state")
			}
		})
	}
}
