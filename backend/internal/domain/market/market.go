// Package market validates complete, bounded order books. A version jump on
// this feed is valid. Incremental feeds require a separate continuity protocol.
package market

import (
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
)

var (
	ErrInvalid     = errors.New("invalid feed or snapshot")
	ErrUnavailable = errors.New("market source unavailable")
	ErrStale       = errors.New("stale or unconfirmed session")
	ErrDepth       = errors.New("insufficient displayed depth")
	venueName      = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$")
	symbol         = regexp.MustCompile("^[A-Z][A-Z0-9]{1,11}/[A-Z][A-Z0-9]{1,11}$")
)

// SyntheticOrigin names every simulated book: loopback replays and the fixed
// book of a test installation. It is empty in every release, so such a book has
// no origin and storage refuses it. scripts/local_demo.py sets it at link time,
// and deploy/release.py refuses a binary which carries it.
var SyntheticOrigin string

type Source struct{ Venue, Pair string }

func (s Source) Valid() bool {
	base, quote, _ := strings.Cut(s.Pair, "/")
	return venueName.MatchString(s.Venue) && symbol.MatchString(s.Pair) && base != quote
}

// Policy is stored alongside its audit version. The zero value is a withdrawal.
// Time windows come from the approved per-source calendar, not the workstation.
type Policy struct {
	Enabled   bool
	TTL       time.Duration
	MaxLevels int
	Hours     catalog.Calendar
	Pauses    []catalog.Window
}

func (p Policy) Valid() bool {
	if !p.Enabled {
		return p.TTL == 0 && p.MaxLevels == 0 && !p.Hours.Always && len(p.Hours.Sessions) == 0 && len(p.Pauses) == 0
	}
	return p.TTL >= time.Microsecond && p.TTL%time.Microsecond == 0 && p.MaxLevels > 0 && p.MaxLevels <= 1000 &&
		p.Hours.Valid() && (len(p.Pauses) == 0 || (catalog.Calendar{Sessions: p.Pauses}).Valid())
}

// Open requires one uninterrupted authorized interval. A fresh feed session
// must be opened after any pause, even a pause shorter than the quote TTL.
func (p Policy) Open(start, now time.Time) bool {
	if !p.Enabled || !p.Valid() || start.After(now) || !p.Hours.Open(start) || !p.Hours.Open(now) {
		return false
	}
	for _, w := range p.Pauses {
		if w.Start <= now.UnixMicro() && start.UnixMicro() < w.End {
			return false
		}
	}
	if p.Hours.Always {
		return true
	}
	for _, w := range p.Hours.Sessions {
		if w.Start <= start.UnixMicro() && now.UnixMicro() < w.End {
			return true
		}
	}
	return false
}

// Deadline is exclusive. It follows policy boundaries even when a scheduled
// pause is shorter than the normal price lifetime.
func (p Policy) Deadline(at time.Time) time.Time {
	if !p.Open(at, at) {
		return time.Time{}
	}
	until := at.Add(p.TTL)
	for _, w := range p.Hours.Sessions {
		if w.End > at.UnixMicro() && w.End <= until.UnixMicro() {
			until = time.UnixMicro(w.End).UTC()
		}
	}
	for _, w := range p.Pauses {
		if w.Start > at.UnixMicro() && w.Start <= until.UnixMicro() {
			until = time.UnixMicro(w.Start).UTC()
		}
	}
	return until
}

type Level struct{ Price, Quantity amount.Decimal }

// PegTTL bounds an observed USDT/USD range from its oldest contributing image.
const PegTTL = 5 * time.Second

// BookTTL is how long a public or sandbox book may be used. Its policy can
// shorten this but never extend it.
const BookTTL = 5 * time.Second

// StableDollar is the pair of that range, and of a position in the coin itself.
const StableDollar = "USDT/USD"

// Peg is the USDT/USD range observed next to a book: the lowest bid and the
// highest ask over the usable public sources. The zero value means that no
// source was usable or that they disagreed. Nothing replaces it with one.
type Peg struct {
	Bid, Ask  amount.Decimal
	At, Until time.Time
	Version   int64
	Sources   string
}

func (p Peg) Valid() bool {
	return p.Bid.Sign() > 0 && p.Ask.Cmp(p.Bid) >= 0 && p.At.UnixMicro() > 0 && p.Until.After(p.At) && p.Version > 0 && p.Sources != ""
}

type Snapshot struct {
	// Origin travels with the actual levels. A reader refuses an empty one.
	// OriginSince is the first version in this uninterrupted route (zero for single-source).
	OriginSince  int64
	Origin       string
	SandboxUntil int64
	Source
	PolicyRevision, Session, Version int64
	At, ValidUntil                   time.Time
	Bids, Asks                       []Level
	Peg                              Peg
}

func levels(rows []Level, direction, limit int) bool {
	if len(rows) == 0 || len(rows) > limit {
		return false
	}
	for i, row := range rows {
		if _, err := amount.ParsePositive(row.Price.String(), amount.MaxScale); err != nil {
			return false
		}
		if _, err := amount.ParsePositive(row.Quantity.String(), amount.MaxScale); err != nil {
			return false
		}
		if i != 0 && row.Price.Cmp(rows[i-1].Price) != direction {
			return false
		}
	}
	return true
}

func (s Snapshot) Complete(limit int) bool {
	return s.Valid() && s.Session > 0 && s.Version > 0 && levels(s.Bids, -1, limit) && levels(s.Asks, 1, limit) &&
		s.Bids[0].Price.Cmp(s.Asks[0].Price) < 0
}

func (s Snapshot) Validate(p Policy, opened, now time.Time) error {
	if !p.Open(opened, now) {
		return ErrUnavailable
	}
	if !s.Complete(p.MaxLevels) {
		return ErrInvalid
	}
	if s.At.Before(opened) || s.At.After(now) || now.Sub(s.At) >= p.TTL {
		return ErrStale
	}
	return nil
}

// Covers is a source filter, not a price calculation. A buyer consumes asks,
// a seller consumes bids. T09 computes the executable cost across all levels.
func (s Snapshot) Covers(side string, quantity amount.Decimal) bool {
	if quantity.Sign() <= 0 {
		return false
	}
	rows := s.Asks
	if side == "SELL" {
		rows = s.Bids
	} else if side != "BUY" {
		return false
	}
	for _, level := range rows {
		if level.Quantity.Cmp(quantity) >= 0 {
			return true
		}
		remaining, err := quantity.Sub(level.Quantity)
		if err != nil {
			return false
		}
		quantity = remaining
	}
	return false
}
