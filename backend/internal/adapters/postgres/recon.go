package postgres

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/legs"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

type reconTrade struct {
	ID, ProductRev, FiatRev, Created                        int64
	Entity, Institution, Pair, Side, Quantity, Price, Quote string
	Product                                                 catalog.Product
	Snapshot                                                quoteEvidence
	Receipt                                                 orders.Receipt
	Booking                                                 bookedRisk
	Charge                                                  reconCharge
	Manual                                                  bool
}

// reconCharge is the credit taken by the order and the rate stored with it.
type reconCharge struct {
	Notional, Held, Currency string
	AtUS                     int64
	FX                       capacity.Valuation
}

// Only the stored rate can explain the stored amount. A missing part explains
// nothing, whatever the market says today.
func (c reconCharge) exact(pair string, cash amount.Decimal) bool {
	_, counter, _ := strings.Cut(pair, "/")
	n, err := c.FX.Convert(cash, time.UnixMicro(c.AtUS))
	return err == nil && c.FX.From == counter && c.FX.Into == c.Currency && n.String() == c.Notional && c.Held == c.Notional
}

func (t reconTrade) exact() bool {
	r, q := t.Receipt, t.Snapshot
	if r.OrderID != "O"+strconv.FormatInt(t.ID, 10) || t.Quote != r.QuoteID || r.Price != t.Price || r.Pair != t.Pair || r.Side != t.Side || r.Quantity != t.Quantity {
		return false
	}
	anchor, _ := amount.Parse(q.AnchorPrice, 18)
	high, _ := amount.Parse(q.AnchorHigh, 18)
	qty, e1 := amount.Parse(q.AnchorQuantity, 18)
	// The band comes from the quote and is never filled in from today's default.
	// It has to be the product's own band where the product sets one.
	band := &t.Product.Settlement
	band.Lower, band.Upper = cmp.Or(band.Lower, q.AnchorLower), cmp.Or(band.Upper, q.AnchorUpper)
	v := catalog.Version{Key: catalog.Key{Entity: t.Entity, Institution: t.Institution, Pair: t.Pair}, Product: t.Product, Revision: t.ProductRev, FiatRevision: t.FiatRev, FiatEnabled: t.FiatRev > 0}
	p, e2 := v.Resolve(time.UnixMicro(t.Created), catalog.Observation{Entity: t.Entity, Asset: q.AnchorAsset, Source: q.AnchorSource, At: time.UnixMicro(q.AnchorAt),
		Until: time.UnixMicro(q.AnchorUntil), InventoryKnown: true, Inventory: qty, Price: anchor, High: high, Origin: q.AnchorOrigin, Version: q.AnchorVersion})
	data, _ := json.Marshal(q)
	levels, e3 := decodeQuoteLevels(data)
	size, e4 := amount.ParsePositive(r.Quantity, 18)
	used, e5 := amount.ParsePositive(r.UsedQuantity, 18)
	if errors.Join(e1, e2, e3, e4, e5) != nil || used.Cmp(size) < 0 || p.AnchorRate.String() != q.AnchorRate ||
		p.PegLower.String() != q.AnchorLower || p.PegUpper.String() != q.AnchorUpper {
		return false
	}
	for _, l := range levels {
		if l.Quantity.Cmp(used) < 0 {
			continue
		}
		if l.Price.String() != t.Price || !recon.Rate(p, t.Side, l, t.Manual) {
			return false
		}
		a, err := legs.Split(p, t.Side, l, size)
		if err != nil || a.Amount.String() != r.Amount || !t.Charge.exact(t.Pair, a.Amount) {
			return false
		}
		var windows []risk.Window
		for _, leg := range t.Booking.Legs {
			if leg.Window.Revision > 0 {
				windows = append(windows, leg.Window)
			}
		}
		expected, e := customerBooking(a, windows)
		actual, _ := json.Marshal(t.Booking)
		rebuilt, _ := json.Marshal(expected)
		return e == nil && bytes.Equal(actual, rebuilt)
	}
	return false
}

type reconMaterial struct {
	recon.Cut
	Metrics []recon.Metric
	Trades  []reconTrade
}

func (f *Facts) reconCut(ctx context.Context, entity string, id int64) (reconMaterial, error) {
	row, err := f.q.ReadReconCut(ctx, db.ReadReconCutParams{EntityID: entity, ID: id})
	if err != nil {
		return reconMaterial{}, err
	}
	var m reconMaterial
	if json.Unmarshal(row.Material, &m) != nil || m.Metrics == nil || m.Trades == nil {
		return reconMaterial{}, ErrInvalid
	}
	m.Entity, m.ID, m.Zone, m.At, m.Snapshot = row.EntityID, row.ID, row.Zone, time.UnixMicro(row.CapturedUs).UTC(), row.Snapshot
	return m, nil
}
func (f *Facts) CaptureRecon(ctx context.Context, x recon.Capture) (recon.Cut, error) {
	var c recon.Cut
	_, err := f.record(func() (Result, error) {
		if !x.Valid() {
			return Result{}, recon.ErrInvalid
		}
		if x.Brokers == nil {
			x.Brokers = []recon.Mapping{}
		}
		b, _ := json.Marshal(x.Brokers)
		id, e := f.q.CaptureRecon(ctx, db.CaptureReconParams{Entity: x.Entity, Reference: x.Reference, Actor: x.Actor, Owner: x.Owner, Zone: x.Zone, Brokers: b})
		if errors.Is(e, pgx.ErrNoRows) {
			old, err := replay(f.q.MatchReconCut(ctx, db.MatchReconCutParams{EntityID: x.Entity, Reference: x.Reference, Actor: x.Actor, OwnerKey: x.Owner, Zone: x.Zone, Brokers: b}))
			id, e = old.ID, err
		}
		if e != nil {
			return Result{}, e
		}
		material, e := f.reconCut(ctx, x.Entity, id)
		c = material.Cut
		return Result{ID: id}, e
	})
	return c, err
}
func (f *Facts) RunRecon(ctx context.Context, x recon.Request) (recon.Report, error) {
	var report recon.Report
	_, err := f.record(func() (Result, error) {
		if !x.Valid() {
			return Result{}, recon.ErrInvalid
		}
		m, err := f.reconCut(ctx, x.Entity, x.CutID)
		if err != nil {
			return Result{}, err
		}
		for _, t := range m.Trades {
			status := "DIFFERENCE"
			if t.exact() {
				status = "EXACT"
			}
			ref := "O" + strconv.FormatInt(t.ID, 10)
			m.Metrics = append(m.Metrics, recon.Metric{Check: recon.Price, Trace: ref, Datum: recon.Datum{Key: recon.Key{Kind: "LOCAL", Asset: t.Pair, Reference: ref, Field: "PRICE"}, Value: "EXACT"}, Compare: status})
		}
		r, err := recon.Compare(m.Cut, m.Metrics, x)
		if err != nil {
			return Result{}, err
		}
		input, _ := json.Marshal(x.Sheets)
		output, _ := json.Marshal(r)
		args := db.SaveReconRunParams{EntityID: x.Entity, Reference: x.Reference, Actor: x.Actor, OwnerKey: x.Owner, CutID: x.CutID, Evidence: input, Result: output}
		id, err := f.q.SaveReconRun(ctx, args)
		if errors.Is(err, pgx.ErrNoRows) {
			old, e := replay(f.q.MatchReconRun(ctx, db.MatchReconRunParams(args)))
			id, err = old.ID, e
		}
		if err != nil {
			return Result{}, err
		}
		r.ID = id
		report = r
		return Result{ID: id}, nil
	})
	return report, err
}
func (f *Facts) NoteRecon(ctx context.Context, n recon.Note) (Result, error) {
	return f.record(func() (Result, error) {
		if !n.Valid() {
			return Result{}, recon.ErrInvalid
		}
		id, e := f.q.AddReconNote(ctx, db.AddReconNoteParams{Entity: n.Entity, Batch: n.ReportID, Finding: n.FindingID, Operation: n.OperationID, Actor: n.Actor,
			Proof: n.Proof, Reason: n.Reason, Expected: n.Expected})
		if errors.Is(e, pgx.ErrNoRows) {
			return replay(f.q.MatchReconNote(ctx, db.MatchReconNoteParams{EntityID: n.Entity, RunID: n.ReportID, FindingID: n.FindingID,
				OperationID: n.OperationID, Actor: n.Actor, Proof: n.Proof, Reason: n.Reason, Expected: n.Expected}))
		}
		return Result{ID: id}, e
	})
}
func (f *Facts) ReadRecon(ctx context.Context, entity string, id int64) (recon.Report, error) {
	row, e := f.q.ReadReconRun(ctx, db.ReadReconRunParams{EntityID: entity, ID: id})
	if e != nil {
		return recon.Report{}, e
	}
	var r recon.Report
	var notes []recon.Note
	if json.Unmarshal(row.Result, &r) != nil || r.Cut.Entity != entity || json.Unmarshal(row.Notes, &notes) != nil {
		return recon.Report{}, ErrInvalid
	}
	r.ID = id
	for _, n := range notes {
		if n.FindingID < 1 || n.FindingID > int64(len(r.Findings)) || n.Expected != r.Findings[n.FindingID-1].Version {
			return recon.Report{}, ErrInvalid
		}
		f := &r.Findings[n.FindingID-1]
		f.Notes = append(f.Notes, n)
		f.Version++
	}
	return r, nil
}
