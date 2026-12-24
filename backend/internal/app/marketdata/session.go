// Package marketdata binds one live full-snapshot stream to a database fence.
// Only the connection identity and readiness are retained. Not a single price
// survives here between calls, even for a read after a successful publication.
package marketdata

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

type Repository interface {
	OpenFeed(context.Context, market.Source) (int64, error)
	CloseFeed(context.Context, market.Source, int64) error
	PublishBook(context.Context, market.Snapshot) error
	LoadBook(context.Context, market.Source, int64) (market.Snapshot, error)
}

type Session struct {
	mu            sync.RWMutex
	db            Repository
	key           market.Source
	id            int64
	ready, closed bool
}

func Open(ctx context.Context, db Repository, key market.Source) (*Session, error) {
	if !key.Valid() {
		return nil, market.ErrInvalid
	}
	id, err := db.OpenFeed(ctx, key)
	if err != nil {
		return nil, err
	}
	if id <= 0 {
		return nil, market.ErrStale
	}
	return &Session{db: db, key: key, id: id}, nil
}
func (s *Session) ID() uint64 { return uint64(s.id) }

func asLevels(rows []venue.Level) []market.Level {
	out := make([]market.Level, len(rows))
	for i, x := range rows {
		out[i] = market.Level(x)
	}
	return out
}

// Receive consumes a single independently complete book. Receive and Close
// serialize with reads so a failed write makes the session locally unreadable
// even if its separate DB invalidation also fails during an outage.
func (s *Session) Receive(ctx context.Context, b venue.Book) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || b.Session != s.ID() {
		return market.ErrStale
	}
	s.ready = false
	if b.Pair != s.key.Pair || b.Version == 0 || b.Version > math.MaxInt64 || len(b.Bids) > 1000 || len(b.Asks) > 1000 {
		return errors.Join(market.ErrInvalid, s.invalidate(ctx))
	}
	// Every stream behind a session is a local replay. FX replaces the origin
	// with that of its registered FIX binding.
	book := market.Snapshot{Origin: market.SyntheticOrigin, Source: s.key, Session: s.id, Version: int64(b.Version), At: b.At,
		Bids: asLevels(b.Bids), Asks: asLevels(b.Asks)}
	if err := s.db.PublishBook(ctx, book); err != nil {
		return errors.Join(err, s.invalidate(ctx))
	}
	s.ready = true
	return nil
}

func (s *Session) invalidate(ctx context.Context) error {
	s.ready = false
	s.closed = true
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	return s.db.CloseFeed(cleanup, s.key, s.id)
}
func (s *Session) Close(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	return s.invalidate(ctx)
}

func (s *Session) Current(ctx context.Context) (market.Snapshot, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.ready {
		return market.Snapshot{}, market.ErrUnavailable
	}
	b, err := s.db.LoadBook(ctx, s.key, s.id)
	if err != nil {
		return market.Snapshot{}, err
	}
	if b.Source != s.key || b.Session != s.id || b.Version <= 0 {
		return market.Snapshot{}, market.ErrStale
	}
	return b, nil
}

// Candidates filters each venue independently and returns the complete books
// for T09. Never combine two venues' visible amounts to admit an oversized order.
func Candidates(ctx context.Context, sessions []*Session, pair, side string, q amount.Decimal) ([]market.Snapshot, error) {
	var out []market.Snapshot
	var rejected error
	seen := make(map[market.Source]bool)
	for _, s := range sessions {
		if s.key.Pair != pair || seen[s.key] {
			continue
		}
		b, err := s.Current(ctx)
		if err != nil {
			rejected = errors.Join(rejected, err)
			continue
		}
		if !b.Covers(side, q) {
			rejected = errors.Join(rejected, market.ErrDepth)
			continue
		}
		out = append(out, b)
		seen[s.key] = true
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.Join(market.ErrUnavailable, rejected)
	}
	return out, nil
}
