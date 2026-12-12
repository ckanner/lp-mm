package hedge

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func TestSynchronousRefusal(t *testing.T) {
	p, err := Pick(intent, decision("0.2", "101"), n("0.01"), []Offer{fixture("a")})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	c := Permit{Intent: intent, Order: p.Order, OrderID: 4, ControlID: 2, RouteRevision: p.RouteRevision, Claimed: now, Deadline: now.Add(time.Minute)}
	e := venue.DirectRefusal(p.Order, "MIN_NOTIONAL", now, [32]byte{1})
	if _, err := Declined(p, c, e); !errors.Is(err, venue.ErrConflict) {
		t.Fatal("standalone permit", err)
	}
	for _, bad := range []venue.Evidence{
		venue.DirectRefusal(p.Order, "MIN_NOTIONAL", c.Deadline, [32]byte{1}),
		venue.DirectRefusal(p.Order, "MIN_NOTIONAL", now, [32]byte{}),
		venue.DirectRefusal(p.Order, "DUPLICATE", now, [32]byte{1}),
	} {
		if _, err := Declined(p, c, bad); !errors.Is(err, venue.ErrConflict) {
			t.Fatal(bad)
		}
	}
	if _, err := spot.Reconcile(p.Order, e, nil); !errors.Is(err, venue.ErrConflict) {
		t.Fatal("query smuggled direct refusal")
	}
	r := Report{Intent: intent, Channel: Query, Actor: "reader", Reference: e.Proof(), Evidence: e}
	if got := Assess(p, Prior{}, r); got.Outcome != Alert {
		t.Fatal(got)
	}
	d := Dispatcher{
		Claim:  func(context.Context, Intent) (Permit, error) { return c, nil },
		Enter:  func(ctx context.Context, _ Permit) (context.Context, func(), error) { return ctx, func() {}, nil },
		Sender: senderFunc(func(context.Context, venue.Order) (venue.Evidence, error) { return e, nil }), Now: time.Now,
	}
	if got, err := d.Dispatch(t.Context(), intent); !errors.Is(err, venue.ErrUnknown) || got.State != venue.Unknown {
		t.Fatal(got, err)
	}
	var failure error
	var stale Permit
	d.Decline = func(_ context.Context, permit Permit, reply venue.Evidence) error {
		if permit.Order != c.Order || reply != e {
			t.Fatal(permit, reply)
		}
		if failure == nil {
			a, err := Declined(p, permit, reply)
			if err != nil || a.State != venue.Rejected || a.Remote != "" || len(a.Usage) != 1 || a.Usage[0].Held.Sign() != 0 {
				t.Fatal(a, err)
			}
			if _, err = Declined(p, permit, reply); !errors.Is(err, venue.ErrConflict) {
				t.Fatal("second use", err)
			}
		}
		stale = permit
		return failure
	}
	if got, err := d.Dispatch(t.Context(), intent); err != nil || got != e {
		t.Fatal(got, err)
	}
	failure = io.ErrUnexpectedEOF
	if got, err := d.Dispatch(t.Context(), intent); !errors.Is(err, venue.ErrUnknown) || !errors.Is(err, failure) || got.State != venue.Unknown {
		t.Fatal(got, err)
	}
	if _, err := Declined(p, stale, e); !errors.Is(err, venue.ErrConflict) {
		t.Fatal("late receipt", err)
	}
}
