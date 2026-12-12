//go:build integration

package integration

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func dispatchSchema(t *testing.T) (*database, string) {
	d, _ := planningSchema(t)
	up, down := extendSchema(t, d, "00010_hedge_execution")
	requireOK(t, d.migrate(t.Context(), down))
	expect(t, d.b, "to_regclass('hedge_dispatches') IS NULL AND to_regclass('hedge_plans') IS NOT NULL")
	requireOK(t, d.migrate(t.Context(), up))
	feeUp, feeDown := extendSchema(t, d, "00018_spot_fees")
	requireOK(t, d.migrate(t.Context(), feeDown))
	requireOK(t, d.migrate(t.Context(), feeUp))
	return d, down
}

func hedgeSimulator(t *testing.T, mode simvenue.Mode) *simvenue.Simulator {
	cfg := simvenue.Fixture(21)
	cfg.Venue, cfg.Account, cfg.Mode = "alpha", "demo", mode
	cfg.Start = time.Now().UTC().Truncate(time.Microsecond)
	cfg.Book.Bids = []venue.Level{{Price: units(t, "99.9"), Quantity: units(t, "1")}}
	cfg.Book.Asks = []venue.Level{{Price: units(t, "100.1"), Quantity: units(t, "1")}}
	s, err := simvenue.New(cfg)
	requireOK(t, err)
	return s
}

func dispatchFixture(c *pgx.Conn, r postgres.HedgeRequest, s venue.Sender) hedge.Dispatcher {
	return hedge.Dispatcher{Claim: func(ctx context.Context, i hedge.Intent) (hedge.Permit, error) {
		r.Intent = i
		return postgres.New(c).AcquireHedge(ctx, r)
	}, Enter: func(ctx context.Context, _ hedge.Permit) (context.Context, func(), error) { return ctx, func() {}, nil }, Sender: s, Now: time.Now}
}

func withdrawHedge(r postgres.HedgeRequest) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.WithdrawHedge(ctx, r.Intent, "operator", "STALE")
	}
}

func TestHedgeDispatchQuota(t *testing.T) {
	d, down := dispatchSchema(t)
	ctx := t.Context()
	stockFixture(t, d, "100")
	eth := risk.Key{Entity: btcRisk.Entity, Instrument: "ETH/USDT"}
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	hedgePosition(t, d, eth, 2, "-0.3")
	a, b := hedgeRequest(t, d, btcRisk), hedgeRequest(t, d, eth)
	a.Routes[0].SendInterval = time.Minute
	var result postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(a, &result)).check(t, nil, false)
	apply(ctx, d.b, reserveHedge(b, &result)).check(t, nil, false)
	s := hedgeSimulator(t, simvenue.LostReply)
	send := dispatchFixture(d.a, a, s)
	if _, err := send.Dispatch(ctx, a.Intent); !errors.Is(err, venue.ErrUnknown) {
		t.Fatal(err)
	}
	assertPending(t, d.b, btcRisk, "0.2", "0")
	if s.Stats().Writes != 1 {
		t.Fatal(s.Stats())
	}
	if _, err := send.Dispatch(ctx, a.Intent); !errors.Is(err, postgres.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := postgres.New(d.b).AcquireHedge(ctx, b); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	apply(ctx, d.a, withdrawHedge(a)).check(t, postgres.ErrConflict, false)
	if s.Stats().Sends != 1 {
		t.Fatal(s.Stats())
	}
	expect(t, d.b, `(SELECT count(*)=1 FROM venue_orders) AND (SELECT count(*)=1 FROM hedge_dispatches)
 AND (SELECT next_us-claimed_us=60000000 FROM hedge_dispatches)
 AND (SELECT sum(held)=40.08004 FROM hedge_holds)`)
	code(t, d.migrate(ctx, down), "LP007")
	t.Log("one write with lost reply, second order on same account quota-blocked; both holds preserved")
}

func TestHedgeStaleBeforeWrite(t *testing.T) {
	d, _ := dispatchSchema(t)
	ctx := t.Context()
	stockFixture(t, d, "100")
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	r := hedgeRequest(t, d, btcRisk)
	var result postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(r, &result)).check(t, nil, false)
	s := hedgeSimulator(t, simvenue.Match)
	send := dispatchFixture(d.b, r, s)
	hedgeBook(t, d, btcRisk, 1, 2, "100.2")
	if _, err := send.Dispatch(ctx, r.Intent); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	hedgeBook(t, d, btcRisk, 1, 3, "100")
	hedgePosition(t, d, btcRisk, 2, "0.7")
	if _, err := send.Dispatch(ctx, r.Intent); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal(err)
	}
	apply(ctx, d.a, withdrawHedge(r)).check(t, nil, false)
	apply(ctx, d.a, withdrawHedge(r)).check(t, nil, true)
	if _, err := send.Dispatch(ctx, r.Intent); !errors.Is(err, postgres.ErrConflict) || s.Stats().Sends != 0 {
		t.Fatal(s.Stats(), err)
	}
	assertPending(t, d.b, btcRisk, "0", "0")
	expect(t, d.b, "NOT EXISTS(SELECT FROM venue_orders) AND NOT EXISTS(SELECT FROM hedge_send_slots) AND (SELECT sum(held)=0 FROM hedge_holds)")
}

func TestHedgeConcurrentSend(t *testing.T) {
	d, _ := dispatchSchema(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	stockFixture(t, d, "100")
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	r := hedgeRequest(t, d, btcRisk)
	var result postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(r, &result)).check(t, nil, false)
	s := hedgeSimulator(t, simvenue.Match)
	third := connect(t, d.cfg)
	stop, err := third.Begin(ctx)
	requireOK(t, err)
	defer func() { _ = stop.Rollback(ctx) }()
	_, err = stop.Exec(ctx, "SELECT id FROM hedge_plans FOR UPDATE")
	requireOK(t, err)
	results := make(chan error, 2)
	pidA, pidB := int32(d.a.PgConn().PID()), int32(d.b.PgConn().PID())
	for _, c := range []*pgx.Conn{d.a, d.b} {
		go func() { _, e := dispatchFixture(c, r, s).Dispatch(ctx, r.Intent); results <- e }()
	}
	for {
		var blocked bool
		requireOK(t, stop.QueryRow(ctx, "SELECT cardinality(pg_blocking_pids($1))>0 AND cardinality(pg_blocking_pids($2))>0", pidA, pidB).Scan(&blocked))
		if blocked {
			break
		}
	}
	requireOK(t, stop.Commit(ctx))
	a, b := <-results, <-results
	if a != nil {
		a, b = b, a
	}
	if a != nil || !errors.Is(b, postgres.ErrConflict) || s.Stats().Sends != 1 || s.Stats().Writes != 1 {
		t.Fatal(a, b, s.Stats())
	}
	expect(t, d.a, "(SELECT count(*)=1 FROM hedge_dispatches) AND (SELECT state='SENDING' FROM venue_orders)")
}

type processWriter struct{ t *testing.T }

func (w processWriter) SendOnce(_ context.Context, o venue.Order) (venue.Evidence, error) {
	requireOK(w.t, json.NewEncoder(os.Stdout).Encode(wireOrder{Key: o.Key, Side: o.Side, Quantity: o.Quantity.String(), Limit: o.Limit.String()}))
	var b [1]byte
	_, err := os.Stdin.Read(b[:])
	return venue.Evidence{}, err
}

func hedgeProcess(t *testing.T, schema, phase string) {
	if !regexp.MustCompile(`^lpmm_test_[a-z2-7]+$`).MatchString(schema) {
		t.Fatal("invalid schema")
	}
	cfg, err := isolatedConfig(t, os.Getenv("LPMM_TEST_DSN"))
	requireOK(t, err)
	cfg.RuntimeParams["search_path"] = schema
	c := connect(t, cfg)
	r := hedgeContract(t, btcRisk, 1)
	var result postgres.HedgeResult
	apply(t.Context(), c, reserveHedge(r, &result)).check(t, nil, false)
	if phase == "sent" {
		_, err = dispatchFixture(c, r, processWriter{t}).Dispatch(t.Context(), r.Intent)
		t.Fatalf("write resumed: %v", err)
	}
	if phase == "claimed" {
		_, err = postgres.New(c).AcquireHedge(t.Context(), r)
		requireOK(t, err)
	}
	requireOK(t, json.NewEncoder(os.Stdout).Encode(wireOrder{}))
	var b [1]byte
	_, err = os.Stdin.Read(b[:])
	t.Fatal("child resumed", err)
}

func killHedgeProcess(t *testing.T, d *database, s *simvenue.Simulator, phase string) {
	t.Helper()
	exe, err := os.Executable()
	requireOK(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestHedgeProcessBoundaries$")
	cmd.Env = []string{"LPMM_TEST_DSN=" + os.Getenv("LPMM_TEST_DSN"), "LPMM_HEDGE_CHILD=" + d.cfg.RuntimeParams["search_path"], "LPMM_PHASE=" + phase}
	input, err := cmd.StdinPipe()
	requireOK(t, err)
	defer func() { _ = input.Close() }()
	output, err := cmd.StdoutPipe()
	requireOK(t, err)
	cmd.Stderr = os.Stderr
	requireOK(t, cmd.Start())
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	data, err := bufio.NewReader(output).ReadBytes('\n')
	requireOK(t, err)
	var w wireOrder
	if err = json.Unmarshal(data, &w); err != nil {
		t.Fatalf("process failed before marker: %q", data)
	}
	if phase == "pending" {
		expect(t, d.b, "(SELECT count(*)=1 FROM hedge_plans) AND NOT EXISTS(SELECT FROM venue_orders)")
	} else {
		expect(t, d.b, "(SELECT state='SENDING' FROM venue_orders) AND (SELECT count(*)=1 FROM hedge_dispatches)")
	}
	if phase == "sent" {
		if w != savedOrder(t, d.b, "SENDING") {
			t.Fatal("committed order differs from wire")
		}
		if _, e := s.SendOnce(ctx, w.order(t)); !errors.Is(e, venue.ErrUnavailable) {
			t.Fatal(e)
		}
	}
	requireOK(t, cmd.Process.Kill())
	var killed *exec.ExitError
	if e := cmd.Wait(); !errors.As(e, &killed) || killed.ExitCode() != -1 || ctx.Err() != nil {
		t.Fatal("expected killed process", e)
	}
}

func TestHedgeProcessBoundaries(t *testing.T) {
	if schema := os.Getenv("LPMM_HEDGE_CHILD"); schema != "" {
		hedgeProcess(t, schema, os.Getenv("LPMM_PHASE"))
		return
	}
	for _, phase := range []string{"pending", "claimed", "sent"} {
		t.Run(phase, func(t *testing.T) {
			d, _ := dispatchSchema(t)
			stockFixture(t, d, "100")
			hedgePosition(t, d, btcRisk, 1, "-0.3")
			r := hedgeRequest(t, d, btcRisk)
			s := hedgeSimulator(t, simvenue.LostReply)
			killHedgeProcess(t, d, s, phase)
			send := dispatchFixture(d.b, r, s)
			_, err := send.Dispatch(t.Context(), r.Intent)
			want, writes := postgres.ErrConflict, 1
			if phase == "pending" {
				want = venue.ErrUnknown
			}
			if phase == "claimed" {
				writes = 0
			}
			if !errors.Is(err, want) || s.Stats().Writes != writes || s.Stats().Sends != writes {
				t.Fatal(err, s.Stats())
			}
			if _, e := send.Dispatch(t.Context(), r.Intent); !errors.Is(e, postgres.ErrConflict) || s.Stats().Writes != writes {
				t.Fatal(e, s.Stats())
			}
			assertPending(t, d.a, btcRisk, "0.2", "0")
			expect(t, d.a, "(SELECT state='SENDING' AND filled=0 FROM venue_orders) AND (SELECT sum(held)=20.04002 FROM hedge_holds)")
			t.Logf("killed %s, original ID %s, total sends/writes %d, reserved 20.04002", phase, r.Intent.ClientID(), writes)
		})
	}
}
