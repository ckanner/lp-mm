//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func TestOpsExternal(t *testing.T) {
	d, _ := opsSchema(t)
	ctx, s := t.Context(), opsAdmin()
	stockFixture(t, d, "100")
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	req := hedgeRequest(t, d, btcRisk)
	var plan postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(req, &plan)).check(t, nil, false)
	r := hedgeReport(t, d, req)
	id := externalID(t, d)
	q := ops.Query{Resource: "review", ID: id}
	var start time.Time
	requireOK(t, d.a.QueryRow(ctx, "SELECT statement_timestamp()").Scan(&start))
	before := opsGet(t, d, s, q, "").(ops.ReviewCase)
	at, e := time.Parse("2006-01-02T15:04:05.000Z", before.AsOf)
	requireOK(t, e)
	if before.ClientID != r.Evidence.Order.Key.ClientID || before.Preview != nil || at.Before(start.Truncate(time.Millisecond)) || before.Held != "0.2" || before.Proof != "" || before.State != "UNVERIFIED" || before.CheckedAt != nil || before.Revision != "1" {
		t.Fatal(before)
	}
	c := ops.Review{OperationID: "review1", ExternalID: id, ExpectedVersion: before.Revision, Proof: "evidence", Reason: "query confirmed"}
	opsDo(t, d, s, c, "EVIDENCE_MISMATCH")
	apply(ctx, d.a, importExternal(id, "independent", c.Proof, r)).check(t, nil, false)
	waiting := opsGet(t, d, s, q, "").(ops.ReviewCase)
	if waiting.ClientID != before.ClientID || waiting.Preview == nil || len(waiting.Preview.Fills) != 1 || len(waiting.Fills) != 0 ||
		waiting.Preview.RemoteID != r.Evidence.OrderID || waiting.Preview.Status != "PARTIAL" || waiting.Preview.Filled != "0.08" ||
		waiting.Preview.At != r.Evidence.At.Format("2006-01-02T15:04:05.000Z") ||
		waiting.Preview.Fills[0] != (ops.ReviewFill{Comparison: "NEW", FillID: "trade-1", Quantity: "0.08", Price: "100", Fee: "0.008", FeeAsset: "USDT", At: waiting.Preview.At}) ||
		waiting.AsOf < before.AsOf || waiting.Proof != c.Proof || waiting.CheckedAt == nil || waiting.Held != before.Held {
		t.Fatal(waiting)
	}
	untrusted := s
	untrusted.Actor = "independent"
	opsDo(t, d, untrusted, c, "VERSION_CONFLICT")
	var a ops.Receipt
	loser := c
	loser.OperationID = "review2"
	_, out := d.contend(t, opsWrite(s, c, &a), opsWrite(s, loser, nil), false)
	opsWant(t, out.err, "VERSION_CONFLICT")
	sameReceipt(t, a, opsDo(t, d, s, c, ""))
	current := a.Current.(ops.ReviewCase)
	if current.ClientID != before.ClientID || current.Preview != nil || current.AsOf < waiting.AsOf || current.Proof != "" || current.CheckedAt != nil || current.Held != "0.12" || len(current.Fills) != 1 || current.Fills[0].Proof != c.Proof || current.LastEvent == nil {
		t.Fatal(current)
	}
	reported(t, d.b, r, hedge.Duplicate)
	expect(t, d.a, "(SELECT count(*)=1 FROM venue_fills) AND (SELECT count(*)=1 FROM journals WHERE event_kind='VENUE_FILL') AND (SELECT count(*)=1 FROM ops_commands)")
}

type opActivation struct{ ID, Party string }

func (a opActivation) CommandID() string            { return a.ID }
func (a opActivation) UserAction() (string, string) { return a.Party, "operator approved" }
func TestOpsUsers(t *testing.T) {
	d, _ := opsSchema(t)
	s := opsAdmin()
	cmd := opActivation{ID: "activate", Party: "client"}
	n := 0
	run := func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		_, e := f.WriteUserOperation(ctx, s, cmd, func(context.Context) (ops.Audit, error) {
			n++
			return ops.Audit{Section: "users", Kind: "USER_ADMIN", ResourceID: "account", OldValue: "off", NewValue: "on", Version: "7"}, nil
		})
		return postgres.Result{ID: 1}, e
	}
	_, out := d.contend(t, run, run, false)
	out.check(t, nil, false)
	if n != 1 {
		t.Fatal(n)
	}
	q := ops.Query{Resource: "operations", ID: cmd.ID}
	a := opsGet(t, d, s, q, "").(ops.Receipt)
	if a.Audit.Version != "7" || a.Audit.Kind != "USER_ADMIN" {
		t.Fatal(a)
	}
	s.Customers = nil
	opsGet(t, d, s, q, "FORBIDDEN")
	opsWant(t, apply(t.Context(), d.a, run).err, "FORBIDDEN")
	if n != 1 {
		t.Fatal("ran revoked operation")
	}
}

func TestOpsReviewReceiptTime(t *testing.T) {
	d, _ := opsSchema(t)
	s := opsAdmin()
	// Old payloads lack an asOf field. Only the authenticated receipt transaction
	// can answer when those results were captured. Never mutate that record.
	execute(t, d.a, `WITH k AS (
 INSERT INTO ops_commands(entity_id,actor,operation_id,auth_revision,action,fingerprint)
 VALUES('issuer','operator','historical-review',1,'EXTERNAL_REVIEW',repeat('a',64)) RETURNING id)
 INSERT INTO ops_receipts(command_id,entity_id,party,subject_id,account_key,global_access,receipt,recorded_at)
 SELECT id,'issuer','','','',true,
  '{"operationId":"historical-review","audit":{"kind":"EXTERNAL_REVIEW"},"current":{"externalId":"H-308"}}',
  '2026-12-12T20:34:56.321987+08:00' FROM k`)
	for range 2 {
		a := opsGet(t, d, s, ops.Query{Resource: "operations", ID: "historical-review"}, "").(ops.Receipt)
		v := a.Current.(map[string]any)
		_, client := v["clientId"]
		_, preview := v["preview"]
		if client || preview || v["asOf"] != "2026-12-12T12:34:56.321Z" || v["externalId"] != "H-308" {
			t.Fatalf("legacy receipt: %+v", v)
		}
	}
	expect(t, d.a, `NOT EXISTS(SELECT FROM ops_receipts WHERE (receipt->'current') ? 'asOf')`)
}

// The independently checked report describes what the venue reported, even
// if its trade contradicts an already booked trade. Only T22 can assess it.
func TestOpsExternalPreview(t *testing.T) {
	d, _ := opsSchema(t)
	ctx, s := t.Context(), opsAdmin()
	stockFixture(t, d, "100")
	hedgePosition(t, d, btcRisk, 1, "-0.3")
	req := hedgeRequest(t, d, btcRisk)
	var plan postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(req, &plan)).check(t, nil, false)
	r := hedgeReport(t, d, req)
	id := externalID(t, d)
	q := ops.Query{Resource: "review", ID: id}
	read := func() ops.ReviewCase { return opsGet(t, d, s, q, "").(ops.ReviewCase) }
	save := func(ref string, report hedge.Report) {
		apply(ctx, d.b, importExternal(id, "private-source", ref, report)).check(t, nil, false)
	}

	ack := r
	ack.Evidence.State, ack.Evidence.Filled, ack.Fills = venue.Accepted, amount.Decimal{}, nil
	save("checked-first", ack)
	first := read()
	if first.Proof != "checked-first" || first.Preview == nil || first.Preview.Status != "ACCEPTED" ||
		first.Preview.Filled != "0" || first.Preview.Fills == nil || len(first.Preview.Fills) != 0 {
		t.Fatal("a venue acknowledgement must have an empty trade list")
	}
	// Two observations of the same version must never mix the first proof
	// with the second proof's data. The first reference is now unusable.
	second := r
	second.Fills = slices.Clone(r.Fills)
	second.Fills[0].Fee = amount.Decimal{}
	save("checked-next", second)
	next := read()
	if next.Revision != first.Revision || next.Proof != "checked-next" || next.Preview == nil ||
		next.Preview.Status != "PARTIAL" || len(next.Preview.Fills) != 1 || next.Preview.Fills[0].Fee != "0" || next.Preview.Fills[0].FeeAsset != "" {
		t.Fatal("latest proof and normalized zero-fee preview must agree")
	}
	c := ops.Review{OperationID: "case-confirm", ExternalID: id, ExpectedVersion: first.Revision, Proof: first.Proof, Reason: "independent query"}
	opsDo(t, d, s, c, "EVIDENCE_MISMATCH")
	for _, deny := range []func(*ops.Operator){
		func(v *ops.Operator) { v.AllAccounts = false },
		func(v *ops.Operator) { v.AllParties = false },
		func(v *ops.Operator) { v.Grants = []string{"EXTERNAL_REVIEW"} },
		func(v *ops.Operator) { v.Role = "dealer" },
	} {
		v := s
		deny(&v)
		opsGet(t, d, v, q, "FORBIDDEN")
	}
	other := s
	other.Entity = "other"
	opsGet(t, d, other, q, "NOT_FOUND")
	observer := s
	observer.Role, observer.Grants = "ops-reader", []string{"EXTERNAL_READ"}
	opsGet(t, d, observer, q, "")
	opsDo(t, d, observer, c, "FORBIDDEN")

	reported(t, d.b, r, hedge.Applied)
	booked := read()
	if booked.Preview != nil || booked.Proof != "" || booked.CheckedAt != nil || booked.Revision == next.Revision || len(booked.Fills) != 1 {
		t.Fatal("prior-version proof followed a subsequent booking")
	}
	c.Proof = next.Proof
	opsDo(t, d, s, c, "VERSION_CONFLICT")
	conflict := r
	conflict.Fills = slices.Clone(r.Fills)
	conflict.Fills[0].Price = units(t, "99.999999999999999999")
	conflict.Fills[0].Fee = units(t, "0.000000000000000001")
	save("checked-conflict", conflict)
	now := read()
	if now.State != "OPEN" || now.Preview == nil || len(now.Preview.Fills) != 1 || now.Preview.Fills[0].Comparison != "DIFFERENT" || now.Preview.Fills[0].Fee != "0.000000000000000001" ||
		now.Preview.Fills[0].Price != "99.999999999999999999" || !slices.Equal(now.Fills, booked.Fills) ||
		now.Fills[0].Price != "100" || now.Fills[0].Proof != r.Reference || now.Proof != "checked-conflict" {
		t.Fatal("conflicting checked and booked facts must both be visible")
	}
	body, err := json.Marshal(now)
	requireOK(t, err)
	if bytes.Contains(body, []byte("private-source")) || bytes.Contains(body, []byte("AtUS")) || bytes.Contains(body, []byte("Trades")) {
		t.Fatal("internal proof detail escaped the presentation layer")
	}
	expect(t, d.a, "(SELECT count(*)=1 FROM hedge_reports) AND NOT EXISTS(SELECT FROM ops_commands)")
	c.ExpectedVersion, c.Proof = now.Revision, now.Proof
	receipt := opsDo(t, d, s, c, "")
	sameReceipt(t, receipt, opsDo(t, d, s, c, ""))
	frozen := receipt.Current.(ops.ReviewCase)
	if receipt.Status != "EXECUTION_MISMATCH" || frozen.State != "UNVERIFIED" || frozen.Reason != "FILL_CONFLICT" ||
		frozen.Preview != nil || frozen.Proof != "" || !slices.Equal(frozen.Fills, booked.Fills) ||
		frozen.Held != "0.12" || frozen.Confirmed != "0.08" || frozen.Released != "0" {
		t.Fatal("mismatch must freeze without booking, releasing or overwriting the original trade")
	}
	expect(t, d.a, "(SELECT count(*)=1 FROM hedge_reports WHERE outcome='ALERT' AND review) AND (SELECT count(*)=1 FROM ops_commands) AND (SELECT count(*)=1 FROM venue_fills) AND (SELECT count(*)=1 FROM journals WHERE event_kind='VENUE_FILL') AND (SELECT held=12.02402 AND spent=8.008 FROM hedge_holds) AND (SELECT net=-0.22 FROM positions) AND (SELECT available=91.992 FROM hedge_inventory WHERE asset='USDT')")
}
