//go:build integration

package integration

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// F15: the signed POST has completed, but persisting its outcome is stalled.
// Keep the X07 recovery, exact fee, duplicate and customer hold assertions.
func TestVenueWindowDrain(t *testing.T) { incomeDispatch(t, "drain") }

type venueWindowDrain struct {
	cex.WindowStore
	pid    int32
	other  *hedge.Gate
	first  sync.Once
	ready  chan spot.WindowScope
	locked chan struct{}
}

func newVenueWindowDrain(store cex.WindowStore, pid int32) *venueWindowDrain {
	return &venueWindowDrain{WindowStore: store, pid: pid, ready: make(chan spot.WindowScope, 1), locked: make(chan struct{})}
}

// The board fixture starts with one sender. Use a fresh approved epoch with
// both senders before opening any exposure. The second node is idle here.
func (h *venueWindowDrain) start(t *testing.T, b *boardBench) string {
	t.Helper()
	b.stopAndAck(t)
	proof := b.resumeProof(t, "drain")
	proof.Nodes = append(proof.Nodes, "forced-1")
	requireOK(t, b.importResume(t, proof))
	_, err := b.call(t, resumeCmd(proof))
	requireOK(t, err)
	h.other = hedge.NewGate(proof.Entity, "forced-1", proof.Writer)
	requireOK(t, h.other.Sync(t.Context(), postgres.New(b.a)))
	return proof.Writer
}

// Arrange the lock only after the signed response body has closed. All
// admission, final checks, ticket completion and later reads use the real DB.
func (h *venueWindowDrain) FinishVenueWindow(ctx context.Context, p spot.WindowScope, ticket, delay int64) (bool, error) {
	h.first.Do(func() {
		h.ready <- p
		select {
		case <-h.locked:
		case <-ctx.Done():
		}
	})
	return h.WindowStore.FinishVenueWindow(ctx, p, ticket, delay)
}

func (h *venueWindowDrain) dispatch(t *testing.T, d *database, gate *hedge.Gate, writer hedge.Dispatcher, intent hedge.Intent, sim *simvenue.Simulator) (venue.Evidence, error) {
	t.Helper()
	guard := connect(t, d.cfg)
	blocker := int32(guard.PgConn().PID())
	control := postgres.New(connect(t, d.cfg))
	observer := connect(t, d.cfg)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	tx, err := guard.Begin(ctx)
	requireOK(t, err)
	proceed := sync.OnceFunc(func() { close(h.locked) })
	done := make(chan struct{})
	var sent venue.Evidence
	var sendErr error
	go func() {
		defer close(done)
		sent, sendErr = writer.Dispatch(ctx, intent)
	}()
	defer func() {
		proceed()
		_ = tx.Rollback(t.Context())
		<-done
	}()
	select {
	case p := <-h.ready:
		var revision int64
		requireOK(t, tx.QueryRow(ctx, `SELECT revision FROM venue_egresses
		 WHERE venue=$1 AND egress=$2 FOR UPDATE`, p.Venue, p.Egress).Scan(&revision))
		if revision != p.Revision {
			t.Fatal("wrong egress revision", revision)
		}
	case <-done:
		t.Fatal("no ticket completion", sent, sendErr)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	proceed()
	for waiting := false; !waiting; {
		select {
		case <-done:
			t.Fatal("ticket completion escaped egress lock", sent, sendErr)
		default:
		}
		requireOK(t, observer.QueryRow(ctx, "SELECT $1::int=ANY(pg_blocking_pids($2::int))", blocker, h.pid).Scan(&waiting))
	}
	pending := func() {
		t.Helper()
		expect(t, observer, `$1::int=ANY(pg_blocking_pids($2::int))
		 AND (SELECT count(*)=1 AND bool_and(kind='NEW' AND reference=$3 AND live_ticket=ticket
		   AND raw_left=4 AND weight_left=48) FROM venue_rest_calls JOIN venue_windows USING(venue,egress,revision,batch))
		 AND (SELECT orders_left=0 FROM venue_window_accounts)
		 AND (SELECT count(*)=1 AND bool_and(client_order_id=$3 AND state='SENDING' AND in_flight=0.2) FROM venue_orders)
		 AND (SELECT count(*)=1 FROM hedge_dispatches)
		 AND (SELECT count(*)=1 AND bool_and(original=held AND held=14002.8 AND spent=0) FROM hedge_holds)
		 AND (SELECT count(*)=1 AND sum(amount)=14014 FROM capacity_holds)
		 AND (SELECT used=14014 FROM capacity_usage)
		 AND NOT EXISTS(SELECT FROM venue_fills)`, blocker, h.pid, intent.ClientID())
		if v := sim.Stats(); v.Sends != 1 || v.Writes != 1 {
			t.Fatal("expected one completed signed POST", v)
		}
		select {
		case <-done:
			t.Fatal("dispatch returned before ticket completion", sent, sendErr)
		default:
		}
	}
	pending()
	cmd := stopExecution()
	cmd.ID = "drain-halt"
	requested := time.Now()
	halt, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	state, err := control.ChangeExecution(halt, cmd)
	requireOK(t, err)
	requireOK(t, gate.Sync(halt, control))
	requireOK(t, h.other.Sync(halt, control))
	proof, err := postgres.New(observer).ExecutionProgress(halt, intent.Entity, cmd.ID)
	requireOK(t, err)
	elapsed := time.Since(requested)
	if !proof.AllStopped() || proof.Control != state || len(proof.Required) != 2 || elapsed > time.Second {
		t.Fatalf("F15 incomplete during ticket cleanup: elapsed=%s proof=%+v", elapsed, proof)
	}
	for _, a := range proof.Acks {
		if a.At.Sub(state.ChangedAt) > time.Second {
			t.Fatal("late halt acknowledgement", a)
		}
	}
	if _, err := writer.Dispatch(ctx, intent); !errors.Is(err, venue.ErrUnavailable) {
		t.Fatal("halted sender admitted old work", err)
	}
	pending()
	requireOK(t, tx.Rollback(ctx))
	<-done
	expect(t, observer, `(SELECT live_ticket=0 AND raw_left=4 AND weight_left=48 FROM venue_windows)
	 AND (SELECT count(*)=1 FROM venue_rest_calls) AND NOT EXISTS(SELECT FROM venue_fills)
	 AND (SELECT state='SENDING' AND client_order_id=$1 FROM venue_orders)
	 AND (SELECT held=14002.8 AND spent=0 FROM hedge_holds)`, intent.ClientID())
	current, err := control.ExecutionState(ctx, intent.Entity)
	requireOK(t, err)
	if current != state {
		t.Fatal("ticket completion changed halt state", current)
	}
	t.Logf("F15 during egress lock: elapsed=%s nodes=%v original=%s", elapsed, proof.Acks, intent.ClientID())
	return sent, sendErr
}
