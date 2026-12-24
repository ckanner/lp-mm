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
	raw := []byte(`{"Origin":"kraken","Bids":[{"Price":"99.9","Quantity":"2"}],"Asks":[{"Price":"100.1","Quantity":"1"}]}`)
	for i, s := range tx.steps {
		if s.name == "WriteEntries" {
			tx.steps[i].id = 6
		}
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
	return HedgeRequest{Intent: hedge.Intent{Key: riskKey, Trigger: "trade-10"}, Risk: riskInput(t), PricedUntil: sampleTime.Add(time.Second),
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
	// The clock of the database decides, after every lock has been waited for.
	expired := r
	expired.PricedUntil = sampleTime
	mockHedge(t, hedgePrepare[:slices.Index(hedgePrepare, "HedgeClock")+1]...).verify(t, risk.ErrUnpriced, func(f *Facts) error { _, err := f.ReserveHedge(t.Context(), expired); return err })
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

func TestConfirmStockPair(t *testing.T) {
	ctx := t.Context()
	at := sampleTime.UnixMicro()
	until := at + 60000000
	first := Stock{Entity: "issuer", Venue: "alpha", Account: "demo", LedgerKey: "inventory", Asset: "BTC", Available: decimalValue(t, "2"), Observed: sampleTime, Expires: sampleTime.Add(time.Minute)}
	second := first
	second.Asset, second.Available = "USDT", decimalValue(t, "200000")
	pair := [2]Stock{first, second}
	for _, change := range []func(*Stock){
		func(x *Stock) { x.Entity = "other" }, func(x *Stock) { x.Venue = "other" },
		func(x *Stock) { x.Account = "other" }, func(x *Stock) { x.LedgerKey = "other" },
		func(x *Stock) { x.Asset = first.Asset }, func(x *Stock) { x.Asset = "" }, func(x *Stock) { x.Observed = x.Observed.Add(time.Microsecond) },
		func(x *Stock) { x.Expires = x.Expires.Add(time.Microsecond) },
	} {
		bad := pair
		change(&bad[1])
		if ok, err := New(mockHedge(t)).ConfirmStockPair(ctx, bad, 1); ok || !errors.Is(err, ErrInvalid) {
			t.Fatal("mixed stock input")
		}
	}
	run := func(expected int64, rows [][]any, queryErr, commitErr error, want bool, wantErr error) {
		t.Helper()
		tx := mockHedge(t, "ReadStockPair")
		tx.rows = rows
		tx.steps[0].err, tx.commitErr = queryErr, commitErr
		got, err := New(tx).ConfirmStockPair(ctx, pair, expected)
		if got != want || !errors.Is(err, wantErr) || len(tx.steps) != 0 {
			t.Fatal("stock decision", got, err)
		}
	}
	rows := func() [][]any {
		return [][]any{
			{"issuer", "alpha", "demo", "inventory", "BTC", int64(2), "2", at, until, at, false},
			{"issuer", "alpha", "demo", "inventory", "USDT", int64(2), "200000", at, until, at, false},
		}
	}
	run(1, rows(), nil, nil, true, nil)
	run(1, rows(), io.EOF, nil, false, io.EOF)
	run(1, rows(), nil, io.ErrUnexpectedEOF, false, ErrCommitUnknown)
	run(0, nil, nil, nil, false, nil)
	run(1, nil, nil, nil, false, ErrConflict)
	run(1, rows()[:1], nil, nil, false, ErrConflict)
	run(1, append(rows(), rows()[0]), nil, nil, false, ErrConflict)
	for _, i := range []int{0, 1} {
		for col, value := range []any{"other", "other", "other", "other", "ETH", int64(3), "1", at + 1, until + 1, at + 1, true} {
			bad := rows()
			bad[i][col] = value
			run(1, bad, nil, nil, false, ErrConflict)
		}
	}
	for col, value := range map[int]any{5: int64(3), 7: at - 1, 8: until + 1} {
		bad := rows()
		bad[0][col], bad[1][col] = value, value
		if col == 7 {
			bad[0][9], bad[1][9] = value, value
		}
		run(1, bad, nil, nil, false, ErrConflict)
	}
	// Uncommitted: a legitimate debit can have reduced one old amount
	// without advancing either observation version.
	old := rows()
	for _, r := range old {
		r[5], r[7], r[8], r[9] = int64(1), at-100, until-100, at-100
	}
	old[1][6], old[1][9] = "180000", at-1
	run(1, old, nil, nil, false, nil)
	run(3, old, nil, nil, false, ErrConflict)
	old[1][9] = at
	run(1, old, nil, nil, false, ErrConflict)
}
