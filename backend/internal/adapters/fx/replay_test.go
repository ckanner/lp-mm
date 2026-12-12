package fx

import (
	"bytes"
	"context"
	"errors"
	"github.com/ckanner/lp-mm/backend/internal/app/marketdata"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/fx"
	"io"
	"net"
	"testing"
	"time"
)

type memory struct {
	next              int64
	opened, closed    int
	open, bind, close error
	fail              string
	kinds             string
	book              market.Snapshot
}

func (m *memory) OpenFeed(context.Context, market.Source) (int64, error) {
	m.opened++
	return int64(m.opened), m.open
}
func (m *memory) CloseFeed(ctx context.Context, _ market.Source, id int64) error {
	if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil || id != int64(m.opened) {
		panic("cleanup missing generation or deadline")
	}
	m.closed++
	return m.close
}
func (m *memory) LoadBook(context.Context, market.Source, int64) (market.Snapshot, error) {
	return m.book, nil
}
func (m *memory) BindFX(_ context.Context, b fx.Binding, id int64) (int64, error) {
	if b != feed || id != int64(m.opened) {
		panic("wrong session")
	}
	return m.next, m.bind
}
func (m *memory) RecordFX(_ context.Context, e fx.Event) error {
	if e.Binding != feed || e.Generation != int64(m.opened) || e.Sequence != m.next || !e.Valid() {
		panic("incorrect receipt")
	}
	if m.fail == e.Kind {
		return io.EOF
	}
	m.kinds += e.Kind
	m.next = e.Next
	if e.Kind == fx.Snapshot {
		m.book = e.Book()
	}
	return nil
}

func pipe(t *testing.T, frames ...[]byte) Replay {
	t.Helper()
	return Replay{Binding: feed, Port: 16801, ReadTimeout: time.Second, Dictionary: dictionary(t),
		dial: func(_ context.Context, network, address string) (net.Conn, error) {
			if network != "tcp4" || address != "127.0.0.1:16801" {
				t.Fatal(network, address)
			}
			client, peer := net.Pipe()
			done := make(chan struct{})
			go func() { defer close(done); _, _ = peer.Write(bytes.Join(frames, nil)) }()
			t.Cleanup(func() { _ = peer.Close(); <-done })
			return client, nil
		}}
}
func unexpected(*marketdata.Session, int64) error { panic("unexpected snapshot") }

func TestGapAndReopen(t *testing.T) {
	ctx := t.Context()
	db := &memory{next: 1}
	var seen []int64
	var last *marketdata.Session
	use := func(s *marketdata.Session, n int64) error {
		last = s
		b, err := s.Current(ctx)
		if err != nil || b.Source != feed.Source || b.Session != int64(s.ID()) || b.Version != n || b.At != clock || !b.Complete(1) ||
			b.Asks[0].Price.String() != "1.121" || b.Bids[0].Quantity.String() != "20000" || db.next != n+1 {
			t.Fatal(err, b, db)
		}
		seen = append(seen, n)
		return nil
	}
	first := pipe(t, wire("A", 1, logon), wire("W", 2, prices), wire("0", 3, ""), wire("W", 5, prices))
	if err := first.RunOnce(ctx, db, use); !errors.Is(err, ErrSequence) || db.next != 4 || db.kinds != "AW0" || len(seen) != 1 || seen[0] != 2 || db.closed != 1 {
		t.Fatal(err, db, seen)
	}
	if _, err := last.Current(ctx); !errors.Is(err, market.ErrUnavailable) {
		t.Fatal(err)
	}
	second := pipe(t, wire("A", 6, logon), wire("4", 4, "123=Y|36=7|"), wire("W", 7, prices), wire("5", 8, ""))
	if err := second.RunOnce(ctx, db, use); err != nil || db.next != 9 || db.kinds != "AW04W5" || len(seen) != 2 || seen[1] != 7 || db.closed != 2 {
		t.Fatal(err, db, seen)
	}
	if _, err := last.Current(ctx); !errors.Is(err, market.ErrUnavailable) {
		t.Fatal(err)
	}
}

func TestSequenceFailsClosed(t *testing.T) {
	for _, seq := range [][][]byte{
		{wire("A", 1, logon)}, {wire("W", 2, prices)}, {wire("4", 2, "123=Y|36=8|")},
		{wire("A", 5, logon), wire("W", 6, prices)}, {wire("A", 5, logon), wire("4", 2, "123=Y|36=7|")},
		{wire("A", 5, logon), wire("A", 2, logon)}, {wire("A", 2, logon), wire("A", 3, logon)},
		{wire("A", 2, logon), wire("4", 3, "123=Y|36=7|")}, {wire("A", 2, logon), wire("W", 2, prices)},
	} {
		db := &memory{next: 2}
		if err := pipe(t, seq...).RunOnce(t.Context(), db, unexpected); !errors.Is(err, ErrSequence) || db.closed != 1 || db.book.Version != 0 {
			t.Fatal(err, db)
		}
	}
	c := cursor{active: true, next: 2, last: clock}
	if ok, err := c.advance(fx.Event{Kind: "W", Sequence: 2, SentAt: clock.Add(-time.Microsecond)}); ok || !errors.Is(err, ErrSequence) {
		t.Fatal(err)
	}
}

func TestReplayFailures(t *testing.T) {
	ctx := t.Context()
	valid := pipe(t, wire("A", 1, logon), wire("W", 2, prices), wire("5", 3, ""))
	db := &memory{next: 1}
	for _, r := range []Replay{{}, {Binding: feed, Dictionary: &Dictionary{}, Port: 10, ReadTimeout: time.Second}} {
		if err := r.RunOnce(ctx, db, unexpected); !errors.Is(err, market.ErrInvalid) || db.opened != 0 {
			t.Fatal(err, db)
		}
	}
	for _, db := range []*memory{{open: io.EOF}, {bind: io.EOF}, {next: 1, fail: "A"}, {next: 1, fail: "W"}} {
		if err := valid.RunOnce(ctx, db, unexpected); !errors.Is(err, io.EOF) || db.closed != 1 && db.open == nil {
			t.Fatal(err, db)
		}
	}
	db = &memory{next: 1, close: io.ErrUnexpectedEOF}
	err := valid.RunOnce(ctx, db, func(*marketdata.Session, int64) error { return io.EOF })
	if !errors.Is(err, io.EOF) || !errors.Is(err, io.ErrUnexpectedEOF) || db.kinds != "AW" || db.closed != 1 {
		t.Fatal(err, db)
	}

	db = &memory{next: 1}
	bad := wire("A", 1, logon)
	bad[len(bad)-3] ^= 1
	for _, raw := range [][]byte{bad, []byte("bad\x01")} {
		if err := pipe(t, raw).RunOnce(ctx, db, unexpected); !errors.Is(err, ErrProtocol) {
			t.Fatal(err)
		}
	}
	valid.dial = func(context.Context, string, string) (net.Conn, error) {
		a, b := net.Pipe()
		_ = a.Close()
		_ = b.Close()
		return a, nil
	}
	if err := valid.RunOnce(ctx, db, unexpected); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	// An already-cancelled context exercises the default dialer without a socket.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	valid.dial = nil
	if err := valid.RunOnce(canceled, db, unexpected); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if db.opened != 4 || db.closed != 4 || db.kinds != "" {
		t.Fatal(db)
	}
}
