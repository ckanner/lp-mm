package postgres

import (
	"context"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// RecordDecline is installed on the dispatcher, never exposed to the browser
// or recovery worker. Only an authenticated synchronous rejection of this
// precise original claim can close an order with no external identifier.
func (s *Store) RecordDecline(ctx context.Context, c hedge.Permit, e venue.Evidence) error {
	return s.WithinFacts(ctx, func(f *Facts) error {
		id, p, err := f.lockHedge(ctx, c.Intent)
		if err != nil {
			return err
		}
		a, err := hedge.Declined(p, c, e)
		if err != nil {
			return err
		}
		order, prior, err := f.orderHistory(ctx, p, id)
		if err != nil {
			return err
		}
		if c.OrderID != order || prior.Version != 0 || prior.Filled.Sign() != 0 {
			return ErrConflict
		}
		if _, err = f.lockPosition(ctx, p.Key, true); err != nil {
			return err
		}
		if err = f.lockHedgeInventory(ctx, p); err != nil {
			return err
		}
		if _, err = changed(f.q.VerifyDirectClaim(ctx, db.VerifyDirectClaimParams{Entity: p.Entity, Plan: id, OrderID: order, Action: c.ControlID,
			Claimed: c.Claimed.UnixMicro(), Deadline: c.Deadline.UnixMicro(), Received: e.At.UnixMicro()})); err != nil {
			return err
		}
		const actor = "venue-sender"
		if err = f.applyHedge(ctx, p, id, order, actor, prior.State, a); err != nil {
			return err
		}
		_, err = f.q.RecordHedgeReport(ctx, db.RecordHedgeReportParams{EntityID: p.Entity, OrderID: order, Actor: actor, Channel: "DIRECT",
			EvidenceRef: e.Proof(), ProofHash: hedgeProof(hedge.Report{Evidence: e}), Outcome: string(a.Outcome), Reason: a.Reason,
			AnnouncedText: "0", Terminal: string(a.Terminal), AppliedState: string(a.State), BookedText: "0"})
		return err
	})
}
