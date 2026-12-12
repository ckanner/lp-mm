// Package settlement derives both sides of an obligation from confirmed,
// allocated cash. Outstanding exposure can only be released as a consequence
// of a complete settlement or an authorized resolution.
package settlement

import (
	"errors"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

var ErrInvalid = errors.New("invalid settlement evidence or amount")

const (
	Receive = "RECEIVE"
	Deliver = "DELIVER"
	Dispute = "DISPUTE"
	Resolve = "RESOLVE"
	Hold    = "HOLD"
	Release = "RELEASE"
	Restore = "RESTORE"
)

type Key struct {
	Entity, Institution string
	ObligationID        int64
}
type Command struct {
	Key
	Operation, Actor string
	Expected         int64
}
type Allocation struct {
	Command
	EvidenceID      int64
	Quantity        amount.Decimal
	DepositApproved bool
}
type Review struct {
	Command
	Reason              string
	Resolve, Authorized bool
}
type Correction struct {
	Command
	EvidenceID, AllocationID int64
	Reason                   string
}
type State struct {
	Receivable, Payable, Received, Delivered amount.Decimal
	Deadline                                 time.Time
	Released                                 bool
	Review                                   string
}
type Change struct {
	Action string
	Delta  amount.Decimal
}
type Outcome struct {
	State
	Effect string
}
type Status struct {
	Key
	State
	Revision                                                         int64
	ReceiveCurrency, PayCurrency, OriginalNotional, CapacityCurrency string
	Uncollected, Undelivered                                         amount.Decimal
	Stage                                                            string
	Ready                                                            bool
}

func (s State) valid() bool {
	for _, x := range []amount.Decimal{s.Receivable, s.Payable, s.Received, s.Delivered} {
		if _, e := amount.Parse(x.String(), amount.MaxScale); e != nil {
			return false
		}
	}
	return !s.Deadline.IsZero() && s.Receivable.Sign() > 0 && s.Payable.Sign() > 0 && s.Received.Cmp(s.Receivable) <= 0 && s.Delivered.Cmp(s.Payable) <= 0 &&
		(!s.Released || s.Review == "" && s.Received == s.Receivable && s.Delivered == s.Payable)
}
func (s State) Apply(c Change, now time.Time) (Outcome, error) {
	if !s.valid() || now.IsZero() {
		return Outcome{}, ErrInvalid
	}
	old := s.Released
	if !old && !now.Before(s.Deadline) && s.Review == "" {
		s.Review = "OVERDUE"
	}
	switch c.Action {
	case Receive, Deliver:
		if _, e := amount.ParsePositive(c.Delta.Abs().String(), amount.MaxScale); e != nil {
			return Outcome{}, ErrInvalid
		}
		if c.Action == Receive {
			s.Received, _ = s.Received.Add(c.Delta)
		} else {
			s.Delivered, _ = s.Delivered.Add(c.Delta)
			if s.Received != s.Receivable {
				s.Review = "EARLY_DELIVERY"
			}
		}
		if c.Delta.Sign() < 0 {
			s.Review = "REVERSED"
		}
	case Dispute:
		s.Review = "DISPUTED"
	case Resolve:
		if s.Review == "" || s.Received != s.Receivable || s.Delivered != s.Payable {
			return Outcome{}, ErrInvalid
		}
		s.Review = ""
	default:
		return Outcome{}, ErrInvalid
	}
	s.Released = s.Review == "" && s.Received == s.Receivable && s.Delivered == s.Payable
	if !s.valid() {
		return Outcome{}, ErrInvalid
	}
	effect := Hold
	if old && !s.Released {
		effect = Restore
	}
	if !old && s.Released {
		effect = Release
	}
	return Outcome{s, effect}, nil
}
func (s State) Project(now time.Time) (Status, error) {
	if !s.valid() || now.IsZero() {
		return Status{}, ErrInvalid
	}
	if !s.Released && !now.Before(s.Deadline) && s.Review == "" {
		s.Review = "OVERDUE"
	}
	x := Status{State: s}
	x.Uncollected, _ = s.Receivable.Sub(s.Received)
	x.Undelivered, _ = s.Payable.Sub(s.Delivered)
	switch {
	case s.Released:
		x.Stage = "SETTLED"
	case s.Review != "":
		x.Stage = "REVIEW"
	case x.Uncollected.Sign() > 0 && s.Received.Sign() == 0:
		x.Stage = "WAIT_RECEIPT"
	case x.Uncollected.Sign() > 0:
		x.Stage = "PART_RECEIVED"
	case s.Delivered.Sign() == 0:
		x.Stage = "WAIT_DELIVERY"
		x.Ready = true
	default:
		x.Stage = "PART_DELIVERED"
		x.Ready = x.Undelivered.Sign() > 0
	}
	return x, nil
}
