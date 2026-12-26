package postgres

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ckanner/lp-mm/backend/internal/domain/convert"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

func TestConvertPriceRead(t *testing.T) {
	stored := []byte(`{"Bid":"0.99921","Ask":"0.9993","Sources":"bitstamp,kraken","At":1000000,"Until":6000000,"Version":17}`)
	row := func(peg []byte, spread string) sqlStep {
		return rowOf("ConvertPrice", int64(4), int64(7), int64(9), int64(42), int64(30), int32(5), spread, "0.0005", "10.00", "5000.00", peg)
	}
	var got ConvertPrice
	read := func(f *Facts) (err error) { got, err = f.ConvertPrice(t.Context(), "issuer", convert.Buy); return err }
	runSQL(t, []sqlStep{row(stored, "0.001")}, read, nil)
	if got.Policy != 4 || got.Halt != 7 || got.Fence != 9 || got.MarketSession != 42 || got.Sequence != 30 || got.Terms.PriceScale != 5 || got.Terms.Spread.String() != "0.001" ||
		got.Terms.Fee.String() != "0.0005" || got.Terms.Min.String() != "10" || got.Terms.Max.String() != "5000" || got.Seen.Ask.String() != "0.9993" || got.Seen.Bid.String() != "0.99921" {
		t.Fatal(got)
	}
	// The number of the range alone repeats after a restart, and a comma is not allowed.
	if got.Source() != "peg:bitstamp/kraken" || got.Version() != "42.17" {
		t.Fatal(got.Source(), got.Version())
	}
	runSQL(t, []sqlStep{sqlError("ConvertPrice", pgx.ErrNoRows)}, read, orders.ErrUnavailable)
	runSQL(t, []sqlStep{sqlError("ConvertPrice", io.EOF)}, read, io.EOF)
	for _, bad := range []sqlStep{row([]byte("{"), "0.001"), row([]byte(`{"Bid":"1"}`), "0.001"), row(stored, "NaN")} {
		if runSQL(t, []sqlStep{bad}, read, ErrInvalid); got != (ConvertPrice{}) {
			t.Fatal("half a price", got)
		}
	}
}

// slowMarket answers every commit after a while. A transaction that is refused has
// a statement that fails.
type slowMarket struct {
	t    *testing.T
	runs []slowRun
}

type slowRun struct {
	steps []step
	took  time.Duration
	fail  error
}

type slowTx struct {
	*scanTx
	run slowRun
}

func (s *slowMarket) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	if len(s.runs) == 0 {
		s.t.Fatal("one transaction too many")
	}
	run := s.runs[0]
	s.runs = s.runs[1:]
	b, _, p := marketExample()
	at := b.At.UnixMicro()
	x := &slowTx{&scanTx{fakeTx: &fakeTx{t: s.t, steps: run.steps, commitErr: run.fail}, values: []any{at, p, at}}, run}
	_, err := x.BeginTx(ctx, opts)
	return x, err
}

func (x *slowTx) Commit(ctx context.Context) error {
	if len(x.steps) != 0 {
		x.t.Fatal("committed without", x.steps)
	}
	select {
	case <-time.After(x.run.took):
		return x.scanTx.Commit(ctx)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// A commit that took too long moves the fences of the conversions on. If that
// fails, the market goes on and the next book makes up for it.
func TestConvertLateRetry(t *testing.T) {
	var said bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&said, nil)))
	defer slog.SetDefault(old)
	b, _, _ := marketExample()
	book := []step{{name: "AdvanceMarket"}, {name: "WriteMarketBook"}}
	owing := append(book[:2:2], step{name: "MarkMarketLate"})
	mark := []step{{name: "MarkMarketLate"}}
	synctest.Test(t, func(t *testing.T) {
		for name, c := range map[string]struct {
			runs     []slowRun
			failures []error
			log      string
		}{
			"in time":               {[]slowRun{{book, lateCommit, nil}, {book, 0, nil}}, []error{nil, nil}, ""},
			"late":                  {[]slowRun{{book, lateCommit + time.Millisecond, nil}, {mark, 0, nil}, {book, 0, nil}}, []error{nil, nil}, "此前的兑换报价作废"},
			"mark refused":          {[]slowRun{{book, time.Second, nil}, {[]step{{name: "MarkMarketLate", err: io.EOF}}, 0, nil}, {owing, 0, nil}, {book, 0, nil}}, []error{nil, nil, nil}, "下次写行情时补记"},
			"mark not given time":   {[]slowRun{{book, time.Second, nil}, {mark, time.Minute, nil}, {owing, 0, nil}, {book, 0, nil}}, []error{nil, nil, nil}, "下次写行情时补记"},
			"still owed afterwards": {[]slowRun{{book, time.Second, nil}, {mark, 0, io.EOF}, {owing, 0, io.EOF}, {owing, time.Second, nil}, {mark, 0, io.EOF}, {owing, 0, nil}}, []error{nil, ErrCommitUnknown, nil, nil}, "下次写行情时补记"},
		} {
			said.Reset()
			db := &slowMarket{t: t, runs: c.runs}
			s := New(db)
			for i, want := range c.failures {
				if err := s.PublishBook(t.Context(), b); !errors.Is(err, want) {
					t.Fatal(name, i, err)
				}
			}
			if len(db.runs) != 0 || c.log == "" && said.Len() != 0 || !strings.Contains(said.String(), c.log) {
				t.Fatal(name, len(db.runs), said.String())
			}
		}
		// Another source owes nothing.
		s := New(&slowMarket{t: t, runs: []slowRun{{book, 0, nil}}})
		s.late.Store(market.Source{Venue: "other", Pair: b.Pair}, true)
		if err := s.PublishBook(t.Context(), b); err != nil {
			t.Fatal(err)
		}
	})
}

// Whichever lock was not given, the book was not stored and the caller can tell.
func TestPublishBookBusy(t *testing.T) {
	b, _, p := marketExample()
	at, held := b.At.UnixMicro(), &pgconn.PgError{Code: "55P03"}
	for name, c := range map[string]struct {
		steps  []step
		commit error
		busy   bool
	}{
		"row of the market": {[]step{{name: "AdvanceMarket", err: held}}, nil, true},
		"book":              {[]step{{name: "AdvanceMarket"}, {name: "WriteMarketBook", err: held}}, nil, true},
		"commit":            {[]step{{name: "AdvanceMarket"}, {name: "WriteMarketBook"}}, held, true},
		"another failure":   {[]step{{name: "AdvanceMarket", err: &pgconn.PgError{Code: "57014"}}}, nil, false},
	} {
		tx := &scanTx{fakeTx: &fakeTx{t: t, steps: c.steps, commitErr: c.commit}, values: []any{at, p, at}}
		if err := New(tx).PublishBook(t.Context(), b); err == nil || errors.Is(err, ErrBusy) != c.busy || errors.Is(err, ErrCommitUnknown) || tx.rollback != 1 {
			t.Error(name, err)
		}
	}
}

func TestRekeyConversion(t *testing.T) {
	old := newKeyFor(t, New(nil), "issuer", 1).vault.keys[1].digest
	order := func(digest []byte, version int32) sqlStep {
		return rowOf("NextConvertOrderKey", "C1", "W1", "client-1", "Q1", digest, version)
	}
	for name, c := range map[string]struct {
		row   sqlStep
		moved bool
	}{
		"its own request":    {order(convertIntent(old, "issuer", "W1", "client-1", "Q1"), 1), true},
		"another quote":      {order(convertIntent(old, "issuer", "W1", "client-1", "Q2"), 1), false},
		"another customer":   {order(convertIntent(old, "issuer", "W2", "client-1", "Q1"), 1), false},
		"another number":     {order(convertIntent(old, "issuer", "W1", "client-2", "Q1"), 1), false},
		"another entity":     {order(convertIntent(old, "other", "W1", "client-1", "Q1"), 1), false},
		"a key that is gone": {order(convertIntent(old, "issuer", "W1", "client-1", "Q1"), 9), false},
	} {
		tx := &scriptTx{fakeTx: &fakeTx{t: t}, script: []sqlStep{c.row}, heard: map[string][]any{}}
		if c.moved {
			tx.script = append(tx.script, countOf("RekeyConvertOrder", 1))
		}
		for _, k := range tx.script {
			tx.steps = append(tx.steps, k.step)
		}
		s := newKeyFor(t, New(tx), "issuer", 2, 1)
		if err := s.store.WithinFacts(t.Context(), func(f *Facts) error {
			at, moved, err := s.rekeyConversion(t.Context(), f, "")
			if at != "C1" || (len(moved) == 1) != c.moved {
				t.Error(name, at, moved)
			}
			return err
		}); err != nil || len(tx.script) != 0 {
			t.Error(name, err)
		}
		if want := convertIntent(s.vault.keys[2].digest, "issuer", "W1", "client-1", "Q1"); c.moved && !bytes.Equal(tx.heard["RekeyConvertOrder"][0].([]byte), want) {
			t.Error("another digest under the new key")
		}
	}
}
