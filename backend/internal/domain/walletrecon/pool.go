// Package walletrecon compares the wallet's books with what banks and custodians
// report. It computes only: nothing here reads a database, asks a provider, moves
// money or closes a difference. Whatever is not known is never taken for equal.
package walletrecon

import (
	"cmp"
	"errors"
	"slices"
	"strings"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

var (
	ErrInvalid = errors.New("invalid wallet reconciliation input")
	ErrCut     = errors.New("checks of different snapshots")
	// ErrBooks means that an account or a pool has been left out on one side.
	ErrBooks = errors.New("the ledger accounts are not those of the compared pools")
)

// Check is one of the three results of a round.
type Check string

const (
	Bank     Check = "RECON-W1"
	Custody  Check = "RECON-W2"
	Coverage Check = "RECON-W3"
)

const (
	Hot  = "HOT"
	Cold = "COLD"
)

// Every chain holds the dollar token and the coin that pays for its transactions.
var coins = map[string]string{"ERC20": "ETH", "TRC20": "TRX", "SOL": "SOL"}

// Precision of each asset on its channel, as in ports.Scale.
var scales = map[string]int{"USD": 2, "USDT": 6, "TRX": 6, "SOL": 9, "ETH": 18}

// Pool is the smallest place whose balance is compared. Two pools are never added
// up before the comparison, however alike they are. A bank account has neither
// network nor vault: its two rails share one balance.
type Pool struct{ Environment, Provider, Account, Network, Currency, Vault string }

func (p Pool) check() Check {
	if p.Network == "" {
		return Bank
	}
	return Custody
}

// known leaves the vault out: a custodian may name one that nobody has mapped.
func (p Pool) known() bool {
	if p.Environment == "" || p.Provider == "" || p.Account == "" {
		return false
	}
	if p.Network == "" {
		return p.Currency == "USD"
	}
	coin, ok := coins[p.Network]
	return ok && (p.Currency == "USDT" || p.Currency == coin)
}

func (p Pool) mapped() bool {
	if p.Network == "" {
		return p.Vault == ""
	}
	return p.Vault == Hot || p.Vault == Cold
}

func (p Pool) compare(q Pool) int {
	return cmp.Or(strings.Compare(p.Environment, q.Environment), strings.Compare(p.Provider, q.Provider), strings.Compare(p.Account, q.Account),
		strings.Compare(p.Network, q.Network), strings.Compare(p.Currency, q.Currency), strings.Compare(p.Vault, q.Vault))
}

func exact(currency string, v amount.Decimal) bool {
	scale, ok := scales[currency]
	_, err := amount.ParseSigned(v.String(), scale)
	return ok && err == nil
}

// Channel is one configured bank account, or one enabled chain of a custody account
// in one of its vaults.
type Channel struct{ Environment, Provider, Account, Network, Vault string }

func (c Channel) pools() []Pool {
	p := Pool{c.Environment, c.Provider, c.Account, c.Network, "USD", c.Vault}
	if c.Network == "" {
		return []Pool{p}
	}
	token, coin := p, p
	token.Currency, coin.Currency = "USDT", coins[c.Network]
	return []Pool{token, coin}
}

// expected lists every pool that anybody knows of, so that a side which says nothing
// is noticed and not skipped. Money of a test network never meets that of another.
func (in Input) expected(environment string, check Check) ([]Pool, error) {
	var all []Pool
	for _, c := range in.Channels {
		all = append(all, c.pools()...)
	}
	for _, b := range in.Books {
		all = append(all, b.Pool)
	}
	for _, d := range in.Documents {
		all = append(all, d.Pool)
	}
	for _, p := range all {
		if !p.known() || !p.mapped() {
			return nil, ErrInvalid
		}
	}
	for _, o := range in.Outside {
		all = append(all, o.Pool)
	}
	for _, l := range in.Lines {
		all = append(all, l.Pool)
	}
	for _, p := range all {
		if !p.known() || p.Environment != environment {
			return nil, ErrInvalid
		}
	}
	all = slices.DeleteFunc(all, func(p Pool) bool { return p.check() != check })
	slices.SortFunc(all, Pool.compare)
	return slices.Compact(all), nil
}
