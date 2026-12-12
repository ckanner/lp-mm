package hedge

import (
	"errors"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func TestApprovedReceiptFees(t *testing.T) {
	x := fixture("alpha")
	for _, basis := range []FeeBasis{"", "BNB"} {
		x.FeeBasis = basis
		if x.Valid(intent.Key) {
			t.Fatal("unapproved fee basis", basis)
		}
	}
	x.FeeBasis = ReceiptFee
	for _, tc := range []struct{ q, limit, cap, asset, qty, charge, held, spent string }{
		{"0.2", "102", "0.0002", "BTC", "0.00008", "USDT", "12.036", "8"},
		{"-0.2", "98", "0.01998", "USDT", "0.008", "BTC", "0.12", "0.08"},
	} {
		d := decision(tc.q, tc.limit)
		p, err := Pick(intent, d, n("0.01"), []Offer{x})
		if err != nil || !Recheck(p, d, n("0.01"), x) || p.FeeCap != n(tc.cap) {
			t.Fatal(p, err)
		}
		changed := x
		changed.FeeBasis = QuoteFee
		if Recheck(p, d, n("0.01"), changed) {
			t.Fatal("fee policy changed")
		}
		_, r := reportExample(t, tc.q, tc.limit)
		r.Fills[0].FeeAsset, r.Fills[0].Fee = tc.asset, n(tc.qty)
		got := Assess(p, Prior{}, r)
		if got.Outcome != Applied || len(got.Usage) != 1 || got.Usage[0] != (Usage{tc.charge, n(tc.held), n(tc.spent)}) {
			t.Fatal(got)
		}
		r.Fills[0].Fee = p.FeeCap
		if bad := Assess(p, Prior{}, r); !bad.Review || bad.Reason != "FEE_LIMIT" || len(bad.Usage) != 0 {
			t.Fatal(bad)
		}
		r.Fills[0].FeeAsset = "BNB"
		if bad := Assess(p, Prior{}, r); !bad.Review || bad.Reason != "INVALID_FILL" {
			t.Fatal(bad)
		}
	}
	// 100.3 * 1.001 is insufficient for commission paid in BTC.
	if _, e := Pick(intent, decision("0.2", "100.4003"), n("0.01"), []Offer{x}); !errors.Is(e, venue.ErrUnavailable) {
		t.Fatal(e)
	}
	smallest := n("0.000000000000000001")
	x.Rules.Quantity.Step = smallest
	if _, e := Pick(intent, decision(smallest.String(), "102"), smallest, []Offer{x}); !errors.Is(e, venue.ErrUnavailable) {
		t.Fatal(e)
	}
}
