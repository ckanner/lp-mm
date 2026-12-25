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
	// Receded means that the provider has called money final before, and does not any
	// more. It repeats with every answer. Nothing is booked in the meantime.
	Receded inbox.IncidentKind = "FINAL_NO_MORE"
	// RiskReported is a high risk in a report that contradicts the first one.
	RiskReported inbox.IncidentKind = "HIGH_RISK_REPORTED"
	// CaseWaiting is a case that nobody has decided about for too long, and
	// ProposalWaiting a registration.
	CaseWaiting     inbox.IncidentKind = "CASE_WAITING"
	ProposalWaiting inbox.IncidentKind = "REGISTRATION_WAITING"
	// MovementLost is money that the provider has reported before and does not know any
	// more. It was never final, so nothing is on the books.
	MovementLost inbox.IncidentKind = "MOVEMENT_LOST"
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
	Done               bool   // Listed, and nothing about it is open.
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

// End is what becomes of a question after an answer. Without a result it goes on after
// the wait.
type End struct {
	Result   string
	Wait     time.Duration
	Missed   bool    // It was answered, and the books know no more than before.
	Returned []int64 // Cases that are open again and wait for nothing more.
}

// Tx is one transaction about one movement. The order of its locks: the guard, the place
// of the money, the facts, the deposit, the account of the customer, the ledger
// accounts, the question.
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
	// Ask opens a question or joins the open one. The cases are those whose decision it
	// is to ask.
	Ask(ctx context.Context, about inbox.Lookup, wait time.Duration, cases ...int64) error
	Settle(ctx context.Context, q inbox.Question, end End) error
	// Waiting lists cases that nobody has decided about for so long, oldest first.
	Waiting(ctx context.Context, age time.Duration, limit int) ([]Case, error)
	// Proposed lists the registrations of which the same is true.
	Proposed(ctx context.Context, age time.Duration, limit int) ([]Registration, error)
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
	env      string
	merger   *inbox.Merger[T]
	alarm    inbox.Alarm
	patience Patience
	tokens   map[string]string
}

// New takes the one environment whose money this process works with, and the contract of
// USDT on every chain that is open. There is no default for any of it.
func New[T Tx](store Store[T], env string, sealer *inbox.Sealer, alarm inbox.Alarm, pace inbox.Retry, tokens map[string]string) (*Service[T], error) {
	patience, err := NewPatience(pace)
	if store == nil || env == "" || err != nil {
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
	return &Service[T]{store, env, merger, alarm, patience, maps.Clone(tokens)}, nil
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
	if at.Environment != s.env {
		return inbox.ErrInvalid
	}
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
	if at.Environment != s.env {
		return inbox.ErrInvalid
	}
	return s.run(ctx, true, at.Provider, inbox.Source{Channel: inbox.Statement, Reference: page}, func(ctx context.Context, r *round[T]) error {
		subject := "line:" + at.Provider + ":" + at.Number
		if err := r.tx.Guard(ctx, subject); err != nil {
			return err
		}
		_, err := r.file(ctx, Case{Account: at, Kind: badLine, Subject: subject, Evidence: ports.NewSecret(clip(line.Reveal(), longestLine))})
		return err
	})
}

// Answer takes what the provider has said about a movement, or why there is no answer.
// The question is settled last and once. If nobody can tell whether that was stored,
// it is not tried again: the question comes back after its lease. If the provider could
// not be asked, the caller gets that failure back once the question has been put off,
// and has to count it: here it is no news about the movement.
func (s *Service[T]) Answer(ctx context.Context, q inbox.Question, t ports.Transfer, failure error) error {
	if q.Environment != s.env {
		return inbox.ErrInvalid
	}
	from := inbox.Source{Channel: inbox.Query, Reference: fmt.Sprintf("%d:%d", q.ID, q.Attempt)}
	err := s.run(ctx, false, q.Provider, from, func(ctx context.Context, r *round[T]) error {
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
		end := End{Missed: found != Unreachable && !r.ours}
		if end.Result, end.Wait = s.patience.After(q, found); s.patience.lost(q, found, end.Result) {
			if err := r.nothing(ctx, q, &end); err != nil {
				return err
			}
		}
		return r.tx.Settle(ctx, q, end)
	})
	if errors.Is(failure, ports.ErrNotFound) {
		return err
	}
	return errors.Join(failure, err)
}

// nothing has come of the question. The cases go back to the people. While one of them
// cannot, the question goes on. So it does for what is on our books, and what is not
// there yet ends with an alarm.
func (r *round[T]) nothing(ctx context.Context, q inbox.Question, end *End) error {
	// A statement may be filing the same report.
	if err := r.tx.Guard(ctx, q.Transfer.Lock()); err != nil {
		return err
	}
	for _, id := range q.Cases {
		opened, err := r.reopen(ctx, id)
		if err != nil {
			return err
		}
		if opened {
			end.Returned = append(end.Returned, id)
		}
	}
	if len(end.Returned) < len(q.Cases) {
		end.Result, end.Wait = "", r.patience.pace.Delay(int(q.Attempt))
		return nil
	}
	if !q.Recorded {
		return nil
	}
	known, err := r.tx.Listing(ctx, q.Provider, q.Transfer)
	if err == nil && !known.Listed {
		end.Result, end.Wait = Lost, 0
		r.tell(MovementLost, q.Reference)
	}
	return err
}

// reopen files the same report once more, because another look has brought nothing. It
// says no if the case cannot be read or compared: somebody has to bring the key.
func (r *round[T]) reopen(ctx context.Context, id int64) (bool, error) {
	c, err := r.tx.Case(ctx, id)
	if _, known := c.movement(); err == nil && !known {
		err = r.tx.Guard(ctx, c.lock()) // Of the lines that nobody could read.
	}
	if err == nil {
		_, _, err = r.tx.File(ctx, c)
	}
	switch {
	case errors.Is(err, ErrSealed) || errors.Is(err, inbox.ErrIncomparable):
		r.tell(CaseUnreadable, c.Kind+"/"+c.Subject)
		return false, nil
	case err == nil:
		r.tell(CaseReturned, c.Kind+"/"+c.Subject)
	}
	return err == nil, err
}

// Remind tells about cases and registrations that nobody has decided about for so long.
func (s *Service[T]) Remind(ctx context.Context, age time.Duration, limit int) error {
	return s.run(ctx, true, "", inbox.Source{}, func(ctx context.Context, r *round[T]) error {
		waiting, err := r.tx.Waiting(ctx, age, limit)
		for _, c := range waiting {
			r.tell(CaseWaiting, c.Kind+"/"+c.Subject)
		}
		if err != nil {
			return err
		}
		proposed, err := r.tx.Proposed(ctx, age, limit)
		for _, p := range proposed {
			r.tell(ProposalWaiting, p.Kind+"/"+p.Request)
		}
		return err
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
