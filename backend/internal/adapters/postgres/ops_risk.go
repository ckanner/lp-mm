package postgres

import (
	"cmp"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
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
	r, e := f.readRiskFrame(ctx, s.Entity, false)
	return r.Platform(), e
}

type framePosition struct {
	ops.Position
	Stale                                        bool
	OpenCost                                     string
	SinceUS, DueUS, MarkUS, FXAlertUS, ControlID int64
	Warning                                      string
}

// value closes the position on the live books, in the quote currency and in US
// dollars. The worst venue counts. Without a live price there is no figure, and
// neither zero nor the last known one may take its place.
func (x framePosition) value(books []json.RawMessage, us int64) (profit, gross *amount.Decimal) {
	net, _ := amount.ParseSigned(x.Net, amount.MaxScale)
	cost, _ := amount.ParseSigned(x.OpenCost, amount.MaxScale)
	if net.Sign() == 0 {
		return &amount.Decimal{}, &amount.Decimal{}
	}
	for _, raw := range books {
		var c routeBook
		if json.Unmarshal(raw, &c) != nil || x.Pair != market.StableDollar && c.Route.Pair != x.Pair {
			continue
		}
		b, err := c.decode(us)
		if x.Pair == market.StableDollar {
			if !time.UnixMicro(us).Before(b.Peg.Until) {
				continue
			}
			b = orders.DollarBook(b)
		}
		if err != nil || len(b.Bids) == 0 || len(b.Asks) == 0 {
			continue
		}
		p, _ := net.Mul(b.Bids[0].Price)
		p, _ = p.Sub(cost)
		if net.Sign() < 0 {
			p, _ = net.Mul(b.Asks[0].Price)
			p, _ = p.Add(cost)
		}
		if profit == nil || p.Cmp(*profit) < 0 {
			profit = &p
		}
		if m, ok := liveMark(b, us); ok {
			v, _ := net.Abs().Mul(m.For(net))
			if gross == nil || v.Cmp(*gross) > 0 {
				gross = &v
			}
		}
	}
	return profit, gross
}

type frameLimits struct {
	LongUSD, ShortUSD string
}

type frameSummary struct {
	ops.Aggregate
	USDLimits []frameLimits
	Ended     []endedHedge
	Stalled   []stalledHedge
}

// convertState words how close the conversion desk is to its own limit, see
// wallet_convert_usage. It has nothing to say below the alarm.
var convertState = map[int32]string{1: "已到告警线，上限 ", 2: "已达到上限，同方向的兑换不再成交，上限 "}

// conversion completes the position that only conversions move. Nothing hedges it
// by itself, and its limit comes from the terms of the direction that led here.
// Nobody records when that limit was reached, so its alarm is as old as the view.
func (f *Facts) conversion(ctx context.Context, entity, asOf string, x *ops.Position) ([]ops.Alert, error) {
	x.Sendable = new("0")
	if x.Net == "0" {
		return nil, nil
	}
	u, err := f.q.ConvertUsage(ctx, entity)
	if err != nil {
		return nil, err
	}
	limit := ops.Alert{ID: "CONVERT-LIMIT", Source: x.Pair, Since: asOf, ObservedOnly: true, Reference: "CONVERT_LIMIT"}
	if u.InventoryLimit == "" {
		limit.Text = "兑换持仓 " + x.Net + " USDT 没有对应方向的兑换条款，也就没有上限。请核对兑换条款。"
	} else {
		x.Limit = &u.InventoryLimit
		if words := convertState[u.State]; words != "" {
			limit.Text = "兑换持仓 " + x.Net + " USDT " + words + u.InventoryLimit + " USDT。"
		}
	}
	out := []ops.Alert{{ID: "CONVERT-USDT", Source: x.Pair, Text: "该币对不自动对冲，待兑换功能处理", Since: *cmp.Or(x.Since, &asOf), ObservedOnly: x.Since == nil, Reference: "CONVERT"}}
	if limit.Text != "" {
		out = append(out, limit)
	}
	return out, nil
}

type stalledHedge struct {
	Pair               string
	Withdrawn, SinceUS int64
}

func (h stalledHedge) alert() ops.Alert {
	return ops.Alert{ID: "HW-" + strings.ReplaceAll(h.Pair, "/", "-"), Source: h.Pair, Since: opStamp(h.SinceUS), Reference: "HEDGE_STALLED",
		Text: "对冲连续 " + opNumber(h.Withdrawn) + " 次在发送前撤回，敞口仍在。报价与下单已停，对冲仍在重试，发出后自动恢复。请核对费用上限、余额与场所规则。"}
}

type endedHedge struct {
	ID, SinceUS                   int64
	Pair, State, Filled, Quantity string
}

// The rest of an ended hedge is still exposure. Name the original order, so
// that an operator can read its final state and confirm it.
func (h endedHedge) alert() ops.Alert {
	end := map[string]string{"CANCELED": "已撤余", "REJECTED": "被拒", "FILLED": "撤余后补记为全部成交"}[h.State]
	id := "H-" + opNumber(h.ID)
	return ops.Alert{ID: "HR-" + opNumber(h.ID), Source: h.Pair, Since: opStamp(h.SinceUS), Reference: id,
		Text: "外单 " + id + " " + end + "，成交 " + h.Filled + " / " + h.Quantity + "。报价与对冲已停，请在外单核查页确认恢复。"}
}

// Use the posted net in the same statement snapshot as the limits. Do not
// conflate gross portfolio value or the display-only sign of margin with USD
// exposure. One warning per side keeps the frame independent of client count.
func dollarWarnings(r *ops.Risk, limits []frameLimits) {
	if len(limits) == 0 {
		return
	}
	warn := func(code, text string) {
		r.Alerts = append(r.Alerts, ops.Alert{ID: "USD-" + code, Source: "美元净敞口", Text: text, Since: r.AsOf, ObservedOnly: true, Reference: "USD_" + code})
	}
	var net amount.Decimal // No posted USD accounts has the same meaning as CurrentUSD.
	for _, b := range r.Balances {
		if b.Asset == "USD" {
			if b.Net == nil {
				warn("NET", "美元净额超出可表示范围。请核对逐币账本，暂停依赖此读数。")
				return
			}
			var err error
			net, err = amount.ParseSigned(*b.Net, amount.MaxScale)
			if err != nil {
				warn("NET", "美元净额不可用。请核对逐币账本，暂停依赖此读数。")
				return
			}
		}
	}
	var hit, invalid bool
	for _, p := range limits {
		long, longErr := amount.ParsePositive(p.LongUSD, amount.MaxScale)
		short, shortErr := amount.ParsePositive(p.ShortUSD, amount.MaxScale)
		_, alarm, err := risk.USDGate(net, amount.Decimal{}, long, short)
		if longErr != nil || shortErr != nil || err != nil {
			invalid = true
			continue
		}
		hit = hit || alarm
	}
	if invalid {
		warn("RULES", "有法币报价规则缺少有效的美元上限。请核对多头和空头配置。")
	}
	if hit {
		if net.Sign() > 0 {
			warn("LONG", "美元净多头 "+net.String()+" USD 已达到至少一条法币报价规则的上限。相应规则暂停增加多头，减仓仍须通过其余检查。")
		} else {
			warn("SHORT", "美元净空头 "+net.Abs().String()+" USD 已达到至少一条法币报价规则的上限。相应规则暂停增加空头，减仓仍须通过其余检查。")
		}
	}
}

// sum adds up positions in dollars. One without a price takes the whole figure
// away, and so does having none.
type sum struct {
	value   amount.Decimal
	parts   int
	unknown bool
}

func (s *sum) add(part *amount.Decimal) {
	if s.parts++; part == nil {
		s.unknown = true
		return
	}
	s.value, _ = s.value.Add(*part)
}

func (s sum) text() *string {
	if s.parts == 0 || s.unknown {
		return nil
	}
	v, _ := s.value.Round(amount.MaxScale, amount.Ceiling)
	return new(v.String())
}

func (f *Facts) readRiskFrame(ctx context.Context, entity string, includeWarnings bool) (ops.Risk, error) {
	row, e := f.q.RiskFrame(ctx, db.RiskFrameParams{Entity: entity, IncludeWarnings: includeWarnings})
	if e != nil {
		return ops.Risk{}, e
	}
	r := ops.Risk{Revision: opNumber(row.CapturedUs), ServerTime: opStamp(row.ServerUs), AsOf: opStamp(row.CapturedUs), Halted: row.Halted,
		Source: "LEDGER", Positions: []ops.Position{}, Alerts: []ops.Alert{}, Differences: []ops.Difference{}}
	var instruments []framePosition
	var summary frameSummary
	var books []json.RawMessage
	if json.Unmarshal(row.Summary, &summary) != nil || json.Unmarshal(row.Instruments, &instruments) != nil || instruments == nil ||
		json.Unmarshal(row.Books, &books) != nil || json.Unmarshal(row.Balances, &r.Balances) != nil || r.Balances == nil || row.CapturedUs <= 0 || row.ServerUs < row.CapturedUs {
		return ops.Risk{}, ErrInvalid
	}
	r.Aggregate = summary.Aggregate
	dollarWarnings(&r, summary.USDLimits)
	for _, h := range summary.Ended {
		r.Alerts = append(r.Alerts, h.alert())
	}
	for _, h := range summary.Stalled {
		r.Alerts = append(r.Alerts, h.alert())
	}
	// The timestamp of collection cannot renew an old valuation. An
	// unpriced or stale position makes this view non-actionable.
	expiry := row.CapturedUs + opsViewTTL.Microseconds()
	// The limit of the institutions covers their own positions. The sum with the
	// conversions is shown beside it and limits nothing.
	var own, total sum
	for _, x := range instruments {
		x.Since, x.DueAt = opOptionalTime(x.SinceUS), opOptionalTime(x.DueUS)
		profit, gross := x.value(books, row.CapturedUs)
		if x.Unrealized = nil; profit != nil {
			p, _ := profit.Round(amount.MaxScale, amount.Floor)
			x.Unrealized = new(p.String())
		}
		total.add(gross)
		if risk.DeskOf(x.Pair) == risk.TradingDesk {
			own.add(gross)
		}
		if x.Pair == market.StableDollar {
			// Nothing evaluates this position, so only its price can expire.
			alerts, err := f.conversion(ctx, entity, r.AsOf, &x.Position)
			if err != nil {
				return ops.Risk{}, err
			}
			r.Alerts = append(r.Alerts, alerts...)
			if x.Unrealized == nil {
				expiry = row.CapturedUs
			}
		} else if x.Stale || x.MarkUS <= 0 || x.MarkUS > row.CapturedUs || x.Unrealized == nil || x.Sendable == nil {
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
	if own.parts > 0 {
		r.Aggregate.Exposure = own.text()
	}
	r.Aggregate.Combined = total.text()
	r.ExpiresAt = opStamp(expiry)
	return r, nil
}
