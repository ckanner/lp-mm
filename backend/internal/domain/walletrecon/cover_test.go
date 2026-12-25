package walletrecon

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

// ledger is a balanced set of accounts, given as key, category, subaccount, currency and balance.
func ledger(rows ...[5]string) (all []LedgerAccount) {
	for _, r := range rows {
		all = append(all, LedgerAccount{r[0], r[1], r[2], r[3], num(r[4]), num(r[4])})
	}
	return all
}

func (s *scene) cover(t *testing.T, r Round, accounts []LedgerAccount, debts ...Debt) Outcome {
	t.Helper()
	out, err := Cover(r, s.run(t, r, Bank), s.run(t, r, Custody), accounts, debts)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (o Outcome) covered(t *testing.T, currency string) Item {
	t.Helper()
	at := slices.IndexFunc(o.Items, func(i Item) bool { return i.Kind == Covered && i.Currency == currency })
	if at < 0 {
		t.Fatal("no coverage", currency, o.Items)
	}
	return o.Items[at]
}

func bankOnly(book, outside string) *scene {
	s := &scene{}
	s.pool(usd, book, outside)
	return s
}

func TestCoverage(t *testing.T) {
	s := bankOnly("100", "100")
	out := s.cover(t, round, ledger([5]string{"bank", "BANK", "va_pool", "USD", "100"}, [5]string{"a", "CLIENT", "wallet_available", "USD", "-60"}, [5]string{"b", "CLIENT", "wallet_withdraw_frozen", "USD", "-40"}))
	out.want(t, Equal, Counts{Compared: 3})
	out.covered(t, "USD").says(t, Matched, "100", "100", "0")
	if out.Check != Coverage || !out.CutAt.Equal(noon) {
		t.Error(out)
	}
	// More than enough is no finding.
	out = s.cover(t, round, ledger([5]string{"bank", "BANK", "va_pool", "USD", "100"}, [5]string{"a", "CLIENT", "wallet_available", "USD", "-99.99"}, [5]string{"fee", "FEE", "withdraw_fee_revenue", "USD", "-0.01"}))
	out.covered(t, "USD").says(t, Matched, "99.99", "100", "0.01")
	out = s.cover(t, round, ledger([5]string{"bank", "BANK", "va_pool", "USD", "100"}, [5]string{"a", "CLIENT", "wallet_available", "USD", "-100.01"}, [5]string{"fee", "FEE", "withdraw_fee_revenue", "USD", "0.01"}))
	out.want(t, Unequal, Counts{Compared: 3, Differences: 1})
	out.covered(t, "USD").says(t, Different, "100.01", "100", "-0.01")
}

func TestCoverageTrading(t *testing.T) {
	s := custody(eth)
	s.pool(erc, "0", "0")
	out := s.cover(t, round, ledger([5]string{"a", "CLIENT", "wallet_available", "USDT", "-100"}, [5]string{"inventory", "TRADING", "wallet_inventory", "USDT", "100"}))
	out.want(t, Unequal, Counts{Compared: 5, Differences: 1})
	out.find(t, CoverageShort).says(t, Different, "100", "0", "-100")
}

func TestCoverageRecovery(t *testing.T) {
	s := bankOnly("-70", "-70")
	debt := Debt{"WALLET_RECOVERY", "USD", num("100"), 1, true}
	out := s.cover(t, round, ledger([5]string{"bank", "BANK", "va_pool", "USD", "-70"}, [5]string{"a", "CLIENT", "wallet_available", "USD", "-30"}, [5]string{"r", "CLIENT", "wallet_recovery", "USD", "100"}), debt)
	out.want(t, Unequal, Counts{Compared: 3, Differences: 1})
	out.find(t, CoverageShort).says(t, Different, "30", "-70", "-100")
	if !slices.Equal(out.Debts, []Debt{debt}) {
		t.Error(out.Debts)
	}
}

func TestCoverageCurrencies(t *testing.T) {
	s := custody(eth)
	s.pool(erc, "200", "200")
	s.pool(usd, "0", "0")
	out := s.cover(t, round, ledger([5]string{"hot", "CUSTODY", "hot_vault", "USDT", "200"}, [5]string{"a", "CLIENT", "wallet_available", "USDT", "-100"}, [5]string{"eq", "EQUITY", "platform_funds", "USDT", "-100"},
		[5]string{"b", "CLIENT", "wallet_available", "USD", "-100"}, [5]string{"x", "EQUITY", "platform_funds", "USD", "100"}))
	out.covered(t, "USDT").says(t, Matched, "100", "200", "100")
	out.covered(t, "USD").says(t, Different, "100", "0", "-100")
}

func TestCoverageConvert(t *testing.T) {
	s := custody(eth)
	s.pool(erc, "0", "0")
	s.pool(usd, "200", "200")
	out := s.cover(t, round, ledger([5]string{"bank", "BANK", "va_pool", "USD", "200"}, [5]string{"usd", "TRADING", "wallet_inventory", "USD", "-200"},
		[5]string{"a", "CLIENT", "wallet_available", "USDT", "-199.6"}, [5]string{"usdt", "TRADING", "wallet_inventory", "USDT", "199.6"}))
	out.want(t, Unequal, Counts{Compared: 8, Differences: 1})
	out.find(t, CoverageShort).says(t, Different, "199.6", "0", "-199.6")
	for _, i := range out.Items {
		if i.Kind == Trial && i.State != Matched {
			t.Error("the ledger is balanced", i)
		}
	}
}

func TestCoverageMissing(t *testing.T) {
	client := [5]string{"a", "CLIENT", "wallet_available", "USDT", "-100"}
	accounts := ledger([5]string{"hot", "CUSTODY", "hot_vault", "USDT", "100"}, client)
	trx := Pool{"SIMULATED", "simcobo", "org-1", "TRC20", "TRX", Hot}
	for name, change := range map[string]func(*scene){
		"a token pool is missing": func(s *scene) { s.Outside = s.Outside[:len(s.Outside)-1] },
		"a token pool differs":    func(s *scene) { s.Outside[len(s.Outside)-1].Posted = num("0.000001") }} {
		s := custody(eth)
		s.pool(erc, "100", "100")
		s.pool(trx, "0", "0")
		s.pool(trc, "0", "0")
		change(s)
		out := s.cover(t, round, accounts)
		i := out.covered(t, "USDT")
		if i.says(t, Missing, "100", "-", "-"); i.Reason != PoolResult || out.Result != Incomplete {
			t.Error(name, i, out.Result)
		}
	}
	// A coin that is missing or differs says nothing about the token, neither that it is
	// covered nor that it is not. The check as a whole stays open.
	for token, state := range map[string]State{"100": Matched, "99": Different} {
		for name, change := range map[string]func(*scene){
			"missing": func(s *scene) { s.Outside = s.Outside[1:] }, "differs": func(s *scene) { s.Outside[0].Posted = num("3") },
		} {
			s := custody(eth)
			s.pool(erc, token, token)
			change(s)
			out := s.cover(t, round, ledger([5]string{"hot", "CUSTODY", "hot_vault", "USDT", token}, client))
			if out.covered(t, "USDT").State != state || out.covered(t, "ETH").State != Missing || out.Result != Incomplete {
				t.Error(token, name, out.Result, out.Items)
			}
		}
	}
	none := bankOnly("0", "0").run(t, round, Bank)
	whole := func(result Result) Outcome {
		return Outcome{Check: Custody, Environment: "SIMULATED", CutAt: noon, Result: result}
	}
	coin := ledger([5]string{"gas", "CUSTODY", "gas", "ETH", "2"}, [5]string{"cost", "FEE", "channel_cost_gas", "ETH", "-2"})
	for name, c := range map[string]struct {
		custody  Outcome
		accounts []LedgerAccount
		missing  []string
	}{
		"failed":                          {whole(Failed), accounts, []string{"USDT"}},
		"failed, with a coin":             {whole(Failed), slices.Concat(accounts, coin), []string{"USDT", "ETH"}},
		"failed without a balance":        {whole(Failed), nil, []string{"USDT"}},
		"owed without any pool":           {whole(NotConfigured), ledger(client), []string{"USDT"}},
		"a coin moved without any pool":   {whole(NotConfigured), ledger([5]string{"cost", "FEE", "channel_cost_gas", "TRX", "-2"}), []string{"TRX"}},
		"a channel that nobody ever used": {whole(NotConfigured), ledger([5]string{"a", "CLIENT", "wallet_available", "USDT", "0"}), nil},
	} {
		out, err := Cover(round, none, c.custody, c.accounts, nil)
		if err != nil {
			t.Error(name, err)
			continue
		}
		want := len(c.missing)
		if want > 0 {
			want++ // The check itself.
		}
		if out.Missing != want || out.covered(t, "USD").State != Matched {
			t.Error(name, out.Counts, out.Items)
		}
		for _, currency := range c.missing {
			if out.covered(t, currency).State != Missing {
				t.Error(name, currency)
			}
		}
	}
}

// An account or a pool that one side has left out would be a gap that nobody sees.
func TestCoverageSameBooks(t *testing.T) {
	s := custody(eth)
	s.pool(erc, "100", "100")
	s.pool(usd, "50", "50")
	hot, bank := [5]string{"hot", "CUSTODY", "hot_vault", "USDT", "100"}, [5]string{"bank", "BANK", "va_pool", "USD", "50"}
	other := bank
	other[0], other[4] = "bank-2", "0.01"
	odd, idle := bank, bank
	odd[0], odd[3], odd[4] = "bank-3", "USDT", "0.01"
	idle[0], idle[3], idle[4] = "bank-3", "USDT", "0"
	swapped := hot
	swapped[1], swapped[2] = "BANK", "va_pool"
	for name, c := range map[string]struct {
		rows [][5]string
		want error
	}{
		"complete":                     {[][5]string{hot, bank}, nil},
		"an account of no money":       {[][5]string{hot, bank, idle}, nil},
		"no account at all":            {nil, ErrBooks},
		"no custody account":           {[][5]string{bank}, ErrBooks},
		"no bank account":              {[][5]string{hot}, ErrBooks},
		"an account without its pool":  {[][5]string{hot, bank, other}, ErrBooks},
		"money where there is no pool": {[][5]string{hot, bank, odd}, ErrBooks},
		"the same sum elsewhere":       {[][5]string{swapped, bank}, ErrBooks},
	} {
		out, err := Cover(round, s.run(t, round, Bank), s.run(t, round, Custody), ledger(c.rows...), nil)
		if !errors.Is(err, c.want) || (err == nil) != (out.Result != "") {
			t.Error(name, err, out.Result)
		}
	}
}

func TestCoverageHeld(t *testing.T) {
	s := bankOnly("50", "50")
	out := s.cover(t, round, ledger([5]string{"bank", "BANK", "va_pool", "USD", "50"}, [5]string{"a", "CLIENT", "wallet_available", "USD", "-10"}, [5]string{"f", "CLIENT", "wallet_withdraw_frozen", "USD", "-20"},
		[5]string{"h", "CLIENT", "wallet_compliance_hold", "USD", "-30"}, [5]string{"x", "EQUITY", "platform_funds", "USD", "10"}))
	out.find(t, CoverageShort).says(t, Different, "60", "50", "-10")
}

// Waiting money is neither an asset nor a gap.
func TestCoverageBookValue(t *testing.T) {
	s, _, _, _ := waitingDeposit()
	out := s.cover(t, round, ledger([5]string{"a", "CLIENT", "wallet_available", "USD", "0"}))
	out.want(t, Waiting, Counts{Compared: 3, Unbooked: 1})
	out.covered(t, "USD").says(t, Matched, "0", "0", "0")
	out.find(t, PoolResult).says(t, Unbooked, "0", "100", "100")

	s = &scene{}
	closingPool(s, "150", "100")
	l := s.line(usd, Deposit, "50", "dep-2")
	l.Cut, l.At = 7, dayEnd.Add(time.Minute)
	s.booked(usd, Deposit, "dep-2", "50").At = closing.CutAt
	out = s.cover(t, closing, ledger([5]string{"bank", "BANK", "va_pool", "USD", "150"}, [5]string{"a", "CLIENT", "wallet_available", "USD", "-150"}))
	out.want(t, Equal, Counts{Compared: 3})
	out.covered(t, "USD").says(t, Matched, "150", "150", "0")
}

func TestCoverageSameCut(t *testing.T) {
	s := bankOnly("1", "1")
	bank, custody := s.run(t, round, Bank), s.run(t, round, Custody)
	for _, move := range []*Outcome{&bank, &custody} {
		move.CutAt = noon.Add(-1)
		if out, err := Cover(round, bank, custody, nil, nil); !errors.Is(err, ErrCut) || out.Result != "" {
			t.Error(err, out)
		}
		move.CutAt = noon
		move.Environment = "SANDBOX"
		if out, err := Cover(round, bank, custody, nil, nil); !errors.Is(err, ErrCut) || out.Result != "" {
			t.Error(err, out)
		}
		move.Environment = "SIMULATED"
	}
}

// Two mistakes that make up for each other are still two.
func TestCoverageLedger(t *testing.T) {
	s := bankOnly("30", "30")
	good := func() []LedgerAccount {
		return ledger([5]string{"bank", "BANK", "va_pool", "USD", "30"}, [5]string{"a", "CLIENT", "wallet_available", "USD", "-10"}, [5]string{"b", "CLIENT", "wallet_available", "USD", "-20"})
	}
	accounts := good()
	accounts[1].Entries, accounts[2].Entries = num("-10.01"), num("-19.99")
	out := s.cover(t, round, accounts)
	out.want(t, Unequal, Counts{Compared: 5, Differences: 2})
	for i, want := range [][2]string{{"a", "-0.01"}, {"b", "0.01"}} {
		if got := out.Items[i]; got.Kind != Entries || got.Reason != EntriesBroken || got.Subject != want[0] || said(got.Difference) != want[1] {
			t.Error(got)
		}
	}
	accounts = good()
	accounts[1].Balance, accounts[1].Entries = num("-9.99"), num("-9.99")
	s.cover(t, round, accounts).find(t, TrialBroken).says(t, Different, "0.01", "0", "-0.01")
	// USD does not make up for USDT.
	accounts = append(good(), ledger([5]string{"c", "CLIENT", "wallet_available", "USDT", "-1"})...)
	accounts[1].Balance, accounts[1].Entries = num("-9"), num("-9")
	if out := s.cover(t, round, accounts); out.Differences != 2 {
		t.Error(out.Counts)
	}
}

func TestCoverageUnconfigured(t *testing.T) {
	s := &scene{}
	idle := ledger([5]string{"a", "CLIENT", "wallet_available", "USD", "0"})
	if out := s.cover(t, round, idle); out.Result != NotConfigured || len(out.Items) != 0 || out.Check != Coverage || !out.CutAt.Equal(noon) {
		t.Error(out)
	}
	if out := s.cover(t, round, ledger([5]string{"a", "CLIENT", "wallet_available", "USD", "-1"}, [5]string{"x", "EQUITY", "platform_funds", "USD", "1"})); out.Result != Incomplete || out.Missing != 2 {
		t.Error(out)
	}
	idle[0].Entries = num("1")
	if out := s.cover(t, round, idle); out.Result != Incomplete || out.Differences != 1 {
		t.Error(out)
	}
	if out := s.cover(t, round, nil, Debt{"OVERPAID", "USD", num("5"), 1, false}); out.Result != NoItems || len(out.Debts) != 1 {
		t.Error(out)
	}
}

func TestCoverageRefuses(t *testing.T) {
	bank, custody := Outcome{Check: Bank, Environment: "SIMULATED", CutAt: noon}, Outcome{Check: Custody, Environment: "SIMULATED", CutAt: noon}
	account := ledger([5]string{"a", "CLIENT", "wallet_available", "USD", "-1"})[0]
	odd, balance, entries := account, account, account
	odd.Subaccount, balance.Balance, entries.Entries = "wallet_new", num("0.001"), num("0.001")
	for name, c := range map[string]struct {
		bank, custody Outcome
		accounts      []LedgerAccount
		debts         []Debt
	}{
		"swapped":               {custody, bank, nil, nil},
		"the bank twice":        {bank, bank, nil, nil},
		"unknown subaccount":    {bank, custody, []LedgerAccount{odd}, nil},
		"balance precision":     {bank, custody, []LedgerAccount{balance}, nil},
		"entries precision":     {bank, custody, []LedgerAccount{entries}, nil},
		"account twice":         {bank, custody, []LedgerAccount{account, account}, nil},
		"debt precision":        {bank, custody, nil, []Debt{{"OVERPAID", "USD", num("0.001"), 1, true}}},
		"no debt":               {bank, custody, nil, []Debt{{"OVERPAID", "USD", amount.Decimal{}, 1, true}}},
		"debt without an owner": {bank, custody, nil, []Debt{{"OVERPAID", "USD", num("1"), 0, true}}},
	} {
		if out, err := Cover(round, c.bank, c.custody, c.accounts, c.debts); !errors.Is(err, ErrInvalid) || out.Result != "" {
			t.Error(name, err, out)
		}
	}
}
