package cex

import (
	"encoding/json"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

type trialDiscount struct {
	EnabledForAccount, EnabledForSymbol *bool
	DiscountAsset                       json.RawMessage
	Discount                            string
}

func (d trialDiscount) disabledRate() (amount.Decimal, bool) {
	rate, err := amount.Parse(d.Discount, amount.MaxScale)
	return rate, d.EnabledForAccount != nil && d.EnabledForSymbol != nil && (!*d.EnabledForAccount || !*d.EnabledForSymbol) &&
		string(d.DiscountAsset) == `"BNB"` && err == nil && rate.Cmp(unitTrial) < 0
}

type trialRate struct{ Maker, Taker string }
type trialSchedule struct {
	trialRate
	Buyer, Seller string
}
type trialCommission struct {
	Symbol                                               string
	StandardCommission, SpecialCommission, TaxCommission trialSchedule
	Discount                                             trialDiscount
}
type trialReply struct {
	StandardCommissionForOrder, SpecialCommissionForOrder, TaxCommissionForOrder trialRate
	Discount                                                                     trialDiscount
}

type trialPair struct{ maker, taker amount.Decimal }

func (s trialSchedule) rates(side venue.Side) (trialPair, bool) {
	surcharge := s.Buyer
	if side == venue.Sell {
		surcharge = s.Seller
	}
	m, e1 := amount.Parse(s.Maker, amount.MaxScale)
	t, e2 := amount.Parse(s.Taker, amount.MaxScale)
	add, e3 := amount.Parse(surcharge, amount.MaxScale)
	m, _ = m.Add(add)
	t, _ = t.Add(add)
	return trialPair{m, t}, e1 == nil && e2 == nil && e3 == nil && m.Cmp(unitTrial) < 0 && t.Cmp(unitTrial) < 0
}

func (f trialCommission) schedule(side venue.Side) ([3]trialPair, amount.Decimal, bool) {
	var rates [3]trialPair
	var total amount.Decimal
	for i, s := range []trialSchedule{f.StandardCommission, f.SpecialCommission, f.TaxCommission} {
		pair, ok := s.rates(side)
		if !ok {
			return rates, total, false
		}
		rates[i] = pair
		total, _ = total.Add(pair.taker)
	}
	return rates, total, true
}

// order/test already includes the buyer or seller surcharge. Compare both
// maker and taker per category rather than adding that surcharge twice.
func (f trialCommission) matches(reply trialReply, side venue.Side) bool {
	d := reply.Discount
	actual, valid := d.disabledRate()
	expected, known := f.Discount.disabledRate()
	if !valid || !known || actual.Cmp(expected) != 0 || *d.EnabledForAccount != *f.Discount.EnabledForAccount ||
		*d.EnabledForSymbol != *f.Discount.EnabledForSymbol {
		return false
	}
	rates, _, _ := f.schedule(side)
	for i, x := range []trialRate{reply.StandardCommissionForOrder, reply.SpecialCommissionForOrder, reply.TaxCommissionForOrder} {
		m, e1 := amount.Parse(x.Maker, amount.MaxScale)
		t, e2 := amount.Parse(x.Taker, amount.MaxScale)
		if e1 != nil || e2 != nil || rates[i] != (trialPair{m, t}) {
			return false
		}
	}
	return true
}

// The route and both prices have been checked as strictly positive. Input
// scalars have at most 38 digits. The amount workspace holds four factors.
func trialMinimum(r spot.Rules, price amount.Decimal) amount.Decimal {
	value, _ := r.Quantity.Step.Mul(price)
	byCost, _ := r.MinNotional.Div(value, 0, amount.Ceiling)
	byLot, _ := r.Quantity.Min.Div(r.Quantity.Step, 0, amount.Ceiling)
	qty, _ := byCost.Max(byLot).Mul(r.Quantity.Step)
	return qty
}

// Bound each independent component upward at the advertised commission
// precision. Real fills and actual charged assets must still be reconciled.
func trialNet(gross, approved amount.Decimal, rates [3]trialPair, precision int) (amount.Decimal, bool) {
	var fee amount.Decimal
	for _, r := range rates {
		part, _ := gross.Mul(r.taker)
		part, _ = part.Round(precision, amount.Ceiling)
		fee, _ = fee.Add(part)
	}
	cap, _ := gross.Mul(approved)
	net, _ := gross.Sub(fee)
	return net, fee.Cmp(cap) <= 0 && net.Sign() > 0
}

func (f trialCommission) estimate(in PreflightInput, s trialSymbol) (TrialEstimate, bool) {
	var out TrialEstimate
	buy, buyRate, ok1 := f.schedule(venue.Buy)
	sell, sellRate, ok2 := f.schedule(venue.Sell)
	r := in.Route
	_, disabled := f.Discount.disabledRate()
	if f.Symbol != "BTCUSDT" || !disabled || !ok1 || !ok2 || buyRate.Max(sellRate).Cmp(r.FeeRate) > 0 {
		return out, false
	}
	bid, ask := in.Book.Bids[0].Price, in.Book.Asks[0].Price
	out.MinBuy, out.MinSell = trialMinimum(r.Rules, ask), trialMinimum(r.Rules, bid)
	out.BuyRate, out.SellRate = buyRate, sellRate
	factor, _ := unitTrial.Sub(buyRate)
	perLot, _ := r.Rules.Quantity.Step.Mul(factor)
	lots, _ := out.MinSell.Div(perLot, 0, amount.Ceiling)
	funded, _ := lots.Mul(r.Rules.Quantity.Step)
	out.FundingBuy = out.MinBuy.Max(funded)
	out.BuyCost, _ = out.FundingBuy.Mul(ask)
	proceeds, _ := out.MinSell.Mul(bid)
	if !trialAmount(out.BuyCost) || !trialAmount(proceeds) || !trialAmount(out.FundingBuy) || out.BuyCost.Max(proceeds).Cmp(in.LimitUSDT) > 0 {
		return out, false
	}
	out.ReceivedBTC, ok1 = trialNet(out.FundingBuy, r.FeeRate, buy, s.BaseCommissionPrecision)
	out.ReceivedUSDT, ok2 = trialNet(proceeds, r.FeeRate, sell, s.QuoteCommissionPrecision)
	out.DustBTC, _ = out.ReceivedBTC.Sub(out.MinSell)
	return out, ok1 && ok2 && out.DustBTC.Sign() >= 0
}
