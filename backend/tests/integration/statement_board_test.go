//go:build integration

package integration

import (
	"fmt"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/statement"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

// TestStatementJointBoard passes four independent local CSV formats through
// the immutable statement chain and the authenticated operations read side.
func TestStatementJointBoard(t *testing.T) {
	d, _ := boardSchema(t)
	explainTrades(t, d)
	extendSchema(t, d, "00011_identity")
	ctx := t.Context()
	fixture := reconcileFixture(t, d)
	// Only the generated order identifier and execution instant come from the
	// simulated counterparty. No expected amounts are copied from the cut.
	var order, tradeAt string
	for _, row := range fixture.Sheets[0].Rows {
		switch row.Field {
		case "STATE":
			order = row.Reference
		case "EXECUTED_US":
			tradeAt = row.Value
		}
	}
	if order == "" || tradeAt == "" {
		t.Fatal("missing simulated order identifiers")
	}
	for _, venue := range []string{"bitstamp", "kraken"} {
		apply(ctx, d.a, openAccount(postgres.Account{Entity: "issuer", Key: "stock-" + venue, Category: "VENUE", Owner: venue, Subaccount: "demo", Currency: "BTC"})).check(t, nil, false)
	}
	apply(ctx, d.a, post(postgres.Journal{Entity: "issuer", Kind: "OPENING", Reference: "joint-spot", Purpose: "fixture", Actor: "operator", Lines: []postgres.Entry{
		{Account: "stock-bitstamp", Currency: "BTC", Side: "D", Amount: "3"},
		{Account: "stock-kraken", Currency: "BTC", Side: "D", Amount: "4"},
		{Account: "capital", Currency: "BTC", Side: "C", Amount: "7"},
	}})).check(t, nil, false)
	cut := capture(t, d, reconCapture("joint-cut"))
	asof := cut.At.UnixMicro()
	yesterday := cut.At.Add(-24 * time.Hour).UnixMicro()
	books := func() string {
		t.Helper()
		var data string
		requireOK(t, d.b.QueryRow(ctx, `SELECT jsonb_agg(row_data ORDER BY row_data)::text FROM (
		  SELECT jsonb_build_array('account',to_jsonb(a)) row_data FROM ledger_accounts a
		  UNION ALL SELECT jsonb_build_array('journal',to_jsonb(j)) FROM journals j
		  UNION ALL SELECT jsonb_build_array('entry',to_jsonb(e)) FROM entries e
		  UNION ALL SELECT jsonb_build_array('fill',to_jsonb(f)) FROM venue_fills f
		) facts`).Scan(&data))
		return data
	}
	baseline := books()

	// The spot venues share the account alias, cursor and trade ID. The two
	// additional trades are external-only, even when the first venue matches.
	const (
		a  = "record,symbol,id,field,value,time_us\n"
		b  = "time_us,id,type,pair,attribute,value\n"
		c  = "kind,asset,reference,field,value,effective_us\n"
		fx = "asof_us,kind,reference,currency,field,amount\n"
	)
	load := func(profile, venue, account, csv string, amend bool) recon.Cursor {
		t.Helper()
		meta := recon.Page{Source: recon.Source{Venue: venue, Account: account}, Entity: cut.Entity, Actor: "collector", Profile: profile,
			CutID: cut.ID, CutUS: asof, ObservedUS: orderClock(t, d).UnixMicro(), Sequence: 1, Cursor: "one", Complete: true}
		if amend {
			meta.Sequence, meta.Cursor, meta.Previous, meta.Amends = 2, "two", "one", "one"
		}
		meta.Proof = venue + "-" + meta.Cursor
		page, err := statement.Read([]byte(csv), meta)
		requireOK(t, err)
		apply(ctx, d.a, statementAdd(page)).check(t, nil, false)
		return recon.Cursor{Source: meta.Source, Cursor: meta.Cursor}
	}
	spot := load(recon.SpotA, "alpha", "demo", a+fmt.Sprintf(`ORDER,BTC/USDT,%[1]s,STATE,PARTIAL,%[3]d
ORDER,BTC/USDT,%[1]s,SIDE,BUY,%[3]d
ORDER,BTC/USDT,%[1]s,QUANTITY,0.3,%[3]d
ORDER,BTC/USDT,%[1]s,FILLED,0.08,%[3]d
ORDER,BTC/USDT,%[1]s,REMOTE_ID,wrong-order,%[3]d
FILL,BTC/USDT,trade-1,ORDER_ID,%[1]s,%[2]s
FILL,BTC/USDT,trade-1,QUANTITY,0.08,%[2]s
FILL,BTC/USDT,trade-1,PRICE,100,%[2]s
FILL,BTC/USDT,trade-1,FEE_ASSET,USDT,%[2]s
FILL,BTC/USDT,trade-1,EXECUTED_US,%[2]s,%[2]s
BALANCE,BTC,BTC,AVAILABLE,2.08,%[3]d
BALANCE,BTC,BTC,FROZEN,0,%[3]d
BALANCE,ETH,ETH,AVAILABLE,2,%[3]d
BALANCE,ETH,ETH,FROZEN,0,%[3]d
BALANCE,USDT,USDT,AVAILABLE,199969.97,%[3]d
BALANCE,USDT,USDT,FROZEN,22.022,%[3]d
`, order, tradeAt, asof), false)
	second := load(recon.SpotB, "bitstamp", "demo", b+fmt.Sprintf(`%d,trade-1,FILL,BTC/USDT,QUANTITY,0.01
%d,BTC,BALANCE,BTC,AVAILABLE,3
%d,BTC,BALANCE,BTC,FROZEN,0
`, yesterday, asof, asof), false)
	third := load(recon.SpotC, "kraken", "demo", c+fmt.Sprintf(`FILL,BTC/USDT,trade-1,QUANTITY,0.02,%d
BALANCE,BTC,BTC,AVAILABLE,4,%d
BALANCE,BTC,BTC,FROZEN,0,%d
`, yesterday, asof, asof), false)
	// Equal total balance, but a one-unit discrepancy on each broker book.
	broker := load(recon.FX, "fx", "desk", fx+fmt.Sprintf(`%d,BROKER,USD,USD,POSITION,13
%d,BROKER,USD,USD,MARGIN,6
`, asof, asof), false)
	original := recon.Batch{Entity: cut.Entity, Actor: "task", Owner: "finance", Reference: "joint-original", CutID: cut.ID,
		Statements: []recon.Cursor{spot, second, third, broker}}
	first := statementCompare(t, d, original, nil)
	reader := financeLogin(t, d, id.OpsReader)
	read := func(report recon.Report, batch recon.Batch, findings int) board.Page {
		t.Helper()
		key := "B-" + strconv.FormatInt(report.ID, 10)
		detail := reader.get(t, ops.Query{Resource: "reconciliations", ID: key}).(ops.Batch)
		if detail.ID != key || detail.NextCursor != "" || len(detail.Findings) != findings || len(detail.Cursors) != 4 {
			t.Fatal("incomplete four-source report")
		}
		for i, x := range batch.Statements {
			if detail.Cursors[i] != (ops.Cursor{Venue: x.Venue, Account: x.Account, Cursor: x.Cursor}) {
				t.Fatal("wrong statement chain in operations")
			}
		}
		p := reader.get(t, ops.Query{Resource: "recon-board", ID: key, Limit: 100}).(board.Page)
		if p.Batch != key || p.AsOf != cut.At.UTC().Format(board.UTC) || p.Zone != cut.Zone || p.NextCursor != "" ||
			len(p.Checks) != 13 || p.Checks[2].Code != recon.Stock || p.Checks[2].State != board.Match || p.Checks[2].Count != "10" {
			t.Fatal("operations lost the shared cut or a venue balance")
		}
		return p
	}
	check := func(page board.Page, venue, field, expected, observed, severity, reason string) {
		t.Helper()
		matches := 0
		for _, l := range page.Items {
			if l.Venue != venue || l.Field != field {
				continue
			}
			matches++
			if l.Expected != expected || l.Observed != observed || l.Severity != severity || l.Reason != reason ||
				(reason == "MISSING_INTERNAL" && (l.Reference != "trade-1" || l.Account != "demo" || l.Code != recon.Order)) ||
				(venue == "fx" && (l.Asset != "USD" || l.Account != "desk" || l.Code != recon.Broker)) {
				t.Fatalf("unexpected %s %s result", venue, field)
			}
		}
		if matches != 1 {
			t.Fatalf("expected one %s %s result, got %d", venue, field, matches)
		}
	}
	before := read(first, original, 6)
	if before.Checks[1].Missing != "1" || before.Checks[7].Code != recon.Broker || before.Checks[7].Unexplained != "2" {
		t.Fatal("missing fee or offsetting broker discrepancies were hidden")
	}
	check(before, "alpha", "REMOTE_ID", "remote-8", "wrong-order", board.Red, "DIFFERENCE")
	check(before, "alpha", "FEE", "0.008", "", board.Yellow, "MISSING_EXTERNAL")
	check(before, "fx", "POSITION", "12", "13", board.Red, "DIFFERENCE")
	check(before, "fx", "MARGIN", "7", "6", board.Red, "DIFFERENCE")

	// A new run on the same cut may select newer completed pages independently.
	// The late fee remains on yesterday's trade; no current balance is backdated.
	revised := original
	revised.Reference = "joint-amended"
	revised.Statements = []recon.Cursor{
		load(recon.SpotA, "alpha", "demo", a+fmt.Sprintf("ORDER,BTC/USDT,%s,REMOTE_ID,remote-8,%d\nFILL,BTC/USDT,trade-1,FEE,0.008,%s\n", order, asof, tradeAt), true),
		load(recon.SpotB, "bitstamp", "demo", b+fmt.Sprintf("%d,trade-1,FILL,BTC/USDT,FEE,0.001\n", yesterday), true),
		third,
		load(recon.FX, "fx", "desk", fx+fmt.Sprintf("%d,BROKER,USD,USD,POSITION,12\n%d,BROKER,USD,USD,MARGIN,7\n", asof, asof), true),
	}
	updated := statementCompare(t, d, revised, nil)
	after := read(updated, revised, 3)
	if after.Checks[1].Missing != "0" || after.Checks[1].Unexplained != "3" || after.Checks[7].State != board.Match {
		t.Fatal("incorrect residual differences after amendments")
	}
	check(after, "alpha", "REMOTE_ID", "remote-8", "remote-8", board.None, "")
	check(after, "alpha", "FEE", "0.008", "0.008", board.None, "")
	check(after, "fx", "POSITION", "12", "12", board.None, "")
	check(after, "fx", "MARGIN", "7", "7", board.None, "")
	check(after, "bitstamp", "FEE", "", "0.001", board.Red, "MISSING_INTERNAL")
	for _, page := range []board.Page{before, after} {
		check(page, "bitstamp", "QUANTITY", "", "0.01", board.Red, "MISSING_INTERNAL")
		check(page, "kraken", "QUANTITY", "", "0.02", board.Red, "MISSING_INTERNAL")
	}
	replay := statementCompare(t, d, original, nil)
	if first.ID == updated.ID || replay.ID != first.ID || !reflect.DeepEqual(read(replay, original, 6), before) {
		t.Fatal("amendments changed the historical report")
	}
	expect(t, d.b, `(SELECT count(*)=7 FROM statement_pages WHERE cut_id=$1)
  AND (SELECT count(*)=2 FROM recon_runs WHERE cut_id=$1)
  AND (SELECT count(*)=2 FROM statement_pages p CROSS JOIN LATERAL jsonb_array_elements(p.items) i
       WHERE p.cut_id=$1 AND p.venue='bitstamp' AND i->>'Reference'='trade-1'
       AND (i->>'EffectiveUS')::bigint=$2 AND p.observed_us>=$3)
  AND (SELECT count(*)=1 FROM venue_fills) AND (SELECT sum(fee)=0.008 FROM hedge_fill_costs)
  AND NOT EXISTS(SELECT FROM ops_commands)`, cut.ID, yesterday, asof)
	if books() != baseline {
		t.Fatal("read or amendment changed the financial records")
	}
}
