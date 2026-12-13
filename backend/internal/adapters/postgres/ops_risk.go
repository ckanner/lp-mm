package postgres

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
)

const opsViewTTL = 3 * time.Second

func opTime(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z") }
func opStamp(us int64) string    { return opTime(time.UnixMicro(us)) }
func opNumber(n int64) string    { return strconv.FormatInt(n, 10) }
func opOptionalTime(us int64) *string {
	if us <= 0 {
		return nil
	}
	s := opStamp(us)
	return &s
}
func (f *Facts) TraderRisk(ctx context.Context, s ops.Operator) (ops.Risk, error) {
	if s.Role != "dealer" || !catalog.ValidSubject(s.Entity) || !catalog.ValidSubject(s.Actor) || s.Revision <= 0 || !s.Has("RISK_READ") {
		return ops.Risk{}, &ops.Failure{Code: "FORBIDDEN"}
	}
	r, e := f.readRiskFrame(ctx, s.Entity)
	return r.Platform(), e
}

type framePosition struct {
	ops.Position
	Stale                                        bool
	SinceUS, DueUS, MarkUS, FXAlertUS, ControlID int64
	Warning                                      string
}

func (f *Facts) readRiskFrame(ctx context.Context, entity string) (ops.Risk, error) {
	row, e := f.q.RiskFrame(ctx, entity)
	if e != nil {
		return ops.Risk{}, e
	}
	r := ops.Risk{Revision: opNumber(row.CapturedUs), ServerTime: opStamp(row.ServerUs), AsOf: opStamp(row.CapturedUs), Halted: row.Halted,
		Source: "LEDGER", Positions: []ops.Position{}, Alerts: []ops.Alert{}, Differences: []ops.Difference{}}
	var instruments []framePosition
	if json.Unmarshal(row.Summary, &r.Aggregate) != nil || json.Unmarshal(row.Instruments, &instruments) != nil || instruments == nil ||
		json.Unmarshal(row.Balances, &r.Balances) != nil || r.Balances == nil || row.CapturedUs <= 0 || row.ServerUs < row.CapturedUs {
		return ops.Risk{}, ErrInvalid
	}
	// The timestamp of collection cannot renew an old valuation. An
	// unpriced or stale position makes this view non-actionable.
	expiry := row.CapturedUs + opsViewTTL.Microseconds()
	for _, x := range instruments {
		x.Since, x.DueAt = opOptionalTime(x.SinceUS), opOptionalTime(x.DueUS)
		if x.Stale || x.MarkUS <= 0 || x.MarkUS > row.CapturedUs || x.Unrealized == nil || x.Sendable == nil {
			expiry = min(expiry, row.CapturedUs)
		} else {
			expiry = min(expiry, x.MarkUS+opsViewTTL.Microseconds())
		}
		ref := x.ExternalOrderID
		if ref == "" {
			ref = "R-" + opNumber(x.ControlID)
		}
		if x.Warning != "" {
			r.Alerts = append(r.Alerts, ops.Alert{ID: "AL-" + opNumber(x.ControlID), Source: x.Pair, Text: x.Warning, Since: opStamp(x.MarkUS), Reference: ref})
		}
		// Keep execution and position warnings independent. A gap does not
		// supersede a pending conflict or refresh a stale valuation.
		if x.FXAlertUS > 0 {
			r.Alerts = append(r.Alerts, ops.Alert{ID: "FX-" + opNumber(x.ControlID), Source: x.Pair, Text: "外汇回报待核实，保留在途", Since: opStamp(x.FXAlertUS), Reference: ref})
		}
		r.Positions = append(r.Positions, x.Position)
	}
	r.ExpiresAt = opStamp(expiry)
	return r, nil
}
