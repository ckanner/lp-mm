package orders

import "testing"

func TestQuoteDirectionRoom(t *testing.T) {
	g, rules := example(t)
	for _, tc := range []struct {
		side, net, quantity, amount string
		limited                     bool
	}{
		{"BUY", "1.5", "0.5", "", false},
		{"BUY", "1.5", "0.51", "", true},
		{"BUY", "-1.5", "1", "", false},
		{"SELL", "-1.501", "0.5", "", true}, // floor 0.499 to the 0.01 grid
		{"SELL", "-1.5", "0.5", "", false},
		{"SELL", "1.5", "1", "", false},
		{"SELL", "-2", "", "25", true},
		{"BUY", "1.5", "", "25", false}, // a cash budget can buy below the first tier
		{"BUY", "1.5", "", "", true},
		{"BUY", "1", "", "", false},
		{"INVALID", "2", "", "", false},
	} {
		g.Limits.Net = tc.net
		q := Request{Pair: g.Plan.Pair, Side: tc.side, Quantity: tc.quantity, Amount: tc.amount}
		if g.DirectionLimited(rules, q) != tc.limited {
			t.Fatalf("wrong direction diagnosis for %+v", tc)
		}
	}
	g.Limits.Net, g.Limits.Long = "-1", "0"
	q := Request{Pair: g.Plan.Pair, Side: "BUY", Quantity: "0.5"}
	if !g.DirectionLimited(rules, q) {
		t.Fatal("zero direction grant must also block a reducing order")
	}
}
