// Package halts carries an emergency stop to a database that may be silent. Nobody else
// repeats a write: a halt has the same effect however often its number is stored.
package halts

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

const (
	// Attempt ends one try and with it the connection it was given. A second is left for
	// what the storage still notes, so no try takes more than five.
	Attempt = 4 * time.Second
	// Expiry is when the database itself ends a transaction of a halt. One that was cut
	// off cannot take effect any later.
	Expiry = 4 * time.Second
	// Limit is when a halt has either taken effect or never will. Whoever wants to trade
	// again waits for it.
	Limit = time.Minute
	// Late is when a halt is no longer what the person expected who pressed the button.
	Late = 10 * time.Second
	// Grace is what a halt has left once the process is told to stop.
	Grace = 5 * time.Second

	// Trusted halts wait at the same time in one process, each of another session, and
	// besides them this many of tickets that have not been seen here to belong to anybody.
	// Those must not take the place of a trader while the database cannot tell them apart.
	Trusted   = 12
	Strangers = 2

	first   = 100 * time.Millisecond
	longest = 2 * time.Second
	trust   = time.Hour
	retell  = 15 * time.Second
)

// ErrUnknown is a halt that was given up, or refused after an earlier try that may have been
// stored. It never carries what the last try said, which would look like an answer.
var ErrUnknown = errors.New("halt without a known result")

var errBroken = errors.New("halt broke off")

// Order is one press of the button. Text is whatever else it says. The same number from the
// same session with the same text is one halt, however often it arrives.
type Order struct {
	Request      id.Request
	Ticket       authn.Ticket
	Number, Text string
}

type key struct {
	site         id.Surface
	digest       [32]byte
	number, text string
}

func (o Order) key() key {
	return key{o.Request.Surface, [32]byte(o.Ticket.Digest()), o.Number, o.Text}
}

func (o Order) about() []any {
	return []any{"site", o.Request.Surface, "command", o.Number, "request", o.Request.RequestID}
}

// Try stores a halt once. The request says when it arrived.
type Try func(context.Context, id.Request) (any, error)

type flight struct {
	order Order
	try   Try
	again time.Time // The latest arrival that has joined, if any.
	known bool
	done  chan struct{}
	out   any
	err   error
}

// Runner holds every halt of a process that has not taken effect yet.
type Runner struct {
	// Refused tells a rule from a failure. Unsure tells a commit without an answer.
	Refused, Unsure func(error) bool
	// Record stores that a halt was given up.
	Record func(context.Context, Order) error

	once    sync.Once
	base    context.Context
	end     context.CancelFunc
	mu      sync.Mutex
	flights map[key]*flight
	seen    map[[32]byte]time.Time
	lost    []Order
	telling bool
	work    sync.WaitGroup
}

func (r *Runner) open() {
	r.once.Do(func() {
		r.base, r.end = context.WithCancel(context.Background())
		r.flights, r.seen = make(map[key]*flight), make(map[[32]byte]time.Time)
	})
}

// Trust remembers a session that the database has just confirmed.
func (r *Runner) Trust(t authn.Ticket) {
	r.open()
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	if _, ok := r.seen[[32]byte(t.Digest())]; !ok {
		maps.DeleteFunc(r.seen, func(_ [32]byte, at time.Time) bool { return now.Sub(at) > trust })
	}
	r.seen[[32]byte(t.Digest())] = now
}

// Do answers as soon as the halt is stored or refused, or when ctx ends. The halt goes on
// after that. It ends at Limit, and the end is reported. One that finds no place is not
// taken at all, and somebody has to know that too.
func (r *Runner) Do(ctx context.Context, o Order, try Try) (any, error) {
	r.open()
	f, err := r.join(o, try)
	if err != nil {
		slog.Error("急停未受理，请立即重试或由他人急停", o.about()...)
		return nil, err
	}
	select {
	case <-f.done:
		return f.out, f.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (r *Runner) join(o Order, try Try) (*flight, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	o.Request.Arrived = time.Now()
	k := o.key()
	if f := r.flights[k]; f != nil {
		f.again = o.Request.Arrived
		return f, nil
	}
	_, known := r.seen[k.digest]
	room := Strangers
	if known {
		room = Trusted
	}
	for other, f := range r.flights {
		if f.known == known {
			room--
		}
		// Whoever has a halt waiting may send it again, but not a second one.
		if other.site == k.site && other.digest == k.digest {
			room = 0
		}
	}
	if room <= 0 {
		return nil, id.ErrLimited
	}
	f := &flight{order: o, try: try, known: known, done: make(chan struct{})}
	r.flights[k] = f
	r.work.Go(func() { r.carry(k, f) })
	return f, nil
}

func (r *Runner) carry(k key, f *flight) {
	defer close(f.done)
	for {
		out, settled, err := r.round(f.order, f.try)
		r.mu.Lock()
		if settled || f.again.IsZero() || r.base.Err() != nil {
			delete(r.flights, k)
			r.mu.Unlock()
			f.out, f.err = out, err
			return
		}
		// Somebody has pressed the button again meanwhile, and has a minute of his own.
		f.order.Request.Arrived, f.again = f.again, time.Time{}
		r.mu.Unlock()
	}
}

// round is the minute of one arrival. It is settled unless it was given up.
func (r *Runner) round(o Order, try Try) (any, bool, error) {
	at, unsure := o.Request.Arrived, false
	about := append(o.about(), "arrived", at.UTC())
	for tries, pause := 1, first; ; tries, pause = tries+1, min(2*pause, longest) {
		ctx, cancel := context.WithTimeout(r.base, Attempt)
		out, err := attempt(ctx, o.Request, try)
		cut := ctx.Err() != nil
		cancel()
		if err == nil {
			if waited := time.Since(at); waited > Late {
				slog.Error("急停迟到生效，请核对到达之后的成交与外发", append(about, "waited", waited.Round(time.Millisecond), "tries", tries)...)
			}
			return out, true, nil
		}
		unknown := r.Unsure(err)
		// What could not be read in time may look like a rule.
		if !cut && !unknown && r.Refused(err) {
			if unsure {
				err = ErrUnknown
				slog.Error("急停结果未知，请按编号查询", append(about, "tries", tries)...)
			}
			return nil, true, err
		}
		unsure = unsure || unknown
		if time.Since(at)+pause > Limit-Attempt-Expiry || !r.wait(pause) {
			slog.Error("急停未生效，请重新急停并核对", append(about, "tries", tries, "stopping", r.base.Err() != nil)...)
			r.report(o)
			return nil, false, ErrUnknown
		}
	}
}

// attempt keeps a panic from ending the process, as the sites do for their own requests. It
// may hold a credential and is not logged.
func attempt(ctx context.Context, q id.Request, try Try) (out any, err error) {
	defer func() {
		if recover() != nil {
			out, err = nil, errBroken
		}
	}()
	return try(ctx, q)
}

func (r *Runner) wait(pause time.Duration) bool {
	select {
	case <-time.After(pause):
	case <-r.base.Done():
	}
	return r.base.Err() == nil
}

func (r *Runner) report(o Order) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lost = append(r.lost, o)
	if !r.telling {
		r.telling = true
		r.work.Go(r.tell)
	}
}

// tell records what was lost once the database is back. Only this is repeated for longer,
// and it stops nothing.
func (r *Runner) tell() {
	for {
		r.mu.Lock()
		if len(r.lost) == 0 {
			r.telling = false
			r.mu.Unlock()
			return
		}
		o := r.lost[0]
		r.mu.Unlock()
		ctx, cancel := context.WithTimeout(r.base, Attempt)
		err := r.Record(ctx, o)
		cancel()
		if err != nil {
			if r.wait(retell) {
				continue
			}
			return
		}
		r.mu.Lock()
		r.lost = r.lost[1:]
		r.mu.Unlock()
	}
}

// Serve runs the sites. A halt that is still waiting when they are told to stop has Grace,
// also after they have gone, and nothing of it remains when Serve returns.
func (r *Runner) Serve(ctx context.Context, sites func(context.Context) error) error {
	r.open()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	context.AfterFunc(ctx, func() { time.AfterFunc(Grace, r.end) })
	err := sites(ctx)
	stop()
	r.work.Wait()
	return err
}
