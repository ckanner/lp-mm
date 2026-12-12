package books

import (
	"errors"
	"strconv"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
)

type Plan struct {
	Policy capacity.Policy
	Used   string
	Lots   []capacity.Lot
}
type Claim struct{ Notional, Received, Due string }
type Customer struct {
	Party, Currency, Net, OpenIn, OpenOut, Unapplied string
	Oldest                                           int64
	Disputed, Pending                                bool
	Claims                                           []Claim
}
type View struct {
	AtUS      int64
	Zone      string
	Rows      []Balance
	Customers []Customer
	Rules     map[string]Plan
}

func text(v string) *string { return &v }

// Shadow is a read-only counterfactual on assigned receipts. Never net two
// orders before rounding, and never count a released hold a second time.
func shadow(claims []Claim, scale int) (string, error) {
	total := amount.Decimal{}
	for _, c := range claims {
		n, e := amount.ParsePositive(c.Notional, scale)
		paid, p := amount.Parse(c.Received, amount.MaxScale)
		due, d := amount.ParsePositive(c.Due, amount.MaxScale)
		if errors.Join(e, p, d) != nil || paid.Cmp(due) > 0 {
			return "", ErrRecord
		}
		product, _ := n.Mul(paid)
		part, _ := product.Div(due, scale, amount.Floor)
		total, _ = total.Add(part)
	}
	return total.String(), nil
}

func businessDay(at time.Time, zone *time.Location) int64 {
	y, m, d := at.In(zone).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / 86400
}

func (c Customer) row(rule Plan, at time.Time, zone *time.Location) (Balance, error) {
	x := Balance{Kind: "CUSTOMER", Category: "CLIENT", Party: c.Party, Currency: c.Currency, Amount: c.Net, OpenIn: text(c.OpenIn),
		OpenOut: text(c.OpenOut), Unallocated: text(c.Unapplied), ShadowState: "UNAVAILABLE"}
	_, a := amount.ParseSigned(c.Net, amount.MaxScale)
	inc, b := amount.Parse(c.OpenIn, amount.MaxScale)
	out, d := amount.Parse(c.OpenOut, amount.MaxScale)
	loose, e := amount.ParseSigned(c.Unapplied, amount.MaxScale)
	if errors.Join(a, b, d, e) != nil || !ValidCurrency(c.Currency) || c.Party == "" || c.Oldest < 0 || c.Oldest > at.UnixMicro() ||
		(inc.Sign() != 0 || out.Sign() != 0) != (c.Oldest > 0) {
		return Balance{}, ErrRecord
	}
	if c.Oldest > 0 {
		age := businessDay(at, zone) - businessDay(time.UnixMicro(c.Oldest), zone)
		x.OldestAt, x.AgeDays = text(stamp(c.Oldest)), text(strconv.FormatInt(age, 10))
	}
	if rule.Policy.Currency == "" {
		return x, nil
	}
	state, err := rule.Policy.Assess(rule.Used, rule.Lots, at)
	if err != nil && !errors.Is(err, capacity.ErrFrozen) {
		return Balance{}, ErrRecord
	}
	x.LimitAsset, x.Used = rule.Policy.Currency, text(state.Used.String())
	if at.UnixMicro() < rule.Policy.FromUS || at.UnixMicro() >= rule.Policy.UntilUS {
		return x, nil
	}
	x.Limit = text(state.Ceiling.String())
	if state.Ceiling.Sign() > 0 {
		hundred, _ := amount.Parse("100", 0)
		scaled, _ := state.Used.Mul(hundred)
		ratio, _ := scaled.Div(state.Ceiling, 2, amount.HalfEven)
		x.UtilizationPct = text(ratio.String())
	}
	switch {
	case rule.Policy.Mode == capacity.Deposit:
		x.ShadowState = "DEPOSIT"
	case c.Pending || loose.Sign() != 0:
		x.ShadowState = "UNALLOCATED"
	case c.Disputed || err != nil:
		x.ShadowState = "UNAVAILABLE"
	case len(c.Claims) == 0:
		x.ShadowState = "NONE"
	default:
		scale, _ := amount.FiatScale(x.LimitAsset)
		release, problem := shadow(c.Claims, scale)
		if problem != nil {
			return Balance{}, problem
		}
		x.ShadowState, x.ShadowRelease = "PREVIEW", text(release)
	}
	return x, nil
}

func (v View) Project() ([]Balance, error) {
	zone, err := time.LoadLocation(v.Zone)
	if v.AtUS <= 0 || v.Zone == "" || v.Zone == "Local" || err != nil {
		return nil, ErrRecord
	}
	result := make([]Balance, 0, len(v.Rows)+len(v.Customers))
	for _, c := range v.Customers {
		x, e := c.row(v.Rules[c.Party], time.UnixMicro(v.AtUS), zone)
		if e != nil {
			return nil, e
		}
		result = append(result, x)
	}
	for _, x := range v.Rows {
		_, e := amount.ParseSigned(x.Amount, amount.MaxScale)
		validRow := x.Kind == "ACCOUNT" && ValidLedger(x.LedgerKey) || x.Kind == "BROKER" && x.Category == "BROKER" && ValidLedger(x.LedgerKey) ||
			x.Kind == "FEE" && x.Category == "FEE" && x.Day != ""
		if e != nil || !validRow || !ValidCategory(x.Category) || !ValidCurrency(x.Currency) {
			return nil, ErrRecord
		}
		x.ShadowState = "NONE"
		result = append(result, x)
	}
	return result, nil
}
