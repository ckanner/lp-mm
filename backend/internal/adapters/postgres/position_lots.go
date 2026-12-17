package postgres

import (
	"context"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

func lotTime(us int64) time.Time {
	if us == 0 {
		return time.Time{}
	}
	return time.UnixMicro(us).UTC()
}

// Only the decision path may carry a summary. LockPosition and RebuildRisk
// always decode and validate the complete, booking-ordered set.
func loadDecisionPosition(k risk.Key, row db.LockDecisionPositionRow) (risk.Position, error) {
	p, err := decodePosition(k, db.LockRiskPositionRow{
		Revision: row.Revision, Net: row.PNet, Average: row.PAverage, OpenCost: row.POpenCost,
		Realized: row.PRealized, Lots: row.Pending, Stopped: row.Stopped, ControlID: row.ControlID,
		ConfigRevision: row.ConfigRevision, RouteBlocked: row.RouteBlocked, ExcessUs: row.ExcessUs,
	})
	total, parseErr := amount.ParseSigned(row.Total, amount.MaxScale)
	if err != nil || parseErr != nil || total != p.Net.Abs() {
		return risk.Position{}, ErrInvalid
	}
	if p.Net.Sign() == 0 {
		if row.LotCount != 0 || row.LastOpened != 0 || row.FirstDelayed != 0 || row.FirstImmediate != 0 || !p.Valid() {
			return risk.Position{}, ErrInvalid
		}
		return p, nil
	}
	s := risk.LotSummary{Count: row.LotCount, Total: total, FirstImmediate: lotTime(row.FirstImmediate),
		FirstDelayed: lotTime(row.FirstDelayed), LastOpened: lotTime(row.LastOpened), Pending: p.Lots}
	p.Lots = nil
	return p.WithLotSummary(s)
}

// The same transaction inserts the immutable leg, advances its exact prior
// head and applies FIFO via the head trigger. Never fall back after a failure.
func (f *Facts) savePositionLeg(ctx context.Context, prev risk.Position, eventID int64, at time.Time, leg bookedLeg) error {
	p, err := prev.Project(eventID, leg.movement(at))
	if err != nil {
		return err
	}
	result, err := changed(f.q.SavePositionLeg(ctx, db.SavePositionLegParams{
		Entity: prev.Entity, Instrument: leg.Instrument, Revision: p.Revision, EventID: eventID, Qty: leg.Quantity, Price: leg.Price,
		CounterValue: leg.Value, Fee: leg.Fee, FeeCurrency: leg.FeeCurrency, WindowRevision: leg.Window.Revision,
		LongUs: leg.Window.LongWait.Microseconds(), ShortUs: leg.Window.ShortWait.Microseconds(),
		Net: p.Net.String(), Average: p.Average.String(), Cost: p.OpenCost.String(), Realized: p.Realized.String(),
		ExcessUs: optionalMicros(p.ExcessSince), WakeUs: at.UnixMicro(),
	}))
	if err == nil && result.ID != p.Revision {
		return ErrConflict
	}
	return err
}
