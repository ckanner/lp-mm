package bootstrap

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func (d *wheelDB) refused(err error) {
	d.t.Helper()
	if got := d.w.tick(d.t.Context(), time.Time{}); !errors.Is(got, err) || d.w.snapshot().Live != nil || d.signal.State != "DISCONNECTED" || d.signal.Pending {
		d.t.Fatal("unconfirmed operation presented as available", got, d.signal)
	}
}

func TestWheelFailures(t *testing.T) {
	for _, fault := range []string{"lease", "pending", "unsent", "due", "ledger", "depth", "lock", "control", "reserve", "commit"} {
		t.Run(fault, func(t *testing.T) {
			_, d := wheelTest(t, "auto")
			d.due()
			d.fail = fault
			if fault == "commit" {
				d.refused(postgres.ErrCommitUnknown)
			} else {
				d.refused(errStep)
			}
			if d.w.sim.Stats().Sends != 0 || slices.Contains(d.history, "withdraw") {
				t.Fatal("transmitted after failed statement")
			}
		})
	}
	_, d := wheelTest(t, "auto")
	d.btc = "1.99"
	d.refused(errIsolation)
	if len(d.stocks) != 0 || d.w.stockRevision != 0 {
		t.Fatal("credited unbooked balance")
	}
	d.btc = "2"
	d.failAt = 2
	d.refused(errStep)
	if d.w.stockRevision != 0 {
		t.Fatal("partial stock committed")
	}
	d.failAt = 0
	d.tick()
	if d.w.stockRevision != 1 || len(d.stocks) != 4 || !slices.Equal(d.expected, []int64{0, 0, 0, 0}) {
		t.Fatal("CAS failed")
	}
	d.w.reopen = true
	d.fail = "open"
	d.refused(errStep)
	if !d.w.reopen {
		t.Fatal("lost reconnect")
	}
	d.fail = ""
	d.tick()
	if d.w.book.Session != 44 {
		t.Fatal("revived old generation")
	}
	d.due()
	d.nextQty, d.nextSide = "1", venue.Sell
	d.fail = "close"
	d.refused(errStep)
	if !d.open || d.w.sim.Stats().Writes != 1 {
		t.Fatal("missing post-send queue")
	}
	d.fail = "finish"
	d.refused(errStep)
	if slices.Contains(d.history, "withdraw") {
		t.Fatal("cannot withdraw uncertain claim")
	}
}

func TestWheelWalletBounds(t *testing.T) {
	for _, invalid := range [][]venue.Balance{
		nil,
		{{Asset: "USDT"}, {Asset: "BTC"}},
		{{Asset: "BTC", Available: fixed("2").Neg()}, {Asset: "USDT"}},
		{{Asset: "BTC", Frozen: fixed("1")}, {Asset: "USDT"}},
	} {
		if _, err := wheelWallet(invalid); !errors.Is(err, errIsolation) {
			t.Fatal("invalid wallet")
		}
	}
	_, d := wheelTest(t, "auto")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(d.w.market(ctx), context.Canceled) || !errors.Is(d.w.inventory(ctx), context.Canceled) {
		t.Fatal("renewed canceled observation")
	}
	if len(d.books)+len(d.stocks) != 0 {
		t.Fatal("canceled observation leaked")
	}
	if err := os.Mkdir(filepath.Join(d.w.root, "hedge.json"), 0700); err != nil {
		t.Fatal(err)
	}
	if d.w.record() == nil || d.w.saved.Mode != "" {
		t.Fatal("claimed to have persisted failed stats")
	}
	files, err := os.ReadDir(d.w.root)
	checkLocal(t, err)
	if len(files) != 1 {
		t.Fatal("leaked temporary data")
	}
}

func TestWheelSameIntent(t *testing.T) {
	_, d := wheelTest(t, "auto")
	d.tick()
	d.due()
	d.fail = "commit"
	d.refused(postgres.ErrCommitUnknown)
	d.fail = ""
	old := d.intent
	d.history = nil
	d.claimErr = venue.ErrUnavailable
	d.tick()
	if !slices.Equal(d.history, []string{"lease", "pending", "unsent", "admit", "acquire", "control", "admit"}) || d.w.task.retry.IsZero() || !d.signal.Pending || len(d.queue) != 1 {
		t.Fatal("rate limit discarded original", d.history)
	}
	d.history = nil
	d.w.task.retry = time.Now().Add(time.Minute)
	d.tick()
	if !slices.Equal(d.history, []string{"lease", "pending", "unsent"}) {
		t.Fatal("ignored send delay")
	}
	d.claimErr = nil
	d.w.task.retry = time.Time{}
	d.tick()
	if d.permit.Order.Key.ClientID != old.ClientID() || slices.Contains(d.history, "reserve") {
		t.Fatal("recreated plan")
	}
	d.note(wheelNote{Mode: "auto", Sends: 1, Writes: 1, Open: true, Pending: true})
}

func TestWheelObsoleteHold(t *testing.T) {
	for _, reason := range []string{"changed", "halted", "other-writer", "control-fault", "unknown", "withdraw-fault"} {
		t.Run(reason, func(t *testing.T) {
			_, d := wheelTest(t, "auto")
			d.tick()
			d.due()
			d.result.Replay = true
			d.tick()
			d.note(wheelNote{Mode: "auto"})
			if d.w.view.Load() != nil || !d.signal.Pending || len(d.queue) != 1 || slices.Contains(d.history, "acquire") {
				t.Fatal("replay transmitted")
			}
			d.history = nil
			d.checkErr = venue.ErrUnavailable
			switch reason {
			case "halted":
				d.halt()
			case "other-writer":
				d.control.Writer = "different"
				d.control.Revision++
				checkLocal(t, d.w.gate.Sync(t.Context(), d))
			case "control-fault":
				d.fail = "control"
			case "unknown":
				d.checkErr = errStep
			case "withdraw-fault":
				d.fail = "withdraw"
			}
			switch reason {
			case "changed", "halted", "other-writer":
				d.tick()
				if len(d.queue) != 0 || !slices.Contains(d.history, "withdraw") || d.w.note.Open || d.w.note.Pending {
					t.Fatal("stale plan not withdrawn")
				}
			default:
				d.refused(errStep)
				if reason != "withdraw-fault" && slices.Contains(d.history, "withdraw") {
					t.Fatal("withdrew without proof")
				}
			}
			if d.w.sim.Stats().Sends != 0 || slices.Contains(d.history, "acquire") {
				t.Fatal("reused stale plan")
			}
		})
	}
}

func TestWheelAuthority(t *testing.T) {
	for _, key := range []venue.Key{
		{Venue: "alpha", Account: "other", Pair: symbol},
		{Venue: "other", Account: "demo", Pair: symbol},
		{Venue: "alpha", Account: "demo", Pair: "BTC/USD"},
	} {
		_, d := wheelTest(t, "auto")
		if _, lookup, err := d.w.task.recovery.Resolve(key); !errors.Is(err, venue.ErrConflict) || lookup != nil {
			t.Fatal("foreign lookup")
		}
	}
	_, d := wheelTest(t, "auto")
	_, lookup, err := d.w.task.recovery.Resolve(venue.Key{Venue: "alpha", Account: "demo", Pair: symbol})
	checkLocal(t, err)
	if _, ok := lookup.(venue.Sender); ok {
		t.Fatal("reader has submit capability")
	}
	for _, change := range []func(*hedge.Control){
		func(c *hedge.Control) { c.Halted = true }, func(c *hedge.Control) { c.Revision++ },
		func(c *hedge.Control) { c.Writer = "other" }, func(c *hedge.Control) { c.Entity = "other" },
	} {
		c := d.control
		change(&c)
		if d.w.authorized(c) {
			t.Fatal("writer scope")
		}
	}
	d.tick()
	d.due()
	d.halt()
	d.history = nil
	d.tick()
	if slices.Contains(d.history, "reserve") || !d.signal.Pending || d.w.task.retry.IsZero() {
		t.Fatal("reservation while stopped")
	}
	d.w.route.Ends = time.Now().Add(-time.Second)
	d.tick()
	if d.w.snapshot().Live != nil || d.signal.State != "DISCONNECTED" {
		t.Fatal("renewed expired approval")
	}
}

func TestWheelScope(t *testing.T) {
	other := risk.Key{Entity: issuer, Instrument: "BTC/USD"}
	for _, wrong := range []string{"unsent scope", "unsent count", "late", "due scope", "due count"} {
		t.Run(wrong, func(t *testing.T) {
			_, d := wheelTest(t, "auto")
			d.due()
			switch wrong {
			case "unsent scope":
				d.queue = []hedge.Unsent{{Intent: hedge.Intent{Key: other, Trigger: "orig"}}}
			case "unsent count":
				d.queue = []hedge.Unsent{{Intent: hedge.Intent{Key: wheelKey()}}, {}}
			case "late":
				d.dueList[0].At = time.Now().Add(time.Minute)
			case "due scope":
				d.dueList[0].Key = other
			case "due count":
				d.dueList = append(d.dueList, d.dueList[0])
			}
			d.refused(errIsolation)
			if slices.Contains(d.history, "reserve") || slices.Contains(d.history, "acquire") {
				t.Fatal("outsider")
			}
		})
	}
}

func TestWheelNoPlan(t *testing.T) {
	for _, why := range []string{"flat", "wait", "alarm", "overdue", "no-route"} {
		t.Run(why, func(t *testing.T) {
			_, d := wheelTest(t, "auto")
			d.tick()
			old := d.w.view.Load()
			d.result.ID = 0
			d.due()
			switch why {
			case "wait":
				d.result.Decision.DueAt = time.Now().Add(time.Minute)
			case "alarm":
				d.result.Decision.Alarm = true
			case "overdue":
				d.result.Decision.DueAt = time.Now().Add(-time.Minute)
			case "no-route":
				d.result.Reason = "NO_EXECUTABLE_ROUTE"
			}
			d.tick()
			blocked := why != "flat" && why != "wait"
			if d.signal.Pending != blocked || blocked == d.w.task.retry.IsZero() || !slices.Contains(d.history, "reserve") || d.w.view.Load() != old || d.w.sim.Stats().Sends != 0 {
				t.Fatal("wrong zero plan")
			}
		})
	}
}

func TestWheelPriceCommitUncertain(t *testing.T) {
	_, d := wheelTest(t, "auto")
	d.tick()
	d.due()
	d.fail = "depth"
	d.refused(errStep)
	if !d.w.reopen || !d.w.book.At.IsZero() || !d.open || d.w.sim.Stats().Writes != 1 {
		t.Fatal("old book retained")
	}
	d.fail = ""
	d.btc, d.usdt = "2.05", "196500"
	d.tick()
	if d.w.book.Session != 43 || d.w.book.Version != 1 || d.w.book.Asks[0].Price != fixed("70039.96") || d.w.snapshot().Live[feed()] != 43 || d.w.snapshot().Observations["USDT"].Inventory != fixed("196500") {
		t.Fatal("restored spent liquidity")
	}
	d.note(wheelNote{Mode: "auto", Sends: 1, Writes: 1, Lookups: 1, FillQueries: 1})
}

func TestWheelExpiredUnsent(t *testing.T) {
	for _, asset := range []bool{false, true} {
		_, d := wheelTest(t, "auto")
		d.tick()
		d.due()
		d.result.Replay = true
		d.tick()
		if asset {
			d.w.stockUntil = time.Now().Add(-time.Second)
		} else {
			d.w.route.Ends = time.Now().Add(-time.Second)
		}
		d.history = nil
		d.tick()
		if !slices.Equal(d.history, []string{"lease", "pending", "unsent", "withdraw"}) || d.w.note.Pending || d.open || d.w.sim.Stats().Sends != 0 {
			t.Fatal("expired hold authorized")
		}
	}
}

func TestWheelLostControlReads(t *testing.T) {
	_, d := wheelTest(t, "lost")
	d.tick()
	d.due()
	d.tick()
	if d.w.heartbeat(t.Context(), time.Time{}, func(context.Context, time.Time) error { return errStep }) == nil {
		t.Fatal("control loss hidden")
	}
	d.tick()
	d.btc, d.usdt = "2.05", "196500"
	d.tick()
	d.note(wheelNote{Mode: "lost", Sends: 1, Writes: 1, Lookups: 2, FillQueries: 1, Empty: 1, Reconnects: 1, Rebuilds: 1})
	if len(d.stocks) != 4 || d.w.snapshot().Live != nil || d.signal.State != "DISCONNECTED" {
		t.Fatal("writer loss prevented recovery")
	}
	checkLocal(t, d.w.gate.Sync(t.Context(), d))
	sender := d.w.gate.Bind(d.check, func(context.Context, hedge.Intent) (hedge.Permit, error) { return hedge.Permit{}, nil }, d.w.sim, time.Now)
	if _, err := sender.Claim(t.Context(), d.intent); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal("revoked gate regained write permission")
	}
	d.due()
	d.tick()
	if d.w.sim.Stats().Sends != 1 || d.signal.State != "DISCONNECTED" {
		t.Fatal("old writer restored")
	}
}

func TestWheelStatistics(t *testing.T) {
	_, d := wheelTest(t, "auto")
	_, err := d.w.sim.SendOnce(t.Context(), venue.Order{})
	if !errors.Is(err, venue.ErrInvalid) {
		t.Fatal("invalid test order")
	}
	checkLocal(t, d.w.record())
	b, err := os.ReadFile(filepath.Join(d.w.root, "hedge.json"))
	checkLocal(t, err)
	if string(b) != `{"writeUs":0,"writeHash":"","mode":"auto","sends":1,"writes":0,"lookups":0,"fillQueries":0,"empty":0,"reconnects":0,"rebuilds":0,"open":false,"pending":false}`+"\n" {
		t.Fatal("submission attempt/wire counters or fixed schema changed")
	}
}

func TestWheelClaimCommitUnknown(t *testing.T) {
	_, d := wheelTest(t, "auto")
	d.tick()
	d.due()
	d.fail = "claim-commit"
	d.refused(postgres.ErrCommitUnknown)
	if !d.open || len(d.queue) != 0 || d.w.sim.Stats().Sends != 0 {
		t.Fatal("unconfirmed acquisition was reused")
	}
	d.fail = ""
	d.history = nil
	d.tick()
	d.tick()
	if !slices.Equal(d.history, []string{"lease", "finish", "pending", "lease", "finish", "pending"}) {
		t.Fatal("expected only original-ID queries")
	}
	d.note(wheelNote{Mode: "auto", Open: true, Pending: true, Empty: 2, Lookups: 2, Rebuilds: 1})
}

func TestWheelCancelKeepsFill(t *testing.T) {
	_, d := wheelTest(t, "auto")
	d.tick()
	// Force the response to model a limit IOC facing less depth at
	// execution. The simulator keeps the first 0.05 and cancels 0.03.
	d.nextQty = "0.08"
	d.due()
	d.tick()
	d.btc, d.usdt = "2.05", "196500"
	d.tick()
	d.due()
	d.tick()
	if !d.w.stopped || d.prior.State != venue.Canceled || d.prior.Filled != fixed("0.05") || d.w.view.Load() != nil || len(d.stocks) != 4 || d.stocks[2].Available != fixed("2.05") {
		t.Fatal("cancel erased fill or enabled replacement")
	}
	d.note(wheelNote{Mode: "auto", Sends: 1, Writes: 1, Lookups: 1, FillQueries: 1})
}

type wheelClockCheck struct {
	*wheelDB
	sampled time.Time
}

func (d *wheelClockCheck) PublishBook(_ context.Context, b market.Snapshot) error {
	d.sampled = b.At
	return market.ErrStale
}

func TestWheelMarketEventClock(t *testing.T) {
	_, d := wheelTest(t, "auto")
	cfg := newLocalWire().cfg
	cfg.Start, cfg.Now = time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond), time.Now
	sim, err := simvenue.New(cfg)
	checkLocal(t, err)
	store := &wheelClockCheck{wheelDB: d}
	d.w.db, d.w.sim = store, sim
	d.refused(market.ErrStale)
	if !store.sampled.Equal(cfg.Start) || !d.w.reopen || len(d.stocks) != 0 {
		t.Fatal("backdated future depth or admitted stock refresh")
	}
}
