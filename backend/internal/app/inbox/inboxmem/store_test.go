package inboxmem_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox/inboxmem"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox/inboxtest"
)

func TestStore(t *testing.T) {
	now := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	retry := inbox.Retry{Limit: 4, First: time.Hour, Max: 3 * time.Hour, Lease: 5 * time.Hour}
	m := inboxmem.NewRetrying(retry, func() time.Time { return now })
	inboxtest.Store[*inboxmem.Tx]{
		Store: m, Within: m.Within, Grace: 20 * time.Millisecond, Retry: retry,
		Later:     func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil },
		Post:      func(_ context.Context, tx *inboxmem.Tx, effect string) error { tx.Post(effect); return nil },
		Effects:   func(context.Context) ([]string, error) { return m.Effects(), nil },
		Conflicts: func(_ context.Context, key inbox.Key) (int, error) { return m.Conflicts(key), nil },
		Questions: func(_ context.Context, q inbox.Lookup) (n int, _ error) {
			for _, q.Recorded = range []bool{false, true} {
				n += m.Questions()[q]
			}
			return n, nil
		},
	}.Run(t.Context(), t)
}

func TestMissingEvent(t *testing.T) {
	if _, err := inboxmem.New().Consume(t.Context(), inbox.Key{Provider: "simva", EventID: "none"}, nil); !errors.Is(err, inbox.ErrMissing) {
		t.Fatal(err)
	}
}
