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
	Mode                      Mode
	EmptyLookups              int // Hide a received order from this many initial queries.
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
}

func New(cfg Config) (*Simulator, error) {
	base, quote, ok := strings.Cut(cfg.Book.Pair, "/")
	bids, asks := cfg.Book.Bids, cfg.Book.Asks
	validPair := ok && base != "" && quote != "" && base != quote && !strings.Contains(quote, "/")
	if !validPair || cfg.Account == "" || cfg.Venue == "" || cfg.Start.IsZero() ||
		cfg.Mode > LostReply || cfg.EmptyLookups < 0 || !valid(cfg.BaseBalance) || !valid(cfg.QuoteBalance) ||
		!levels(bids, -1) || !levels(asks, 1) || bids[0].Price.Cmp(asks[0].Price) >= 0 {
		return nil, venue.ErrInvalid
	}
	cfg.Book.Bids, cfg.Book.Asks = slices.Clone(bids), slices.Clone(asks)
	cfg.Book.Session, cfg.Book.Version, cfg.Book.At = 1, 1, cfg.Start
	s := &Simulator{
		cfg: cfg, online: true, orders: make(map[venue.Key]*record),
		base:  venue.Balance{Asset: base, Available: cfg.BaseBalance},
		quote: venue.Balance{Asset: quote, Available: cfg.QuoteBalance},
	}
	s.snapshot("BOOK")
	return s, nil
}

func valid(x amount.Decimal) bool {
	_, err := amount.Parse(x.String(), amount.MaxScale)
	return err == nil
}

func levels(rows []venue.Level, direction int) bool {
	if len(rows) == 0 {
		return false
	}
	for i, row := range rows {
		if row.Price.Sign() <= 0 || row.Quantity.Sign() <= 0 || !valid(row.Price) || !valid(row.Quantity) ||
			(i > 0 && row.Price.Cmp(rows[i-1].Price) != direction) {
			return false
		}
	}
	return true
}

func (s *Simulator) emit(e Event) time.Time {
	e.Seed = s.cfg.Seed
	e.Sequence = uint64(len(s.events)) + 1
	e.At = s.cfg.Start.Add(time.Duration(len(s.events)) * time.Millisecond)
	s.events = append(s.events, e)
	return e.At
}

func (s *Simulator) snapshot(kind string) {
	b := s.cfg.Book
	s.emit(Event{Kind: kind, Key: venue.Key{Venue: s.cfg.Venue, Account: s.cfg.Account, Pair: b.Pair},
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
