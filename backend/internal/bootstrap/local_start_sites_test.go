//go:build simulation

package bootstrap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/common/ut"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func TestDemoReconciliation(t *testing.T) {
	at := time.Date(2026, 12, 9, 8, 0, 17, 0, time.FixedZone("local", 8*3600))
	for _, stage := range []int{0, 1, 2} {
		s := &seedTrace{t: t, failAt: stage}
		r := demoSites(t, s)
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

// demoSites adds what only the simulated venue has, its health board.
func demoSites(t *testing.T, s *seedTrace) *localSites {
	t.Helper()
	r := testSites(t, s)
	r.observe = new(ops.Signals).Observe
	return r
}

func TestDemoRoutes(t *testing.T) {
	x := demoSites(t, &seedTrace{t: t})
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
	r := demoSites(t, s)
	r.inputs = r.snapshot(42)
	if other := r.view("unrelated"); other.Live != nil || other.Controls != nil || other.Observations != nil {
		t.Fatal("foreign scope")
	}
	here := r.view(issuer)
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
			r := demoSites(t, s)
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

func TestDemoMonitorRecovery(t *testing.T) {
	at := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
	for _, key := range []string{"sweep", "reconciliation"} {
		t.Run(key, func(t *testing.T) {
			steps := &seedTrace{t: t}
			r := demoSites(t, steps)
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

// The demo reads the same switches and marks the same desk as a real process.
func TestDemoFeatures(t *testing.T) {
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	ctx, stop := context.WithCancel(t.Context())
	stop()
	for _, x := range []features{{}, {credit: true}, {desk: true}, {desk: true, credit: true}} {
		t.Setenv(deskSwitch, strconv.FormatBool(x.desk))
		t.Setenv(creditSwitch, strconv.FormatBool(x.credit))
		var out bytes.Buffer
		slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
		if Run(ctx, Config{LocalDemo: true}) == nil || !strings.HasSuffix(out.String(), fmt.Sprintf("%s=%t %s=%t\n", deskSwitch, x.desk, creditSwitch, x.credit)) {
			t.Errorf("local demo %q", out.String())
		}
		sites := demoSites(t, &seedTrace{t: t})
		sites.enabled = x
		if d := sites.desk(); d.Snapshot(issuer).DepositOnly == x.credit || d.Snapshot("other").DepositOnly == x.credit {
			t.Error("unmarked desk", x)
		}
		want := 503
		if x.desk {
			want = 403 // the origin check of the real handler
		}
		p, _, err := sites.bind(newListener(), newListener())
		checkLocal(t, err)
		if got := ut.PerformRequest(p.Engine, "GET", "/v1/session", nil).Code; got != want {
			t.Error("local demo", x, got)
		}
	}
}
