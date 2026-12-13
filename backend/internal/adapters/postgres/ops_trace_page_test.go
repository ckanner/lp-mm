package postgres

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

func traceFixture() ops.Trace {
	fills := func(n int) []ops.Fill {
		out := make([]ops.Fill, n)
		for i := range n {
			out[i] = ops.Fill{FillID: fmt.Sprintf("sale%03d", i), Quantity: "0.1", Price: "99.1", Proof: strings.Repeat("据", 40)}
		}
		return out
	}
	x := ops.Trace{
		OrderID: "O1", Party: "client", Revision: "1", AsOf: "A", ServerTime: "B", ExpiresAt: "C",
		Legs: []ops.Leg{
			{ID: "L-1-SPOT", External: []ops.External{{ID: "H-1", Venue: "alpha", Fills: fills(0)}, {ID: "H-2", Venue: "alpha", Fills: fills(565)}}},
			{ID: "L-1-FX", External: []ops.External{{ID: "H-3", Venue: "beta", Fills: fills(50)}, {ID: "H-4", Venue: "beta", Fills: fills(0)}}},
		},
		Batch: &ops.Batch{Summary: ops.Summary{ID: "B-1", FindingCount: "1"}, Findings: []ops.Finding{{ID: "D-1-1", Version: "1", Notes: []ops.Note{{Proof: "proof-A"}}}}, Cursors: []ops.Cursor{{Cursor: "cut-1"}}},
	}
	for i := range 628 {
		x.Entries = append(x.Entries, ops.Entry{ID: fmt.Sprintf("J-%d", i), Amount: "100", Asset: "BTC"})
	}
	for i := range 615 {
		x.Evidence = append(x.Evidence, ops.Voucher{ID: fmt.Sprintf("V-%d", i), Amount: "1", Asset: "USDT"})
	}
	return x
}

func TestTraceContinuity(t *testing.T) {
	s, q, x := opAdmin(), ops.Query{Resource: "traces", ID: "O1"}, traceFixture()
	var legs []ops.Leg
	var entries []ops.Entry
	var vouchers []ops.Voucher
	offset, snapshot := 0, ""
	for i := range 20 {
		x.Revision, x.AsOf, x.ServerTime, x.ExpiresAt = fmt.Sprint(i), fmt.Sprint(i+1), fmt.Sprint(i+2), fmt.Sprint(i+3)
		s.RequestID = fmt.Sprint("request-", i)
		got, err := traceDelivery(s, q, x)
		p := got.Page
		if err != nil || p == nil || p.Total != 1860 || p.OrderCount != 4 || p.FillCount != 615 || p.EntryCount != 628 || p.EvidenceCount != 615 ||
			p.Offset != offset || p.Take <= 0 || p.Take > 400 || len(p.Snapshot) != 64 || i > 0 && snapshot != p.Snapshot || len(reviewOutput(t, got)) > 56<<10 {
			t.Fatalf("page %d: %+v %v", i, p, err)
		}
		if got.Revision != x.Revision || len(got.Legs) != 2 || got.Batch == nil || !got.Batch.SummaryOnly || got.Batch.ID != "B-1" ||
			len(got.Batch.Findings) != 0 || len(got.Batch.Cursors) != 0 || x.Batch.SummaryOnly || len(x.Batch.Findings) != 1 {
			t.Fatal("header, summary or source was altered")
		}
		if i == 0 {
			legs = []ops.Leg{{ID: "L-1-SPOT"}, {ID: "L-1-FX"}}
		}
		snapshot = p.Snapshot
		weight := len(got.Entries) + len(got.Evidence)
		for k, leg := range got.Legs {
			if leg.ID != legs[k].ID {
				t.Fatal("leg order")
			}
			for _, ext := range leg.External {
				weight += max(1, len(ext.Fills))
				current := legs[k].External
				if n := len(current); n > 0 && current[n-1].ID == ext.ID {
					if current[n-1].Venue != ext.Venue || len(ext.Fills) == 0 {
						t.Fatal("bad continuation")
					}
					current[n-1].Fills = append(current[n-1].Fills, ext.Fills...)
				} else {
					ext.Fills = slices.Clone(ext.Fills)
					legs[k].External = append(current, ext)
				}
			}
		}
		entries = append(entries, got.Entries...)
		vouchers = append(vouchers, got.Evidence...)
		offset += p.Take
		if weight != p.Take || (offset == p.Total) != (p.NextCursor == "") || p.NextCursor != "" && !strings.HasPrefix(p.NextCursor, fmt.Sprintf("T.F1.%d.", offset)) {
			t.Fatal("gap or invalid cursor")
		}
		q.Cursor = p.NextCursor
		if q.Cursor == "" {
			break
		}
	}
	if offset != 1860 || !reflect.DeepEqual(legs, x.Legs) || !slices.Equal(entries, x.Entries) || !slices.Equal(vouchers, x.Evidence) {
		t.Fatal("lost facts, changed order, or merged equal fill IDs across venues")
	}
}

func TestTraceScope(t *testing.T) {
	s, q, x := opAdmin(), ops.Query{Resource: "traces", ID: "O1"}, traceFixture()
	first, err := traceDelivery(s, q, x)
	if err != nil || first.Page == nil || first.Page.NextCursor == "" {
		t.Fatal("missing first cursor")
	}
	q.Cursor = first.Page.NextCursor
	reject := func(a ops.Operator, v ops.Query, y ops.Trace) {
		t.Helper()
		got, e := traceDelivery(a, v, y)
		if e == nil || e.Error() != "VERSION_CONFLICT" || got.OrderID != "" || got.Page != nil {
			t.Fatalf("must reject stale continuation %v", e)
		}
	}
	for _, change := range []func(*ops.Operator){
		func(o *ops.Operator) { o.Actor = "other" }, func(o *ops.Operator) { o.Entity = "other" }, func(o *ops.Operator) { o.Revision++ },
		func(o *ops.Operator) {
			o.Grants = slices.DeleteFunc(slices.Clone(o.Grants), func(g string) bool { return g == "EXTERNAL_READ" })
		},
		func(o *ops.Operator) {
			o.Grants = slices.DeleteFunc(slices.Clone(o.Grants), func(g string) bool { return g == "CASH_READ" })
		},
		func(o *ops.Operator) {
			o.Grants = slices.DeleteFunc(slices.Clone(o.Grants), func(g string) bool { return g == "RECON_READ" })
		},
	} {
		a := s
		change(&a)
		reject(a, q, x)
	}
	bad := q
	bad.ID = "H-2"
	reject(s, bad, x)
	for _, invalid := range []string{"a", strings.Replace(q.Cursor, "T.F1.", "L.F1.", 1), q.Cursor + "x", traceCursor(first.Page.Snapshot, 0), traceCursor(first.Page.Snapshot, first.Page.Total)} {
		bad = q
		bad.Cursor = invalid
		reject(s, bad, x)
	}
	for _, change := range []func(*ops.Trace){
		func(v *ops.Trace) { v.Legs[1].External[0].Fills[48].Price = "99.2" },
		func(v *ops.Trace) { v.Entries[600].Credit = "other" },
		func(v *ops.Trace) { v.Evidence[614].Amount = "2" },
		func(v *ops.Trace) {
			v.Batch.Findings[0].Notes = append(v.Batch.Findings[0].Notes, ops.Note{Proof: "proof-B"})
		},
		func(v *ops.Trace) { v.Batch.Cursors[0].Cursor = "cut-2" },
	} {
		y := traceFixture()
		change(&y)
		reject(s, q, y)
	}
	reject(s, q, ops.Trace{OrderID: "O1"})
}

func TestTraceBodyLimit(t *testing.T) {
	s, q := opAdmin(), ops.Query{Resource: "traces", ID: "O1"}
	x := ops.Trace{OrderID: "O1", Entries: []ops.Entry{{ID: "J-1"}}}
	x.Entries[0].Source = strings.Repeat("a", 65536-len(reviewOutput(t, x)))
	y, err := traceDelivery(s, q, x)
	if err != nil || y.Page != nil || len(reviewOutput(t, y)) != 65536 {
		t.Fatal("exactly 64 KiB must still use the original contract")
	}
	x.Entries[0].Source += "b"
	_, err = traceDelivery(s, q, x)
	if err == nil || err.Error() != "REPORT_TOO_LARGE" {
		t.Fatal("an indivisible row must never disappear")
	}
	_, err = fitTrace(ops.Trace{}, ops.TracePage{Total: math.MaxInt32 + 1})
	if err == nil || err.Error() != "REPORT_TOO_LARGE" {
		t.Fatal("unsafe counter")
	}
	x.Party = string([]byte{0xff})
	if _, err = traceDelivery(s, q, x); !errors.Is(err, ErrInvalid) {
		t.Fatal("invalid wire text")
	}
	x = ops.Trace{OrderID: "O1", Entries: make([]ops.Entry, 1500)}
	page, err := traceDelivery(s, q, x)
	if err != nil || page.Page == nil || page.Page.Take != 400 || len(page.Entries) != 400 {
		t.Fatal("cap each page even for tiny rows")
	}
}
