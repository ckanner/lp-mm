package postgres

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/deposits"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Results of a question. The others of channel_lookups are in package deposits.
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
func (f *Facts) answer(ctx context.Context, q inquiry, end deposits.End) error {
	n, err := f.q.SettleChannelLookup(ctx, db.SettleChannelLookupParams{LookupID: q.id, ClaimedBy: q.by, Attempt: q.attempt,
		Missed: end.Missed, Returned: end.Returned, Result: pgtype.Text{String: end.Result, Valid: end.Result != ""}, WaitUs: end.Wait.Microseconds(), GapUs: inbox.Gap.Microseconds()})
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
	n, err := x.ask(ctx, q, db.AskChannelLookupParams{Recorded: q.Recorded, Triggers: 1, Room: int32(min(room, 1<<30))})
	return n == 1, x.fail(err)
}

// Ask is a question of our own, in the transaction that needs the answer. There is always
// room for it, and it becomes due after the wait, or when somebody has asked for earlier.
// It counts as no message, unless somebody has decided to ask: an answer that is on its
// way already does not know of the case and must not end the question.
func (x *InboxTx) Ask(ctx context.Context, q inbox.Lookup, wait time.Duration, cases ...int64) error {
	_, err := x.ask(ctx, q, db.AskChannelLookupParams{Recorded: q.Recorded, CaseIds: cases, Triggers: int32(min(len(cases), 1)), Room: math.MaxInt32, WaitUs: wait.Microseconds()})
	return x.fail(err)
}

func (x *InboxTx) ask(ctx context.Context, q inbox.Lookup, p db.AskChannelLookupParams) (int64, error) {
	p.EntityID, p.Provider, p.Environment, p.Kind, p.Reference, p.GapUs = x.entity, q.Provider, q.Environment, string(q.Kind), q.Reference, inbox.Gap.Microseconds()
	if id := q.Transfer; id != (ports.TransferID{}) {
		if id.LineIndex > math.MaxInt32 {
			return 0, ErrInvalid
		}
		text := func(s string) pgtype.Text { return pgtype.Text{String: s, Valid: true} }
		p.ProviderAccount, p.Asset, p.Network, p.ExternalTxID = text(id.ProviderAccount), text(id.Asset), text(id.Network), text(ports.TransactionID(id.Network, id.ExternalTxID))
		p.LineIndex = pgtype.Int4{Int32: int32(id.LineIndex), Valid: true}
	}
	return x.q.AskChannelLookup(ctx, p)
}

// Settle is the last write of a transaction with an answer, see answer. If somebody
// else has the question by now, it is ErrTaken and nothing of the transaction stays.
func (x *InboxTx) Settle(ctx context.Context, q inbox.Question, end deposits.End) error {
	err := x.answer(ctx, inquiry{q.ID, q.Owner, q.Attempt}, end)
	if _, gone := errors.AsType[withdrawn](err); gone {
		err = inbox.ErrTaken
	}
	return x.fail(err)
}

// Wanted is what a worker can ask about. Recorded limits it to one of the two kinds
// of question.
type Wanted struct {
	Provider, Environment string
	Kind                  ports.EventKind
	Recorded              *bool
}

// Question gives the worker the next one that is due, for the time of the lease. The
// provider is asked afterwards, outside of any transaction. What an unknown commit
// has claimed is due again after the lease.
func (s *Inbox) Question(ctx context.Context, worker string, of Wanted, lease time.Duration) (out inbox.Question, found bool, err error) {
	if !identifier.MatchString(worker) || lease <= 0 {
		return out, false, inbox.ErrInvalid
	}
	err = s.transact(ctx, false, func(x *InboxTx) error {
		out, found = inbox.Question{}, false
		p := db.NextChannelLookupParams{EntityID: x.entity, Provider: of.Provider, Environment: of.Environment, Kind: string(of.Kind)}
		if of.Recorded != nil {
			p.Recorded = pgtype.Bool{Bool: *of.Recorded, Valid: true}
		}
		row, err := x.q.NextChannelLookup(ctx, p)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return x.fail(err)
		}
		claim, err := x.q.ClaimChannelLookup(ctx, db.ClaimChannelLookupParams{LookupID: row.LookupID, ClaimedBy: worker, LeaseUs: lease.Microseconds()})
		about := inbox.Lookup{Provider: of.Provider, Environment: of.Environment, Kind: of.Kind, Reference: row.Reference, Recorded: row.Recorded}
		if row.ExternalTxID != "" {
			about.Transfer = ports.TransferID{Env: of.Environment, ProviderAccount: row.ProviderAccount, Asset: row.Asset, Network: row.Network,
				ExternalTxID: row.ExternalTxID, LineIndex: uint32(row.LineIndex)}
		}
		out, found = inbox.Question{Lookup: about, ID: row.LookupID, Owner: worker, Attempt: claim.Attempts, Misses: claim.Misses, Until: moment(claim.ClaimedUntil), Cases: claim.CaseIds}, true
		return x.fail(err)
	})
	if err != nil {
		return inbox.Question{}, false, err
	}
	return out, found, nil
}
