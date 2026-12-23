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
	m := inboxmem.New()
	inboxtest.Store[*inboxmem.Tx]{
		Store: m, Within: m.Within, Grace: 20 * time.Millisecond,
		Post:      func(_ context.Context, tx *inboxmem.Tx, effect string) error { tx.Post(effect); return nil },
		Effects:   func(context.Context) ([]string, error) { return m.Effects(), nil },
		Conflicts: func(_ context.Context, key inbox.Key) (int, error) { return m.Conflicts(key), nil },
	}.Run(t.Context(), t)
}

func TestMissingEvent(t *testing.T) {
	if _, err := inboxmem.New().Consume(t.Context(), inbox.Key{Provider: "simva", EventID: "none"}, nil); !errors.Is(err, inbox.ErrMissing) {
		t.Fatal(err)
	}
}
