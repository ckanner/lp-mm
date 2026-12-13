//go:build integration

package integration

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Exercise a managed customer trade so the hedge links to the customer's
// exact risk revision. A standalone hedge position cannot prove this join.
func largeTraceFixture(t *testing.T, firstSuffix string) (*database, *obTLS, orders.Receipt, string) {
	t.Helper()
	b := boardSetup(t)
	d, ctx := b.database, t.Context()
	for _, name := range []string{"00031_ops_recon", "00032_ops_ledger", "00033_ops_payments"} {
		extendSchema(t, d, name)
	}
	b.approval.Sources[0].FeeRate = "0.001"
	requireOK(t, b.importPolicy(t, b.approval))
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	s := b.scope
	publishOrderBook(t, d, key, s.Live[key], 2, "99.9", [2]string{"100", "1"})
	store := postgres.New(d.a)
	trading := postgres.Desk{Trading: store, Snapshot: func(entity string) desk.Inputs {
		if entity != s.Entity {
			return desk.Inputs{}
		}
		return desk.Inputs{Live: s.Live, Observations: s.Observations, Controls: s.Controls, BrokerLimits: s.BrokerLimits}
	}}
	buyer := consoleClient()
	buyer.Role = id.Customer
	user := consoleSubject(t, d, buyer, true)
	ticket := user.login(t)
	run := func(in desk.Input) desk.Output {
		t.Helper()
		in.Target = buyer.Account
		req := user.request
		req.RequestID = rand.Text()
		out, err := trading.Run(ctx, req, user.Rules, ticket, in)
		requireOK(t, err)
		return out
	}
	q := run(desk.Input{Task: desk.Quote, Quote: orders.Request{Pair: key.Pair, Side: "BUY", Quantity: "0.2"}}).Quote
	order := run(desk.Input{Task: desk.Place, Intent: orders.Intent{ClientOrderID: "trace-large", QuoteID: q.QuoteID, Quantity: "0.2", SeenPrice: "100.21"}}).Receipt
	if order.OrderID != "O1" || order.QuoteID != q.QuoteID || order.Amount != "20.05" || order.Replay || order.Mismatch {
		t.Fatal("expected the original customer trade")
	}

	req := hedgeContract(t, btcRisk, s.Live[key])
	req.Routes[0].Revision = 1
	req.Routes[0].Rules.Quantity.Step = units(t, "0.00001")
	apply(ctx, d.a, reserveHedge(req, &postgres.HedgeResult{})).check(t, nil, false)
	report := hedgeReport(t, d, req)
	fill := report.Fills[0]
	fill.Quantity, fill.Fee, fill.FeeAsset = units(t, "0.00001"), amount.Decimal{}, ""
	report.Evidence.Filled = units(t, "0.0056")
	report.Fills = make([]venue.Fill, 560)
	for i := range report.Fills {
		fill.TradeID = fmt.Sprintf("T%013d", len(report.Fills)-i)
		if i == len(report.Fills)-1 {
			fill.TradeID += firstSuffix
		}
		report.Fills[i] = fill
	}
	external := externalID(t, d)
	apply(ctx, d.a, importExternal(external, "isolated-verifier", "checked-original-2", report)).check(t, nil, false)
	profile := consoleAdmin()
	profile.Grants = append(profile.Grants, "REGISTRY_READ", "OPS_CONTEXT")
	client := obStart(t, consoleSubject(t, d, profile, true), store, obVectors(t))
	path := "/ops/v1/external-orders/" + external + "/review"
	preview := reviewWindow(t, reviewHTTP(t, client, path, nil, ""), "")
	if preview.Page.PreviewCount != 560 || preview.Page.BookedCount != 0 || preview.Held != "0.2" || preview.Proof != "checked-original-2" {
		t.Fatal("independent report not pending in full")
	}
	command := ops.Review{ExternalID: external, OperationID: "review-trace", ExpectedVersion: preview.Revision, Proof: preview.Proof, Reason: "verified against independent observation"}
	// As in TestOpsReviewLarge, only the write of 560 journals gets a
	// separate timeout under race instrumentation. Reads keep the default.
	ordinary := client.client.Timeout
	client.client.Timeout = 45 * time.Second
	receipt := reviewHTTP(t, client, path, &command, "")
	client.client.Timeout = ordinary
	booked := reviewArchiveWithFirst(t, client, receipt, command.OperationID, false, "T0000000000001"+firstSuffix)
	if booked.Confirmed != "0.0056" || booked.Held != "0.1944" || booked.Released != "0" {
		t.Fatal("unexpected total or residual hold")
	}
	return d, client, order, external
}

func checkLargeTrace(t *testing.T, tr ops.Trace, order orders.Receipt, external string) {
	t.Helper()
	if tr.OrderID != order.OrderID || tr.QuoteID != order.QuoteID || tr.Party != "client" || tr.Pair != order.Pair ||
		tr.Quantity != order.Quantity || tr.Amount != order.Amount || len(tr.Legs) != 1 || len(tr.Legs[0].External) != 1 {
		t.Fatal("broken customer trade linkage")
	}
	h := tr.Legs[0].External[0]
	if h.ID != external || h.Held != "0.1944" || h.Confirmed != "0.0056" || len(h.Fills) != 560 ||
		len(tr.Evidence) != 560 || len(tr.Entries) != 1122 {
		t.Fatalf("unexpected trace totals: %d fills, %d vouchers, %d journal pairs", len(h.Fills), len(tr.Evidence), len(tr.Entries))
	}
	seen := map[string]bool{}
	vouchers := map[string]int{}
	for _, v := range tr.Evidence {
		if v.Asset != "BTC" || v.Amount != "0.00001" || !strings.HasPrefix(v.ID, "V-") || seen[v.ID] {
			t.Fatal("incorrect fill voucher")
		}
		seen[v.ID] = true
		vouchers[v.Source]++
	}
	entries := map[[2]string]int{}
	for _, e := range tr.Entries {
		if !strings.HasPrefix(e.ID, "J-") || seen[e.ID] {
			t.Fatal("missing or repeated entry ID")
		}
		seen[e.ID] = true
		if e.Source != order.OrderID {
			if e.Asset == "BTC" && (e.Amount != "0.00001" || e.Debit != "inventory" || e.Credit != "desk") ||
				e.Asset == "USDT" && (e.Amount != "0.001" || e.Debit != "desk" || e.Credit != "inventory") {
				t.Fatal("wrong booking for a venue fill")
			}
		}
		entries[[2]string{e.Source, e.Asset}]++
	}
	for i, f := range h.Fills {
		if f.FillID != fmt.Sprintf("T%013d", i+1) || f.Proof != "checked-original-2" || f.Quantity != "0.00001" || f.Price != "100" ||
			vouchers[f.FillID] != 1 || entries[[2]string{f.FillID, "BTC"}] != 1 || entries[[2]string{f.FillID, "USDT"}] != 1 {
			t.Fatalf("incomplete or duplicate association at fill %d", i+1)
		}
	}
	if entries[[2]string{order.OrderID, "BTC"}] != 1 || entries[[2]string{order.OrderID, "USDT"}] != 1 {
		t.Fatal("missing original customer journal")
	}
}

// Every window repeats the original order and leg. An external order is
// present only while this page intersects its fills, then entries and
// vouchers continue independently of the presence of the external order.
func largeTracePage(t *testing.T, client *obTLS, order orders.Receipt, ref, cursor string, offset int) (ops.Trace, int) {
	t.Helper()
	path := "/ops/v1/traces/" + ref
	if cursor != "" {
		path += "?cursor=" + cursor
	}
	raw, _ := client.call(t, "GET", path, nil, 200)
	if len(raw) > 64<<10 || bytes.Contains(raw, []byte("isolated-verifier")) {
		t.Fatal("oversize or non-public trace")
	}
	var tr ops.Trace
	requireOK(t, json.Unmarshal(raw, &tr))
	// Observation times may advance on each read, unlike the pinned facts.
	us, err := strconv.ParseInt(tr.Revision, 10, 64)
	if err != nil || tr.AsOf != time.UnixMicro(us).UTC().Format("2006-01-02T15:04:05.000Z") ||
		tr.ServerTime < tr.AsOf || tr.ExpiresAt <= tr.AsOf {
		t.Fatal("invalid page observation")
	}
	if tr.OrderID != order.OrderID || tr.QuoteID != order.QuoteID || tr.Pair != order.Pair || tr.Party != "client" ||
		tr.Quantity != order.Quantity || tr.Side != order.Side || tr.Price != order.Price || tr.Amount != order.Amount ||
		tr.FilledAt != order.FilledAt.UTC().Format("2006-01-02T15:04:05.000Z") || tr.ObligationID != "S-1" ||
		len(tr.Legs) != 1 || tr.Legs[0].Type != "SPOT" || tr.Legs[0].ID != "L-1-SPOT" || tr.Legs[0].Pair != order.Pair ||
		tr.Legs[0].Quantity != order.Quantity || tr.Batch != nil {
		t.Fatal("page did not resolve to the original customer order and spot leg")
	}
	p := tr.Page
	if p == nil || p.Offset != offset || p.Take <= 0 || p.Take > 400 || p.Total != 2242 || p.OrderCount != 1 ||
		p.FillCount != 560 || p.EntryCount != 1122 || p.EvidenceCount != 560 || p.Snapshot == "" {
		t.Fatalf("inconsistent counts at offset %d", offset)
	}
	end := offset + p.Take
	hex := regexp.MustCompile("^[0-9a-f]{64}$")
	if end > p.Total || end == p.Total && p.NextCursor != "" {
		t.Fatal("trace cursor past the final record")
	}
	if end < p.Total {
		hash, ok := strings.CutPrefix(p.NextCursor, "T.F1."+strconv.Itoa(end)+".")
		if !ok || !hex.MatchString(hash) {
			t.Fatal("missing or non-contiguous trace cursor")
		}
	}
	overlap := func(start, stop int) int { return max(0, min(end, stop)-max(offset, start)) }
	fills := overlap(0, 560)
	rows := tr.Legs[0].External
	if rows == nil || tr.Entries == nil || tr.Evidence == nil ||
		len(rows) != min(1, fills) || fills != 0 && len(rows[0].Fills) != fills ||
		len(tr.Entries) != overlap(560, 1682) || len(tr.Evidence) != overlap(1682, 2242) {
		t.Fatalf("slice does not match the advertised range [%d,%d)", offset, end)
	}
	return tr, len(raw)
}

func traceCursorConflict(t *testing.T, d *database, client *obTLS, ref, cursor string) {
	t.Helper()
	raw, request := client.call(t, "GET", "/ops/v1/traces/"+ref+"?cursor="+cursor, nil, 409)
	var failure struct {
		ops.Failure
		RequestID string `json:"requestId"`
	}
	requireOK(t, json.Unmarshal(raw, &failure))
	if failure.Code != "VERSION_CONFLICT" || failure.RequestID != request || len(raw) > 64<<10 || bytes.Contains(raw, []byte("checked-original-2")) {
		t.Fatal("invalid cursor did not return an isolated, traceable conflict")
	}
	expect(t, d.b, `(SELECT array_agg(outcome ORDER BY id)=ARRAY['ADMITTED','REJECTED']
		FROM access_events WHERE request_id=$1 AND entity_id='issuer' AND principal='finance'
		AND site='ops' AND action='OPS_VIEW' AND resource='traces' AND revision=1)`, request)
}

func TestOpsTraceLarge(t *testing.T) {
	d, client, order, external := largeTraceFixture(t, "")
	// No manual ANALYZE. The first read must work immediately after booking.
	start := time.Now()
	tr, peak := largeTracePage(t, client, order, order.OrderID, "", 0)
	cold := time.Since(start)
	first := tr.Page
	cursor := first.NextCursor
	pages := 1
	for offset := first.Take; offset < first.Total; {
		next, size := largeTracePage(t, client, order, order.OrderID, cursor, offset)
		if next.Page.Snapshot != first.Snapshot || next.Legs[0].Price != tr.Legs[0].Price {
			t.Fatal("mixed trace versions")
		}
		if rows := next.Legs[0].External; len(rows) != 0 {
			header, part := tr.Legs[0].External[0], rows[0]
			header.Fills, part.Fills = nil, nil
			if !reflect.DeepEqual(header, part) {
				t.Fatal("external order changed between pages")
			}
			h := &tr.Legs[0].External[0]
			h.Fills = append(h.Fills, rows[0].Fills...)
		}
		tr.Entries = append(tr.Entries, next.Entries...)
		tr.Evidence = append(tr.Evidence, next.Evidence...)
		offset += next.Page.Take
		cursor = next.Page.NextCursor
		peak = max(peak, size)
		pages++
	}
	tr.Page = nil
	checkLargeTrace(t, tr, order, external)
	whole, err := json.Marshal(tr)
	requireOK(t, err)
	fills, err := json.Marshal(tr.Legs[0].External[0].Fills)
	requireOK(t, err)
	if len(whole) <= 64<<10 || len(fills) <= 64<<10 {
		t.Fatal("fixture no longer exercises the original single-response failure")
	}
	t.Logf("T39 TLS first GET %v, %d pages, max %d bytes, recombined %d bytes, fills %d bytes", cold, pages, peak, len(whole), len(fills))
	for _, ref := range []string{tr.Evidence[len(tr.Evidence)-1].ID, tr.Entries[len(tr.Entries)-1].ID} {
		largeTracePage(t, client, order, ref, "", 0)
	}
	// Same trade, different reference. The cursor cannot switch access paths.
	traceCursorConflict(t, d, client, external, first.NextCursor)
	last := len(first.NextCursor) - 1
	digit := "0"
	if first.NextCursor[last] == '0' {
		digit = "1"
	}
	traceCursorConflict(t, d, client, order.OrderID, first.NextCursor[:last]+digit)
	assertPending(t, d.b, btcRisk, "0.1944", "0")
	expect(t, d.b, "(SELECT count(*)=560 FROM venue_fills) AND (SELECT count(*)=560 FROM journals WHERE event_kind='VENUE_FILL') AND NOT EXISTS (SELECT FROM ledger_accounts GROUP BY currency HAVING sum(balance)<>0)")
}
