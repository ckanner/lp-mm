package hedge

import (
	"context"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// CommitHint is emitted only after COMMIT has succeeded. From is the earliest
// possible commit instant, not the receipt, callback or requeue timestamp.
type CommitHint struct {
	Key  risk.Key
	Fill string
	From time.Time
}

// WakeBatch is only a scheduling signal. It carries no quantity or permission
// to send. The current exposure and pending orders must always be reloaded
// under the position lock, including after a delayed receipt or restart.
type WakeBatch struct {
	Key   risk.Key
	From  time.Time
	Count int
}

// Coalesce groups committed fills on one instrument until the first fill's
// fixed deadline or a bounded group is ready. A duplicate can never extend
// the window. No caller waits for a target count beyond that deadline.
func Coalesce(ctx context.Context, input <-chan CommitHint, limit int, window time.Duration, now func() time.Time) (WakeBatch, error) {
	if input == nil || now == nil || limit < 1 || window < 0 || window >= time.Second {
		return WakeBatch{}, venue.ErrInvalid
	}
	var group WakeBatch
	seen := map[string]bool{}
	var timer *time.Timer
	var expires <-chan time.Time
	for {
		if err := ctx.Err(); err != nil {
			return WakeBatch{}, err
		}
		if group.Count > 0 {
			delay := group.From.Add(window).Sub(now())
			if delay <= 0 || group.Count >= limit {
				return group, nil
			}
			timer = time.NewTimer(delay)
			expires = timer.C
		}
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return WakeBatch{}, ctx.Err()
		case <-expires:
			return group, nil
		case event, open := <-input:
			if timer != nil {
				timer.Stop()
			}
			if !open && group.Count > 0 {
				return group, nil
			}
			if !open || !event.Key.Valid() || !token.MatchString(event.Fill) || event.From.IsZero() || event.From.After(now()) || group.Count > 0 && event.Key != group.Key {
				return WakeBatch{}, venue.ErrInvalid
			}
			if group.Count == 0 || event.From.Before(group.From) {
				group.Key, group.From = event.Key, event.From
			}
			seen[event.Fill] = true
			group.Count = len(seen)
		}
	}
}
