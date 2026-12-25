package deposits

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Incidents beside those of the inbox. A person has to know about each of them.
const (
	// NoPolicy and NoContract mean that a chain has no rule for its confirmations, or
	// no known token contract. What arrives there waits.
	NoPolicy   inbox.IncidentKind = "DEPOSIT_POLICY_MISSING"
	NoContract inbox.IncidentKind = "TOKEN_CONTRACT_MISSING"
	// Unclaimed is a movement of our own money that nobody has explained yet.
	Unclaimed inbox.IncidentKind = "PLATFORM_UNCLAIMED"
	// CaseOpened repeats only with another report.
	CaseOpened inbox.IncidentKind = "CASE_OPENED"
)

// Policy says when money on a chain is final. Without a version there is none.
type Policy struct {
	Version  int64
	Required uint32
}

// Place is who receives money at the place where it has arrived.
type Place struct {
	Account  string // The customer.
	Ours     bool
	Receiver string // Our registration of the place for this asset.
}

// Listing is what the books know about a movement.
type Listing struct {
	Registered         bool // Its account belongs to us.
	Listed             bool
	Payer, Destination bool   // Both are known.
	Other              string // The same wire, listed under the other network.
	Asked              bool   // Somebody is going to ask about it anyway.
	Adopted            int64  // The case whose report has replaced the first one.
}

// Movement is one of our own that nobody has explained yet. Place is our registration
// of where it has arrived, if it did.
type Movement struct {
	Account
	Transfer, Asset, Network, Kind, Place string
	Amount                                amount.Decimal
	At                                    time.Time
}

// Books are the reads that a message needs as well.
type Books interface {
	inbox.Facts
	Listing(ctx context.Context, provider string, id ports.TransferID) (Listing, error)
	Place(ctx context.Context, provider string, id ports.TransferID, destination string) (Place, error)
}

// Tx is one transaction about one movement. The order of its locks: the guard, the
// facts, the deposit, the account of the customer, the ledger accounts, the question.
type Tx interface {
	Books
	Cases
	Policy(ctx context.Context, network string) (Policy, error)
	// List writes the movement down, and Complete adds the payer or the destination
	// that was missing. Open starts the deposit of a listed movement.
	List(ctx context.Context, provider, receiver string, from inbox.Source, t ports.Transfer) error
	Complete(ctx context.Context, provider string, t ports.Transfer) error
	Open(ctx context.Context, key, account string, from inbox.Source) error
	Deposit(ctx context.Context, key string) (Deposit, error)
	// Step writes one change of the deposit with its event, and the journal if the
	// money is booked. A ledger account that is missing ends the transaction.
	Step(ctx context.Context, d Deposit, s Step, from inbox.Source) error
	// File opens a case, unless the same report has one that is open or has been
	// decided for good. The number is that of the open case.
	File(ctx context.Context, c Case) (id int64, opened bool, err error)
	Ask(ctx context.Context, about inbox.Lookup, wait time.Duration) error
	Settle(ctx context.Context, q inbox.Question, result string, wait time.Duration) error
	// Adopt replaces the movement by what the case reports. Close ends the case, with
	// what was replaced, and Postpone counts an attempt that has failed.
	Adopt(ctx context.Context, id int64, key string, next Replacement) error
	Close(ctx context.Context, id int64, was ports.Secret) error
	Postpone(ctx context.Context, id int64, wait time.Duration) error
}

// Store runs one transaction, once more if the database has rolled it back. With again
// it also repeats one whose commit is unknown.
type Store[T any] interface {
	Within(ctx context.Context, again bool, do func(context.Context, T) error) error
}

// Service writes down what the providers answer and list, and decides about the money
// of the customers. A message never gets here: see Rules.
type Service[T Tx] struct {
	store    Store[T]
	merger   *inbox.Merger[T]
	alarm    inbox.Alarm
	patience Patience
	tokens   map[string]string
}

// New takes the contract of USDT on every chain that is open. There is no default for
// any of it.
func New[T Tx](store Store[T], sealer *inbox.Sealer, alarm inbox.Alarm, pace inbox.Retry, tokens map[string]string) (*Service[T], error) {
	patience, err := NewPatience(pace)
	if store == nil || err != nil {
		return nil, ErrUnconfigured
	}
	for network, contract := range tokens {
		if coins[network] == "" || contract == "" {
			return nil, ErrUnconfigured
		}
	}
	// The round below handles every result itself, also those without a change.
	merger, err := inbox.NewMerger(sealer, func(context.Context, T, inbox.Change) (string, error) { return "", nil }, alarm)
	if err != nil {
		return nil, err
	}
	return &Service[T]{store, merger, alarm, patience, maps.Clone(tokens)}, nil
}

// round is one transaction about one report.
type round[T Tx] struct {
	*Service[T]
	tx       T
	provider string
	from     inbox.Source
	news     []inbox.Incident
	ours     bool // The books wait for more about it.
}

func (r *round[T]) tell(kind inbox.IncidentKind, subject string) {
	r.news = append(r.news, inbox.Incident{Kind: kind, Subject: subject, Source: r.from})
}

// run tells about the news after the commit. What was rolled back is no news.
func (s *Service[T]) run(ctx context.Context, again bool, provider string, from inbox.Source, do func(context.Context, *round[T]) error) error {
	var news []inbox.Incident
	err := s.store.Within(ctx, again, func(ctx context.Context, tx T) error {
		r := &round[T]{Service: s, tx: tx, provider: provider, from: from}
		err := do(ctx, r)
		news = r.news
		return err
	})
	if err != nil {
		return err
	}
	for _, n := range news {
		s.alarm(ctx, n)
	}
	return nil
}

// Line takes one line from the statement of an account, in a transaction of its own.
// Only a line that says something impossible is filed and passed over. After any other
// error the same line has to come again before the next one.
func (s *Service[T]) Line(ctx context.Context, at Account, page string, t ports.Transfer) error {
	if !t.Valid() {
		return s.Refuse(ctx, at, page, evidence(badLine, at.Provider, t, t.ID))
	}
	if t.ID.Env != at.Environment || t.ID.ProviderAccount != at.Number {
		return inbox.ErrInvalid
	}
	return s.run(ctx, true, at.Provider, inbox.Source{Channel: inbox.Statement, Reference: page}, func(ctx context.Context, r *round[T]) error {
		_, err := r.apply(ctx, t)
		return err
	})
}

// Refuse files a line that nobody can read. The subject has no digest of it, because
// that could be tried out.
func (s *Service[T]) Refuse(ctx context.Context, at Account, page string, line ports.Secret) error {
	return s.run(ctx, true, at.Provider, inbox.Source{Channel: inbox.Statement, Reference: page}, func(ctx context.Context, r *round[T]) error {
		subject := "line:" + at.Provider + ":" + at.Number
		if err := r.tx.Guard(ctx, subject); err != nil {
			return err
		}
		_, err := r.file(ctx, Case{Account: at, Kind: badLine, Subject: subject, Evidence: line})
		return err
	})
}

// Answer takes what the provider has said about a movement, or why there is no answer.
// The question is settled last and once. If nobody can tell whether that was stored,
// it is not tried again: the question comes back after its lease.
func (s *Service[T]) Answer(ctx context.Context, q inbox.Question, t ports.Transfer, failure error) error {
	from := inbox.Source{Channel: inbox.Query, Reference: fmt.Sprintf("%d:%d", q.ID, q.Attempt)}
	return s.run(ctx, false, q.Provider, from, func(ctx context.Context, r *round[T]) error {
		q, found, err := q, Unreachable, error(nil)
		switch {
		case errors.Is(failure, ports.ErrNotFound):
			found = Missing
		case failure == nil:
			found, err = r.answer(ctx, q, t)
			q.Recorded = q.Recorded || r.ours
		}
		if err != nil {
			return err
		}
		result, wait := s.patience.After(q, found)
		return r.tx.Settle(ctx, q, result, wait)
	})
}

// answer refuses what is about something else. All six parts of the identity are in
// the key.
func (r *round[T]) answer(ctx context.Context, q inbox.Question, t ports.Transfer) (Found, error) {
	found, kind := Pending, badLine
	if t.ID.Key() != q.Reference {
		found, kind = Foreign, mismatchedAnswer
	} else if t.Valid() {
		return r.apply(ctx, t)
	}
	if err := r.tx.Guard(ctx, q.Transfer.Lock()); err != nil {
		return found, err
	}
	subject, _ := inbox.Subjects(q.Provider, q.Reference)
	_, err := r.file(ctx, Case{Account: Account{q.Provider, q.Environment, q.Transfer.ProviderAccount}, Kind: kind, Subject: subject, Transfer: q.Reference, Evidence: evidence(kind, q.Provider, t, q.Transfer)})
	return found, err
}

func (r *round[T]) file(ctx context.Context, c Case) (int64, error) {
	c.Source = r.from
	id, opened, err := r.tx.File(ctx, c)
	if opened {
		r.tell(CaseOpened, c.Kind+"/"+c.Subject)
	}
	return id, err
}
