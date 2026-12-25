//go:build simulation

package bootstrap

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
)

// The observation may commit on the primary even when the return path
// fails. Enforce the database's compare-and-swap across following ticks.
type wheelStockDB struct {
	*wheelDB
	revision            int64
	uncertain, rollback bool
	readErr             error
	readStale           bool
}

func (d *wheelStockDB) change(ctx context.Context, change func(context.Context, localFacts) error) error {
	if d.w.stockRevision != d.revision {
		return postgres.ErrConflict
	}
	if err := d.wheelDB.change(ctx, change); err != nil {
		return err
	}
	if !d.rollback {
		d.revision++
	}
	if d.uncertain {
		d.uncertain, d.rollback = false, false
		return errors.Join(postgres.ErrCommitUnknown, errStep)
	}
	return nil
}

func (d *wheelStockDB) ConfirmStockPair(_ context.Context, pair [2]postgres.Stock, expected int64) (bool, error) {
	if expected != d.w.stockRevision || pair != [2]postgres.Stock(d.stocks[len(d.stocks)-2:]) || d.w.view.Load() != nil {
		d.t.Fatal("recovery input")
	}
	if err := d.stage("stock-read", false); err != nil {
		return false, err
	}
	return !d.readStale && d.revision == expected+1, d.readErr
}

func wheelStockTest(t *testing.T) *wheelStockDB {
	t.Helper()
	_, db := wheelTest(t, "auto")
	d := &wheelStockDB{wheelDB: db}
	d.w.db = d
	return d
}

func (d *wheelStockDB) miss(rollback bool) {
	d.t.Helper()
	d.w.book.At = time.Now().Add(-6 * time.Second)
	d.uncertain, d.rollback = true, rollback
	d.refused(postgres.ErrCommitUnknown)
}

func TestWheelStockCommit(t *testing.T) {
	d := wheelStockTest(t)
	d.tick()
	d.miss(false)
	if d.w.stockRevision != 1 || d.revision != 2 {
		t.Fatal("uncertain observation advanced a local cut")
	}
	attempt := d.w.stockAttempt
	d.history = nil
	d.tick()
	if attempt == nil || d.w.stockAttempt != nil || d.w.stockRevision != 3 || d.revision != 3 || d.w.snapshot().Live == nil ||
		!slices.Equal(d.expected, []int64{0, 0, 1, 1, 2, 2}) || d.w.stockUntil != d.stocks[4].Expires ||
		!slices.Equal(d.history, []string{"lease", "pending", "unsent", "stock-read", "ledger", "due"}) {
		t.Fatal("failed to recover and resample both assets")
	}
}

func TestWheelStockRetry(t *testing.T) {
	// Preserve the original attempt across a failed read, a conflicting
	// result, or the race where a previously invisible commit wins the CAS.
	d := wheelStockTest(t)
	d.miss(false)
	attempt := d.w.stockAttempt
	for _, err := range []error{postgres.ErrCommitUnknown, postgres.ErrConflict} {
		d.readErr = err
		d.refused(err)
		if d.w.stockAttempt != attempt || d.w.stockRevision != 0 || len(d.stocks) != 2 || d.w.snapshot().Live != nil {
			t.Fatal("relied on ambiguous primary read")
		}
	}
	d.readErr, d.readStale = nil, true
	d.refused(postgres.ErrConflict)
	if d.w.stockAttempt != attempt || d.w.stockRevision != 0 {
		t.Fatal("lost unresolved attempt after CAS race")
	}
	d.readStale = false
	d.fail = "ledger"
	d.refused(errStep)
	if d.w.stockAttempt != nil || d.w.stockRevision != 1 || d.w.stockUntil != (time.Time{}) || d.w.snapshot().Live != nil {
		t.Fatal("used a recovered revision as permission to quote")
	}
	d.fail = ""
	d.tick()
	if d.w.stockRevision != 2 || d.w.snapshot().Live == nil || d.w.stockUntil != d.stocks[2].Expires {
		t.Fatal("no fresh observation")
	}
}

func TestWheelStockRollback(t *testing.T) {
	d := wheelStockTest(t)
	d.miss(true)
	d.tick()
	d.miss(true)
	d.tick()
	if d.w.stockRevision != 2 || d.revision != 2 || d.w.stockAttempt != nil || d.w.snapshot().Live == nil ||
		!slices.Equal(d.expected, []int64{0, 0, 0, 0, 1, 1, 1, 1}) {
		t.Fatal("advanced revision on rollback")
	}
}

// This single writer cannot normally have an unsent reservation while
// observing stock. Fail closed if the primary nevertheless returns both.
func TestWheelStockUnsent(t *testing.T) {
	d := wheelStockTest(t)
	d.tick()
	d.miss(false)
	d.readErr = postgres.ErrConflict
	d.refused(postgres.ErrConflict)
	d.intent = hedge.Intent{Key: wheelKey(), Trigger: "late-plan"}
	d.queue = []hedge.Unsent{{ID: 1, Intent: d.intent}}
	d.refused(errIsolation)
	if len(d.queue) != 1 || d.w.stockRevision != 1 || d.w.stockAttempt == nil || slices.Contains(d.history, "acquire") {
		t.Fatal("another plan bypassed stock recovery")
	}
	d.writes()
}
