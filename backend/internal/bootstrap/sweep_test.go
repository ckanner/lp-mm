package bootstrap

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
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

func (s *sweepReads) DueRisk(ctx context.Context, entity string, through time.Time, after postgres.RiskWake, limit int32) ([]postgres.RiskWake, error) {
	s.record(ctx, entity, "due")
	if through != s.at || after != (postgres.RiskWake{}) || limit != 1 {
		s.t.Error("incorrect risk cutoff")
	}
	if s.due {
		return []postgres.RiskWake{{At: through}}, nil
	}
	return nil, s.faults[0]
}

func (s *sweepReads) UnsentHedges(ctx context.Context, entity string, after int64, limit int32) ([]hedge.Unsent, error) {
	s.record(ctx, entity, "unsent")
	if after != 0 || limit != 1 {
		s.t.Error("incorrect plan cursor")
	}
	if s.unsent {
		return []hedge.Unsent{{ID: 1}}, nil
	}
	return nil, s.faults[1]
}

func (s *sweepReads) HasOpenProbes(ctx context.Context, entity string) (bool, error) {
	s.record(ctx, entity, "open")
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

// A late healthy result from an older read must not clear a newer open order.
func TestSweepConcurrentObservations(t *testing.T) {
	at := time.Unix(1797331480, 0).UTC()
	ctx := t.Context()
	var signals ops.Signals
	var workers sync.WaitGroup
	for _, sample := range []struct {
		stamp time.Time
		open  bool
	}{{at.Add(-5 * time.Second), false}, {at, true}} {
		workers.Go(func() {
			src := &sweepReads{t: t, ctx: ctx, at: sample.stamp, open: sample.open}
			r := localSites{source: src, observe: signals.Observe}
			if err := r.sweep(ctx, sample.stamp); err != nil {
				t.Error(err)
			}
		})
	}
	workers.Wait()
	check := func(stamp time.Time, state string) {
		t.Helper()
		for _, item := range signals.Snapshot(issuer, stamp, "1", false).Items {
			if item.ID == "sweep" {
				if item.State != state || state == "UNKNOWN" && item.Summary != "发现待处理事项，需人工核查" {
					t.Fatal(item)
				}
				return
			}
		}
		t.Fatal("missing sweep sensor")
	}
	check(at, "UNKNOWN")
	at = at.Add(15 * time.Second)
	check(at, "TIMEOUT")
	r := localSites{source: &sweepReads{t: t, ctx: ctx, at: at}, observe: signals.Observe}
	checkLocal(t, r.sweep(ctx, at))
	check(at, "ONLINE")
}
