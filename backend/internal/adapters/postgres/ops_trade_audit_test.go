package postgres

import (
	"strings"
	"testing"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

func tradeRow() auditEvent {
	return auditEvent{Mark: "1:5", Stamp: orderUS, RowID: "T5", Actor: "dealer.1", ResourceID: "Q101",
		Address: "UNKNOWN", Kind: "QUOTE_ADJUSTED", Section: "trading", Result: "SUCCESS", Reason: "改单档报价",
		Trade: &ops.TradeAudit{EventID: "T5", Party: "client", Subject: "desk:1", Channel: "TRADER",
			Adjustment: &ops.QuoteAdjustment{ParentID: "Q100", Pair: "BTC/USDT", Side: "BUY", Quantity: "0.05", PriorPrice: "70070", Price: "70050"}}}
}

func TestTradeAuditGrants(t *testing.T) {
	s := staffAdmin()
	s.Role = "ops-reader"
	q := ops.Query{Resource: "audit-log", Scope: "trading", ID: "client", Actor: "dealer.1", Action: "QUOTE_ADJUSTED", ResourceID: "Q100"}
	for _, deny := range []func(*ops.Operator){
		func(v *ops.Operator) { v.Grants = []string{"OPS_CONTEXT", "AUDIT_READ", "CONFIG_READ"} },
		func(v *ops.Operator) { v.Grants = []string{"OPS_CONTEXT", "RISK_READ"} },
		func(v *ops.Operator) { v.Grants = []string{"AUDIT_READ", "RISK_READ"} },
		func(v *ops.Operator) { v.AllParties = false },
		func(v *ops.Operator) { v.AllAccounts = false },
		func(v *ops.Operator) { v.Role = "dealer" },
		func(v *ops.Operator) { v.Role = "customer" },
	} {
		v := s
		deny(&v)
		opFail(t, nil, opRead(t, v, q), "FORBIDDEN")
	}
	context := rowOf("OpsContext", orderUS, int64(1), "UTC")
	for _, bad := range []func(*ops.Query){
		func(v *ops.Query) { v.Actor = "quoted/party" },
		func(v *ops.Query) { v.ID = "not/a/party" },
		func(v *ops.Query) { v.ResourceID = strings.Repeat("a", 65) },
		func(v *ops.Query) { v.Action = "QUOTE" },
		func(v *ops.Query) { v.Action = "REJECT_" },
		func(v *ops.Query) { v.Scope = "configuration" },
		func(v *ops.Query) { v.Scope = "operations" },
	} {
		x := q
		bad(&x)
		opFail(t, []sqlStep{context}, opRead(t, s, x), "INVALID_CONFIG")
	}
	log := tradeRow()
	opSuccess(t, []sqlStep{context, rowOf("OpsTradeAuditEvents", asJSON([]auditEvent{log}))}, opRead(t, s, q))
	for _, scope := range []string{"configuration", "operations"} {
		orderRun(t, []sqlStep{context, rowOf("OpsAuditEvents", asJSON([]auditEvent{log}))}, opRead(t, s, ops.Query{Resource: "audit-log", Scope: scope}), ErrInvalid)
	}
}

func TestTradePartyFilter(t *testing.T) {
	for _, party := range []string{"client.1", "client:hk", "c" + strings.Repeat(".", 63)} {
		q := ops.Query{Scope: "trading", ID: party}
		x := tradeRow()
		x.Trade.Party = party
		if !validTradeFilter(q) || !x.validTrade("issuer", q) {
			t.Fatal("historical party rejected", party)
		}
		q.ResourceID = party
		if validTradeFilter(q) {
			t.Fatal("order references use the strict grammar")
		}
	}
	for _, party := range []string{".legacy", "a/b", "a:b " + strings.Repeat("x", 12), strings.Repeat("p", 65)} {
		if validTradeFilter(ops.Query{Scope: "trading", ID: party}) {
			t.Fatal("accepted invalid party", party)
		}
	}
}

func TestTradeAuditProjection(t *testing.T) {
	q := ops.Query{Scope: "trading", Actor: "dealer.1", ResourceID: "Q100", ID: "client", Action: "QUOTE_ADJUSTED"}
	for _, change := range []func(*auditEvent){
		func(x *auditEvent) { x.Trade = nil },
		func(x *auditEvent) { x.Section = "settings" },
		func(x *auditEvent) { x.Trade.EventID = "T4" },
		func(x *auditEvent) { x.RowID = "C5"; x.Trade.EventID = x.RowID },
		func(x *auditEvent) { x.Trade.Party = "other" },
		func(x *auditEvent) { x.Trade.Subject = "" },
		func(x *auditEvent) { x.Actor = "other" },
		func(x *auditEvent) { x.ResourceID = "H-1" },
		func(x *auditEvent) { x.Trade.Channel = "CUSTOMER" },
		func(x *auditEvent) { x.Trade.Channel = "OTHER" },
		func(x *auditEvent) { x.Kind = "FILLED" },
		func(x *auditEvent) { x.Result = "DENIED" },
		func(x *auditEvent) { x.Trade.Adjustment.ParentID = x.ResourceID },
		func(x *auditEvent) { x.Trade.Adjustment.ParentID = "Q102" },
		func(x *auditEvent) { x.Trade.Adjustment.Quantity = "0" },
		func(x *auditEvent) { x.Trade.Adjustment.PriorPrice = "1.0" },
		func(x *auditEvent) { x.Trade.Adjustment.Price = "-10" },
		func(x *auditEvent) { x.Trade.Adjustment.Pair = "BTC/BTC" },
		func(x *auditEvent) { x.Trade.Adjustment.Side = "S" },
		func(x *auditEvent) { x.Reason = "\t" },
		func(x *auditEvent) { x.Reason = "a\nb" },
		func(x *auditEvent) { x.Reason = strings.Repeat("x", 513) },
	} {
		x := tradeRow()
		change(&x)
		if x.validTrade("issuer", q) {
			t.Fatal("accepted unrelated or invalid adjustment", x)
		}
	}
	cycle := tradeRow()
	cycle.Trade.Adjustment.ParentID = cycle.ResourceID
	if cycle.validTrade("issuer", ops.Query{Scope: "trading"}) {
		t.Fatal("self-parenting adjustment")
	}
	// A refusal can use exactly the same ID as an issued quote. It has
	// neither an adjustment nor any price attributable to that reference.
	x := tradeRow()
	x.Kind, x.Result, x.Reason = "REJECT_QUOTE_EXPIRED", "DENIED", "QUOTE_EXPIRED"
	x.Trade.Adjustment = nil
	x.Trade.Channel = "CUSTOMER"
	q.ResourceID, q.Action = x.ResourceID, x.Kind
	if !validTradeFilter(q) || !x.validTrade("issuer", q) {
		t.Fatal("legacy rejection lost")
	}
	q.ResourceID = "Q100"
	if x.validTrade("issuer", q) {
		t.Fatal("unrelated rejection")
	}
	q.ResourceID = ""
	x.Reason = "QUOTE_BOOK_STALE"
	if x.validTrade("issuer", q) {
		t.Fatal("wrong rejection reason")
	}
}

func TestTradeReasonPrivacy(t *testing.T) {
	x := tradeRow()
	for _, note := range []string{"原备注 12345678", "１２３４５６７８", "12-34 56.7\u200b8 别名"} {
		x.Reason = note
		if x.publicReason() != "原备注含长数字，已隐藏" {
			t.Fatal("unsafe disclosure")
		}
	}
	for _, note := range []string{"报价 70070 改为 70050", "1234567", "\ufeff"} {
		x.Reason = note
		if x.publicReason() != note {
			t.Fatal("valid note lost")
		}
	}
}
