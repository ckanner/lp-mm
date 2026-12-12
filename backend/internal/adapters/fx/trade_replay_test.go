package fx

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/broker"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

type tradeConn struct {
	net.Conn
	input       *bytes.Reader
	writes      []string
	short, done bool
}

func (c *tradeConn) SetDeadline(time.Time) error { return nil }
func (c *tradeConn) Close() error                { c.done = true; return nil }
func (c *tradeConn) Read(p []byte) (int, error)  { return c.input.Read(p) }
func (c *tradeConn) Write(p []byte) (int, error) {
	c.writes = append(c.writes, string(p))
	if c.short {
		return len(p) - 1, nil
	}
	return len(p), nil
}

type tradeDB struct {
	hedge.ControlStore
	order   venue.Order
	failure string
}

func (m *tradeDB) ExecutionState(context.Context, string) (hedge.Control, error) {
	return hedge.Control{Entity: "issuer", Writer: "writer", ID: "start", Revision: 1, ChangedAt: time.Unix(2, 0)}, nil
}
func (m *tradeDB) OpenBroker(context.Context, broker.Account) (broker.Outbound, error) {
	if m.failure == "open" {
		return broker.Outbound{}, io.EOF
	}
	p := broker.Outbound{Session: replaySession, Kind: broker.Admin, Sequence: 1, SentAt: clock}
	if m.failure == "seq" {
		p.Sequence = 0
	}
	return p, nil
}
func (m *tradeDB) CheckBrokerWrite(_ context.Context, _ hedge.Control, _ string, p hedge.Permit) error {
	if p.OrderID > 0 && m.failure == "write" {
		return io.EOF
	}
	return nil
}
func (m *tradeDB) AcquireBroker(_ context.Context, s broker.Session, r broker.Request) (hedge.Permit, broker.Outbound, error) {
	if m.failure == "claim" {
		return hedge.Permit{}, broker.Outbound{}, io.EOF
	}
	o := m.order
	o.Key.ClientID = r.Intent.ClientID()
	p := hedge.Permit{Intent: r.Intent, Order: o, OrderID: 9, RouteRevision: r.Revision, Claimed: time.Now(), Deadline: time.Now().Add(time.Second)}
	if m.failure == "wrong" {
		p.OrderID = 0
	}
	return p, broker.Outbound{Session: s, Kind: broker.Submit, Sequence: 2, Order: o, SentAt: clock}, nil
}
func (m *tradeDB) LookupBroker(_ context.Context, s broker.Session, _ string) (broker.Outbound, error) {
	if m.failure == "lookup" {
		return broker.Outbound{}, io.EOF
	}
	return broker.Outbound{Session: s, Kind: broker.Status, Sequence: 3, Order: m.order, SentAt: clock}, nil
}
func (m *tradeDB) ReceiveBroker(_ context.Context, e broker.Inbound) (broker.Outbound, error) {
	if m.failure == "resend" {
		return broker.Outbound{Session: e.Session, Kind: broker.Resend, First: 1, Last: 2, SentAt: clock, Sequence: 4}, nil
	}
	if m.failure == "receive" {
		return broker.Outbound{}, io.EOF
	}
	if m.failure == "submit" {
		return broker.Outbound{Session: e.Session, Kind: broker.Submit}, nil
	}
	return broker.Outbound{}, nil
}
func tradeReplay(t *testing.T, frame []byte, fail string) (TradeReplay, *tradeDB, *tradeConn) {
	t.Helper()
	d := tradeDictionary(t)
	e, err := d.decode(replaySession, wire("8", 2, reportBody))
	if err != nil {
		t.Fatal(err)
	}
	c := &tradeConn{input: bytes.NewReader(frame)}
	m := &tradeDB{order: e.Report.Order, failure: fail}
	r := TradeReplay{Port: 9978, Timeout: time.Second, Dictionary: d, dial: func(_ context.Context, n, a string) (net.Conn, error) {
		if n != "tcp4" || a != "127.0.0.1:9978" {
			t.Fatal(n, a)
		}
		return c, nil
	}}
	return r, m, c
}
func TestBrokerTransport(t *testing.T) {
	ctx := t.Context()
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	check := func(got, want error) {
		t.Helper()
		if !errors.Is(got, want) {
			t.Fatal(got, want)
		}
	}
	a := replaySession.Account
	if _, err := (TradeReplay{}).Connect(ctx, nil, a); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	trial, m, _ := tradeReplay(t, nil, "")
	trial.dial = nil
	_, err := trial.Connect(canceled, m, a)
	check(err, context.Canceled)
	for _, fail := range []string{"open", "seq", "short", "canceled"} {
		trial, m, c := tradeReplay(t, nil, fail)
		run := ctx
		if fail == "canceled" {
			run = canceled
		}
		c.short = fail == "short"
		if _, err := trial.Connect(run, m, a); err == nil || !c.done {
			t.Fatal(fail, err)
		}
	}
	for _, tc := range []struct {
		fail string
		want error
	}{
		{"", nil}, {"claim", io.EOF}, {"wrong", venue.ErrUnknown}, {"write", venue.ErrUnknown}, {"short", io.ErrShortWrite},
	} {
		trial, m, c := tradeReplay(t, nil, tc.fail)
		l, err := trial.Connect(ctx, m, a)
		check(err, nil)
		g := hedge.NewGate(a.Entity, "node", "writer")
		check(g.Sync(ctx, m), nil)
		r := broker.Request{Intent: hedge.Intent{Key: risk.Key{Entity: a.Entity, Instrument: a.Pair}, Trigger: "trigger"}, Revision: 1}
		c.short = tc.fail == "short"
		check(l.Submit(ctx, g, r), tc.want)
		if tc.want == nil && (len(c.writes) != 2 || !strings.Contains(c.writes[1], "35=D\x01")) {
			t.Fatal(tc)
		}
		l.Close()
		check(l.Submit(ctx, g, r), venue.ErrUnavailable)
		check(l.Lookup(ctx, "LP-A"), venue.ErrUnavailable)
		check(l.Read(ctx), venue.ErrUnavailable)
	}
	for _, tc := range []struct {
		fail string
		want error
	}{
		{"", nil}, {"lookup", io.EOF}, {"other", ErrProtocol}, {"short", io.ErrShortWrite},
	} {
		trial, m, c := tradeReplay(t, nil, tc.fail)
		l, err := trial.Connect(ctx, m, a)
		check(err, nil)
		c.short = tc.fail == "short"
		id := "LP-A"
		if tc.fail == "other" {
			id = "other"
		}
		check(l.Lookup(ctx, id), tc.want)
		if tc.want == nil && !strings.Contains(c.writes[1], "35=H\x01") {
			t.Fatal(tc)
		}
		l.Close()
	}
	for _, tc := range []struct {
		fail string
		want error
	}{
		{"", nil}, {"malformed", ErrProtocol}, {"closed", ErrProtocol}, {"canceled", context.Canceled},
		{"resend", nil}, {"receive", io.EOF}, {"submit", ErrProtocol},
	} {
		run := ctx
		raw := wire("A", 3, logon)
		if tc.fail == "canceled" {
			run = canceled
		}
		if tc.fail == "closed" {
			raw = nil
		}
		if tc.fail == "malformed" {
			raw = wire("A", 3, "98=2|108=1|")
		}
		trial, m, c := tradeReplay(t, raw, tc.fail)
		l, err := trial.Connect(ctx, m, a)
		check(err, nil)
		check(l.Read(run), tc.want)
		if tc.want != nil && !c.done || tc.fail == "submit" && len(c.writes) > 1 || tc.fail == "resend" && !strings.Contains(c.writes[1], "35=2\x01") {
			t.Fatal(tc)
		}
		l.Close()
	}
}
