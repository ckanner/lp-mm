package hedge

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

type senderFunc func(context.Context, venue.Order) (venue.Evidence, error)

func (s senderFunc) SendOnce(ctx context.Context, o venue.Order) (venue.Evidence, error) {
	return s(ctx, o)
}

func TestWriteBoundary(t *testing.T) {
	ctx := t.Context()
	if _, err := (Dispatcher{}).Dispatch(ctx, intent); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	p, err := Pick(intent, decision("0.2", "101"), n("0.01"), []Offer{fixture("a")})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name            string
		writes, release int
		want            error
	}{
		{"claimed", 1, 1, nil}, {"commit", 0, 0, io.ErrUnexpectedEOF}, {"mismatch", 0, 0, venue.ErrUnknown},
		{"halted", 0, 0, venue.ErrUnknown}, {"canceled", 0, 1, venue.ErrUnknown}, {"expired", 0, 1, venue.ErrUnknown},
		{"before", 0, 1, venue.ErrUnknown}, {"lost", 1, 1, venue.ErrUnknown}, {"foreign", 1, 1, venue.ErrUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var count, release, grants int
			d := Dispatcher{
				Claim: func(context.Context, Intent) (Permit, error) {
					grants++
					if tc.name == "commit" {
						return Permit{}, io.ErrUnexpectedEOF
					}
					permit := Permit{Intent: intent, Order: p.Order, OrderID: 8, ControlID: 9, RouteRevision: 7, Claimed: at, Deadline: at.Add(time.Second)}
					if tc.name == "mismatch" {
						permit.Order.Key.ClientID = "wrong"
					}
					return permit, nil
				},
				Enter: func(ctx context.Context, _ Permit) (context.Context, func(), error) {
					if tc.name == "halted" {
						return nil, nil, venue.ErrUnavailable
					}
					if tc.name == "canceled" {
						c, cancel := context.WithCancel(ctx)
						cancel()
						ctx = c
					}
					return ctx, func() { release++ }, nil
				},
				Now: func() time.Time {
					if tc.name == "expired" {
						return at.Add(time.Second)
					}
					if tc.name == "before" {
						return at.Add(-time.Microsecond)
					}
					return at
				},
				Sender: senderFunc(func(_ context.Context, o venue.Order) (venue.Evidence, error) {
					count++
					if tc.name == "lost" {
						return venue.Evidence{}, io.EOF
					}
					if tc.name == "foreign" {
						o.Key.Account = "wrong"
					}
					return venue.Evidence{Order: o, State: venue.Accepted, OrderID: "id-4", At: at}, nil
				}),
			}
			got, err := d.Dispatch(ctx, intent)
			if !errors.Is(err, tc.want) || count != tc.writes || release != tc.release || grants != 1 || (got.State == venue.Accepted) != (err == nil) {
				t.Fatal(got, err, count, release, grants)
			}
		})
	}
}

func TestWriteDeadlineCoversConnectionWait(t *testing.T) {
	plan, err := Pick(intent, decision("0.2", "101"), n("0.01"), []Offer{fixture("a")})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	end := start.Add(100 * time.Millisecond)
	wrote, released := false, false
	d := Dispatcher{
		Claim: func(context.Context, Intent) (Permit, error) {
			return Permit{Intent: intent, Order: plan.Order, OrderID: 7, ControlID: 8, RouteRevision: 9, Claimed: start, Deadline: end}, nil
		},
		Enter: func(ctx context.Context, _ Permit) (context.Context, func(), error) {
			return ctx, func() { released = true }, nil
		},
		Now: func() time.Time { return start },
		Sender: senderFunc(func(ctx context.Context, o venue.Order) (venue.Evidence, error) {
			deadline, ok := ctx.Deadline()
			if !ok || !deadline.Equal(end) {
				t.Errorf("network deadline %v want %v", deadline, end)
			}
			select {
			case <-ctx.Done():
				return venue.Evidence{}, ctx.Err()
			case <-time.After(time.Second):
				wrote = true
				return venue.Evidence{Order: o}, nil
			}
		}),
	}
	got, err := d.Dispatch(t.Context(), intent)
	if !errors.Is(err, venue.ErrUnknown) || wrote || !released || got.Order != plan.Order {
		t.Fatal(got, err, wrote, released)
	}
}
