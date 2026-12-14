//go:build integration

package integration

import (
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

func pendingReader() ops.Operator {
	return ops.Operator{Entity: "issuer", Actor: "auditor-read", Role: "ops-reader", Revision: 1, AllParties: true, AllAccounts: true,
		Grants: []string{"OPS_CONTEXT", "REGISTRY_READ", "CASH_READ"}}
}

// A separate read-only connection sees committed imports and registrations.
// Even an otherwise successful read must fail if it attempts any posting.
func (d *paymentBench) pendingPayments(t *testing.T, s ops.Operator, q ops.Query, want string) mv.PendingPage {
	t.Helper()
	ctx := t.Context()
	tx, err := d.b.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	requireOK(t, err)
	q.Resource = "pending-movements"
	var result mv.PendingPage
	err = postgres.New(paymentTx{tx}).WithinFacts(ctx, func(f *postgres.Facts) (err error) {
		result, err = f.ReadPendingMovements(ctx, s, q)
		return err
	})
	opsWant(t, err, want)
	if want != "" {
		if !reflect.DeepEqual(result, mv.PendingPage{}) {
			t.Fatal("rejection leaked a page")
		}
		return result
	}
	if _, err := time.Parse(mv.Stamp, result.AsOf); err != nil || result.Items == nil {
		t.Fatal("invalid pending envelope")
	}
	return result
}

func TestPendingMovementsLifecycle(t *testing.T) {
	d, s := payments(t), pendingReader()
	target := regTarget()
	d.save(t, target)
	c, v := d.outbound(t, target, "DELIVERY", "outgoing", "8")
	list := func() []mv.PendingItem { t.Helper(); return d.pendingPayments(t, s, ops.Query{}, "").Items }
	if len(list()) != 0 {
		t.Fatal("operator input created a pending payment")
	}
	apply(t.Context(), d.a, paymentTrust(v)).check(t, nil, false)
	apply(t.Context(), d.a, paymentTrust(v)).check(t, nil, true)
	original := list()
	if len(original) != 1 || !regexp.MustCompile(`^P-[a-f0-9]{32}$`).MatchString(original[0].PendingID) ||
		original[0].Party != "client" || original[0].Kind != "DELIVERY" || !slices.Equal(original[0].Legs, []mv.PendingLeg{{LegID: "out", ExternalID: "b", LedgerKey: d.bank, Channel: "wire", Currency: "USD", Amount: "-8", OccurredAt: v.Legs[0].OccurredAt}}) {
		t.Fatal("wrong pending projection", original)
	}
	sealed, err := v.Seal()
	requireOK(t, err)
	data, err := json.Marshal(original)
	requireOK(t, err)
	for _, hidden := range []string{v.Verifier, c.Legs[0].Proof, c.Legs[0].Reference, sealed.Legs[0].Leg.Reference, sealed.Key(sealed.Legs[0]),
		v.Legs[0].TargetRef, c.Legs[0].RevealID, target.Bank.Number, regBank().Bank.Number, "suspense", "recipientId", "source", "proof"} {
		if strings.Contains(string(data), hidden) {
			t.Fatal("private verification metadata escaped")
		}
	}
	right := d.confirmed(t, c)
	wrong := right.Request()
	wrong.Legs = slices.Clone(wrong.Legs)
	wrong.Legs[0].Amount = "-7"
	d.submit(t, d.prepare(t, wrong), "EVIDENCE_MISMATCH")
	if !reflect.DeepEqual(original, list()) {
		t.Fatal("rejected submission altered verified payment")
	}
	expect(t, d.b, `NOT EXISTS(SELECT FROM journals) AND NOT EXISTS(SELECT FROM ops_commands)
 AND NOT EXISTS(SELECT FROM registry_movements) AND NOT EXISTS(SELECT FROM ops_movement_legs)
 AND (SELECT count(*)=1 FROM ops_pending_payments)`)
	posted := d.submit(t, right, "")
	if len(list()) != 0 {
		t.Fatal("posted payment remained pending")
	}
	undo := ops.Reversal{OperationID: "undo-payment", JournalID: posted.Current.JournalID, ExpectedVersion: "1", Proof: "independent-correction", Reason: "wrong amount"}
	apply(t.Context(), d.a, paymentApproval(undo.JournalID, undo.Proof)).check(t, nil, false)
	d.submit(t, undo, "")
	if len(list()) != 0 {
		t.Fatal("reversal revived original proof")
	}
	v.Replaces = undo.JournalID
	v.Legs[0].Leg.Proof, v.Legs[0].Leg.Amount = "corrected-proof", "-9"
	apply(t.Context(), d.a, paymentTrust(v)).check(t, nil, false)
	fresh := list()
	if len(fresh) != 1 || fresh[0].PendingID == original[0].PendingID || fresh[0].Legs[0].Amount != "-9" {
		t.Fatal("replacement did not receive its own identity", fresh)
	}
	expect(t, d.b, `(SELECT count(*)=1 FROM ops_pending_payments WHERE proof='corrected-proof')
 AND (SELECT count(*)=2 FROM journals) AND NOT EXISTS(SELECT FROM ledger_accounts WHERE balance<>0)`)
}

func TestPendingMovementsGroups(t *testing.T) {
	d, s := payments(t), pendingReader()
	target, to := d.secondBank(t)
	c, v := d.transfer(t, target, to, "EXCHANGE", "exchange")
	// Pin only the synthetic import clock. The two legs have independent
	// occurrence times, and their insertion order is not the display order.
	at := d.paymentAt(t)
	execute(t, d.a, `CREATE SEQUENCE import_clock;
 ALTER TABLE ops_movement_proofs ALTER COLUMN recorded_at SET DEFAULT
 (timestamptz '`+at+`'+(nextval('import_clock')-2)*interval '1 millisecond')`)
	apply(t.Context(), d.a, paymentTrust(v)).check(t, nil, false)
	last, err := time.Parse(mv.Stamp, at)
	requireOK(t, err)
	want := []mv.PendingLeg{
		{LegID: "out", ExternalID: "b", LedgerKey: d.bank, Channel: "wire", Currency: "USD", Amount: "-20", OccurredAt: v.Legs[0].OccurredAt},
		{LegID: "in", ExternalID: "dest", LedgerKey: to, Channel: "wire", Currency: "EUR", Amount: "18", OccurredAt: v.Legs[1].OccurredAt},
	}
	q := ops.Query{From: last.Format(mv.Stamp), Until: last.Add(time.Millisecond).Format(mv.Stamp), Kind: "EXCHANGE", Currency: "EUR"}
	page := d.pendingPayments(t, s, q, "")
	rows := page.Items
	if page.AsOf < at || len(rows) != 1 || rows[0].RecordedAt != q.From || rows[0].Party != "" || rows[0].Kind != "EXCHANGE" || !slices.Equal(rows[0].Legs, want) {
		t.Fatal("incomplete exchange", rows)
	}
	q.Currency = "USD"
	if !reflect.DeepEqual(d.pendingPayments(t, s, q, "").Items, rows) {
		t.Fatal("filtered away counterpart leg")
	}
	q.From, q.Until = last.Add(-time.Millisecond).Format(mv.Stamp), q.From
	if len(d.pendingPayments(t, s, q, "").Items) != 0 {
		t.Fatal("inclusive upper time bound or first-leg date used")
	}
	partial := s
	partial.AllAccounts = false
	partial.Accounts = []string{d.bank}
	if len(d.pendingPayments(t, partial, ops.Query{}, "").Items) != 0 {
		t.Fatal("partial account access exposed transfer")
	}
	partial.Accounts = []string{d.bank, to, "exchange", "expense"}
	if len(d.pendingPayments(t, partial, ops.Query{}, "").Items) != 0 {
		t.Fatal("own transfer requires entity-wide scope")
	}
	d.submit(t, d.confirmed(t, c), "")
	if len(d.pendingPayments(t, s, ops.Query{}, "").Items) != 0 {
		t.Fatal("posted FX leg remained pending")
	}
	execute(t, d.a, `ALTER TABLE ops_movement_proofs ALTER COLUMN recorded_at SET DEFAULT clock_timestamp()`)
	_, other := d.transfer(t, target, to, "TRANSFER", "another")
	other.Fee.Currency = "EUR"
	apply(t.Context(), d.a, paymentTrust(other)).check(t, nil, false)
	if len(d.pendingPayments(t, s, ops.Query{Currency: "EUR"}, "").Items) != 0 || len(d.pendingPayments(t, s, ops.Query{Kind: "TRANSFER"}, "").Items) != 1 {
		t.Fatal("fee-only currency matched or transfer omitted")
	}
}

func TestPendingMovementsIncomplete(t *testing.T) {
	d, s := payments(t), pendingReader()
	target, to := d.secondBank(t)
	_, half := d.transfer(t, target, to, "TRANSFER", "half")
	_, unknown := d.inbound(t, "RECEIPT", "unknown", "3")
	// Simulate an incomplete historical import. The production verifier
	// always imports both legs in one transaction and rejects unknown types.
	for _, v := range []mv.Verification{half, unknown} {
		stored, err := v.Seal()
		requireOK(t, err)
		if len(v.Legs) == 1 {
			stored.Kind = "BROKER_CLOSE"
		}
		raw, err := json.Marshal(stored)
		requireOK(t, err)
		l := stored.Legs[0]
		execute(t, d.a, `INSERT INTO ops_movement_proofs(entity_id,proof,verifier,physical_key,occurred_us,body,source_hash,original_key)
 VALUES ('issuer',$1,'auditor',$2,$3,$4,$5,$2)`, l.Leg.Proof, l.Physical(), l.At().UnixMicro(), raw, l.Leg.Reference)
	}
	expect(t, d.b, "(SELECT count(*)=2 FROM ops_pending_payments)")
	view := d.pendingPayments(t, s, ops.Query{Limit: 1}, "")
	if len(view.Items) != 0 || view.NextCursor != "" {
		t.Fatal("incomplete or unknown proof escaped", view)
	}
}

func TestPendingMovementsPaging(t *testing.T) {
	d, s := payments(t), pendingReader()
	s.AllAccounts, s.AllParties = false, false
	s.Parties = []string{"client"}
	s.Accounts = []string{d.bank, "suspense"}
	ctx := t.Context()
	c, a := d.inbound(t, "RECEIPT", "first", "1")
	_, b := d.inbound(t, "RECEIPT", "second", "2")
	// Prepare the replacement before freezing the import clock for this group.
	_, fresh := d.inbound(t, "RECEIPT", "new", "6")
	_, old := d.inbound(t, "RECEIPT", "old", "3")
	_, foreign := d.inbound(t, "RECEIPT", "different", "4")
	foreign.Party = "other"
	_, hidden := d.inbound(t, "DEPOSIT", "hidden", "5")
	neighbor := a
	neighbor.Entity = "neighbor"
	apply(ctx, d.a, paymentTrust(neighbor)).check(t, nil, false)
	apply(ctx, d.a, paymentTrust(old)).check(t, nil, false)
	// Both imports have the same public sort time. Count ties by the
	// opaque identifier and check the next older millisecond separately.
	at := d.paymentAt(t)
	execute(t, d.a, `ALTER TABLE ops_movement_proofs ALTER COLUMN recorded_at SET DEFAULT timestamptz '`+at+`'`)
	for _, v := range []mv.Verification{a, b, foreign} {
		apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	}
	q := ops.Query{Limit: 1}
	one := d.pendingPayments(t, s, q, "")
	if len(one.Items) != 1 || one.NextCursor == "" || one.Items[0].RecordedAt != at {
		t.Fatal("first page missing", one)
	}
	readNext := ops.Query{Limit: 1, Cursor: one.NextCursor}
	other := s
	other.Accounts = []string{d.bank}
	if got := d.pendingPayments(t, other, q, ""); len(got.Items) != 0 || got.NextCursor != "" {
		t.Fatal("counter-account visibility leaked", got)
	}
	other.Accounts = []string{"suspense"}
	if got := d.pendingPayments(t, other, q, ""); len(got.Items) != 0 || got.NextCursor != "" {
		t.Fatal("principal-account visibility leaked", got)
	}
	d.pendingPayments(t, other, readNext, "INVALID_CONFIG")
	d.pendingPayments(t, s, ops.Query{Party: "other"}, "FORBIDDEN")
	d.pendingPayments(t, s, ops.Query{Until: at, From: at}, "INVALID_CONFIG")
	d.pendingPayments(t, s, ops.Query{Kind: "RECEIPT", Cursor: one.NextCursor, Limit: 1}, "INVALID_CONFIG")
	revoked := s
	revoked.Revision++
	d.pendingPayments(t, revoked, readNext, "INVALID_CONFIG")
	revoked.Grants = []string{"OPS_CONTEXT", "CASH_READ"}
	d.pendingPayments(t, revoked, readNext, "FORBIDDEN")
	// An inaccessible account entering the queue cannot change this reader's cut.
	apply(ctx, d.a, paymentTrust(hidden)).check(t, nil, false)
	two := d.pendingPayments(t, s, readNext, "")
	if len(two.Items) != 1 || two.NextCursor == "" || two.AsOf != one.AsOf || two.Items[0].RecordedAt != at ||
		two.Items[0].PendingID >= one.Items[0].PendingID {
		t.Fatal("same-time page lost order", two)
	}
	three := d.pendingPayments(t, s, ops.Query{Limit: 1, Cursor: two.NextCursor}, "")
	if len(three.Items) != 1 || three.NextCursor != "" || three.AsOf != one.AsOf || three.Items[0].RecordedAt >= at ||
		three.Items[0].Legs[0].Amount != "3" {
		t.Fatal("older page lost", three)
	}
	all := d.pendingPayments(t, s, ops.Query{Party: "client", Kind: "RECEIPT"}, "")
	if !reflect.DeepEqual(all.Items, []mv.PendingItem{one.Items[0], two.Items[0], three.Items[0]}) {
		t.Fatal("partial or duplicate page", all)
	}
	full := d.pendingPayments(t, pendingReader(), ops.Query{}, "")
	if len(full.Items) != 5 {
		t.Fatal("wrong legal entity", full)
	}
	for _, row := range all.Items {
		if !slices.ContainsFunc(full.Items, func(item mv.PendingItem) bool { return reflect.DeepEqual(item, row) }) {
			t.Fatal("ID varies by reader")
		}
	}
	other = pendingReader()
	other.Entity = "neighbor"
	rows := d.pendingPayments(t, other, ops.Query{}, "").Items
	if len(rows) != 1 || slices.ContainsFunc(full.Items, func(item mv.PendingItem) bool { return item.PendingID == rows[0].PendingID }) {
		t.Fatal("identity crossed entities")
	}
	apply(ctx, d.a, paymentTrust(fresh)).check(t, nil, false)
	d.pendingPayments(t, s, readNext, "VERSION_CONFLICT")
	later := d.pendingPayments(t, s, q, "")
	d.submit(t, d.confirmed(t, c), "")
	d.pendingPayments(t, s, ops.Query{Limit: 1, Cursor: later.NextCursor}, "VERSION_CONFLICT")
	// Same count and millisecond as the original cut, but a different set.
	d.pendingPayments(t, s, readNext, "VERSION_CONFLICT")
	if got := d.pendingPayments(t, s, ops.Query{}, ""); len(got.Items) != 3 || slices.ContainsFunc(got.Items, func(item mv.PendingItem) bool { return item.Legs[0].Amount == "1" }) {
		t.Fatal("posted customer proof still pending", got)
	}
}

// A trusted record of a blockchain payment must remain visible for review
// when the counterparty was never approved. A rejected command alone cannot
// create such a record or reveal a target, a transaction hash or an address.
func TestPendingMovementsChain(t *testing.T) {
	d, s := payments(t), pendingReader()
	in := obBitcoin(t, d)
	out := in
	out.LegID, out.Source, out.Amount, out.RecipientID, out.RecipientVersion = "out", "", "-0.01", "unlisted", "1"
	out.Reference, out.Proof = strings.Repeat("9", 64), "outgoing-btc"
	c := mv.Command{OperationID: "missing-destination", Kind: "CAPITAL_OUT", Legs: []mv.Leg{out}, Reason: "verified externally"}
	d.preview(t, c, "NOT_FOUND")
	if len(d.pendingPayments(t, s, ops.Query{}, "").Items) != 0 {
		t.Fatal("unverified request entered queue")
	}
	proof := mv.Verification{Entity: s.Entity, Kind: c.Kind, Verifier: "auditor", Legs: []mv.Evidence{{Leg: out, TargetRef: strings.Repeat("e", 64), Counter: "equity", OccurredAt: d.paymentAt(t)}}}
	apply(t.Context(), d.a, paymentTrust(proof)).check(t, nil, false)
	d.preview(t, c, "EVIDENCE_MISMATCH")
	c.Snapshot = strings.Repeat("a", 64)
	d.submit(t, d.prepare(t, c), "NOT_FOUND")
	apply(t.Context(), d.a, paymentTrust(mv.Verification{Entity: s.Entity, Kind: "CAPITAL_IN", Verifier: "auditor", Legs: []mv.Evidence{{Leg: in, Counter: "equity", OccurredAt: d.paymentAt(t)}}})).check(t, nil, false)
	// The importer can attest to a transfer even when registration still
	// requires verification of the destination account and allowlist.
	out.LedgerKey, out.ExternalID, out.Reference, out.Proof = "other-wallet", "elsewhere", strings.Repeat("1", 64), "top-send"
	in.Reference, in.Proof = strings.Repeat("2", 64), "top-receive"
	at := d.paymentAt(t)
	apply(t.Context(), d.a, paymentTrust(mv.Verification{Entity: s.Entity, Kind: "TOP_UP", Verifier: "auditor", Legs: []mv.Evidence{
		{Leg: out, TargetRef: proof.Legs[0].TargetRef, OccurredAt: at}, {Leg: in, OccurredAt: at}}})).check(t, nil, false)
	page := d.pendingPayments(t, s, ops.Query{Currency: "BTC"}, "")
	if len(page.Items) != 3 || page.Items[0].Kind != "TOP_UP" || page.Items[1].Kind != "CAPITAL_IN" || page.Items[2].Kind != "CAPITAL_OUT" ||
		len(page.Items[0].Legs) != 2 || page.Items[2].Legs[0].Network != "BITCOIN" || page.Items[2].Legs[0].Amount != "-0.01" {
		t.Fatal("unregistered chain receipts", page)
	}
	wire, err := json.Marshal(page)
	requireOK(t, err)
	for _, hidden := range []string{c.Legs[0].Proof, c.Legs[0].Reference, out.RecipientID, proof.Legs[0].TargetRef, in.Source, "proof-btc", "top-send", "top-receive"} {
		if strings.Contains(string(wire), hidden) {
			t.Fatal("chain metadata escaped")
		}
	}
	expect(t, d.b, `(SELECT count(*)=4 FROM ops_pending_payments) AND NOT EXISTS(SELECT FROM ops_movement_legs)
 AND NOT EXISTS(SELECT FROM ops_commands) AND NOT EXISTS(SELECT FROM journals) AND NOT EXISTS(SELECT FROM registry_movements)`)
}
