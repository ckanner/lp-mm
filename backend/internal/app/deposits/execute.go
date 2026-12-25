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
	// facts are not those that it was made on.
	CaseReturned inbox.IncidentKind = "CASE_RETURNED"
	// CaseOverdue repeats with every attempt after the time limit.
	CaseOverdue inbox.IncidentKind = "CASE_OVERDUE"

	executor      = "wallet-funds"
	factsChanged  = "FACTS_CHANGED"
	reportAdopted = "REPORT_ADOPTED"
)

// Execute carries out an approved decision once: what it replaces, what follows for the
// deposit and the end of the case are one transaction. A decision whose facts have
// changed is sent back instead. After an error it stays approved and is due again later.
// A case that is not due, or that somebody else has finished, is left alone.
func (s *Service[T]) Execute(ctx context.Context, id int64) error {
	on := func(again bool, do func(context.Context, *round[T], Case, Ruling) error) error {
		return s.run(ctx, again, "", inbox.Source{}, func(ctx context.Context, r *round[T]) error {
			c, err := r.tx.Case(ctx, id)
			if err != nil {
				return err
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
			if err != nil || at.Status != CaseApproved || !at.Due {
				return err
			}
			r.provider, r.from = c.Provider, inbox.Source{Channel: c.Source.Channel, Reference: fmt.Sprint("case/", id)}
			return do(ctx, r, c, at)
		})
	}
	err := on(true, func(ctx context.Context, r *round[T], c Case, at Ruling) error { return r.execute(ctx, id, c, at) })
	if err == nil {
		return nil
	}
	return errors.Join(err, on(false, func(ctx context.Context, r *round[T], c Case, at Ruling) error {
		if at.Overdue {
			r.tell(CaseOverdue, c.Kind+"/"+c.Subject)
		}
		return r.tx.Postpone(ctx, id, r.patience.pace.Delay(at.Attempts+1))
	}))
}

func (r *round[T]) execute(ctx context.Context, id int64, c Case, at Ruling) error {
	if !bytes.Equal(at.Digest, digest(at.Basis)) {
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
		if next.Amount.Sign() > 0 {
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
	if at.Now.Choice != recheck {
		known, err := r.tx.Listing(ctx, r.provider, about)
		if err != nil {
			return err
		}
		final, risk, err := r.known(ctx, key, known.Adopted)
		if err != nil {
			return err
		}
		if _, settled, err := r.decide(ctx, key, final, risk, seen); err != nil || settled {
			return err
		}
	}
	return r.tx.Ask(ctx, r.question(about), 0)
}
