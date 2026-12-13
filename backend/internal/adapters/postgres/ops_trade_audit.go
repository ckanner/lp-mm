package postgres

import (
	"strings"
	"unicode"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

// Only registry notes and manual price adjustments are free text here.
// Rejection codes, resource IDs and numeric risk settings stay verbatim.
func (x auditEvent) publicReason() string {
	note := x.Trade != nil && x.Trade.Adjustment != nil
	switch x.Section {
	case "dictionaries", "accounts", "externals", "recipients":
		note = true
	}
	if note && registry.HasLongNumber(x.Reason) {
		return "原备注含长数字，已隐藏"
	}
	return x.Reason
}

func (x auditEvent) publicValue(value string) string {
	if x.Section == "dictionaries" {
		return registry.PublicName(value)
	}
	return value
}

func tradeRejection(event string) bool {
	code, ok := strings.CutPrefix(event, "REJECT_")
	return ok && kind.MatchString(code)
}

// Actor and target originate in the historical trading scope. Request,
// order and quote references use the narrower order ID grammar.
func validTradeFilter(q ops.Query) bool {
	return (q.Actor == "" || catalog.ValidSubject(q.Actor)) && (q.ID == "" || catalog.ValidSubject(q.ID)) &&
		(q.ResourceID == "" || orders.ValidID(q.ResourceID)) &&
		(q.Action == "" || q.Action == "QUOTE_ADJUSTED" || tradeRejection(q.Action))
}

func (x auditEvent) validTrade(entity string, q ops.Query) bool {
	a := x.Trade
	if q.Scope != "trading" {
		return a == nil && x.Section != "trading"
	}
	if a == nil || x.Section != "trading" || a.EventID != x.RowID || opID(a.EventID, "T") == 0 ||
		!catalog.ValidSubject(a.Party) || !catalog.ValidSubject(a.Subject) || !catalog.ValidSubject(x.Actor) ||
		!orders.ValidID(x.ResourceID) || a.Channel != orders.Trader && a.Channel != orders.Customer ||
		q.ID != "" && a.Party != q.ID || q.Actor != "" && x.Actor != q.Actor || q.Action != "" && q.Action != x.Kind {
		return false
	}
	m := a.Adjustment
	if m == nil {
		return x.Result == "DENIED" && tradeRejection(x.Kind) && x.Kind == "REJECT_"+x.Reason &&
			(q.ResourceID == "" || q.ResourceID == x.ResourceID)
	}
	// The trader can derive a quote from the customer's original ladder.
	// Parent and child prices both come from the immutable derived snapshot.
	if a.Channel != orders.Trader || x.Kind != "QUOTE_ADJUSTED" || x.Result != "SUCCESS" ||
		opID(m.ParentID, "Q") == 0 || opID(x.ResourceID, "Q") == 0 || m.ParentID == x.ResourceID ||
		q.ResourceID != "" && q.ResourceID != x.ResourceID && q.ResourceID != m.ParentID ||
		!(catalog.Key{Entity: entity, Institution: a.Party, Pair: m.Pair}).Valid() || m.Side != "BUY" && m.Side != "SELL" ||
		strings.TrimSpace(x.Reason) == "" || len(x.Reason) > 512 || strings.IndexFunc(x.Reason, unicode.IsControl) >= 0 {
		return false
	}
	for _, raw := range []string{m.PriorPrice, m.Price, m.Quantity} {
		if n, e := amount.ParsePositive(raw, amount.MaxScale); e != nil || n.String() != raw {
			return false
		}
	}
	return true
}
