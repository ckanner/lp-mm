package postgres

import (
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

var hedgeWithdraw = slices.Concat([]string{"LockHedgePlan"}, positionRead, []string{"LockHedgeStock", "LockHedgeStock", "WithdrawHedge", "WakeHedgePosition"})
var hedgeReady = slices.Concat([]string{"LockHedgePlan", "CheckUnsent"}, positionRead, hedgeLookups)
var hedgeDispatch = slices.Concat(hedgeReady, []string{"TakeHedgeSlot", "EnqueueHedgeOrder", "ClaimVenueSend", "RegisterDispatch"})

func mockPlan(t *testing.T, steps ...string) *hedgeTx {
	tx := mockHedge(t, steps...)
	i := requestFixture(t).Intent
	tx.values["LockHedgePlan"] = []any{int64(7), int64(1), int64(3), int64(8), "alpha", "demo", i.ClientID(), "SELL", "0.9", "99.9", "0.001", "0.08991", "desk", "inventory", "fee", "NORMAL", int64(1), int64(5), int64(10), sampleTime.UnixMicro(), "QUOTE"}
	return tx
}
func TestWithdrawHedge(t *testing.T) {
	i := requestFixture(t).Intent
	actor := "operator"
	withdraw := func(f *Facts) error { _, e := f.WithdrawHedge(t.Context(), i, actor, "STALE"); return e }
	mockPlan(t, hedgeWithdraw...).verify(t, nil, withdraw)
	for j := range hedgeWithdraw {
		tx := mockPlan(t, hedgeWithdraw...)
		tx.failed(j, io.EOF)
		tx.verify(t, io.EOF, withdraw)
	}
	tx := mockPlan(t, slices.Concat(hedgeWithdraw[:len(hedgeWithdraw)-1], []string{"MatchWithdrawal"})...)
	tx.steps[len(hedgeWithdraw)-2].err = pgx.ErrNoRows
	tx.verify(t, nil, withdraw)
	for _, index := range []int{6, 8} {
		tx := mockPlan(t, "LockHedgePlan")
		tx.values["LockHedgePlan"][index] = "?"
		tx.verify(t, ErrInvalid, withdraw)
	}
	old := i
	i.Trigger = ""
	mockPlan(t).verify(t, ErrInvalid, withdraw)
	i = old
	actor = ""
	mockPlan(t).verify(t, ErrInvalid, withdraw)
}

func TestAcquireHedgeBoundary(t *testing.T) {
	r := requestFixture(t)
	check := func(tx *hedgeTx, want error) {
		t.Helper()
		got, e := New(tx).AcquireHedge(t.Context(), r)
		if !errors.Is(e, want) || len(tx.steps) != 0 || e != nil && got != (hedge.Permit{}) {
			t.Fatal(got, e, want, tx.steps)
		}
		if want == nil && (got.OrderID != 17 || got.ControlID != 17 || got.Intent != r.Intent || !got.Deadline.Equal(sampleTime.Add(time.Second)) || tx.commit != 1) {
			t.Fatal(got, tx.commit)
		}
	}
	check(mockPlan(t, hedgeDispatch...), nil)
	for j := range hedgeDispatch {
		tx := mockPlan(t, hedgeDispatch...)
		tx.failed(j, io.EOF)
		check(tx, io.EOF)
	}
	// The claim repeats the reservation's price check with its own clock.
	r.PricedUntil = sampleTime
	check(mockPlan(t, hedgeReady[:slices.Index(hedgeReady, "HedgeClock")+1]...), risk.ErrUnpriced)
	r.PricedUntil = sampleTime.Add(time.Microsecond)
	tx := mockPlan(t, hedgeDispatch...)
	tx.commitErr = io.ErrUnexpectedEOF
	check(tx, ErrCommitUnknown)
	tx = mockPlan(t, hedgeDispatch...)
	tx.failed(len(hedgeReady), pgx.ErrNoRows)
	check(tx, venue.ErrUnavailable)
	tx = mockPlan(t, hedgeDispatch[:len(hedgeDispatch)-1]...)
	tx.steps[len(tx.steps)-1].id = 777
	check(tx, ErrConflict)
	r.Routes[0].Revision++
	check(mockPlan(t, hedgeReady...), venue.ErrUnavailable)
	r.Routes[0].Revision--
	r.Risk.Halted = true
	check(mockPlan(t, hedgeReady...), venue.ErrUnavailable)
	x := hedge.Offer{StockUntil: sampleTime}
	x.Book.ValidUntil = sampleTime.Add(time.Second)
	x.Book.At = sampleTime
	x.MaxAge = time.Second
	x.Ends = x.Book.ValidUntil
	if !sendDeadline(x).Equal(sampleTime) {
		t.Fatal("earliest stock expiry ignored")
	}
}
