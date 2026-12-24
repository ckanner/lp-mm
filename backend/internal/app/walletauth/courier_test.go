package walletauth

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/mail"
)

// tray offers one letter per entry of errs and stops the courier afterwards.
type tray struct {
	stop      context.CancelFunc
	errs      []error
	claimErr  error
	settleErr error
	attempt   int
	sent      []string
	outcomes  []Outcome
	during    func()
}

func (b *tray) Claim(context.Context) (Job, bool, error) {
	if b.claimErr != nil {
		err := b.claimErr
		b.claimErr = nil
		return Job{}, false, err
	}
	if len(b.errs) == 0 {
		return Job{}, false, nil
	}
	b.attempt++
	return Job{Message: mail.Message{MessageID: "M1"}, Attempt: b.attempt}, true, nil
}
func (b *tray) Settle(ctx context.Context, j Job, o Outcome) error {
	if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil {
		return errors.New("no time to settle")
	}
	b.outcomes = append(b.outcomes, o)
	return b.settleErr
}
func (b *tray) Send(ctx context.Context, m mail.Message) (mail.Receipt, error) {
	if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil {
		return mail.Receipt{}, errors.New("no limit")
	}
	if b.during != nil {
		b.during()
	}
	b.sent = append(b.sent, m.MessageID)
	err := b.errs[0]
	b.errs = b.errs[1:]
	return mail.Receipt{}, err
}

func runCourier(t *testing.T, b *tray) (codes []string, waits int) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b.stop = cancel
	c := Courier{Outbox: b, Sender: b, Timeout: time.Second, Idle: time.Second, Report: func(code string) { codes = append(codes, code) },
		Wait: func(_ context.Context, d time.Duration) {
			waits++
			if d != time.Second || len(b.errs) == 0 && b.claimErr == nil {
				cancel()
			}
		}}
	if err := c.Run(ctx); err != nil {
		t.Fatal(err)
	}
	return codes, waits
}

func TestCourier(t *testing.T) {
	b := &tray{claimErr: errStore, errs: []error{nil, ports.ErrInvalid, ports.ErrConflict, ports.ErrTimeout, ports.ErrUpstream, ports.ErrUnknown, errStore, ports.ErrUnknown}}
	codes, waits := runCourier(t, b)
	want := []Outcome{{Status: "SENT"}, {Status: "FAILED", Code: "REFUSED"}, {Status: "FAILED", Code: "REFUSED"},
		{Status: "PENDING", Code: "TIMEOUT", Delay: 4 * time.Minute}, {Status: "PENDING", Code: "SERVER_ERROR", Delay: 8 * time.Minute},
		{Status: "PENDING", Code: "UNKNOWN", Delay: 16 * time.Minute}, {Status: "PENDING", Code: "UNKNOWN", Delay: 16 * time.Minute}, {Status: "PENDING", Code: "UNKNOWN", Delay: 16 * time.Minute}}
	if !slices.Equal(b.outcomes, want) || waits != 2 || len(b.sent) != 8 {
		t.Fatal(b.outcomes, waits, b.sent)
	}
	if !slices.Equal(codes, []string{"OUTBOX_UNAVAILABLE", "MAIL_REFUSED", "MAIL_REFUSED", "MAIL_TIMEOUT", "MAIL_SERVER_ERROR", "MAIL_UNKNOWN", "MAIL_UNKNOWN", "MAIL_UNKNOWN"}) {
		t.Fatal(codes)
	}
	if backoff(0) != 30*time.Second || backoff(1) != 30*time.Second || backoff(2) != time.Minute {
		t.Fatal("wrong delays")
	}
}

// The process stops while a letter is on its way. Its outcome is still stored.
func TestCourierStops(t *testing.T) {
	b := &tray{errs: []error{nil, nil}, settleErr: errStore}
	b.during = func() { b.stop() }
	codes, _ := runCourier(t, b)
	if len(b.sent) != 1 || !slices.Equal(b.outcomes, []Outcome{{Status: "SENT"}}) || len(codes) != 0 {
		t.Fatal(b.sent, b.outcomes, codes)
	}
}
