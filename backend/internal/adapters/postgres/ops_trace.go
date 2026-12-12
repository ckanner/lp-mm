package postgres

import (
	"context"
	"encoding/json"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

func (f *Facts) opTrace(ctx context.Context, s ops.Operator, id string) (ops.Trace, error) {
	row, e := f.q.OpsTrace(ctx, db.OpsTraceParams{Entity: s.Entity, Reference: id, ExternalRead: s.Has("EXTERNAL_READ"), CashRead: s.Has("CASH_READ"), ReconRead: s.Has("RECON_READ")})
	if e != nil {
		return ops.Trace{}, e
	}
	if row.Matches != 1 {
		return ops.Trace{}, opError("VERSION_CONFLICT")
	}
	var t ops.Trace
	var r orders.Receipt
	if json.Unmarshal(row.Receipt, &r) != nil || r.OrderID == "" || json.Unmarshal(row.Legs, &t.Legs) != nil || len(t.Legs) == 0 ||
		json.Unmarshal(row.Entries, &t.Entries) != nil || json.Unmarshal(row.Evidence, &t.Evidence) != nil {
		return ops.Trace{}, ErrInvalid
	}
	t.OrderID, t.QuoteID, t.Party, t.Side, t.Quantity, t.Price, t.Amount, t.Pair, t.FilledAt = r.OrderID, r.QuoteID, row.InstitutionID, r.Side, r.Quantity, r.Price, r.Amount, r.Pair, opTime(r.FilledAt)
	t.ObligationID, t.Revision, t.AsOf, t.ServerTime, t.ExpiresAt = "S-"+opNumber(row.Obligation), opNumber(row.AtUs), opStamp(row.AtUs), opStamp(row.ServerUs), opStamp(row.AtUs+opsViewTTL.Microseconds())
	if row.Batch > 0 {
		batch, e := f.opReport(ctx, s, "B-"+opNumber(row.Batch))
		if e != nil {
			return ops.Trace{}, e
		}
		t.Batch = &batch
		if encodedSize(t) > batchMaxBytes {
			t.Batch.SummaryOnly = true
			t.Batch.Findings = []ops.Finding{}
			t.Batch.Cursors = []ops.Cursor{}
		}
	}
	return t, nil
}
