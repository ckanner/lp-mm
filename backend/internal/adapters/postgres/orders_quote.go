package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/legs"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

type quoteLevel struct {
	Quantity, Price, Amount, BaseBPS, ExtraBPS, SpreadSource string
	Spot, FX                                                 pricing.Reference
	UnitCost                                                 pricing.Ratio
}
type quoteEvidence struct {
	Levels                                                             []quoteLevel
	AnchorAsset, AnchorRate, AnchorPrice, AnchorSource, AnchorQuantity string
	AnchorAt, AnchorUntil                                              int64
	AnchorHigh, AnchorOrigin                                           string `json:",omitempty"`
	AnchorVersion                                                      int64  `json:",omitempty"`
	// The band this quote was judged by. A later default never judges it again.
	AnchorLower, AnchorUpper  string `json:",omitempty"`
	Policy, Direction, Global int64
	Risk                      map[string]int64
	PriorPrice                string
	BoardRevision             int64
}

func (g orderGate) evidence(levels []pricing.Level, old string) []byte {
	b := g.budget
	e := quoteEvidence{BoardRevision: g.boardRevision, AnchorAsset: g.stable.Asset, AnchorRate: g.Plan.AnchorRate.String(), AnchorPrice: g.stable.Price.String(),
		AnchorSource: g.stable.Source, AnchorQuantity: g.stable.Inventory.String(), AnchorAt: g.stable.At.UnixMicro(), AnchorUntil: g.stable.Until.UnixMicro(),
		AnchorLower: g.Plan.PegLower.String(), AnchorUpper: g.Plan.PegUpper.String(),
		Policy: b.PolicyRevision, Direction: b.DirectionRevision, Global: b.GlobalRevision, Risk: map[string]int64{}, PriorPrice: old}
	if g.stable.Origin != "" {
		e.AnchorHigh, e.AnchorOrigin, e.AnchorVersion = g.stable.High.String(), g.stable.Origin, g.stable.Version
	}
	for pair, c := range g.Controls {
		e.Risk[pair] = c.Config.Revision
	}
	for _, l := range levels {
		e.Levels = append(e.Levels, quoteLevel{l.Quantity.String(), l.Price.String(), l.Amount.String(), l.BaseBPS.String(), l.ExtraBPS.String(), l.SpreadSource, l.Spot, l.FX, l.UnitCost})
	}
	data, _ := json.Marshal(e)
	return data
}
func decodeQuoteLevels(data []byte) ([]pricing.Level, error) {
	var e quoteEvidence
	if json.Unmarshal(data, &e) != nil || len(e.Levels) < 1 || len(e.Levels) > 5 {
		return nil, ErrInvalid
	}
	levels := make([]pricing.Level, len(e.Levels))
	for i, l := range e.Levels {
		q, e1 := amount.ParsePositive(l.Quantity, 18)
		p, e2 := amount.ParsePositive(l.Price, 18)
		a, e3 := amount.ParsePositive(l.Amount, 18)
		base, e4 := amount.Parse(l.BaseBPS, 18)
		extra, e5 := amount.Parse(l.ExtraBPS, 18)
		if errors.Join(e1, e2, e3, e4, e5) != nil || i > 0 && q.Cmp(levels[i-1].Quantity) <= 0 {
			return nil, ErrInvalid
		}
		levels[i] = pricing.Level{Quantity: q, Price: p, Amount: a, BaseBPS: base, ExtraBPS: extra, Spot: l.Spot, FX: l.FX, UnitCost: l.UnitCost, SpreadSource: l.SpreadSource}
	}
	return levels, nil
}

func orderError(err error) error {
	switch {
	case errors.Is(err, catalog.ErrClosed):
		return orders.ErrClosed
	case errors.Is(err, ErrExpired):
		return orders.ErrExpired
	case errors.Is(err, ErrCapacity), errors.Is(err, capacity.ErrNear), errors.Is(err, capacity.ErrFrozen), errors.Is(err, capacity.ErrOver), errors.Is(err, capacity.ErrLimit), errors.Is(err, catalog.ErrLimit):
		return orders.ErrLimit
	case errors.Is(err, pgx.ErrNoRows), errors.Is(err, catalog.ErrDisabled), errors.Is(err, catalog.ErrEvidence), errors.Is(err, catalog.ErrDepegged), errors.Is(err, capacity.ErrMarket), errors.Is(err, capacity.ErrPolicy):
		return orders.ErrUnavailable
	default:
		return err
	}
}

type lockedTerms struct {
	orders.Terms
	policy, product, fiat, board int64
	manual                       bool
	at                           time.Time
}

func (f *Facts) terms(ctx context.Context, s orders.Scope, id string, lock bool) (lockedTerms, error) {
	args := db.ReadQuoteParams{EntityID: s.Entity, InstitutionID: s.Institution, SubjectID: s.Subject, QuoteID: id, Trader: s.Channel == orders.Trader}
	if lock {
		if _, err := f.q.LockQuoteUsage(ctx, db.LockQuoteUsageParams(args)); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return lockedTerms{}, orders.ErrMissing
			}
			return lockedTerms{}, err
		}
	}
	r, err := f.q.ReadQuote(ctx, args)
	if errors.Is(err, pgx.ErrNoRows) {
		return lockedTerms{}, orders.ErrMissing
	}
	if err != nil {
		return lockedTerms{}, err
	}
	levels, err := decodeQuoteLevels(r.Snapshot)
	if err != nil {
		return lockedTerms{}, err
	}
	var env quoteEvidence
	_ = json.Unmarshal(r.Snapshot, &env)
	used, err := amount.Parse(r.UsedQty, 18)
	if err != nil || used.Cmp(levels[len(levels)-1].Quantity) > 0 {
		return lockedTerms{}, ErrInvalid
	}
	return lockedTerms{Terms: orders.Terms{ID: id, Pair: r.Pair, Side: r.Side, Levels: levels, Used: used, Revision: r.Revision,
		ExpiresAt: time.UnixMicro(r.ExpiresUs).UTC(), Closed: r.Closed, SingleUse: r.SingleUse}, at: time.UnixMicro(r.NowUs).UTC(),
		policy: r.PolicyRevision, board: env.BoardRevision, product: r.ProductRevision, fiat: r.FiatRevision, manual: r.Manual}, nil
}
func (f *Facts) LookupQuote(ctx context.Context, s orders.Scope, id string) (orders.Quote, error) {
	if !s.Valid() || !s.CanRead && !s.CanQuote {
		return orders.Quote{}, orders.ErrForbidden
	}
	q, err := f.terms(ctx, s, id, false)
	if err != nil {
		return orders.Quote{}, err
	}
	return q.Project(q.at), nil
}
func (f *Facts) auditOrder(ctx context.Context, s orders.Scope, ref, event string) error {
	return f.q.OrderAudit(ctx, db.OrderAuditParams{EntityID: s.Entity, InstitutionID: s.Institution, SubjectID: s.Subject,
		Actor: s.Actor, Channel: s.Channel, AuthRevision: s.AuthorizationRevision, Reference: ref, Event: event})
}

// RecordTradeRejection belongs in a separate transaction after a definitive
// rollback. Never infer rejection from a commit whose result is unknown.
func (f *Facts) RecordTradeRejection(ctx context.Context, s orders.Scope, ref, code string) error {
	if !s.Valid() || !orders.ValidID(ref) || !kind.MatchString(code) {
		return ErrInvalid
	}
	return f.auditOrder(ctx, s, ref, "REJECT_"+code)
}
func (f *Facts) saveQuote(ctx context.Context, s orders.Scope, g orderGate, side string, levels []pricing.Level, parent lockedTerms, reason, prior string) (orders.Quote, error) {
	end := g.At.Add(g.Policy.TTL).Truncate(time.Millisecond)
	if !g.boardUntil.IsZero() && g.boardUntil.Before(end) {
		end = g.boardUntil
	}
	if parent.ID != "" && end.After(parent.ExpiresAt) {
		end = parent.ExpiresAt
	}
	id, err := f.q.CreateQuote(ctx, db.CreateQuoteParams{EntityID: s.Entity, InstitutionID: s.Institution, SubjectID: s.Subject, Actor: s.Actor,
		Channel: s.Channel, AuthRevision: s.AuthorizationRevision, Pair: g.Plan.Pair, Side: side, PolicyRevision: g.rules.Revision, ProductRevision: g.Plan.Revision,
		FiatRevision: g.Plan.FiatRevision, CreatedUs: g.At.UnixMicro(), ExpiresUs: end.UnixMicro(), MaxQty: levels[len(levels)-1].Quantity.String(),
		SingleUse: g.Policy.SingleUse, Parent: parent.ID, Reason: reason, Snapshot: g.evidence(levels, prior)})
	if err != nil {
		return orders.Quote{}, err
	}
	if err = f.auditOrder(ctx, s, id, "QUOTE"); err != nil {
		return orders.Quote{}, err
	}
	t := orders.Terms{ID: id, Pair: g.Plan.Pair, Side: side, Revision: 1, ExpiresAt: end, Levels: levels}
	return t.Project(g.At), nil
}
func (f *Facts) RequestQuote(ctx context.Context, s orders.Scope, req orders.Request) (orders.Quote, error) {
	var q orders.Quote
	_, err := f.record(func() (Result, error) {
		if !s.Valid() || !s.CanQuote {
			return Result{}, orders.ErrForbidden
		}
		g, err := f.tradingGate(ctx, s, req.Pair, req.Side)
		if err != nil {
			return Result{}, orderError(err)
		}
		ladder, err := g.Build(g.rules, req)
		if err != nil {
			if (errors.Is(err, orders.ErrLimit) || errors.Is(err, orders.ErrUnavailable)) && g.DirectionLimited(g.rules, req) {
				return Result{}, quoteRefusal{err, quoteDirection}
			}
			if errors.Is(err, orders.ErrLimit) {
				return Result{}, g.valuationError(err)
			}
			return Result{}, err
		}
		q, err = f.saveQuote(ctx, s, g, req.Side, ladder.Levels, lockedTerms{}, "", "")
		return Result{}, err
	})
	return q, err
}

func (t lockedTerms) matches(g orderGate) error {
	if !g.At.Before(t.ExpiresAt) {
		return orders.ErrExpired
	}
	// The worker may switch its source without changing the internal route
	// alias. A quote from before origins were mandatory matches no book.
	for _, level := range t.Levels {
		for _, book := range g.Books {
			if book.Source == level.Spot.Source && (book.Origin != level.Spot.Origin ||
				book.Origin != "" && (book.Session != level.Spot.Session || level.Spot.Version < book.OriginSince || level.Spot.Version > book.Version)) {
				return orders.ErrUnavailable
			}
		}
	}
	if t.board != g.boardRevision || t.product != g.Plan.Revision || t.fiat != g.Plan.FiatRevision || t.policy != g.rules.Revision {
		return orders.ErrUnavailable
	}
	return nil
}
func (f *Facts) liveTerms(ctx context.Context, s orders.Scope, id string) (lockedTerms, orderGate, error) {
	q, err := f.terms(ctx, s, id, true)
	if err != nil {
		return lockedTerms{}, orderGate{}, err
	}
	if !q.at.Before(q.ExpiresAt) {
		return lockedTerms{}, orderGate{}, orders.ErrExpired
	}
	g, err := f.tradingGate(ctx, s, q.Pair, q.Side)
	if err != nil {
		return lockedTerms{}, orderGate{}, orderError(err)
	}
	return q, g, q.matches(g)
}

func adjusted(g orderGate, base lockedTerms, x orders.Override) (pricing.Level, string, error) {
	if base.manual || base.Closed || g.Policy.ManualBPS == "" {
		return pricing.Level{}, "", orders.ErrForbidden
	}
	ladder, err := g.Build(g.rules, orders.Request{Pair: base.Pair, Side: base.Side, Quantity: x.Quantity})
	if err != nil {
		return pricing.Level{}, "", err
	}
	total, _ := base.Used.Add(ladder.ExactQuantity)
	var prior pricing.Level
	for _, l := range base.Levels {
		if l.Quantity.Cmp(total) >= 0 {
			prior = l
			break
		}
	}
	if prior.Quantity.Sign() == 0 {
		return pricing.Level{}, "", orders.ErrLimit
	}
	if _, err = orders.Adjust(g.Plan, base.Side, prior, x.Price, g.Policy.ManualBPS); err != nil {
		return pricing.Level{}, "", err
	}
	var current pricing.Level
	for _, l := range ladder.Levels {
		if l.Quantity == ladder.ExactQuantity {
			current = l
			break
		}
	}
	level, err := orders.Adjust(g.Plan, base.Side, current, x.Price, g.Policy.ManualBPS)
	if err != nil {
		return pricing.Level{}, "", err
	}
	a, err := legs.Split(g.Plan, base.Side, level, level.Quantity)
	if err != nil {
		return pricing.Level{}, "", orders.ErrInvalid
	}
	return level, prior.Price.String(), g.Enabled(a)
}
func (f *Facts) AdjustQuote(ctx context.Context, s orders.Scope, x orders.Override) (orders.Quote, error) {
	var q orders.Quote
	_, err := f.record(func() (Result, error) {
		if !s.Valid() || s.Channel != orders.Trader || !s.CanAdjust || !s.CanQuote {
			return Result{}, orders.ErrForbidden
		}
		if !orders.ValidID(x.QuoteID) || x.Quantity == "" || strings.TrimSpace(x.Reason) == "" || len(x.Reason) > 512 || !utf8.ValidString(x.Reason) || strings.IndexFunc(x.Reason, unicode.IsControl) >= 0 {
			return Result{}, orders.ErrInvalid
		}
		base, g, err := f.liveTerms(ctx, s, x.QuoteID)
		if err != nil {
			return Result{}, err
		}
		level, prior, err := adjusted(g, base, x)
		if err != nil {
			return Result{}, err
		}
		q, err = f.saveQuote(ctx, s, g, base.Side, []pricing.Level{level}, base, x.Reason, prior)
		return Result{}, err
	})
	return q, err
}
