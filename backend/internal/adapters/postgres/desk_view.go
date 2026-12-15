package postgres

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

func (f *Facts) deskPairs(ctx context.Context, s orders.Scope) ([]desk.Pair, error) {
	rows, err := f.q.DeskPairs(ctx, db.DeskPairsParams{Entity: s.Entity, Institution: s.Institution, Subject: s.Subject})
	if err != nil {
		return nil, err
	}
	var out []desk.Pair
	for _, row := range rows {
		var p catalog.Product
		key := catalog.Key{Entity: s.Entity, Institution: s.Institution, Pair: row.Pair}
		if json.Unmarshal(row.Definition, &p) != nil || p.Validate(key) != nil {
			return nil, ErrInvalid
		}
		if !p.Enabled || p.Settlement.PermitAnchor && !row.FiatEnabled || !orders.SettlementSupported(row.Pair, p.Settlement.Asset) {
			continue
		}
		base, counter, _ := strings.Cut(row.Pair, "/")
		// Product.Validate bounds every scale by MaxScale.
		out = append(out, desk.Pair{Base: base, Counter: counter, Quantity: uint32(p.QuantityScale), Price: uint32(p.PriceScale), Amount: uint32(p.AmountScale)})
	}
	return out, nil
}

type dealerView struct {
	desk.Ladder
	sources []string
}

func (v *dealerView) constrain(t time.Time) {
	if v.Until.IsZero() || t.Before(v.Until) {
		v.Until = t
	}
}

// This view is indicative only. No quote ID or customer intent is created.
// Validity is capped by the earliest input on either side of the displayed book.
func (v *dealerView) merge(g orderGate, ladder pricing.Ladder, adjust bool) error {
	depth := ladder.Depth()
	if len(depth) == 0 {
		return orders.ErrUnavailable
	}
	v.At = g.At
	v.constrain(g.At.Add(g.Policy.TTL))
	v.constrain(g.stable.Until)
	for _, symbol := range []string{g.Plan.Spot, g.Plan.FX} {
		if symbol != "" {
			v.constrain(g.controls[symbol].Until)
		}
	}
	p, err := amount.Parse(g.Policy.ManualBPS, amount.MaxScale)
	if err == nil && adjust {
		// Bound a whole-basis-point UI conservatively. The server enforces
		// the full decimal policy against both original and current prices.
		whole, _, _ := strings.Cut(p.String(), ".")
		v.ManualAllowed = true
		v.MaxDeviationBPS = whole
	}
	var points []desk.Point
	for _, b := range depth {
		for _, ref := range []pricing.Reference{b.End.Spot, b.End.FX} {
			if ref.Venue != "" {
				v.sources = append(v.sources, cmp.Or(ref.Origin, ref.Venue))
				v.constrain(ref.ValidUntil)
			}
		}
		points = append(points, desk.Point{Quantity: b.End.Quantity.String(), Price: b.Marginal.String(), Indicative: b.End.Price.String()})
	}
	if ladder.Side == pricing.Buy {
		v.Buy = points
	} else {
		v.Sell = points
	}
	return nil
}

func (f *Facts) deskLadder(ctx context.Context, s orders.Scope, x orders.Request) (desk.Ladder, error) {
	var v dealerView
	v.Pair, v.MaxDeviationBPS = x.Pair, "0"
	var reason error
	for _, side := range []string{pricing.Buy, pricing.Sell} {
		x.Side = side
		g, err := f.tradingGate(ctx, s, x.Pair, side)
		if err == nil {
			var ladder pricing.Ladder
			ladder, err = g.Build(g.rules, x)
			if err == nil {
				err = v.merge(g, ladder, s.CanAdjust)
			}
		}
		if err != nil {
			reason = orderError(err)
			if !errors.Is(reason, orders.ErrLimit) && !errors.Is(reason, orders.ErrUnavailable) {
				return desk.Ladder{}, reason
			}
		}
	}
	if v.At.IsZero() {
		return desk.Ladder{}, reason
	}
	v.Until = v.Until.Truncate(time.Millisecond)
	if !v.At.Before(v.Until) {
		return desk.Ladder{}, orders.ErrUnavailable
	}
	v.Source = dealerSource(v.sources)
	// Include the authorized partition in the digest even for equal prices.
	data, _ := json.Marshal([]any{s.Entity, s.Institution, s.Subject, s.AuthorizationRevision, v.Ladder})
	tag := sha256.Sum256(data)
	v.Serial = hex.EncodeToString(tag[:])
	return v.Ladder, nil
}

func dealerSource(sources []string) string {
	slices.Sort(sources)
	label := strings.Join(slices.Compact(sources), " / ")
	if label == "" {
		return "结算基准"
	}
	if len(label) > 128 {
		return "多来源合成"
	}
	return label
}
