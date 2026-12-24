package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
	"github.com/jackc/pgx/v5"
)

// Keep pending evidence private to the adapter. The browser receives only
// explicitly selected fields, never the verifier or the stored document.
type pendingReport struct {
	evidence venue.Evidence
	fills    []venue.Fill
}
type ExternalSnapshot struct {
	resumption                                                                                                       resumption
	preview                                                                                                          *pendingReport
	OrderID, ClientID, Venue, Account, Instrument, Side, Quantity, LimitPrice, Filled, Pending, State, Reason, Proof string
	Version                                                                                                          int64
	Review                                                                                                           bool
	AsOf, VerifiedAt, LastReportAt                                                                                   time.Time
	Fills                                                                                                            []venue.Fill
	FillProof                                                                                                        map[string]string
	Holds                                                                                                            []hedge.Usage
}

type externalOrder struct {
	id, planID int64
	p          hedge.Plan
	prior      hedge.Prior
}

func (f *Facts) lockExternal(ctx context.Context, entity, orderID string) (externalOrder, error) {
	var none externalOrder
	n, err := strconv.ParseInt(strings.TrimPrefix(orderID, "H-"), 10, 64)
	if !identifier.MatchString(entity) || err != nil || n <= 0 || orderID != "H-"+strconv.FormatInt(n, 10) {
		return none, ErrInvalid
	}
	v, err := f.q.ExternalIntent(ctx, db.ExternalIntentParams{EntityID: entity, OrderID: n})
	if err != nil {
		return none, err
	}
	i := hedge.Intent{Key: risk.Key{Entity: entity, Instrument: v.Instrument}, Trigger: v.TriggerRef}
	id, p, err := f.lockHedge(ctx, i)
	if err != nil {
		return none, err
	}
	order, prior, err := f.orderHistory(ctx, p, id)
	if err != nil {
		return none, err
	}
	if order != n || prior.Version == math.MaxInt64 {
		return none, ErrConflict
	}
	return externalOrder{id: n, planID: id, p: p, prior: prior}, nil
}

// ExternalReview reads one consistent, entity-scoped order under the same
// lock as T22 and T23. Version 1 means no verified report has arrived yet.
func (f *Facts) ExternalReview(ctx context.Context, entity, orderID string) (ExternalSnapshot, error) {
	var s ExternalSnapshot
	x, err := f.lockExternal(ctx, entity, orderID)
	if err != nil {
		return s, err
	}
	v, err := f.q.ExternalSummary(ctx, db.ExternalSummaryParams{Entity: entity, OrderID: x.id, ReportID: x.prior.Version})
	if err != nil {
		return s, err
	}
	sources, err := f.q.ExternalSources(ctx, db.ExternalSourcesParams{EntityID: entity, OrderID: x.id})
	if err != nil {
		return s, err
	}
	holds, err := f.q.ExternalHolds(ctx, db.ExternalHoldsParams{EntityID: entity, PlanID: x.planID})
	if err != nil {
		return s, err
	}
	o := x.p.Order
	s = ExternalSnapshot{AsOf: time.UnixMicro(v.AsOfUs).UTC(), OrderID: orderID, ClientID: o.Key.ClientID, Venue: o.Key.Venue, Account: o.Key.Account, Instrument: x.p.Instrument,
		Side: string(o.Side), Quantity: o.Quantity.String(), LimitPrice: o.Limit.String(), Filled: x.prior.Filled.String(), Pending: v.Pending,
		State: v.State, Reason: v.Reason, Proof: v.Proof, Version: x.prior.Version + 1, Review: x.prior.Review || v.Manual,
		Fills: x.prior.Fills, FillProof: map[string]string{}}
	if s.resumption, err = f.hedgeResumption(ctx, entity, x.id, s); err != nil {
		return ExternalSnapshot{}, err
	}
	if v.LastReportUs > 0 {
		s.LastReportAt = time.UnixMicro(v.LastReportUs).UTC()
	}
	if (v.Proof == "") != (v.Evidence == nil) || (v.Proof == "") != (v.VerifiedUs == 0) {
		return ExternalSnapshot{}, ErrInvalid
	}
	if v.Proof != "" {
		e, fills, err := decodeProof(o, v.Evidence)
		if err != nil || v.VerifiedUs < 0 {
			return ExternalSnapshot{}, ErrInvalid
		}
		s.preview = &pendingReport{e, fills}
		s.VerifiedAt = time.UnixMicro(v.VerifiedUs).UTC()
	}
	for _, src := range sources {
		s.FillProof[src.TradeID] = src.EvidenceRef
	}
	for _, h := range holds {
		held, e1 := amount.Parse(h.Held, amount.MaxScale)
		spent, e2 := amount.Parse(h.Spent, amount.MaxScale)
		if e1 != nil || e2 != nil {
			return ExternalSnapshot{}, ErrInvalid
		}
		s.Holds = append(s.Holds, hedge.Usage{Asset: h.Asset, Held: held, Spent: spent})
	}
	return s, nil
}

type proofTrade struct {
	ID, Qty, Price, Fee, Asset string
	AtUS                       int64
}
type proofDocument struct {
	Remote, Status, Filled, Reason string
	AtUS                           int64
	Trades                         []proofTrade
}

func encodeProof(order venue.Order, e venue.Evidence, fills []venue.Fill) ([]byte, error) {
	if !identifier.MatchString(e.OrderID) || e.At.UnixMicro() <= 0 || e.At.Nanosecond()%1000 != 0 ||
		(e.Reason != "" && !identifier.MatchString(e.Reason)) {
		return nil, ErrInvalid
	}
	trades, err := spot.Reconcile(order, e, fills)
	if err != nil {
		return nil, ErrConflict
	}
	slices.SortFunc(trades, func(a, b venue.Fill) int { return strings.Compare(a.TradeID, b.TradeID) })
	doc := proofDocument{Remote: e.OrderID, Status: string(e.State), Filled: e.Filled.String(), Reason: e.Reason, AtUS: e.At.UnixMicro()}
	for _, t := range trades {
		if !identifier.MatchString(t.TradeID) || t.At.UnixMicro() <= 0 || t.At.Nanosecond()%1000 != 0 {
			return nil, ErrInvalid
		}
		if t.Fee.Sign() == 0 {
			t.FeeAsset = ""
		}
		doc.Trades = append(doc.Trades, proofTrade{ID: t.TradeID, Qty: t.Quantity.String(), Price: t.Price.String(),
			Fee: t.Fee.String(), Asset: t.FeeAsset, AtUS: t.At.UnixMicro()})
	}
	return json.Marshal(doc)
}

func decodeProof(order venue.Order, data []byte) (venue.Evidence, []venue.Fill, error) {
	var d proofDocument
	if json.Unmarshal(data, &d) != nil {
		return venue.Evidence{}, nil, ErrInvalid
	}
	q, err := amount.Parse(d.Filled, amount.MaxScale)
	if err != nil {
		return venue.Evidence{}, nil, ErrInvalid
	}
	e := venue.Evidence{Order: order, OrderID: d.Remote, State: venue.State(d.Status), Filled: q, Reason: d.Reason, At: time.UnixMicro(d.AtUS).UTC()}
	var fills []venue.Fill
	for _, t := range d.Trades {
		quantity, e1 := amount.ParsePositive(t.Qty, amount.MaxScale)
		price, e2 := amount.ParsePositive(t.Price, amount.MaxScale)
		fee, e3 := amount.Parse(t.Fee, amount.MaxScale)
		if e1 != nil || e2 != nil || e3 != nil {
			return venue.Evidence{}, nil, ErrInvalid
		}
		fills = append(fills, venue.Fill{Key: order.Key, OrderID: e.OrderID, TradeID: t.ID, Quantity: quantity, Price: price, Fee: fee,
			FeeAsset: t.Asset, At: time.UnixMicro(t.AtUS).UTC()})
	}
	canonical, err := encodeProof(order, e, fills)
	if err != nil {
		return venue.Evidence{}, nil, err
	}
	// JSONB reorders object keys. Compare the exact stored projection so
	// missing fields, duplicate trades and changed fee units cannot be repaired.
	if !equalRecord(data, canonical) {
		return venue.Evidence{}, nil, ErrInvalid
	}
	return e, fills, nil
}

// VerifyExternal is for an authenticated server-side proof importer only.
// Never expose this method as a browser payload. Checks cannot override a
// committed amount or order identity.
func (f *Facts) VerifyExternal(ctx context.Context, entity, verifier, orderID, proof string, e venue.Evidence, fills []venue.Fill) (Result, error) {
	return f.record(func() (Result, error) {
		if !validKeys(entity, proof, verifier) {
			return Result{}, ErrInvalid
		}
		x, err := f.lockExternal(ctx, entity, orderID)
		if err != nil {
			return Result{}, err
		}
		data, err := encodeProof(x.p.Order, e, fills)
		if err != nil {
			return Result{}, err
		}
		id, err := f.q.SaveExternalProof(ctx, db.SaveExternalProofParams{EntityID: entity, OrderID: x.id, ProofRef: proof,
			Verifier: verifier, ObservedVersion: x.prior.Version, Evidence: data})
		if errors.Is(err, pgx.ErrNoRows) {
			return replay(f.q.MatchExternalProof(ctx, db.MatchExternalProofParams{EntityID: entity, OrderID: x.id, ProofRef: proof, Verifier: verifier, Evidence: data}))
		}
		return Result{ID: id}, err
	})
}

// ReviewExternal is called after independent operator authorization. Web
// callers can name only an existing proof and the version they inspected.
// A concurrent receipt supersedes the stored observation irrevocably.
func (f *Facts) ReviewExternal(ctx context.Context, entity, actor, orderID, proof string, expected int64) (hedge.Assessment, error) {
	var a hedge.Assessment
	_, err := f.record(func() (Result, error) {
		if !validKeys(entity, proof, actor) || expected <= 0 {
			return Result{}, ErrInvalid
		}
		x, err := f.lockExternal(ctx, entity, orderID)
		if err != nil {
			return Result{}, err
		}
		if expected != x.prior.Version+1 {
			return Result{}, ErrConflict
		}
		latest, err := f.q.LatestExternalProof(ctx, db.LatestExternalProofParams{EntityID: entity, OrderID: x.id, ObservedVersion: x.prior.Version})
		if errors.Is(err, pgx.ErrNoRows) {
			return Result{}, ErrConflict
		}
		if err != nil {
			return Result{}, err
		}
		if latest.ProofRef != proof || latest.Verifier == actor {
			return Result{}, ErrConflict
		}
		e, fills, err := decodeProof(x.p.Order, latest.Evidence)
		if err != nil {
			return Result{}, err
		}
		report := hedge.Report{Intent: x.p.Intent, Actor: actor, Reference: proof, Channel: hedge.Manual,
			ExpectedVersion: x.prior.Version, Authorized: true, Evidence: e, Fills: fills}
		err = f.saveHedgeReport(ctx, report, &a)
		return Result{ID: a.Version}, err
	})
	if err != nil {
		return hedge.Assessment{}, err
	}
	return a, nil
}
