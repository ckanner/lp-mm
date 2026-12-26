package postgres

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/legs"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

type riskTx struct {
	*fakeTx
	position []any
	rows     [][]any
}
type riskRows struct {
	pgx.Rows
	data [][]any
}

func (*riskRows) Close()       {}
func (*riskRows) Err() error   { return nil }
func (r *riskRows) Next() bool { return len(r.data) > 0 }
func (r *riskRows) Scan(dst ...any) error {
	row := typedRow{r.data[0]}
	r.data = r.data[1:]
	return row.Scan(dst...)
}
func (tx *riskTx) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	_, err := tx.fakeTx.BeginTx(ctx, opts)
	return tx, err
}
func (tx *riskTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	s := tx.take(sql, args)
	if s.err == nil && (s.name == "LockRiskPosition" || s.name == "LockDecisionPosition") {
		return typedRow{tx.position}
	}
	return s
}
func (tx *riskTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	return &riskRows{data: tx.rows}, tx.take(sql, args).err
}

var riskKey = risk.Key{Entity: "desk", Instrument: "BTC/USDT"}
var sampleTime = time.Unix(1234, 0).UTC()

func mockRisk(t *testing.T, names ...string) *riskTx {
	t.Helper()
	tx := &riskTx{fakeTx: &fakeTx{t: t}, position: []any{int64(0), "0", "0", "0", "0", []byte("[]"), false, int64(0), int64(0), int64(0), false, ""}}
	for _, name := range names {
		tx.steps = append(tx.steps, step{name, 17, nil})
	}
	return tx
}
func (tx *riskTx) seed(t *testing.T) {
	lots := []risk.Lot{{EventID: 4, Quantity: decimalValue(t, "1"), OpenedAt: sampleTime, DueAt: sampleTime.Add(time.Second)}}
	tx.position = []any{int64(1), "1", "100", "100", "0", saveLots(lots), false, int64(4), sampleTime.UnixMicro(), int64(1), false, ""}
}
func (tx *riskTx) failed(step int, err error) {
	tx.steps[step].err = err
	tx.steps = tx.steps[:step+1]
}
func (tx *riskTx) check(t *testing.T, want error, apply func(*Facts) error) {
	t.Helper()
	err := New(tx).WithinFacts(t.Context(), apply)
	if !errors.Is(err, want) || len(tx.steps) != 0 || (tx.commit == 1) != (want == nil) {
		t.Fatal(err, want, tx.steps, tx.commit)
	}
}

const (
	riskEnsure = "EnsureRiskBook"
	riskLock   = "LockRiskBook"
)

var positionRead = []string{riskLock, "LockRiskPosition"}

func TestStoredLotQuantities(t *testing.T) {
	lots := []storedLot{{1, 100, 102, "0.1"}, {2, 103, 200, "0.1"}, {3, 109, 110, "0.2"}, {4, 110, 110, "0.2"}}
	row := db.LockRiskPositionRow{Net: "-0.6", Average: "100", OpenCost: "60", Revision: 4, Realized: "0", Lots: asJSON(lots)}
	p, err := loadPosition(riskKey, row)
	if err != nil || !bytes.Equal(saveLots(p.Lots), row.Lots) {
		t.Fatal("stored lot sequence changed", err)
	}
	lots[2].Quantity = "0.2000000000000000000"
	row.Lots = asJSON(lots)
	if _, err = loadPosition(riskKey, row); !errors.Is(err, ErrInvalid) {
		t.Fatal("accepted excess scale after equal quantities")
	}
}

func BenchmarkLoadLots(b *testing.B) {
	for _, count := range []int{90, 1000} {
		lots := make([]storedLot, count)
		for i := range lots {
			lots[i] = storedLot{ID: int64(i + 1), Opened: 2000, Due: 3000, Quantity: "0.01"}
		}
		row := db.LockRiskPositionRow{Net: map[int]string{90: "0.9", 1000: "10"}[count], Average: "100", OpenCost: strconv.Itoa(count), Revision: int64(count), Realized: "0", Lots: asJSON(lots)}
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			for b.Loop() {
				p, err := loadPosition(riskKey, row)
				if err != nil {
					b.Fatal(err)
				}
				_ = saveLots(p.Lots)
			}
		})
	}
}

func TestPositionFirstUse(t *testing.T) {
	read := func(f *Facts) error { _, err := f.LockPosition(t.Context(), riskKey); return err }
	// An insert may have lost ON CONFLICT to another transaction. Only
	// the subsequent locking read supplies a usable snapshot.
	create := func() *riskTx {
		tx := mockRisk(t, riskLock, riskEnsure, riskLock, "LockRiskPosition", "EnsurePosition", "LockRiskPosition")
		tx.steps[0].err, tx.steps[3].err = pgx.ErrNoRows, pgx.ErrNoRows
		tx.steps[1].id, tx.steps[4].id = 0, 0
		return tx
	}
	create().check(t, nil, read)
	for _, i := range []int{1, 2, 4, 5} {
		tx := create()
		tx.failed(i, io.EOF)
		tx.check(t, io.EOF, read)
	}
	for _, i := range []int{2, 5} {
		tx := create()
		tx.failed(i, pgx.ErrNoRows)
		tx.check(t, pgx.ErrNoRows, read)
	}
}

func TestPositionReader(t *testing.T) {
	for _, tc := range []struct {
		index int
		bad   any
	}{
		{1, "NaN"}, {5, []byte("null")}, {5, []byte(`[{"Quantity":"-1"}]`)}, {2, "2"},
	} {
		tx := mockRisk(t, positionRead...)
		tx.position[tc.index] = tc.bad
		tx.check(t, ErrInvalid, func(f *Facts) error { _, _ = f.LockPosition(t.Context(), riskKey); return nil })
	}
	for i := range positionRead {
		tx := mockRisk(t, positionRead...)
		tx.failed(i, io.EOF)
		tx.check(t, io.EOF, func(f *Facts) error { _, err := f.LockPosition(t.Context(), riskKey); return err })
	}
	mockRisk(t).check(t, ErrInvalid, func(f *Facts) error { _, e := f.LockPosition(t.Context(), risk.Key{}); return e })
}
func TestExecutionRiskWrites(t *testing.T) {
	ctx := t.Context()
	x := risk.Fill{Key: riskKey, ID: 2, Quantity: decimalValue(t, "1"), Price: decimalValue(t, "99"), At: sampleTime}
	write := func(f *Facts) error { _, e := f.ApplyExecution(ctx, x); return e }
	names := []string{riskLock, "AddRiskEvent", "LockRiskPosition", "SaveRiskLeg"}
	for i := range names {
		tx := mockRisk(t, names...)
		tx.failed(i, io.EOF)
		tx.check(t, io.EOF, write)
	}
	mockRisk(t, names...).check(t, nil, write)
	tx := mockRisk(t, riskLock, "AddRiskEvent", "ReplayRiskEvent")
	tx.steps[1].err = pgx.ErrNoRows
	tx.check(t, nil, func(f *Facts) error {
		r, e := f.ApplyExecution(ctx, x)
		if !r.Replay || r.ID != 17 {
			t.Fatal(r)
		}
		return e
	})
	x.Quantity, x.Price = decimalValue(t, "0.000000000000000001"), decimalValue(t, "0.01")
	mockRisk(t, names[:len(names)-1]...).check(t, risk.ErrInvalid, write)
	x.Price = amount.Decimal{}
	mockRisk(t).check(t, ErrInvalid, write)
}
func TestConversionRiskWrites(t *testing.T) {
	x := risk.Conversion{Key: riskKey, Order: "o1", Quantity: decimalValue(t, "1"), Value: decimalValue(t, "99").Neg(), Price: decimalValue(t, "99"), At: sampleTime}
	write := func(f *Facts) error { _, e := f.ApplyConversion(t.Context(), x); return e }
	mockRisk(t, riskLock, "AddRiskEvent", "LockRiskPosition", "SaveRiskLeg").check(t, nil, write)
	x.Value = x.Value.Neg()
	mockRisk(t).check(t, ErrInvalid, write)
}
func TestClientRiskWrites(t *testing.T) {
	at := sampleTime
	p := catalog.Plan{Key: catalog.Key{Entity: "desk", Institution: "a", Pair: "BTC/EUR"}, Spot: riskKey.Instrument, FX: "EUR/USD", FXOp: catalog.Divide, Revision: 1, FiatRevision: 2,
		AnchorAsset: "USDT", AnchorRate: decimalValue(t, "1"), QuantityScale: 2, PriceScale: 2, AmountScale: 2}
	ref := func(pair, rate string) pricing.Reference {
		return pricing.Reference{Source: market.Source{Pair: pair, Venue: "demo"}, Session: 1, Version: 4, PolicyRevision: 2, Rate: pricing.Ratio(rate)}
	}
	level := pricing.Level{Quantity: decimalValue(t, "1"), Price: decimalValue(t, "10"), Amount: decimalValue(t, "10"), Spot: ref(p.Spot, "10"), FX: ref(p.FX, "1")}
	a, err := legs.Split(p, pricing.Buy, level, level.Quantity)
	if err != nil {
		t.Fatal(err)
	}
	window := risk.Window{Key: riskKey, Revision: 2, LongWait: 5 * time.Second}
	write := func(f *Facts) error { _, err := f.ApplyRisk(t.Context(), "ref", a, at, window); return err }
	mockRisk(t, riskLock, "AddRiskEvent", "LockRiskPosition", "SaveRiskLeg", "LockRiskPosition", "SaveRiskLeg").check(t, nil, write)
	if _, err = customerBooking(a, []risk.Window{window, window}); !errors.Is(err, ErrInvalid) {
		t.Fatal("duplicate policy", err)
	}
	window.Instrument = "ADA/USDT"
	mockRisk(t).check(t, ErrInvalid, write)
	window.Key = riskKey
	at = at.Add(time.Nanosecond)
	mockRisk(t).check(t, ErrInvalid, write)
	at = sampleTime
	a.Legs[0].Value = decimalValue(t, "123")
	mockRisk(t).check(t, ErrInvalid, write)
}

// flat is a market without a spread.
func flat(t *testing.T, v string) risk.Mark {
	return risk.Mark{Long: decimalValue(t, v), Short: decimalValue(t, v), Source: "kraken", Version: 1, At: sampleTime}
}
func riskInput(t *testing.T) risk.Input {
	x := func(s string) amount.Decimal { return decimalValue(t, s) }
	l := risk.Limit{Band: x("0.1"), MaxQuantity: x("3"), MaxUSD: x("500")}
	return risk.Input{Position: risk.Position{Key: riskKey, Revision: 1, ControlID: 4}, At: sampleTime, Bid: x("99"), Ask: x("101"),
		USDPerBase: flat(t, "100"), USDPerQuote: x("1"), VenueAvailable: true,
		Config: risk.Config{Revision: 3, BandsSet: true, Long: l, Short: l, Minimum: x("0.01"), MaxGrossUSD: x("120"), MaxLossUSD: x("10"),
			NormalTolerance: x("0.01"), ForcedTolerance: x("0.03"), MaxExcess: 10 * time.Second}}
}
func TestEvaluateTransaction(t *testing.T) {
	in := riskInput(t)
	ctx := t.Context()
	marks := map[string]risk.Mark{"ETH/USDT": flat(t, "20")}
	var d risk.Decision
	eval := func(f *Facts) error { var e error; d, e = f.EvaluateRisk(ctx, in, marks); return e }
	preview := slices.Concat(positionRead, []string{"OtherRiskPositions", "RecordRiskAction"})
	runner := func() *riskTx {
		tx := mockRisk(t, preview...)
		tx.seed(t)
		tx.rows = [][]any{{"ETH/USDT", "-1"}}
		return tx
	}
	runner().check(t, nil, eval)
	if d.ControlID != 17 || !d.BlockBuy || d.BlockSell || d.Sendable.String() != "-0.9" || d.DueAt != sampleTime.Add(time.Second) {
		t.Fatal(d)
	}
	for _, i := range []int{1, len(positionRead), len(positionRead) + 1} {
		tx := runner()
		tx.failed(i, io.EOF)
		tx.check(t, io.EOF, eval)
		if d != (risk.Decision{}) {
			t.Fatal("leaked decision", d)
		}
	}
	mockRisk(t, positionRead...).check(t, ErrConflict, eval)
	wide := map[string]risk.Mark{"ETH/USDT": {Long: decimalValue(t, "10"), Short: decimalValue(t, "20"), Source: "kraken", Version: 1, At: sampleTime}}
	for quantity, want := range map[string]string{"-2": "40", "2": "20"} {
		tx := mockRisk(t, "OtherRiskPositions")
		tx.rows = [][]any{{"ETH/USDT", quantity}}
		tx.check(t, nil, func(f *Facts) error {
			gross, _, err := f.portfolio(ctx, in.Position.Key, wide)
			if gross.String() != want {
				t.Fatal("wrong side of the market", quantity, gross)
			}
			return err
		})
	}
	// Each desk counts its own positions. The other one is noted, with its price
	// or without, and never stops the decision.
	eth, coin := wide["ETH/USDT"], risk.Mark{Long: decimalValue(t, "0.99"), Short: decimalValue(t, "1.01"), Source: "pair", Version: 1, At: sampleTime}
	conversion := risk.Key{Entity: riskKey.Entity, Instrument: "USDT/USD"}
	for _, tc := range []struct {
		k     risk.Key
		rows  [][]any
		marks map[string]risk.Mark
		gross string
		used  otherPositions
	}{
		{in.Position.Key, [][]any{{"ETH/USDT", "-2"}, {"USDT/USD", "-5"}}, map[string]risk.Mark{"ETH/USDT": eth, "USDT/USD": coin}, "40",
			otherPositions{map[string]portfolioMark{"ETH/USDT": {"-2", "20"}}, map[string]portfolioMark{"USDT/USD": {"-5", "1.01"}}}},
		{in.Position.Key, [][]any{{"USDT/USD", "5"}}, nil, "0", otherPositions{map[string]portfolioMark{}, map[string]portfolioMark{"USDT/USD": {"5", ""}}}},
		{conversion, [][]any{{"ETH/USDT", "2"}, {"DOGE/USDT", "3"}}, map[string]risk.Mark{"ETH/USDT": eth}, "0",
			otherPositions{map[string]portfolioMark{}, map[string]portfolioMark{"ETH/USDT": {"2", "10"}, "DOGE/USDT": {"3", ""}}}},
	} {
		tx := mockRisk(t, "OtherRiskPositions")
		tx.rows = tc.rows
		tx.check(t, nil, func(f *Facts) error {
			gross, used, err := f.portfolio(ctx, tc.k, tc.marks)
			if gross.String() != tc.gross || !reflect.DeepEqual(used, tc.used) {
				t.Fatal("wrong desk", tc.k, gross, used)
			}
			return err
		})
	}
	tx := mockRisk(t, "OtherRiskPositions")
	tx.rows = [][]any{{"USDT/USD", "one"}}
	tx.check(t, risk.ErrInvalid, func(f *Facts) error { _, _, err := f.portfolio(ctx, in.Position.Key, nil); return err })
	tx = runner()
	tx.rows = [][]any{{"DOGE/USDT", "0.1"}}
	tx.steps = tx.steps[:len(positionRead)+1]
	tx.check(t, risk.ErrUnpriced, eval)
	tx = runner()
	tx.rows = [][]any{{"ETH/USDT", "one"}}
	tx.steps = tx.steps[:len(positionRead)+1]
	tx.check(t, risk.ErrInvalid, eval)
	in.Config.Revision = 0
	tx = runner()
	tx.steps = tx.steps[:len(positionRead)+1]
	tx.check(t, risk.ErrPolicy, eval)
}
func TestRiskRestore(t *testing.T) {
	in := riskInput(t)
	authorized := true
	restore := func(f *Facts) error {
		_, err := f.RestoreRisk(t.Context(), in.Position, "lead", authorized, in.At)
		return err
	}
	tx := mockRisk(t, slices.Concat(positionRead, []string{"RecordRiskAction"})...)
	tx.seed(t)
	tx.position[6] = true
	tx.check(t, nil, restore)
	tx = mockRisk(t, positionRead...)
	tx.seed(t)
	tx.check(t, ErrConflict, restore)
	tx = mockRisk(t, positionRead...)
	tx.failed(len(positionRead)-1, io.EOF)
	tx.check(t, io.EOF, restore)
	authorized = false
	mockRisk(t).check(t, ErrInvalid, restore)
}
func TestRiskWakeAndReplay(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		desk       risk.Desk
		limit      int32
		fail, want error
	}{{risk.TradingDesk, 2, nil, nil}, {risk.ConversionDesk, 2, io.EOF, io.EOF}, {risk.TradingDesk, -1, nil, ErrInvalid}, {"", 2, nil, ErrInvalid}} {
		tx := mockRisk(t, "RiskDue")
		tx.rows = [][]any{{riskKey.Instrument, sampleTime.UnixMicro()}}
		tx.steps[0].err = tc.fail
		if errors.Is(tc.want, ErrInvalid) {
			tx.steps = nil
		}
		got, err := New(tx).DueRisk(ctx, riskKey.Entity, tc.desk, sampleTime, RiskWake{}, tc.limit)
		if !errors.Is(err, tc.want) || len(tx.steps) != 0 || err == nil && (len(got) != 1 || got[0].Key != riskKey || got[0].At != sampleTime) || err != nil && got != nil {
			t.Fatal(got, err)
		}
	}
	for _, tc := range []struct {
		index int
		qty   string
		want  error
	}{
		{-1, "1", nil}, {len(positionRead) - 1, "1", io.EOF}, {len(positionRead), "1", io.EOF}, {-1, "NaN", ErrInvalid}, {-1, "-1", risk.ErrInvalid},
	} {
		tx := mockRisk(t, slices.Concat(positionRead, []string{"RiskMovements"})...)
		tx.seed(t)
		tx.rows = [][]any{{int64(1), int64(4), tc.qty, "-100", int64(5), int64(1000000), int64(0), sampleTime.UnixMicro()}}
		if tc.index >= 0 {
			tx.failed(tc.index, io.EOF)
		}
		got, err := New(tx).RebuildRisk(ctx, riskKey)
		if !errors.Is(err, tc.want) || len(tx.steps) != 0 || got.Matches != (err == nil) {
			t.Fatal(got, err)
		}
	}
}
