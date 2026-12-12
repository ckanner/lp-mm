package fx

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/marketdata"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/fx"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

var ErrSequence = errors.New("FIX sequence or session mismatch")

// Repository cannot publish a bare market book: FIX receipts and market
// updates have a single commit point.
type Repository interface {
	OpenFeed(context.Context, market.Source) (int64, error)
	CloseFeed(context.Context, market.Source, int64) error
	LoadBook(context.Context, market.Source, int64) (market.Snapshot, error)
	BindFX(context.Context, fx.Binding, int64) (int64, error)
	RecordFX(context.Context, fx.Event) error
}

type boundFeed struct {
	Repository
	binding fx.Binding
}

func (f boundFeed) PublishBook(ctx context.Context, b market.Snapshot) error {
	return f.RecordFX(ctx, fx.Event{Binding: f.binding, Generation: b.Session, Sequence: b.Version,
		Next: b.Version + 1, Kind: fx.Snapshot, SentAt: b.At, Bids: b.Bids, Asks: b.Asks})
}

func venueLevels(rows []market.Level) []venue.Level {
	out := make([]venue.Level, len(rows))
	for i, x := range rows {
		out[i] = venue.Level(x)
	}
	return out
}

// Replay is receive-only. A caller deliberately reopens a local connection
// following a gap, timeout or disconnect. No fallback, outbound FIX messages
// or automatic sequence resets are available.
type Replay struct {
	Binding     fx.Binding
	Dictionary  *Dictionary
	Port        uint16
	ReadTimeout time.Duration
	dial        func(context.Context, string, string) (net.Conn, error)
}

// RunOnce closes and fences the feed on every exit, including a failed DB
// commit. Readers must call session.Current at use time and never cache a price.
func (r Replay) RunOnce(ctx context.Context, db Repository, observe func(*marketdata.Session, int64) error) (err error) {
	if !r.Binding.Valid() || r.Dictionary == nil || r.Dictionary.validator == nil || r.Port == 0 ||
		r.ReadTimeout <= 0 || r.ReadTimeout > time.Minute || db == nil || observe == nil {
		return market.ErrInvalid
	}
	s, err := marketdata.Open(ctx, boundFeed{Repository: db, binding: r.Binding}, r.Binding.Source)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.Close(ctx)) }()
	generation := int64(s.ID())
	next, err := db.BindFX(ctx, r.Binding, generation)
	if err != nil {
		return err
	}
	dial := r.dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: r.ReadTimeout}).DialContext
	}
	conn, err := dial(ctx, "tcp4", fmt.Sprintf("127.0.0.1:%d", r.Port))
	if err != nil {
		return err
	}
	closeConn := func() { _ = conn.Close() }
	defer closeConn()
	stop := context.AfterFunc(ctx, closeConn)
	defer stop()
	stream := bufio.NewReader(conn)
	state := cursor{next: next}
	for {
		if err = conn.SetReadDeadline(time.Now().Add(r.ReadTimeout)); err != nil {
			return err
		}
		raw, err := readFrame(stream)
		if err != nil {
			return errors.Join(err, ctx.Err())
		}
		e, err := r.Dictionary.Decode(r.Binding, generation, raw)
		if err != nil {
			return err
		}
		accept, err := state.advance(e)
		if err != nil {
			return err
		}
		if !accept {
			continue
		}
		if e.Kind == fx.Snapshot {
			book := venue.Book{Pair: e.Pair, Session: s.ID(), Version: uint64(e.Sequence), At: e.SentAt,
				Bids: venueLevels(e.Bids), Asks: venueLevels(e.Asks)}
			if err = s.Receive(ctx, book); err != nil {
				return err
			}
			if err = observe(s, e.Sequence); err != nil {
				return err
			}
			continue
		}
		if err = db.RecordFX(ctx, e); err != nil {
			return err
		}
		if e.Kind == fx.Logout {
			return nil
		}
	}
}

type cursor struct {
	next, gapUntil int64
	active         bool
	last           time.Time
}

// A high Logon is only an announcement. Require the very next frame to
// explicitly fill from our persisted cursor through that Logon. Only a new W
// can publish a price after that. This is not a trade recovery protocol.
func (c *cursor) advance(e fx.Event) (bool, error) {
	if e.SentAt.Before(c.last) {
		return false, ErrSequence
	}
	c.last = e.SentAt
	if !c.active && c.gapUntil == 0 && e.Kind == fx.Logon && e.Sequence > c.next {
		c.gapUntil = e.Next
		return false, nil
	}
	if e.Sequence != c.next {
		return false, ErrSequence
	}
	switch {
	case c.active:
		if e.Kind == fx.Logon || e.Kind == fx.GapFill {
			return false, ErrSequence
		}
	case c.gapUntil != 0:
		if e.Kind != fx.GapFill || e.Next != c.gapUntil {
			return false, ErrSequence
		}
	case e.Kind != fx.Logon:
		return false, ErrSequence
	}
	c.next, c.active = e.Next, true
	return true, nil
}
