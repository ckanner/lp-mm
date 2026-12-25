package deposits

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

var (
	// ErrNoCase, ErrNoReceiver and ErrNoProposal mean that there is none with this number.
	ErrNoCase     = errors.New("there is no such case")
	ErrNoReceiver = errors.New("there is no such place of ours")
	ErrNoProposal = errors.New("there is no such proposal")
	// ErrSealed means that the evidence of a case does not open.
	ErrSealed = errors.New("the evidence of the case does not open")
	// ErrDecided means that the case is no longer where the caller has seen it.
	ErrDecided = errors.New("the case has moved on")
	// ErrChanged means that the facts are no longer those of the proposal. Somebody has
	// to send it back and to look again.
	ErrChanged = errors.New("the facts have changed since the proposal")
	// ErrRefused means that this cannot be decided about the case.
	ErrRefused    = errors.New("the decision does not fit the case")
	ErrSamePerson = errors.New("two people are needed")
	// ErrRequest means that the number of the request belongs to another one.
	ErrRequest = errors.New("the request number was used for something else")
)

// CaseStatus of a case. APPROVED means decided and not done yet.
type CaseStatus string

const (
	CaseOpen     CaseStatus = "OPEN"
	CaseProposed CaseStatus = "PROPOSED"
	CaseApproved CaseStatus = "APPROVED"
	CaseClosed   CaseStatus = "CLOSED"
)

// Decision is what somebody proposes for a case, under a number of his own. Movement
// belongs to a line that nobody could read: it names what the provider is asked about.
type Decision struct {
	Request, By, Choice, Grounds string
	Movement                     ports.TransferID
}

// Round is one proposal and what has become of it.
type Round struct {
	Decision
	Approval, ApprovedBy string
	// Who wants to take back what cannot be carried out, and why.
	Recall, RecalledBy, RecallReason string
	ReturnedBy, Reason               string
}

// Reported is what one report about a movement has said so far. The first one has no
// case, and every other one contradicts it.
type Reported struct {
	Case  int64
	Final bool
	Risk  ports.Risk
}

// Ruling is how far a case has come. Now is the proposal that stands, and Before are
// those that were sent back. Digest belongs to the facts of the proposal, and Basis and
// Reports are the facts of today. Final says why the report of the case is final, if it is.
type Ruling struct {
	Environment, Kind, Subject string
	Status                     CaseStatus
	Now                        Round
	Before                     []Round
	Final                      *Confirmed
	Digest                     []byte
	Basis                      string
	Reports                    []Reported
	Attempts                   int
	Due, Overdue               bool
}

// facts are everything that a decision is bound to.
func (r Ruling) facts() string { return fmt.Sprint(r.Basis, r.Reports) }

func (r Ruling) rounds() []Round { return append(slices.Clone(r.Before), r.Now) }

// Cases are what the people and the process that carries out their decisions read.
type Cases interface {
	// File opens a case, unless the same report has one that is open or has been decided
	// for good. The number is that of its case in any event. As final the report opens
	// another one, if it was not final when it was decided about, or if its money is not
	// booked yet: nothing else would end the deposit then.
	File(ctx context.Context, c Case) (id int64, opened bool, err error)
	// Case gives what never changes about a case, and Ruling locks the case. If the
	// evidence does not open, Case is ErrSealed, with everything but the evidence.
	Case(ctx context.Context, id int64) (Case, error)
	Ruling(ctx context.Context, id int64) (Ruling, error)
	// Record is empty if the movement is not on the books.
	Record(ctx context.Context, key string) (Record, error)
	// Return opens the case again and keeps the proposal as a round.
	Return(ctx context.Context, id int64, by, reason string) error
}

// ReviewTx is a transaction of the operations desk. It has no key of the wallet and
// changes neither facts nor money.
type ReviewTx interface {
	Cases
	Registry
	Propose(ctx context.Context, id int64, d Decision, facts []byte) error
	Approve(ctx context.Context, id int64, request, by string, term time.Duration) error
	Recall(ctx context.Context, id int64, request, by, reason string) error
}

// Reviews takes the decisions of two people. It only writes them down. Every name is
// that of the session of the call, and no call has two of them.
type Reviews[T ReviewTx] struct {
	store Store[T]
	env   string
	alarm inbox.Alarm
	term  time.Duration
}

// NewReviews takes the one environment that can be registered, and how long an approved
// decision may stay undone before somebody is told. There is no default for either.
func NewReviews[T ReviewTx](store Store[T], env string, alarm inbox.Alarm, term time.Duration) (*Reviews[T], error) {
	if store == nil || env == "" || alarm == nil || term <= 0 {
		return nil, ErrUnconfigured
	}
	return &Reviews[T]{store, env, alarm, term}, nil
}

// Look gives everything that somebody has to know who decides about a case: the report
// itself, and what every report about the same money says about its screening.
func (s *Reviews[T]) Look(ctx context.Context, id int64) (c Case, at Ruling, err error) {
	_, err = s.on(ctx, id, nil, func(ctx context.Context, tx T, now Ruling) (_ bool, err error) {
		at = now
		c, err = tx.Case(ctx, id)
		return false, err
	})
	return c, at, err
}

// on works on one case. The repetition of a request changes nothing. Whoever decides
// has to be able to read the evidence, and whoever takes a decision back does not.
func (s *Reviews[T]) on(ctx context.Context, id int64, numbers []string, do func(context.Context, T, Ruling) (bool, error)) (replay bool, err error) {
	if slices.Contains(numbers, "") {
		return false, inbox.ErrInvalid
	}
	err = s.store.Within(ctx, true, func(ctx context.Context, tx T) error {
		at, err := tx.Ruling(ctx, id)
		if err != nil {
			return err
		}
		if at.Environment != s.env {
			return inbox.ErrInvalid
		}
		replay, err = do(ctx, tx, at)
		return err
	})
	return replay, err
}

// Propose starts a decision. It is refused at once if the case does not allow it, and
// bound to the facts that it was made on.
func (s *Reviews[T]) Propose(ctx context.Context, id int64, d Decision) (replay bool, err error) {
	return s.on(ctx, id, []string{d.Request, d.By}, func(ctx context.Context, tx T, at Ruling) (bool, error) {
		c, err := tx.Case(ctx, id)
		if err != nil {
			return false, err
		}
		for _, r := range at.rounds() {
			if r.Request == d.Request && r.Decision == d {
				return true, nil
			} else if r.Request == d.Request {
				return false, ErrRequest
			}
		}
		if at.Status != CaseOpen {
			return false, ErrDecided
		}
		named := c.Kind == badLine && c.Transfer == "" && d.Choice == recheck
		if !slices.Contains(c.choices(), d.Choice) || named != (d.Movement != (ports.TransferID{})) ||
			named && (!d.Movement.Valid() || d.Movement.Env != c.Environment || d.Movement.ProviderAccount != c.Number) {
			return false, ErrRefused
		}
		if c.Kind == transferDivergent {
			known, err := tx.Record(ctx, c.Transfer)
			if err == nil && d.Choice == adopt {
				_, err = c.replacement(known)
			} else if err == nil && !known.Final {
				// The provider may never call the first report final. Nothing would end
				// the deposit then, and no case would be left to say so.
				err = ErrRefused
			}
			if err != nil {
				return false, err
			}
		}
		return false, tx.Propose(ctx, id, d, digest(at.facts()))
	})
}

// Approve is the word of a second person on one certain proposal. Nothing is done yet:
// the process that holds the keys carries it out.
func (s *Reviews[T]) Approve(ctx context.Context, id int64, proposal, request, by string) (replay bool, err error) {
	return s.on(ctx, id, []string{proposal, request, by}, func(ctx context.Context, tx T, at Ruling) (bool, error) {
		if _, err := tx.Case(ctx, id); err != nil {
			return false, err
		}
		for _, r := range at.rounds() {
			if r.Approval == request && r.Request == proposal && r.ApprovedBy == by {
				return true, nil
			} else if r.Approval == request {
				return false, ErrRequest
			}
		}
		switch {
		case at.Status != CaseProposed || at.Now.Request != proposal:
			return false, ErrDecided
		case at.Now.By == by:
			return false, ErrSamePerson
		case !bytes.Equal(at.Digest, digest(at.facts())):
			return false, ErrChanged
		}
		return false, tx.Approve(ctx, id, request, by, s.term)
	})
}

// Reject sends a proposal back. The case stays open for another one.
func (s *Reviews[T]) Reject(ctx context.Context, id int64, proposal, by, reason string) (replay bool, err error) {
	return s.on(ctx, id, []string{proposal, by}, func(ctx context.Context, tx T, at Ruling) (bool, error) {
		for _, r := range at.Before {
			if r.Request == proposal && r.ReturnedBy == by && r.Reason == reason {
				return true, nil
			}
		}
		if at.Status != CaseProposed || at.Now.Request != proposal {
			return false, ErrDecided
		}
		return false, tx.Return(ctx, id, by, reason)
	})
}

// Recall asks to take an approved decision back that could not be carried out. Until a
// second person agrees it is still tried.
func (s *Reviews[T]) Recall(ctx context.Context, id int64, proposal, request, by, reason string) (replay bool, err error) {
	return s.on(ctx, id, []string{proposal, request, by}, func(ctx context.Context, tx T, at Ruling) (bool, error) {
		for _, r := range at.rounds() {
			if r.Recall == request && r.Request == proposal && r.RecalledBy == by && r.RecallReason == reason {
				return true, nil
			} else if r.Recall == request {
				return false, ErrRequest
			}
		}
		if at.Status != CaseApproved || at.Now.Request != proposal || at.Now.Recall != "" {
			return false, ErrDecided
		}
		if at.Attempts == 0 {
			return false, ErrRefused // Nothing has failed.
		}
		return false, tx.Recall(ctx, id, request, by, reason)
	})
}

// TakeBack is the word of the second person on a recall. The case is open again, and
// keeps the decision among its rounds.
func (s *Reviews[T]) TakeBack(ctx context.Context, id int64, recall, by string) (replay bool, err error) {
	return s.on(ctx, id, []string{recall, by}, func(ctx context.Context, tx T, at Ruling) (bool, error) {
		for _, r := range at.Before {
			if r.Recall == recall && r.ReturnedBy == by {
				return true, nil
			}
		}
		switch {
		case at.Status != CaseApproved || at.Now.Recall != recall:
			return false, ErrDecided
		case at.Now.RecalledBy == by:
			return false, ErrSamePerson
		}
		return false, tx.Return(ctx, id, by, at.Now.RecallReason)
	})
}
