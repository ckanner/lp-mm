package bootstrap

import (
	"context"
	"errors"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/books"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func TestVenueWalletBounds(t *testing.T) {
	good := []venue.Balance{{Asset: "BTC", Available: fixed("1.25")}, {Asset: "USDT", Available: fixed("8000")}}
	rows, err := wheelWallet(good)
	if err != nil || len(rows) != 2 || rows[0].Available != fixed("1.25") || rows[1].Available != fixed("8000") || rows[1].Asset != "USDT" {
		t.Fatal(rows, err)
	}
	for _, invalid := range [][]venue.Balance{
		nil,
		{{Asset: "USDT"}, {Asset: "BTC"}},
		{{Asset: "BTC", Available: fixed("2").Neg()}, {Asset: "USDT"}},
		{{Asset: "BTC", Frozen: fixed("1")}, {Asset: "USDT"}},
	} {
		if _, err := wheelWallet(invalid); !errors.Is(err, errIsolation) {
			t.Fatal("invalid wallet", invalid)
		}
	}
}

type ledgerPage struct {
	venueFacts
	page books.BalancePage
	err  error
}

func (l ledgerPage) ReadBalances(context.Context, ops.Operator, books.BalanceQuery) (books.BalancePage, error) {
	return l.page, l.err
}

// The balances of the venue account count only while they are exactly those of the ledger.
func TestVenueLedgerMatch(t *testing.T) {
	rows, err := wheelWallet([]venue.Balance{{Asset: "BTC", Available: fixed("2")}, {Asset: "USDT", Available: fixed("8000")}})
	checkLocal(t, err)
	page := func(edit func(*books.BalancePage)) ledgerPage {
		p := books.BalancePage{Entity: issuer, Tab: "balances", Items: []books.Balance{
			{Venue: "alpha", Category: "VENUE", LedgerKey: "inventory", Currency: "BTC", Amount: "2"},
			{Venue: "alpha", Category: "VENUE", LedgerKey: "inventory", Currency: "USDT", Amount: "8000"}}}
		edit(&p)
		return ledgerPage{page: p}
	}
	if err := checkVenueLedger(t.Context(), page(func(*books.BalancePage) {}), rows); err != nil {
		t.Fatal("refused equal balances", err)
	}
	if err := checkVenueLedger(t.Context(), ledgerPage{err: errStep}, rows); err != errStep {
		t.Fatal("hid the ledger's answer", err)
	}
	for name, edit := range map[string]func(*books.BalancePage){
		"entity":    func(p *books.BalancePage) { p.Entity = "other" },
		"tab":       func(p *books.BalancePage) { p.Tab = "used" },
		"more":      func(p *books.BalancePage) { p.NextCursor = "more" },
		"category":  func(p *books.BalancePage) { p.Items[0].Category = "CASH" },
		"venue":     func(p *books.BalancePage) { p.Items[0].Venue = "beta" },
		"amount":    func(p *books.BalancePage) { p.Items[1].Amount = "7999.99" },
		"missing":   func(p *books.BalancePage) { p.Items = p.Items[:1] },
		"duplicate": func(p *books.BalancePage) { p.Items = append(p.Items, p.Items[1]) },
	} {
		if err := checkVenueLedger(t.Context(), page(edit), rows); err != errIsolation {
			t.Error("accepted a ledger with another", name, err)
		}
	}
}
