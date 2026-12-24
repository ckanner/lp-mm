package desk

import (
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"testing"
)

func TestDeskPrivileges(t *testing.T) {
	for task, want := range map[Task]id.Action{Pairs: id.Read, Quote: id.Quote, Revisit: id.Read, Place: id.Trade, Lookup: id.Read, History: id.Read, Order: id.Read, Confirmation: id.Export, LadderView: id.Manual, Override: id.Manual, Positions: id.Desk, Control: id.Desk, Halt: id.Halt, Inspect: id.Desk, Depth: id.Desk} {
		for _, target := range []string{"", "party", "invalid!"} {
			x, err := (Input{Task: task, Target: target}).Access()
			global := want == id.Halt || want == id.Desk
			allowed := target == "" && global || target == "party" && !global
			if (err == nil) != allowed || allowed && (x.Action != want || x.Account != target || x.Resource != "") {
				t.Fatal(task, target, x, err)
			}
		}
	}
	if _, err := (Input{Task: 255}).Access(); err != id.ErrDenied {
		t.Fatal(err)
	}
}
func TestScopeFromTicket(t *testing.T) {
	session := id.Session{Profile: id.Profile{Organization: "lp", Principal: "u", Role: id.Customer, Account: "party", Accounts: []id.Account{{ID: "party", Name: "客户"}}}, Revision: 2}
	if s := (Inputs{InventoryUnknown: true}).WithMarket(orders.Scope{}); !s.InventoryUnknown || s.DepositOnly {
		t.Fatal("unknown inventory was lost on the way to the scope")
	}
	if s := (Inputs{DepositOnly: true}).WithMarket(orders.Scope{}); !s.DepositOnly {
		t.Fatal("credit switch lost")
	}
	var feed Inputs
	for _, role := range []id.Role{id.Customer, id.CustomerReader, id.Trader, id.Operator} {
		session.Role = role
		if role == id.Trader {
			session.Account = ""
		}
		for _, target := range []string{"party", "wrong", ""} {
			s := feed.Scope(session, target)
			if target != "party" || role == id.Operator {
				if s.Valid() || s.CanRead || s.CanTrade {
					t.Fatal("ungranted", role, target)
				}
				continue
			}
			if !s.Valid() || s.Entity != "lp" || s.Institution != target || s.Subject != target || s.Actor != "u" || s.AuthorizationRevision != 2 || !s.CanRead || !s.CanExport ||
				s.CanQuote != (role != id.CustomerReader) || s.CanTrade != s.CanQuote || s.CanAdjust != (role == id.Trader) || (s.Channel == orders.Trader) != s.CanAdjust {
				t.Fatal(role, s)
			}
		}
	}
}

func TestRejectionCodes(t *testing.T) {
	for e, want := range map[error]string{nil: "", &orders.Conflict{Code: "SQL"}: "", &orders.Conflict{Code: "PRICE_CHANGED"}: "PRICE_CHANGED", &orders.Conflict{Code: "INSUFFICIENT_REMAINING"}: "INSUFFICIENT_REMAINING", orders.ErrInvalid: "INVALID_REQUEST", orders.ErrForbidden: "FORBIDDEN", orders.ErrMissing: "NOT_FOUND", orders.ErrExpired: "QUOTE_EXPIRED", orders.ErrClosed: "MARKET_CLOSED", orders.ErrLimit: "LIMIT_EXCEEDED", orders.ErrUnavailable: "NO_QUOTE", orders.ErrInventory: "INVENTORY_UNKNOWN"} {
		if Rejection(e) != want {
			t.Fatal(e)
		}
	}
}
