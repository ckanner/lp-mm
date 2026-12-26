package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

func (s *seedTrace) change(ctx context.Context, fn func(context.Context, localFacts) error) error {
	return fn(ctx, s)
}
func (s *seedTrace) OpenFeed(_ context.Context, k market.Source) (int64, error) {
	if k == dollarFeed() {
		if s.opened == nil {
			return 77, nil
		}
		return s.opened()
	}
	if k != feed() {
		s.t.Fatal("wrong feed")
	}
	return 42, s.step("feed")
}
func (s *seedTrace) PublishBook(_ context.Context, b market.Snapshot) error {
	if b.Source == dollarFeed() {
		s.orderMu.Lock()
		defer s.orderMu.Unlock()
		s.coins = append(s.coins, b)
		return nil
	}
	s.books = append(s.books, b)
	return s.step("book")
}
func (s *seedTrace) DueRisk(_ context.Context, entity string, desk risk.Desk, through time.Time, after postgres.RiskWake, limit int32) ([]postgres.RiskWake, error) {
	if entity != issuer || desk != risk.TradingDesk || through.IsZero() || after != (postgres.RiskWake{}) || limit != 1 {
		s.t.Fatal("invalid risk sweep")
	}
	if s.due {
		return []postgres.RiskWake{{At: through}}, nil
	}
	return nil, s.step("risk")
}
func (s *seedTrace) UnsentHedges(_ context.Context, scope hedge.Scope, after int64, limit int32) ([]hedge.Unsent, error) {
	if !reflect.DeepEqual(scope, tradingDesk()) || after != 0 || limit != 1 {
		s.t.Fatal("invalid unsent scan")
	}
	return nil, s.step("unsent")
}

func (s *seedTrace) HasOpenProbes(_ context.Context, scope hedge.Scope) (bool, error) {
	if !reflect.DeepEqual(scope, tradingDesk()) {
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
	return &localSites{enabled: features{desk: true, credit: true}, localScenario: localExample(t), trading: postgres.New(nil), control: postgres.New(nil), ops: postgres.New(nil), halts: postgres.NewHalts(nil), source: s, syncSource: localControl{},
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
	if c != s.c || !c.Halted || node != "executor-1" {
		return errIsolation
	}
	if s.ackErr != nil {
		return s.ackErr
	}
	s.acks = append(s.acks, fmt.Sprintf("%d/%s/%s", c.Revision, c.ID, writer))
	return nil
}

// One cut and one comparison per minute, under the same key however often it is asked.
func TestScheduledReconciliation(t *testing.T) {
	at := time.Date(2026, 12, 9, 8, 0, 17, 0, time.FixedZone("local", 8*3600))
	for _, stage := range []int{0, 1, 2} {
		s := &seedTrace{t: t, failAt: stage}
		r := testSites(t, s)
		read := func(at time.Time) error {
			got, err := r.readReconciliation(t.Context(), at)
			if (err == nil) != (got.State == "ONLINE") || !got.At.Equal(at) || got.Until.Sub(got.At) != 90*time.Second {
				t.Fatal("false state", got, err)
			}
			return err
		}
		err := read(at)
		steps := []string{"cut/demo-20261209T0000Z", "run/demo-20261209T0000Z"}
		if stage > 0 {
			if !errors.Is(err, errStep) || !slices.Equal(s.order, steps[:stage]) {
				t.Fatalf("reconciliation failure %v %v", err, s.order)
			}
			continue
		}
		checkLocal(t, err)
		checkLocal(t, read(at.Add(5*time.Second)))
		checkLocal(t, read(at.Add(time.Minute)))
		expected := append(append(steps, steps...), "cut/demo-20261209T0001Z", "run/demo-20261209T0001Z")
		if !slices.Equal(s.order, expected) {
			t.Fatalf("unstable run keys %v", s.order)
		}
	}
}

func TestLocalStoreTransactions(t *testing.T) {
	ctx, db := t.Context(), &fakeDatabase{t: t}
	s, calls := localStore{postgres.New(db)}, 0
	change := func(c context.Context, f localFacts) error {
		calls++
		if _, ok := f.(*postgres.Facts); !ok || c != ctx {
			t.Fatal("lost transaction or context")
		}
		return errStep
	}
	decide := func(f wheelFacts) error {
		calls++
		if _, ok := f.(*postgres.Facts); !ok {
			t.Fatal("lost transaction")
		}
		return errStep
	}
	if s.change(ctx, change) != errStep || s.decide(ctx, decide) != errStep || calls != 2 {
		t.Fatal("lost the answer of the transaction", calls)
	}
	db.start = errIsolation
	if !errors.Is(s.change(ctx, change), errIsolation) || !errors.Is(s.decide(ctx, decide), errIsolation) || calls != 2 {
		t.Fatal("ran without a transaction", calls)
	}
}
