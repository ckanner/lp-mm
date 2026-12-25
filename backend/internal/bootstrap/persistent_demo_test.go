//go:build simulation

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
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
)

type workerReady struct {
	cancel context.CancelFunc
	strings.Builder
}

func (w *workerReady) WriteString(line string) (int, error) {
	defer w.cancel()
	return w.Builder.WriteString(line)
}

func TestPersistentWorkerReady(t *testing.T) {
	for _, action := range []string{"worker", "serve"} {
		for _, stage := range []string{"job", "pin", "ok"} {
			failure := stage == "job"
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			out := &workerReady{cancel: cancel}
			db := &persistentDB{revision: 19, btc: "1.5", usdt: "100000"}
			trace := &seedTrace{t: t}
			if failure {
				trace.failAt = 8 // Last scheduled reconciliation step
			}
			r := persistentService{localSites: testSites(t, trace), db: localCluster{trading: db, ops: db}}
			r.trading = postgres.New(db)
			cfg := persistentExample(t)
			cfg.Action, cfg.Market = action, synthetic
			cfg.ready = workerSignal(out)
			var pinned int64
			cfg.Pin = func(_ context.Context, generation int64) error {
				pinned = generation
				if stage == "pin" {
					return errLeader
				}
				return nil
			}
			err := r.start(ctx, cfg, func(string, string) (net.Listener, error) { return nil, errConfig })
			cancel()
			if !db.closed || db.signals != 2 || len(trace.order) != 8 || !strings.HasPrefix(trace.order[7], "run/") {
				t.Fatal("missing first worker cycle", trace.order, db.signals, db.closed)
			}
			switch {
			case !failure && pinned != 42:
				t.Fatal("wrong generation")
			case stage == "pin":
				if !errors.Is(err, errLeader) || out.Len() != 0 {
					t.Fatal("advertised without a lease", err)
				}
			case failure:
				if pinned != 0 || !errors.Is(err, errStep) || out.Len() != 0 {
					t.Fatal("failed worker signaled readiness", err)
				}
			case action == "worker":
				if err != nil || cfg.ready() != nil || out.String() != "LPMM_WORKER_READY\n" {
					t.Fatal("missing worker readiness", err)
				}
			default:
				if !errors.Is(err, errConfig) || out.Len() != 0 {
					t.Fatal("combined mode advertised standalone readiness", err)
				}
			}
		}
	}
}

func TestPersistentDemoSeed(t *testing.T) {
	ctx, cfg := t.Context(), persistentExample(t)
	x, err := persistentImport(cfg)
	checkLocal(t, err)
	if x.directory[len(localDirectory(""))-1].Payload().(registry.ExternalChange).Name != materials().SyntheticVenue {
		t.Fatal("harness venue")
	}
	s := &materialSeed{&seedTrace{t: t}}
	checkLocal(t, x.seedPersistent(ctx, s))
	if len(s.stocks) != 2 || s.stocks[0].Observed.UnixMicro() != s.authority.FromUS+70000123 || !slices.Equal(s.order[len(s.order)-5:], []string{"clock", "RECEIPT", "DELIVERY", "stock", "stock"}) || !slices.Contains(s.order, "wallet") {
		t.Fatal("missing account, statements or inventory", s.order)
	}
	for _, at := range []int{1, len(s.order) - 4, len(s.order) - 2, len(s.order)} {
		failure := &materialSeed{&seedTrace{t: t, failAt: at}}
		if !errors.Is(x.seedPersistent(ctx, failure), errStep) || len(failure.order) != at {
			t.Fatal("continued after seed failure", at)
		}
	}
	withoutBook(t)
	if m := materials(); m.SyntheticWallet != "" || m.SyntheticDeal != (rehearsedDeal{}) {
		t.Fatal("material compiled into the program", m)
	}
}

func TestPersistentPublication(t *testing.T) {
	ctx := t.Context()
	db := &persistentDB{revision: 19, btc: "1.5", usdt: "100000", scanErr: errStep}
	trace := &seedTrace{t: t}
	r := persistentService{localSites: testSites(t, trace), db: localCluster{trading: db, ops: db}}
	r.trading = postgres.New(db)
	r.ops = postgres.New(db)
	if !errors.Is(r.publishPersistent(ctx, time.Now()), errStep) {
		t.Fatal("stock read error lost")
	}
	db.scanErr = nil
	db.btc = "invalid"
	if !errors.Is(r.publishPersistent(ctx, time.Now()), errIsolation) {
		t.Fatal("accepted malformed stock")
	}
	db.btc = "1.5"
	trace.failAt = 2
	if !errors.Is(r.publishPersistent(ctx, time.Now()), errStep) || len(trace.books) != 0 {
		t.Fatal("published partial stock")
	}
	trace = &seedTrace{t: t, failAt: 1}
	r.source = trace
	if !errors.Is(r.worker(ctx, nil), errStep) || db.closed {
		t.Fatal("continued after missing feed")
	}
	trace = &seedTrace{t: t}
	r.source = trace
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	checkLocal(t, r.start(canceled, persistentConfig{Action: "worker", Market: synthetic, Pin: func(context.Context, int64) error { return nil }}, nil))
	if len(trace.books) != 1 || trace.books[0].Version != 20 || trace.books[0].Session != 42 || !trace.books[0].At.Equal(time.Unix(1000, 0)) || !slices.Equal(trace.expected, []int64{19, 19}) || trace.stocks[0].Available.String() != "1.5" || trace.stocks[1].Available.String() != "100000" || !db.closed || db.signals != 2 {
		t.Fatal("worker did not preserve CAS or report signals", trace.order, db.signals, db.closed)
	}
	db.paused = true
	before := len(trace.books)
	if checkLocal(t, r.publishPersistent(ctx, time.Time{})); len(trace.books) != before {
		t.Fatal("published while sending is stopped")
	}
}
