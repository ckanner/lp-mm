//go:build integration

package integration

import (
	"crypto/rand"
	"encoding/json"
	"slices"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
)

func paymentConsole(t *testing.T, d *paymentBench) financeConsole {
	p := consoleAdmin()
	for _, g := range append(slices.Clone(d.op.Grants), "OPS_CONTEXT") {
		if !slices.Contains(p.Grants, g) {
			p.Grants = append(p.Grants, g)
		}
	}
	staff := consoleSubject(t, d.database, p, true)
	grant := staff.login(t)
	store := postgres.NewProtected(d.a, d.key)
	return func(req ops.Request) (any, error) {
		r := staff.request
		r.RequestID = rand.Text()
		return store.RunOperations(t.Context(), r, staff.Rules, grant, req)
	}
}
func samePayment(t *testing.T, x, y ops.Receipt) {
	t.Helper()
	a, e := json.Marshal(x)
	requireOK(t, e)
	b, e := json.Marshal(y)
	requireOK(t, e)
	var u, v any
	requireOK(t, json.Unmarshal(a, &u))
	requireOK(t, json.Unmarshal(b, &v))
	a, _ = json.Marshal(u)
	b, _ = json.Marshal(v)
	if string(a) != string(b) {
		t.Fatal("replayed a different payment")
	}
}
func TestMovementConsole(t *testing.T) {
	d := payments(t)
	run := paymentConsole(t, d)
	c, v := d.inbound(t, "RECEIPT", "receive-now", "7")
	ctx := t.Context()
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	sealed, e := v.Seal()
	requireOK(t, e)
	cash := sealed.Cash()
	cash.OperationID, cash.Reason = "old-path", "confirmed bank"
	_, e = run(ops.Request{Command: cash})
	opsWant(t, e, "MOVEMENT_REQUIRED")
	if x := run.get(t, ops.Query{Resource: "cash-events"}).(ops.CashPage); len(x.Sources) != 0 {
		t.Fatal("unposted cash revealed")
	}
	pending := ops.Query{Resource: "pending-movements", Kind: "RECEIPT", Party: "client", Currency: "USD", Limit: 200}
	if x := run.get(t, pending).(mv.PendingPage); len(x.Items) != 1 || x.NextCursor != "" || len(x.Items[0].Legs) != 1 ||
		x.Items[0].Legs[0].LedgerKey != d.bank || x.Items[0].Legs[0].Amount != "7" {
		t.Fatal("authorized operator missing unregistered receipt", x)
	}
	preview := run.write(t, c).(mv.Preview)
	if !preview.CanSubmit || preview.Snapshot == "" || preview.OperationID != c.OperationID {
		t.Fatal("not a preview")
	}
	expect(t, d.a, `NOT EXISTS (SELECT FROM ops_commands WHERE operation_id IN ('receive-now','old-path')) AND NOT EXISTS(SELECT FROM journals)`)
	c.Snapshot = preview.Snapshot
	r := run.write(t, c).(ops.Receipt)
	if x := run.get(t, pending).(mv.PendingPage); len(x.Items) != 0 || x.NextCursor != "" {
		t.Fatal("already posted", x)
	}
	if r.Journal == nil || r.Audit.Kind != "CASH_REGISTER" || r.Status != "APPLIED" || r.Current.(mv.Current).JournalID != r.Journal.ID || r.Current.(mv.Current).Status != "POSTED" {
		t.Fatal("wrong funds receipt")
	}
	samePayment(t, r, run.write(t, c).(ops.Receipt))
	samePayment(t, r, run.get(t, ops.Query{Resource: "operations", ID: c.OperationID}).(ops.Receipt))
	tamper := c
	tamper.Memo = "second description"
	run.reject(t, tamper)
	tamper = c
	tamper.OperationID = "duplicate"
	run.reject(t, tamper)
	q := ops.Query{Resource: "movements", Party: "client", Currency: "USD", Limit: 200}
	list := run.get(t, q).(mv.Page)
	if len(list.Items) != 1 || list.Items[0].OperationID != c.OperationID || list.Items[0].JournalID != r.Journal.ID {
		t.Fatal("list did not use confirmed receipt")
	}
	undo := ops.Reversal{OperationID: "correct-now", JournalID: r.Journal.ID, Proof: "correction-proof", ExpectedVersion: "1", Reason: "return verified"}
	run.reject(t, undo)
	apply(ctx, d.a, paymentApproval(undo.JournalID, undo.Proof)).check(t, nil, false)
	fixed := run.write(t, undo).(ops.Receipt)
	if fixed.Current.(mv.Current).Reverses != r.Journal.ID || fixed.Journal == nil || fixed.Audit.NewValue != "REVERSED" {
		t.Fatal("incomplete correction")
	}
	samePayment(t, fixed, run.write(t, undo).(ops.Receipt))
	samePayment(t, fixed, run.get(t, ops.Query{Resource: "operations", ID: undo.OperationID}).(ops.Receipt))
	undo.OperationID = "second-correction"
	run.reject(t, undo)
	if run.get(t, q).(mv.Page).Items[0].Status != "REVERSED" {
		t.Fatal("stale list after correction")
	}
	expect(t, d.a, `(SELECT count(*)=1 FROM ops_movements) AND (SELECT count(*)=1 FROM registry_movements)
 AND (SELECT count(*)=1 FROM ops_movement_reversals) AND (SELECT count(*)=2 FROM journals)`)
}
func TestMovementConsoleScopes(t *testing.T) {
	d := payments(t)
	run := paymentConsole(t, d)
	admin := d.op
	admin.Actor = "finance"
	admin.Revision = 1
	admin.Grants = append(slices.Clone(admin.Grants), "OPS_CONTEXT")
	fetch := func(s ops.Operator, op, want string) {
		t.Helper()
		opsGet(t, d.database, s, ops.Query{Resource: "operations", ID: op}, want)
	}
	c, v := d.inbound(t, "CAPITAL_IN", "own", "15")
	apply(t.Context(), d.a, paymentTrust(v)).check(t, nil, false)
	c.Snapshot = run.write(t, c).(mv.Preview).Snapshot
	r := run.write(t, c).(ops.Receipt)
	if r.Journal != nil || r.Current.(mv.Current).JournalID == "" {
		t.Fatal("unexpected customer journal")
	}
	samePayment(t, r, run.write(t, c).(ops.Receipt))
	fetch(admin, c.OperationID, "")
	limited := admin
	limited.AllAccounts = false
	fetch(limited, c.OperationID, "FORBIDDEN")
	target := regTarget()
	d.save(t, target)
	out, wire := d.outbound(t, target, "DELIVERY", "pay-wire", "7")
	apply(t.Context(), d.a, paymentTrust(wire)).check(t, nil, false)
	run.reject(t, out) // A different viewer cannot carry over the first reveal.
	out.Legs[0].RevealID = "new-display"
	show := registry.Reveal{Edit: regClose(out.Legs[0].RevealID), Target: "RECIPIENT", ID: target.ID, MovementID: out.OperationID, LegID: "out", Currency: "USD", Amount: "7", LedgerKey: d.bank, ExternalID: "b", ExternalRevision: "1"}
	show.Action = "REVEAL"
	if run.write(t, show).(ops.RevealReceipt).Disclosure == nil {
		t.Fatal("missing authorization")
	}
	out.Snapshot = run.write(t, out).(mv.Preview).Snapshot
	pay := run.write(t, out).(ops.Receipt)
	samePayment(t, pay, run.write(t, out).(ops.Receipt))
	fetch(admin, out.OperationID, "")
	for _, lost := range []string{"REGISTRY_READ", "BANK_REVEAL", "BENEFICIARY_READ", "OPS_CONTEXT"} {
		partial := admin
		partial.Grants = slices.DeleteFunc(slices.Clone(admin.Grants), func(v string) bool { return v == lost })
		fetch(partial, out.OperationID, "FORBIDDEN")
	}
	expect(t, d.a, `(SELECT count(*)=1 FROM registry_movements WHERE reveal_id='new-display') AND (SELECT count(*)=2 FROM journals)`)
}

// A covered legacy receipt can be queried, retried and corrected after the
// switch. Neither a new key nor a fresh proof reopens the legacy write path.
func TestMovementConsoleUpgrade(t *testing.T) {
	d, s, _, _ := bookSchema(t)
	for _, name := range []string{"00030_policy_board", "00031_ops_recon"} {
		extendSchema(t, d, name)
	}
	apply(t.Context(), d.a, limitsFor("", 0, dailyRule("200000"))).check(t, nil, false)
	apply(t.Context(), d.a, limitsFor("client", 0, credit("20"))).check(t, nil, false)
	opsCashAccounts(t, d)
	s.Grants = append(s.Grants, "OPS_CONTEXT")
	fact := opsVerified("existing", "USDT", "1", "RECEIPT")
	apply(t.Context(), d.a, opsTrust(fact)).check(t, nil, false)
	old := fact.Event
	old.OperationID, old.Reason = "previous", "accepted"
	before := opsDo(t, d, s, old, "")
	extendSchema(t, d, "00033_ops_payments")
	samePayment(t, before, opsDo(t, d, s, old, ""))
	samePayment(t, before, opsGet(t, d, s, ops.Query{Resource: "operations", ID: old.OperationID}, "").(ops.Receipt))
	old.OperationID = "changed"
	opsDo(t, d, s, old, "MOVEMENT_REQUIRED")
	extra := opsVerified("fresh", "USDT", "1", "RECEIPT")
	apply(t.Context(), d.a, opsTrust(extra)).check(t, nil, false)
	extra.Event.Reason, extra.Event.OperationID = "trusted", "new"
	opsDo(t, d, s, extra.Event, "MOVEMENT_REQUIRED")
	if x := bookItem(t, d, s, before.Journal.ID, ""); !x.Reversible {
		t.Fatal("historical correction missing")
	}
	revoke := s
	revoke.Grants = slices.DeleteFunc(slices.Clone(s.Grants), func(x string) bool { return x == "REGISTRY_READ" })
	if x := bookItem(t, d, revoke, before.Journal.ID, ""); x.Reversible || x.BlockedReason != "FORBIDDEN" {
		t.Fatal("registry grant missing")
	}
	undo := ops.Reversal{OperationID: "undo-prior", JournalID: before.Journal.ID, ExpectedVersion: "1", Proof: "alias", Reason: "legacy correction"}
	apply(t.Context(), d.a, opsCorrection(undo.JournalID, undo.Proof)).check(t, nil, false)
	opsDo(t, d, revoke, undo, "FORBIDDEN")
	result := opsDo(t, d, s, undo, "")
	if result.Journal == nil || result.Journal.ID == before.Journal.ID || result.Current != nil {
		t.Fatal("wrong legacy response")
	}
	samePayment(t, result, opsDo(t, d, s, undo, ""))
	expired := s
	expired.Revision++
	for _, actor := range []ops.Operator{revoke, expired} {
		opsGet(t, d, actor, ops.Query{Resource: "operations", ID: before.OperationID}, "FORBIDDEN")
		opsGet(t, d, actor, ops.Query{Resource: "operations", ID: undo.OperationID}, "FORBIDDEN")
		opsDo(t, d, actor, undo, "FORBIDDEN")
	}
	if after := bookItem(t, d, s, before.Journal.ID, ""); after.Reversible || after.ReversedBy != result.Journal.ID {
		t.Fatal("correction link missing")
	}
	expect(t, d.a, `(SELECT count(*)=1 FROM cash_evidence) AND NOT EXISTS (SELECT FROM ops_movements) AND NOT EXISTS (SELECT FROM ops_commands WHERE operation_id IN ('new','changed'))`)
}
