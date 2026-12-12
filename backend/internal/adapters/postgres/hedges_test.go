package postgres

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

type hedgeTx struct {
	*riskTx
	values map[string][]any
}

func (tx *hedgeTx) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	_, e := tx.fakeTx.BeginTx(ctx, opts)
	return tx, e
}
func (tx *hedgeTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	s := tx.take(sql, args)
	if s.err == nil {
		if s.name == "LockRiskPosition" {
			return typedRow{tx.position}
		}
		if value, ok := tx.values[s.name]; ok {
			return typedRow{value}
		}
	}
	return s
}
func (tx *hedgeTx) verify(t *testing.T, want error, apply func(*Facts) error) {
	t.Helper()
	err := New(tx).WithinFacts(t.Context(), apply)
	if !errors.Is(err, want) || len(tx.steps) != 0 || (tx.commit == 1) != (want == nil) {
		t.Fatal(err, want, tx.steps, tx.commit)
	}
}
func mockHedge(t *testing.T, names ...string) *hedgeTx {
	tx := mockRisk(t, names...)
	tx.seed(t)
	_, _, cfg := marketExample()
	us := sampleTime.UnixMicro()
	raw := []byte(`{"Bids":[{"Price":"99.9","Quantity":"2"}],"Asks":[{"Price":"100.1","Quantity":"1"}]}`)
	for i, s := range tx.steps {
		if s.name == "ExistingHedge" {
			tx.steps[i].err = pgx.ErrNoRows
		}
	}
	return &hedgeTx{riskTx: tx, values: map[string][]any{
		"PendingHedges": {"0", "0"}, "HedgeClock": {us}, "HedgeFreeStock": {"200", us + 1000000},
		"ReadMarketBook": {int64(10), int64(1), int64(5), us, us, cfg, raw, us},
	}}
}

func requestFixture(t *testing.T) HedgeRequest {
	x := func(s string) amount.Decimal { return decimalValue(t, s) }
	rules := spot.Rules{Pair: riskKey.Instrument, Price: spot.Grid{Min: x("0.01"), Max: x("200"), Step: x("0.01")}, Quantity: spot.Grid{Min: x("0.01"), Max: x("1"), Step: x("0.01")}, MinNotional: x("0.1")}
	route := spot.Route{Venue: "alpha", Account: "demo", Rules: rules, Enabled: true, AuthoritativeHistory: true, Starts: sampleTime.Add(-time.Hour), Ends: sampleTime.Add(time.Hour), MaxAge: time.Second}
	return HedgeRequest{Intent: hedge.Intent{Key: riskKey, Trigger: "trade-10"}, Risk: riskInput(t),
		Routes: []hedge.Route{{Route: route, Revision: 8, Session: 1, Trading: "desk", Inventory: "inventory", Expense: "fee", FeeBasis: hedge.QuoteFee, FeeRate: x("0.001"), SendInterval: time.Second}}}
}

func TestHedgeAuthority(t *testing.T) {
	ctx := t.Context()
	stock := Stock{Entity: "desk", Venue: "alpha", Account: "demo", LedgerKey: "inventory", Asset: "BTC", Available: decimalValue(t, "1"), Observed: sampleTime, Expires: sampleTime.Add(time.Second)}
	for _, s := range []step{{"StockObservation", 1, nil}, {"StockObservation", 0, io.EOF}} {
		tx := mockHedge(t, s.name)
		tx.steps[0] = s
		tx.verify(t, s.err, func(f *Facts) error { _, e := f.ObserveStock(ctx, stock, 0); return e })
	}
	stock.Available = stock.Available.Neg()
	mockHedge(t).verify(t, ErrInvalid, func(f *Facts) error { _, e := f.ObserveStock(ctx, stock, 0); return e })
	mockHedge(t).verify(t, ErrInvalid, func(f *Facts) error { _, e := f.PendingHedges(ctx, risk.Key{}); return e })
	tx := mockHedge(t, "PendingHedges")
	tx.values["PendingHedges"] = []any{"-1", "0"}
	tx.verify(t, ErrInvalid, func(f *Facts) error { _, _ = f.PendingHedges(ctx, riskKey); return nil })
	tx = mockHedge(t, "PendingHedges")
	tx.values["PendingHedges"] = []any{"2", "0.2"}
	tx.verify(t, nil, func(f *Facts) error {
		p, e := f.PendingHedges(ctx, riskKey)
		if p.Buy.String() != "2" || p.Sell.String() != "0.2" {
			t.Fatal(p)
		}
		return e
	})
}

var hedgeLocks = []string{"LockHedgeSource", "LockHedgeStock", "LockHedgeStock"}
var hedgeReads = []string{"ReadMarketBook", "HedgeFreeStock", "HedgeFreeStock"}
var hedgeEvaluation = slices.Concat(positionRead, []string{"OtherRiskPositions", "RecordRiskAction"})
var hedgeLookups = slices.Concat([]string{"PendingHedges"}, hedgeLocks, []string{"HedgeClock"}, hedgeReads, hedgeEvaluation)
var hedgePrepare = slices.Concat(positionRead, []string{"ExistingHedge"}, hedgeLookups)
var hedgeReserve = slices.Concat(hedgePrepare, []string{"SaveHedgePlan", "ReserveHedgeStock", "ReserveHedgeStock"})

func TestHedgeReservationFailures(t *testing.T) {
	r := requestFixture(t)
	var out HedgeResult
	run := func(f *Facts) error { var err error; out, err = f.ReserveHedge(t.Context(), r); return err }
	mockHedge(t, hedgeReserve...).verify(t, nil, run)
	if out.ID != 17 || out.Decision.Sendable.String() != "-0.9" || out.Reason != "ELIGIBLE" {
		t.Fatal(out)
	}
	for i := range hedgeReserve {
		tx := mockHedge(t, hedgeReserve...)
		tx.failed(i, io.EOF)
		tx.verify(t, io.EOF, run)
		if out != (HedgeResult{}) {
			t.Fatal("provisional plan leaked")
		}
	}
	tx := mockHedge(t, slices.Concat(positionRead, []string{"ExistingHedge"})...)
	tx.steps[len(positionRead)].err = nil
	tx.verify(t, nil, run)
	if !out.Replay || out.ID != 17 {
		t.Fatal(out)
	}
	r.Routes[0].Enabled = false
	mockHedge(t, slices.Concat(hedgePrepare, []string{"SaveHedgeBlock"})...).verify(t, nil, run)
	if out.ID != 0 || out.Reason != "NO_EXECUTABLE_ROUTE" {
		t.Fatal(out)
	}
	r.Risk.Halted = true
	mockHedge(t, hedgePrepare...).verify(t, nil, run)
	if out.ID != 0 || out.Reason != "HALTED" {
		t.Fatal(out)
	}
	r.Intent.Trigger = ""
	mockHedge(t).verify(t, ErrInvalid, run)
}

func TestHedgeCandidateLocks(t *testing.T) {
	r := requestFixture(t)
	ctx := t.Context()
	for _, part := range []int{1, 2} {
		tx := mockHedge(t, hedgeLocks[:part]...)
		tx.failed(part-1, pgx.ErrNoRows)
		tx.verify(t, nil, func(f *Facts) error {
			rows, err := f.lockHedgeRoutes(ctx, riskKey, r.Routes)
			if len(rows) != 0 {
				t.Fatal(rows)
			}
			return err
		})
		tx = mockHedge(t, hedgeReads[:part]...)
		tx.failed(part-1, pgx.ErrNoRows)
		tx.verify(t, nil, func(f *Facts) error {
			rows, err := f.offers(ctx, riskKey, r.Routes, sampleTime.UnixMicro(), 0)
			if len(rows) != 0 {
				t.Fatal(rows)
			}
			return err
		})
	}
	tx := mockHedge(t, hedgeReads[:2]...)
	tx.values["HedgeFreeStock"] = []any{"-1", sampleTime.UnixMicro() + 1000000}
	tx.verify(t, nil, func(f *Facts) error {
		rows, err := f.offers(ctx, riskKey, r.Routes, sampleTime.UnixMicro(), 0)
		if len(rows) != 0 {
			t.Fatal(rows)
		}
		return err
	})
	tx = mockHedge(t, hedgeLocks...)
	routes := []hedge.Route{r.Routes[0], r.Routes[0]}
	tx.verify(t, ErrInvalid, func(f *Facts) error { _, e := f.lockHedgeRoutes(ctx, riskKey, routes); return e })
	routes[0].Venue = "z"
	tx = mockHedge(t, slices.Concat(hedgeLocks, hedgeLocks)...)
	tx.verify(t, nil, func(f *Facts) error {
		rows, err := f.lockHedgeRoutes(ctx, riskKey, routes)
		if len(rows) != 2 || rows[0].Venue != "alpha" || routes[0].Venue != "z" {
			t.Fatal(rows)
		}
		return err
	})
}
