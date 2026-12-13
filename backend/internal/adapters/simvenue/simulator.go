// Package simvenue implements one deterministic, in-memory counterparty for
// local replays. It has no network, credential or production fallback path.
package simvenue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

type Mode uint8

const (
	Match Mode = iota
	Reject
	PartialDisconnect // Pause one IOC at 40%. Complete or cancel before sending another.
	LostReply         // Execute the IOC, then lose the reply.
)

var ErrTerminal = errors.New("simulated order is terminal")

type Config struct {
	Seed                      uint64
	Start                     time.Time
	Venue, Account            string
	Book                      venue.Book
	BaseBalance, QuoteBalance amount.Decimal
	// FillStep optionally binds orders, depth and partial fills to the
	// same lot size. Zero preserves arbitrary-precision replay fixtures.
	FillStep     amount.Decimal
	Mode         Mode
	EmptyLookups int // Hide a received order from this many initial queries.
	// Now opts into a continuous local venue. Use time.Now for wall time or
	// nil for replay. Called under the venue lock, it must not reenter.
	Now func() time.Time
}

// Fixture returns a fresh, zero-fee BTC/USDT book with two levels per side.
// The seed namespaces exchange IDs. Each recorded event advances time by 1ms.
func Fixture(seed uint64) Config {
	n := func(text string) amount.Decimal { return exact(amount.Parse(text, amount.MaxScale)) }
	return Config{
		Seed: seed, Start: time.Date(2026, 12, 12, 13, 0, 0, 0, time.UTC), Venue: "sim", Account: "sandbox",
		Book: venue.Book{Pair: "BTC/USDT",
			Bids: []venue.Level{{Price: n("69999"), Quantity: n("2")}, {Price: n("69998"), Quantity: n("3")}},
			Asks: []venue.Level{{Price: n("70000"), Quantity: n("2")}, {Price: n("70001"), Quantity: n("3")}},
		},
		BaseBalance: n("10"), QuoteBalance: n("1000000"),
	}
}

// Stats separates SendOnce calls from actual wire writes, including explicit
// venue rejections. FillQueries counts requests, never the number of trades.
type Stats struct {
	Sends, Writes, Lookups, Cancels, FillQueries, Depths int
}

// Event contains only value fields, with exact numeric text for JSON export.
// Fill and redelivery records share a trade ID, but differ in trace sequence.
type Event struct {
	Seed, Sequence                     uint64
	At                                 time.Time
	Kind                               string
	Key                                venue.Key
	OrderID, TradeID                   string
	State                              venue.State
	Side                               venue.Side
	Quantity, Limit, Filled            string
	Price, FillQuantity, Fee, FeeAsset string
	Reason                             string
}

type record struct {
	evidence venue.Evidence
	fills    []venue.Fill
	hidden   int
}

type Simulator struct {
	mu          sync.Mutex
	cfg         Config
	online      bool
	orders      map[venue.Key]*record
	paused      *record
	base, quote venue.Balance
	stats       Stats
	events      []Event
	lastWrite   Event
}

func New(cfg Config) (*Simulator, error) {
	if cfg.Now != nil {
		cfg.Start = cfg.Start.UTC().Truncate(time.Microsecond)
	}
	base, quote, ok := strings.Cut(cfg.Book.Pair, "/")
	bids, asks := cfg.Book.Bids, cfg.Book.Asks
	validPair := ok && base != "" && quote != "" && base != quote && !strings.Contains(quote, "/")
	if !validPair || cfg.Account == "" || cfg.Venue == "" || cfg.Start.IsZero() ||
		cfg.Mode > LostReply || cfg.EmptyLookups < 0 || !valid(cfg.BaseBalance) || !valid(cfg.QuoteBalance) ||
		!valid(cfg.FillStep) || !levels(bids, -1, cfg.FillStep) || !levels(asks, 1, cfg.FillStep) || bids[0].Price.Cmp(asks[0].Price) >= 0 {
		return nil, venue.ErrInvalid
	}
	cfg.Book.Bids, cfg.Book.Asks = slices.Clone(bids), slices.Clone(asks)
	cfg.Book.Session, cfg.Book.Version, cfg.Book.At = 1, 1, cfg.Start
	s := &Simulator{
		cfg: cfg, online: true, orders: make(map[venue.Key]*record),
		base:  venue.Balance{Asset: base, Available: cfg.BaseBalance},
		quote: venue.Balance{Asset: quote, Available: cfg.QuoteBalance},
	}
	s.cfg.Book.At = s.snapshot("BOOK")
	return s, nil
}

func valid(x amount.Decimal) bool {
	_, err := amount.Parse(x.String(), amount.MaxScale)
	return err == nil
}

func onGrid(q, step amount.Decimal) bool {
	if step.Sign() == 0 {
		return true
	}
	_, err := q.Div(step, 0, amount.Exact)
	return err == nil
}

func levels(rows []venue.Level, direction int, step amount.Decimal) bool {
	if len(rows) == 0 {
		return false
	}
	for i, row := range rows {
		if row.Price.Sign() <= 0 || row.Quantity.Sign() <= 0 || !valid(row.Price) || !valid(row.Quantity) || !onGrid(row.Quantity, step) ||
			(i > 0 && row.Price.Cmp(rows[i-1].Price) != direction) {
			return false
		}
	}
	return true
}

// A live venue samples the clock once per recorded event. Start bounds the
// first sample. A zero, repeated or regressing sample advances logical time
// by one microsecond. This orders evidence but does not authorize a write.
func (s *Simulator) nextTime() time.Time {
	n := len(s.events)
	if s.cfg.Now == nil {
		return s.cfg.Start.Add(time.Duration(n) * time.Millisecond)
	}
	floor := s.cfg.Start
	if n > 0 {
		floor = s.events[n-1].At.Add(time.Microsecond)
	}
	at := s.cfg.Now().UTC().Truncate(time.Microsecond)
	if at.IsZero() || at.Before(floor) {
		return floor
	}
	return at
}

// LastWrite returns a copy of the latest simulated wire event, or the
// zero event before any write. It never advances the local venue clock.
func (s *Simulator) LastWrite() Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastWrite
}

func (s *Simulator) emit(e Event) time.Time {
	return s.emitAt(e, s.nextTime())
}

func (s *Simulator) emitAt(e Event, at time.Time) time.Time {
	e.Seed = s.cfg.Seed
	e.Sequence = uint64(len(s.events)) + 1
	e.At = at
	s.events = append(s.events, e)
	return e.At
}

func (s *Simulator) snapshot(kind string) time.Time {
	b := s.cfg.Book
	return s.emit(Event{Kind: kind, Key: venue.Key{Venue: s.cfg.Venue, Account: s.cfg.Account, Pair: b.Pair},
		Reason: fmt.Sprintf("session=%d version=%d bids=%v asks=%v", b.Session, b.Version, b.Bids, b.Asks)})
}

func event(kind string, e venue.Evidence) Event {
	return Event{Kind: kind, Key: e.Order.Key, OrderID: e.OrderID, State: e.State, Side: e.Order.Side,
		Quantity: e.Order.Quantity.String(), Limit: e.Order.Limit.String(), Filled: e.Filled.String(), Reason: e.Reason}
}

func (s *Simulator) report(kind string, e venue.Evidence, f venue.Fill) time.Time {
	entry := event(kind, e)
	entry.TradeID, entry.Price, entry.FillQuantity = f.TradeID, f.Price.String(), f.Quantity.String()
	entry.Fee, entry.FeeAsset = f.Fee.String(), f.FeeAsset
	return s.emit(entry)
}

func (s *Simulator) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats
}

// Trace returns a detached, ordered copy. Calling it never advances the clock.
func (s *Simulator) Trace() []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

func (s *Simulator) available(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !s.online {
		return venue.ErrUnavailable
	}
	return nil
}

func (s *Simulator) Depth(ctx context.Context, pair string) (venue.Book, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stats.Depths++
	if err := s.available(ctx); err != nil {
		return venue.Book{}, err
	}
	b := s.cfg.Book
	if pair != b.Pair {
		return venue.Book{}, venue.ErrInvalid
	}
	s.snapshot("DEPTH")
	b.Bids, b.Asks = slices.Clone(b.Bids), slices.Clone(b.Asks)
	return b, nil
}

func (s *Simulator) Balances(ctx context.Context) ([]venue.Balance, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.available(ctx); err != nil {
		return nil, err
	}
	s.emit(Event{Kind: "BALANCES", Reason: fmt.Sprintf("%v %v", s.base, s.quote)})
	return []venue.Balance{s.base, s.quote}, nil
}

// Reconnect advances only the data session. It never resubmits orders.
func (s *Simulator) Reconnect() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.online = true
	s.cfg.Book.Session++
	s.cfg.Book.Version = 1
	s.cfg.Book.At = s.emit(Event{Kind: "RECONNECT"})
	s.snapshot("BOOK")
}

func (s *Simulator) Lookup(ctx context.Context, k venue.Key) (venue.Evidence, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stats.Lookups++
	unknown := venue.Evidence{Order: venue.Order{Key: k}}
	if err := s.available(ctx); err != nil {
		return unknown, err
	}
	r := s.orders[k]
	if r == nil || r.hidden > 0 {
		if r != nil {
			r.hidden--
		}
		s.emit(event("EMPTY", unknown))
		return unknown, nil
	}
	s.emit(event("LOOKUP", r.evidence))
	return r.evidence, nil
}

func (s *Simulator) Fills(ctx context.Context, k venue.Key) ([]venue.Fill, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stats.FillQueries++
	if err := s.available(ctx); err != nil {
		return nil, err
	}
	r := s.orders[k]
	if r == nil || r.hidden > 0 {
		return nil, venue.ErrUnknown
	}
	s.emit(event("FILLS", r.evidence))
	return slices.Clone(r.fills), nil
}

// Redeliver injects a late copy of an earlier trade, including its original
// timestamp. It changes neither the account nor authoritative trade history.
func (s *Simulator) Redeliver(k venue.Key, tradeID string) (venue.Fill, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.orders[k]; r != nil {
		for _, f := range r.fills {
			if f.TradeID == tradeID {
				s.report("DUPLICATE", r.evidence, f)
				return f, nil
			}
		}
	}
	return venue.Fill{}, venue.ErrUnknown
}
