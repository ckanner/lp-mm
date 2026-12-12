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

	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// The venue stays alive in the parent process. One child owns the sending
// session. Its stdout is the only transport and stdin never carries a reply.
type wireOrder struct {
	Key             venue.Key
	Side            venue.Side
	Quantity, Limit string
}

func (w wireOrder) order(t *testing.T) venue.Order {
	t.Helper()
	return venue.Order{Key: w.Key, Side: w.Side, Quantity: units(t, w.Quantity), Limit: units(t, w.Limit)}
}

func savedOrder(t *testing.T, c *pgx.Conn, state string) wireOrder {
	t.Helper()
	var w wireOrder
	requireOK(t, c.QueryRow(t.Context(), `SELECT venue,venue_account,pair,client_order_id,side,quantity::text,limit_price::text
		FROM venue_orders WHERE entity_id='issuer' AND state=$1`, state).Scan(
		&w.Key.Venue, &w.Key.Account, &w.Key.Pair, &w.Key.ClientID, &w.Side, &w.Quantity, &w.Limit))
	return w
}

func senderProcess(t *testing.T, schema string) {
	if !regexp.MustCompile(`^lpmm_test_[a-z2-7]+$`).MatchString(schema) {
		t.Fatal("invalid isolated schema")
	}
	cfg, err := isolatedConfig(t, os.Getenv("LPMM_TEST_DSN"))
	requireOK(t, err)
	cfg.RuntimeParams["search_path"] = schema
	conn := connect(t, cfg)
	frame := savedOrder(t, conn, "PENDING_SEND")
	apply(t.Context(), conn, acquire(frame.order(t))).check(t, nil, false)
	requireOK(t, json.NewEncoder(os.Stdout).Encode(frame))
	var b [1]byte
	n, err := os.Stdin.Read(b[:])
	t.Fatalf("sender unexpectedly resumed n=%d err=%v", n, err)
}

func crashAfterWrite(t *testing.T, d *database, s *simvenue.Simulator, expected venue.Order) {
	t.Helper()
	exe, err := os.Executable()
	requireOK(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, exe, "-test.run=^TestG0Disconnect$")
	child.Env = []string{"LPMM_TEST_DSN=" + os.Getenv("LPMM_TEST_DSN"), "LPMM_G0_SENDER=" + d.cfg.RuntimeParams["search_path"]}
	child.Stderr = os.Stderr
	in, err := child.StdinPipe()
	requireOK(t, err)
	defer func() { _ = in.Close() }()
	out, err := child.StdoutPipe()
	requireOK(t, err)
	requireOK(t, child.Start())
	defer func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	}()
	line, err := bufio.NewReader(out).ReadBytes('\n')
	if err != nil {
		t.Fatalf("sender failed before write %q: %v", line, err)
	}
	var frame wireOrder
	if err := json.Unmarshal(line, &frame); err != nil {
		t.Fatalf("sender failed: %s", line)
	}
	order := frame.order(t)
	if order != expected {
		t.Fatal("persisted payload changed before dispatch")
	}
	// A second real connection must see the committed claim *before* the
	// simulated venue receives any order bytes.
	checkOrder(t, d.b, "SENDING", "0", "0.1")
	evidence, err := s.SendOnce(t.Context(), order)
	trace := s.Trace()
	last := trace[len(trace)-1]
	if !errors.Is(err, venue.ErrUnavailable) || evidence.State != venue.Unknown || last.Kind != "DISCONNECT" || last.Filled != "0.04" {
		t.Fatalf("missing 40%% failure boundary: %+v %v", last, err)
	}
	requireOK(t, child.Process.Kill())
	var killed *exec.ExitError
	if err := child.Wait(); !errors.As(err, &killed) || killed.ExitCode() != -1 || ctx.Err() != nil {
		t.Fatalf("expected a killed sender after one write, got %v", err)
	}
	t.Logf("sender pid=%d killed after venue fill=%s, before reply", child.Process.Pid, last.Filled)
}
