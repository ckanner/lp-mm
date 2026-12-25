//go:build simulation

package bootstrap

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Compare every simulated wire write with its committed authority, not
// just the resulting fills. Sends also counts duplicate calls to SendOnce.
func (d *wheelDB) writes(permits ...hedge.Permit) {
	d.t.Helper()
	trace := d.w.sim.Trace()
	stats := d.w.sim.Stats()
	seen := map[venue.Key]bool{}
	n := 0
	for _, e := range trace {
		if e.Kind != "WRITE" {
			continue
		}
		if n >= len(permits) || seen[e.Key] {
			d.t.Fatal("unexpected wire write")
		}
		p := permits[n]
		if e.Key != p.Order.Key || e.Side != p.Order.Side || e.Limit != p.Order.Limit.String() || e.Quantity != p.Order.Quantity.String() ||
			e.At.Before(p.Claimed) || !e.At.Before(p.Deadline) {
			d.t.Fatal("write outside authorization")
		}
		seen[e.Key] = true
		n++
	}
	if n != len(permits) || stats.Sends != n || stats.Writes != n {
		d.t.Fatal("wrong send count")
	}
}

func TestWheelContinuous(t *testing.T) {
	r, d := wheelTest(t, "auto")
	d.tick()
	w := d.w
	start := r.view(issuer)
	if start.Observations["USDT"].Inventory != fixed("200000") || start.Live[feed()] != 42 || len(w.book.Asks) != 3 {
		t.Fatal("initial wallet")
	}
	d.history = nil
	d.due()
	d.tick()
	if d.intent.Trigger != "sim-3-11" || r.view(issuer).Live != nil || !d.signal.Pending || d.signal.State != "UNKNOWN" {
		t.Fatal("reservation was not isolated")
	}
	if !slices.Equal(d.history, []string{"lease", "pending", "unsent", "due", "lock", "control", "reserve", "admit", "acquire", "enter", "depth"}) {
		t.Fatal("dispatch order", d.history)
	}
	d.note(wheelNote{Mode: "auto", Sends: 1, Writes: 1, Open: true, Pending: true})
	if w.book.Version != 2 || w.book.Session != 42 || len(w.book.Asks) != 2 || w.book.Asks[0].Price != fixed("70039.96") {
		t.Fatal("synthetic depth was reset")
	}
	d.btc, d.usdt = "2.05", "196500"
	d.tick()
	d.note(wheelNote{Mode: "auto", Sends: 1, Writes: 1, Lookups: 1, FillQueries: 1})
	snap := r.view(issuer)
	if snap.Observations["USDT"].Inventory != fixed("196500") || start.Observations["USDT"].Inventory != fixed("200000") ||
		!slices.Equal(d.expected, []int64{0, 0, 1, 1}) || d.stocks[2].Available != fixed("2.05") || d.prior.Filled != fixed("0.05") || len(d.prior.Fills) != 1 || d.signal.State != "ONLINE" {
		t.Fatal("wallet refresh")
	}
	if d.prior.Fills[0].TradeID != "sim-50-1-1" || d.prior.Fills[0].At.Before(d.permit.Claimed) {
		t.Fatal("old fill clock")
	}
	first := d.permit.Order.Key
	firstPermit := d.permit
	w.book.At = time.Now().Add(-5 * time.Second)
	d.tick()
	if w.book.Version != 3 || w.book.Asks[0].Price != fixed("70039.96") || d.stocks[4].Available != fixed("2.05") || d.stocks[5].Available != fixed("196500") {
		t.Fatal("refresh overwrote depth or wallet")
	}
	d.position.Revision++
	d.result.ID++
	d.due()
	d.tick()
	if d.intent.Trigger != "sim-4-11" || d.permit.Order.Key == first || d.permit.Order.Limit != fixed("70039.96") || w.book.Asks[0].Price != fixed("70079.96") {
		t.Fatal("second order reused first price")
	}
	secondPermit := d.permit
	d.btc, d.usdt = "2.1", "192998.002"
	d.tick()
	if d.prior.Fills[0].TradeID != "sim-50-2-1" || d.prior.Fills[0].At.Before(d.permit.Claimed) {
		t.Fatal("second fill clock")
	}
	d.position.ControlID++
	d.result.ID++
	d.nextQty, d.nextSide = "0.03", venue.Sell
	d.due()
	d.tick()
	if d.intent.Trigger != "sim-4-12" || d.permit.Order.Limit != fixed("69990") || w.book.Bids[0].Quantity != fixed("0.97") {
		t.Fatal("sell depth")
	}
	d.btc, d.usdt = "2.07", "195097.702"
	d.tick()
	d.note(wheelNote{Mode: "auto", Sends: 3, Writes: 3, Lookups: 3, FillQueries: 3})
	d.writes(firstPermit, secondPermit, d.permit)
	if d.stocks[8].Available != fixed("2.07") || d.stocks[9].Available != fixed("195097.702") {
		t.Fatal("sell proceeds")
	}
}

func TestWheelRecovery(t *testing.T) {
	for _, mode := range []string{"lost", "partial"} {
		t.Run(mode, func(t *testing.T) {
			r, d := wheelTest(t, mode)
			w := d.w
			first := w.task
			d.tick()
			d.due()
			d.tick()
			old := d.permit.Order.Key
			defer d.writes(d.permit)
			if w.book.Session != 43 || w.book.Version != 1 || w.view.Load() != nil || !d.open {
				t.Fatal("reconnect")
			}
			d.note(wheelNote{Mode: mode, Sends: 1, Writes: 1, Open: true, Pending: true, Reconnects: 1})
			if mode == "lost" {
				d.halt()
			}
			d.tick()
			if w.task == first || w.task.id != "wheel-2" || d.observed[0].Reason != hedge.Empty || d.observed[0].Delay != 4*time.Second || d.observed[0].Escalated {
				t.Fatal("missing rebuild")
			}
			d.note(wheelNote{Mode: mode, Sends: 1, Writes: 1, Lookups: 1, Empty: 1, Open: true, Pending: true, Reconnects: 1, Rebuilds: 1})
			if mode == "partial" {
				d.halt()
			}
			d.noLease = true
			w.book.At = time.Now().Add(-6 * time.Second)
			d.due()
			d.history = nil
			d.tick()
			if !slices.Equal(d.history, []string{"lease", "pending", "depth"}) || !d.signal.Pending || d.signal.State != "UNKNOWN" || len(d.stocks) != 2 ||
				r.view(issuer).Live != nil || d.w.book.Session != 43 || d.w.book.Version != 2 {
				t.Fatal("backoff allowed work", d.history)
			}
			d.noLease = false
			d.dueList = nil
			d.btc, d.usdt = "2.05", "196500"
			d.tick()
			if !slices.Equal(d.workers, []string{"wheel-1", "wheel-2"}) || d.observed[1].Delay != 8*time.Second || d.observed[1].Escalated || len(d.prior.Fills) != 1 || d.prior.Fills[0].Key != old {
				t.Fatal("wrong original order")
			}
			if mode == "lost" {
				d.note(wheelNote{Mode: mode, Sends: 1, Writes: 1, Lookups: 2, FillQueries: 1, Empty: 1, Reconnects: 1, Rebuilds: 1})
				if d.prior.State != venue.Filled || d.prior.Filled != fixed("0.05") || w.book.Asks[0].Price != fixed("70039.96") || r.view(issuer).Live[feed()] != 43 {
					t.Fatal("lost execution")
				}
				return
			}
			for _, delay := range []time.Duration{16 * time.Second, 30 * time.Second, 30 * time.Second} {
				d.tick()
				last := d.observed[len(d.observed)-1]
				if !last.Escalated || last.Delay != delay || last.Reason != hedge.Received || last.Evidence.Order.Key != old {
					t.Fatal("manual/continued query")
				}
			}
			d.note(wheelNote{Mode: mode, Sends: 1, Writes: 1, Lookups: 5, FillQueries: 4, Empty: 1, Reconnects: 1, Rebuilds: 1, Open: true, Pending: true})
			if d.prior.State != venue.Partial || d.prior.Filled != fixed("0.02") || len(d.prior.Fills) != 1 || len(d.stocks) != 2 || w.book.Asks[0].Quantity != fixed("0.03") || !d.signal.Pending {
				t.Fatal("partial reset")
			}
			wallets, err := w.sim.Balances(t.Context())
			checkLocal(t, err)
			if !slices.Equal(wallets, []venue.Balance{{Asset: "BTC", Available: fixed("2.02")}, {Asset: "USDT", Available: fixed("196500"), Frozen: fixed("2100")}}) {
				t.Fatal("wallet hold")
			}
			if !errors.Is(w.inventory(t.Context()), errIsolation) || w.view.Load() != nil || len(d.stocks) != 2 {
				t.Fatal("frozen funds counted twice")
			}
			for _, ev := range w.sim.Trace() {
				switch ev.Kind {
				case "WRITE", "FILL", "LOOKUP", "EMPTY", "FILLS":
					if ev.Key != old {
						t.Fatal("changed key")
					}
				}
			}
		})
	}
}

func TestWheelExpiredPermit(t *testing.T) {
	_, d := wheelTest(t, "auto")
	d.tick()
	d.fail = "expired"
	d.due()
	d.tick()
	if !d.open || !slices.Contains(d.history, "enter") || d.permit.Deadline.After(time.Now()) {
		t.Fatal("expected an expired committed claim")
	}
	d.fail = ""
	d.tick()
	d.tick()
	d.writes()
	d.note(wheelNote{Mode: "auto", Open: true, Pending: true, Lookups: 2, Empty: 2, Rebuilds: 1})
	for _, o := range d.observed {
		if o.Reason != hedge.Empty || o.Evidence.Order != d.permit.Order {
			d.t.Fatal("queried wrong original order")
		}
	}
}

func TestWheelUnknownAfterCommit(t *testing.T) {
	_, d := wheelTest(t, "auto")
	d.tick()
	d.finalErr = venue.ErrUnavailable
	d.due()
	d.tick()
	d.note(wheelNote{Mode: "auto", Open: true, Pending: true})
	if !d.open || slices.Contains(d.history, "withdraw") {
		t.Fatal("committed qualification released")
	}
	d.tick()
	d.tick()
	d.tick()
	d.note(wheelNote{Mode: "auto", Open: true, Pending: true, Lookups: 3, Empty: 3, Rebuilds: 1})
	if d.prior.Filled.Sign() != 0 || !d.observed[2].Escalated || len(d.stocks) != 2 || d.w.view.Load() != nil {
		t.Fatal("unknown released")
	}
}

func TestWheelDepthExhausted(t *testing.T) {
	_, d := wheelTest(t, "auto")
	d.tick()
	d.nextQty, d.nextSide = "1", venue.Sell
	d.due()
	d.tick()
	if !d.w.stopped || !slices.Contains(d.history, "close") || !d.open {
		t.Fatal("missing bid was replenished")
	}
	d.btc, d.usdt = "1", "269990"
	d.tick()
	d.due()
	d.tick()
	if d.open || !d.signal.Pending || d.w.snapshot().Live != nil || len(d.stocks) != 4 || d.stocks[2].Available != fixed("1") || d.stocks[3].Available != fixed("269990") {
		t.Fatal("terminal wallet unavailable")
	}
	d.note(wheelNote{Mode: "auto", Sends: 1, Writes: 1, Lookups: 1, FillQueries: 1})
}

func TestWheelNoReplacement(t *testing.T) {
	_, d := wheelTest(t, "auto")
	cfg := newLocalWire().cfg
	cfg.Start, cfg.Now, cfg.Mode, cfg.EmptyLookups = time.Now(), time.Now, simvenue.Reject, 0
	var err error
	d.w.sim, err = simvenue.New(cfg)
	checkLocal(t, err)
	d.tick()
	d.due()
	d.tick()
	d.tick()
	d.due()
	d.tick()
	if !d.w.stopped || d.w.view.Load() != nil || d.prior.State != venue.Rejected || !d.signal.Pending {
		t.Fatal("unconfirmed retry")
	}
	d.note(wheelNote{Mode: "auto", Sends: 1, Writes: 1, Lookups: 1, FillQueries: 1})
}

func TestWheelSnapshotRace(t *testing.T) {
	_, d := wheelTest(t, "auto")
	d.tick()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			v := d.w.snapshot()
			if v.Live != nil && (v.Live[feed()] != 42 || v.Observations["USDT"].Inventory != fixed("200000")) {
				t.Error("torn snapshot")
				return
			}
		}
	}()
	for range 5 {
		d.w.book.At = time.Time{}
		d.tick()
	}
	if err := d.w.heartbeat(t.Context(), time.Time{}, func(context.Context, time.Time) error { return errStep }); !errors.Is(err, errStep) {
		t.Fatal("heartbeat")
	}
	if d.w.snapshot().Live != nil {
		t.Fatal("lost")
	}
	d.due()
	d.tick()
	if d.signal.State != "DISCONNECTED" || d.w.sim.Stats().Sends != 0 {
		t.Fatal("lost gate ignored")
	}
	cancel()
	<-done
}

func TestWheelEvidenceErrors(t *testing.T) {
	_, d := wheelTest(t, "auto")
	w := d.w
	d.tick()
	d.tick()
	if err := os.RemoveAll(w.root); err != nil {
		t.Fatal(err)
	}
	w.note.Rebuilds++
	if w.record() == nil || w.saved == w.note {
		t.Fatal("missing directory")
	}
}

func TestWheelPartialGrid(t *testing.T) {
	_, d := wheelTest(t, "partial")
	d.nextQty = "0.01000001"
	d.tick()
	d.due()
	d.tick()
	defer d.writes(d.permit)
	d.tick()
	d.tick()
	if d.prior.Filled != fixed("0.004") || len(d.prior.Fills) != 1 || d.prior.State != venue.Partial || !d.open {
		t.Fatal("off-grid partial fill or untracked remainder")
	}
}
