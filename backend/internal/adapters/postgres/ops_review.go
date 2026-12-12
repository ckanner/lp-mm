package postgres

import (
	"context"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

func opReviewCase(x ExternalSnapshot) ops.ReviewCase {
	c := ops.ReviewCase{AsOf: opTime(x.AsOf), ExternalID: x.OrderID, Revision: opNumber(x.Version), Venue: x.Venue, Account: x.Account, Pair: x.Instrument, Side: x.Side,
		State: "OPEN", Requested: x.Quantity, Confirmed: x.Filled, Held: x.Pending, Released: "0", Reason: x.Reason, Proof: x.Proof, Fills: []ops.Fill{},
		CheckedAt: opOptionalTime(optionalMicros(x.VerifiedAt)), LastEvent: opOptionalTime(optionalMicros(x.LastReportAt))}
	switch x.State {
	case "FILLED":
		c.State = "FILLED"
	case "CANCELED", "REJECTED":
		c.State = "CANCELLED"
		requested, _ := amount.Parse(x.Quantity, 18)
		filled, _ := amount.Parse(x.Filled, 18)
		released, _ := requested.Sub(filled)
		c.Released = released.String()
	case "SENDING":
		c.State = "UNVERIFIED"
	}
	if x.Review {
		c.State = "UNVERIFIED"
	}
	for _, v := range x.Fills {
		c.Fills = append(c.Fills, ops.Fill{FillID: v.TradeID, Price: v.Price.String(), Quantity: v.Quantity.String(), At: opTime(v.At), Proof: x.FillProof[v.TradeID]})
	}
	// An external order has no independent resend allowance. Only the risk
	// service can calculate sendable size for its instrument.
	return c
}
func (f *Facts) opExternal(ctx context.Context, s ops.Operator, id string) (ops.ReviewCase, error) {
	if opID(id, "H-") == 0 {
		return ops.ReviewCase{}, opMissing()
	}
	x, e := f.ExternalReview(ctx, s.Entity, id)
	if e != nil {
		return ops.ReviewCase{}, e
	}
	return opReviewCase(x), nil
}
func (f *Facts) opReview(ctx context.Context, s ops.Operator, c ops.Review) (opResult, error) {
	if !s.EntityWide() {
		return opResult{}, opForbidden()
	}
	expected := opID(c.ExpectedVersion, "")
	if expected == 0 || !recon.ValidRef(c.Proof) {
		return opResult{}, opInvalid()
	}
	prior, e := f.opExternal(ctx, s, c.ExternalID)
	if e != nil {
		return opResult{}, e
	}
	if prior.Revision != c.ExpectedVersion {
		return opResult{}, opVersion(opID(prior.Revision, ""))
	}
	if prior.Proof != c.Proof {
		return opResult{}, opError("EVIDENCE_MISMATCH")
	}
	a, e := f.ReviewExternal(ctx, s.Entity, s.Actor, c.ExternalID, c.Proof, expected)
	if e != nil {
		return opResult{}, e
	}
	current, e := f.opExternal(ctx, s, c.ExternalID)
	if e != nil {
		return opResult{}, e
	}
	status := string(a.Outcome)
	if a.Outcome == hedge.Alert {
		status = "EXECUTION_MISMATCH"
	}
	// A conflict assessment is itself an immutable quarantine event. Return
	// it with a receipt; the outer transport must not force a rollback.
	audit := ops.Audit{Section: "external", Kind: "EXTERNAL_REVIEW", ResourceID: c.ExternalID, Version: current.Revision, OldValue: prior.State, NewValue: current.State}
	return opResult{global: true, Receipt: ops.Receipt{Audit: &audit, Status: status, Current: current}}, nil
}
