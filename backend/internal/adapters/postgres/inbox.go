package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

// Inbox implements inbox.Store for one legal entity. Any number of processes may
// share the tables.
type Inbox struct {
	store  *Store
	entity string
	vault  *Vault
	retry  inbox.Retry
}

// InboxTx is the transaction a handler works in. Journals written through Facts
// commit together with the fact, the result and the PROCESSED state. Lock order:
// the event, the guard, the fact, the rows of the business, the ledger accounts and
// at last the question.
type InboxTx struct {
	*Facts
	entity string
}

const (
	codeKeyMissing  = "KEY_MISSING"
	codeInterrupted = "INTERRUPTED"
	codeFailed      = "HANDLER_FAILED"
	// How often one call runs a transaction that the database keeps rolling back.
	inboxTries = 3
	// The receiver of a deposit has become known since it was looked up.
	receiverChanged = "wallet_deposit_receiver"
)

// NewInbox refuses to work without keys or without a retry policy.
func NewInbox(store *Store, entity string, vault *Vault, retry inbox.Retry) (*Inbox, error) {
	if !vault.usable() {
		return nil, ErrVaultKeys
	}
	if store == nil || !identifier.MatchString(entity) || !retry.Valid() {
		return nil, inbox.ErrUnconfigured
	}
	return &Inbox{store, entity, vault, retry}, nil
}

// Within runs one transaction that belongs to no event, for example to Apply a
// synchronous answer. After a deadlock it runs do again, so do may not send
// anything. After ErrCommitUnknown the caller applies the same observation again.
func (s *Inbox) Within(ctx context.Context, do func(context.Context, *InboxTx) error) error {
	return s.transact(ctx, false, func(x *InboxTx) error { return do(ctx, x) })
}

// transact repeats what the database is known to have rolled back. With lookup,
// do starts from the locked event. That lock shows how an unknown commit ended,
// so do may run again after one too.
func (s *Inbox) transact(ctx context.Context, lookup bool, do func(*InboxTx) error) error {
	return s.store.repeat(ctx, lookup, func(f *Facts) error { return do(&InboxTx{f, s.entity}) })
}

func (s *Store) repeat(ctx context.Context, lookup bool, do func(*Facts) error) error {
	return retry(ctx, lookup, func() error { return s.WithinFacts(ctx, do) })
}

func retry(ctx context.Context, lookup bool, run func() error) error {
	for try := 1; ; try++ {
		err := run()
		var refused *pgconn.PgError
		again := errors.As(err, &refused) && (refused.Code == "40001" || refused.Code == "40P01" || refused.ConstraintName == receiverChanged) || lookup && errors.Is(err, ErrCommitUnknown) || try < stopTries && errors.Is(err, errStopHeld)
		if !again || try == inboxTries {
			return err
		}
		// Let the other one finish. Started again at once, this one could take the
		// same lock first and end in the same deadlock.
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Duration(try) * 50 * time.Millisecond):
		}
	}
}

// fail also stops the commit if a handler ignores the error.
func (x *InboxTx) fail(err error) error {
	if err != nil {
		x.failure = classify(err)
	}
	return x.failure
}

func (x *InboxTx) event(ctx context.Context, key inbox.Key) (db.LockChannelEventRow, error) {
	row, err := x.q.LockChannelEvent(ctx, db.LockChannelEventParams{EntityID: x.entity, Provider: key.Provider, EventID: key.EventID})
	if errors.Is(err, pgx.ErrNoRows) {
		return row, inbox.ErrMissing
	}
	return row, err
}

func stamp(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t.UTC(), Valid: !t.IsZero()}
}

func moment(t pgtype.Timestamptz) time.Time {
	if !t.Valid {
		return time.Time{}
	}
	return t.Time.UTC()
}

// evidence is what the message was read as. The columns beside it are copies for
// people and lack the values that need protection.
type evidence struct {
	Stage                  inbox.Stage
	Outcome                string
	Progress               string
	Registered, Unverified bool
	At, OccurredAt         time.Time
	CostAsset, Cost        string
	Detail, Content        map[string]string
}

func record(key inbox.Key, row db.LockChannelEventRow) inbox.Record {
	r := inbox.Record{State: inbox.State(row.State), Attempts: int(row.Attempts), Result: inbox.Result{
		Disposition: inbox.Disposition(row.Disposition), Reference: row.Reference, Unverified: row.Unverified, CostConflict: row.CostConflict}}
	r.Event.Key, r.Event.Kind, r.Event.Fact.Subject = key, ports.EventKind(row.Kind), row.Subject
	return r
}

// about turns missing keys into one error that names the event and all of them.
// Until they are back nothing else can be said about it.
func about(subject string, errs ...error) error {
	var missing []int32
	for _, err := range errs {
		if gone, ok := errors.AsType[*inbox.Incomparable](err); ok {
			missing = append(missing, gone.Missing...)
		}
	}
	if missing == nil {
		return errors.Join(errs...)
	}
	slices.Sort(missing)
	return &inbox.Incomparable{Subject: subject, Missing: slices.Compact(missing)}
}

func (s *Inbox) open(key inbox.Key, row db.LockChannelEventRow) (inbox.Event, error) {
	e := record(key, row).Event
	at := place{eventsTable, s.entity, key, row.Kind, row.Subject}
	raw, one := s.vault.open(at, "raw", row.RawKeyVersion, row.RawCipher)
	seen, two := s.vault.open(at, "evidence", row.EvidenceKeyVersion, row.EvidenceCipher)
	var name []byte
	var three error
	if row.CounterpartyCipher != nil {
		name, three = s.vault.open(at, "counterparty", row.CounterpartyKeyVersion, row.CounterpartyCipher)
	}
	if err := about(row.Subject, one, two, three); err != nil {
		return e, err
	}
	var x evidence
	unread := json.Unmarshal(seen, &x)
	progress, short := amount.Parse(x.Progress, 18)
	cost, wrong := amount.Parse(x.Cost, 18)
	if errors.Join(unread, short, wrong) != nil {
		return e, errTampered // Their own text could quote the content.
	}
	e.Raw, e.Digest, e.OccurredAt, e.Detail, e.Counterparty = raw, sha256.Sum256(raw), x.OccurredAt, x.Detail, ports.NewSecret(string(name))
	e.Content = make(map[string]ports.Secret, len(x.Content))
	for name, value := range x.Content {
		e.Content[name] = ports.NewSecret(value)
	}
	e.Fact = inbox.Fact{Subject: row.Subject, Stage: x.Stage, Outcome: x.Outcome, Progress: progress, Registered: x.Registered, Unverified: x.Unverified,
		At: x.At, Cost: ports.Money{Asset: x.CostAsset, Value: cost}}
	return e, nil
}

func (s *Inbox) sealed(e inbox.Event) (db.StoreChannelEventParams, error) {
	f := e.Fact
	x := evidence{Stage: f.Stage, Outcome: f.Outcome, Progress: f.Progress.String(), Registered: f.Registered, Unverified: f.Unverified, At: f.At,
		CostAsset: f.Cost.Asset, Cost: f.Cost.Value.String(), OccurredAt: e.OccurredAt, Detail: e.Detail, Content: make(map[string]string, len(e.Content))}
	for name, value := range e.Content {
		x.Content[name] = value.Reveal()
	}
	seen, err := json.Marshal(x)
	if err != nil {
		return db.StoreChannelEventParams{}, inbox.ErrInvalid // A time beyond the year 9999.
	}
	shown := make(map[string]string, len(e.Detail))
	for name, value := range e.Detail {
		shown[name] = strings.ReplaceAll(value, "\x00", string(utf8.RuneError)) // jsonb cannot hold it.
	}
	detail, _ := json.Marshal(shown)
	sum, _ := s.vault.sum(e.Key, s.vault.current, e.Digest) // The current key is there.
	at := place{eventsTable, s.entity, e.Key, string(e.Kind), f.Subject}
	out := db.StoreChannelEventParams{Provider: e.Key.Provider, EventID: e.Key.EventID, EntityID: s.entity, Kind: string(e.Kind), Subject: f.Subject,
		ContentHmac: sum, KeyVersion: s.vault.current, RawCipher: s.vault.close(at, "raw", e.Raw), Detail: detail,
		EvidenceCipher: s.vault.close(at, "evidence", seen), OccurredAt: stamp(e.OccurredAt)}
	if e.Counterparty != (ports.Secret{}) {
		out.CounterpartyCipher = s.vault.close(at, "counterparty", []byte(e.Counterparty.Reveal()))
		out.CounterpartyKeyVersion = pgtype.Int4{Int32: s.vault.current, Valid: true}
	}
	return out, nil
}

// Receive implements inbox.Store.
func (s *Inbox) Receive(ctx context.Context, e inbox.Event) (inbox.Record, error) {
	row, err := s.sealed(e)
	if err != nil {
		return inbox.Record{}, err
	}
	var out inbox.Record
	conflict := false
	err = s.transact(ctx, true, func(x *InboxTx) error {
		out, conflict = inbox.Record{Event: e, State: inbox.Received}, false
		if n, err := x.q.StoreChannelEvent(ctx, row); err != nil || n == 1 {
			return x.fail(err)
		}
		old, err := x.event(ctx, e.Key)
		if errors.Is(err, inbox.ErrMissing) {
			conflict = true // The number belongs to another entity. Nothing about it is told.
			return nil
		}
		if err != nil {
			return err
		}
		// Under another key the same content would look different.
		sum, err := s.vault.sum(e.Key, old.ContentHmacKeyVersion, e.Digest)
		if err != nil {
			return about(old.Subject, err)
		}
		if bytes.Equal(sum, old.ContentHmac) {
			out = record(e.Key, old)
			out.Event = e
			return nil
		}
		conflict = true
		at := place{conflictsTable, s.entity, e.Key, old.Kind, old.Subject}
		return x.fail(x.q.StoreChannelConflict(ctx, db.StoreChannelConflictParams{Provider: e.Key.Provider, EventID: e.Key.EventID,
			ContentHmac: sum, ContentHmacKeyVersion: old.ContentHmacKeyVersion, RawCipher: s.vault.close(at, "raw", e.Raw), RawKeyVersion: s.vault.current}))
	})
	switch {
	case errors.Is(err, ErrInvalid):
		return inbox.Record{}, errors.Join(inbox.ErrInvalid, err)
	case err != nil:
		return inbox.Record{}, err
	case conflict:
		return inbox.Record{}, inbox.ErrConflict
	}
	return out, nil
}

// Consume uses up to three transactions. The first one counts the attempt, or
// an event that kills the process would never stop. The second one holds all
// effects and the result. After a failure the third one says when to try again.
func (s *Inbox) Consume(ctx context.Context, key inbox.Key, apply func(context.Context, *InboxTx, inbox.Event) (inbox.Result, error)) (inbox.Record, error) {
	var r inbox.Record
	var row db.LockChannelEventRow
	attempt, dead := 0, false // No attempt of its own while another one holds the event.
	err := s.transact(ctx, false, func(x *InboxTx) (err error) {
		attempt, dead = 0, false
		if row, err = x.event(ctx, key); err != nil {
			return err
		}
		r = record(key, row)
		if r.State != inbox.Received || row.Busy {
			return nil // The attempt under way has been counted.
		}
		if int(row.Failures) >= s.retry.Limit {
			dead = true // The last attempt has never come back.
			return x.fail(x.q.SuspendChannelEvent(ctx, db.SuspendChannelEventParams{EntityID: s.entity, Provider: key.Provider, EventID: key.EventID}))
		}
		r.Attempts++
		attempt = r.Attempts
		return x.fail(x.q.BeginChannelAttempt(ctx, db.BeginChannelAttemptParams{EntityID: s.entity, Provider: key.Provider, EventID: key.EventID,
			LeaseUs: s.retry.Lease.Microseconds(), DelayUs: s.retry.Delay(r.Attempts).Microseconds()}))
	})
	if err != nil {
		return r, err
	}
	if dead || r.State == inbox.Suspended {
		r.State = inbox.Suspended
		return r, inbox.ErrSuspended
	}
	e, err := s.open(key, row)
	r.Event = e
	if r.State == inbox.Processed {
		r.Replay = true
		return r, err
	}
	if err == nil {
		err = s.transact(ctx, true, func(x *InboxTx) error {
			now, err := x.event(ctx, key)
			if err != nil {
				return err
			}
			r = record(key, now)
			r.Event, r.Replay = e, r.State == inbox.Processed
			if r.State != inbox.Received {
				return nil // Somebody else was faster, or the commit had worked after all.
			}
			result, err := apply(ctx, x, e)
			if err != nil {
				return err
			}
			r.State, r.Result = inbox.Processed, result
			return x.fail(x.q.FinishChannelEvent(ctx, db.FinishChannelEventParams{Disposition: string(result.Disposition), Reference: result.Reference,
				Unverified: result.Unverified, CostConflict: result.CostConflict, EntityID: s.entity, Provider: key.Provider, EventID: key.EventID}))
		})
	}
	if err != nil {
		r.State, r.Result, r.Replay = inbox.Received, inbox.Result{}, false
		if attempt == 0 {
			return r, err // Whoever holds the event reports for itself.
		}
		state, lost := s.Fail(ctx, key, attempt, err)
		if state == inbox.Suspended {
			r.State = state
		}
		return r, errors.Join(err, lost)
	}
	if r.State == inbox.Suspended {
		return r, inbox.ErrSuspended
	}
	return r, nil
}

// Fail implements inbox.Store. It works also after the caller has given up. If it
// cannot be written, the lease and the delay from before the attempt still hold.
func (s *Inbox) Fail(ctx context.Context, key inbox.Key, attempt int, cause error) (state inbox.State, err error) {
	report := db.FailChannelAttemptParams{EntityID: s.entity, Provider: key.Provider, EventID: key.EventID, Attempt: int32(min(attempt, 1<<30)), Code: codeFailed,
		DelayUs: s.retry.Delay(attempt).Microseconds(), FailureLimit: int32(min(s.retry.Limit, 1<<30))}
	switch {
	case errors.Is(cause, inbox.ErrIncomparable):
		report.Code, report.Refund = codeKeyMissing, 1
	case ctx.Err() != nil:
		report.Code = codeInterrupted
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err = s.transact(ctx, true, func(x *InboxTx) error {
		now, err := x.q.FailChannelAttempt(ctx, report)
		if errors.Is(err, pgx.ErrNoRows) {
			// Replaced, or an unknown commit had worked after all.
			row, err := x.event(ctx, key)
			state = inbox.State(row.State)
			return err
		}
		state = inbox.State(now)
		return x.fail(err)
	})
	return state, err
}

// Pending implements inbox.Store.
func (s *Inbox) Pending(ctx context.Context, limit int) (out []inbox.Key, err error) {
	err = s.transact(ctx, false, func(x *InboxTx) error {
		out = nil
		rows, err := x.q.PendingChannelEvents(ctx, db.PendingChannelEventsParams{EntityID: s.entity, Page: page(limit)})
		for _, r := range rows {
			out = append(out, inbox.Key{Provider: r.Provider, EventID: r.DeliveryEventID})
		}
		return x.fail(err)
	})
	return out, err
}

// Claim implements inbox.Store. What an unknown commit has claimed is due again
// after the lease.
func (s *Inbox) Claim(ctx context.Context, limit int) (out []inbox.Key, err error) {
	err = s.transact(ctx, false, func(x *InboxTx) error {
		out = nil
		rows, err := x.q.ClaimChannelEvents(ctx, db.ClaimChannelEventsParams{EntityID: s.entity, Page: page(limit), LeaseUs: s.retry.Lease.Microseconds()})
		for _, r := range rows {
			out = append(out, inbox.Key{Provider: r.Provider, EventID: r.DeliveryEventID})
		}
		return x.fail(err)
	})
	return out, err
}

func page(limit int) int32 { return int32(min(max(limit, 0), 1000)) }

// Release implements inbox.Store.
func (s *Inbox) Release(ctx context.Context, key inbox.Key, by, reference string) error {
	if !identifier.MatchString(by) || !identifier.MatchString(reference) {
		return inbox.ErrInvalid
	}
	return s.transact(ctx, true, func(x *InboxTx) error {
		row, err := x.event(ctx, key)
		if err != nil {
			return err
		}
		if inbox.State(row.State) == inbox.Processed {
			return inbox.ErrInvalid
		}
		return x.fail(x.q.ReleaseChannelEvent(ctx, db.ReleaseChannelEventParams{ReleasedBy: by, ReleaseReference: reference,
			EntityID: s.entity, Provider: key.Provider, EventID: key.EventID}))
	})
}

// Backlog is for the monitor. Suspended or KeyMissing above zero needs a person.
func (s *Inbox) Backlog(ctx context.Context) (out inbox.Backlog, err error) {
	err = s.transact(ctx, false, func(x *InboxTx) error {
		row, err := x.q.ChannelBacklog(ctx, s.entity)
		out = inbox.Backlog{Waiting: row.Waiting, KeyMissing: row.KeyMissing, Suspended: row.Suspended, Oldest: moment(row.Oldest)}
		return x.fail(err)
	})
	return out, err
}

var stages = []string{"NONE", "PLANNED", "OPEN", "FINAL"}

// Fact locks the subject until the transaction ends. The placeholder comes
// first, because a row that does not exist cannot be locked. The seals are read
// by a statement of their own that starts after the wait.
func (x *InboxTx) Fact(ctx context.Context, subject string) (inbox.Fact, error) {
	if err := x.q.OpenChannelFact(ctx, db.OpenChannelFactParams{EntityID: x.entity, Subject: subject}); err != nil {
		return inbox.Fact{}, x.fail(err)
	}
	row, err := x.q.LockChannelFact(ctx, db.LockChannelFactParams{EntityID: x.entity, Subject: subject})
	if err != nil {
		return inbox.Fact{}, x.fail(err)
	}
	seals, err := x.q.ChannelFactSeals(ctx, db.ChannelFactSealsParams{EntityID: x.entity, Subject: subject})
	if err != nil {
		return inbox.Fact{}, x.fail(err)
	}
	// The columns admit nothing that these cannot read.
	progress, _ := amount.Parse(row.Progress, 18)
	cost, _ := amount.Parse(row.CostAmount, 18)
	then, _ := amount.Parse(row.CostProgress, 18)
	f := inbox.Fact{Subject: subject, Stage: inbox.Stage(slices.Index(stages, row.Stage)), Outcome: row.Outcome, Progress: progress,
		Registered: row.Registered, Unverified: row.Unverified, At: moment(row.ObservedAt), Content: make(map[string]inbox.Seal, len(seals)),
		Cost: ports.Money{Asset: row.CostAsset, Value: cost}, CostAt: moment(row.CostAt), CostStage: inbox.Stage(slices.Index(stages, row.CostStage)), CostProgress: then,
		CostConflicts: row.CostConflicts, Source: inbox.Source{Channel: inbox.Channel(row.SourceChannel), Reference: row.SourceReference}}
	for _, s := range seals {
		f.Content[s.Name] = inbox.Seal{Version: s.SealHmacKeyVersion, Sum: ports.NewSecret(hex.EncodeToString(s.SealHmac))}
	}
	return f, nil
}

// SetFact needs the lock from Fact. A seal under a later key is kept back until
// the owner of the database has registered that key. The older one compares as
// well, so the old key has to stay configured.
func (x *InboxTx) SetFact(ctx context.Context, f inbox.Fact) error {
	if int(max(f.Stage, f.CostStage)) >= len(stages) {
		return x.fail(ErrInvalid)
	}
	n, err := x.q.SaveChannelFact(ctx, db.SaveChannelFactParams{EntityID: x.entity, Subject: f.Subject, Stage: stages[f.Stage], Outcome: f.Outcome,
		Progress: f.Progress.String(), Registered: f.Registered, Unverified: f.Unverified, ObservedAt: stamp(f.At),
		CostAsset: f.Cost.Asset, CostAmount: f.Cost.Value.String(), CostAt: stamp(f.CostAt), CostStage: stages[f.CostStage], CostProgress: f.CostProgress.String(),
		CostConflicts: append([]string{}, f.CostConflicts...), SourceChannel: string(f.Source.Channel), SourceReference: f.Source.Reference})
	if err == nil && n != 1 {
		err = ErrInvalid
	}
	if err != nil {
		return x.fail(err)
	}
	for name, seal := range f.Content {
		sum, err := hex.DecodeString(seal.Sum.Reveal())
		if err != nil {
			return x.fail(ErrInvalid)
		}
		if err := x.q.SaveChannelSeal(ctx, db.SaveChannelSealParams{EntityID: x.entity, Subject: f.Subject, Name: name, SealHmac: sum, KeyVersion: seal.Version}); err != nil {
			return x.fail(err)
		}
	}
	return nil
}
