//go:build integration

package integration

import (
	"encoding/json"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"strings"
	"testing"
)

func TestBoardCheckMissingCeiling(t *testing.T) {
	d := boardSetup(t)
	d.approval.Marks = nil
	requireOK(t, d.importPolicy(t, d.approval))
	report, e := d.inspect(t, ops.Query{Resource: "checkup"})
	requireOK(t, e)
	orderQuote(t, d.database, d.scope, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, orders.ErrUnavailable)
	rows := d.query(t, ops.Query{Resource: "active-pairs"}).Items.([]board.Pair)
	if report.Complete || !rows[0].Blocked {
		t.Fatalf("red=%d complete=%t pair=%+v, quoting failed", report.Red, report.Complete, rows[0])
	}
}
func TestBoardCumulativeSpread(t *testing.T) {
	d := boardSetup(t)
	ctx := t.Context()
	var raw []byte
	requireOK(t, d.a.QueryRow(ctx, "SELECT definition FROM trading_policies WHERE pair='BTC/USDT' ORDER BY revision DESC LIMIT 1").Scan(&raw))
	var policy orders.Policy
	requireOK(t, json.Unmarshal(raw, &policy))
	policy.Tiers[len(policy.Tiers)-1].ExtraBPS = "1"
	apply(ctx, d.a, tradingRule(d.scope, btcRisk.Instrument, policy, 1)).check(t, nil, false)
	id := ops.ResourceID("issuer", "GLOBAL_BPS", "client", "client", btcRisk.Instrument)
	d.approval.Choices[id] = append(d.approval.Choices[id], "9999")
	requireOK(t, d.importPolicy(t, d.approval))
	orderQuote(t, d.database, d.scope, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"}, nil)
	r := d.rule(t, "GLOBAL_BPS")
	result, e := d.call(t, board.Change{OperationID: "badspread", ResourceID: r.ResourceID, ExpectedVersion: r.Version, OldValue: r.Value, Value: "9999", Reason: "checked"})
	if e != nil {
		opsWant(t, e, "INVALID_CONFIG")
		if after := d.rule(t, "GLOBAL_BPS"); after.Version != r.Version || after.Value != r.Value {
			t.Fatal("rejected spread was published")
		}
		return
	}
	report, e := d.inspect(t, ops.Query{Resource: "checkup"})
	requireOK(t, e)
	e = postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
		_, e := f.RequestQuote(ctx, d.scope, orders.Request{Pair: btcRisk.Instrument, Side: "BUY"})
		return e
	})
	t.Fatalf("spread 9999+1 bps saved: %v, checkup red=%v, quote error=%v", result, report.Red, e)
}

func TestBoardPairSpreadSource(t *testing.T) {
	d := boardSetup(t)
	requireOK(t, d.importPolicy(t, d.approval))
	p, g := d.rule(t, "PAIR_BPS"), d.rule(t, "GLOBAL_BPS")
	expect(t, d.a, "(SELECT definition->>'PairBPS'='' FROM trading_policies WHERE pair='BTC/USDT' ORDER BY revision DESC LIMIT 1)")
	if p.Value != "" || !strings.Contains(p.Description, g.Value+" bps") {
		t.Fatalf("unset PairBPS projected as configured: pair=%+v, global=%+v", p, g)
	}
}
