package hedge

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

type gateSource struct {
	state           Control
	readErr, ackErr error
	confirmed       int
}

func (s *gateSource) ExecutionState(context.Context, string) (Control, error) {
	return s.state, s.readErr
}
func (s *gateSource) AckHalt(_ context.Context, c Control, node, writer string) error {
	if c != s.state || !c.Halted || node != "node" || writer != "session" {
		return venue.ErrConflict
	}
	s.confirmed++
	return s.ackErr
}

func TestGateAdmission(t *testing.T) {
	at := time.Now().UTC()
	ctx := t.Context()
	running := Control{Entity: intent.Entity, ID: "start", Writer: "session", Revision: 1, ChangedAt: at}
	p, err := Pick(intent, decision("0.2", "101"), n("0.01"), []Offer{fixture("demo")})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                  string
		calls, claims, writes int
		want                  error
	}{
		{"startup", 0, 0, 0, venue.ErrUnavailable}, {"epoch", 0, 0, 0, venue.ErrUnavailable},
		{"revoke", 0, 0, 0, venue.ErrUnavailable}, {"rejected", 1, 0, 0, io.EOF},
		{"stopped", 1, 0, 0, venue.ErrUnavailable}, {"after-claim", 1, 1, 0, venue.ErrUnknown},
		{"expired", 2, 1, 0, venue.ErrUnknown}, {"denied", 2, 1, 0, venue.ErrUnknown},
		{"revoked", 2, 1, 0, venue.ErrUnknown}, {"running", 2, 1, 1, nil}, {"draining", 2, 1, 1, venue.ErrUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls, claims, writes int
			g := NewGate(intent.Entity, "node", "session")
			source := &gateSource{state: running}
			syncNow := func() {
				if e := g.Sync(ctx, source); e != nil {
					t.Fatal(e)
				}
			}
			halt := func() {
				source.state = Control{Entity: intent.Entity, ID: "stop", Revision: 2, Halted: true, ChangedAt: at}
				syncNow()
			}
			if tc.name != "startup" {
				syncNow()
			}
			check := func(_ context.Context, c Control, node string, permit Permit) error {
				calls++
				if c != running || node != "node" || permit.Intent != intent || (calls == 1) != (permit.OrderID == 0) {
					t.Fatal(c, node, permit)
				}
				if tc.name == "rejected" || tc.name == "denied" && calls == 2 {
					return io.EOF
				}
				if tc.name == "stopped" || tc.name == "revoked" && calls == 2 {
					halt()
				}
				return nil
			}
			claim := func(context.Context, Intent) (Permit, error) {
				claims++
				if tc.name == "after-claim" {
					halt()
				}
				return Permit{Intent: intent, Order: p.Order, OrderID: 9, ControlID: 1, RouteRevision: 8, Claimed: at, Deadline: at.Add(time.Second)}, nil
			}
			sender := senderFunc(func(ctx context.Context, o venue.Order) (venue.Evidence, error) {
				writes++
				if tc.name == "draining" {
					halt()
					if ctx.Err() == nil || source.confirmed != 0 {
						t.Fatal("acknowledged before in-flight write drained")
					}
					return venue.Evidence{}, io.EOF
				}
				return venue.Evidence{Order: o, OrderID: "r", State: venue.Accepted, At: at}, nil
			})
			d := g.Bind(check, claim, sender, func() time.Time {
				if tc.name == "expired" {
					return at.Add(time.Second)
				}
				return at
			})
			switch tc.name {
			case "epoch":
				halt()
			case "revoke":
				g.Revoke()
			}
			_, e := d.Dispatch(ctx, intent)
			if !errors.Is(e, tc.want) || calls != tc.calls || claims != tc.claims || writes != tc.writes {
				t.Fatal(e, calls, claims, writes)
			}
			if source.state.Halted {
				syncNow()
				syncNow()
				if source.confirmed != 1 {
					t.Fatal(source.confirmed)
				}
			}
		})
	}
}
func TestGateSyncFailure(t *testing.T) {
	ctx := t.Context()
	g := NewGate(intent.Entity, "node", "session")
	if _, e := g.Bind(nil, nil, nil, nil).Dispatch(ctx, intent); !errors.Is(e, venue.ErrInvalid) {
		t.Fatal(e)
	}
	s := &gateSource{state: Control{Entity: intent.Entity, Revision: 4, Halted: true}, ackErr: io.EOF}
	if e := g.Sync(ctx, s); !errors.Is(e, io.EOF) {
		t.Fatal(e)
	}
	s.ackErr = nil
	if e := g.Sync(ctx, s); e != nil || s.confirmed != 2 {
		t.Fatal(e, s.confirmed)
	}
	s.state.Revision--
	if e := g.Sync(ctx, s); !errors.Is(e, venue.ErrConflict) {
		t.Fatal(e)
	}
	s.readErr = io.ErrUnexpectedEOF
	if e := g.Sync(ctx, s); !errors.Is(e, io.ErrUnexpectedEOF) {
		t.Fatal(e)
	}
}

type queuedSender struct {
	senderFunc
	deliver func(context.Context, WriteApproval, func()) (venue.Evidence, error)
}

func (s queuedSender) SendChecked(ctx context.Context, a WriteApproval, endWrite func()) (venue.Evidence, error) {
	return s.deliver(ctx, a, endWrite)
}

func TestGateAfterQuota(t *testing.T) {
	at := time.Now().UTC()
	source := &gateSource{state: Control{Entity: intent.Entity, ID: "start", Writer: "session", Revision: 1, ChangedAt: at}}
	gate := NewGate(intent.Entity, "node", "session")
	if err := gate.Sync(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	plan, err := Pick(intent, decision("0.2", "101"), n("0.01"), []Offer{fixture("demo")})
	if err != nil {
		t.Fatal(err)
	}
	p := Permit{Intent: intent, Order: plan.Order, OrderID: 9, ControlID: 1, RouteRevision: 8, Claimed: at, Deadline: at.Add(time.Second)}
	checks := 0
	s := queuedSender{senderFunc: func(context.Context, venue.Order) (venue.Evidence, error) {
		t.Fatal("bypassed final check")
		return venue.Evidence{}, nil
	},
		deliver: func(ctx context.Context, a WriteApproval, _ func()) (venue.Evidence, error) {
			checks++
			if _, ok := ctx.Deadline(); !ok || a.Permit != p || a.Node != "node" || a.Control != source.state {
				t.Fatal("wrong approval")
			}
			gate.Revoke()
			if ctx.Err() == nil {
				t.Fatal("cancellation did not reach queued sender")
			}
			return venue.Evidence{}, venue.ErrUnavailable
		}}
	d := gate.Bind(func(context.Context, Control, string, Permit) error { return nil }, func(context.Context, Intent) (Permit, error) { return p, nil }, s, func() time.Time { return at })
	got, err := d.Dispatch(t.Context(), intent)
	if checks != 1 || !errors.Is(err, venue.ErrUnknown) || got.State != venue.Unknown || got.Order != p.Order {
		t.Fatal(checks, got, err)
	}
}

func TestGateTransportEnd(t *testing.T) {
	at := time.Now().UTC()
	ctx := t.Context()
	source := &gateSource{state: Control{Entity: intent.Entity, ID: "running", Writer: "session", Revision: 1, ChangedAt: at}}
	gate := NewGate(intent.Entity, "node", "session")
	syncGate := func(want int) {
		t.Helper()
		if err := gate.Sync(ctx, source); err != nil || source.confirmed != want {
			t.Fatalf("ack count=%d, want %d, err=%v", source.confirmed, want, err)
		}
	}
	syncGate(0)
	plan, err := Pick(intent, decision("0.2", "101"), n("0.01"), []Offer{fixture("demo")})
	if err != nil {
		t.Fatal(err)
	}
	p := Permit{Intent: intent, Order: plan.Order, OrderID: 9, ControlID: 1, RouteRevision: 8, Claimed: at, Deadline: at.Add(time.Second)}
	releases := 0
	var dispatcher Dispatcher
	sender := queuedSender{deliver: func(write context.Context, _ WriteApproval, endWrite func()) (venue.Evidence, error) {
		if write.Err() != nil || releases != 0 {
			t.Fatal("released before transport")
		}
		source.state.Halted = true
		source.state.ID, source.state.Revision = "stop", 2
		// Cancellation alone is not a completed transport.
		syncGate(0)
		if write.Err() == nil || releases != 0 || endWrite == nil {
			t.Fatal("lost active writer")
		}
		endWrite()
		endWrite()
		// The transport is closed, even though the sender is still
		// accounting for a response and has not returned a result.
		syncGate(1)
		if releases != 1 {
			t.Fatal("wrong release count", releases)
		}
		if _, err := dispatcher.Dispatch(ctx, intent); !errors.Is(err, venue.ErrUnavailable) {
			t.Fatal("dispatch after halt", err)
		}
		return venue.Evidence{}, venue.ErrUnknown
	}}
	dispatcher = gate.Bind(func(context.Context, Control, string, Permit) error { return nil }, func(context.Context, Intent) (Permit, error) { return p, nil }, sender, func() time.Time { return at })
	enter := dispatcher.Enter
	dispatcher.Enter = func(c context.Context, v Permit) (context.Context, func(), error) {
		w, release, err := enter(c, v)
		return w, func() { releases++; release() }, err
	}
	got, err := dispatcher.Dispatch(ctx, intent)
	if !errors.Is(err, venue.ErrUnknown) || got.Order != p.Order || got.State != venue.Unknown || releases != 1 {
		t.Fatal(releases, got, err)
	}
	syncGate(1)
}

func TestGateClosedRefusal(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Microsecond)
	source := &gateSource{state: Control{Entity: intent.Entity, ID: "start", Writer: "session", Revision: 1, ChangedAt: at}}
	gate := NewGate(intent.Entity, "node", "session")
	if err := gate.Sync(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	plan, err := Pick(intent, decision("0.2", "101"), n("0.01"), []Offer{fixture("demo")})
	if err != nil {
		t.Fatal(err)
	}
	p := Permit{Intent: intent, Order: plan.Order, OrderID: 9, ControlID: 1, RouteRevision: plan.RouteRevision, Claimed: at, Deadline: at.Add(time.Second)}
	returned := false
	sender := queuedSender{deliver: func(ctx context.Context, _ WriteApproval, endWrite func()) (venue.Evidence, error) {
		if ctx.Err() != nil {
			t.Fatal("write already expired")
		}
		endWrite()
		returned = true
		return venue.DirectRefusal(p.Order, "MIN_NOTIONAL", at, [32]byte{1}), nil
	}}
	d := gate.Bind(func(context.Context, Control, string, Permit) error { return nil }, func(context.Context, Intent) (Permit, error) { return p, nil }, sender, func() time.Time { return at })
	d.Decline = func(context.Context, Permit, venue.Evidence) error {
		t.Fatal("refusal after transport completion must not release a hold")
		return nil
	}
	got, err := d.Dispatch(t.Context(), intent)
	if !returned || !errors.Is(err, venue.ErrUnknown) || got.State != venue.Unknown || got.Order != p.Order {
		t.Fatal(returned, got, err)
	}
}
