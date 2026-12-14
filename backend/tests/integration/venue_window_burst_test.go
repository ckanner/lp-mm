//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
)

// Exercise the primary arbiter, without claiming network throughput. All
// contenders have separate sessions and ample per-UID orders. Keep winners'
// tickets live until every contender in the wave has observed a decision.
func TestVenueWindowBurst(t *testing.T) {
	d := windowSchema(t)
	const perExit = 8
	type writer struct {
		store *postgres.Store
		scope spot.WindowScope
	}
	var writers [2 * perExit]writer
	for exit := range 2 {
		a := venueApproval()
		a.Batch, a.Egress = fmt.Sprintf("batch%d", exit), fmt.Sprintf("exit%d", exit)
		a.Raw, a.Weight, a.ReserveRaw, a.ReserveWeight = 3, 6, 1, 4
		a.Accounts = nil
		for i := range perExit {
			id := int64(exit*perExit + i + 1)
			a.Accounts = append(a.Accounts, spot.WindowAccount{Account: fmt.Sprintf("acct%d", id), Entity: "issuer", UID: id, Orders: 5, GapUS: 1})
		}
		requireOK(t, postgres.New(d.a).ApproveVenueWindow(t.Context(), a))
		for i := range perExit {
			writers[exit*perExit+i] = writer{postgres.New(connect(t, d.cfg)), windowScope(a, i)}
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	burst := func(at int64, kind string, want [2]int, cooldown bool) {
		t.Helper()
		execute(t, d.a, "UPDATE window_clock SET us=$1", at)
		var ids [len(writers)]int64
		var errs [len(writers)]error
		var ready, done sync.WaitGroup
		start := make(chan struct{})
		ready.Add(len(writers))
		for i, w := range writers {
			done.Go(func() {
				use := spot.WindowUse{Kind: kind}
				if kind == "NEW" {
					use.Reference = fmt.Sprintf("request-%d-%d", at, i)
				}
				ready.Done()
				<-start
				ids[i], errs[i] = w.store.ClaimVenueWindow(ctx, w.scope, use)
			})
		}
		ready.Wait()
		close(start)
		done.Wait()
		var winners [2]int
		for i, id := range ids {
			if id > 0 && errs[i] == nil {
				winners[i/perExit]++
			} else if id != 0 || !errors.Is(errs[i], postgres.ErrCapacity) {
				t.Fatalf("%d %s contender %d ticket %d err=%v", at, kind, i, id, errs[i])
			}
		}
		if winners != want {
			t.Fatalf("%d %s winners %v, want %v", at, kind, winners, want)
		}
		for i, id := range ids {
			if id <= 0 {
				continue
			}
			var delay int64
			if cooldown && i < perExit {
				delay = 50
			}
			w := writers[i]
			windowFinish(t, w.store, w.scope, id, delay, true, nil)
		}
	}
	burst(1_000_000, "NEW", [2]int{1, 1}, true)
	burst(1_049_999, "NEW", [2]int{0, 1}, false)
	burst(1_050_000, "NEW", [2]int{1, 0}, false)
	burst(1_050_001, "NEW", [2]int{}, false)
	expect(t, d.b, `(SELECT count(*)=2 AND bool_and(live_ticket=0 AND raw_left=1 AND weight_left=4) FROM venue_windows)
        AND (SELECT count(*)=4 AND bool_and(kind='NEW') FROM venue_rest_calls)`)
	burst(1_050_002, "LOOKUP", [2]int{1, 1}, false)
	burst(1_050_003, "LOOKUP", [2]int{}, false)
	expect(t, d.b, `(SELECT count(*)=2 AND bool_and(live_ticket=0 AND raw_left=0 AND weight_left=0) FROM venue_windows)
        AND (SELECT count(*)=16 AND sum(orders_left)=76 FROM venue_window_accounts)
        AND (SELECT count(*)=6 AND count(*) FILTER (WHERE kind='LOOKUP')=2 FROM venue_rest_calls)
        AND NOT EXISTS(SELECT FROM venue_window_accounts a
            WHERE a.orders_total-a.orders_left<>(SELECT count(*) FROM venue_rest_calls r WHERE r.uid=a.uid AND r.kind='NEW'))`)
}
