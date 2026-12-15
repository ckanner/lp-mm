package postgres

import (
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/jackc/pgx/v5"
)

func marketExample() (market.Snapshot, market.Policy, []byte) {
	one, _ := amount.Parse("1", 0)
	two, _ := amount.Parse("2", 0)
	b := market.Snapshot{Source: market.Source{Venue: "alpha", Pair: "BTC/USDT"}, Session: 7, Version: 30, At: time.Unix(90, 0),
		Bids: []market.Level{{Price: one, Quantity: two}}, Asks: []market.Level{{Price: two, Quantity: one}}}
	p := market.Policy{Enabled: true, TTL: time.Second, Hours: catalog.Calendar{Always: true}, MaxLevels: 2}
	data, _ := json.Marshal(p)
	return b, p, data
}

func TestMarketSourceChange(t *testing.T) {
	b, p, _ := marketExample()
	ctx := t.Context()
	for _, tc := range []struct {
		expected, rows int64
		want           error
	}{{1, 1, nil}, {1, 0, ErrConflict}, {-1, 0, ErrInvalid}} {
		tx := &fakeTx{t: t, steps: []step{{name: "ConfigureMarket", id: tc.rows}}}
		e := New(tx).WithinFacts(ctx, func(f *Facts) error { _, err := f.PutSource(ctx, b.Source, p, tc.expected, "actor"); return err })
		if !errors.Is(e, tc.want) {
			t.Fatal(e)
		}
	}
}

func TestFeedLifecycle(t *testing.T) {
	b, _, p := marketExample()
	clock := b.At.UnixMicro()
	ctx := t.Context()
	for _, tc := range []struct {
		cfg                []byte
		read, commit, want error
	}{
		{p, nil, nil, nil}, {p, pgx.ErrNoRows, nil, market.ErrStale}, {p, io.EOF, nil, io.EOF}, {p, nil, io.EOF, ErrCommitUnknown},
		{[]byte("{}"), nil, nil, market.ErrUnavailable}, {[]byte(`{"Enabled":true}`), nil, nil, market.ErrInvalid},
	} {
		tx := &scanTx{fakeTx: &fakeTx{t: t, steps: []step{{name: "OpenMarket", err: tc.read}}, commitErr: tc.commit}, values: []any{b.Session, clock, tc.cfg}}
		id, e := New(tx).OpenFeed(ctx, b.Source)
		if !errors.Is(e, tc.want) || e != nil && id != 0 || e == nil && id != 7 {
			t.Fatal(id, e)
		}
	}
	tx := &fakeTx{t: t, steps: []step{{name: "CloseMarket", id: 1}}}
	if e := New(tx).CloseFeed(ctx, b.Source, b.Session); e != nil || tx.commit != 1 {
		t.Fatal(e)
	}
}

func TestPublishBookAtomically(t *testing.T) {
	b, _, p := marketExample()
	b.Origin, b.OriginSince = "kraken", 23
	clock := b.At.UnixMicro()
	for _, tc := range []struct {
		cfg                  []byte
		elapsed              int64
		advance, write, want error
	}{
		{p, 0, nil, nil, nil}, {p, 0, pgx.ErrNoRows, nil, market.ErrStale}, {p, 0, nil, io.ErrUnexpectedEOF, io.ErrUnexpectedEOF},
		{p, 1000000, nil, nil, market.ErrStale}, {nil, 0, nil, nil, market.ErrInvalid},
	} {
		tx := &scanTx{fakeTx: &fakeTx{t: t, steps: []step{{name: "AdvanceMarket", err: tc.advance}, {name: "WriteMarketBook", err: tc.write}}},
			values: []any{clock, tc.cfg, clock + tc.elapsed}}
		err := New(tx).PublishBook(t.Context(), b)
		if err == nil {
			var got storedLevels
			if json.Unmarshal(tx.lastWrite[4].([]byte), &got) != nil || got.Origin != b.Origin || got.OriginSince != b.OriginSince {
				t.Fatal("lost reference continuity", got)
			}
		}
		if !errors.Is(err, tc.want) || err != nil && tx.rollback != 1 || err == nil && (tx.commit != 1 || len(tx.steps) != 0) {
			t.Fatal(err, tx)
		}
	}
}

func TestSnapshotReadValidation(t *testing.T) {
	b, _, p := marketExample()
	at := b.At.UnixMicro()
	raw := []byte(`{"Bids":[{"Price":"1","Quantity":"2"}],"Asks":[{"Price":"2","Quantity":"1"}]}`)
	for _, tc := range []struct {
		cfg, doc           []byte
		elapsed            int64
		read, commit, want error
	}{
		{p, raw, 0, nil, nil, nil}, {p, raw, 0, pgx.ErrNoRows, nil, market.ErrStale}, {p, raw, 0, nil, io.EOF, ErrCommitUnknown},
		{p, raw, 1000000, nil, nil, market.ErrStale}, {nil, raw, 0, nil, nil, market.ErrInvalid}, {p, nil, 0, nil, nil, market.ErrInvalid},
		{p, []byte(`{"Bids":[{"Price":"NaN","Quantity":"1"}]}`), 0, nil, nil, market.ErrInvalid},
		{p, []byte(`{"Asks":[{"Quantity":"0","Price":"3"}]}`), 0, nil, nil, market.ErrInvalid},
		{p, []byte(`{"Asks":[{"Quantity":1,"Price":"3"}]}`), 0, nil, nil, market.ErrInvalid},
	} {
		tx := &scanTx{fakeTx: &fakeTx{t: t, steps: []step{{name: "ReadMarketBook", err: tc.read}}, commitErr: tc.commit},
			values: []any{int64(10), b.Session, b.Version, at, at, tc.cfg, tc.doc, at + tc.elapsed}}
		got, e := New(tx).LoadBook(t.Context(), b.Source, b.Session)
		if !errors.Is(e, tc.want) || e != nil && got.Version != 0 || e == nil && (!got.ValidUntil.Equal(b.At.Add(time.Second)) || got.PolicyRevision != 10 || got.Session != 7 || got.Version != 30 || got.Bids[0] != b.Bids[0] || got.Asks[0] != b.Asks[0]) {
			t.Fatal(got, e)
		}
	}
}
