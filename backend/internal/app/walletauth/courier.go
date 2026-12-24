package walletauth

import (
	"context"
	"errors"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/mail"
)

// Job is a letter that this process may send until its lease ends.
type Job struct {
	ports.Redacted
	Message mail.Message
	Attempt int
}

// Outcome of one attempt. Open means that nobody knows, or that the server may
// take the letter later. The same letter goes out again under the same number.
type Outcome struct {
	Status string // SENT, FAILED or PENDING.
	Code   string
	Delay  time.Duration
}

// Claimed is what one look into the outbox has found.
type Claimed int

const (
	Nothing Claimed = iota // Nothing is due.
	Ended                  // A letter that nobody can use any more. The next one may be due.
	Held                   // This process has the job.
)

type Outbox interface {
	Claim(context.Context) (Job, Claimed, error)
	// Settle turns an open outcome of the last attempt into a failure.
	Settle(context.Context, Job, Outcome) error
}

// Courier sends what was committed. It never renders and never makes a token.
type Courier struct {
	Outbox  Outbox
	Sender  mail.Sender
	Timeout time.Duration // Of one attempt, shorter than the lease.
	Idle    time.Duration
	Wait    func(context.Context, time.Duration)
	// Report receives a code, never an address or a text.
	Report func(code string)
}

// Run ends with ctx. A letter in flight is settled first.
func (c Courier) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		job, found, err := c.Outbox.Claim(ctx)
		if err == nil && found == Held {
			err = c.deliver(ctx, job)
		}
		if err != nil && ctx.Err() == nil {
			c.Report("OUTBOX_UNAVAILABLE")
		}
		if err != nil || found == Nothing {
			c.Wait(ctx, c.Idle)
		}
	}
	return nil
}

func (c Courier) deliver(ctx context.Context, job Job) error {
	keep := context.WithoutCancel(ctx)
	attempt, cancel := context.WithTimeout(keep, c.Timeout)
	_, err := c.Sender.Send(attempt, job.Message)
	cancel()
	out := Outcome{Status: "SENT"}
	switch {
	case errors.Is(err, ports.ErrInvalid), errors.Is(err, ports.ErrConflict):
		out = Outcome{Status: "FAILED", Code: "REFUSED"}
	case errors.Is(err, ports.ErrTimeout):
		out = Outcome{Status: "PENDING", Code: "TIMEOUT", Delay: backoff(job.Attempt)}
	case errors.Is(err, ports.ErrUpstream):
		out = Outcome{Status: "PENDING", Code: "SERVER_ERROR", Delay: backoff(job.Attempt)}
	case err != nil:
		out = Outcome{Status: "PENDING", Code: "UNKNOWN", Delay: backoff(job.Attempt)}
	}
	if out.Code != "" {
		c.Report("MAIL_" + out.Code)
	}
	settle, cancel := context.WithTimeout(keep, c.Timeout)
	defer cancel()
	return c.Outbox.Settle(settle, job, out)
}

func backoff(attempt int) time.Duration {
	return 30 * time.Second << min(max(attempt-1, 0), 5)
}
