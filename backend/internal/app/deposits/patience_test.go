package deposits_test

import (
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/deposits"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
)

// What is on our books is asked about until it is decided. Anything else is given up
// after the configured number of questions, and says why.
func TestPatience(t *testing.T) {
	pace := inbox.Retry{Limit: 3, First: time.Minute, Max: 5 * time.Minute, Lease: time.Second}
	p, err := deposits.NewPatience(pace)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		found    deposits.Found
		recorded bool
		attempt  int32
		misses   int32
		result   string
		wait     time.Duration
	}{
		{deposits.Settled, false, 1, 0, deposits.Final, 0},
		{deposits.Settled, true, 9, 8, deposits.Final, 0},
		{deposits.Missing, false, 1, 0, "", time.Minute},
		{deposits.Missing, false, 2, 1, "", 2 * time.Minute},
		{deposits.Missing, false, 3, 2, deposits.NotFound, 0},
		{deposits.Pending, false, 2, 1, "", 2 * time.Minute},
		{deposits.Pending, false, 3, 2, deposits.Exhausted, 0},
		{deposits.Foreign, false, 1, 0, deposits.Mismatch, 0},
		// Without an answer nothing is known about the movement.
		{deposits.Unreachable, false, 9, 8, "", 5 * time.Minute},
		{deposits.Missing, false, 9, 1, "", 5 * time.Minute}, // Not reached the other times.
		{deposits.Unreachable, true, 9, 8, "", 5 * time.Minute},
		{deposits.Missing, true, 9, 8, "", 5 * time.Minute},
		{deposits.Pending, true, 9, 8, "", 5 * time.Minute},
		{deposits.Foreign, true, 1, 0, "", time.Minute},
	} {
		if result, wait := p.After(inbox.Question{Lookup: inbox.Lookup{Recorded: c.recorded}, Attempt: c.attempt, Misses: c.misses}, c.found); result != c.result || wait != c.wait {
			t.Error(c, result, wait)
		}
	}
}

// A missing limit is no limit of zero and no endless one either.
func TestPatienceNeedsALimit(t *testing.T) {
	for _, bad := range []inbox.Retry{{}, {First: time.Minute, Max: time.Minute, Lease: time.Second}, {Limit: 3, Lease: time.Second}} {
		if p, err := deposits.NewPatience(bad); !errors.Is(err, deposits.ErrUnconfigured) || p != (deposits.Patience{}) {
			t.Error("accepted", bad)
		}
	}
}
