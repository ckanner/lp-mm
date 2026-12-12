package settlement_test

import (
	"errors"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/settlement"
	"testing"
	"time"
)

func n(s string) amount.Decimal {
	x, e := amount.ParseSigned(s, amount.MaxScale)
	if e != nil {
		panic(e)
	}
	return x
}
func TestTwoSidedSettlement(t *testing.T) {
	at := time.Unix(100, 0)
	s := settlement.State{Receivable: n("54670.2"), Payable: n("0.1"), Deadline: at.Add(time.Hour)}
	before, e := s.Project(at)
	if e != nil || before.Stage != "WAIT_RECEIPT" || before.Ready {
		t.Fatal(before, e)
	}
	for _, tc := range []struct {
		action, delta, remaining, deliver, stage, effect string
		ready                                            bool
	}{
		{"RECEIVE", "30000", "24670.2", "0.1", "PART_RECEIVED", "HOLD", false},
		{"RECEIVE", "24670.2", "0", "0.1", "WAIT_DELIVERY", "HOLD", true},
		{"DELIVER", "0.04", "0", "0.06", "PART_DELIVERED", "HOLD", true},
		{"DELIVER", "0.06", "0", "0", "SETTLED", "RELEASE", false},
		{"RECEIVE", "-30000", "30000", "0", "REVIEW", "RESTORE", false},
		{"RECEIVE", "30000", "0", "0", "REVIEW", "HOLD", false},
		{"RESOLVE", "0", "0", "0", "SETTLED", "RELEASE", false},
		{"DISPUTE", "0", "0", "0", "REVIEW", "RESTORE", false},
	} {
		o, err := s.Apply(settlement.Change{Action: tc.action, Delta: n(tc.delta)}, at)
		if err != nil || o.Effect != tc.effect {
			t.Fatal(tc, o, err)
		}
		s = o.State
		x, err := s.Project(at)
		if err != nil || x.Stage != tc.stage || x.Uncollected != n(tc.remaining) || x.Undelivered != n(tc.deliver) || x.Ready != tc.ready {
			t.Fatal(tc, x, err)
		}
	}
}
func TestLateEarlyAndRejected(t *testing.T) {
	at := time.Unix(100, 0)
	s := settlement.State{Receivable: n("100"), Payable: n("1"), Deadline: at}
	o, err := s.Apply(settlement.Change{Action: "RECEIVE", Delta: n("100")}, at)
	if err != nil || o.Review != "OVERDUE" || o.Released {
		t.Fatal(o, err)
	}
	status, err := s.Project(at)
	if err != nil || status.Review != "OVERDUE" || status.Stage != "REVIEW" {
		t.Fatal(status, err)
	}
	o, err = s.Apply(settlement.Change{Action: "DELIVER", Delta: n("0.2")}, at.Add(-time.Second))
	if err != nil || o.Review != "EARLY_DELIVERY" || o.Released {
		t.Fatal(o, err)
	}
	for _, c := range []settlement.Change{{Action: "RECEIVE"}, {Action: "UNKNOWN"}, {Action: "RESOLVE"}, {Action: "RECEIVE", Delta: n("-1")}, {Action: "DELIVER", Delta: n("1.1")}} {
		if _, err = s.Apply(c, at); !errors.Is(err, settlement.ErrInvalid) {
			t.Fatal(c, err)
		}
	}
	s.Delivered = n("-1")
	if _, err = s.Apply(settlement.Change{Action: "DISPUTE"}, at); !errors.Is(err, settlement.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err = s.Project(at); !errors.Is(err, settlement.ErrInvalid) {
		t.Fatal(err)
	}
}
