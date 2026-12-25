package deposits

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/domain/address"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

var (
	// ErrNoCase and ErrNoReceiver mean that there is none with this number.
	ErrNoCase     = errors.New("there is no such case")
	ErrNoReceiver = errors.New("there is no such place of ours")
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
	ReturnedBy, Reason   string
}

// Ruling is how far a case has come. Now is the proposal that stands, and Before are
// those that were sent back. Digest belongs to the facts of the proposal, and Basis are
// the facts of today. Final says why the report of the case is final, if it is.
type Ruling struct {
	Status       CaseStatus
	Now          Round
	Before       []Round
	Final        *Confirmed
	Digest       []byte
	Basis        string
	Attempts     int
	Due, Overdue bool
}

func (r Ruling) rounds() []Round { return append(slices.Clone(r.Before), r.Now) }

// Cases are what the people and the process that carries out their decisions read.
type Cases interface {
	// Case gives what never changes about a case, and Ruling locks the case.
	Case(ctx context.Context, id int64) (Case, error)
	Ruling(ctx context.Context, id int64) (Ruling, error)
	// Record locks the deposit of a movement. Without one it is empty.
	Record(ctx context.Context, key string) (Record, error)
	// Return opens the case again and keeps the proposal as a round.
	Return(ctx context.Context, id int64, by, reason string) error
}

// Receiver is a place of our own for one asset. Ends names the registration that this
// one ends: the place is not used any more, and still never becomes a customer's.
type Receiver struct {
	ID string
	Account
	Network, Location, Asset, Vault, Pool string
	Ends                                  string
	RequestedBy, ApprovedBy, Reference    string
}

// ReviewTx is a transaction of the operations desk. It has no key of the wallet and
// changes neither facts nor money.
type ReviewTx interface {
	Cases
	Propose(ctx context.Context, id int64, d Decision, facts []byte) error
	Approve(ctx context.Context, id int64, request, by string, term time.Duration) error
	Receiver(ctx context.Context, id string) (Receiver, error)
	Register(ctx context.Context, r Receiver) error
}

// Reviews takes the decisions of two people. It only writes them down.
type Reviews[T ReviewTx] struct {
	store Store[T]
	term  time.Duration
}

// NewReviews takes how long an approved decision may stay undone before somebody is
// told. There is no default for it.
func NewReviews[T ReviewTx](store Store[T], term time.Duration) (*Reviews[T], error) {
	if store == nil || term <= 0 {
		return nil, ErrUnconfigured
	}
	return &Reviews[T]{store, term}, nil
}

// on works on one case. The repetition of a request changes nothing.
func (s *Reviews[T]) on(ctx context.Context, id int64, numbers []string, do func(context.Context, T, Case, Ruling) (bool, error)) (replay bool, err error) {
	if slices.Contains(numbers, "") {
		return false, inbox.ErrInvalid
	}
	err = s.store.Within(ctx, true, func(ctx context.Context, tx T) error {
		c, err := tx.Case(ctx, id)
		if err != nil {
			return err
		}
		at, err := tx.Ruling(ctx, id)
		if err != nil {
			return err
		}
		replay, err = do(ctx, tx, c, at)
		return err
	})
	return replay, err
}

// Propose starts a decision. It is refused at once if the case does not allow it, and
// bound to the facts that it was made on.
func (s *Reviews[T]) Propose(ctx context.Context, id int64, d Decision) (replay bool, err error) {
	return s.on(ctx, id, []string{d.Request, d.By}, func(ctx context.Context, tx T, c Case, at Ruling) (bool, error) {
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
		if d.Choice == adopt {
			known, err := tx.Record(ctx, c.Transfer)
			if err == nil {
				_, err = c.replacement(known)
			}
			if err != nil {
				return false, err
			}
		}
		return false, tx.Propose(ctx, id, d, digest(at.Basis))
	})
}

// Approve is the word of a second person on one certain proposal. Nothing is done yet:
// the process that holds the keys carries it out.
func (s *Reviews[T]) Approve(ctx context.Context, id int64, proposal, request, by string) (replay bool, err error) {
	return s.on(ctx, id, []string{proposal, request, by}, func(ctx context.Context, tx T, _ Case, at Ruling) (bool, error) {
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
		case !bytes.Equal(at.Digest, digest(at.Basis)):
			return false, ErrChanged
		}
		return false, tx.Approve(ctx, id, request, by, s.term)
	})
}

// Reject sends a proposal back. The case stays open for another one.
func (s *Reviews[T]) Reject(ctx context.Context, id int64, proposal, by, reason string) (replay bool, err error) {
	return s.on(ctx, id, []string{proposal, by}, func(ctx context.Context, tx T, _ Case, at Ruling) (bool, error) {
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

// RegisterReceiver writes down that a place is ours, once for each asset.
func (s *Reviews[T]) RegisterReceiver(ctx context.Context, r Receiver) (replay bool, err error) {
	r.Location = address.Spelling(r.Network, r.Location)
	return s.register(ctx, r, func(context.Context, T) (Receiver, error) { return r, nil })
}

// EndReceiver ends the registration that r names. Everything else is as it was there.
func (s *Reviews[T]) EndReceiver(ctx context.Context, r Receiver) (replay bool, err error) {
	return s.register(ctx, r, func(ctx context.Context, tx T) (Receiver, error) {
		out, err := tx.Receiver(ctx, r.Ends)
		out.ID, out.Ends, out.RequestedBy, out.ApprovedBy, out.Reference = r.ID, r.Ends, r.RequestedBy, r.ApprovedBy, r.Reference
		return out, err
	})
}

func (s *Reviews[T]) register(ctx context.Context, r Receiver, whole func(context.Context, T) (Receiver, error)) (replay bool, err error) {
	if r.RequestedBy == r.ApprovedBy {
		return false, ErrSamePerson
	}
	err = s.store.Within(ctx, true, func(ctx context.Context, tx T) error {
		replay = false
		next, err := whole(ctx, tx)
		if err != nil {
			return err
		}
		old, err := tx.Receiver(ctx, r.ID)
		switch {
		case errors.Is(err, ErrNoReceiver):
			return tx.Register(ctx, next)
		case err == nil && old != next:
			err = ErrRequest
		}
		replay = err == nil
		return err
	})
	return replay, err
}
