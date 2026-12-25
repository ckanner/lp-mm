package walletrecon

import (
	"cmp"
	"maps"
	"slices"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

// LedgerAccount is any account of the wallet's books, with the sum of its entries.
type LedgerAccount struct {
	Key, Category, Subaccount, Currency string
	Balance, Entries                    amount.Decimal
}

// liability tells what the platform owes a customer from what a customer owes.
func (a LedgerAccount) liability() (bool, error) {
	if a.Category != "CLIENT" {
		return false, nil
	}
	switch a.Subaccount {
	case "wallet_available", "wallet_withdraw_frozen", "wallet_compliance_hold":
		return true, nil
	case "wallet_recovery":
		return false, nil
	}
	return false, ErrInvalid // A customer's money must not drop out unnoticed.
}

// Cover makes the coverage check from the other two of the same snapshot. It works in
// each currency alone and values nothing. An asset is only the book balance of a pool
// that was found outside: no trading position, claim or debt is money to pay with.
func Cover(r Round, bank, custody Outcome, accounts []LedgerAccount, debts []Debt) (Outcome, error) {
	if bank.Check != Bank || custody.Check != Custody {
		return Outcome{}, ErrInvalid
	}
	if !bank.CutAt.Equal(r.CutAt) || !custody.CutAt.Equal(r.CutAt) || bank.Environment != r.Environment || custody.Environment != r.Environment {
		return Outcome{}, ErrCut
	}
	for _, d := range debts {
		if !exact(d.Currency, d.Amount) || d.Amount.Sign() <= 0 || d.Customers < 1 {
			return Outcome{}, ErrInvalid
		}
	}
	if _, err := unique(accounts, func(a LedgerAccount) string { return a.Key }); err != nil {
		return Outcome{}, err
	}
	var m maths
	var items []Item
	figure := func(kind Kind, p Pool, subject string, book, outside amount.Decimal, broken Reason) {
		difference := m.sub(outside, book)
		i := Item{Level: IndicatorLevel, Pool: p, Kind: kind, Subject: subject, Book: &book, Outside: &outside, Difference: &difference, State: Matched}
		if broken != "" {
			i.State, i.Reason = Different, broken
		}
		items = append(items, i)
	}

	totals, owed := map[string]amount.Decimal{}, map[string]amount.Decimal{}
	kept := map[[2]string]amount.Decimal{} // What the ledger has outside, by category and currency.
	used := map[string]bool{}
	accounts = slices.SortedFunc(slices.Values(accounts), func(a, b LedgerAccount) int { return cmp.Compare(a.Key, b.Key) })
	for _, a := range accounts {
		counts, err := a.liability()
		if err != nil || !exact(a.Currency, a.Balance) || !exact(a.Currency, a.Entries) {
			return Outcome{}, ErrInvalid
		}
		used[a.Currency] = used[a.Currency] || a.Balance.Sign() != 0 || a.Entries.Sign() != 0
		totals[a.Currency] = m.add(totals[a.Currency], a.Balance)
		if a.Category == "BANK" || a.Category == "CUSTODY" {
			kept[[2]string{a.Category, a.Currency}] = m.add(kept[[2]string{a.Category, a.Currency}], a.Balance)
		}
		if counts {
			owed[a.Currency] = m.sub(owed[a.Currency], a.Balance)
		}
		if a.Balance != a.Entries {
			figure(Entries, Pool{Currency: a.Currency}, a.Key, a.Balance, a.Entries, EntriesBroken)
		}
	}
	for _, currency := range slices.Sorted(maps.Keys(totals)) {
		broken := Reason("")
		if totals[currency].Sign() != 0 {
			broken = TrialBroken
		}
		figure(Trial, Pool{Currency: currency}, "", totals[currency], amount.Decimal{}, broken)
	}

	assets, barred, needed := map[string]amount.Decimal{}, map[string]bool{}, map[string]bool{}
	apart := false
	for _, o := range []Outcome{bank, custody} {
		category, held := "BANK", []string{"USD"}
		if o.Check == Custody {
			category, held = "CUSTODY", []string{"USDT", "ETH", "TRX", "SOL"}
		}
		if o.Result == NotConfigured || o.Result == Failed {
			// Without any pool there is nothing to say about a currency in use. What
			// has failed leaves at least the money of the customers open.
			needed[held[0]] = needed[held[0]] || o.Result == Failed
			open := needed[held[0]]
			for _, currency := range held {
				barred[currency] = true
				needed[currency] = needed[currency] || used[currency]
				open = open || used[currency]
			}
			if open {
				items = append(items, Item{Level: IndicatorLevel, Kind: Existence, Subject: string(o.Check), State: Missing, Reason: PoolResult})
			}
		}
		books := map[string]amount.Decimal{} // The same, as the pools have it.
		for _, i := range o.Items {
			if i.Level != LineLevel || i.Reason == NextDay {
				books[i.Currency] = m.add(books[i.Currency], *i.Book)
			}
			if i.Level == LineLevel {
				if i.Reason == NextDay { // The customers' balances contain it as well.
					assets[i.Currency] = m.add(assets[i.Currency], *i.Book)
				}
				continue
			}
			needed[i.Currency] = true
			if i.State == Matched || i.State == Unbooked {
				assets[i.Currency] = m.add(assets[i.Currency], *i.Book)
			} else {
				barred[i.Currency] = true
			}
			i.Level, i.Kind = IndicatorLevel, Existence
			if i.State != Matched {
				i.Reason = cmp.Or(i.Reason, PoolResult)
			}
			items = append(items, i)
		}
		for _, currency := range held {
			if o.Result == Failed { // It has no pools to compare with, and no conclusion either.
				books[currency] = kept[[2]string{category, currency}]
			}
			apart = apart || books[currency] != kept[[2]string{category, currency}]
			delete(kept, [2]string{category, currency})
		}
	}
	for _, balance := range kept { // Money in a place that has no pool.
		apart = apart || balance.Sign() != 0
	}
	if apart {
		return Outcome{}, cmp.Or(m.err, ErrBooks)
	}
	for currency := range owed {
		needed[currency] = needed[currency] || used[currency]
	}
	for _, currency := range slices.Sorted(maps.Keys(needed)) {
		if !needed[currency] {
			continue
		}
		debt := owed[currency]
		if barred[currency] {
			items = append(items, Item{Level: IndicatorLevel, Pool: Pool{Currency: currency}, Kind: Covered, Book: &debt, State: Missing, Reason: PoolResult})
			continue
		}
		short := Reason("")
		if assets[currency].Cmp(debt) < 0 {
			short = CoverageShort
		}
		figure(Covered, Pool{Currency: currency}, "", debt, assets[currency], short)
	}

	idle := bank.Result == NotConfigured && custody.Result == NotConfigured && !slices.Contains(slices.Collect(maps.Values(used)), true)
	if idle && len(debts) == 0 {
		return m.final(Outcome{Check: Coverage, Environment: r.Environment, CutAt: r.CutAt, Result: NotConfigured})
	}
	out := r.conclude(Coverage, items)
	out.Debts = slices.Clone(debts)
	return m.final(out)
}
