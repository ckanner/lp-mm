package bootstrap

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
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

func TestDemoReconciliation(t *testing.T) {
	at := time.Date(2026, 12, 9, 8, 0, 17, 0, time.FixedZone("local", 8*3600))
	for _, stage := range []int{0, 1, 2} {
		s := &seedTrace{t: t, failAt: stage}
		r := testSites(t, s)
		err := r.reconcile(t.Context(), at)
		steps := []string{"cut/demo-20261209T0000Z", "run/demo-20261209T0000Z"}
		if stage > 0 {
			if !errors.Is(err, errStep) || !slices.Equal(s.order, steps[:stage]) {
				t.Fatalf("reconciliation failure %v %v", err, s.order)
			}
			continue
		}
		checkLocal(t, err)
		checkLocal(t, r.reconcile(t.Context(), at.Add(5*time.Second)))
		checkLocal(t, r.reconcile(t.Context(), at.Add(time.Minute)))
		expected := append(append(steps, steps...), "cut/demo-20261209T0001Z", "run/demo-20261209T0001Z")
		if !slices.Equal(s.order, expected) {
			t.Fatalf("unstable run keys %v", s.order)
		}
	}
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
	return &localSites{enabled: features{desk: true, credit: true}, localScenario: localExample(t), trading: postgres.New(nil), control: postgres.New(nil), ops: postgres.New(nil), source: s, observe: new(ops.Signals).Observe, syncSource: localControl{},
		rules: id.Rules{Failures: 3, LoginPerMinute: 20, UserPerSecond: 30, ClientPerSecond: 100, Idle: time.Minute, Absolute: time.Hour}}
}
func TestDemoRoutes(t *testing.T) {
	x := testSites(t, &seedTrace{t: t})
	p, o, err := x.bind(newListener(), newListener())
	checkLocal(t, err)
	required := map[string]bool{"/v1/session/login": false, "/v1/orders": false, "/v1/quotes": false, "/ops/v1/session/login": false, "/ops/v1/health": false, "/ops/v1/dictionaries": false}
	for _, h := range p.Routes() {
		if strings.HasPrefix(h.Path, "/ops/") {
			t.Fatal("ops on public routes")
		}
		required[h.Path] = true
	}
	for _, h := range o.Routes() {
		if !strings.HasPrefix(h.Path, "/ops/") {
			t.Fatal("platform on ops")
		}
		required[h.Path] = true
	}
	for path, found := range required {
		if !found {
			t.Fatal("missing", path)
		}
	}
	x.rules.Failures = 0
	p1, o1 := newListener(), newListener()
	e := pair(t.Context(), valid, func(_, addr string) (net.Listener, error) {
		if addr == valid.Ops {
			return o1, nil
		}
		return p1, nil
	}, x.bind)
	if !errors.Is(e, id.ErrInvalid) || !p1.closed.Load() || !o1.closed.Load() {
		t.Fatal("partial route setup")
	}
}

func TestDemoSource(t *testing.T) {
	s := &seedTrace{t: t}
	r := testSites(t, s)
	r.inputs = r.localScenario.snapshot(42)
	if other := r.snapshot("unrelated"); other.Live != nil || other.Controls != nil || other.Observations != nil {
		t.Fatal("foreign scope")
	}
	here := r.snapshot(issuer)
	if here.Live[feed()] != 42 || here.Controls[symbol].USDPerBase.Short.String() != "70007" || here.Controls[symbol].USDPerBase.Long.String() != "69983.001" || here.Observations["USDT"].Inventory.String() != "200000" {
		t.Fatal("missing approved inputs")
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	for i := range 2 {
		at := now.Add(time.Duration(i) * 5 * time.Second)
		checkLocal(t, r.publish(t.Context(), at))
		b := s.books[i]
		if b.Session != 42 || b.Version != int64(i+1) || b.At != at || b.Source != feed() || b.Bids[0].Price.String() != "69990" || b.Asks[0].Price.String() != "70000" || len(b.Asks) != 3 {
			t.Fatal("bad synthetic book")
		}
		for j, v := range balances() {
			got := s.stocks[i*2+j]
			if got.Asset != v.Asset || got.Available != v.Available || got.Observed != at || got.Expires != at.Add(time.Minute) {
				t.Fatal("stale stock")
			}
		}
	}
	if !slices.Equal(s.expected, []int64{0, 0, 1, 1}) {
		t.Fatal("unversioned inventory")
	}
	s.failAt = len(s.order) + 2
	if !errors.Is(r.publish(t.Context(), now), errStep) || r.version != 2 || len(s.books) != 2 {
		t.Fatal("published with partial stock")
	}
	for _, state := range []string{"ONLINE", "UNKNOWN", "DISCONNECTED"} {
		s.due = state == "UNKNOWN"
		if state == "DISCONNECTED" {
			s.failAt = len(s.order) + 1
		}
		got, err := r.readSweep(t.Context(), now)
		if (err != nil) != (state == "DISCONNECTED") || got.State != state || got.Pending != s.due || got.At != now || got.Until != now.Add(15*time.Second) {
			t.Fatal("false healthy result", state)
		}
	}
}

func TestDemoStartup(t *testing.T) {
	for _, scenario := range []string{"seed", "feed", "heartbeat", "book", "sweep", "capture", "compare", "stop"} {
		t.Run(scenario, func(t *testing.T) {
			s := &seedTrace{t: t}
			r := testSites(t, s)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if scenario == "heartbeat" {
				r.syncSource = localControl{err: errStep}
			}
			if scenario != "stop" {
				counts := &seedTrace{t: t}
				checkLocal(t, r.seed(ctx, counts))
				n := len(counts.order)
				s.failAt = map[string]int{"seed": 1, "feed": n + 1, "book": n + 4, "sweep": n + 5, "capture": n + 7, "compare": n + 8}[scenario]
				e := r.run(ctx, func(string, string) (net.Listener, error) { return nil, errors.New("listener before initialization") })
				if !errors.Is(e, errStep) {
					t.Fatalf("bootstrap continued after fault %v", e)
				}
				return
			}
			p, o := newListener(), newListener()
			done := make(chan error, 1)
			go func() {
				done <- r.run(ctx, func(network, address string) (net.Listener, error) {
					switch network + "@" + address {
					case "tcp@127.0.0.1:8080":
						return p, nil
					case "tcp@127.0.0.1:8081":
						return o, nil
					default:
						return nil, errors.New("unsafe address")
					}
				})
			}()
			for _, ln := range []*listener{p, o} {
				select {
				case <-ln.entered:
				case <-time.After(4 * time.Second):
					t.Fatal("startup timeout")
				}
			}
			cancel()
			select {
			case e := <-done:
				checkLocal(t, e)
			case <-time.After(4 * time.Second):
				t.Fatal("shutdown timeout")
			}
			if !p.closed.Load() || !o.closed.Load() {
				t.Fatal("leaked listener")
			}
		})
	}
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

func TestDemoMonitorRecovery(t *testing.T) {
	at := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	for _, key := range []string{"sweep", "reconciliation"} {
		t.Run(key, func(t *testing.T) {
			steps := &seedTrace{t: t}
			r := testSites(t, steps)
			jobs := r.jobs(func(context.Context, time.Time) error { return errStep })
			if len(jobs) != 4 || jobs[0].monitor || jobs[1].monitor || jobs[0].period != 250*time.Millisecond || jobs[1].period != 5*time.Second {
				t.Fatal("heartbeat and quote errors must stop both sites")
			}
			pos, period := 2, 5*time.Second
			if key == "reconciliation" {
				pos, period = 3, time.Minute
			}
			job := jobs[pos]
			if !job.monitor || job.period != period {
				t.Fatal("bad monitoring schedule")
			}
			var signals ops.Signals
			var states []string
			var stamps []time.Time
			r.observe = func(entity, sensor string, v ops.Signal) bool {
				if entity != issuer || sensor != key || !signals.Observe(entity, sensor, v) {
					t.Fatal("lost sample", sensor)
				}
				stamps = append(stamps, v.At)
				for _, item := range signals.Snapshot(issuer, v.At, "v", false).Items {
					if item.ID != key {
						continue
					}
					states = append(states, item.State)
					last := at
					if len(states) == 3 {
						last = at.Add(2 * period)
					}
					if item.LastHealthyAt != last.Format("2006-01-02T15:04:05.000Z") || len(item.Diagnostics) != 0 {
						t.Fatal("lost last success", item)
					}
				}
				return true
			}
			checkLocal(t, job.work(t.Context(), at))
			steps.failAt = len(steps.order) + 2
			ticks := make(chan time.Time, 2)
			ticks <- at.Add(period)
			ticks <- at.Add(2 * period)
			close(ticks)
			checkLocal(t, job.periodic(t.Context(), ticks))
			if !slices.Equal(states, []string{"ONLINE", "DISCONNECTED", "ONLINE"}) || !slices.Equal(stamps, []time.Time{at, at.Add(period), at.Add(2 * period)}) || len(steps.order) != 6 {
				t.Fatal("expected exactly one observation per tick with recovery", states, steps.order)
			}
			if key == "reconciliation" && (steps.order[3] != "run/demo-20261212T0801Z" || steps.order[5] != "run/demo-20261212T0802Z") {
				t.Fatal("failed cut must not be submitted twice", steps.order)
			}
		})
	}
}
