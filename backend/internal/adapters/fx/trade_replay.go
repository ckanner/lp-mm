package fx

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/broker"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

type TradeStore interface {
	OpenBroker(context.Context, broker.Account) (broker.Outbound, error)
	AcquireBroker(context.Context, broker.Session, broker.Request) (hedge.Permit, broker.Outbound, error)
	CheckBrokerWrite(context.Context, hedge.Control, string, hedge.Permit) error
	LookupBroker(context.Context, broker.Session, string) (broker.Outbound, error)
	ReceiveBroker(context.Context, broker.Inbound) (broker.Outbound, error)
}

// TradeReplay is a bounded, synchronous certification harness. No host,
// credentials, background resend worker or production fallback is accepted.
type TradeReplay struct {
	Port       uint16
	Timeout    time.Duration
	Dictionary *Trading44
	dial       func(context.Context, string, string) (net.Conn, error)
}

type Link struct {
	session broker.Session
	cfg     TradeReplay
	db      TradeStore
	conn    net.Conn
	reader  *bufio.Reader
	busy    sync.Mutex
	closed  atomic.Bool
}

func (r TradeReplay) Connect(ctx context.Context, db TradeStore, a broker.Account) (*Link, error) {
	if db == nil || !a.Valid() || r.Port == 0 || r.Timeout <= 0 || r.Timeout > time.Minute || r.Dictionary == nil || r.Dictionary.dictionary == nil {
		return nil, venue.ErrInvalid
	}
	dial := r.dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: r.Timeout}).DialContext
	}
	c, err := dial(ctx, "tcp4", fmt.Sprintf("127.0.0.1:%d", r.Port))
	if err != nil {
		return nil, err
	}
	frame, err := db.OpenBroker(ctx, a)
	if err != nil || frame.Account != a {
		_ = c.Close()
		return nil, errors.Join(venue.ErrUnavailable, err)
	}
	l := &Link{session: frame.Session, cfg: r, db: db, conn: c, reader: bufio.NewReader(c)}
	if err = l.write(ctx, broker.Admin, frame); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

func (l *Link) Close() { l.closed.Store(true); _ = l.conn.Close() }

// A serial peer sees exactly one committed sequence at a time. The caller
// drives replay explicitly; a concurrent request cannot wait in a send queue.
func (l *Link) enter() bool { return l != nil && !l.closed.Load() && l.busy.TryLock() }

func (l *Link) window(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	end := time.Now().Add(l.cfg.Timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(end) {
		end = d
	}
	return l.conn.SetDeadline(end)
}

func (l *Link) write(ctx context.Context, kind string, p broker.Outbound) error {
	if p.Session != l.session || p.Kind != kind {
		return ErrProtocol
	}
	raw, err := l.cfg.Dictionary.encode(p)
	if err != nil {
		return err
	}
	if err = l.window(ctx); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, l.Close)
	defer stop()
	n, err := l.conn.Write(raw)
	if err == nil && n != len(raw) {
		return io.ErrShortWrite
	}
	return err
}

// Submit records no synthetic acknowledgement. Success here only proves a
// complete local write. A subsequent Read must book the execution report.
func (l *Link) Submit(ctx context.Context, g *hedge.Gate, r broker.Request) error {
	if g == nil || !l.enter() {
		return venue.ErrUnavailable
	}
	defer l.busy.Unlock()
	var frame broker.Outbound
	claim := func(ctx context.Context, _ hedge.Intent) (hedge.Permit, error) {
		p, x, err := l.db.AcquireBroker(ctx, l.session, r)
		frame = x
		return p, err
	}
	// FIX acknowledgement is asynchronous. Use the same pre-claim and final
	// revocation gates as REST, but no request/response Sender implementation.
	d := g.Bind(l.db.CheckBrokerWrite, claim, nil, time.Now)
	p, err := d.Claim(ctx, r.Intent)
	if err != nil {
		return err
	}
	if p.OrderID <= 0 || p.Intent != r.Intent || p.Order != frame.Order || p.Order.Key.ClientID != r.Intent.ClientID() || p.RouteRevision != r.Revision {
		l.Close()
		return venue.ErrUnknown
	}
	write, leave, err := d.Enter(ctx, p)
	if err != nil {
		l.Close()
		return errors.Join(venue.ErrUnknown, err)
	}
	defer leave()
	if err = l.write(write, broker.Submit, frame); err != nil {
		l.Close()
		return errors.Join(venue.ErrUnknown, err)
	}
	return nil
}

func (l *Link) Lookup(ctx context.Context, clientID string) error {
	if !l.enter() {
		return venue.ErrUnavailable
	}
	defer l.busy.Unlock()
	p, err := l.db.LookupBroker(ctx, l.session, clientID)
	if err != nil {
		return err
	}
	if p.Order.Key.ClientID != clientID {
		l.Close()
		return ErrProtocol
	}
	if err = l.write(ctx, broker.Status, p); err != nil {
		l.Close()
	}
	return err
}

// Read consumes exactly one broker frame. Only a persisted sequence gap
// can cause an outgoing ResendRequest; peer requests to replay D are rejected.
func (l *Link) Read(ctx context.Context) (err error) {
	if !l.enter() {
		return venue.ErrUnavailable
	}
	defer l.busy.Unlock()
	defer func() {
		if err != nil {
			l.Close()
		}
	}()
	if err = l.window(ctx); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, l.Close)
	defer stop()
	raw, err := readFrame(l.reader)
	if err != nil {
		return errors.Join(err, ctx.Err())
	}
	e, err := l.cfg.Dictionary.decode(l.session, raw)
	if err != nil {
		return err
	}
	p, err := l.db.ReceiveBroker(ctx, e)
	if err != nil {
		return err
	}
	if p.Kind != "" {
		return l.write(ctx, broker.Resend, p)
	}
	return nil
}
