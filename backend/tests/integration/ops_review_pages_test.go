//go:build integration

package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Exercise the TLS boundary, including the bytes actually delivered. Never
// print the response, authorization material or the original evidence.
func reviewHTTP(t *testing.T, c *obTLS, path string, cmd *ops.Review, want string) []byte {
	t.Helper()
	method, status := "GET", 200
	var body []byte
	if cmd != nil {
		method = "POST"
		var err error
		body, err = json.Marshal(cmd)
		requireOK(t, err)
	}
	switch want {
	case "UNAUTHENTICATED":
		status = 401
	case "NOT_FOUND":
		status = 404
	case "FORBIDDEN":
		status = 403
	case "VERSION_CONFLICT", "EXECUTION_MISMATCH":
		status = 409
	}
	b, _ := c.call(t, method, path, body, status)
	if len(b) > 56<<10 || bytes.Contains(b, []byte("isolated-verifier")) {
		t.Fatal("large or non-public response")
	}
	if want != "" {
		var failure ops.Failure
		requireOK(t, json.Unmarshal(b, &failure))
		if failure.Code != want {
			t.Fatal("wrong review outcome", failure.Code)
		}
	}
	return b
}

func reviewWindow(t *testing.T, b []byte, action string) ops.ReviewCase {
	t.Helper()
	var x ops.ReviewCase
	if action != "" {
		r := ops.Receipt{Current: &x}
		requireOK(t, json.Unmarshal(b, &r))
		if r.Audit == nil || r.Audit.Kind != "EXTERNAL_REVIEW" || r.Audit.ResourceID != x.ExternalID || r.Audit.Version != x.Revision || r.OperationID != action || r.Audit.OperationID != action {
			t.Fatal("receipt page belongs to a different operation or version")
		}
	} else {
		requireOK(t, json.Unmarshal(b, &x))
	}
	if x.Page == nil || (action == "") != (x.Page.Source == "LIVE") {
		t.Fatal("wrong delivery domain")
	}
	return x
}

func reviewArchive(t *testing.T, c *obTLS, b []byte, action string, legacy bool) ops.ReviewCase {
	t.Helper()
	return reviewArchiveWithFirst(t, c, b, action, legacy, "T0000000000001")
}

func reviewArchiveWithFirst(t *testing.T, c *obTLS, b []byte, action string, legacy bool, firstTrade string) ops.ReviewCase {
	t.Helper()
	var first ops.ReviewCase
	for n := 0; n < 560; {
		row := reviewWindow(t, b, action)
		p := row.Page
		if n == 0 {
			first = row
			first.Fills = nil
		}
		if p.Offset != n || p.Take != min(50, 560-n) || p.BookedCount != 560 || p.PreviewCount != 0 || len(row.Fills) != p.Take ||
			p.Snapshot != first.Page.Snapshot || row.AsOf != first.AsOf || row.ClientID != first.ClientID || row.Preview != nil || row.Proof != "" ||
			(bytes.Contains(b, []byte("\"clientId\":")) == legacy) || (bytes.Contains(b, []byte("\"preview\":")) == legacy) {
			t.Fatal("mixed, truncated or reconstructed archived evidence", n)
		}
		first.Fills = append(first.Fills, row.Fills...)
		n += p.Take
		if (n == 560) != (p.NextCursor == "") {
			t.Fatal("receipt cursor skipped or repeated rows")
		}
		if n < 560 {
			b = reviewHTTP(t, c, "/ops/v1/operations/"+action+"?cursor="+p.NextCursor, nil, "")
		}
	}
	for i, f := range first.Fills {
		want := fmt.Sprintf("T%013d", i+1)
		if i == 0 {
			want = firstTrade
		}
		if f.FillID != want || f.Quantity != "0.00001" || f.Price != "100" || f.Proof != "checked-original-2" {
			t.Fatal("wrong immutable trade ordering or source", i)
		}
	}
	return first
}

func TestOpsReviewLarge(t *testing.T) {
	d := registrySchema(t)
	extendSchema(t, d, "00044_hedge_endings")
	ctx := t.Context()
	profile := consoleAdmin()
	profile.Grants = append(profile.Grants, "REGISTRY_READ", "OPS_CONTEXT")
	store := postgres.New(d.a)
	manager := consoleSubject(t, d, profile, true)
	client := obStart(t, manager, store, obVectors(t))
	stockFixture(t, d, "100")
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	req := hedgeRequest(t, d, btcRisk)
	req.Routes[0].Rules.Quantity.Step = units(t, "0.00001")
	var plan postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(req, &plan)).check(t, nil, false)
	r := hedgeReport(t, d, req)
	trade := r.Fills[0]
	trade.Quantity, trade.Fee, trade.FeeAsset = units(t, "0.00001"), amount.Decimal{}, ""
	r.Evidence.Filled = units(t, "0.0056")
	r.Fills = make([]venue.Fill, 560)
	for i := range r.Fills {
		trade.TradeID = fmt.Sprintf("T%013d", len(r.Fills)-i)
		r.Fills[i] = trade
	}
	id := externalID(t, d)
	path := "/ops/v1/external-orders/" + id + "/review"
	save := func(ref string) operation { return importExternal(id, "isolated-verifier", ref, r) }
	apply(ctx, d.a, save("checked-original-1")).check(t, nil, false)
	first := reviewWindow(t, reviewHTTP(t, client, path, nil, ""), "")
	if first.Preview == nil || first.Page.PreviewCount != 560 || first.Page.BookedCount != 0 || first.Requested != "0.2" || first.Held != "0.2" {
		t.Fatal("incomplete pending proof")
	}
	command := ops.Review{ExternalID: id, OperationID: "review-large", ExpectedVersion: first.Revision, Proof: first.Proof, Reason: "confirmed against source"}
	s := opsAdmin()
	s.Actor = profile.Principal
	// Real PG lock contention: the new proof commits before the operator
	// obtains the order lock. Version alone is insufficient to pin the proof.
	_, lost := d.contend(t, save("checked-original-2"), opsWrite(s, command, nil), false)
	opsWant(t, lost.err, "EVIDENCE_MISMATCH")
	reviewHTTP(t, client, path+"?cursor="+first.Page.NextCursor, nil, "VERSION_CONFLICT")
	expect(t, d.a, "NOT EXISTS(SELECT FROM ops_commands) AND NOT EXISTS(SELECT FROM venue_fills)")
	next := reviewWindow(t, reviewHTTP(t, client, path, nil, ""), "")
	if next.Revision != first.Revision || next.Proof != "checked-original-2" || next.Page.Snapshot == first.Page.Snapshot {
		t.Fatal("same-version change did not invalidate live snapshot")
	}
	for page, n := next, 0; n < 560; {
		if page.Preview == nil || page.Page.Snapshot != next.Page.Snapshot || page.Page.Offset != n || len(page.Preview.Fills) != min(50, 560-n) || len(page.Fills) != 0 {
			t.Fatal("incomplete pending response", n)
		}
		for _, f := range page.Preview.Fills {
			n++
			if f.FillID != fmt.Sprintf("T%013d", n) || f.Quantity != "0.00001" || f.Fee != "0" || f.FeeAsset != "" || f.Comparison != "NEW" {
				t.Fatal("wrong pending trade", n)
			}
		}
		if n < 560 {
			page = reviewWindow(t, reviewHTTP(t, client, path+"?cursor="+page.Page.NextCursor, nil, ""), "")
		}
	}
	command.Proof = next.Proof
	// The race detector instruments 560 distinct journals in one atomic write.
	// Bound this test client separately. Leave the Hertz server unchanged.
	ordinary := client.client.Timeout
	client.client.Timeout = 45 * time.Second
	receipt := reviewHTTP(t, client, path, &command, "")
	client.client.Timeout = ordinary
	replay := reviewHTTP(t, client, path, &command, "")
	lookup := "/ops/v1/operations/" + command.OperationID
	for _, raw := range [][]byte{replay, reviewHTTP(t, client, lookup, nil, "")} {
		if !bytes.Equal(raw, receipt) {
			var a, b any
			requireOK(t, json.Unmarshal(raw, &a))
			requireOK(t, json.Unmarshal(receipt, &b))
			u, _ := json.Marshal(a)
			v, _ := json.Marshal(b)
			if !bytes.Equal(u, v) {
				t.Fatal("issue and replay diverged")
			}
		}
	}
	reviewHTTP(t, client, path+"?cursor="+next.Page.NextCursor, nil, "VERSION_CONFLICT")
	booked := reviewArchive(t, client, receipt, command.OperationID, false)
	if booked.Confirmed != "0.0056" || booked.Held != "0.1944" || booked.Released != "0" || booked.ClientID != r.Evidence.Order.Key.ClientID {
		t.Fatal("wrong total after manual confirmation")
	}
	expect(t, d.a, "(SELECT count(*)=1 AND bool_and(jsonb_array_length(receipt->'current'->'fills')=560 AND octet_length(receipt::text)>65536 AND NOT (receipt->'current' ? 'page')) FROM ops_receipts)")
	// Change only the final trade of the next full independent observation.
	// The complete report must reach T22 even though it spans many windows.
	r.Fills[0].Price = units(t, "99.99")
	apply(ctx, d.a, save("checked-conflict")).check(t, nil, false)
	conflict := reviewWindow(t, reviewHTTP(t, client, path, nil, ""), "")
	if conflict.Page.BookedCount != 560 || conflict.Page.PreviewCount != 560 {
		t.Fatal("both sets must survive")
	}
	last := conflict
	for i := 0; i < 11; i++ {
		last = reviewWindow(t, reviewHTTP(t, client, path+"?cursor="+last.Page.NextCursor, nil, ""), "")
	}
	if last.Preview == nil || len(last.Fills) != 10 || len(last.Preview.Fills) != 10 || last.Preview.Fills[8].Comparison != "SAME" || last.Preview.Fills[9].Comparison != "DIFFERENT" || last.Preview.Fills[9].Price != "99.99" || last.Fills[9].Price != "100" || last.Page.NextCursor != "" {
		t.Fatal("last-page mismatch missing")
	}
	bad := ops.Review{ExternalID: id, OperationID: "review-freeze", ExpectedVersion: booked.Revision, Proof: conflict.Proof, Reason: "confirmed discrepancy"}
	for range 2 {
		reviewHTTP(t, client, path, &bad, "EXECUTION_MISMATCH")
	}
	frozen := reviewArchive(t, client, reviewHTTP(t, client, "/ops/v1/operations/"+bad.OperationID, nil, ""), bad.OperationID, false)
	if frozen.State != "UNVERIFIED" || frozen.Reason != "FILL_CONFLICT" || frozen.Held != booked.Held || frozen.Released != "0" || !slices.Equal(frozen.Fills, booked.Fills) {
		t.Fatal("conflicting source changed a posted fact or released an open order")
	}
	expect(t, d.a, "(SELECT count(*)=560 FROM venue_fills) AND (SELECT count(*)=560 FROM journals WHERE event_kind='VENUE_FILL') AND (SELECT count(*)=1 FROM hedge_reports WHERE review AND outcome='ALERT') AND (SELECT count(*)=2 FROM ops_commands) AND (SELECT held=19.47946 AND spent=0.56 FROM hedge_holds) AND (SELECT net=-0.2944 FROM positions) AND (SELECT available=99.44 FROM hedge_inventory WHERE asset='USDT')")
	trial, err := store.TrialBalance(ctx, "issuer")
	if err != nil || !trial.Balanced {
		t.Fatal("trial balance after quarantine", err)
	}
	prior := reviewWindow(t, reviewHTTP(t, client, lookup, nil, ""), command.OperationID)
	if prior.Page.Snapshot != booked.Page.Snapshot || prior.AsOf != booked.AsOf || prior.State != booked.State {
		t.Fatal("archived receipt followed today's order")
	}
	legacyReviewPages(t, d, client)
	// Every continuation passes through the same session checks. Even an
	// otherwise entitled second operator cannot take over a private receipt.
	active := reviewWindow(t, reviewHTTP(t, client, path, nil, ""), "")
	continuation := path + "?cursor=" + active.Page.NextCursor
	archive := lookup + "?cursor=" + prior.Page.NextCursor
	reviewHTTP(t, client, path+"?cursor="+prior.Page.NextCursor, nil, "VERSION_CONFLICT")
	reviewHTTP(t, client, lookup+"?cursor="+active.Page.NextCursor, nil, "VERSION_CONFLICT")
	other := profile
	other.Principal = "alternate"
	peer := obStart(t, consoleSubject(t, d, other, true), store, obVectors(t))
	reviewHTTP(t, peer, archive, nil, "NOT_FOUND")
	reviewHTTP(t, peer, continuation, nil, "VERSION_CONFLICT")
	other.Principal = "limited"
	other.Grants = slices.DeleteFunc(slices.Clone(profile.Grants), func(g string) bool { return g == "OPS_ALL_ACCOUNTS" })
	limited := obStart(t, consoleSubject(t, d, other, true), store, obVectors(t))
	reviewHTTP(t, limited, continuation, nil, "FORBIDDEN")
	profile.Grants = other.Grants
	requireOK(t, manager.update(t, postgres.IdentityChange{Profile: profile, Enabled: true, Expected: 1}))
	for _, route := range []string{continuation, archive} {
		reviewHTTP(t, client, route, nil, "UNAUTHENTICATED")
	}
	t.Log("T41 PG19 TLS 560 trades, proof race, fresh/replay/archive and 409 freeze retained; 560 journals, one quarantine")
}

func legacyReviewPages(t *testing.T, d *database, c *obTLS) {
	t.Helper()
	// Copy only synthetic facts into an independently immutable pre-preview
	// shape. Never rebuild an old receipt from the current quarantined order.
	execute(t, d.a, `WITH old AS (
 SELECT receipt #- '{current,clientId}' #- '{current,preview}' #- '{current,asOf}' AS doc
 FROM ops_receipts WHERE receipt->>'operationId'='review-large'
), k AS (
 INSERT INTO ops_commands(entity_id,actor,operation_id,auth_revision,action,fingerprint)
 VALUES('issuer','finance','review-old',1,'EXTERNAL_REVIEW',repeat('a',64)) RETURNING id)
 INSERT INTO ops_receipts(command_id,entity_id,party,subject_id,account_key,global_access,receipt,recorded_at)
 SELECT k.id,'issuer','','','',true,jsonb_set(jsonb_set(old.doc,'{operationId}','"review-old"'),'{audit,operationId}','"review-old"'),
 '2026-12-12T12:00:00.987654Z' FROM k CROSS JOIN old`)
	b := reviewHTTP(t, c, "/ops/v1/operations/review-old", nil, "")
	old := reviewArchive(t, c, b, "review-old", true)
	if old.AsOf != "2026-12-12T12:00:00.987Z" || old.State != "OPEN" {
		t.Fatal("historical time or state replaced")
	}
	expect(t, d.b, "(SELECT NOT ((receipt->'current') ?| ARRAY['page','clientId','preview','asOf']) AND jsonb_array_length(receipt->'current'->'fills')=560 FROM ops_receipts WHERE receipt->>'operationId'='review-old')")
}
