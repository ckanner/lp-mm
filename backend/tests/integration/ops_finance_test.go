//go:build integration

package integration

import (
	"context"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/funding"
	"github.com/ckanner/lp-mm/backend/internal/domain/settlement"
)

func opsCashAccounts(t *testing.T, d *database) {
	t.Helper()
	for _, asset := range []string{"USDT", "BTC", "USD"} {
		for _, x := range [][4]string{{"cash", "BANK", "bank", "main"}, {"suspense", "CLIENT", "client", "UNALLOCATED"}, {"margin", "MARGIN", "client", "collateral"}} {
			a := postgres.Account{Entity: "issuer", Key: x[0], Category: x[1], Owner: x[2], Subaccount: x[3], Currency: asset}
			apply(t.Context(), d.a, openAccount(a)).check(t, nil, false)
		}
	}
}
func opsVerified(id, asset, n, purpose string) postgres.VerifiedCash {
	x := ops.CashEvent{EventID: id, Party: "client", Account: "cash", Statement: "statement", Line: id, Proof: "proof-" + id, Asset: asset, Amount: n, Direction: "IN", Purpose: purpose, At: "2025-01-01T00:00:00.123Z"}
	counter := "suspense"
	if purpose == "DELIVERY" {
		x.Direction = "OUT"
	}
	if purpose == "DEPOSIT" {
		counter = "margin"
	}
	return postgres.VerifiedCash{Entity: "issuer", Verifier: "auditor", Counter: counter, AssetClass: "BANK", Event: x}
}
func opsTrust(v postgres.VerifiedCash) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) { return f.VerifyCash(ctx, v) }
}
func opsCorrection(journal, proof string) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.VerifyCorrection(ctx, "issuer", "auditor", journal, proof)
	}
}
func opsRegister(t *testing.T, d *database, s ops.Operator, v postgres.VerifiedCash) ops.Journal {
	t.Helper()
	apply(t.Context(), d.a, opsTrust(v)).check(t, nil, false)
	x := v.Event
	x.OperationID, x.Reason = x.EventID, "approved"
	return *opsDo(t, d, s, x, "").Journal
}
func opsDue(t *testing.T, d *database, s ops.Operator) ops.Obligation {
	t.Helper()
	return opsGet(t, d, s, ops.Query{Resource: "obligations", ID: "S-1"}, "").(ops.Obligation)
}
func opsClaim(o ops.Obligation, j ops.Journal, id, n string) ops.Allocation {
	return ops.Allocation{OperationID: id, Source: j.Source, Journal: j.ID, ObligationID: o.ID, Amount: n, ExpectedVersion: o.Version, CashVersion: o.CashVersion, PolicyVersion: o.PolicyVersion, Reason: "confirmed"}
}
func opsLine(t *testing.T, d *database, s ops.Operator) ops.PartyCapacity {
	t.Helper()
	return opsGet(t, d, s, ops.Query{Resource: "capacity", ID: "client"}, "").(ops.PartyCapacity)
}
func TestOpsFunding(t *testing.T) {
	d, downs := opsSchema(t)
	opsTrade(t, d)
	opsCashAccounts(t, d)
	ctx := t.Context()
	s := opsAdmin()
	v := opsVerified("proof1", "USDT", "3503.50", "RECEIPT")
	apply(ctx, d.a, opsTrust(v)).check(t, nil, false)
	apply(ctx, d.a, opsTrust(v)).check(t, nil, true)
	other := v
	other.Event.Amount = "2"
	apply(ctx, d.a, opsTrust(other)).check(t, postgres.ErrConflict, false)
	x := v.Event
	x.OperationID, x.Reason = "first", "checked"
	imposter := s
	imposter.Actor = "auditor"
	opsDo(t, d, imposter, x, "FORBIDDEN")
	altered := x
	altered.Amount = "3503.51"
	opsDo(t, d, s, altered, "EVIDENCE_MISMATCH")
	revoked := s
	revoked.AllAccounts = false
	revoked.Accounts = []string{"other"}
	opsDo(t, d, revoked, x, "FORBIDDEN")
	var winner ops.Receipt
	concurrent := x
	concurrent.OperationID = "second"
	_, r := d.contend(t, opsWrite(s, x, &winner), opsWrite(s, concurrent, nil), false)
	opsWant(t, r.err, "DUPLICATE_CASH_EVENT")
	sameReceipt(t, winner, opsDo(t, d, s, x, ""))
	j := *winner.Journal
	if j.Debit != "cash" || j.Credit != "suspense" || j.Amount != "3503.50" || j.Version != "1" {
		t.Fatal(j)
	}
	opsGet(t, d, revoked, ops.Query{Resource: "operations", ID: x.OperationID}, "FORBIDDEN")
	if page := opsGet(t, d, revoked, ops.Query{Resource: "cash-events"}, "").(ops.CashPage); len(page.Sources)+len(page.Journal) > 0 {
		t.Fatal(page)
	}
	if page := opsGet(t, d, s, ops.Query{Resource: "cash-events"}, "").(ops.CashPage); len(page.Journal) != 1 || page.Journal[0] != j || page.Sources[0].Related != j.ID {
		t.Fatal(page)
	}
	reverse := ops.Reversal{OperationID: "reverse", JournalID: j.ID, ExpectedVersion: "1", Proof: "cor1", Reason: "chargeback"}
	opsDo(t, d, s, reverse, "EVIDENCE_MISMATCH")
	apply(ctx, d.a, opsCorrection(j.ID, reverse.Proof)).check(t, nil, false)
	apply(ctx, d.a, opsCorrection(j.ID, reverse.Proof)).check(t, nil, true)
	opsDo(t, d, imposter, reverse, "FORBIDDEN")
	pending := opsDue(t, d, s)
	if len(pending.Sources) != 1 || pending.Sources[0].Maximum != "0" {
		t.Fatal(pending)
	}
	opsDo(t, d, s, opsClaim(pending, j, "chargeback-pending", "1"), "EVIDENCE_MISMATCH")
	var reversed ops.Receipt
	dupe := reverse
	dupe.OperationID = "other"
	_, r = d.contend(t, opsWrite(s, reverse, &reversed), opsWrite(s, dupe, nil), false)
	opsWant(t, r.err, "ALREADY_REVERSED")
	if a := reversed.Journal; a.Reverses != j.ID || a.Credit != j.Debit || a.Debit != j.Credit || a.ID == j.ID || a.Proof != reverse.Proof {
		t.Fatal(a)
	}
	sameReceipt(t, reversed, opsDo(t, d, s, reverse, ""))
	if page := opsGet(t, d, s, ops.Query{Resource: "cash-events"}, "").(ops.CashPage); len(page.Journal) != 2 || page.Sources[0].Correction != reverse.Proof {
		t.Fatal(page)
	}
	code(t, d.migrate(ctx, downs[2]), "LP007")
}
func TestOpsAllocation(t *testing.T) {
	d, _ := opsSchema(t)
	opsTrade(t, d)
	opsCashAccounts(t, d)
	ctx := t.Context()
	s := opsAdmin()
	original := opsLine(t, d, s)
	if original.Capacity.Used != "3503.5" || original.Capacity.Daily != "3503.5" || original.Capacity.Status != "READY" {
		t.Fatal(original)
	}
	j := opsRegister(t, d, s, opsVerified("A", "USDT", "3503.5", "RECEIPT"))
	delivery := opsRegister(t, d, s, opsVerified("B", "BTC", "0.05", "DELIVERY"))
	o := opsDue(t, d, s)
	if len(o.Sources) != 2 || o.Sources[0].ID != "B" || o.Sources[1].ID != "A" || o.Sources[1].Maximum != "3503.5" || o.State != "RECEIVABLE" || delivery.Debit != "suspense" {
		t.Fatal(o, delivery)
	}
	q := ops.Query{Resource: "obligations", ID: o.ID, Limit: 1}
	pg := opsGet(t, d, s, q, "").(ops.Obligation)
	q.Cursor = pg.NextCursor
	if q.Cursor == "" || opsGet(t, d, s, q, "").(ops.Obligation).Sources[0].ID != "A" {
		t.Fatal(pg)
	}
	c := opsClaim(o, j, "allocation", "1000")
	for _, b := range []string{"policy", "cash", "obligation"} {
		cmd := c
		switch b {
		case "cash":
			cmd.CashVersion = "9"
		case "policy":
			cmd.PolicyVersion = "9"
		default:
			cmd.ExpectedVersion = "9"
		}
		opsDo(t, d, s, cmd, "VERSION_CONFLICT")
	}
	invalid := c
	invalid.Amount = "3504"
	opsDo(t, d, s, invalid, "ALLOCATION_EXCEEDED")
	invalid = c
	invalid.Journal = delivery.ID
	opsDo(t, d, s, invalid, "EVIDENCE_MISMATCH")
	var winner ops.Receipt
	loser := c
	loser.OperationID = "competing"
	_, r := d.contend(t, opsWrite(s, c, &winner), opsWrite(s, loser, nil), false)
	opsWant(t, r.err, "VERSION_CONFLICT")
	sameReceipt(t, winner, opsDo(t, d, s, c, ""))
	if winner.Current.(ops.Obligation).State != "PARTIAL" {
		t.Fatal(winner.Current)
	}
	o = opsDue(t, d, s)
	if o.Sources[1].Remaining != "2503.5" || len(o.Allocations) != 1 || o.Allocations[0].OperationID != "allocation" {
		t.Fatal(o)
	}
	opsDo(t, d, s, opsClaim(o, j, "remaining", "2503.5"), "")
	o = opsDue(t, d, s)
	if o.State != "DELIVERY" || o.Incoming.Open != "0" || opsLine(t, d, s).Capacity.Used != "3503.5" {
		t.Fatal(o)
	}
	cmd := opsClaim(o, delivery, "full", "0.05")
	_, r = d.contend(t, opsWrite(s, cmd, nil), opsWrite(s, cmd, &winner), true)
	r.check(t, nil, false)
	after := opsLine(t, d, s)
	if after.Capacity.Used != "0" || after.Capacity.Daily != "3503.5" || winner.Current.(ops.Obligation).State != "CLOSED" {
		t.Fatal(after, winner)
	}
	trace := opsGet(t, d, s, ops.Query{Resource: "traces", ID: j.ID}, "").(ops.Trace)
	if trace.OrderID != "O1" || len(trace.Entries) != 7 || len(trace.Evidence) != 2 {
		t.Fatal(trace)
	}
	apply(ctx, d.a, opsCorrection(j.ID, "correction")).check(t, nil, false)
	opsDo(t, d, s, ops.Reversal{OperationID: "return", JournalID: j.ID, ExpectedVersion: "1", Proof: "correction", Reason: "verified"}, "")
	restored := opsLine(t, d, s)
	o = opsDue(t, d, s)
	if restored.Capacity.Used != original.Capacity.Used || restored.Capacity.Status != "FROZEN" || o.State != "REVIEW" || o.Incoming.Open != "3503.5" || len(o.Allocations) != 1 || o.Sources[1].Maximum != "0" {
		t.Fatal(restored, o)
	}
	// The legacy correction above unwound both receipt allocations. A new
	// receipt may cover the open amount, never duplicate the paid BTC.
	if o.ReviewReason != "REVERSED" || o.DueAt == "" || o.Outgoing.Open != "0" {
		t.Fatal("missing return details")
	}
	replacement := opsRegister(t, d, s, opsVerified("replacement", "USDT", "3503.5", "RECEIPT"))
	compensate := opsClaim(opsDue(t, d, s), replacement, "restore-receipt", "3503.5")
	written := opsDo(t, d, s, compensate, "")
	held := written.Current.(ops.Obligation)
	if held.DueAt != o.DueAt || held.ReviewReason != "REVERSED" || held.State != "REVIEW" || held.Incoming.Open != "0" || held.Outgoing.Open != "0" ||
		opsLine(t, d, s).Capacity.Used != original.Capacity.Used {
		t.Fatal("replacement did not preserve the original freeze")
	}
	key := settlement.Key{Entity: s.Entity, Institution: "client", ObligationID: 1}
	resolution := settlement.Review{Command: settlement.Command{Key: key, Actor: "supervisor", Operation: "validate-replacement", Expected: 6}, Reason: "VERIFIED", Authorized: true, Resolve: true}
	apply(ctx, d.a, reviewDebt(resolution)).check(t, nil, false)
	apply(ctx, d.b, reviewDebt(resolution)).check(t, nil, true)
	if closed := opsDue(t, d, s); closed.State != "CLOSED" || closed.ReviewReason != "" || closed.DueAt != o.DueAt || opsLine(t, d, s).Capacity.Used != "0" {
		t.Fatal("replacement not settled after resolution")
	}
	sameReceipt(t, written, opsDo(t, d, s, compensate, ""))
	expect(t, d.a, `(SELECT count(*)=1 FROM settlement_actions WHERE effect='RESTORE')
 AND (SELECT count(*)=2 FROM settlement_actions WHERE effect='RELEASE')
 AND (SELECT count(*)=1 FROM cash_evidence WHERE kind='DELIVERY')
 AND (SELECT consumed=3503.5 FROM daily_limits)`)
}
func TestOpsCollateral(t *testing.T) {
	d, _ := opsSchema(t)
	opsTrade(t, d)
	opsCashAccounts(t, d)
	ctx, s := t.Context(), opsAdmin()
	p := depositPolicy()
	p.Conversions["USDT"] = capacity.Discount{Rate: "1", Factor: "1"}
	apply(ctx, d.a, limitsFor("client", 1, p)).check(t, nil, false)
	j := opsRegister(t, d, s, opsVerified("deposit-1", "USDT", "500", "DEPOSIT"))
	snap := opsLine(t, d, s)
	if snap.Capacity.Status != "GAP" || snap.Capacity.Gap != "1503.5" || snap.Capacity.Deposit.Principal != "500" {
		t.Fatal(snap)
	}
	apply(ctx, d.a, collateralLock(funding.Freeze{Entity: s.Entity, Actor: "operator", Institution: "client", Operation: "withdrawal", EvidenceID: 1, Delta: units(t, "150")})).check(t, nil, false)
	o := opsDue(t, d, s)
	if o.Sources[0].Maximum != "0" {
		t.Fatal(o)
	}
	cmd := opsClaim(o, j, "offset", "200")
	opsDo(t, d, s, cmd, "FORBIDDEN")
	s.Grants = append(s.Grants, "DEPOSIT_ALLOCATE")
	if active := opsDue(t, d, s); active.Sources[0].Maximum != "350" {
		t.Fatal(active)
	}
	opsDo(t, d, s, cmd, "")
	a := opsLine(t, d, s)
	if b := a.Capacity.Deposit; b.Principal != "150" || b.Withdrawal == nil || *b.Withdrawal != "150" || b.Offset == nil || *b.Offset != "200" || a.Capacity.Limit != "600" || a.Capacity.Used != snap.Capacity.Used {
		t.Fatal(a, b)
	}
}

func TestOpsCashPrecision(t *testing.T) {
	d, _ := opsSchema(t)
	opsTrade(t, d)
	opsCashAccounts(t, d)
	s := opsAdmin()
	j := opsRegister(t, d, s, opsVerified("A", "USDT", "3503.5", "RECEIPT"))
	deliver := opsRegister(t, d, s, opsVerified("B", "BTC", "0.05", "DELIVERY"))
	o := opsDue(t, d, s)
	for i, x := range []struct {
		journal   ops.Journal
		bad, good string
	}{
		{j, "0.0000001", "0.000001"},
		{j, "0.0000010", "3503.499999"},
		{deliver, "0.000000001", "0.00000001"},
		{deliver, "0.000000010", "0.04999999"},
	} {
		id := "precision-" + string(rune('a'+i))
		opsDo(t, d, s, opsClaim(o, x.journal, id, x.bad), "ALLOCATION_EXCEEDED")
		next := opsDue(t, d, s)
		if next.Version != o.Version || next.CashVersion != o.CashVersion || len(next.Allocations) != i || opsLine(t, d, s).Capacity.Used != "3503.5" {
			t.Fatal("invalid precision consumed the source or released capacity")
		}
		valid := opsClaim(o, x.journal, id, x.good)
		receipt := opsDo(t, d, s, valid, "")
		sameReceipt(t, receipt, opsDo(t, d, s, valid, ""))
		o = opsDue(t, d, s)
	}
	if o.State != "CLOSED" || len(o.Allocations) != 4 || o.Incoming.Scale != 6 || o.Outgoing.Scale != 8 || opsLine(t, d, s).Capacity.Used != "0" {
		t.Fatal(o)
	}
}
