package postgres

import (
	"encoding/json"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/legs"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/jackc/pgx/v5"
)

func reconTradeSample(t *testing.T) reconTrade {
	t.Helper()
	m := orderFixture(t)
	v := catalog.Version{Key: catalog.Key{Entity: m.scope.Entity, Institution: m.scope.Institution, Pair: m.req.Pair}, Product: m.product, Revision: 1}
	p, e := v.Resolve(sampleTime, m.scope.Observations["USDT"])
	if e != nil {
		t.Fatal(e)
	}
	a, e := legs.Split(p, "BUY", m.level, decimalValue(t, "0.5"))
	if e != nil {
		t.Fatal(e)
	}
	leg := m.scope.Controls[p.Pair].Window
	b, e := customerBooking(a, []risk.Window{leg})
	if e != nil {
		t.Fatal(e)
	}
	q := quoteEvidence{AnchorPrice: "1", AnchorHigh: "1", AnchorOrigin: "kraken", AnchorVersion: 1, AnchorLower: "0.995", AnchorUpper: "1.005", AnchorQuantity: "200000", AnchorRate: "0", AnchorAsset: "USDT", AnchorSource: "observed", AnchorAt: orderUS, AnchorUntil: nextHour}
	for _, qty := range []string{"0.3", "1"} {
		q.Levels = append(q.Levels, quoteLevel{Quantity: qty, Price: "100.1", Amount: "100.1", ExtraBPS: "0", BaseBPS: "10", Spot: m.level.Spot, UnitCost: pricing.Ratio("100")})
	}
	r := orders.Receipt{OrderID: "O1", QuoteID: "Q1", Side: "BUY", Pair: p.Pair, Price: "100.1", Quantity: "0.5", Amount: "50.05", UsedQuantity: "0.5"}
	charge := reconCharge{Notional: "50.11", Held: "50.11", Currency: "USD", AtUS: orderUS, FX: capacity.Valuation{From: "USDT", Into: "USD", Rate: "1.001", Source: "kraken", Revision: 4, FromUS: 1, UntilUS: orderUS + 1}}
	return reconTrade{ID: 1, Charge: charge, ProductRev: 1, Created: orderUS, Entity: p.Entity, Institution: p.Institution, Pair: p.Pair, Side: "BUY", Price: r.Price, Quantity: r.Quantity, Quote: r.QuoteID,
		Product: m.product, Snapshot: q, Booking: b, Receipt: r}
}
func TestReconciliationRebuild(t *testing.T) {
	if !reconTradeSample(t).exact() {
		t.Fatal("failed cash reconstruction")
	}
	observed := reconTradeSample(t)
	observed.Snapshot.AnchorPrice, observed.Snapshot.AnchorHigh = "0.996", "1.004"
	if !observed.exact() {
		t.Fatal("refused a trade within the band")
	}
	// The band in force today refuses 0.992 and 1.008. The quote was made under a
	// wider one and says so, and its order must still reconcile.
	for _, band := range [][4]string{{"0.99", "1.01", "0.992", "1.008"}, {"0.999", "1.001", "0.999", "1.001"}} {
		x := reconTradeSample(t)
		x.Snapshot.AnchorLower, x.Snapshot.AnchorUpper, x.Snapshot.AnchorPrice, x.Snapshot.AnchorHigh = band[0], band[1], band[2], band[3]
		if !x.exact() {
			t.Fatal("judged an old order by a later band", band)
		}
		if x.Snapshot.AnchorPrice = "0.98"; x.exact() {
			t.Fatal("ignored the recorded band", band)
		}
	}
	// The band includes its ends. A product with its own band is held to it: the
	// quote has to name the same one, with or without prices outside of it.
	for _, tc := range []struct {
		lower, upper, saw, seen, low, high string
		want                               bool
	}{{"", "", "0.995", "1.005", "0.995", "1.005", true}, {"", "", "0.995", "1.005", "0.9949", "1", false}, {"", "", "0.995", "1.005", "1", "1.0051", false},
		{"0.99", "1.01", "0.99", "1.01", "0.99", "1.01", true}, {"0.995", "1.005", "0.99", "1.005", "0.992", "1", false}, {"0.995", "1.005", "0.995", "1.01", "1", "1.008", false},
		{"0.995", "1.005", "0.99", "1.005", "1", "1", false}, {"0.995", "1.005", "0.995", "1.01", "1", "1", false},
		{"0.995", "1.005", "", "1.005", "1", "1", false}, {"0.995", "1.005", "0.995", "", "1", "1", false}} {
		x := reconTradeSample(t)
		x.Product.Settlement.Lower, x.Product.Settlement.Upper = tc.lower, tc.upper
		x.Snapshot.AnchorLower, x.Snapshot.AnchorUpper, x.Snapshot.AnchorPrice, x.Snapshot.AnchorHigh = tc.saw, tc.seen, tc.low, tc.high
		if x.exact() != tc.want {
			t.Fatal("wrong band", tc)
		}
	}
	// What the quote stores about the range is what the rebuild reads back.
	m := orderFixture(t)
	g := orderGate{stable: m.scope.Observations["USDT"]}
	g.Plan.PegLower, g.Plan.PegUpper = decimalValue(t, "0.997"), decimalValue(t, "1.002")
	g.stable.Price, g.stable.High, g.stable.Origin, g.stable.Version = decimalValue(t, "0.998"), decimalValue(t, "1.004"), "bitstamp,kraken", 9
	var saved quoteEvidence
	if json.Unmarshal(g.evidence([]pricing.Level{m.level}, ""), &saved) != nil || saved.AnchorPrice != "0.998" || saved.AnchorHigh != "1.004" || saved.AnchorOrigin != "bitstamp,kraken" || saved.AnchorVersion != 9 ||
		saved.AnchorLower != "0.997" || saved.AnchorUpper != "1.002" {
		t.Fatal("lost the observed range", saved)
	}
	for _, edit := range []func(*reconTrade){
		func(x *reconTrade) { x.Receipt.OrderID = "O2" },
		func(x *reconTrade) { x.Snapshot.AnchorPrice = "0.994" },
		func(x *reconTrade) { x.Snapshot.AnchorHigh = "1.006" },
		func(x *reconTrade) { x.Snapshot.AnchorPrice, x.Snapshot.AnchorLower = "0.996", "0.997" },
		func(x *reconTrade) { x.Snapshot.AnchorUpper = "unknown" },
		func(x *reconTrade) { x.Snapshot.AnchorHigh = "" },
		func(x *reconTrade) { x.Snapshot.AnchorOrigin = "" },
		func(x *reconTrade) { x.Snapshot.AnchorVersion = 0 },
		func(x *reconTrade) { x.Snapshot.AnchorLower = "" },
		func(x *reconTrade) { x.Snapshot.AnchorUpper = "" },
		// 50.05 at the stored 1.001 is 50.10005. The cent is rounded up.
		func(x *reconTrade) { x.Charge.FX.Rate = "1.02" },
		func(x *reconTrade) { x.Charge.FX.Rate = "" },
		func(x *reconTrade) { x.Charge.FX.Source = "" },
		func(x *reconTrade) { x.Charge.FX.UntilUS = orderUS },
		func(x *reconTrade) { x.Charge.FX.From = "USDC" },
		func(x *reconTrade) { x.Charge.Currency = "HKD" },
		func(x *reconTrade) { x.Charge.Notional, x.Charge.Held = "50.1", "50.1" },
		func(x *reconTrade) { x.Charge.Held = "50.1" },
		func(x *reconTrade) { x.Charge = reconCharge{} },
		func(x *reconTrade) { x.Receipt.UsedQuantity = "0.2" },
		func(x *reconTrade) { x.Receipt.UsedQuantity = "2" },
		func(x *reconTrade) { x.Receipt.Amount = "51" },
		func(x *reconTrade) { x.Snapshot.Levels[1].BaseBPS = "0" },
		func(x *reconTrade) { x.Booking.Legs[0].Residual = "0.000001" },
	} {
		x := reconTradeSample(t)
		edit(&x)
		if x.exact() {
			t.Fatal("accepted untraceable trade", x)
		}
	}
}
func TestReconWriting(t *testing.T) {
	ctx := t.Context()
	data := reconMaterial{Metrics: []recon.Metric{}, Trades: []reconTrade{reconTradeSample(t)}}
	read := func(v []byte) sqlStep { return rowOf("ReadReconCut", "desk", int64(1), "UTC", orderUS, "1:5", v) }
	okRead := read(asJSON(data))
	c := recon.Capture{Entity: "desk", Reference: "day", Actor: "operator", Owner: "finance", Zone: "UTC"}
	save := func(f *Facts) error { _, e := f.CaptureRecon(ctx, c); return e }
	steps := []sqlStep{rowOf("CaptureRecon", int64(1)), okRead}
	runSQL(t, steps, save, nil)
	interruptSQL(t, steps, save)
	runSQL(t, []sqlStep{sqlError("CaptureRecon", pgx.ErrNoRows), rowOf("MatchReconCut", int64(1)), okRead}, save, nil)
	runSQL(t, []sqlStep{steps[0], read([]byte("{}"))}, save, ErrInvalid)
	c.Actor = ""
	runSQL(t, nil, save, recon.ErrInvalid)
	x := recon.Request{Entity: "desk", Actor: "operator", Owner: "finance", Reference: "cmp", CutID: 1}
	run := func(f *Facts) error { _, e := f.RunRecon(ctx, x); return e }
	steps = []sqlStep{okRead, rowOf("SaveReconRun", int64(2))}
	runSQL(t, steps, run, nil)
	interruptSQL(t, steps, run)
	runSQL(t, []sqlStep{okRead, sqlError("SaveReconRun", pgx.ErrNoRows), rowOf("MatchReconRun", int64(1))}, run, nil)
	runSQL(t, []sqlStep{okRead, sqlError("SaveReconRun", pgx.ErrNoRows), sqlError("MatchReconRun", pgx.ErrNoRows)}, run, ErrConflict)
	x.Entity = "other"
	runSQL(t, []sqlStep{okRead}, run, recon.ErrCut)
	x.Entity = ""
	runSQL(t, nil, run, recon.ErrInvalid)
}
func TestReconNoteChain(t *testing.T) {
	ctx := t.Context()
	n := recon.Note{Entity: "desk", Actor: "finance", OperationID: "n", ReportID: 1, FindingID: 1, Expected: 1, Proof: "proof1", Reason: "pending"}
	appendNote := func(f *Facts) error { _, e := f.NoteRecon(ctx, n); return e }
	runSQL(t, []sqlStep{rowOf("AddReconNote", int64(2))}, appendNote, nil)
	runSQL(t, []sqlStep{sqlError("AddReconNote", pgx.ErrNoRows), rowOf("MatchReconNote", int64(2))}, appendNote, nil)
	runSQL(t, []sqlStep{sqlError("AddReconNote", pgx.ErrNoRows), sqlError("MatchReconNote", pgx.ErrNoRows)}, appendNote, ErrConflict)
	var r recon.Report
	get := func(f *Facts) error { var e error; r, e = f.ReadRecon(ctx, "desk", 1); return e }
	d := recon.Report{Cut: recon.Cut{Entity: "desk"}, Findings: []recon.Finding{{ID: 1, Version: 1}}}
	ok := []sqlStep{rowOf("ReadReconRun", asJSON(d), asJSON([]recon.Note{n}))}
	runSQL(t, ok, get, nil)
	if r.Findings[0].Version != 2 || r.Findings[0].Notes[0].Proof != "proof1" {
		t.Fatal(r)
	}
	interruptSQL(t, ok, get)
	n.Expected = 0
	runSQL(t, nil, appendNote, recon.ErrInvalid)
	runSQL(t, []sqlStep{rowOf("ReadReconRun", asJSON(d), asJSON([]recon.Note{n}))}, get, ErrInvalid)
	d.Cut.Entity = "other"
	runSQL(t, []sqlStep{rowOf("ReadReconRun", asJSON(d), asJSON([]recon.Note{}))}, get, ErrInvalid)
}
