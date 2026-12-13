//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/ut"

	"github.com/ckanner/lp-mm/backend/internal/adapters/httpapi"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

type auditListener struct{ net.Listener }

func (auditListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080} }

// Exercise the two actual Hertz route tables in memory. Each user logs in to
// the isolated primary, with the surface and legal entity fixed by its site.
type quoteAuditCall func(path, body string, status int) ([]byte, string)

func quoteAuditSite(t *testing.T, d *database, app postgres.Desk, p id.Profile) quoteAuditCall {
	t.Helper()
	user := consoleSubject(t, d, p, true)
	ticket := user.login(t)
	host := string(p.Surface()) + "." + p.Organization + ".localhost"
	b := httpapi.Browser{Site: p.Surface(), Origin: "https://" + host, Organization: p.Organization, Rules: user.Rules}
	var h *server.Hertz
	if b.Site == id.Platform {
		h = httpapi.Platform(auditListener{})
		requireOK(t, (httpapi.Trading{Browser: b, Run: app.Run}).Bind(h))
	} else {
		h = httpapi.Operations(auditListener{})
		requireOK(t, (httpapi.OpsConsole{Browser: b, Run: app.Trading.RunOperations}).Bind(h))
	}
	return func(path, body string, status int) ([]byte, string) {
		t.Helper()
		headers := []ut.Header{
			{Key: "Host", Value: host}, {Key: "Origin", Value: b.Origin}, {Key: "Content-Type", Value: "application/json"},
			{Key: "Cookie", Value: "__Host-lpmm-" + string(b.Site) + "=" + ticket.Cookie()}, {Key: "X-CSRF-Token", Value: ticket.CSRF()},
		}
		method := "GET"
		if body != "" {
			method = "POST"
			headers = append(headers, ut.Header{Key: "X-Account-ID", Value: "client"})
		}
		w := ut.PerformRequest(h.Engine, method, path, &ut.Body{Body: strings.NewReader(body), Len: len(body)}, headers...)
		ref := string(w.Header().Peek("X-Request-ID"))
		if w.Code != status || !id.ValidID(ref) || string(w.Header().Peek("Cache-Control")) != "no-store" {
			t.Fatalf("unexpected %s %s response %d, want %d", method, path, w.Code, status)
		}
		return w.Body.Bytes(), ref
	}
}

// W08 and W10 use the same protected log. No test-side rejection inserts:
// support receives exactly the opaque request ID shown to the customer.
func TestQuoteAuditJourney(t *testing.T) {
	d, _ := opsSchema(t)
	extendSchema(t, d, "00011_identity")
	ctx := t.Context()
	scope, _ := configureOrders(t, d)
	app := postgres.Desk{Trading: postgres.New(d.a), Snapshot: func(entity string) desk.Inputs {
		if entity != scope.Entity {
			t.Fatal("unexpected trading scope")
		}
		return desk.Inputs{Live: scope.Live, Observations: scope.Observations, Controls: scope.Controls}
	}}
	customer := consoleClient()
	customer.Role = id.Customer
	buyer := quoteAuditSite(t, d, app, customer)
	dealer := quoteAuditSite(t, d, app, id.Profile{Organization: "issuer", Principal: "dealer", Role: id.Trader, Accounts: customer.Accounts})
	profile := id.Profile{Organization: "issuer", Principal: "supervisor", Role: id.OpsReader,
		Grants: []string{"OPS_CONTEXT", "AUDIT_READ", "OPS_ALL_ACCOUNTS", "OPS_ALL_PARTIES", "RISK_READ"}}
	reader := quoteAuditSite(t, d, app, profile)
	limited := profile
	limited.Principal, limited.Grants = "partial", profile.Grants[:4]
	noRisk := quoteAuditSite(t, d, app, limited)
	profile.Organization = "other"
	apply(ctx, d.a, func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.PutBudget(ctx, postgres.BudgetEdit{Entity: "other", Actor: "treasury"}, dailyRule("500000"))
	}).check(t, nil, false)
	foreign := quoteAuditSite(t, d, app, profile)

	const inquiry = `{"pair":"BTC/USDT","side":"BUY","quantity":"0.05"}`
	type refusal struct{ ref, reason string }
	var attempts []refusal
	reject := func(public, private string) {
		t.Helper()
		body, ref := buyer("/v1/quotes", inquiry, 422)
		var problem map[string]string
		requireOK(t, json.Unmarshal(body, &problem))
		if !reflect.DeepEqual(problem, map[string]string{"code": public, "requestId": ref}) {
			t.Fatal("unexpected customer refusal or private details", public)
		}
		attempts = append(attempts, refusal{ref, private})
		expect(t, d.b, `(SELECT count(*)=1 AND bool_and(event=$2 AND actor='alice' AND channel='CUSTOMER') FROM trading_audit WHERE reference=$1)
 AND (SELECT array_agg(outcome ORDER BY id)=ARRAY['ADMITTED','REJECTED']::text[] FROM access_events WHERE request_id=$1)
 AND NOT EXISTS(SELECT FROM order_quotes)`, ref, "REJECT_"+private)
	}
	src := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	key := catalog.Key{Entity: scope.Entity, Institution: scope.Institution, Pair: src.Pair}
	product := catalog.Product{Enabled: true, PrecisionSet: true, Spot: key.Pair, QuantityScale: 8, PriceScale: 2, AmountScale: 2,
		Settlement: catalog.Stable{Asset: "USDT", Approved: true, SettlementApproved: true, Source: "observed", HoldingLimit: "300000"},
		Hours:      catalog.Calendar{Sessions: []catalog.Window{{Start: 1, End: 2}}}}
	apply(ctx, d.a, instrumentWrite(key, product, 1, "operator")).check(t, nil, false)
	reject("MARKET_CLOSED", "QUOTE_MARKET_CLOSED")
	product.Hours = catalog.Calendar{Always: true}
	apply(ctx, d.a, instrumentWrite(key, product, 2, "operator")).check(t, nil, false)
	direction := grant("BTC")
	direction.Long = "0"
	apply(ctx, d.a, limitsFor("client", 1, direction)).check(t, nil, false)
	reject("LIMIT_EXCEEDED", "QUOTE_DIRECTION_LIMIT")
	apply(ctx, d.a, limitsFor("client", 2, grant("BTC"))).check(t, nil, false)
	good := scope.Controls[src.Pair]
	expired := good
	expired.Until = orderClock(t, d)
	scope.Controls[src.Pair] = expired
	reject("NO_QUOTE", "QUOTE_RISK_VALUATION")
	scope.Controls[src.Pair] = good
	open := func(prior int64, ttl time.Duration) {
		t.Helper()
		policy := feedPolicy()
		policy.TTL = ttl
		apply(ctx, d.a, configureMarket(src, policy, prior)).check(t, nil, false)
		gen, err := app.Trading.OpenFeed(ctx, src)
		requireOK(t, err)
		scope.Live[src] = gen
	}
	open(1, 500*time.Millisecond)
	reject("NO_QUOTE", "QUOTE_NO_ROUTE")
	publishOrderBook(t, d, src, scope.Live[src], 1, "69990", [2]string{"70000", "1"})
	_, err := d.b.Exec(ctx, "SELECT pg_sleep(0.5)")
	requireOK(t, err)
	reject("NO_QUOTE", "QUOTE_BOOK_STALE")

	// Recovery permits a new quote and a separately authorized adjustment.
	// Neither operation is an order. Neither rewrites an earlier refusal.
	open(2, time.Minute)
	publishOrderBook(t, d, src, scope.Live[src], 1, "69990", [2]string{"70000", "1"})
	initial, _ := buyer("/v1/quotes", inquiry, 200)
	var base, child struct{ QuoteID string }
	requireOK(t, json.Unmarshal(initial, &base))
	manual := fmt.Sprintf(`{"targetId":"client","quoteId":%q,"quantity":"0.05","price":"70050","reason":"按客户授权改价"}`, base.QuoteID)
	adjusted, _ := dealer("/v1/trader/quotes/manual", manual, 200)
	requireOK(t, json.Unmarshal(adjusted, &child))
	if child.QuoteID == "" || child.QuoteID == base.QuoteID {
		t.Fatal("missing distinct adjustment")
	}
	expect(t, d.b, `(SELECT count(*)=7 FROM trading_audit) AND (SELECT count(*)=2 FROM order_quotes)
 AND NOT EXISTS(SELECT FROM order_receipts) AND NOT EXISTS(SELECT FROM customer_trades)`)

	// Older trading subjects are independent of current account IDs.
	// The same request number may exist in two different institutions.
	for _, party := range []string{"client.1:HK", "client.1:US"} {
		legacy := scope
		legacy.Institution, legacy.Actor = party, "dealer.2:US"
		requireOK(t, app.Trading.WithinFacts(ctx, func(f *postgres.Facts) error {
			return f.RecordTradeRejection(ctx, legacy, "legacy-ref", "NO_QUOTE")
		}))
	}

	// Authorization logs, meter counters and session idle times legitimately
	// advance on reads. Compare business facts from a second connection.
	before := quoteAuditFacts(t, d)
	const logPath = "/ops/v1/audit-log?scope=trading"
	lookup := func(call quoteAuditCall, filter string, n int) []ops.LogEntry {
		t.Helper()
		raw, _ := call(logPath+filter, "", 200)
		var page ops.AuditLog
		requireOK(t, json.Unmarshal(raw, &page))
		if page.AsOf == "" || page.NextCursor != "" || page.Items == nil || len(page.Items) != n {
			t.Fatalf("wrong audit count %d, want %d", len(page.Items), n)
		}
		return page.Items
	}
	for _, attempt := range attempts {
		filter := "&resourceId=" + attempt.ref
		row := lookup(reader, filter, 1)[0]
		if row.Actor != "alice" || row.Section != "trading" || row.ResourceID != attempt.ref || row.Result != "DENIED" ||
			row.Kind != "REJECT_"+attempt.reason || row.Reason != attempt.reason || row.Trade == nil || row.Trade.Adjustment != nil ||
			row.Trade.Channel != "CUSTOMER" || row.Trade.Party != "client" || row.Trade.Subject != "client" {
			t.Fatal("incorrect request ID, cause or customer attribution", attempt.reason)
		}
		expect(t, d.b, `(SELECT 'T'||id=$2 FROM trading_audit WHERE reference=$1)`, attempt.ref, row.Trade.EventID)
		lookup(foreign, filter, 0)
		lookup(reader, filter+"&party=another", 0)
	}
	lookup(reader, "&actor=alice&party=client", 5)
	const legacyFilter = "&actor=dealer.2%3AUS&resourceId=legacy-ref"
	lookup(reader, legacyFilter, 2)
	history := lookup(reader, legacyFilter+"&party=client.1%3AHK", 1)[0]
	if history.Trade == nil || history.Trade.Party != "client.1:HK" || history.Actor != "dealer.2:US" {
		t.Fatal("wrong historical trading institution")
	}
	lookup(reader, legacyFilter+"&party=client.1", 0)
	lookup(foreign, legacyFilter+"&party=client.1%3AHK", 0)
	noRisk(logPath+legacyFilter+"&party=client.1%3AHK", "", 403)
	lookup(reader, "&actor=dealer&resourceId="+attempts[0].ref, 0)
	lookup(reader, "&action=REJECT_QUOTE_DIRECTION_LIMIT&resourceId="+attempts[0].ref, 0)
	row := lookup(reader, "&actor=dealer&resourceId="+base.QuoteID+"&action=QUOTE_ADJUSTED", 1)[0]
	want := ops.QuoteAdjustment{ParentID: base.QuoteID, Pair: key.Pair, Side: "BUY", PriorPrice: "70070", Price: "70050", Quantity: "0.05"}
	if row.ResourceID != child.QuoteID || row.Actor != "dealer" || row.Trade == nil || row.Trade.Channel != "TRADER" ||
		row.Reason != "按客户授权改价" || row.Result != "SUCCESS" || !reflect.DeepEqual(row.Trade.Adjustment, &want) {
		t.Fatal("incorrect override lineage or terms")
	}
	lookup(foreign, "&resourceId="+child.QuoteID, 0)
	// A genuine audit reader can still query the ordinary operations log,
	// but a known inquiry ID grants no access to its trading-only reason.
	inquiryID := attempts[0].ref
	ordinary, _ := noRisk("/ops/v1/audit-log?scope=operations&resourceId="+inquiryID, "", 200)
	var standard ops.AuditLog
	requireOK(t, json.Unmarshal(ordinary, &standard))
	if standard.Items == nil || len(standard.Items) != 0 || standard.NextCursor != "" {
		t.Fatal("trading rejection visible in ordinary audit")
	}
	denied, ref := noRisk(logPath+"&resourceId="+inquiryID, "", 403)
	var failure map[string]string
	requireOK(t, json.Unmarshal(denied, &failure))
	if !reflect.DeepEqual(failure, map[string]string{"code": "FORBIDDEN", "currentVersion": "", "requestId": ref}) {
		t.Fatal("missing rejection or unauthorized reason")
	}
	expect(t, d.b, `(SELECT array_agg(outcome ORDER BY id)=ARRAY['ADMITTED','REJECTED']::text[]
 FROM access_events WHERE principal='partial' AND request_id=$1)`, ref)
	if before != quoteAuditFacts(t, d) {
		t.Fatal("audit lookup changed business facts")
	}
}

func quoteAuditFacts(t *testing.T, d *database) string {
	t.Helper()
	var digest string
	requireOK(t, d.b.QueryRow(t.Context(), `SELECT encode(sha256(convert_to(jsonb_build_array(
 (SELECT jsonb_agg(a ORDER BY id) FROM trading_audit a),
 (SELECT jsonb_agg(q ORDER BY quote_id) FROM order_quotes q),
 (SELECT jsonb_agg(l ORDER BY id) FROM ledger_accounts l),
 (SELECT jsonb_agg(j ORDER BY id) FROM journals j),
 (SELECT jsonb_agg(c ORDER BY id) FROM capacity_usage c),
 (SELECT jsonb_agg(p ORDER BY entity_id,instrument) FROM positions p),
 (SELECT count(*) FROM order_receipts), (SELECT count(*) FROM customer_trades),
 (SELECT count(*) FROM ops_commands), (SELECT count(*) FROM venue_orders))::text,'UTF8')),'hex')`).Scan(&digest))
	return digest
}
