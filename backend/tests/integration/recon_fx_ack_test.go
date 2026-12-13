//go:build integration

package integration

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"

	board "github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
	"github.com/jackc/pgx/v5"
)

// The independent statement knows the broker's order id. A successful
// acknowledgement confirms that identity, without booking a trade.
func TestReconFXAcknowledgedBeforeFill(t *testing.T) {
	t.Run("direct", reconFXDirect)
	t.Run("literal", reconFXLiteral)
	t.Run("upgrade", reconFXUpgrade)
	t.Run("status", reconFXStatus)
	t.Run("untrusted", reconFXUntrusted)
	t.Run("accounts", reconFXAccounts)
}

func reconFXPeer(t *testing.T) *brokerTrial {
	t.Helper()
	b := newBroker(t, "2")
	for _, name := range []string{"00006_capacity", "00012_orders", "00013_funding", "00014_settlement", "00016_recon", "00017_statements"} {
		extendSchema(t, b.d, name)
	}
	b.submit()
	return b
}

func fxCutSpec(ref string, peers ...*brokerTrial) recon.Capture {
	spec := reconCapture(ref)
	spec.Brokers = nil
	for _, peer := range peers {
		spec.Brokers = append(spec.Brokers,
			recon.Mapping{Ledger: peer.a.Position, Venue: peer.a.Venue, Account: peer.a.Alias, Field: "POSITION", Revision: 1},
			recon.Mapping{Ledger: peer.a.Collateral, Venue: peer.a.Venue, Account: peer.a.Alias, Field: "MARGIN", Revision: 1})
	}
	return spec
}

// Use the previous one-statement capture shape for upgrade regressions.
// No UPDATE to a cut or a completed batch is needed.
func oldReconCut(t *testing.T, d *database, spec recon.Capture) int64 {
	t.Helper()
	mapping, err := json.Marshal(spec.Brokers)
	requireOK(t, err)
	var oldID int64
	requireOK(t, d.a.QueryRow(t.Context(), `INSERT INTO recon_cuts(entity_id,reference,actor,owner_key,zone,captured_us,snapshot,brokers,material)
        SELECT $1,$2,$3,$4,$5,(extract(epoch FROM statement_timestamp())*1000000)::bigint,pg_current_snapshot()::text,
        $6::jsonb,recon_spot_net($1,recon_material($1,$6)) RETURNING id`, spec.Entity, spec.Reference, spec.Actor,
		spec.Owner, spec.Zone, mapping).Scan(&oldID))
	return oldID
}

type cutIssue struct {
	cut, run int64
	name     string
}

func auditOrderCuts(t *testing.T, d *database, want ...cutIssue) {
	t.Helper()
	sql, err := os.ReadFile("../../../scripts/audit_order_cuts.sql")
	requireOK(t, err)
	ctx := t.Context()
	tx, err := d.b.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	requireOK(t, err)
	defer func() { requireOK(t, tx.Rollback(ctx)) }()
	rows, err := tx.Query(ctx, string(sql))
	requireOK(t, err)
	defer rows.Close()
	var got []cutIssue
	for rows.Next() {
		var c cutIssue
		var run *int64
		var orders int64
		requireOK(t, rows.Scan(&c.cut, &run, &c.name, &orders))
		if run != nil {
			c.run = *run
		}
		if orders != 1 {
			t.Fatal("unexpected affected order count")
		}
		got = append(got, c)
	}
	requireOK(t, rows.Err())
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("candidates %+v, want %+v", got, want)
	}
}

func reconFXUpgrade(t *testing.T) {
	d, _ := orderSchema(t)
	extendSchema(t, d, "00016_recon")
	configureOrders(t, d)
	expect(t, d.a, "to_regclass('fx_trade_received') IS NULL")
	spec := reconCapture("old-spot-cut")
	id := oldReconCut(t, d, spec)
	req := recon.Request{Entity: spec.Entity, Actor: spec.Actor, Owner: spec.Owner, Reference: "old-spot-report", CutID: id}
	old := compare(t, d, req, nil)
	up, down := extendSchema(t, d, "00025_fix_execution")
	requireOK(t, d.migrate(t.Context(), down))
	requireOK(t, d.migrate(t.Context(), up))
	if !reflect.DeepEqual(capture(t, d, spec), old.Cut) || !reflect.DeepEqual(compare(t, d, req, nil), old) {
		t.Fatal("pre-FIX cut or report changed after migration replay")
	}
	fresh := capture(t, d, reconCapture("current-spot-cut"))
	expect(t, d.b, `(SELECT a.material=b.material AND a.id<>b.id FROM recon_cuts a,recon_cuts b WHERE a.id=$1 AND b.id=$2)`, id, fresh.ID)
}

// UNKNOWN can be a genuine venue id. It cannot stand in for a missing one.
func reconFXLiteral(t *testing.T) {
	b := reconFXPeer(t)
	before := capture(t, b.d, fxCutSpec("literal-before", b))
	at := brokerNow()
	body := fmt.Sprintf("37=UNKNOWN|11=%s|17=ACK|150=0|39=0|1=%s|55=%s|460=4|54=%s|38=1000|40=2|44=%s|15=EUR|59=3|151=1000|14=0|6=0|75=%s|60=%s|",
		b.r.Intent.ClientID(), b.a.Alias, b.a.Pair, b.side, b.price, at.Format("20060102"), at.Format(brokerStamp))
	b.apply(fxFrame{kind: "8", seq: 2, body: body}.wire(b.a.Binding, at))
	after := capture(t, b.d, fxCutSpec("literal-after", b))
	checkFXCut(t, b, after, "ACCEPTED", "UNKNOWN", "0", false)
	for _, c := range []recon.Cut{before, after} {
		id := b.r.Intent.ClientID()
		s := sheet(c, b.a.Venue, b.a.Alias, "id-reuse",
			datum("ORDER", b.a.Pair, id, "STATE", "ACCEPTED"), datum("ORDER", b.a.Pair, id, "REMOTE_ID", "UNKNOWN"),
			datum("ORDER", b.a.Pair, id, "SIDE", "SELL"), datum("ORDER", b.a.Pair, id, "QUANTITY", "1000"),
			datum("ORDER", b.a.Pair, id, "FILLED", "0"))
		req := recon.Request{Entity: c.Entity, Reference: fmt.Sprintf("literal-%d", c.ID), Actor: "operator", Owner: "finance", CutID: c.ID, Sheets: []recon.Sheet{s}}
		r := compare(t, b.d, req, nil)
		var n int
		for _, f := range r.Findings {
			if f.Check != recon.Order {
				continue
			}
			n++
			if f.Reason != "DIFFERENCE" || f.Difference != "" || (f.Field != "REMOTE_ID" && f.Field != "STATE") ||
				(f.Field == "REMOTE_ID" && (f.Observed != "UNKNOWN" || recon.ValidRef(f.Expected))) {
				t.Fatal("venue identity confused with local placeholder", f)
			}
		}
		if c.ID == before.ID && n != 2 || c.ID == after.ID && n != 0 {
			t.Fatalf("order discrepancies %d, expected two before ACK and none after", n)
		}
		if !reflect.DeepEqual(compare(t, b.d, req, nil), r) {
			t.Fatal("literal id replay")
		}
	}
	checkFXCut(t, b, before, "SENDING", "[UNCONFIRMED]", "0", false)
	auditOrderCuts(t, b.d)
}

func reconFXDirect(t *testing.T) {
	b := reconFXPeer(t)
	cut := func(ref string) recon.Cut {
		t.Helper()
		return capture(t, b.d, fxCutSpec(ref, b))
	}
	check := func(c recon.Cut, ref, state, remote string, want map[string][2]string) recon.Report {
		t.Helper()
		id := b.r.Intent.ClientID()
		s := sheet(c, b.a.Venue, b.a.Alias, "order-sheet",
			datum("ORDER", b.a.Pair, id, "STATE", state),
			datum("ORDER", b.a.Pair, id, "REMOTE_ID", remote),
			datum("ORDER", b.a.Pair, id, "SIDE", "SELL"),
			datum("ORDER", b.a.Pair, id, "QUANTITY", "1000"),
			datum("ORDER", b.a.Pair, id, "FILLED", "0"))
		r := compare(t, b.d, recon.Request{Entity: c.Entity, Reference: ref, Actor: "operator", Owner: "finance", CutID: c.ID, Sheets: []recon.Sheet{s}}, nil)
		got := map[string][2]string{}
		for _, v := range r.Findings {
			if v.Check != recon.Order {
				continue
			}
			if _, exists := got[v.Field]; exists || v.Source != s.Source || v.Kind != "ORDER" || v.Reference != id || v.Asset != b.a.Pair {
				t.Fatal("unexpected order discrepancy", ref)
			}
			got[v.Field] = [2]string{v.Expected, v.Observed}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: order discrepancies %v, want %v", ref, got, want)
		}
		return r
	}
	before := cut("sent")
	sent := map[string][2]string{"STATE": {"SENDING", "ACCEPTED"}, "REMOTE_ID": {"[UNCONFIRMED]", "BR-hedge-one"}}
	oldSent := map[string][2]string{"STATE": {"SENDING", "ACCEPTED"}, "REMOTE_ID": {"UNKNOWN", "BR-hedge-one"}}
	stored := check(before, "sent-batch", "ACCEPTED", "BR-hedge-one", sent)
	at := brokerNow()
	b.apply(b.exec(2, "ACK", "0", "0", "1000", "0", "", "", at, false))
	// Recreate the previous capture SQL on the same evidence. A retry of
	// that historical reference must never backfill a later projection.
	legacySpec := fxCutSpec("pre-projection", b)
	oldID := oldReconCut(t, b.d, legacySpec)
	legacy := cut(legacySpec.Reference)
	if legacy.ID != oldID {
		t.Fatal("legacy capture reference was reissued")
	}
	checkFXCut(t, b, legacy, "SENDING", "UNKNOWN", "0", false)
	report := check(legacy, "legacy-batch", "ACCEPTED", "BR-hedge-one", oldSent)
	acked := cut("acknowledged")
	b.apply(b.exec(2, "ACK", "0", "0", "1000", "0", "", "", at, true))
	replayed := cut("after-replay")
	expect(t, b.d.b, `(SELECT state='SENDING' AND filled=0 AND in_flight=1000 AND external_id IS NULL FROM venue_orders)
        AND (SELECT count(*)=1 FROM fx_trade_received WHERE outcome='APPLIED' AND state='ACCEPTED' AND remote_id='BR-hedge-one')
        AND (SELECT count(*)=1 FROM fx_trade_received WHERE outcome='DUPLICATE')
        AND (SELECT credit=1000 AND margin=20 FROM fx_broker_holds)
        AND NOT EXISTS(SELECT FROM venue_fills) AND NOT EXISTS(SELECT FROM journals WHERE purpose='broker')`)
	// A later fill must not affect the identity or quantity of either cut.
	b.apply(b.exec(3, "F.1", "F", "1", "600", "400", "400", "0.04", brokerNow(), false))
	if !reflect.DeepEqual(cut("sent"), before) || !reflect.DeepEqual(cut("acknowledged"), acked) || !reflect.DeepEqual(check(before, "sent-batch", "ACCEPTED", "BR-hedge-one", sent), stored) {
		t.Fatal("historical order evidence changed")
	}
	if !reflect.DeepEqual(cut(legacySpec.Reference), legacy) || !reflect.DeepEqual(check(legacy, "legacy-batch", "ACCEPTED", "BR-hedge-one", oldSent), report) {
		t.Fatal("legacy batch was recalculated using current FIX state")
	}
	checkFXCut(t, b, acked, "ACCEPTED", "BR-hedge-one", "0", false)
	checkFXCut(t, b, replayed, "ACCEPTED", "BR-hedge-one", "0", false)
	check(acked, "ack-batch", "ACCEPTED", "BR-hedge-one", map[string][2]string{})
	check(acked, "stale-order", "SENDING", "UNKNOWN", map[string][2]string{"STATE": {"ACCEPTED", "SENDING"}, "REMOTE_ID": {"BR-hedge-one", "UNKNOWN"}})
	check(replayed, "replay-batch", "ACCEPTED", "BR-hedge-one", map[string][2]string{})
	auditOrderCuts(t, b.d, cutIssue{legacy.ID, report.ID, "AMBIGUOUS_PENDING_ID"})
}

// Inspect the immutable cut rather than asking the trading service for the
// order's current state. Compare the complete five-field order exactly once.
func checkFXCut(t *testing.T, b *brokerTrial, c recon.Cut, state, remote, filled string, review bool) string {
	t.Helper()
	ctx := t.Context()
	var raw []byte
	var trace string
	requireOK(t, b.d.b.QueryRow(ctx, `SELECT c.material,'H'||o.id FROM recon_cuts c
        JOIN venue_orders o ON o.entity_id=c.entity_id
        WHERE c.id=$1 AND c.entity_id=$2 AND o.venue=$3 AND o.venue_account=$4 AND o.pair=$5 AND o.client_order_id=$6`,
		c.ID, b.a.Entity, b.a.Venue, b.a.Alias, b.a.Pair, b.r.Intent.ClientID()).Scan(&raw, &trace))
	var cut struct{ Metrics []recon.Metric }
	requireOK(t, json.Unmarshal(raw, &cut))
	fields := map[string]string{"STATE": state, "REMOTE_ID": remote, "FILLED": filled, "SIDE": "SELL", "QUANTITY": "1000"}
	for _, m := range cut.Metrics {
		if m.Check != recon.Order || m.Trace != trace {
			continue
		}
		switch {
		case m.Field == "REVIEW":
			if !review || m.Kind != "LOCAL" || m.Reference != trace || m.Asset != b.a.Pair || m.Source != (recon.Source{}) || m.Value != "CLEAR" || m.Compare != "OPEN" {
				t.Fatal("unexpected, repeated or misattributed order review")
			}
			review = false
		case m.Kind == "ORDER":
			if m.Venue != b.a.Venue || m.Account != b.a.Alias || m.Asset != b.a.Pair || m.Reference != b.r.Intent.ClientID() || fields[m.Field] != m.Value || m.Value == "" {
				t.Fatalf("wrong or repeated order field %s at cut %d", m.Field, c.ID)
			}
			delete(fields, m.Field)
		}
	}
	if review || len(fields) != 0 {
		t.Fatal("incomplete order evidence")
	}
	return trace
}

func reconFXStatus(t *testing.T) {
	b := reconFXPeer(t)
	// The initial acknowledgement was lost. Only a requested reply after
	// reconnect confirms the original id. A repeat must not duplicate it.
	b.connect(2)
	b.lookup()
	b.apply(b.exec(3, "0", "I", "0", "1000", "0", "", "", brokerNow(), false))
	b.lookup()
	b.apply(b.exec(4, "0", "I", "0", "1000", "0", "", "", brokerNow(), false))
	c := capture(t, b.d, fxCutSpec("lookup", b))
	expect(t, b.d.b, `(SELECT count(*)=2 FROM fx_trade_received WHERE outcome='STATUS' AND state='ACCEPTED')
        AND NOT EXISTS(SELECT FROM fx_trade_received WHERE outcome='APPLIED')
        AND (SELECT count(*)=1 FROM fx_trade_sent WHERE kind='D')`)
	b.apply(b.exec(5, "F1", "F", "1", "600", "400", "400", "0.04", brokerNow(), false))
	partial := capture(t, b.d, fxCutSpec("partial", b))
	b.apply(b.exec(6, "X1", "C", "C", "0", "400", "", "", brokerNow(), false))
	canceled := capture(t, b.d, fxCutSpec("cancel-rest", b))
	checkFXCut(t, b, c, "ACCEPTED", "BR-hedge-one", "0", false)
	checkFXCut(t, b, partial, "PARTIAL", "BR-hedge-one", "400", false)
	checkFXCut(t, b, canceled, "CANCELED", "BR-hedge-one", "400", false)
	expect(t, b.d.b, `(SELECT count(*)=1 FROM venue_fills) AND NOT EXISTS(SELECT FROM fx_broker_holds)`)
}

func reconFXConflict(t *testing.T, b *brokerTrial, raw string) {
	t.Helper()
	b.send(raw)
	if !errors.Is(b.link.Read(t.Context()), venue.ErrConflict) {
		t.Fatal("expected a persisted FIX contradiction")
	}
}

func reconFXUntrusted(t *testing.T) {
	b := reconFXPeer(t)
	// A syntactically accepted order status is not evidence if no lookup
	// requested it. It raises a review without supplying a remote identity.
	reconFXConflict(t, b, b.exec(2, "0", "I", "0", "1000", "0", "", "", brokerNow(), false))
	c := capture(t, b.d, fxCutSpec("unsolicited", b))
	checkFXCut(t, b, c, "SENDING", "[UNCONFIRMED]", "0", true)
	legacy := oldReconCut(t, b.d, fxCutSpec("old-contradiction", b))
	auditOrderCuts(t, b.d, cutIssue{legacy, 0, "AMBIGUOUS_PENDING_ID"}, cutIssue{legacy, 0, "CHECK_FIX_CONFLICT"})
	expect(t, b.d.b, `(SELECT count(*)=1 FROM fx_trade_received WHERE outcome='CONFLICT' AND order_id IS NOT NULL)
        AND (SELECT credit=1000 FROM fx_broker_holds) AND NOT EXISTS(SELECT FROM venue_fills)`)
}

func reconFXAccounts(t *testing.T) {
	x := newFXTrace(t, "fx", "other")
	a, b := x.brokers[0], x.brokers[1]
	d := a.d
	x.place("fx-ack", "0.02", "1000")
	a.submit()
	a.apply(a.exec(2, "ACK", "0", "0", "1000", "0", "", "", brokerNow(), false))
	a.apply(a.exec(3, "cancel", "C", "C", "0", "0", "", "", brokerNow(), false))
	// A different account can reuse the previous execution id. The closed
	// order must keep its own state even when either peer is under review.
	b.submit()
	cut := func(ref string) recon.Cut {
		t.Helper()
		return capture(t, d, fxCutSpec(ref, a, b))
	}
	waiting := cut("different-account")
	b.apply(b.exec(2, "ACK", "0", "0", "1000", "0", "", "", brokerNow(), false))
	unmatchedFIX(t, a, 4)
	good := cut("ack-only")
	// A contradictory rejection and another known-order contradiction in
	// a new session result in one review, retaining the verified remote id.
	reconFXConflict(t, b, b.exec(3, "X1", "8", "8", "0", "0", "", "", brokerNow(), false))
	b.connect(4)
	b.lookup()
	reconFXConflict(t, b, b.exec(5, "0", "I", "0", "1000", "0", "", "", brokerNow(), false))
	bad := cut("conflicted")
	expect(t, d.a, `(SELECT count(*)=2 AND count(DISTINCT order_id)=1 FROM fx_trade_received WHERE outcome='CONFLICT' AND order_id IS NOT NULL)
        AND (SELECT count(*)=1 FROM fx_trade_received WHERE outcome='CONFLICT' AND order_id IS NULL)
        AND (SELECT credit=1000 FROM fx_broker_holds) AND NOT EXISTS(SELECT FROM venue_fills)`)
	checkFXCut(t, b, waiting, "SENDING", "[UNCONFIRMED]", "0", false)
	checkFXCut(t, b, good, "ACCEPTED", "BR-independent-other", "0", false)
	known := checkFXCut(t, b, bad, "ACCEPTED", "BR-independent-other", "0", true)
	for _, c := range []recon.Cut{waiting, good, bad} {
		checkFXCut(t, a, c, "CANCELED", "BR-independent-fx", "0", false)
	}
	for _, c := range []recon.Cut{good, bad} {
		var sheets []recon.Sheet
		for _, row := range []struct {
			peer  *brokerTrial
			state string
		}{{a, "CANCELED"}, {b, "ACCEPTED"}} {
			p := row.peer
			id := p.r.Intent.ClientID()
			sheets = append(sheets, sheet(c, p.a.Venue, p.a.Alias, "independent",
				datum("ORDER", p.a.Pair, id, "STATE", row.state), datum("ORDER", p.a.Pair, id, "REMOTE_ID", "BR-"+p.r.Intent.Trigger),
				datum("ORDER", p.a.Pair, id, "QUANTITY", "1000"), datum("ORDER", p.a.Pair, id, "SIDE", "SELL"), datum("ORDER", p.a.Pair, id, "FILLED", "0")))
		}
		ref := "before-conflict"
		if c.ID == bad.ID {
			ref = "after-conflict"
		}
		r := compare(t, d, recon.Request{Entity: c.Entity, Reference: ref, Actor: "operator", Owner: "finance", CutID: c.ID, Sheets: sheets}, nil)
		page := boardGet(t, d, boardOperator(), r, "")
		want := c.ID == bad.ID
		for _, l := range page.Items {
			if l.Code != recon.Order || l.State == board.Match {
				continue
			}
			if !want || l.Reference != known || l.Field != "REVIEW" || l.Expected != "CLEAR" || l.Observed != "OPEN" || l.Severity != board.Red {
				t.Fatal("wrong FIX finding on operations board")
			}
			want = false
		}
		if want {
			t.Fatal("lost the contradictory acknowledgement on the operations board")
		}
	}
}
