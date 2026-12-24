package postgres

import (
	"context"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const hedgeResume = "HEDGE_RESUME"

// Letting hedges out again is one authority, whether everything was halted
// or a single order ended short.
func actionGrant(action string) string {
	if action == hedgeResume {
		return "RESUME_SENDING"
	}
	return action
}

// The immutable receipt of the operator is the confirmation. It names one
// report version of order o. A later report that says anything new voids it,
// one that only repeats the known facts does not.
const hedgeConfirmed = `EXISTS(SELECT FROM ops_commands c JOIN ops_receipts a ON (a.entity_id,a.command_id)=(c.entity_id,c.id)
 WHERE c.entity_id=o.entity_id AND c.action='` + hedgeResume + `' AND a.receipt#>>'{audit,resourceId}'='H-'||o.id
 AND NOT EXISTS(SELECT FROM hedge_reports n WHERE n.entity_id=o.entity_id AND n.order_id=o.id AND n.outcome<>'DUPLICATE'
  AND n.id>=(a.receipt#>>'{audit,version}')::bigint))`

// HedgeUnconfirmed is true for a row o of venue_orders that was a hedge, has
// ended short of its quantity and has not been confirmed by an operator.
const HedgeUnconfirmed = `o.plan_id IS NOT NULL AND o.state IN ('CANCELED','REJECTED') AND NOT ` + hedgeConfirmed

type resumption struct {
	settled, confirmed bool
	reviewer           string
}

// Only a final state with every fill accounted for can be confirmed. An order
// that is unknown, incomplete or disputed has nothing to confirm yet.
func (f *Facts) hedgeResumption(ctx context.Context, entity string, order int64, s ExternalSnapshot) (resumption, error) {
	var r resumption
	state := venue.State(s.State)
	if s.Review || state != venue.Canceled && state != venue.Rejected {
		return r, nil
	}
	err := f.tx.QueryRow(ctx, `-- name: HedgeResumption :one
SELECT r.outcome IN ('APPLIED','DUPLICATE'),CASE WHEN r.channel='MANUAL' THEN r.actor ELSE '' END,`+hedgeConfirmed+`
FROM venue_orders o JOIN hedge_reports r ON r.entity_id=o.entity_id AND r.order_id=o.id
WHERE o.entity_id=$1 AND o.id=$2 AND r.id=$3`, entity, order, s.Version-1).Scan(&r.settled, &r.reviewer, &r.confirmed)
	return r, err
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
	case x.resumption.reviewer == s.Actor:
		return opResult{}, opError("SECOND_REVIEWER_REQUIRED")
	}
	if _, err = f.q.WakeHedgePosition(ctx, db.WakeHedgePositionParams{EntityID: s.Entity, Instrument: x.Instrument}); err != nil {
		return opResult{}, err
	}
	x.resumption.confirmed = true
	audit := ops.Audit{Section: "external", Kind: hedgeResume, ResourceID: c.ExternalID, Version: c.ExpectedVersion, OldValue: x.State, NewValue: "RESUMED"}
	return opResult{global: true, Receipt: ops.Receipt{Audit: &audit, Status: string(hedge.Applied), Current: opReviewCase(x)}}, nil
}
