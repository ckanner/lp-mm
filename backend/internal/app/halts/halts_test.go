package halts

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

var (
	errRule   = errors.New("rule")
	errCommit = errors.New("commit without an answer")
)

type journal struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (j *journal) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.text.Write(p)
}

func (j *journal) said(what string) int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return strings.Count(j.text.String(), what)
}

func logged(t *testing.T) *journal {
	t.Helper()
	previous, out := slog.Default(), &journal{}
	slog.SetDefault(slog.New(slog.NewTextHandler(out, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return out
}

func runner(t *testing.T) *Runner {
	t.Helper()
	r := &Runner{Refused: func(err error) bool { return errors.Is(err, errRule) }, Unsure: func(err error) bool { return errors.Is(err, errCommit) },
		Record: func(context.Context, Order) error { return nil }}
	t.Cleanup(func() {
		r.open()
		r.end()
		r.work.Wait()
	})
	return r
}

func waiting(r *Runner) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.flights)
}

func press(number string) Order {
	return Order{Request: id.Request{Surface: id.Platform, RequestID: "r-" + number}, Ticket: authn.Issue(), Number: number}
}

// ask waits as long as a request does.
func ask(t *testing.T, r *Runner, o Order, try Try) (any, error) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	return r.Do(ctx, o, try)
}

func silent(ctx context.Context, _ id.Request) (any, error) {
	<-ctx.Done()
	return nil, errRule // What it could not read looks like a rule.
}

// A silent line ends after four seconds and a refused one at once. Neither ends the halt.
func TestHaltTriesAgain(t *testing.T) {
	out := logged(t)
	synctest.Test(t, func(t *testing.T) {
		r, at, calls := runner(t), time.Now(), 0
		var starts []time.Duration
		got, err := ask(t, r, press("one"), func(ctx context.Context, q id.Request) (any, error) {
			starts = append(starts, time.Since(at))
			end, ok := ctx.Deadline()
			if !q.Arrived.Equal(at) || !ok || time.Until(end) != Attempt {
				t.Error("wrong time", q.Arrived, end)
			}
			calls++
			switch calls {
			case 1:
				return nil, errBroken
			case 2:
				panic("canary")
			case 3:
				return silent(ctx, q)
			case 4:
				return nil, errCommit
			}
			return "stopped", nil
		})
		want := []time.Duration{0, 100 * time.Millisecond, 300 * time.Millisecond, 4700 * time.Millisecond, 5500 * time.Millisecond}
		if got != "stopped" || err != nil || len(starts) != len(want) {
			t.Fatal(got, err, starts)
		}
		for i := range want {
			if starts[i] != want[i] {
				t.Error(i, starts[i], want[i])
			}
		}
	})
	if out.said("level") != 0 {
		t.Error(out.text.String())
	}
}

// The page has its answer in time, and the halt goes on behind it. Who gets to it late is told.
func TestHaltOutlivesItsRequest(t *testing.T) {
	out := logged(t)
	for _, c := range []struct {
		back time.Duration
		late int
	}{{8200 * time.Millisecond, 0}, {30 * time.Second, 1}} {
		synctest.Test(t, func(t *testing.T) {
			r, at := runner(t), time.Now()
			var stopped time.Duration
			_, err := ask(t, r, press("one"), func(ctx context.Context, q id.Request) (any, error) {
				if time.Since(at) < c.back {
					return silent(ctx, q)
				}
				stopped = time.Since(at)
				return "stopped", nil
			})
			if !errors.Is(err, context.DeadlineExceeded) || time.Since(at) != 8*time.Second {
				t.Fatal("answer", err, time.Since(at))
			}
			r.work.Wait()
			if stopped < c.back || stopped > c.back+6*time.Second {
				t.Error("stopped", stopped)
			}
			if n := out.said("急停迟到生效"); n != c.late {
				t.Error("late", n, c.late)
			}
		})
	}
	if out.said("command=one") != 1 || out.said("arrived=2000-01-01T00:00:00.000Z") != 1 || out.said("未生效") != 0 {
		t.Error(out.text.String())
	}
}

// Nothing of a halt can happen after a minute. Its end is said, recorded, and final.
func TestHaltGivesUp(t *testing.T) {
	out := logged(t)
	synctest.Test(t, func(t *testing.T) {
		r, at, calls := runner(t), time.Now(), 0
		var mu sync.Mutex
		var last time.Duration
		var recorded []time.Duration
		var lost []Order
		r.Record = func(ctx context.Context, o Order) error {
			recorded, lost = append(recorded, time.Since(at)), append(lost, o)
			if len(recorded) == 1 {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		}
		for _, number := range []string{"one", "two"} {
			if _, err := ask(t, r, press(number), func(ctx context.Context, q id.Request) (any, error) {
				mu.Lock()
				calls, last = calls+1, time.Since(q.Arrived)
				mu.Unlock()
				return silent(ctx, q)
			}); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal(err)
			}
		}
		time.Sleep(time.Minute - 8*time.Second - time.Nanosecond)
		synctest.Wait()
		if last+Attempt+Expiry > Limit || last < Limit-Attempt-Expiry-longest-Attempt {
			t.Error("last try", last)
		}
		if out.said("急停未生效") != 2 || waiting(r) != 0 {
			t.Error("not given up", out.said("急停未生效"), waiting(r))
		}
		before := calls
		time.Sleep(time.Hour)
		synctest.Wait()
		if calls != before || calls < 20 || calls > 40 {
			t.Error("tries", before, calls)
		}
		if len(lost) != 3 || lost[0].Number != "one" || lost[1].Number != "one" || lost[2].Number != "two" || !lost[0].Request.Arrived.Equal(at) || recorded[1]-recorded[0] != Attempt+retell {
			t.Error("recorded", recorded, lost)
		}
		if r.telling || len(r.lost) != 0 {
			t.Error("still telling")
		}
		// The next loss is told as well.
		if _, err := ask(t, r, press("three"), silent); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		time.Sleep(Limit)
		synctest.Wait()
		if len(lost) != 4 {
			t.Error("lost a loss", len(lost))
		}
	})
	if out.said("command=two") != 1 || out.said("stopping=false") != 3 || out.said("level=ERROR") != 3 {
		t.Error(out.text.String())
	}
}

// A rule ends a halt at once, unless an earlier try may have been stored.
func TestHaltRefused(t *testing.T) {
	out := logged(t)
	for name, c := range map[string]struct {
		first, want error
		calls       int
	}{"at once": {errRule, errRule, 1}, "after a failure": {errBroken, errRule, 2}, "after a commit": {errCommit, ErrUnknown, 2},
		"both at once": {errors.Join(errCommit, errRule), ErrUnknown, 2}} {
		synctest.Test(t, func(t *testing.T) {
			calls := 0
			got, err := ask(t, runner(t), press("one"), func(context.Context, id.Request) (any, error) {
				if calls++; calls == 1 {
					return "half", c.first
				}
				return "half", errRule
			})
			if got != nil || err != c.want || calls != c.calls {
				t.Error(name, got, err, calls)
			}
		})
	}
	if out.said("急停结果未知") != 2 || out.said("未生效") != 0 {
		t.Error(out.text.String())
	}
}

// One number of one session is one halt. Another session or site is another. The same session
// may not add a second one while its first is waiting, not even with other words.
func TestHaltMerges(t *testing.T) {
	out := logged(t)
	synctest.Test(t, func(t *testing.T) {
		r, o := runner(t), press("one")
		r.Trust(o.Ticket)
		open := make(chan struct{})
		calls := 0
		try := func(ctx context.Context, q id.Request) (any, error) {
			calls++
			select {
			case <-open:
			case <-ctx.Done():
			}
			return q.RequestID, nil
		}
		type answer struct {
			out any
			err error
		}
		answers := make(chan answer, 4)
		send := func(o Order) {
			go func() { out, err := r.Do(t.Context(), o, try); answers <- answer{out, err} }()
			synctest.Wait()
		}
		send(o)
		again := o
		again.Request.RequestID = "r-again"
		send(again)
		if calls != 1 {
			t.Fatal("not merged", calls)
		}
		other, text, number, site := o, o, o, o
		other.Ticket, text.Text, number.Number, site.Request.Surface = authn.Issue(), "why", "two", id.Operations
		for _, o := range []Order{other, site} {
			send(o)
		}
		if calls != 3 {
			t.Fatal("merged another halt", calls)
		}
		for i, o := range []Order{text, number} {
			if out, err := r.Do(t.Context(), o, try); out != nil || err != id.ErrLimited || calls != 3 || waiting(r) != 3 {
				t.Error("second place", i, out, err, calls)
			}
		}
		close(open)
		for range 4 {
			if a := <-answers; a.out != "r-one" || a.err != nil {
				t.Error(a)
			}
		}
		// Its place is free again.
		r.work.Wait()
		if out, err := r.Do(t.Context(), number, try); out != "r-one" || err != nil {
			t.Error(out, err)
		}
	})
	if out.said("急停未受理") != 2 || out.said("level=ERROR") != 2 || out.said("command=two") != 1 || out.said("request=r-one") != 2 {
		t.Error(out.text.String())
	}
}

// A press while the first is waiting has a minute of its own, in the same place.
func TestHaltPressedAgain(t *testing.T) {
	out := logged(t)
	synctest.Test(t, func(t *testing.T) {
		r, o, at := runner(t), press("one"), time.Now()
		var arrived []time.Duration
		try := func(ctx context.Context, q id.Request) (any, error) {
			if since := q.Arrived.Sub(at); len(arrived) == 0 || arrived[len(arrived)-1] != since {
				arrived = append(arrived, since)
			}
			if time.Since(at) < 70*time.Second {
				return silent(ctx, q)
			}
			return "stopped", nil
		}
		for range 3 {
			if _, err := ask(t, r, o, try); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal(err)
			}
			if n := waiting(r); n != 1 {
				t.Fatal("not one halt", n)
			}
			time.Sleep(12 * time.Second)
		}
		r.work.Wait()
		if len(arrived) != 2 || arrived[0] != 0 || arrived[1] != 40*time.Second || time.Since(at) > 80*time.Second {
			t.Error("arrivals", arrived, time.Since(at))
		}
	})
	if out.said("急停未生效") != 1 || out.said("急停迟到生效") != 1 {
		t.Error(out.text.String())
	}
}

// Waiting halts are few, and tickets nobody vouches for cannot take the place of a trader.
func TestHaltsAreFew(t *testing.T) {
	out := logged(t)
	synctest.Test(t, func(t *testing.T) {
		r := runner(t)
		send := func(o Order) error { _, err := ask(t, r, o, silent); return err }
		for i := range Strangers + 1 {
			if err := send(press("stranger")); (i == Strangers) != errors.Is(err, id.ErrLimited) {
				t.Error("stranger", i, err)
			}
		}
		var all sync.WaitGroup
		answers := make([]error, Trusted+1)
		for i := range answers {
			o := press(strings.Repeat("x", i+1))
			r.Trust(o.Ticket)
			all.Go(func() { answers[i] = send(o) })
			synctest.Wait()
		}
		all.Wait()
		for i, err := range answers {
			if (i == Trusted) != errors.Is(err, id.ErrLimited) {
				t.Error("trader", i, err)
			}
		}
		time.Sleep(Limit)
		if err := send(press("stranger")); errors.Is(err, id.ErrLimited) {
			t.Error("the place is never free again")
		}
		// It is forgotten with the longest session.
		time.Sleep(trust + time.Second)
		synctest.Wait()
		r.Trust(authn.Issue())
		if len(r.seen) != 1 {
			t.Error("remembers", len(r.seen))
		}
	})
	if Trusted != 12 || out.said("急停未受理") != 2 || out.said("command="+strings.Repeat("x", Trusted+1)) != 1 {
		t.Error(Trusted, out.text.String())
	}
}

// The end of a process waits for a halt, but not for long.
func TestHaltsEndWithTheProcess(t *testing.T) {
	out := logged(t)
	for name, c := range map[string]struct {
		back, linger, end time.Duration
	}{
		"nobody waits":   {-1, time.Second, time.Second},
		"in time":        {3 * time.Second, 0, 3 * time.Second},
		"silent":         {time.Hour, 0, Grace},
		"after the site": {time.Hour, 9 * time.Second, 9 * time.Second},
	} {
		synctest.Test(t, func(t *testing.T) {
			r := runner(t)
			r.Record = func(context.Context, Order) error { return errBroken }
			ctx, stop := context.WithCancel(t.Context())
			var at time.Time
			err := r.Serve(ctx, func(ctx context.Context) error {
				if c.back >= 0 {
					go func() {
						_, _ = r.Do(t.Context(), press("one"), func(ctx context.Context, _ id.Request) (any, error) {
							select {
							case <-ctx.Done():
								return nil, ctx.Err()
							case <-time.After(c.back):
								return "stopped", nil
							}
						})
					}()
					synctest.Wait()
				}
				at = time.Now()
				stop()
				<-ctx.Done()
				time.Sleep(c.linger)
				return errBroken
			})
			if err != errBroken || time.Since(at) != c.end || waiting(r) != 0 {
				t.Error(name, err, time.Since(at), waiting(r))
			}
			synctest.Wait()
			// Whoever still comes is not left without an answer.
			time.Sleep(Grace)
			if _, err = ask(t, r, press("last"), silent); err != ErrUnknown {
				t.Error(name, err)
			}
		})
	}
	if out.said("stopping=true") != 6 || out.said("急停未生效") != 6 {
		t.Error(out.text.String())
	}
}

// A site that ends by itself takes its halts along.
func TestHaltsEndWithTheSite(t *testing.T) {
	logged(t)
	synctest.Test(t, func(t *testing.T) {
		r, at := runner(t), time.Now()
		_ = r.Serve(t.Context(), func(ctx context.Context) error {
			go func() { _, _ = r.Do(t.Context(), press("one"), silent) }()
			synctest.Wait()
			return nil
		})
		if time.Since(at) != Grace {
			t.Error(time.Since(at))
		}
	})
}
