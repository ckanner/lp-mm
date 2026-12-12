package movements

import (
	"slices"
	"strings"

	"github.com/ckanner/lp-mm/backend/internal/app/books"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

// Account is a primary read of an enabled posting dimension. ExternalID,
// ExternalVersion and Kind are filled only by an active registry binding.
type Account struct {
	LedgerKey, Category, Owner, Subaccount, Currency, Balance string
	ExternalID, ExternalVersion, Kind                         string
}

func (v Verification) Accounts() []string {
	var ids []string
	for _, l := range v.Legs {
		ids = append(ids, l.Leg.LedgerKey)
		if l.Counter != "" {
			ids = append(ids, l.Counter)
		}
	}
	if v.Fee != nil {
		ids = append(ids, v.Expense, v.Fee.LedgerKey)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}
func (e Evidence) View() View {
	x := e.Leg
	return View{LegID: x.LegID, ExternalID: x.ExternalID, LedgerKey: x.LedgerKey, Channel: x.Channel, Network: x.Network, Currency: x.Currency, Amount: x.Amount,
		Source: x.Source, RecipientID: x.RecipientID, OccurredAt: e.OccurredAt}
}
func (x Account) external(id, rev string) bool {
	_, fiatErr := amount.FiatScale(x.Currency)
	return x.ExternalID == id && x.ExternalVersion == rev &&
		(fiatErr == nil && x.Kind == "BANK" && x.Category == "BANK" || fiatErr != nil && x.Kind == "CEX" && x.Category == "VENUE")
}
func counter(v Verification, c Account) bool {
	switch v.Kind {
	case "RECEIPT", "DELIVERY":
		return c.Owner == v.Party && c.Category == "CLIENT" && c.Subaccount == "UNALLOCATED"
	case "DEPOSIT":
		return c.Owner == v.Party && c.Category == "MARGIN"
	case "EXCHANGE":
		return c.Owner == v.Entity && c.Category == "TRADING"
	}
	return c.Owner == v.Entity && c.Category == "EQUITY"
}

type accountKey struct{ key, currency string }
type plan struct {
	Preview
	accounts map[accountKey]Account
}

func (p *plan) append(a Account, value amount.Decimal) error {
	balance, err := amount.ParseSigned(a.Balance, amount.MaxScale)
	next, addErr := balance.Add(value)
	if err != nil || addErr != nil || !decimal(next.String(), amount.MaxScale, false) {
		return ErrInvalid
	}
	a.Balance = next.String()
	p.accounts[accountKey{a.LedgerKey, a.Currency}] = a
	side := "D"
	if value.Sign() < 0 {
		side = "C"
		if (a.Category == "BANK" || a.Category == "VENUE") && next.Sign() < 0 && !slices.Contains(p.Warnings, "INSUFFICIENT_BALANCE") {
			p.Warnings = append(p.Warnings, "INSUFFICIENT_BALANCE")
		}
	}
	p.Entries = append(p.Entries, books.Entry{LedgerKey: a.LedgerKey, Category: a.Category, Currency: a.Currency, Side: side, Amount: value.String()})
	return nil
}
func (p *plan) line(v Verification, e Evidence) error {
	l := e.Leg
	a := p.accounts[accountKey{l.LedgerKey, l.Currency}]
	if !a.external(l.ExternalID, l.ExternalVersion) || v.Kind == "TOP_UP" && l.LegID == "in" && a.Kind != "CEX" {
		return ErrInvalid
	}
	n, _ := amount.ParseSigned(l.Amount, amount.MaxScale) // Match has checked the canonical amount.
	if err := p.append(a, n); err != nil {
		return err
	}
	p.Legs = append(p.Legs, e.View())
	if len(v.Legs) == 2 && v.Kind != "EXCHANGE" {
		return nil
	}
	c := p.accounts[accountKey{e.Counter, l.Currency}]
	if !counter(v, c) {
		return ErrInvalid
	}
	return p.append(c, n.Neg())
}
func (p *plan) fee(v Verification) error {
	if v.Fee == nil {
		return nil
	}
	f := v.Fee
	a, c := p.accounts[accountKey{f.LedgerKey, f.Currency}], p.accounts[accountKey{v.Expense, f.Currency}]
	if !a.external(f.ExternalID, f.ExternalVersion) || c.Category != "FEE" || c.Owner != v.Entity {
		return ErrInvalid
	}
	n, _ := amount.ParsePositive(f.Amount, amount.MaxScale)
	if err := p.append(a, n.Neg()); err != nil {
		return err
	}
	return p.append(c, n)
}
func (p *plan) net(before string) error {
	net, err := amount.ParseSigned(before, amount.MaxScale)
	payment, _ := amount.ParseSigned(p.Legs[0].Amount, amount.MaxScale)
	after, subErr := net.Sub(payment)
	if err != nil || subErr != nil || !decimal(after.String(), amount.MaxScale, false) {
		return ErrInvalid
	}
	p.NetBefore, p.NetAfter = net.String(), after.String()
	if net.Sign() != 0 && net.Sign() != payment.Sign() {
		p.Warnings = append(p.Warnings, "OPPOSITE")
	}
	if payment.Abs().Cmp(net.Abs()) > 0 {
		p.Warnings = append(p.Warnings, "EXCESS")
	}
	return nil
}
func (p *plan) rate(v Verification) error {
	first := p.Legs[0]
	paid, _ := amount.ParsePositive(strings.TrimPrefix(first.Amount, "-"), amount.MaxScale)
	got, _ := amount.ParsePositive(p.Legs[1].Amount, amount.MaxScale)
	rate, e := got.Div(paid, amount.MaxScale, amount.HalfEven)
	if e != nil || rate.Sign() <= 0 {
		return ErrInvalid
	}
	p.Rate = rate.String()
	at := timestamp(first.OccurredAt)
	if v.MarketRate == "" || v.ThresholdBPS == "" || at.Before(timestamp(v.From)) || !at.Before(timestamp(v.Until)) {
		p.Warnings = append(p.Warnings, "RATE_UNCONFIRMED")
		return nil
	}
	p.MarketRate, p.ThresholdBPS = v.MarketRate, v.ThresholdBPS
	// Cross multiply, never compare the rounded display rate. Each product
	// contains at most three validated 38-digit operands within workDigits.
	mark, _ := amount.ParsePositive(v.MarketRate, amount.MaxScale)
	threshold, _ := amount.Parse(v.ThresholdBPS, amount.MaxScale)
	tenThousand, _ := amount.Parse("10000", 0)
	expected, _ := paid.Mul(mark)
	gap, _ := got.Sub(expected)
	left, _ := gap.Abs().Mul(tenThousand)
	right, _ := expected.Mul(threshold)
	if left.Cmp(right) > 0 {
		p.Warnings = append(p.Warnings, "RATE_DEVIATION")
	}
	return nil
}
func (p Prepared) base() Preview {
	return Preview{Kind: p.cmd.Kind, Party: p.cmd.Party, OperationID: p.cmd.OperationID, Warnings: []string{}, Legs: []View{}, Entries: []books.Entry{}}
}
func (p Prepared) BrokerPreview(at string) Preview {
	r := p.base()
	r.Warnings = []string{"BROKER_UNCONFIRMED"}
	r.AsOf = at
	return r
}

// Plan has no effects. A fresh locked read supplies the exact same inputs at
// commit time. AsOf is the observation time, not part of the signed snapshot.
func (p Prepared) Plan(s ops.Operator, v Verification, accounts []Account, net, at string) (Preview, error) {
	if !p.ValidateAccess(s) || v.Verifier == s.Actor || timestamp(at).IsZero() {
		return Preview{}, ErrInvalid
	}
	if _, err := p.Match(v); err != nil {
		return Preview{}, err
	}
	r := plan{Preview: p.base(), accounts: map[accountKey]Account{}}
	for _, a := range accounts {
		r.accounts[accountKey{a.LedgerKey, a.Currency}] = a
	}
	for _, l := range v.Legs {
		if err := r.line(v, l); err != nil {
			return Preview{}, err
		}
	}
	if err := r.fee(v); err != nil {
		return Preview{}, err
	}
	if v.Kind == "RECEIPT" || v.Kind == "DELIVERY" {
		if err := r.net(net); err != nil {
			return Preview{}, err
		}
	}
	if v.Kind == "EXCHANGE" {
		if err := r.rate(v); err != nil {
			return Preview{}, err
		}
	}
	cmd := p.Request()
	cmd.Snapshot = ""
	r.CanSubmit = true
	r.Snapshot = digest([]any{"movement-preview-v1", s.Entity, s.Actor, s.Revision, p.session, cmd, accounts, v, r.Preview})
	r.AsOf = at
	return r.Preview, nil
}
