package cex

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

type replayRecords struct {
	next, closed      int64
	committed         market.Snapshot
	openErr, writeErr error
}

func (s *replayRecords) OpenFeed(context.Context, market.Source) (int64, error) {
	s.next++
	return s.next, s.openErr
}
func (s *replayRecords) CloseFeed(context.Context, market.Source, int64) error {
	s.closed++
	return nil
}
func (s *replayRecords) PublishBook(_ context.Context, b market.Snapshot) error {
	s.committed = b
	return s.writeErr
}
func (s *replayRecords) LoadBook(context.Context, market.Source, int64) (market.Snapshot, error) {
	return s.committed, nil
}

type replayScript struct{}

func (replayScript) Read(_ context.Context, pair string, id uint64, consume func(venue.Book) error) error {
	switch id {
	case 1:
		return io.EOF
	case 2:
		return nil
	default:
		return consume(venue.Book{Session: id, Version: 31, Pair: pair})
	}
}
func replayConfig() Replay {
	return Replay{Source: market.Source{Venue: "alpha", Pair: "BTC/USDT"}, Stream: replayScript{}, RetryFloor: time.Millisecond, RetryCap: 2 * time.Millisecond}
}

func TestReplayStopsOnFailure(t *testing.T) {
	ctx := t.Context()
	r := replayConfig()
	db := &replayRecords{next: 2, writeErr: io.EOF}
	if e := r.once(ctx, db, func(Update) { t.Fatal("uncommitted update") }); !errors.Is(e, io.EOF) || db.closed != 1 {
		t.Fatal(e)
	}
	if e := r.once(ctx, &replayRecords{openErr: io.EOF}, func(Update) {}); !errors.Is(e, io.EOF) {
		t.Fatal(e)
	}
	if e := (Replay{}).Run(ctx, db, nil); !errors.Is(e, market.ErrInvalid) {
		t.Fatal(e)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if e := r.Run(canceled, db, func(Update) {}); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}

func TestReconnectRequiresNewGeneration(t *testing.T) {
	r := replayConfig()
	db := &replayRecords{}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var good, bad int
	err := r.Run(ctx, db, func(u Update) {
		if u.Err != nil {
			bad++
			if int(db.closed) != bad {
				t.Fatal("not invalidated before observation")
			}
			if bad == 1 && !errors.Is(u.Err, io.EOF) || bad == 2 && !errors.Is(u.Err, market.ErrUnavailable) {
				t.Fatal(u.Err)
			}
			return
		}
		good++
		book, e := u.Session.Current(ctx)
		if e != nil || u.Session.ID() != 3 || book.Version != 31 || book.Source != r.Source || u.Version != 31 {
			t.Fatal(book, e)
		}
		cancel()
	})
	if !errors.Is(err, context.Canceled) || good != 1 || bad != 3 || db.closed != 3 || db.next != 3 {
		t.Fatal(err, good, bad, db.closed, db.next)
	}
}
