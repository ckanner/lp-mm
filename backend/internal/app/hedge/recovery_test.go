package hedge

import (
	"context"
	"errors"
	"io"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

type probeExample struct {
	probe       Probe
	report      Report
	read, claim error
	saved       Observation
}

func (x *probeExample) ClaimProbe(context.Context, Scope, string, time.Duration) (Probe, error) {
	return x.probe, x.claim
}
func (x *probeExample) FinishProbe(_ context.Context, p Probe, o Observation) (ProbeResult, error) {
	x.saved = o
	_, err := p.Report(o)
	return ProbeResult{Probe: p, Reason: o.Reason, Manual: o.Escalated}, err
}
func (x *probeExample) Lookup(context.Context, venue.Key) (venue.Evidence, error) {
	return x.report.Evidence, x.read
}
func (x *probeExample) Fills(context.Context, venue.Key) ([]venue.Fill, error) {
	return x.report.Fills, nil
}

var deskScope = Scope{Entity: "desk", Desk: risk.TradingDesk, Accounts: []Account{{"alpha", "demo"}}}

func TestScope(t *testing.T) {
	two := Scope{Entity: "desk", Desk: risk.ConversionDesk, Accounts: []Account{{"alpha", "demo"}, {"beta", "coin"}}}
	if !two.Valid() || !slices.Equal(two.Keys(), []string{"alpha demo", "beta coin"}) {
		t.Fatal(two.Keys())
	}
	for _, s := range []Scope{
		{}, {Entity: "desk", Desk: risk.TradingDesk}, {Desk: risk.TradingDesk, Accounts: deskScope.Accounts}, {Entity: "a b", Desk: risk.TradingDesk, Accounts: deskScope.Accounts},
		{Entity: "desk", Accounts: deskScope.Accounts}, {Entity: "desk", Desk: "OTHER", Accounts: deskScope.Accounts},
		{Entity: "desk", Desk: risk.TradingDesk, Accounts: []Account{{"alpha", "demo"}, {}}}, {Entity: "desk", Desk: risk.TradingDesk, Accounts: []Account{{"alpha", "de mo"}}}, {Entity: "desk", Desk: risk.TradingDesk, Accounts: []Account{{"al pha", "demo"}}},
	} {
		if s.Valid() {
			t.Fatal("a hedger without a desk or accounts of its own", s)
		}
		if _, err := (Recovery{Store: new(probeExample), Resolve: func(venue.Key) (spot.Route, venue.OrderLookup, error) { return spot.Route{}, nil, nil },
			Policy: ProbePolicy{Lease: time.Second, Initial: time.Second, Maximum: time.Second, EscalateAfter: time.Second, EscalateAttempts: 1}}).RunOne(t.Context(), s, "probe"); !errors.Is(err, venue.ErrInvalid) {
			t.Fatal(s, err)
		}
	}
}

func TestPrimaryReadBackoff(t *testing.T) {
	ctx := t.Context()
	plan, r := reportExample(t, "0.2", "102")
	p := Probe{ID: 1, OrderID: 2, Intent: intent, Attempt: 1, Order: plan.Order, Worker: "probe", Dispatched: at, Started: at}
	policy := ProbePolicy{Initial: time.Second, Maximum: 5 * time.Second, Lease: time.Second, EscalateAttempts: 4, EscalateAfter: time.Minute}
	for i, want := range []time.Duration{1, 2, 4, 5} {
		if policy.delay(int64(i+1)) != want*time.Second {
			t.Fatal(i)
		}
	}
	if policy.delay(math.MaxInt64) != policy.Maximum {
		t.Fatal("unbounded delay")
	}
	src := probeExample{probe: p, report: r}
	route := fixture("alpha").Route.Route
	route.Now = func() time.Time { return at }
	work := Recovery{Store: &src, Policy: policy, Resolve: func(venue.Key) (spot.Route, venue.OrderLookup, error) { return route, &src, nil }}
	if _, err := (Recovery{}).RunOne(ctx, deskScope, "probe"); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
	src.claim = io.EOF
	if _, err := work.RunOne(ctx, deskScope, "probe"); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	src.claim = nil
	for _, tc := range []struct {
		err    error
		reason ProbeReason
		n      int64
		age    time.Duration
		manual bool
	}{
		{nil, Received, 1, 0, false}, {venue.ErrUnknown, Empty, 2, 0, false}, {io.EOF, Unavailable, 3, 0, false},
		{venue.ErrUnknown, Empty, 4, 0, true}, {venue.ErrUnknown, Empty, 2, time.Minute, true}, {venue.ErrConflict, Conflict, 1, 0, true},
	} {
		src.read = tc.err
		src.probe.Attempt = tc.n
		src.probe.Started = at.Add(tc.age)
		got, err := work.RunOne(ctx, deskScope, "probe")
		if err != nil || got.Reason != tc.reason || got.Manual != tc.manual || src.saved.Delay != policy.delay(tc.n) {
			t.Fatal(got, err)
		}
	}
	work.Resolve = func(venue.Key) (spot.Route, venue.OrderLookup, error) { return route, nil, io.EOF }
	got, err := work.RunOne(ctx, deskScope, "probe")
	if err != nil || got.Reason != Unavailable {
		t.Fatal(got, err)
	}
	report, err := p.Report(src.saved)
	if err != nil || report.Channel != Query || report.Reference != "probe:1" || report.Evidence.Order != p.Order {
		t.Fatal(report, err)
	}
	prior := Prior{State: venue.Partial, Filled: n("0.08")}
	if a := Assess(plan, prior, report); a.Outcome != Verify || a.State != prior.State || a.Filled != prior.Filled || a.Review {
		t.Fatal(a)
	}
	for _, alter := range []func(*Observation){
		func(o *Observation) { o.Reason = "unexpected" }, func(o *Observation) { o.Delay = 0 }, func(o *Observation) { o.Fills = r.Fills }, func(o *Observation) { o.Reason = Received },
	} {
		o := src.saved
		alter(&o)
		if _, err := p.Report(o); !errors.Is(err, venue.ErrInvalid) {
			t.Fatal(o, err)
		}
	}
}
