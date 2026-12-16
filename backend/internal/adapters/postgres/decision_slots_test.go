package postgres

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func TestDecisionSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		tx := &fakeTx{t: t}
		store := NewTrading(tx)
		if !store.decisions.TryAcquire(3) || store.decisions.TryAcquire(1) {
			t.Fatal("expected two of five connections outside decision queue")
		}
		ticket := authn.Issue()
		pass := func(*Facts) error { return nil }
		for _, a := range []identity.Action{identity.Read, identity.Export, identity.Halt, identity.Desk} {
			if err := store.withDecisionSlot(ctx, a, ticket, pass); err != nil {
				t.Fatal(a, err)
			}
		}
		for _, a := range []identity.Action{identity.Quote, identity.Trade, identity.Manual} {
			before := time.Now()
			if err := store.withDecisionSlot(ctx, a, ticket, pass); !errors.Is(err, context.DeadlineExceeded) || time.Since(before) != 5*time.Second {
				t.Fatal("unexpected slot wait", a, err)
			}
		}
		waiting, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- store.withDecisionSlot(waiting, identity.Quote, ticket, pass) }()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) || tx.begin != 4 {
			t.Fatal("blocked request took a connection", err, tx.begin)
		}
		go func() { done <- store.withDecisionSlot(ctx, identity.Trade, ticket, pass) }()
		synctest.Wait()
		if tx.begin != 4 {
			t.Fatal("premature transaction")
		}
		store.decisions.Release(1)
		if err := <-done; err != nil || tx.commit != 5 {
			t.Fatal(err, tx.commit)
		}
		for _, fail := range []error{ErrCapacity, ErrInvalid, nil} {
			err := store.withDecisionSlot(ctx, identity.Trade, ticket, func(*Facts) error {
				if store.decisions.TryAcquire(1) {
					t.Fatal("slot released before transaction finished")
				}
				return fail
			})
			if !errors.Is(err, fail) {
				t.Fatal("transaction outcome changed", err, fail)
			}
		}
		store.decisions.Release(2)
		if !store.decisions.TryAcquire(3) || tx.rollback != 2 || tx.commit != 6 {
			t.Fatal("slot leak or wrong outcome", tx.rollback, tx.commit)
		}
		if err := New(tx).withDecisionSlot(ctx, identity.Quote, ticket, pass); err != nil {
			t.Fatal(err)
		}
	})
}

func TestSessionSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		tx := &fakeTx{t: t}
		s := NewTrading(tx)
		first, other := authn.Issue(), authn.Issue()
		release, err := s.sessions.acquire(ctx, first)
		if err != nil {
			t.Fatal(err)
		}
		if s.sessions.active[[32]byte(first.Digest())].turn.TryAcquire(1) {
			t.Fatal("same session admitted twice")
		}
		// A blocked admission, lookup and replay must not check out
		// connections. Another session can read using the same store.
		pass := func(*Facts) error { return nil }
		done := make(chan error, 3)
		go func() {
			_, err := s.Session(ctx, authReq, authPolicy, first, identity.Current)
			done <- err
		}()
		closing, cancel := context.WithCancel(ctx)
		go func() { done <- s.withDecisionSlot(closing, identity.Trade, first, pass) }()
		go func() { done <- s.withDecisionSlot(ctx, identity.Read, first, pass) }()
		synctest.Wait()
		if tx.begin != 0 || len(done) != 0 {
			t.Fatal("premature checkout")
		}
		if err := s.withDecisionSlot(ctx, identity.Read, other, pass); err != nil || tx.commit != 1 {
			t.Fatal("other session blocked", err)
		}
		cancel()
		synctest.Wait()
		if err := <-done; !errors.Is(err, context.Canceled) || len(s.sessions.active) != 1 {
			t.Fatal("waiter cancellation lost session slot", err)
		}
		for range 2 {
			if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal(err)
			}
		}
		go func() { done <- s.withDecisionSlot(ctx, identity.Read, first, pass) }()
		synctest.Wait()
		if tx.begin != 1 || len(done) != 0 {
			t.Fatal("active session released by another caller")
		}
		release()
		if err := <-done; err != nil || tx.commit != 2 || len(s.sessions.active) != 0 || !s.decisions.TryAcquire(3) {
			t.Fatal("slot leak or missing handoff", err)
		}
	})
}
