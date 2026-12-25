//go:build simulation

package bootstrap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

// wheelDB adds what the simulated venue expects of the primary.
type wheelDB struct {
	*hedgeDB
	w      *localWheel
	signal ops.Signal
}

func wheelTest(t *testing.T, mode string) (*localSites, *wheelDB) {
	t.Helper()
	seed := &seedTrace{t: t}
	r := demoSites(t, seed)
	w, err := configureWheel(r.localScenario, t.TempDir(), mode, "")
	checkLocal(t, err)
	r.wheel = w
	base := hedgeStore(t, r.writer)
	base.seedTrace = seed
	d := &wheelDB{hedgeDB: base, w: w}
	d.busy = func() bool { return w.view.Load() != nil }
	d.scope = func(r postgres.HedgeRequest) bool {
		return d.w.view.Load() == nil && len(r.Routes) == 1 && r.Routes[0].Valid(wheelKey()) && r.Routes[0].Trading == "desk" && r.Routes[0].Inventory == "inventory" && r.Routes[0].Expense == "expense" &&
			r.Routes[0].FeeBasis == hedge.QuoteFee && r.Routes[0].Session == d.nextGeneration && r.Routes[0].Revision == 1 && r.Routes[0].SendInterval == time.Millisecond &&
			r.Marks[symbol].Short.Cmp(r.Risk.Ask) > 0 && r.Risk.USDPerBase == r.Marks[symbol] && r.Risk.USDPerQuote == fixed("1.0001") && r.Risk.Bid == d.w.book.Bids[0].Price && r.Risk.Ask == d.w.book.Asks[0].Price &&
			r.Risk.Config.Short.Band == fixed("0.1") && r.Risk.Config.Long.Band == fixed("0.1") && r.Risk.VenueAvailable
	}
	r.source, r.syncSource = d, d
	r.inputs = r.snapshot(d.nextGeneration)
	g := hedge.NewGate(issuer, worker, r.writer)
	t.Cleanup(g.Revoke)
	checkLocal(t, g.Sync(t.Context(), d))
	w.bind(g, r.inputs, d, d.check, func(entity, key string, s ops.Signal) bool {
		if key != "sweep" || entity != issuer || s.Until.Sub(s.At) != 15*time.Second {
			t.Fatal("signal")
		}
		d.signal = s
		return true
	})
	d.history = nil
	return r, d
}
func (d *wheelDB) tick() { d.t.Helper(); checkLocal(d.t, d.w.tick(d.t.Context(), time.Time{})) }
func (d *wheelDB) halt() {
	d.control = hedge.Control{Entity: issuer, Revision: 2, ID: "stop", ChangedAt: time.Now().UTC(), Halted: true}
	checkLocal(d.t, d.w.gate.Sync(d.t.Context(), d))
}
func (d *wheelDB) note(expected wheelNote) {
	d.t.Helper()
	file := filepath.Join(d.w.root, "hedge.json")
	b, err := os.ReadFile(file)
	checkLocal(d.t, err)
	stat, err := os.Stat(file)
	checkLocal(d.t, err)
	writes := 0
	for _, e := range d.w.sim.Trace() {
		if e.Kind != "WRITE" {
			continue
		}
		writes++
		expected.WriteUs = e.At.UnixMicro()
		content := strings.Join([]string{e.Key.Venue, e.Key.Account, e.Key.Pair, e.Key.ClientID, string(e.Side), e.Quantity, e.Limit, strconv.FormatInt(expected.WriteUs, 10)}, "|")
		digest := sha256.Sum256([]byte(content))
		expected.WriteHash = hex.EncodeToString(digest[:])
	}
	if writes != expected.Writes {
		d.t.Fatal("wrong write count")
	}
	want, err := json.Marshal(expected)
	checkLocal(d.t, err)
	if stat.Mode().Perm() != 0600 || string(b) != string(want)+"\n" || expected != d.w.note {
		d.t.Fatal("incorrect evidence")
	}
}

func TestWheelIsolation(t *testing.T) {
	x := localExample(t)
	w, err := configureWheel(x, t.TempDir(), "", "")
	if err != nil || w != nil || x.approval.Limits[0].ShortBand != "0" {
		t.Fatal("implicit trading")
	}
	for _, mode := range []string{"auto ", "bogus", "AUTO", "lost", "partial", "auto"} {
		materials := ""
		if mode == "auto" || mode == "lost" || mode == "partial" {
			materials = "bound"
		}
		if v, err := configureWheel(x, t.TempDir(), mode, materials); v != nil || !errors.Is(err, errIsolation) {
			t.Fatal("not isolated")
		}
	}
	localHedge = "unknown"
	t.Cleanup(func() { localHedge = "" })
	if assemble(t.Context(), localSetup{}, localCluster{}, secret(), secret()) != errIsolation {
		t.Fatal("unknown option")
	}
	r, d := wheelTest(t, "auto")
	limit := r.approval.Limits[0]
	if limit.LongBand != "0.1" || limit.ShortBand != "0.1" || limit.ShortWaitMS != "8000" || limit.LongWaitMS != "8000" || limit.Minimum != "0.0001" || limit.MaxExcessMS != "10000" {
		t.Fatal("approval")
	}
	if _, _, ok := limit.Control(issuer, 1); !ok {
		t.Fatal("invalid risk policy")
	}
	active := localStore{postgres.New(&fakeDatabase{t: t})}
	called := false
	checkLocal(t, active.decide(t.Context(), func(f wheelFacts) error { called = f != nil; return nil }))
	if !called {
		t.Fatal("transaction")
	}
	jobs := r.jobs(func(ctx context.Context, _ time.Time) error { return d.w.gate.Sync(ctx, d) })
	if len(jobs) != 3 || jobs[0].period != 250*time.Millisecond || !jobs[0].monitor || jobs[1].period != 250*time.Millisecond || !jobs[1].monitor || jobs[2].period != time.Minute || !jobs[2].monitor {
		t.Fatal("ticker")
	}
	for _, job := range jobs {
		checkLocal(t, job.work(t.Context(), time.Now()))
	}
	if d.signal.State != "ONLINE" || d.signal.Pending || !reflect.DeepEqual(r.view(issuer).Live, r.inputs.Live) || r.view("other").Live != nil {
		t.Fatal("missing fresh feed")
	}
	d.note(wheelNote{Mode: "auto"})
	d.fail = "control"
	if !errors.Is(r.run(t.Context(), nil), errStep) {
		t.Fatal("started before successful heartbeat")
	}
}
