// Package simkit is the deterministic core of the local counterparties in
// adapters/sim*. Adapters may not import one another and this code performs no
// I/O, so it sits beside the ports it imitates.
//
// It is never a fallback for a missing provider configuration: every record it
// creates says so in its Env, and no setting changes that.
package simkit

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

const Env = ports.Simulated

// Reply is one injected transport fault. The Lost variants drop the request
// before it takes effect. The Executed variants lose only the answer. A caller
// cannot tell them apart, which is the point.
type Reply uint8

const (
	TimeoutExecuted Reply = iota + 1
	TimeoutLost
	UpstreamExecuted
	UpstreamLost
)

func (r Reply) err() error {
	if r == TimeoutExecuted || r == TimeoutLost {
		return ports.ErrTimeout
	}
	return ports.ErrUpstream
}

func (r Reply) lost() bool { return r == TimeoutLost || r == UpstreamLost }

// Core serializes one counterparty and scripts its replies. Now and Next are
// explicit, so equal scripts produce equal records.
type Core struct {
	mu      sync.Mutex
	now     func() time.Time
	next    func(kind string) string
	replies map[string][]Reply
	calls   map[string]int
}

func NewCore(now func() time.Time, next func(kind string) string) (*Core, error) {
	if now == nil || next == nil {
		return nil, ports.ErrInvalid
	}
	return &Core{now: now, next: next, replies: make(map[string][]Reply), calls: make(map[string]int)}, nil
}

// Sequence numbers records from one, namespaced by seed. Core calls it under
// its own lock, so do not share one sequence between counterparties.
func Sequence(seed uint64) func(kind string) string {
	n := 0
	return func(kind string) string {
		n++
		return fmt.Sprintf("sim-%d-%s-%d", seed, kind, n)
	}
}

// Now has the microsecond precision of the database.
func (c *Core) Now() time.Time { return c.now().UTC().Truncate(time.Microsecond) }

func (c *Core) NextID(kind string) string { return c.next(kind) }

// FailNext queues faults for the next calls of one operation.
func (c *Core) FailNext(op string, replies ...Reply) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.replies[op] = append(c.replies[op], replies...)
}

// Calls counts the requests a caller has issued, whether or not they arrived.
func (c *Core) Calls(op string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls[op]
}

// Call runs one provider request. A lost answer hides even a refusal.
func (c *Core) Call(ctx context.Context, op string, effect func() error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", ports.ErrUnknown, err)
	}
	c.calls[op]++
	var reply Reply
	if queue := c.replies[op]; len(queue) > 0 {
		reply, c.replies[op] = queue[0], queue[1:]
	}
	if reply.lost() {
		return reply.err()
	}
	if err := effect(); reply == 0 {
		return err
	}
	return reply.err()
}

// Script runs one step of the test plan under the same lock.
func (c *Core) Script(step func() error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return step()
}

// Inputs are bounded to 38 digits, so a sum of any realistic number of them
// stays inside the wider workspace. A broken fixture must stop the replay.
func exact(d amount.Decimal, err error) amount.Decimal {
	if err != nil {
		panic(err)
	}
	return d
}
