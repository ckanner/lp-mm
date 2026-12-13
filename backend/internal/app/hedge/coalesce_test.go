package hedge

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func wakeHint(at time.Time) CommitHint {
	return CommitHint{Key: risk.Key{Entity: "issuer", Instrument: "BTC/USDT"}, Fill: "F1", From: at}
}

func TestCoalesceConfiguration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in := make(chan CommitHint, 2)
		in <- wakeHint(time.Now())
		for _, tc := range []struct {
			input <-chan CommitHint
			limit int
			now   func() time.Time
		}{
			{nil, 2, time.Now},
			{in, 0, time.Now},
			{in, -1, time.Now},
			{in, 2, nil},
		} {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			_, err := Coalesce(ctx, tc.input, tc.limit, time.Millisecond, tc.now)
			cancel()
			if !errors.Is(err, venue.ErrInvalid) {
				t.Fatal("invalid merge configuration accepted")
			}
		}
		start := time.Now()
		g, e := Coalesce(t.Context(), in, 1, time.Millisecond, time.Now)
		if e != nil || g.Count != 1 || time.Since(start) != 0 {
			t.Fatal("single-fill path must not wait")
		}
		in <- wakeHint(start)
		g, e = Coalesce(t.Context(), in, 2, 0, time.Now)
		if e != nil || g.Count != 1 || time.Since(start) != 0 {
			t.Fatal("zero-length path must not wait")
		}
	})
}

func TestCoalesceBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const window = 200 * time.Millisecond
		at := time.Now()
		in := make(chan CommitHint, 4)
		first := wakeHint(at)
		in <- first
		sent := make(chan struct{})
		go func() {
			defer close(sent)
			time.Sleep(window - time.Millisecond)
			in <- wakeHint(time.Now())
			time.Sleep(2 * time.Millisecond)
			next := wakeHint(time.Now())
			next.Fill = "F2"
			in <- next
		}()
		group, e := Coalesce(t.Context(), in, 2, window, time.Now)
		if e != nil || group.From != at || group.Count != 1 || group.Key != first.Key || time.Since(at) != window {
			t.Error("duplicate extended or shortened the original deadline")
		}
		late, e := Coalesce(t.Context(), in, 1, window, time.Now)
		<-sent
		if e != nil || late.Count != 1 || late.From != at.Add(window+time.Millisecond) {
			t.Fatal("late fill not retained")
		}
		in <- first
		before := time.Now()
		if _, e = Coalesce(t.Context(), in, 2, window, time.Now); e != nil || time.Since(before) != 0 {
			t.Fatal("stale wake must run immediately")
		}
	})
}

func TestCoalesceDeadlineFromEarliest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in := make(chan CommitHint, 4)
		earliest := time.Now()
		time.Sleep(80 * time.Millisecond)
		newer := wakeHint(time.Now())
		newer.Fill = "F2"
		in <- newer
		in <- wakeHint(earliest)
		group, err := Coalesce(t.Context(), in, 3, 200*time.Millisecond, time.Now)
		if err != nil || group.Count != 2 || group.From != earliest || time.Since(earliest) != 200*time.Millisecond {
			t.Fatal("reordered input must advance, never extend the deadline")
		}
		bad := wakeHint(time.Now())
		bad.Key.Instrument = ""
		in <- bad
		if _, err = Coalesce(t.Context(), in, 1, time.Millisecond, time.Now); !errors.Is(err, venue.ErrInvalid) {
			t.Fatal("invalid first commit key accepted")
		}
	})
}

func TestCoalesceDistinct(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in := make(chan CommitHint, 2)
		from := time.Now()
		time.Sleep(50 * time.Millisecond)
		next := wakeHint(time.Now())
		next.Fill = "F2"
		in <- next
		in <- wakeHint(from)
		g, e := Coalesce(t.Context(), in, 2, time.Second/2, time.Now)
		if e != nil || g.Count != 2 || g.From != from || time.Since(from) != 50*time.Millisecond {
			t.Fatal("lost out-of-order commit")
		}
		in <- next
		close(in)
		g, e = Coalesce(t.Context(), in, 2, 100*time.Millisecond, time.Now)
		if e != nil || g.Count != 1 || time.Since(from) != 50*time.Millisecond {
			t.Fatal("closed input did not release remaining fill")
		}
	})
}

func TestCoalesceErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first := wakeHint(time.Now())
		for _, edit := range []func(*CommitHint){
			func(x *CommitHint) { x.Fill = "" },
			func(x *CommitHint) { x.From = time.Time{} },
			func(x *CommitHint) { x.From = x.From.Add(time.Nanosecond) },
			func(x *CommitHint) { x.Key.Entity = "neighbor" },
			func(x *CommitHint) { x.Key.Instrument = "ETH/USDT" },
		} {
			in := make(chan CommitHint, 2)
			bad := first
			edit(&bad)
			in <- first
			in <- bad
			if _, e := Coalesce(t.Context(), in, 2, time.Millisecond, time.Now); !errors.Is(e, venue.ErrInvalid) {
				t.Fatal("invalid hint")
			}
		}
		in := make(chan CommitHint, 2)
		for _, delay := range []time.Duration{-1, time.Second} {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			_, e := Coalesce(ctx, in, 2, delay, time.Now)
			cancel()
			if !errors.Is(e, venue.ErrInvalid) {
				t.Fatal("invalid delay")
			}
		}
		for _, ready := range []bool{false, true} {
			ctx, cancel := context.WithCancel(t.Context())
			if ready {
				in <- first
			}
			go func() { time.Sleep(time.Millisecond); cancel() }()
			if _, e := Coalesce(ctx, in, 2, time.Second/2, time.Now); !errors.Is(e, context.Canceled) {
				t.Fatal("cancellation lost")
			}
			if _, e := Coalesce(ctx, in, 2, time.Second/2, time.Now); !errors.Is(e, context.Canceled) {
				t.Fatal("accepted canceled batch")
			}
		}
		close(in)
		if _, e := Coalesce(t.Context(), in, 2, time.Millisecond, time.Now); !errors.Is(e, venue.ErrInvalid) {
			t.Fatal("empty batch")
		}
	})
}
