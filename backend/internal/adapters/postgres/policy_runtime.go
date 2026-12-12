package postgres

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/broker"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// A missing column identifies a historical migration replay only. A migrated
// empty object, stale signature, or invalidated account never takes this path.
func (f *Facts) guardQuote(g *orderGate, routes []liveRoute) bool {
	if g.profile == "" {
		return len(g.Controls) == 0 || f.profile == ""
	}
	var r board.Runtime
	if len(g.Controls) > 0 && f.profile != g.profile || json.Unmarshal([]byte(g.profile), &r) != nil || !r.Active(g.Plan.Entity, g.At.UnixMicro()) ||
		!r.WithinSingle(g.Policy, g.Plan.Pair, g.Limits.Single, g.Limits.Currency, g.At) {
		return false
	}
	s := g.product.Product.Settlement
	_, currency, _ := strings.Cut(g.Plan.Pair, "/")
	if s.PermitAnchor && (!slices.Contains(r.BankCurrencies, currency) || s.Rate != r.AnchorRate || s.Lower != r.DepegLower || s.Upper != r.DepegUpper) {
		return false
	}
	g.boardRevision = r.Revision
	g.boardUntil = time.UnixMicro(r.UntilUS).UTC()
	g.controls = maps.Clone(g.controls)
	for symbol := range g.Controls {
		c := g.controls[symbol]
		cfg, w, ok := r.Control(symbol)
		if !ok || g.controls == nil {
			return false
		}
		c.Config, c.Window = cfg, w
		g.controls[symbol] = c
	}
	for i := range routes {
		routes[i].authority = &r
	}
	return true
}

func guardOffers(raw string, r *HedgeRequest, offers []hedge.Offer, us int64) ([]hedge.Offer, error) {
	if raw == "" {
		return offers, nil
	}
	var v board.Runtime
	if json.Unmarshal([]byte(raw), &v) != nil || !v.Active(r.Intent.Entity, us) {
		return nil, venue.ErrUnavailable
	}
	cfg, _, ok := v.Control(r.Intent.Instrument)
	if !ok {
		return nil, venue.ErrUnavailable
	}
	r.Risk.Config = cfg
	out := offers[:0]
	for _, x := range offers {
		src, ok := v.Source(x.Venue, r.Intent.Instrument, x.Account, x.Inventory)
		if !ok || src.Revision != x.Revision || src.FeeBasis != string(x.FeeBasis) || src.FeeRate != x.FeeRate.String() || !v.Fence(src, &x.Book, us) {
			continue
		}
		out = append(out, x)
	}
	return out, nil
}
func guardBroker(raw string, x broker.Session, r *broker.Request, b *market.Snapshot, us int64) bool {
	if raw == "" {
		return true
	}
	var v board.Runtime
	if json.Unmarshal([]byte(raw), &v) != nil || !v.Active(x.Entity, us) {
		return false
	}
	cfg, _, ok := v.Control(x.Pair)
	src, live := v.Source(x.Venue, x.Pair, x.Alias, x.Position)
	if !ok || !live || src.Revision != r.Revision || src.Collateral != x.Collateral || src.FeePerBase != r.FeePerBase.String() || !v.Fence(src, b, us) {
		return false
	}
	r.Risk.Config = cfg
	return true
}
