package cex

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func TestBatchWaterlineAndRetirement(t *testing.T) {
	ctx := t.Context()
	clock := now
	count := 0
	c, o := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		count++
		clock = clock.Add(2 * time.Second)
		_, _ = fmt.Fprint(w, `{"balances":[{"asset":"BTC","free":"0.04","locked":"0.06"}]}`)
	})
	c.now = func() time.Time { return clock }
	snap, err := c.ObserveAccount(ctx)
	if err != nil || snap.Started != now || snap.Completed != clock || snap.Account != o.Key.Account || snap.Venue != o.Key.Venue ||
		len(snap.Balances) != 1 || snap.Balances[0].Available != value("0.04") || snap.Balances[0].Frozen != value("0.06") {
		t.Fatal(snap, err)
	}
	if err := c.RetireBatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, read := range []func() error{
		func() error { _, e := c.ObserveAccount(ctx); return e },
		func() error { _, e := c.Lookup(ctx, o.Key); return e },
		func() error { _, e := c.SendOnce(ctx, o); return e },
		func() error { _, e := c.Depth(ctx, o.Key.Pair); return e },
	} {
		if err := read(); err == nil || count != 1 {
			t.Fatal(err, count)
		}
	}
	for _, retire := range []bool{false, true} {
		other, _ := fixture(t, nil)
		other.now = func() time.Time { return clock }
		other.transport = recorded(func(w http.ResponseWriter, _ *http.Request) {
			if retire {
				if err := other.RetireBatch(ctx); err != nil {
					t.Error(err)
				}
			} else {
				clock = clock.Add(-time.Second)
			}
			_, _ = fmt.Fprint(w, `{"balances":[{"asset":"BTC","free":"0.04","locked":"0.06"}]}`)
		})
		if x, e := other.ObserveAccount(ctx); e == nil || len(x.Balances) > 0 {
			t.Fatal(x, e)
		}
	}
}

const notice = `{"subscriptionId":0,"event":{"e":"executionReport","E":1797094800124,"s":"BTCUSDT","c":"H-1","S":"BUY","o":"LIMIT","f":"IOC","q":"0.1","p":"70000","C":"","x":"TRADE","X":"FILLED","r":"NONE","i":9007199254740993,"l":"0.1","z":"0.1","L":"70000","n":"0.0001","N":"BTC","T":1797094800123,"t":0,"I":902}}`

func TestExecutionNotification(t *testing.T) {
	c, o := fixture(t, nil)
	read := func(changes ...string) (Notice, error) {
		return c.ExecutionReport(t.Context(), []byte(strings.NewReplacer(changes...).Replace(notice)), 0, o)
	}
	ok, err := read()
	if err != nil || ok.ExecutionID != 902 || ok.Summary.OrderID != "9007199254740993" || ok.Summary.At != now ||
		ok.Last == nil || ok.Last.TradeID != "0" || ok.Last.Fee != value("0.0001") || ok.Last.FeeAsset != "BTC" {
		t.Fatal(ok, err)
	}
	base := []string{`"t":0`, `"t":-1`, `"l":"0.1"`, `"l":"0"`, `"L":"70000"`, `"L":"0"`,
		`"n":"0.0001"`, `"n":"0"`, `"N":"BTC"`, `"N":null`, `"z":"0.1"`, `"z":"0"`}
	for _, tc := range []struct {
		x, X string
		want venue.State
	}{
		{"NEW", "NEW", venue.Accepted}, {"CANCELED", "CANCELED", venue.Canceled}, {"EXPIRED", "EXPIRED", venue.Canceled},
		{"TRADE_PREVENTION", "EXPIRED_IN_MATCH", venue.Canceled}, {"REJECTED", "REJECTED", venue.Rejected},
	} {
		changes := append([]string{"TRADE", tc.x, "FILLED", tc.X, "NONE", "INSUFFICIENT_BALANCES"}, base...)
		if tc.x == "CANCELED" {
			changes = append(changes, `"C":""`, `"C":"H-1"`, `"c":"H-1"`, `"c":"cancel"`)
		}
		got, e := read(changes...)
		if e != nil || got.Summary.State != tc.want || got.Last != nil {
			t.Fatal(tc, got, e)
		}
	}
	partial, e := read("FILLED", "PARTIALLY_FILLED", `"l":"0.1"`, `"l":"0.04"`, `"z":"0.1"`, `"z":"0.04"`, "0.0001", "0.00004")
	if e != nil || partial.Summary.State != venue.Partial || partial.Last.Quantity != value("0.04") {
		t.Fatal(partial, e)
	}
	for _, change := range [][]string{
		{"BTCUSDT", "ETHUSDT"}, {"BUY", "SELL"}, {"H-1", "H-2"}, {`"c":"H-1"`, `"c":"bad","c":"H-1"`},
		{`"t":0`, `"t":null`}, {`"t":0`, `"t":-1`}, {`"I":902`, `"I":"902"`},
		{`"subscriptionId":0`, `"subscriptionId":1`}, {"0.0001", "0.00e1"}, {`"N":"BTC"`, `"N":null`},
		{`"p":"70000"`, `"p":"69999"`}, {`"L":"70000"`, `"L":"70001"`},
		{`"q":"0.1"`, `"q":0.1`}, {"FILLED", "NEW"}, {"FILLED", "PARTIALLY_FILLED"},
		{"TRADE", "EXPIRED", "FILLED", "EXPIRED", `"z":"0.1"`, `"z":"0.04"`}, {`"l":"0.1"`, `"l":"0.11"`},
	} {
		if got, err := read(change...); err == nil || got.Last != nil {
			t.Fatal(change, got, err)
		}
	}
	if err := c.RetireBatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := read(); !errors.Is(err, venue.ErrInvalid) {
		t.Fatal(err)
	}
}
