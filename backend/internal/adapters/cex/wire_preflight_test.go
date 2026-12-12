//go:build integration

package cex

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// An actual TCP exercise separate from unit coverage. No credential input,
// proxy, hostname resolution or exchange address exists in the fixture.
func TestPreflightLoopback(t *testing.T) {
	d := rehearsal(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		at := calls.Add(1) - 1
		paths := [...]string{"/api/v3/account", "/api/v3/myFilters", "/api/v3/account/commission", "/api/v3/order/test", "/api/v3/order/test"}
		if at >= int32(len(paths)) || r.URL.Path != paths[at] || r.Method == http.MethodPost != (at >= 3) {
			t.Error("unexpected operation")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		fields := parameters(t, r)
		if at >= 3 && (fields.Get("computeCommissionRates") != "true" || fields.Get("side") != []string{"BUY", "SELL"}[at-3]) {
			t.Error("incorrect preflight")
		}
		_, _ = fmt.Fprint(w, d.replies[at])
	}))
	defer server.Close()
	c, err := NewRehearsal(server.URL, "batch1", "desk", rules(), func() time.Time { return now }, TrialOwner{Entity: "issuer", Trial: "C1", UID: 7})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Run(t.Context(), d.in)
	if err != nil || calls.Load() != 5 || got.BuyCost != value("5.7265248") {
		t.Fatal(got, err, calls.Load())
	}
	t.Log("C1 fixture USER_DATA reads=3 LIMIT IOC order/test=2 matching_orders=0 fee_assets=BTC,USDT")
}
