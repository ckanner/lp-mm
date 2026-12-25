package deposits

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

const (
	// CaseReturned means that an approved decision was not carried out, because the
	// facts are not those that it was made on, or that another look has brought nothing.
	CaseReturned inbox.IncidentKind = "CASE_RETURNED"
	// CaseOverdue repeats with every attempt after the time limit.
	CaseOverdue inbox.IncidentKind = "CASE_OVERDUE"
	// CaseUnreadable means that the evidence does not open with any key at hand. It
	// repeats with every attempt.
	CaseUnreadable inbox.IncidentKind = "CASE_UNREADABLE"

	executor      = "wallet-funds"
	factsChanged  = "FACTS_CHANGED"
	reportAdopted = "REPORT_ADOPTED"
)

// Execute carries out an approved decision once: what it replaces, what follows for the
// deposit and the end of the case are one transaction. A decision whose facts have
// changed is sent back instead. After an error it stays approved and is due again later,
// also if its evidence does not open: it never keeps the others waiting. A case that is
// not due, or that somebody else has finished, is left alone.
func (s *Service[T]) Execute(ctx context.Context, id int64) error {
	err := s.run(ctx, true, "", inbox.Source{}, func(ctx context.Context, r *round[T]) error {
		c, err := r.tx.Case(ctx, id)
		if err != nil {
			return err
		}
		if c.Environment != s.env {
			return inbox.ErrInvalid
		}
		lock := c.Subject // A line that nobody could read, see Refuse.
		about, known := c.movement()
		if known {
			lock = about.Lock()
		}
		if err := r.tx.Guard(ctx, lock); err != nil {
			return err
		}
		at, err := r.tx.Ruling(ctx, id)
		if err != nil || !at.waits() {
			return err
		}
		r.provider, r.from = c.Provider, inbox.Source{Channel: c.Source.Channel, Reference: fmt.Sprint("case/", id)}
		return r.execute(ctx, id, c, at)
	})
	if err == nil {
		return nil
	}
	return errors.Join(err, s.run(ctx, false, "", inbox.Source{}, func(ctx context.Context, r *round[T]) error {
		at, again := r.tx.Ruling(ctx, id)
		if again != nil || !at.waits() {
			return again
		}
		if errors.Is(err, ErrSealed) {
			r.tell(CaseUnreadable, at.Kind+"/"+at.Subject)
		}
		if at.Overdue {
			r.tell(CaseOverdue, at.Kind+"/"+at.Subject)
		}
		return r.tx.Postpone(ctx, id, r.patience.pace.Delay(at.Attempts+1))
	}))
}

func (r Ruling) waits() bool { return r.Status == CaseApproved && r.Due }

func (r *round[T]) execute(ctx context.Context, id int64, c Case, at Ruling) error {
	if !bytes.Equal(at.Digest, digest(at.facts())) {
		r.tell(CaseReturned, c.Kind+"/"+c.Subject)
		return r.tx.Return(ctx, id, executor, factsChanged)
	}
	about, _ := c.movement()
	if at.Now.Movement != (ports.TransferID{}) {
		about = at.Now.Movement
	}
	key, was := about.Key(), ports.Secret{}
	var seen *Confirmed
	if at.Now.Choice == adopt {
		record, err := r.tx.Record(ctx, key)
		if err != nil {
			return err
		}
		next, err := c.replacement(record)
		if err != nil {
			return err
		}
		if err := r.tx.Adopt(ctx, id, key, next); err != nil {
			return err
		}
		if next.Amount.Sign() > 0 && record.Deposit != "" {
			if err := r.tx.Step(ctx, Deposit{ID: record.Deposit}, Step{To: record.Status, Reason: reportAdopted, Amount: next.Amount}, r.from); err != nil {
				return err
			}
		}
		was, seen = next.Was, at.Final
	}
	// From here on the case holds nothing back any more.
	if err := r.tx.Close(ctx, id, was); err != nil || at.Now.Choice == dismiss {
		return err
	}
	known, err := r.tx.Listing(ctx, r.provider, about)
	if err != nil {
		return err
	}
	if at.Now.Choice == recheck {
		// What is not on the books is not asked about for ever, and ends with a new case.
		return r.tx.Ask(ctx, r.question(about, known.Listed), 0, id)
	}
	final, risk, err := r.known(ctx, key, known.Adopted)
	if err != nil {
		return err
	}
	if _, settled, err := r.decide(ctx, key, final, risk, seen); err != nil || settled {
		return err
	}
	return r.tx.Ask(ctx, r.question(about, true), 0)
}
