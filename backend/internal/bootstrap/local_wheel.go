package bootstrap

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

// Empty in ordinary builds and in the default read-only demo. The private
// launcher binds one scenario to one binary. No runtime venue selection.
var localHedge string

const wheelStep = "0.00000001"

type wheelFacts interface {
	LockPosition(context.Context, risk.Key) (risk.Position, error)
	ReserveHedge(context.Context, postgres.HedgeRequest) (postgres.HedgeResult, error)
	ExecutionState(context.Context, string) (hedge.Control, error)
	WithdrawHedge(context.Context, hedge.Intent, string, string) (postgres.Result, error)
}

type wheelStore interface {
	localSource
	hedge.ProbeStore
	ExecutionState(context.Context, string) (hedge.Control, error)
	HasOpenProbes(context.Context, string) (bool, error)
	ConfirmStockPair(context.Context, [2]postgres.Stock, int64) (bool, error)
	CloseFeed(context.Context, market.Source, int64) error
	AcquireHedge(context.Context, postgres.HedgeRequest) (hedge.Permit, error)
	decide(context.Context, func(wheelFacts) error) error
}

func (s localStore) decide(ctx context.Context, run func(wheelFacts) error) error {
	return s.WithinFacts(ctx, func(f *postgres.Facts) error { return run(f) })
}

// The site owns the one simulation, its primary session and the writer.
// The sweep worker can be discarded without recreating any of these.
// Only the worker mutates the wheel. Request handlers read immutable views.
type localWheel struct {
	root, writer                string
	sim                         *simvenue.Simulator
	route                       spot.Route
	db                          wheelStore
	gate                        *hedge.Gate
	check                       hedge.CheckWrite
	observe                     func(string, string, ops.Signal) bool
	base                        desk.Inputs
	view                        atomic.Pointer[desk.Inputs]
	lost                        atomic.Bool
	book                        market.Snapshot
	stockRevision               int64
	stockAttempt                *[2]postgres.Stock
	stockUntil                  time.Time
	reopen, stopped, checkStock bool
	task                        *wheelSweep
	note, saved                 wheelNote
}

func configureWheel(x *localScenario, root, mode, materials string) (*localWheel, error) {
	if mode == "" {
		return nil, nil
	}
	if materials != "" {
		return nil, errIsolation
	}
	cfg := newLocalWire().cfg
	switch mode {
	case "auto":
		cfg.Mode, cfg.EmptyLookups = simvenue.Match, 0
	case "lost":
		cfg.Mode = simvenue.LostReply
	case "partial":
		// The manual rehearsal also uses a disconnect after 40%.
	default:
		return nil, errIsolation
	}
	cfg.FillStep = fixed(wheelStep)
	cfg.Seed, cfg.Start, cfg.Now = 50, time.Now(), time.Now
	limit := &x.approval.Limits[0]
	limit.LongBand, limit.ShortBand = "0.1", "0.1"
	limit.LongWaitMS, limit.ShortWaitMS = "8000", "8000"
	sim, err := simvenue.New(cfg)
	return &localWheel{sim: sim, writer: x.writer, root: root, note: wheelNote{Mode: mode}}, err
}

func (w *localWheel) bind(gate *hedge.Gate, inputs desk.Inputs, db wheelStore, check hedge.CheckWrite, observe func(string, string, ops.Signal) bool) {
	w.gate, w.base, w.db, w.check, w.observe = gate, inputs, db, check, observe
	w.book.Session = inputs.Live[feed()]
	c := inputs.Controls[symbol]
	w.route = spot.Route{
		Venue: "alpha", Account: "demo", Enabled: true, AuthoritativeHistory: true,
		Starts: c.At, Ends: c.Until, MaxAge: time.Minute, Now: time.Now,
		Rules: spot.Rules{
			Pair: symbol, MinNotional: fixed("1"),
			Quantity: spot.Grid{Min: fixed("0.0001"), Max: fixed("2"), Step: fixed(wheelStep)},
			Price:    spot.Grid{Min: fixed("0.01"), Max: fixed("1000000"), Step: fixed("0.01")},
		},
	}
	w.task = w.newSweep()
}

// Never pair a refreshed stock with the old feed generation. Once frozen,
// new quotes have neither a feed nor an inventory assertion. Original-ID
// order reads and idempotent replies remain available.
func (w *localWheel) snapshot() desk.Inputs {
	if in := w.view.Load(); in != nil && !w.lost.Load() {
		return *in
	}
	return desk.Inputs{}
}

func (w *localWheel) heartbeat(ctx context.Context, at time.Time, beat func(context.Context, time.Time) error) error {
	err := beat(ctx, at)
	if err != nil {
		// This incarnation can keep reading outstanding orders, but cannot
		// re-authorize a previous writer, including after an ACK failure.
		w.lost.Store(true)
		w.gate.Revoke()
	}
	return err
}

// A single serial pass never waits for the next due item. Use a separate
// ticker and pool for the execution heartbeat, including while this blocks.
func (w *localWheel) tick(ctx context.Context, _ time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	at := time.Now().UTC().Truncate(time.Microsecond)
	pending, err := w.task.step(ctx, at)
	if err == nil {
		err = w.record()
	}
	signal := ops.Signal{At: at, Until: at.Add(15 * time.Second), State: "ONLINE"}
	if err != nil || w.lost.Load() || !at.Before(w.route.Ends) {
		signal.State = "DISCONNECTED"
		w.view.Store(nil)
	} else if pending || w.note.Pending || w.stopped {
		signal.State, signal.Pending = "UNKNOWN", true
	}
	w.observe(issuer, "sweep", signal)
	return err
}

type wheelNote struct {
	WriteUs     int64  `json:"writeUs"`
	WriteHash   string `json:"writeHash"`
	Mode        string `json:"mode"`
	Sends       int    `json:"sends"`
	Writes      int    `json:"writes"`
	Lookups     int    `json:"lookups"`
	FillQueries int    `json:"fillQueries"`
	Empty       int    `json:"empty"`
	Reconnects  int    `json:"reconnects"`
	Rebuilds    int    `json:"rebuilds"`
	Open        bool   `json:"open"`
	Pending     bool   `json:"pending"`
}

// Publish the actual last wire time and a digest, never any plain IDs.
// Readers see either the complete previous or the complete new cut.
func (w *localWheel) record() error {
	s := w.sim.Stats()
	if s.Writes != w.note.Writes {
		v := w.sim.LastWrite()
		w.note.WriteUs = v.At.UnixMicro()
		data := fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%d", v.Key.Venue, v.Key.Account, v.Key.Pair, v.Key.ClientID, v.Side, v.Quantity, v.Limit, w.note.WriteUs)
		w.note.WriteHash = fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
	}
	w.note.Sends, w.note.Writes, w.note.Lookups, w.note.FillQueries = s.Sends, s.Writes, s.Lookups, s.FillQueries
	if w.note == w.saved {
		return nil
	}
	f, err := os.CreateTemp(w.root, ".hedge-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if err = errors.Join(json.NewEncoder(f).Encode(w.note), f.Close()); err == nil {
		err = os.Rename(f.Name(), filepath.Join(w.root, "hedge.json"))
	}
	if err == nil {
		w.saved = w.note
	}
	return err
}
