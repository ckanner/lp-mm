package postgres

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

type declineTestSender struct{ e venue.Evidence }

func (s declineTestSender) SendOnce(context.Context, venue.Order) (venue.Evidence, error) {
	return s.e, nil
}
func TestDeclineRollback(t *testing.T) {
	r := receiptExample(t)
	clock := time.Now().UTC().Truncate(time.Microsecond)
	c := hedge.Permit{Intent: r.Intent, Order: r.Evidence.Order, OrderID: 11, ControlID: 1, RouteRevision: 8, Claimed: clock, Deadline: clock.Add(time.Minute)}
	e := venue.DirectRefusal(c.Order, "MIN_NOTIONAL", clock, [32]byte{1})
	names := slices.Concat(receiptRead, []string{"VerifyDirectClaim", "ConfirmVenueOrder", "DebitHedgeStock", "DebitHedgeStock", "RecomputeResidual", "WakeHedgePosition", "RecordHedgeReport"})
	run := func(tx *hedgeTx, want error) {
		t.Helper()
		sender := hedge.Dispatcher{Claim: func(context.Context, hedge.Intent) (hedge.Permit, error) { return c, nil },
			Enter:  func(ctx context.Context, _ hedge.Permit) (context.Context, func(), error) { return ctx, func() {}, nil },
			Sender: declineTestSender{e}, Now: time.Now, Decline: New(tx).RecordDecline}
		_, got := sender.Dispatch(t.Context(), c.Intent)
		if !errors.Is(got, want) || len(tx.steps) != 0 || (tx.commit == 1) != (want == nil) {
			t.Fatal(got, want, tx.steps)
		}
	}
	run(mockReceipt(t, names...), nil)
	for j := range names {
		tx := mockReceipt(t, names...)
		tx.failed(j, io.EOF)
		run(tx, io.EOF)
	}
	c.OrderID++
	run(mockReceipt(t, names[:3]...), ErrConflict)
	c.RouteRevision++
	run(mockReceipt(t, names[:1]...), venue.ErrConflict)
}

func TestOriginalVenueOrder(t *testing.T) {
	o := receiptExample(t).Evidence.Order
	for _, tc := range []struct {
		qty           string
		failure, want error
	}{
		{"0.9", nil, nil}, {"bad", nil, ErrInvalid}, {"", io.EOF, io.EOF},
	} {
		tx := mockReceipt(t, "ReadOriginalOrder")
		tx.steps[0].err = tc.failure
		tx.values["ReadOriginalOrder"] = []any{"SELL", tc.qty, "99.9"}
		actual, err := New(tx).OriginalOrder(riskKey.Entity)(t.Context(), o.Key)
		if !errors.Is(err, tc.want) || err == nil && actual != o || err != nil && actual != (venue.Order{}) {
			t.Fatal(actual, err)
		}
	}
}
