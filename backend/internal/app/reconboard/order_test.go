package reconboard

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

func TestOrderIdentityProjection(t *testing.T) {
	cut := fixture(t).Report.Cut
	big := strings.Repeat("9", 38)
	rows := []struct{ kind, field, expected, observed, stored string }{
		{"ORDER", "REMOTE_ID", "123", "123.0", "0"},
		{"FILL", "ORDER_ID", "0.000000000000000001", big, big[:37] + "8." + strings.Repeat("9", 18)},
		{"FILL", "FEE", "0.1", "0.11", "0.01"},
	}
	for _, row := range rows {
		src := recon.Source{Venue: "venue", Account: "account"}
		key := recon.Key{Kind: row.kind, Asset: "EUR/USD", Reference: "external", Field: row.field}
		trace := "H8"
		if row.kind == "FILL" {
			trace += "/F1"
		}
		m := recon.Metric{Check: recon.Order, Trace: trace, Source: src, Datum: recon.Datum{Key: key, Value: row.expected}}
		req := recon.Request{Entity: cut.Entity, Reference: "test", Actor: "agent", Owner: "fin", CutID: cut.ID,
			Sheets: []recon.Sheet{{Entity: cut.Entity, CutUS: cut.At.UnixMicro(), Source: src, Cursor: "end",
				Rows: []recon.Datum{{Key: key, Value: row.observed}}}}}
		report, err := recon.Compare(cut, []recon.Metric{m}, req)
		if err != nil || len(report.Findings) != 1 || report.Findings[0].Difference != row.stored {
			t.Fatalf("historical comparison changed: %+v %v", report, err)
		}
		p := mustBoard(t, Frame{RunID: 7, Metrics: []recon.Metric{m}, Report: report})
		raw, ok := p.Issue("D-7-1")
		if !ok || raw.Difference == nil || *raw.Difference != row.stored {
			t.Fatal("correction input lost original evidence")
		}
		legacy := digest(raw)
		for _, view := range []string{"layer", "currency", "issues"} {
			page, err := p.Select(Query{Batch: "B-7", Layer: Order, Asset: key.Asset, View: view}, "agent", 1)
			if err != nil || len(page.Items) != 1 {
				t.Fatal(page, err)
			}
			line := page.Items[0]
			if line.Severity != Red || line.Reason != Difference || line.Expected != row.expected || line.Observed != row.observed ||
				line.Binding() != legacy || raw.Binding() != legacy || report.Findings[0].Difference != row.stored || p.Items[0].Difference == nil {
				t.Fatal("display changed the sealed finding", line)
			}
			data, err := json.Marshal(line)
			if err != nil || strings.Contains(string(data), "identityDiff") {
				t.Fatal("private binding escaped", string(data), err)
			}
			if row.field == "FEE" {
				if line.Difference == nil || *line.Difference != row.stored {
					t.Fatal("lost monetary delta", line)
				}
			} else if line.Difference != nil || !strings.Contains(string(data), `"difference":null`) {
				t.Errorf("%s exposed arithmetic on opaque IDs in %s", row.field, view)
			}
		}
	}
}

func TestOrderKeysAndOrigins(t *testing.T) {
	order := recon.Metric{Check: recon.Order, Trace: "H7", Source: recon.Source{Venue: "src", Account: "demo"},
		Datum: recon.Datum{Key: recon.Key{Kind: "ORDER", Asset: "EUR/USD", Reference: "client-a", Field: "STATE"}, Value: "FILLED"}}
	fill := order
	fill.Trace, fill.Kind, fill.Reference, fill.Field, fill.Value = "H7/F14", "FILL", "trade-a", "FEE", "0.1"
	local := order
	local.Kind, local.Reference, local.Source, local.Field = "LOCAL", "H7", recon.Source{}, "SUM"
	f := Frame{Metrics: []recon.Metric{fill, order, local, fill}, OrderSources: map[string]OrderSource{
		"H7":     {OrderKind: "FX", Kind: "ORDER", Pair: "EUR/USD", Venue: "src", Account: "demo", Reference: "client-a"},
		"H7/F14": {OrderKind: "FX", Kind: "FILL", Pair: "EUR/USD", Venue: "src", Account: "demo", Reference: "trade-a"},
	}}
	for _, key := range []string{"H8a", "H-8", "H08", "H0", "H8/F0", "H8/F020", "H8/F20/F3", "H8/", "H8/F9223372036854775807", "H9223372036854775807", "B1/H8/S1"} {
		invalid := fill
		invalid.Trace = key
		f.Metrics = append(f.Metrics, invalid)
	}
	other := order
	other.Check, other.Trace = recon.Stock, "H9"
	f.Metrics = append(f.Metrics, other)
	ids, fills := f.OrderKeys()
	if !slices.Equal(ids, []int64{7}) || !slices.Equal(fills, []int64{14}) {
		t.Fatal(ids, fills)
	}
	for _, m := range []recon.Metric{order, fill, local} {
		if f.orderKind(m) != "FX" {
			t.Fatal("trusted FX input missing")
		}
	}
	local.Field = "REVIEW"
	if f.orderKind(local) != "FX" {
		t.Fatal("local review")
	}
	for _, mutate := range []func(*recon.Metric){
		func(m *recon.Metric) { m.Asset = "GBP/USD" },
		func(m *recon.Metric) { m.Check = recon.Stock },
		func(m *recon.Metric) { m.Trace = "H7" },
		func(m *recon.Metric) { m.Venue = "other" },
		func(m *recon.Metric) { m.Account = "other" },
		func(m *recon.Metric) { m.Reference = "same-description" },
		func(m *recon.Metric) { m.Kind = "ORDER" },
		func(m *recon.Metric) { m.Trace = "H7/F15" },
		func(m *recon.Metric) {
			m.Kind = "LOCAL"
			m.Reference = m.Trace
			m.Source = recon.Source{}
			m.Field = "SUM"
		},
	} {
		x := fill
		mutate(&x)
		if f.orderKind(x) != "" {
			t.Fatal("unproven fill route")
		}
	}
	for _, mutate := range []func(*recon.Metric){
		func(m *recon.Metric) { m.Venue = "src" },
		func(m *recon.Metric) { m.Account = "demo" },
		func(m *recon.Metric) { m.Reference = "other" },
		func(m *recon.Metric) { m.Field = "FEE" },
	} {
		x := local
		mutate(&x)
		if f.orderKind(x) != "" {
			t.Fatal("unexpected local field")
		}
	}
	known := f.OrderSources[order.Trace]
	for _, mutate := range []func(*OrderSource){
		func(x *OrderSource) { x.OrderKind = "UNKNOWN" },
		func(x *OrderSource) { x.Venue = "" },
		func(x *OrderSource) { x.Account = "" },
		func(x *OrderSource) { x.Reference = "" },
	} {
		x := known
		mutate(&x)
		f.OrderSources[order.Trace] = x
		if f.orderKind(local) != "" {
			t.Fatal("incomplete dispatch identity")
		}
	}
}

func TestOrderPresentationAndBinding(t *testing.T) {
	f := fixture(t)
	// The fixture contains an external-only H2, which must not become a
	// trusted route, even if an order with that number exists today.
	f.OrderSources = map[string]OrderSource{"H2": {OrderKind: "SPOT", Kind: "ORDER", Venue: "alpha", Account: "cex", Reference: "H2", Pair: "ETH/USD"}}
	p := mustBoard(t, f)
	for _, line := range p.Items {
		if line.OrderKind != "" {
			t.Fatal("external-only row linked")
		}
	}
	hidden := Line{ID: "D-7-1", Code: recon.Order, Reference: "H2", Field: "FEE", Version: "1"}
	visible := hidden
	visible.OrderKind = "SPOT"
	if hidden.Binding() != visible.Binding() {
		t.Fatal("display label invalidated correction")
	}
	visible.Expected = "different"
	if hidden.Binding() == visible.Binding() {
		t.Fatal("failed to bind the original amount")
	}
	data, e := json.Marshal(hidden)
	if e != nil {
		t.Fatal(e)
	}
	var fields map[string]any
	if json.Unmarshal(data, &fields) != nil {
		t.Fatal("invalid JSON")
	}
	if _, ok := fields["orderKind"]; ok {
		t.Fatal("legacy shape changed")
	}
	p.Items = []Line{hidden, hidden}
	q := Query{Batch: p.Batch, Limit: 1}
	first, e := p.Select(q, "viewer", 1)
	if e != nil || first.NextCursor == "" {
		t.Fatal(first, e)
	}
	p.Items[1].OrderKind = "FX"
	q.Cursor = first.NextCursor
	if _, e = p.Select(q, "viewer", 1); e == nil {
		t.Fatal("route changed without invalidating cursor")
	}
}
