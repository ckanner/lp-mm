//go:build integration && streamload

package integration

import (
	"context"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Manual only. The final image on each source must be durable. Intermediate
// full snapshots may be coalesced by the one-frame queue under load.
func TestRoutingWSStaircase(t *testing.T) {
	last := 0
	for _, raw := range strings.Split(os.Getenv("LPMM_WS_LEVELS"), ",") {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= last || n > 128 || n < 2 {
			t.Fatal("WS levels must increase within 2..128")
		}
		last = n
		t.Run(raw, func(t *testing.T) {
			d, _, _ := marketSchema(t)
			ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
			var wg sync.WaitGroup
			defer func() { cancel(); wg.Wait() }()
			fire := make(chan struct{})
			samples := streamBurst(t, ctx, d, fire, &wg, n)
			start := time.Now()
			close(fire)
			wg.Wait()
			close(samples)
			var us []int64
			var persisted int
			for row := range samples {
				us = append(us, row.final.Sub(start).Microseconds())
				persisted += row.images
			}
			slices.Sort(us)
			if len(us) != n || us[0] <= 0 || persisted < n*2 || persisted > n*streamFrames {
				t.Fatal("missing or invalid observations", len(us), persisted)
			}
			expect(t, d.b, `(SELECT count(*)=$1 FROM market_heads WHERE NOT active AND sequence_no=$2)
 AND (SELECT count(*)=$1 FROM market_books WHERE sequence_no=$2)`, n, streamFrames)
			p := func(percent int) int64 { return us[(percent*n+99)/100-1] }
			t.Logf("WS clients=%d offered=%d persisted=%d coalesced=%d p50_us=%d p95_us=%d p99_us=%d max_us=%d terminal_per_s_x1000=%d failures=0",
				n, n*streamFrames, persisted, n*streamFrames-persisted, p(50), p(95), p(99), p(100), int64(n)*1000000000/p(100))
		})
	}
}
