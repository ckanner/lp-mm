package venue

import (
	"strings"
	"testing"
	"time"
)

func TestRefusalBinding(t *testing.T) {
	o := Order{Key: Key{Venue: "x", Account: "y", ClientID: "z", Pair: "BTC/USDT"}, Side: Buy}
	e := DirectRefusal(o, "INSUFFICIENT_FUNDS", time.Unix(2, 0), [32]byte{1})
	if e.OrderID != "" || !strings.HasPrefix(e.Proof(), "declined-01") {
		t.Fatal(e)
	}
	for _, change := range []func(*Evidence){
		func(e *Evidence) { e.At = e.At.Add(time.Second) },
		func(e *Evidence) { e.Order.Key.Account = "other" },
		func(e *Evidence) { e.Order.Side = Sell },
		func(e *Evidence) { e.Reason = "DUPLICATE" },
		func(e *Evidence) { e.OrderID = "x" },
		func(e *Evidence) { e.State = Canceled },
		func(e *Evidence) { e.Refusal.digest = [32]byte{} },
	} {
		bad := e
		change(&bad)
		if bad.Proof() != "" {
			t.Fatal("tampered evidence", bad)
		}
	}
}
