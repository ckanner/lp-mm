//go:build integration

package integration

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/deposits"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// movement is a question about a transfer that nobody here has a record of.
func movement(reference string) inbox.Lookup {
	return inbox.Lookup{Provider: "sim", Environment: "sandbox", Kind: ports.EventTransfer, Reference: reference,
		Transfer: ports.TransferID{Env: "sandbox", ProviderAccount: "vault", Asset: "USDT", Network: "TRC20", ExternalTxID: "tx-" + strings.ToLower(reference), LineIndex: 3}}
}

// ours is about a movement on our books.
func ours(reference string) inbox.Lookup {
	q := movement(reference)
	q.Recorded = true
	return q
}

var movements = postgres.Wanted{Provider: "sim", Environment: "sandbox", Kind: ports.EventTransfer}

// next gives the question that a worker gets, or an empty one.
func next(t *testing.T, s *postgres.Inbox, worker string, of postgres.Wanted) inbox.Question {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	q, found, err := s.Question(ctx, worker, of, time.Minute)
	requireOK(t, err)
	if found != (q.ID != 0) {
		t.Fatal("found", found, q)
	}
	return q
}

// What is on our books is asked about first, and messages about anything else can
// neither delay it nor take its room. Two workers never get the same question, and
// none waits for the other.
func TestWalletQuestionsNext(t *testing.T) {
	c := openInbox(t)
	ctx := t.Context()
	s := c.inbox(t, quick, c.keys.vault(t, 1))
	requireOK(t, s.Within(ctx, func(ctx context.Context, x inboxTx) error {
		for _, name := range []string{"T1", "T2", "T3"} {
			if noted, err := x.Trigger(ctx, movement(name), 2); err != nil || noted != (name != "T3") {
				t.Fatal(name, noted, err)
			}
		}
		later := ours("T5")
		later.Provider = "other"
		return errors.Join(x.Ask(ctx, ours("T3"), 0), x.Ask(ctx, ours("T4"), time.Hour), x.Ask(ctx, later, 0))
	}))
	c.past(t, "UPDATE channel_lookups SET due_at=due_at-interval '3 minutes' WHERE reference='T1'; UPDATE channel_lookups SET due_at=due_at-interval '2 minutes' WHERE reference='T2'")
	expect(t, c.b, "(SELECT recorded AND triggers=0 AND attempts=0 FROM channel_lookups WHERE reference='T3')")
	no := false
	strangers := movements
	strangers.Recorded = &no
	for _, of := range []postgres.Wanted{{Provider: "sim", Environment: "production", Kind: ports.EventTransfer}, {Provider: "sim", Environment: "sandbox", Kind: ports.EventPayout}} {
		if q := next(t, s, "w1", of); q.ID != 0 {
			t.Fatal("a question for somebody else", q)
		}
	}
	q := next(t, s, "w1", strangers)
	if want := movement("T1"); q.Lookup != want || q.Owner != "w1" || q.Attempt != 1 || time.Until(q.Until) < 30*time.Second {
		t.Fatal("not the one that has waited longest", q)
	}
	c.past(t, "UPDATE channel_lookups SET claimed_until=now()-interval '1 second' WHERE reference='T1'")
	// Somebody is about to take the first one.
	tx, err := c.a.Begin(ctx)
	requireOK(t, err)
	_, err = tx.Exec(ctx, "SELECT FROM channel_lookups WHERE reference='T3' FOR UPDATE")
	requireOK(t, err)
	if q := next(t, s, "w2", movements); q.Reference != "T1" || q.Attempt != 2 {
		t.Fatal("waited, or took another", q)
	}
	requireOK(t, tx.Rollback(ctx))
	if q := next(t, s, "w1", movements); q.Reference != "T3" || !q.Recorded {
		t.Fatal("a stranger before a record", q)
	}
	if q := next(t, s, "w1", movements); q.Reference != "T2" || q.Recorded {
		t.Fatal("given twice", q)
	}
	if q := next(t, s, "w1", movements); q.ID != 0 {
		t.Fatal("given before its time, or twice", q)
	}
}

// arrived is what the provider answers about a movement.
func arrived(q inbox.Lookup) inbox.Evidence {
	return inbox.Transfer("sim", ports.Transfer{ID: q.Transfer, Kind: ports.Deposit, Status: ports.Booked, Destination: "to", At: time.Now()})
}

// Whoever comes back after his time writes nothing, not even under the same name and
// with the same time on the clock. The other one has the answer as well.
func TestWalletQuestionsTakenOver(t *testing.T) {
	c := openInbox(t)
	ctx := t.Context()
	s := c.inbox(t, quick, c.keys.vault(t, 1))
	service := c.service(t, s, c.keys.sealer(t, 1), func(ctx context.Context, x inboxTx, change inbox.Change) (string, error) {
		return "booked", book(ctx, x, "deposit", "5")
	}, unheard)
	answer := func(q inbox.Question) error {
		return s.Within(ctx, func(ctx context.Context, x inboxTx) error {
			if _, err := service.merger.Apply(ctx, x, inbox.Source{Channel: inbox.Query}, arrived(q.Lookup)); err != nil {
				return err
			}
			return x.Settle(ctx, q, deposits.End{Result: "FINAL"})
		})
	}
	requireOK(t, s.Within(ctx, func(ctx context.Context, x inboxTx) error { return x.Ask(ctx, ours("T1"), 0) }))
	first := next(t, s, "w1", movements)
	c.past(t, "UPDATE channel_lookups SET claimed_until=now()-interval '1 second'")
	second := next(t, s, "w1", movements)
	c.past(t, "UPDATE channel_lookups SET claimed_until='"+first.Until.Format(time.RFC3339Nano)+"'")
	if err := answer(first); !errors.Is(err, inbox.ErrTaken) {
		t.Fatal("an answer that nobody waits for", err)
	}
	expect(t, c.b, "NOT EXISTS (SELECT FROM channel_facts) AND NOT EXISTS (SELECT FROM journals) AND (SELECT ended_at IS NULL AND attempts=2 FROM channel_lookups)")
	requireOK(t, answer(second))
	expect(t, c.b, "(SELECT count(*)=1 FROM channel_facts) AND (SELECT count(*)=1 FROM journals) AND (SELECT result='FINAL' AND claimed_by IS NULL FROM channel_lookups)")
	if err := answer(second); !errors.Is(err, inbox.ErrTaken) {
		t.Fatal("answered twice", err)
	}
	expect(t, c.b, "(SELECT count(*)=1 FROM journals)")
}

// If nobody can tell whether an answer has been stored, it is not written again: the
// question may be used up. Either everything is there, or the question is asked again
// after the lease.
func TestWalletQuestionsLostCommit(t *testing.T) {
	for _, stored := range []bool{true, false} {
		c := openInbox(t)
		ctx := t.Context()
		pool, s := c.watch(t)
		other := c.inbox(t, quick, c.keys.vault(t, 1))
		service := c.service(t, s, c.keys.sealer(t, 1), func(ctx context.Context, x inboxTx, change inbox.Change) (string, error) {
			return "booked", book(ctx, x, "deposit", "5")
		}, unheard)
		runs := 0
		answer := func(s *postgres.Inbox, q inbox.Question) error {
			return s.Within(ctx, func(ctx context.Context, x inboxTx) error {
				runs++
				if _, err := service.merger.Apply(ctx, x, inbox.Source{Channel: inbox.Query}, arrived(q.Lookup)); err != nil {
					return err
				}
				return x.Settle(ctx, q, deposits.End{Result: "FINAL"})
			})
		}
		requireOK(t, other.Within(ctx, func(ctx context.Context, x inboxTx) error { return x.Ask(ctx, ours("T1"), 0) }))
		q := next(t, other, "w1", movements)
		pool.commit = func(store func() error) error {
			if !stored {
				c.sever(t, pool)
				return store()
			}
			requireOK(t, store())
			return errors.New("the answer to a stored commit is lost")
		}
		if err := answer(s, q); !errors.Is(err, postgres.ErrCommitUnknown) || runs != 1 {
			t.Fatal("stored", stored, "runs", runs, err)
		}
		if !stored {
			expect(t, c.b, "NOT EXISTS (SELECT FROM channel_facts) AND NOT EXISTS (SELECT FROM journals) AND (SELECT ended_at IS NULL FROM channel_lookups)")
			c.past(t, "UPDATE channel_lookups SET claimed_until=now()-interval '1 second'")
			requireOK(t, answer(other, next(t, other, "w2", movements)))
		}
		expect(t, c.b, "(SELECT count(*)=1 FROM channel_facts) AND (SELECT count(*)=1 FROM journals) AND (SELECT count(*)=1 AND bool_and(result='FINAL') FROM channel_lookups)")
		if q := next(t, other, "w2", movements); q.ID != 0 {
			t.Fatal("asked again", q)
		}
	}
}
