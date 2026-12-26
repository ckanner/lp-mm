package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/jackc/pgx/v5"
)

// scanTx checks query order as well as all sqlc destination types. No real
// connection or generated DAO implementation is replaced in unit tests.
type scanTx struct {
	*fakeTx
	values []any
	rows   map[string][]any // What one named statement answers instead.
}
type typedRow struct{ values []any }

func (r typedRow) Scan(dst ...any) error {
	if len(dst) != len(r.values) {
		return io.ErrUnexpectedEOF
	}
	for i, x := range dst {
		reflect.ValueOf(x).Elem().Set(reflect.ValueOf(r.values[i]))
	}
	return nil
}
func (tx *scanTx) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	_, err := tx.fakeTx.BeginTx(ctx, opts)
	return tx, err
}
func (tx *scanTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	step := tx.take(sql, args)
	tx.lastWrite = args
	if step.err != nil {
		return step
	}
	if row, own := tx.rows[step.name]; own {
		return typedRow{row}
	}
	return typedRow{tx.values}
}

func TestCatalogChanges(t *testing.T) {
	ctx := t.Context()
	tx := &fakeTx{t: t}
	err := New(tx).WithinFacts(ctx, func(f *Facts) error {
		_, err := f.SetFiat(ctx, "desk/bank", "HKD", true, 0, "finance")
		return err
	})
	if !errors.Is(err, ErrInvalid) || tx.commit != 0 {
		t.Fatal("invalid fiat subject")
	}
	k := catalog.Key{Entity: "desk", Institution: "client", Pair: "BTC/USD"}
	for _, tc := range []struct {
		write     string
		rev, rows int64
		err, want error
	}{
		{"AppendInstrument", 0, 1, nil, nil}, {"AppendInstrument", 3, 0, nil, ErrConflict},
		{"AppendInstrument", -1, 0, nil, ErrInvalid}, {"AppendInstrument", 3, 0, io.EOF, io.EOF},
		{"AppendFiat", 0, 1, nil, nil}, {"AppendFiat", math.MaxInt64, 0, nil, ErrInvalid},
		{"AppendFiat", 2, 0, nil, ErrConflict},
	} {
		tx := &fakeTx{t: t, steps: []step{{tc.write, tc.rows, tc.err}}}
		err := New(tx).WithinFacts(ctx, func(f *Facts) error {
			var r Result
			var e error
			if tc.write == "AppendInstrument" {
				r, e = f.PutInstrument(ctx, k, catalog.Product{}, tc.rev, "actor")
			} else {
				r, e = f.SetFiat(ctx, "desk", "USD", true, tc.rev, "actor")
			}
			if e == nil && r.ID != tc.rev+1 {
				t.Fatal(r)
			}
			return e
		})
		if !errors.Is(err, tc.want) || tc.want == ErrInvalid && len(tx.steps) != 1 {
			t.Fatal(tc, err)
		}
	}
}
func TestCatalogRead(t *testing.T) {
	clock := time.Unix(1300, 0)
	one, _ := amount.Parse("1", 0)
	m := catalog.Observation{Entity: "desk", Asset: "USDT", Source: "monitor", InventoryKnown: true, At: clock, Until: clock.Add(time.Second), Price: one, High: one, Origin: "kraken", Version: 1}
	k := catalog.Key{Entity: "desk", Institution: "client", Pair: "BTC/USD"}
	product := catalog.Product{Enabled: true, Spot: "BTC/USDT", PrecisionSet: true, AmountScale: 2, Hours: catalog.Calendar{Always: true},
		Settlement: catalog.Stable{Approved: true, SettlementApproved: true, PermitAnchor: true, Asset: "USDT", HoldingLimit: "1", Source: "monitor", Rate: "1", Lower: "0.98", Upper: "1.03"}}
	raw, _ := json.Marshal(product)
	for _, tc := range []struct {
		doc                []byte
		read, commit, want error
	}{
		{raw, nil, nil, nil}, {raw, nil, io.EOF, ErrCommitUnknown}, {raw, pgx.ErrNoRows, nil, catalog.ErrDisabled},
		{raw, io.EOF, nil, io.EOF}, {[]byte(`{"future":true}`), nil, nil, ErrInvalid}, {[]byte("{}"), nil, nil, catalog.ErrDisabled},
	} {
		tx := &scanTx{fakeTx: &fakeTx{t: t, steps: []step{{name: "CurrentInstrument", err: tc.read}}, commitErr: tc.commit}, values: []any{int64(2), tc.doc, int64(3), true, clock.UnixMicro()}}
		got, err := New(tx).ResolveProduct(t.Context(), k, m)
		if !errors.Is(err, tc.want) || err != nil && got != (catalog.Plan{}) || err == nil && (got.FiatRevision != 3 || got.Revision != 2 || got.AnchorRate != one) {
			t.Fatal(got, err)
		}
	}
}
