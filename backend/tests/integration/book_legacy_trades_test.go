//go:build integration

package integration

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	bk "github.com/ckanner/lp-mm/backend/internal/app/books"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

func TestBooksLegacyTrade(t *testing.T) {
	// Record genuine G0 trades before the order/receipt and book schemas exist.
	// An unrelated posting copies their label, purpose, accounts and amounts.
	d := newExecution(t)
	ctx := t.Context()
	execute(t, d.a, "UPDATE capacity_usage SET ceiling=14014")
	apply(ctx, d.a, submit(fixedTrade(t, "A"))).check(t, nil, false)
	other := journal("customer:3", "7007")
	other.Kind, other.Purpose, other.Actor = "CUSTOMER_FILL", "spot", "trader"
	other.Lines[2].Currency, other.Lines[3].Currency = "USDT", "USDT"
	apply(ctx, d.a, post(other)).check(t, nil, false)
	apply(ctx, d.a, submit(fixedTrade(t, "B"))).check(t, nil, false)

	paths, err := filepath.Glob("../../db/migrations/0*.sql")
	requireOK(t, err)
	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), ".sql")
		if name >= "00003_" && name < "00033_" {
			extendSchema(t, d, name)
		}
	}
	apply(ctx, d.a, limitsFor("", 0, dailyRule("100000"))).check(t, nil, false)
	s := opsAdmin()
	s.Grants = append(s.Grants, "JOURNAL_READ", "REGISTRY_READ", "OPS_CONTEXT")

	byOrder := bk.JournalQuery{ReferenceType: "CLIENT_ORDER", Reference: "C-A", Party: "client"}
	trace := bookList(t, d, s, byOrder, "")
	if len(trace.Items) != 1 || trace.Items[0].ID != "J-1" {
		t.Fatal(trace)
	}
	a := trace.Items[0]
	// The first book release and the payments upgrade must agree.
	extendSchema(t, d, "00033_ops_payments")
	if a.Kind != "CLIENT_TRADE" || a.Source != "CUSTOMER" || a.Reversible || a.BlockedReason != "UNSUPPORTED" ||
		len(a.Entries) != 4 || !reflect.DeepEqual(a, bookItem(t, d, s, a.ID, "")) {
		t.Fatal(a)
	}
	unbound := bookItem(t, d, s, "J-2", "")
	if unbound.Kind != "CUSTOMER_FILL" || unbound.Source != "LEDGER" || len(unbound.Links) != 0 || unbound.Reversible {
		t.Fatal(unbound)
	}
	q := bk.JournalQuery{Kind: "CLIENT_TRADE", Party: "client", Limit: 1}
	first := bookList(t, d, s, q, "")
	if len(first.Items) != 1 || first.Items[0].ID != "J-3" || first.NextCursor == "" ||
		first.Items[0].Kind != "CLIENT_TRADE" || first.Items[0].Source != "CUSTOMER" {
		t.Fatal(first)
	}
	q.Cursor = first.NextCursor
	second := bookList(t, d, s, q, "")
	if second.NextCursor != "" || !reflect.DeepEqual(second.Items, trace.Items) {
		t.Fatal(second)
	}
	// Clients explicitly asking for the raw legacy event retain the original
	// kind/source pair, independent of whether the posting is linked.
	raw := bookList(t, d, s, bk.JournalQuery{Kind: "CUSTOMER_FILL"}, "")
	if len(raw.Items) != 3 {
		t.Fatal(raw)
	}
	for _, j := range raw.Items {
		if j.Kind != "CUSTOMER_FILL" || j.Source != "LEDGER" || j.Reversible {
			t.Fatal(j)
		}
	}
	r := ops.Reversal{OperationID: "undo", JournalID: a.ID, ExpectedVersion: "1", Proof: "correction", Reason: "correction"}
	opsDo(t, d, s, r, "INVALID_CONFIG")
	r.JournalID = "J-CASH-1"
	opsDo(t, d, s, r, "NOT_FOUND")
	expect(t, d.b, `(SELECT count(*)=3 AND bool_and(event_kind='CUSTOMER_FILL') FROM journals)
		AND (SELECT count(*)=2 FROM position_events WHERE customer_trade_id IS NOT NULL)
		AND (SELECT count(*)=12 FROM entries) AND NOT EXISTS(SELECT FROM ops_commands)`)
}
