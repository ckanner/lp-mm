package cex

import (
	"context"
	"errors"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/marketdata"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// FullStream reads a single subscribed instrument. The adapter supplies the
// database-issued generation to the physical connection, never a local counter.
type FullStream interface {
	Read(context.Context, string, uint64, func(venue.Book) error) error
}

// Replay uses only a depth transport. It has no capability to send or retry
// orders. Configure the approved source and the loopback Stream together.
type Replay struct {
	Source               market.Source
	Stream               FullStream
	RetryFloor, RetryCap time.Duration
}

// Update is emitted after a book commit or after invalidation. Observers must
// return promptly and obtain prices through Session.Current on the primary.
type Update struct {
	Session *marketdata.Session
	Version uint64
	Err     error
}

func (r Replay) once(ctx context.Context, repo marketdata.Repository, observe func(Update)) error {
	s, err := marketdata.Open(ctx, repo, r.Source)
	if err != nil {
		return err
	}
	err = r.Stream.Read(ctx, r.Source.Pair, s.ID(), func(b venue.Book) error {
		if e := s.Receive(ctx, b); e != nil {
			return e
		}
		observe(Update{Session: s, Version: b.Version})
		return nil
	})
	if err == nil {
		err = market.ErrUnavailable
	}
	return errors.Join(err, s.Close(ctx))
}

// Run backs off on subscription failure. Every reconnect takes a new generation.
func (r Replay) Run(ctx context.Context, repo marketdata.Repository, observe func(Update)) error {
	if !r.Source.Valid() || r.Stream == nil || r.RetryFloor <= 0 || r.RetryCap < r.RetryFloor ||
		r.RetryCap > time.Hour || observe == nil || repo == nil {
		return market.ErrInvalid
	}
	delay := r.RetryFloor
	for ctx.Err() == nil {
		err := r.once(ctx, repo, func(u Update) { delay = r.RetryFloor; observe(u) })
		observe(Update{Err: err})
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
			delay = min(2*delay, r.RetryCap)
		}
	}
	return ctx.Err()
}
