//go:build integration

package integration

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/cex"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func TestBinanceResetKeepsUnknown(t *testing.T) {
	ctx := t.Context()
	d := newExecution(t)
	x := startTrial(t, true, simvenue.LostReply, "desk", 0)
	old := x.api.(*cex.Client)
	x.permit(t, d, "batch-reset")
	x.send(t, venue.Unknown)
	requireOK(t, old.RetireBatch(t.Context()))
	x.s.Reconnect()
	if _, err := old.Lookup(ctx, x.o.Key); err == nil {
		t.Fatal("retired batch read")
	}
	var contacts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contacts.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	next, err := cex.NewLoopback(srv.URL, "batch02", "desk", x.r.Rules, time.Now)
	requireOK(t, err)
	if next.Key(x.o.Key.ClientID) == x.o.Key {
		t.Fatal("batch identity collision")
	}
	if _, err := next.SendOnce(ctx, x.o); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := next.Fills(ctx, x.o.Key); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	if contacts.Load() != 0 || x.s.Stats().Writes != 1 {
		t.Fatal(contacts.Load(), x.s.Stats())
	}
	apply(ctx, d.a, acquire(x.o)).check(t, postgres.ErrConflict, false)
	expect(t, d.b, `(SELECT state='SENDING' AND in_flight=0.1 AND venue_account=$1 FROM venue_orders)
      AND NOT EXISTS(SELECT FROM venue_fills)`, x.o.Key.Account)
	t.Logf("T64 loopback batch=%s original=%s mode=lost_reply reset_contacts=0 writes=1 held=0.1", x.o.Key.Account, x.o.Key.ClientID)
}
