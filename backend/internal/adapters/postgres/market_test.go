package postgres

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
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
	b := market.Snapshot{Origin: "kraken", Source: market.Source{Venue: "alpha", Pair: "BTC/USDT"}, Session: 7, Version: 30, At: time.Unix(90, 0),
		Bids: []market.Level{{Price: one, Quantity: two}}, Asks: []market.Level{{Price: two, Quantity: one}}}
	p := market.Policy{Enabled: true, TTL: time.Second, Hours: catalog.Calendar{Always: true}, MaxLevels: 2}
	data, _ := json.Marshal(p)
	return b, p, data
}

// noTerms is the answer to a book on which no terms depend.
var noTerms = map[string][]any{"WriteMarketBook": {false}}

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
		tx := &scanTx{fakeTx: &fakeTx{t: t, steps: []step{{name: "LimitMarket"}, {name: "OpenMarket", err: tc.read}}, commitErr: tc.commit}, values: []any{b.Session, clock, tc.cfg}}
		id, e := New(tx).OpenFeed(ctx, b.Source)
		if !errors.Is(e, tc.want) || e != nil && id != 0 || e == nil && id != 7 {
			t.Fatal(id, e)
		}
	}
	tx := &fakeTx{t: t, steps: []step{{name: "LimitMarket"}, {name: "CloseMarket", id: 1}}}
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
		tx := &scanTx{fakeTx: &fakeTx{t: t, steps: []step{{name: "LimitMarket"}, {name: "AdvanceMarket", err: tc.advance}, {name: "WriteMarketBook", err: tc.write}}}, rows: noTerms,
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
	raw := []byte(`{"Origin":"kraken","Bids":[{"Price":"1","Quantity":"2"}],"Asks":[{"Price":"2","Quantity":"1"}]}`)
	for _, tc := range []struct {
		cfg, doc           []byte
		elapsed            int64
		read, commit, want error
	}{
		{p, raw, 0, nil, nil, nil}, {p, raw, 0, pgx.ErrNoRows, nil, market.ErrStale}, {p, raw, 0, nil, io.EOF, ErrCommitUnknown},
		{p, raw, 1000000, nil, nil, market.ErrStale}, {nil, raw, 0, nil, nil, market.ErrInvalid}, {p, nil, 0, nil, nil, market.ErrInvalid},
		{p, []byte(`{"Origin":"kraken","Bids":[{"Price":"NaN","Quantity":"1"}]}`), 0, nil, nil, market.ErrInvalid},
		{p, []byte(`{"Origin":"kraken","Asks":[{"Quantity":"0","Price":"3"}]}`), 0, nil, nil, market.ErrInvalid},
		{p, []byte(`{"Origin":"kraken","Asks":[{"Quantity":1,"Price":"3"}]}`), 0, nil, nil, market.ErrInvalid},
	} {
		tx := &scanTx{fakeTx: &fakeTx{t: t, steps: []step{{name: "ReadMarketBook", err: tc.read}}, commitErr: tc.commit},
			values: []any{int64(10), b.Session, b.Version, at, at, tc.cfg, tc.doc, at + tc.elapsed}}
		got, e := New(tx).LoadBook(t.Context(), b.Source, b.Session)
		if !errors.Is(e, tc.want) || e != nil && got.Version != 0 || e == nil && (!got.ValidUntil.Equal(b.At.Add(time.Second)) || got.PolicyRevision != 10 || got.Session != 7 || got.Version != 30 || got.Bids[0] != b.Bids[0] || got.Asks[0] != b.Asks[0]) {
			t.Fatal(got, e)
		}
	}
}

// Neither the publisher nor a reader accepts levels without a known source.
// A binary without the harness values knows no synthetic origin at all.
func TestMarketOrigin(t *testing.T) {
	b, _, p := marketExample()
	at := b.At.UnixMicro()
	for _, linked := range linkable {
		linkOrigin(t, linked)
		if !strings.HasSuffix(LeasedMarketHeads(), "=nullif('"+linked+"',''))") {
			t.Fatal("lease reads the synthetic origin", linked)
		}
		for origin, known := range map[string]bool{"": false, "local": false, "multi": false, "Binance": false, "simvenue": false, "fixture": linked != "",
			"binance": true, "bitstamp": true, "kraken": true, "testnet": true, "fix": true} {
			b.Origin = origin
			want := market.ErrInvalid
			writes := []step{{name: "LimitMarket"}, {name: "AdvanceMarket"}}
			if known {
				want = nil
				writes = append(writes, step{name: "WriteMarketBook"})
			}
			tx := &scanTx{fakeTx: &fakeTx{t: t, steps: writes}, rows: noTerms, values: []any{at, p, at}}
			if err := New(tx).PublishBook(t.Context(), b); err != want || len(tx.steps) != 0 {
				t.Errorf("published %q with %q: %v", origin, linked, err)
			}
			doc := asJSON(storedLevels{Origin: origin, Bids: asLevels(b.Bids), Asks: asLevels(b.Asks)})
			tx = &scanTx{fakeTx: &fakeTx{t: t, steps: []step{{name: "ReadMarketBook"}}}, values: []any{int64(10), b.Session, b.Version, at, at, p, doc, at}}
			if got, err := New(tx).LoadBook(t.Context(), b.Source, b.Session); err != want || got.Origin != origin && known {
				t.Errorf("read %q with %q: %v", origin, linked, err)
			}
		}
	}
	doc := []byte(`{"Bids":[{"Price":"1","Quantity":"2"}],"Asks":[{"Price":"2","Quantity":"1"}]}`)
	tx := &scanTx{fakeTx: &fakeTx{t: t, steps: []step{{name: "ReadMarketBook"}}}, values: []any{int64(10), b.Session, b.Version, at, at, p, doc, at}}
	if _, err := New(tx).LoadBook(t.Context(), b.Source, b.Session); err != market.ErrInvalid {
		t.Fatal("read a book from before origins were mandatory", err)
	}
}

func TestMarketPeg(t *testing.T) {
	linkOrigin(t, "fixture")
	harness := error(market.ErrInvalid)
	if market.SyntheticOrigin != "" {
		harness = nil
	}
	b, _, p := marketExample()
	at := b.At.UnixMicro()
	good := market.Peg{Bid: decimalValue(t, "0.9988"), Ask: decimalValue(t, "0.9989"), At: b.At.UTC(), Until: b.At.Add(5 * time.Second).UTC(), Version: 3, Sources: "bitstamp,kraken"}
	for _, tc := range []struct {
		name, origin string
		change       func(*market.Peg)
		want         error
	}{
		{"complete", "kraken", func(*market.Peg) {}, nil},
		{"absent", "kraken", func(x *market.Peg) { *x = market.Peg{} }, nil},
		{"longer than its images", "kraken", func(x *market.Peg) { x.Until = x.Until.Add(time.Microsecond) }, market.ErrInvalid},
		{"harness", "fixture", func(x *market.Peg) { x.Until = x.Until.Add(time.Minute) }, harness},
		{"unnamed", "kraken", func(x *market.Peg) { x.Sources = "" }, market.ErrInvalid},
		{"no bid", "kraken", func(x *market.Peg) { x.Bid = amount.Decimal{} }, market.ErrInvalid},
		{"no ask", "kraken", func(x *market.Peg) { x.Ask = amount.Decimal{} }, market.ErrInvalid},
	} {
		b.Origin, b.Peg = tc.origin, good
		tc.change(&b.Peg)
		steps := []step{{name: "LimitMarket"}, {name: "AdvanceMarket"}}
		if tc.want == nil {
			steps = append(steps, step{name: "WriteMarketBook"})
		}
		tx := &scanTx{fakeTx: &fakeTx{t: t, steps: steps}, rows: noTerms, values: []any{at, p, at}}
		if err := New(tx).PublishBook(t.Context(), b); err != tc.want {
			t.Fatal(tc.name, err)
		}
		doc := asJSON(storedLevels{Origin: b.Origin, Peg: packPeg(b.Peg), Bids: asLevels(b.Bids), Asks: asLevels(b.Asks)})
		if tc.want == nil && string(tx.lastWrite[4].([]byte)) != string(doc) {
			t.Fatal("stored another range", string(tx.lastWrite[4].([]byte)))
		}
		tx = &scanTx{fakeTx: &fakeTx{t: t, steps: []step{{name: "ReadMarketBook"}}}, values: []any{int64(10), b.Session, b.Version, at, at, p, doc, at}}
		got, err := New(tx).LoadBook(t.Context(), b.Source, b.Session)
		if err != tc.want || err == nil && got.Peg != b.Peg {
			t.Fatal(tc.name, got.Peg, err)
		}
	}
}
