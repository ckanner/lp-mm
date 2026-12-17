package risk_test

import (
	"strconv"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

// Each 0.01 BTC order leaves a lot until hedged. At the 50-customer step
// of the 10/30/50 staircase, 90 lots can be outstanding in one position.
func BenchmarkPositionLots(b *testing.B) {
	for _, count := range []int{50, 90, 1000} {
		quantity := n("0.01")
		cost := n(strconv.Itoa(count))
		net, err := cost.Mul(quantity)
		if err != nil {
			b.Fatal(err)
		}
		p := risk.Position{Key: key, Revision: int64(count), Net: net.Neg(), Average: n("100"), OpenCost: cost}
		for i := range count {
			p.Lots = append(p.Lots, risk.Lot{EventID: int64(i + 1), Quantity: quantity, OpenedAt: at, DueAt: at.Add(win.ShortWait)})
		}
		in := fixture(p)
		b.Run("Valid/"+strconv.Itoa(count), func(b *testing.B) {
			for b.Loop() {
				if !p.Valid() {
					b.Fatal("position rejected")
				}
			}
		})
		b.Run("Resolve/"+strconv.Itoa(count), func(b *testing.B) {
			for b.Loop() {
				if _, err := risk.Resolve(in, nil); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// Include binding the summary for each new locked snapshot. Both paths
// cover one execution and one decision on the same immediate exposure.
func BenchmarkPositionEngine(b *testing.B) {
	for _, count := range []int{50, 1000, 10000} {
		q := n("0.01")
		cost := n(strconv.Itoa(count))
		net, _ := cost.Mul(q)
		p := risk.Position{Key: key, Revision: int64(count), Net: net.Neg(), Average: n("100"), OpenCost: cost}
		s := risk.LotSummary{Count: p.Revision, Total: net, FirstImmediate: at, LastOpened: at}
		full := p
		for i := range count {
			full.Lots = append(full.Lots, risk.Lot{EventID: int64(i + 1), Quantity: q, OpenedAt: at, DueAt: at})
		}
		m := risk.Movement{At: at, Quantity: q.Neg(), Value: n("1")}
		in := fixture(full)
		b.Run("Full/"+strconv.Itoa(count), func(b *testing.B) {
			for b.Loop() {
				if _, err := risk.Resolve(in, nil); err != nil {
					b.Fatal(err)
				}
				if _, err := full.Apply(p.Revision+1, m); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("Summary/"+strconv.Itoa(count), func(b *testing.B) {
			for b.Loop() {
				bound, err := p.WithLotSummary(s)
				if err != nil {
					b.Fatal(err)
				}
				in.Position = bound
				if _, err := risk.Resolve(in, nil); err != nil {
					b.Fatal(err)
				}
				if _, err := bound.Project(p.Revision+1, m); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
