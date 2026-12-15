package postgres

import (
	"errors"
	"io"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func TestRoutingStockCommit(t *testing.T) {
	ctx := t.Context()
	a := Stock{Entity: "desk", Venue: "alpha", Account: "demo", LedgerKey: "inventory", Asset: "BTC", Available: decimalValue(t, "1"), Observed: sampleTime, Expires: sampleTime.Add(time.Second)}
	b := a
	b.Asset = "USDT"
	for _, change := range []func(*Stock){
		func(x *Stock) { x.Entity = "other" }, func(x *Stock) { x.Venue = "other" }, func(x *Stock) { x.Account = "other" },
		func(x *Stock) { x.LedgerKey = "other" }, func(x *Stock) { x.Asset = "BTC" }, func(x *Stock) { x.Asset = "AAA" },
		func(x *Stock) { x.Observed = sampleTime.Add(time.Microsecond) }, func(x *Stock) { x.Expires = sampleTime.Add(time.Minute) },
	} {
		bad := b
		change(&bad)
		if e := New(mockHedge(t, "StockObservation", "StockObservation")).ObserveRouteStock(ctx, [2]Stock{a, bad}, 0); !errors.Is(e, venue.ErrInvalid) {
			t.Fatal(e)
		}
	}
	for _, fail := range []bool{true, false} {
		tx := mockHedge(t, "StockObservation", "StockObservation")
		if fail {
			tx.failed(1, io.EOF)
		}
		e := New(tx).ObserveRouteStock(ctx, [2]Stock{a, b}, 0)
		if len(tx.steps) != 0 || fail != errors.Is(e, io.EOF) || (tx.commit == 1) == fail || !fail && e != nil {
			t.Fatal(e, tx.commit)
		}
	}
}

func TestRoutingPlanCommit(t *testing.T) {
	for _, fail := range []bool{true, false} {
		tx := mockHedge(t, hedgeReserve...)
		if fail {
			tx.failed(len(hedgeReserve)-1, io.EOF)
		}
		out, e := New(tx).ReserveRoute(t.Context(), requestFixture(t))
		if fail {
			if !errors.Is(e, io.EOF) || out != (HedgeResult{}) {
				t.Fatal(out, e)
			}
		} else if e != nil || out.ID != 17 || out.Order.Key.Venue != "alpha" {
			t.Fatal(out, e)
		}
	}
}
