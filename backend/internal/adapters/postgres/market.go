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

// marketWait is how long the market waits for one lock. A reader of the testnet gives
// up an observation after four seconds, and with it the generation and the hedges.
const marketWait = time.Second

// feed runs one change of the market. ErrBusy means that a lock was not given in
// time and that nothing was stored. The caller may try again.
func (s *Store) feed(ctx context.Context, apply func(*Facts) error) (time.Duration, error) {
	return s.within(ctx, func(f *Facts) error {
		err := f.q.LimitMarket(ctx, marketWait.String())
		if err == nil {
			err = apply(f)
		}
		return busy(err)
	})
}

// The caller must treat a lost COMMIT acknowledgement as an unusable session.
// A fresh open takes a new DB generation and starts with no visible book.
func (s *Store) OpenFeed(ctx context.Context, key market.Source) (int64, error) {
	var id int64
	_, err := s.feed(ctx, func(f *Facts) error {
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
	_, err := s.feed(ctx, func(f *Facts) error {
		return f.q.CloseMarket(ctx, db.CloseMarketParams{Venue: key.Venue, Symbol: key.Pair, Generation: id})
	})
	return err
}

type priceLevel struct{ Price, Quantity string }

// The observed USDT/USD range commits with the levels it was read next to.
type storedPeg struct {
	Bid, Ask, Sources  string
	At, Until, Version int64
}
type storedLevels struct {
	OriginSince  int64      `json:",omitempty"`
	SandboxUntil int64      `json:",omitempty"`
	Peg          *storedPeg `json:",omitempty"`
	Origin       string
	Bids, Asks   []priceLevel
}

// The broker feed is bound to its registered FIX session. It has no public
// origin and keeps the lifetime of its approved policy.
const brokerOrigin = "fix"

func knownOrigin(name string) (public, ok bool) {
	switch name {
	case "":
		return false, false
	case "binance", "bitstamp", "kraken", "testnet":
		return true, true
	}
	return false, name == brokerOrigin || market.Synthetic(name)
}

func packPeg(p market.Peg) *storedPeg {
	if p == (market.Peg{}) {
		return nil
	}
	return &storedPeg{Bid: p.Bid.String(), Ask: p.Ask.String(), Sources: p.Sources, At: p.At.UnixMicro(), Until: p.Until.UnixMicro(), Version: p.Version}
}

func (s storedLevels) peg() (market.Peg, error) {
	if s.Peg == nil {
		return market.Peg{}, nil
	}
	bid, e1 := amount.ParsePositive(s.Peg.Bid, amount.MaxScale)
	ask, e2 := amount.ParsePositive(s.Peg.Ask, amount.MaxScale)
	p := market.Peg{Bid: bid, Ask: ask, Sources: s.Peg.Sources, At: time.UnixMicro(s.Peg.At).UTC(), Until: time.UnixMicro(s.Peg.Until).UTC(), Version: s.Peg.Version}
	if e1 != nil || e2 != nil || !p.Valid() || !market.Synthetic(s.Origin) && p.Until.Sub(p.At) > market.PegTTL {
		return market.Peg{}, market.ErrInvalid
	}
	return p, nil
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
//
// ErrBusy means that this book was not stored, because somebody held its row or a
// fence of the conversions for too long. The next one may be. Whatever concerns
// only the conversions happens after the commit and cannot take the book back.
func (s *Store) PublishBook(ctx context.Context, b market.Snapshot) error {
	var watched bool
	took, err := s.feed(ctx, func(f *Facts) (err error) {
		watched, err = f.publishBook(ctx, b)
		return err
	})
	if err != nil {
		return err
	}
	if failed, owed := s.late.Load(b.Source); watched && (owed || took > lateCommit) {
		before, _ := failed.(int)
		s.lateMarket(ctx, b.Source, took, before)
	}
	return nil
}

func (f *Facts) publishBook(ctx context.Context, b market.Snapshot) (watched bool, err error) {
	r, err := f.q.AdvanceMarket(ctx, db.AdvanceMarketParams{Venue: b.Venue, Symbol: b.Pair, Generation: b.Session, Seq: b.Version, Captured: b.At.UnixMicro()})
	if err != nil {
		return false, marketError(err)
	}
	p, err := policy(r.Definition)
	if err != nil {
		return false, err
	}
	if err = b.Validate(p, time.UnixMicro(r.OpenedUs), time.UnixMicro(r.DbTime)); err != nil {
		return false, err
	}
	levels := storedLevels{OriginSince: b.OriginSince, Origin: b.Origin, SandboxUntil: b.SandboxUntil, Peg: packPeg(b.Peg), Bids: asLevels(b.Bids), Asks: asLevels(b.Asks)}
	if _, ok := knownOrigin(b.Origin); !ok {
		return false, market.ErrInvalid
	}
	if _, err = levels.peg(); err != nil {
		return false, err
	}
	data, _ := json.Marshal(levels)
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
	peg, e3 := levels.peg()
	public, known := knownOrigin(levels.Origin)
	if e1 != nil || e2 != nil || e3 != nil || !known {
		return market.Snapshot{}, market.ErrInvalid
	}
	if levels.OriginSince < 0 || levels.OriginSince > r.SequenceNo || levels.OriginSince > 0 && (!public || levels.Origin == "testnet") {
		return market.Snapshot{}, market.ErrInvalid
	}
	if public {
		p.TTL = min(p.TTL, market.BookTTL)
	}
	book := market.Snapshot{OriginSince: levels.OriginSince, Origin: levels.Origin, SandboxUntil: levels.SandboxUntil, Peg: peg, Source: k, PolicyRevision: r.Revision, Session: r.Generation, Version: r.SequenceNo, At: time.UnixMicro(r.CapturedUs).UTC(), Bids: bids, Asks: asks}
	book.ValidUntil = p.Deadline(book.At)
	return book, book.Validate(p, time.UnixMicro(r.OpenedUs), time.UnixMicro(r.DbTime))
}
