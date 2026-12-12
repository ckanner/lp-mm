// Package funding records verified external movements. It cannot initiate a
// bank transfer, venue withdrawal, broker order or customer delivery.
package funding

import (
	"errors"
	"regexp"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
)

type Kind string

const (
	Deposit    Kind = "DEPOSIT"
	Receipt    Kind = "RECEIPT"
	Delivery   Kind = "DELIVERY"
	CapitalIn  Kind = "CAPITAL_IN"
	CapitalOut Kind = "CAPITAL_OUT"
	TopUp      Kind = "TOP_UP"
	Exchange   Kind = "EXCHANGE"
	BrokerIn   Kind = "BROKER_IN"
	BrokerOut  Kind = "BROKER_OUT"
)

var (
	ErrInvalid = errors.New("invalid or unverified movement")
	token      = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$")
	asset      = regexp.MustCompile("^[A-Z][A-Z0-9]{1,11}$")
)

type Leg struct {
	Account, Counter, Currency string
	AssetClass                 string // BANK by default or VENUE for custody movements
	Amount                     amount.Decimal
}
type Proof struct {
	Entity, Institution, Operation, Actor string
	Kind                                  Kind
	Statement, Detail                     string // opaque IDs only, never raw statements
	At                                    time.Time
	Verified                              bool // set by the verifier, never by the trading client
	Leg                                        // observed asset account first
	Received                              Leg  // only for FX, second currency of the same external execution
}
type Correction struct {
	Entity, Institution, Operation, Actor, Reason string
	EvidenceID                                    int64
}
type Freeze struct {
	Entity, Institution, Operation, Actor string
	EvidenceID                            int64
	Delta                                 amount.Decimal // positive to reserve, negative to return to available
}
type Line struct {
	Account, Currency, Category, Owner, Subaccount, Side string
	Amount                                               amount.Decimal
}

func ValidCash(currency string, value amount.Decimal) bool {
	// Internally configured instruments can use other assets. Operations
	// input must also pass the explicit currency allowlist before normalization.
	scale := amount.CashScale(currency)
	if scale < 0 {
		scale = amount.MaxScale
	}
	return validAmount(currency, value, scale)
}

// ValidFact checks an already determined trade leg or an internal collateral
// hold. The product controls crypto trade precision. Reapplying the cash
// form's scale here could invalidate an accepted quote or strand a freeze.
func ValidFact(currency string, value amount.Decimal) bool {
	scale, err := amount.FiatScale(currency)
	if err != nil {
		scale = amount.MaxScale
	}
	return validAmount(currency, value, scale)
}

func validAmount(currency string, value amount.Decimal, scale int) bool {
	_, err := amount.ParsePositive(value.String(), scale)
	return err == nil && asset.MatchString(currency)
}

// ExactRemainder is a narrow exception for previously booked quantities.
// The caller supplies the smaller of locked source availability and the
// outstanding leg. Reject padded strings even when the numeric value matches.
func ExactRemainder(currency, raw string, maximum amount.Decimal) bool {
	_, fiatErr := amount.FiatScale(currency)
	return fiatErr != nil && amount.CashScale(currency) >= 0 && raw == maximum.String() &&
		ValidFact(currency, maximum) && !ValidCash(currency, maximum)
}

func (l Leg) valid() bool {
	return (l.AssetClass == "" || l.AssetClass == "BANK" || l.AssetClass == "VENUE") && l.Account != l.Counter && token.MatchString(l.Account) && token.MatchString(l.Counter) && ValidCash(l.Currency, l.Amount)
}

func (l Leg) pair(bankSide, other, owner, sub string) []Line {
	contra := "C"
	if bankSide == "C" {
		contra = "D"
	}
	class := l.AssetClass
	if class == "" {
		class = "BANK"
	}
	return []Line{
		{Account: l.Account, Currency: l.Currency, Category: class, Side: bankSide, Amount: l.Amount},
		{Account: l.Counter, Currency: l.Currency, Category: other, Owner: owner, Subaccount: sub, Side: contra, Amount: l.Amount},
	}
}
func (p Proof) Plan() ([]Line, error) {
	if !catalog.ValidSubject(p.Entity) || !token.MatchString(p.Operation) || !token.MatchString(p.Actor) || !token.MatchString(p.Statement) || !token.MatchString(p.Detail) ||
		!p.Verified || !p.valid() || p.At.UnixMicro() <= 0 || p.At.Year() > 9999 || p.At.Nanosecond()%1000 != 0 || p.Kind != Exchange && p.Received != (Leg{}) {
		return nil, ErrInvalid
	}
	if p.Institution != "" {
		if !catalog.ValidSubject(p.Institution) {
			return nil, ErrInvalid
		}
		switch p.Kind {
		case Deposit:
			return p.pair("D", "MARGIN", p.Institution, ""), nil
		case Receipt:
			return p.pair("D", "CLIENT", p.Institution, "UNALLOCATED"), nil
		case Delivery:
			return p.pair("C", "CLIENT", p.Institution, "UNALLOCATED"), nil
		}
		return nil, ErrInvalid
	}
	switch p.Kind {
	case CapitalIn:
		return p.pair("D", "EQUITY", "", ""), nil
	case CapitalOut:
		return p.pair("C", "EQUITY", "", ""), nil
	case TopUp:
		return p.pair("C", "VENUE", "", ""), nil
	case BrokerIn:
		return p.pair("D", "BROKER", "", ""), nil
	case BrokerOut:
		return p.pair("C", "BROKER", "", ""), nil
	case Exchange:
		if !p.Received.valid() || p.Currency == p.Received.Currency {
			return nil, ErrInvalid
		}
		return append(p.pair("C", "TRADING", "", ""), p.Received.pair("D", "TRADING", "", "")...), nil
	}
	return nil, ErrInvalid
}
