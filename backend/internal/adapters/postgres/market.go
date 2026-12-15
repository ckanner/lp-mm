package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

// PutSource always revokes the previous session in the same commit, even if
// an operator disables and immediately re-enables the source.
func (f *Facts) PutSource(ctx context.Context, key market.Source, p market.Policy, expected int64, actor string) (Result, error) {
	return f.record(func() (Result, error) {
		if !key.Valid() || !p.Valid() || !validRevision(expected, actor) {
			return Result{}, ErrInvalid
		}
		definition, _ := json.Marshal(p) // Plain value fields and integer windows.
		n, err := f.q.ConfigureMarket(ctx, db.ConfigureMarketParams{Venue: key.Venue, Symbol: key.Pair, Payload: definition, Expected: expected, Actor: actor})
		return appended(expected, n, err)
	})
}

func marketError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return market.ErrStale
	}
	return err
}

func policy(data []byte) (market.Policy, error) {
	var p market.Policy
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil || !p.Valid() {
		return market.Policy{}, market.ErrInvalid
	}
	return p, nil
}

// The caller must treat a lost COMMIT acknowledgement as an unusable session.
// A fresh open takes a new DB generation and starts with no visible book.
func (s *Store) OpenFeed(ctx context.Context, key market.Source) (int64, error) {
	var id int64
	err := s.WithinFacts(ctx, func(f *Facts) error {
		r, err := f.q.OpenMarket(ctx, db.OpenMarketParams{Venue: key.Venue, Symbol: key.Pair})
		if err != nil {
			return marketError(err)
		}
		p, err := policy(r.Definition)
		if err != nil {
			return err
		}
		at := time.UnixMicro(r.OpenedUs)
		if !p.Open(at, at) {
			return market.ErrUnavailable
		}
		id = r.Generation
		return nil
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func (s *Store) CloseFeed(ctx context.Context, key market.Source, id int64) error {
	return s.WithinFacts(ctx, func(f *Facts) error {
		return f.q.CloseMarket(ctx, db.CloseMarketParams{Venue: key.Venue, Symbol: key.Pair, Generation: id})
	})
}

type priceLevel struct{ Price, Quantity string }
type storedLevels struct {
	OriginSince  int64  `json:",omitempty"`
	SandboxUntil int64  `json:",omitempty"`
	Origin       string `json:",omitempty"`
	Bids, Asks   []priceLevel
}

func asLevels(rows []market.Level) []priceLevel {
	levels := make([]priceLevel, len(rows))
	for i, x := range rows {
		levels[i] = priceLevel{x.Price.String(), x.Quantity.String()}
	}
	return levels
}
func decodeLevels(rows []priceLevel) ([]market.Level, error) {
	levels := make([]market.Level, len(rows))
	for i, x := range rows {
		p, e1 := amount.ParsePositive(x.Price, amount.MaxScale)
		q, e2 := amount.ParsePositive(x.Quantity, amount.MaxScale)
		if e1 != nil || e2 != nil {
			return nil, market.ErrInvalid
		}
		levels[i] = market.Level{Price: p, Quantity: q}
	}
	return levels, nil
}

// AdvanceMarket locks and checks the authority row. No concurrent receiver
// can swap either the generation or policy before the matching levels commit.
func (s *Store) PublishBook(ctx context.Context, b market.Snapshot) error {
	return s.WithinFacts(ctx, func(f *Facts) error { return f.publishBook(ctx, b) })
}

func (f *Facts) publishBook(ctx context.Context, b market.Snapshot) error {
	r, err := f.q.AdvanceMarket(ctx, db.AdvanceMarketParams{Venue: b.Venue, Symbol: b.Pair, Generation: b.Session, Seq: b.Version, Captured: b.At.UnixMicro()})
	if err != nil {
		return marketError(err)
	}
	p, err := policy(r.Definition)
	if err != nil {
		return err
	}
	if err = b.Validate(p, time.UnixMicro(r.OpenedUs), time.UnixMicro(r.DbTime)); err != nil {
		return err
	}
	data, _ := json.Marshal(storedLevels{OriginSince: b.OriginSince, Origin: b.Origin, SandboxUntil: b.SandboxUntil, Bids: asLevels(b.Bids), Asks: asLevels(b.Asks)})
	return f.q.WriteMarketBook(ctx, db.WriteMarketBookParams{Venue: b.Venue, Pair: b.Pair, Generation: b.Session, SequenceNo: b.Version, Levels: data})
}

// LoadBook is the storage port, used only through a live feed handle. It
// requires a matching generation and never reconstructs missing levels.
func (s *Store) LoadBook(ctx context.Context, k market.Source, id int64) (market.Snapshot, error) {
	var book market.Snapshot
	err := s.WithinFacts(ctx, func(f *Facts) error {
		var err error
		book, err = f.loadBook(ctx, k, id)
		return err
	})
	if err != nil {
		return market.Snapshot{}, err
	}
	return book, nil
}

func (f *Facts) loadBook(ctx context.Context, k market.Source, id int64) (market.Snapshot, error) {
	r, err := f.q.ReadMarketBook(ctx, db.ReadMarketBookParams{Venue: k.Venue, Symbol: k.Pair, Generation: id})
	if err != nil {
		return market.Snapshot{}, marketError(err)
	}
	return decodeMarketBook(k, r)
}

// Managed quotes and operational status must reject the same invalid or
// expired levels. A caller supplies the market row and its database clock.
func decodeMarketBook(k market.Source, r db.ReadMarketBookRow) (market.Snapshot, error) {
	p, err := policy(r.Definition)
	if err != nil {
		return market.Snapshot{}, err
	}
	var levels storedLevels
	reader := json.NewDecoder(bytes.NewReader(r.Levels))
	reader.DisallowUnknownFields()
	if reader.Decode(&levels) != nil {
		return market.Snapshot{}, market.ErrInvalid
	}
	bids, e1 := decodeLevels(levels.Bids)
	asks, e2 := decodeLevels(levels.Asks)
	if e1 != nil || e2 != nil {
		return market.Snapshot{}, market.ErrInvalid
	}
	if levels.OriginSince < 0 || levels.OriginSince > r.SequenceNo || levels.OriginSince > 0 && (levels.Origin == "" || levels.Origin == "testnet") {
		return market.Snapshot{}, market.ErrInvalid
	}
	if levels.Origin != "" {
		if levels.Origin != "binance" && levels.Origin != "bitstamp" && levels.Origin != "kraken" && levels.Origin != "testnet" {
			return market.Snapshot{}, market.ErrInvalid
		}
		p.TTL = min(p.TTL, 5*time.Second)
	}
	book := market.Snapshot{OriginSince: levels.OriginSince, Origin: levels.Origin, SandboxUntil: levels.SandboxUntil, Source: k, PolicyRevision: r.Revision, Session: r.Generation, Version: r.SequenceNo, At: time.UnixMicro(r.CapturedUs).UTC(), Bids: bids, Asks: asks}
	book.ValidUntil = p.Deadline(book.At)
	return book, book.Validate(p, time.UnixMicro(r.OpenedUs), time.UnixMicro(r.DbTime))
}
