package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

func (s *seedTrace) change(ctx context.Context, fn func(context.Context, localFacts) error) error {
	return fn(ctx, s)
}
func (s *seedTrace) OpenFeed(_ context.Context, k market.Source) (int64, error) {
	if k != feed() {
		s.t.Fatal("wrong feed")
	}
	return 42, s.step("feed")
}
func (s *seedTrace) PublishBook(_ context.Context, b market.Snapshot) error {
	s.books = append(s.books, b)
	return s.step("book")
}
func (s *seedTrace) DueRisk(_ context.Context, entity string, through time.Time, after postgres.RiskWake, limit int32) ([]postgres.RiskWake, error) {
	if entity != issuer || through.IsZero() || after != (postgres.RiskWake{}) || limit != 1 {
		s.t.Fatal("invalid risk sweep")
	}
	if s.due {
		return []postgres.RiskWake{{At: through}}, nil
	}
	return nil, s.step("risk")
}
func (s *seedTrace) UnsentHedges(_ context.Context, entity string, after int64, limit int32) ([]hedge.Unsent, error) {
	if entity != issuer || after != 0 || limit != 1 {
		s.t.Fatal("invalid unsent scan")
	}
	return nil, s.step("unsent")
}

func (s *seedTrace) HasOpenProbes(_ context.Context, entity string) (bool, error) {
	if entity != issuer {
		s.t.Fatal("invalid probe scope")
	}
	return false, nil
}

func (s *seedTrace) CaptureRecon(_ context.Context, x recon.Capture) (recon.Cut, error) {
	if !x.Valid() || x.Entity != issuer || x.Actor != "scheduler" || x.Owner != "finance" || x.Zone != "Asia/Hong_Kong" || len(x.Brokers) != 0 {
		s.t.Fatal("invalid scheduled reconciliation scope")
	}
	return recon.Cut{ID: 43}, s.step("cut/" + x.Reference)
}
func (s *seedTrace) RunRecon(_ context.Context, x recon.Request) (recon.Report, error) {
	if !x.Valid() || x.Entity != issuer || x.Actor != "scheduler" || x.Owner != "finance" || x.CutID != 43 || len(x.Sheets) != 0 {
		s.t.Fatal("wrong cut or fabricated evidence")
	}
	return recon.Report{}, s.step("run/" + x.Reference)
}

type localControl struct {
	hedge.ControlStore
	err error
}

func (c localControl) ExecutionState(context.Context, string) (hedge.Control, error) {
	return hedge.Control{Entity: issuer, Revision: 1}, c.err
}
func testSites(t *testing.T, s *seedTrace) *localSites {
	t.Helper()
	return &localSites{enabled: features{desk: true, credit: true}, localScenario: localExample(t), trading: postgres.New(nil), control: postgres.New(nil), ops: postgres.New(nil), source: s, syncSource: localControl{},
		rules: id.Rules{Failures: 3, LoginPerMinute: 20, UserPerSecond: 30, ClientPerSecond: 100, Idle: time.Minute, Absolute: time.Hour}}
}

func TestDemoTicker(t *testing.T) {
	for _, stop := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		tick := make(chan time.Time, 1)
		instant := time.Now()
		tick <- instant
		e := (localJob{work: func(c context.Context, at time.Time) error {
			if c != ctx || at != instant {
				t.Error("lost observation time")
			}
			if stop {
				cancel()
			}
			return errStep
		}}).periodic(ctx, tick)
		cancel()
		if stop && e != nil || !stop && !errors.Is(e, errStep) {
			t.Fatal("periodic failure handling")
		}
	}
}

type handoffSource struct {
	c               hedge.Control
	readErr, ackErr error
	reads           int
	acks            []string
}

func (s *handoffSource) ExecutionState(_ context.Context, entity string) (hedge.Control, error) {
	s.reads++
	if entity != "issuer" {
		return hedge.Control{}, errIsolation
	}
	return s.c, s.readErr
}

func (s *handoffSource) AckHalt(_ context.Context, c hedge.Control, node, writer string) error {
	if c != s.c || !c.Halted || node != "simulation-1" {
		return errIsolation
	}
	if s.ackErr != nil {
		return s.ackErr
	}
	s.acks = append(s.acks, fmt.Sprintf("%d/%s/%s", c.Revision, c.ID, writer))
	return nil
}
