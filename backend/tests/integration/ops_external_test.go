//go:build integration

package integration

import (
	"context"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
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
	before := opsGet(t, d, s, q, "").(ops.ReviewCase)
	if before.Held != "0.2" || before.Proof != "" || before.State != "UNVERIFIED" || before.CheckedAt != nil || before.Revision != "1" {
		t.Fatal(before)
	}
	c := ops.Review{OperationID: "review1", ExternalID: id, ExpectedVersion: before.Revision, Proof: "evidence", Reason: "query confirmed"}
	opsDo(t, d, s, c, "EVIDENCE_MISMATCH")
	apply(ctx, d.a, importExternal(id, "independent", c.Proof, r)).check(t, nil, false)
	waiting := opsGet(t, d, s, q, "").(ops.ReviewCase)
	if waiting.Proof != c.Proof || waiting.CheckedAt == nil || waiting.Held != before.Held {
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
	if current.Proof != "" || current.CheckedAt != nil || current.Held != "0.12" || len(current.Fills) != 1 || current.Fills[0].Proof != c.Proof || current.LastEvent == nil {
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
