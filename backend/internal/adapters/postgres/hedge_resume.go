package postgres

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const hedgeResume = "HEDGE_RESUME"

// Letting hedges out again is one authority, whether everything was halted
// or a single order ended short. So is everything about a wallet customer.
func actionGrant(action string) string {
	if action == hedgeResume {
		return "RESUME_SENDING"
	}
	if strings.HasPrefix(action, ops.ReviewPrefix) {
		return id.WalletCompliance
	}
	return action
}

// RestoreHedgeEndings gives every hedge that ended short, but has no row that
// says so, an unconfirmed one. It returns the orders that now stop business.
func (s *Store) RestoreHedgeEndings(ctx context.Context, entity string) ([]int64, error) {
	if !identifier.MatchString(entity) {
		return nil, ErrInvalid
	}
	var missing []int64
	err := s.WithinFacts(ctx, func(f *Facts) error {
		var err error
		missing, err = f.q.RestoreHedgeEndings(ctx, entity)
		return err
	})
	if err != nil {
		return nil, err
	}
	return missing, nil
}

type resumption struct {
	ended, settled, confirmed bool
	reviewers                 []string
}

// Only a final state with every fill accounted for can be confirmed. An order
// that is unknown, incomplete or disputed has nothing to confirm yet. One that
// late fills have completed since then still needs its confirmation.
func (f *Facts) hedgeResumption(ctx context.Context, entity string, order int64, s ExternalSnapshot) (resumption, error) {
	if !venue.State(s.State).Terminal() {
		return resumption{}, nil
	}
	row, err := f.q.HedgeResumption(ctx, db.HedgeResumptionParams{EntityID: entity, OrderID: order, ReportID: s.Version - 1})
	if errors.Is(err, pgx.ErrNoRows) {
		return resumption{}, nil
	}
	return resumption{ended: true, settled: row.Settled && !s.Review, confirmed: row.Confirmed, reviewers: row.Reviewers}, err
}

// Confirming changes nothing about the original order. It only wakes the
// position, and the next round sizes a new hedge from what is open by then.
func (f *Facts) opResume(ctx context.Context, s ops.Operator, c ops.HedgeResume) (opResult, error) {
	if !s.EntityWide() || !s.TradingLead {
		return opResult{}, opForbidden()
	}
	expected := opID(c.ExpectedVersion, "")
	filled, err := amount.Parse(c.Filled, amount.MaxScale)
	if expected == 0 || err != nil || opID(c.ExternalID, "H-") == 0 {
		return opResult{}, opInvalid()
	}
	x, err := f.ExternalReview(ctx, s.Entity, c.ExternalID)
	if err != nil {
		return opResult{}, err
	}
	switch {
	case x.Version != expected:
		return opResult{}, opVersion(x.Version)
	case !x.resumption.settled:
		return opResult{}, opError("TERMINAL_UNCONFIRMED")
	case x.resumption.confirmed:
		return opResult{}, opError("ALREADY_RESUMED")
	case c.Terminal != x.State || filled.String() != x.Filled:
		return opResult{}, opError("EVIDENCE_MISMATCH")
	case slices.Contains(x.resumption.reviewers, s.Actor):
		return opResult{}, opError("SECOND_REVIEWER_REQUIRED")
	}
	// The claim of this operation number is already part of the transaction.
	if _, err = changed(f.q.ConfirmHedgeEnding(ctx, db.ConfirmHedgeEndingParams{EntityID: s.Entity, OrderID: opID(c.ExternalID, "H-"), Operation: c.OperationID})); err != nil {
		return opResult{}, err
	}
	if _, err = f.q.WakeHedgePosition(ctx, db.WakeHedgePositionParams{EntityID: s.Entity, Instrument: x.Instrument}); err != nil {
		return opResult{}, err
	}
	x.resumption.confirmed = true
	audit := ops.Audit{Section: "external", Kind: hedgeResume, ResourceID: c.ExternalID, Version: c.ExpectedVersion, OldValue: x.State, NewValue: "RESUMED"}
	return opResult{global: true, Receipt: ops.Receipt{Audit: &audit, Status: string(hedge.Applied), Current: opReviewCase(x)}}, nil
}
