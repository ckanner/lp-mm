package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// Results of a question. The others of channel_lookups belong to transfers.
const (
	lookupFinal     = "FINAL"
	lookupDivergent = "DIVERGENT"
	lookupClosed    = "CLOSED"
	lookupMissing   = "NOT_FOUND"
	lookupMismatch  = "MISMATCH"
)

// withdrawn is a refusal that also takes back what the transaction has written.
type withdrawn struct{ walletauth.Refusal }

// guard lets one transaction at a time work on the business record of that name.
// It comes before the fact, the records, the accounts and the ledger. The question
// comes after all of them.
func (f *Facts) guard(ctx context.Context, entity, name string) error {
	return f.q.GuardChannel(ctx, db.GuardChannelParams{EntityID: entity, Name: name})
}

// inquiry is a question while somebody has it.
type inquiry struct {
	id      int64
	by      string
	attempt int32
}

// answer is the last write of a transaction with an answer. The caller decides
// whether that was the last word: without a result the question goes on after the
// wait. Either way it is asked again after the gap if a message has come in between.
func (f *Facts) answer(ctx context.Context, q inquiry, result string, wait time.Duration) error {
	n, err := f.q.SettleChannelLookup(ctx, db.SettleChannelLookupParams{LookupID: q.id, ClaimedBy: q.by, Attempt: q.attempt,
		Result: pgtype.Text{String: result, Valid: result != ""}, WaitUs: wait.Microseconds(), GapUs: inbox.Gap.Microseconds()})
	if err == nil && n != 1 {
		err = withdrawn{walletauth.ErrConflict}
	}
	return err
}

// Guard implements inbox.Facts.
func (x *InboxTx) Guard(ctx context.Context, name string) error {
	return x.fail(x.guard(ctx, x.entity, name))
}

// Trigger implements inbox.Facts. Two messages about different things may both
// take the last room, which does no harm.
func (x *InboxTx) Trigger(ctx context.Context, q inbox.Lookup, room int) (bool, error) {
	n, err := x.q.AskChannelLookup(ctx, db.AskChannelLookupParams{EntityID: x.entity, Provider: q.Provider, Environment: q.Environment, Kind: string(q.Kind),
		Reference: q.Reference, Recorded: q.Recorded, Triggers: 1, GapUs: inbox.Gap.Microseconds(), Room: int32(min(room, 1<<30))})
	return n == 1, x.fail(err)
}
