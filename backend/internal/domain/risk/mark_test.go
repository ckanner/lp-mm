package risk_test

import (
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

func TestMarkSides(t *testing.T) {
	good := risk.Mark{Long: n("99"), Short: n("101"), Source: "alpha", Version: 3, At: time.Unix(5, 0)}
	if !good.Valid() {
		t.Fatal("observed mark refused")
	}
	// Closing a long sells at the bid. Closing a short buys at the ask.
	if good.For(n("2")) != good.Long || good.For(n("-2")) != good.Short || good.For(amount.Decimal{}) != good.Long {
		t.Fatal("position valued on the favourable side")
	}
	for name, spoil := range map[string]func(*risk.Mark){
		"empty":    func(m *risk.Mark) { *m = risk.Mark{} },
		"no price": func(m *risk.Mark) { m.Long = amount.Decimal{} },
		"crossed":  func(m *risk.Mark) { m.Short = n("98") },
		"range":    func(m *risk.Mark) { m.Short, _ = n("99999999999999999999999999999999999999").Mul(n("10")) },
		"unnamed":  func(m *risk.Mark) { m.Source = "" },
		"version":  func(m *risk.Mark) { m.Version = 0 },
		"undated":  func(m *risk.Mark) { m.At = time.Time{} },
	} {
		m := good
		if spoil(&m); m.Valid() {
			t.Fatal(name)
		}
	}
}
