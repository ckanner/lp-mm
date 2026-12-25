package hedge

import (
	"math"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func reportExample(t *testing.T, q, limit string) (Plan, Report) {
	t.Helper()
	p, err := Pick(intent, decision(q, limit), n("0.01"), []Offer{fixture("alpha")})
	if err != nil {
		t.Fatal(err)
	}
	e := venue.Evidence{Order: p.Order, OrderID: "external-1", At: at, State: venue.Partial, Filled: n("0.08")}
	f := venue.Fill{Key: p.Order.Key, OrderID: e.OrderID, TradeID: "trade-1", Price: n("100"), Quantity: e.Filled, Fee: n("0.008"), FeeAsset: "USDT", At: at}
	return p, Report{Intent: intent, Actor: "receiver", Reference: "proof-1", Channel: Push, Sequence: 1, Evidence: e, Fills: []venue.Fill{f}}
}
func TestConfirmedRemainder(t *testing.T) {
	for _, tc := range []struct {
		quantity, limit string
		charges         []Usage
	}{
		{"0.2", "102", []Usage{{"USDT", n("12.04806"), n("8.008")}}},
		{"-0.2", "98", []Usage{{"BTC", n("0.12"), n("0.08")}, {"USDT", n("0.01198"), n("0.008")}}},
	} {
		p, r := reportExample(t, tc.quantity, tc.limit)
		a := Assess(p, Prior{}, r)
		if a.Outcome != Applied || a.State != venue.Partial || len(a.Fresh) != 1 || len(a.Usage) != len(tc.charges) {
			t.Fatal(a)
		}
		for j, x := range tc.charges {
			if a.Usage[j] != x {
				t.Fatal(a.Usage, x)
			}
		}
		prev := Prior{Progress: a.Progress, State: a.State, Filled: a.Filled, Fills: a.Fresh}
		r.Channel = Query
		a = Assess(p, prev, r)
		if a.Outcome != Duplicate || len(a.Fresh) != 0 || len(a.Usage) != 0 {
			t.Fatal(a)
		}
		r.Evidence.State = venue.Canceled
		r.Fills = nil
		a = Assess(p, prev, r)
		if a.Outcome != Applied || a.Terminal != venue.Canceled || len(a.Fresh) > 0 || a.Usage[0].Held.Sign() != 0 {
			t.Fatal(a)
		}
	}
}
func TestReportEvidenceBoundaries(t *testing.T) {
	p, r := reportExample(t, "0.2", "102")
	prior := Prior{}
	check := func(want Outcome, reason string) Assessment {
		t.Helper()
		a := Assess(p, prior, r)
		if a.Outcome != want || a.Reason != reason || want != Applied && (len(a.Usage) != 0 || len(a.Fresh) != 0) || want == Alert && !a.Review {
			t.Fatal(a, want, reason)
		}
		return a
	}
	r.Sequence = math.MaxInt64
	check(Alert, "STALE_AUTHORITY")
	r.Sequence = 1
	r.Channel = "unexpected"
	check(Alert, "STALE_AUTHORITY")
	r.Channel = Manual
	r.Authorized = true
	r.ExpectedVersion = 12
	check(Alert, "STALE_AUTHORITY")
	prior.Version = 12
	prior.Review = true
	r.Channel = Query
	check(Alert, "REVIEW_REQUIRED")
	r.Channel = Manual
	check(Applied, "CONFIRMED")
	prior = Prior{}
	r.Channel = Push
	r.Sequence = 4
	check(Verify, "SEQUENCE_GAP")
	r.Sequence = 1
	prior.Sequence = 2
	check(Verify, "OLD_SEQUENCE")
	prior = Prior{Progress: Progress{Remote: "other"}}
	check(Alert, "ORDER_CONFLICT")
	prior = Prior{Progress: Progress{Announced: n("0.09")}}
	check(Verify, "QUANTITY_REGRESSION")
	prior = Prior{Progress: Progress{Terminal: venue.Canceled, Announced: n("0.07")}}
	check(Alert, "TERMINAL_CONFLICT")
	prior = Prior{}
	f := r.Fills[0]
	r.Fills[0].FeeAsset = "BTC"
	check(Alert, "INVALID_FILL")
	r.Fills[0] = f
	r.Fills[0].At = at.Add(time.Nanosecond)
	check(Alert, "INVALID_FILL")
	r.Fills = []venue.Fill{f, f}
	r.Fills[1].Price = n("100.01")
	check(Alert, "FILL_CONFLICT")
	r.Fills = []venue.Fill{f}
	r.Fills[0].Fee = n("0.1")
	check(Alert, "FEE_LIMIT")
	r.Fills[0] = f
	r.Fills[0].Quantity = n("0.000000000000000001")
	r.Fills[0].Price = n("100.01")
	r.Evidence.Filled = r.Fills[0].Quantity
	check(Alert, "INEXACT_CASH")
	r.Fills = nil
	r.Evidence.Filled = f.Quantity
	r.Evidence.State = venue.Canceled
	a := check(Verify, "MISSING_DETAILS")
	if a.Terminal != venue.Canceled || a.Sequence != 0 || a.Announced != f.Quantity {
		t.Fatal(a)
	}
	prior.Progress = a.Progress
	r.Channel = Query
	r.Fills = []venue.Fill{f}
	// Every detail is there, but the venue calls the order open again. Its end
	// has to be reported once more before anything is booked or released.
	r.Evidence.State = venue.Partial
	a = check(Verify, "STATE_REGRESSION")
	if a.State != "" || a.Terminal != venue.Canceled || a.Announced != f.Quantity {
		t.Fatal(a)
	}
	r.Evidence.State = venue.Canceled
	a = check(Applied, "CONFIRMED")
	if a.State != venue.Canceled || a.Usage[0].Held.Sign() != 0 {
		t.Fatal(a)
	}
	prior = Prior{}
	r.Fills[0].Fee = n("0")
	a = check(Applied, "CONFIRMED")
	if a.Fresh[0].FeeAsset != "" {
		t.Fatal(a)
	}
	r.Fills = nil
	r.Evidence.Filled = n("0")
	r.Evidence.State = venue.Accepted
	check(Acknowledged, "ORDER_RECEIVED")
	r.Evidence.State = venue.Rejected
	r.Evidence.Reason = "NO_FUNDS"
	check(Applied, "NO_FUNDS")
	r.Evidence.Reason = "do not log free text"
	check(Applied, "VENUE_REJECTED")
}

func TestReceiptSellPriceImprovement(t *testing.T) {
	offer := fixture("alpha")
	offer.FeeBasis = ReceiptFee
	d := decision("-0.08", "98")
	p, err := Pick(intent, d, n("0.01"), []Offer{offer})
	if err != nil || p.Order.Side != venue.Sell || p.FeeCap != n("0.007992") || !Recheck(p, d, n("0.01"), offer) {
		t.Fatal(p, err)
	}
	offer.Book.Bids[0].Price = n("100")
	if Recheck(p, d, n("0.01"), offer) {
		t.Fatal("a new bid cannot increase the authorized commission")
	}
	_, r := reportExample(t, "-0.08", "98")
	r.Evidence.Order, r.Evidence.State = p.Order, venue.Filled
	r.Channel = Query
	a := Assess(p, Prior{}, r)
	if a.Outcome != Alert || !a.Review || a.Reason != "FEE_LIMIT" || len(a.Fresh) != 0 || len(a.Usage) != 0 {
		t.Fatal("fee within rate but above the authorized cap", a)
	}
	r.Fills[0].Fee = p.FeeCap
	if a = Assess(p, Prior{}, r); a.Outcome != Applied || len(a.Fresh) != 1 {
		t.Fatal("exact cap", a)
	}
}

// An order that has ended keeps its end until a person proves more fills. What
// the venue says next is never a repeat just because the quantity is the same.
func TestReportAfterTheEnd(t *testing.T) {
	p, r := reportExample(t, "0.2", "102")
	first := r.Fills[0]
	second := first
	second.TradeID, second.Quantity, second.Fee = "trade-2", n("0.04"), n("0.004")
	ended := func(state venue.State, filled string, fills ...venue.Fill) Prior {
		return Prior{Progress: Progress{Version: 7, Sequence: 3, Remote: "external-1", Announced: n(filled), Terminal: state}, State: state, Filled: n(filled), Fills: fills}
	}
	report := func(channel Channel, state venue.State, filled string, fills ...venue.Fill) Report {
		x := r
		x.Channel, x.Sequence, x.Fills = channel, 0, fills
		x.Evidence.State, x.Evidence.Filled = state, n(filled)
		if channel == Manual {
			x.Authorized, x.ExpectedVersion = true, 7
		}
		return x
	}
	check := func(prev Prior, x Report, want Outcome, reason, state, filled, announced string) Assessment {
		t.Helper()
		a := Assess(p, prev, x)
		if a.Outcome != want || a.Reason != reason || string(a.State) != state || a.Filled != n(filled) || a.Announced != n(announced) || want != Applied && (len(a.Fresh) != 0 || len(a.Usage) != 0) {
			t.Fatalf("%+v, want %s %s %s %s/%s", a, want, reason, state, filled, announced)
		}
		return a
	}
	short := ended(venue.Canceled, "0.08", first)
	check(short, report(Query, venue.Canceled, "0.08", first), Duplicate, "UNCHANGED", "CANCELED", "0.08", "0.08")
	for _, channel := range []Channel{Query, Manual} {
		check(short, report(channel, venue.Partial, "0.08", first), Verify, "STATE_REGRESSION", "CANCELED", "0.08", "0.08")
	}
	check(ended(venue.Rejected, "0"), report(Query, venue.Accepted, "0"), Verify, "STATE_REGRESSION", "REJECTED", "0", "0")
	check(short, report(Manual, venue.Partial, "0.12", first, second), Alert, "TERMINAL_CONFLICT", "CANCELED", "0.08", "0.12")

	// The larger total stays on record. From then on the smaller one is refused
	// from everybody, and only a person can add what is missing.
	a := check(short, report(Query, venue.Canceled, "0.12", first, second), Alert, "TERMINAL_CONFLICT", "CANCELED", "0.08", "0.12")
	if !a.Review {
		t.Fatal("late fills did not stop the order")
	}
	short.Progress = a.Progress
	check(short, report(Manual, venue.Canceled, "0.08", first), Verify, "QUANTITY_REGRESSION", "CANCELED", "0.08", "0.12")
	check(short, report(Manual, venue.Canceled, "0.12", first), Verify, "MISSING_DETAILS", "CANCELED", "0.08", "0.12")
	a = check(short, report(Manual, venue.Canceled, "0.12", first, second), Applied, "CONFIRMED", "CANCELED", "0.12", "0.12")
	if a.Review || len(a.Fresh) != 1 || a.Fresh[0] != second || a.Usage[0].Held.Sign() != 0 || a.Usage[0].Spent != n("12.012") {
		t.Fatal("late fills were not added exactly once", a)
	}
	short = Prior{Progress: a.Progress, State: a.State, Filled: a.Filled, Fills: []venue.Fill{first, second}}
	check(short, report(Query, venue.Canceled, "0.12", first, second), Duplicate, "UNCHANGED", "CANCELED", "0.12", "0.12")

	// Late fills can complete the order or contradict a refusal, even one that
	// came without a venue number.
	rest := second
	rest.Quantity, rest.Fee = n("0.12"), n("0.012")
	short = ended(venue.Canceled, "0.08", first)
	short.Progress = check(short, report(Query, venue.Filled, "0.2", first, rest), Alert, "TERMINAL_CONFLICT", "CANCELED", "0.08", "0.2").Progress
	if a = check(short, report(Manual, venue.Filled, "0.2", first, rest), Applied, "CONFIRMED", "FILLED", "0.2", "0.2"); a.Terminal != venue.Filled {
		t.Fatal(a)
	}
	direct := ended(venue.Rejected, "0")
	direct.Remote = ""
	if a = check(direct, report(Manual, venue.Canceled, "0.08", first), Applied, "CONFIRMED", "CANCELED", "0.08", "0.08"); a.Remote != "external-1" {
		t.Fatal("the venue number was not kept", a)
	}
	// The system may not book on such an order, but the total it read counts.
	a = check(direct, report(Query, venue.Filled, "0.2", first, rest), Alert, "ORDER_CONFLICT", "REJECTED", "0", "0.2")
	if direct.Progress = a.Progress; a.Remote != "" || !a.Review {
		t.Fatal("a refused order took a number that nobody checked", a)
	}
	check(direct, report(Manual, venue.Canceled, "0.08", first), Verify, "QUANTITY_REGRESSION", "REJECTED", "0", "0.2")
	check(direct, report(Manual, venue.Filled, "0.2", first, rest), Applied, "CONFIRMED", "FILLED", "0.2", "0.2")

	// So does a total that arrives while people still look at an earlier one. The
	// total of another order, or of one that cannot exist, does not.
	short = ended(venue.Canceled, "0.08", first)
	short.Review = true
	check(short, report(Query, venue.Canceled, "0.12", first, second), Alert, "REVIEW_REQUIRED", "CANCELED", "0.08", "0.12")
	other := report(Query, venue.Canceled, "0.12", first, second)
	other.Evidence.OrderID = "external-2"
	impossible := report(Query, venue.Filled, "0.12", first, second)
	altered := report(Query, venue.Canceled, "0.12", first, second)
	altered.Evidence.Order.Key.ClientID = "another"
	unnamed := report(Query, venue.Canceled, "0.12", first, second)
	unnamed.Evidence.OrderID = "not a number"
	for _, x := range []Report{other, impossible, altered, unnamed} {
		short.Review = true
		check(short, x, Alert, "REVIEW_REQUIRED", "CANCELED", "0.08", "0.08")
		short.Review = false
		check(short, x, Alert, "ORDER_CONFLICT", "CANCELED", "0.08", "0.08")
	}
	short.Remote = ""
	check(short, unnamed, Alert, "ORDER_CONFLICT", "CANCELED", "0.08", "0.08")

	// A gap in the pushes hides nothing either.
	open := Prior{Progress: Progress{Version: 7, Sequence: 1, Remote: "external-1", Announced: n("0.08")}, State: venue.Partial, Filled: n("0.08"), Fills: []venue.Fill{first}}
	push := report(Push, venue.Partial, "0.12", second)
	push.Sequence = 5
	a = check(open, push, Verify, "SEQUENCE_GAP", "PARTIAL", "0.08", "0.12")
	open.Progress = a.Progress
	check(open, report(Query, venue.Canceled, "0.08", first), Verify, "QUANTITY_REGRESSION", "PARTIAL", "0.08", "0.12")
}
