//go:build integration

package integration

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

func TestOpsTraceReference(t *testing.T) {
	// A trade identifier is opaque venue data. It may contain separators
	// that do not belong in a URL path or a local operation ID.
	suffix := ".lp:1/" + strings.Repeat("x", 108)
	reference := "T0000000000001" + suffix
	if len(reference) != 128 {
		t.Fatal("fixture must hit the exact wire boundary")
	}
	d, c, order, external := largeTraceFixture(t, suffix)
	query := "/ops/v1/traces?reference=" + url.QueryEscape(reference)
	read := func(path string) ops.Trace {
		t.Helper()
		raw, request := c.call(t, "GET", path, nil, 200)
		var v ops.Trace
		requireOK(t, json.Unmarshal(raw, &v))
		if len(raw) > 64<<10 || v.OrderID != order.OrderID || v.Page == nil || v.Page.Total != 2242 || v.Page.FillCount != 560 {
			t.Fatal("reference did not resolve to the authorized order")
		}
		expect(t, d.b, `(SELECT count(*)=2 AND bool_and(resource='traces' AND principal='finance' AND action='OPS_VIEW' AND site='ops')
			FROM access_events WHERE request_id=$1)`, request)
		return v
	}
	first := read(query)
	if first.Page.Offset != 0 || first.Page.NextCursor == "" || len(first.Legs) != 1 || len(first.Legs[0].External) != 1 {
		t.Fatal("missing first window")
	}
	head := first.Legs[0].External[0]
	if head.ID != external || len(head.Fills) == 0 || head.Fills[0].FillID != reference {
		t.Fatal("trade ID was normalized or shortened")
	}
	next := read(query + "&cursor=" + url.QueryEscape(first.Page.NextCursor))
	if next.Page.Offset != first.Page.Take || next.Page.Snapshot != first.Page.Snapshot {
		t.Fatal("second window did not use the original reference")
	}
	// A different valid reference resolves to this very same order. Its
	// continuation must still be rejected, even though both are visible.
	raw, _ := c.call(t, "GET", "/ops/v1/traces?reference="+external+"&cursor="+url.QueryEscape(first.Page.NextCursor), nil, 409)
	var issue ops.Failure
	requireOK(t, json.Unmarshal(raw, &issue))
	if issue.Code != "VERSION_CONFLICT" || bytes.Contains(raw, []byte(reference)) {
		t.Fatal("switched reference or disclosed original")
	}
	c.call(t, "GET", query[:len(query)-1], nil, 404)
	c.call(t, "GET", query+"x", nil, 400)
	scoped := opsAdmin()
	scoped.Grants = []string{"RISK_READ"}
	opsGet(t, d, scoped, ops.Query{Resource: "traces", ID: reference}, "NOT_FOUND")
	assertPending(t, d.b, btcRisk, "0.1944", "0")
}
