package checkup

import (
	"slices"
	"strings"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
)

type productKey struct{ party, pair string }

func (c *inspection) products() {
	policies := map[productKey][]Policy{}
	for _, p := range c.in.Policies {
		k := productKey{p.Party, p.Pair}
		policies[k] = append(policies[k], p)
	}
	active, target := false, false
	for _, p := range c.in.Products {
		if !p.Enabled {
			continue
		}
		active = true
		list := policies[productKey{p.Party, p.Pair}]
		if len(list) == 0 {
			list = []Policy{{}}
		}
		base, quote, _ := strings.Cut(p.Pair, "/")
		if quote == c.in.SimulatedCurrency && quote != p.Settlement && p.PermitAnchor {
			target = true
		}
		at := Location{Party: p.Party, Pair: p.Pair, Section: "pairs"}
		if p.Settlement == "" || base != p.Settlement && p.Spot != base+"/"+p.Settlement ||
			base == p.Settlement && p.Spot != "" || !fxMatches(quote, p.Settlement, p.FX) {
			c.add("NO_ROUTE", "产品缺少必要腿或存在无法匹配的币种", at)
		} else if !orders.SettlementSupported(p.Pair, p.Settlement) {
			c.add("NO_ROUTE", "标的或结算币种缺少收付精度或支持的网络，暂停新报价和成交", at)
		}
		if quote != p.Settlement {
			c.anchor(at, p, quote)
		}
		for _, policy := range list {
			at.Subject = policy.Subject
			c.checkPolicy(at, p, policy)
		}
	}
	if c.in.SimulatedCurrency != "" && !target {
		c.add("NO_ROUTE", "该法币没有可检查的启用产品", Location{Section: "pairs", Currency: c.in.SimulatedCurrency})
	}
	if !active {
		c.add("NO_ROUTE", "当前没有可检查的启用产品", Location{Section: "pairs"})
	}
}

// The quote guard compares all three strings exactly, including scale.
// A missing global approval already has its own settings-level diagnosis.
func (c *inspection) anchor(at Location, p Product, quote string) {
	approved := c.in.ApprovedAnchor
	_, rateErr := amount.ParsePositive(p.Rate, amount.MaxScale)
	if !p.PermitAnchor || rateErr != nil || p.Lower == "" || p.Upper == "" ||
		c.in.SettingsRevision != "" && (p.Rate != approved.Rate || p.Lower != approved.Lower || p.Upper != approved.Upper) {
		c.add("ANCHOR_RATE", "币对的锚定授权、汇率或脱锚上下界与批准版不匹配", at)
	}
	if _, err := amount.FiatScale(quote); err != nil || !p.PermitAnchor {
		return
	}
	// Resolve requires the latest enabled fiat version. The independent
	// bank check compares approval with a currently bound bank. Missing
	// physical accounts are already reported once per enabled currency.
	if !slices.ContainsFunc(c.in.Fiats, func(f Fiat) bool {
		return f.Currency == quote && f.Enabled && f.Revision > 0
	}) {
		at.Currency = quote
		c.add("ANCHOR_RATE", "启用的锚定币对所需法币已停用或尚未配置", at)
	} else if c.in.SettingsRevision != "" && c.banks[quote] && !slices.Contains(approved.BankCurrencies, quote) {
		c.add("FIAT_BANK", "当前已有同币种银行户，报价批准版尚未覆盖该法币", Location{Section: "externals", Currency: quote})
	}
}

func fxMatches(quote, settlement, fx string) bool {
	switch quote {
	case settlement, "USD":
		return fx == ""
	case "EUR", "GBP", "AUD":
		return fx == quote+"/USD"
	case "JPY", "CAD", "CHF", "HKD", "SGD":
		return fx == "USD/"+quote
	}
	return false
}

func (c *inspection) checkPolicy(loc Location, p Product, policy Policy) {
	if policy.MissingAccounts {
		c.add("NO_ROUTE", "请核对币对两侧的客户结算户、待分配户和本法人交易户，确认账户归属、用途和启用状态", loc)
	}
	// Nothing can price an unsupported asset. That product already has a finding.
	if buffers := c.in.Profile.Buffers; buffers != nil && orders.SettlementSupported(p.Pair, p.Settlement) {
		rule := orders.Policy{Tiers: policy.Tiers, Valuation: policy.Valuation}
		base, _, _ := strings.Cut(p.Pair, "/")
		if !rule.WithinSingle(p.Pair, c.in.Prices[base], buffers[p.Pair], c.in.Single, c.in.Currency, c.in.AsOf) {
			where := loc
			where.Section = "prices"
			c.add("TIER_LIMIT", "当前没有可用的实时估值，或数量档按实时价格加缓冲后超过单笔限额", where)
		}
	}
	basis := p.Spot
	if basis == "" {
		basis = p.FX
	}
	priced := false
	invalidBasis := false
	foundBasis := false
	for _, pair := range []string{p.Spot, p.FX} {
		if pair == "" {
			continue
		}
		c.limit(pair)
		available := false
		for _, r := range policy.Routes {
			if r.Disabled || r.Pair != pair {
				continue
			}
			// A malformed selected feed fails the whole quote before the
			// per-source fee and eligibility checks can skip that route.
			if c.in.InvalidBooks.Rejects(r, pair == p.Spot) {
				at := loc
				at.Instrument, at.Venue = pair, r.Venue
				c.add("BOOK_INVALID", "当前启用场所的盘口无效，可能导致整笔报价被拒绝", at)
				continue
			}
			v := c.venues[r.Venue]
			k := market.Source{Venue: r.Venue, Pair: pair}
			source := c.sources[k]
			if !v.Enabled || !source.Enabled || !source.Available {
				continue
			}
			x, ok := c.accounts[r.Venue]
			if !ok || !x.matches(r, pair == p.Spot) {
				if ok && x.bound() {
					c.binding(x, pair)
				}
				continue
			}
			available = true
			if pair == basis {
				foundBasis = true
				if policy.CanPrice(r.Venue) {
					priced = true
				} else if _, set := policy.CustomerBPS[r.Venue]; set || policy.PairBPS != "" || policy.GlobalBPS != "" {
					invalidBasis = true
					at := loc
					at.Section, at.Venue = "prices", r.Venue
					c.add("MISSING_SPREAD", "当前点差与末档加点合计必须小于 10000 bps", at)
				}
			}
		}
		if !available {
			at := loc
			at.Instrument = pair
			c.add("NO_ROUTE", "该腿没有启用、可用且匹配账户的场所", at)
		}
	}
	if !foundBasis {
		priced = policy.CanPrice("")
	}
	if !priced && !invalidBasis {
		loc.Section = "prices"
		c.add("MISSING_SPREAD", "客户场所、币对和全局点差均无可用值", loc)
	}
}

// CanPrice checks the spread at the deepest tier using the same precedence
// for the inspection and active-pair views. An explicit zero is a real rate.
func (policy Policy) CanPrice(venue string) bool {
	if b, ok := policy.CustomerBPS[venue]; venue != "" && ok {
		return totalBelowLimit(b, policy.Tiers)
	}
	if policy.PairBPS != "" {
		return totalBelowLimit(policy.PairBPS, policy.Tiers)
	}
	return totalBelowLimit(policy.GlobalBPS, policy.Tiers)
}

func totalBelowLimit(value string, tiers []orders.Tier) bool {
	if len(tiers) == 0 {
		return validRate(value, true)
	}
	base, e := amount.Parse(value, amount.MaxScale)
	extra, err := amount.Parse(tiers[len(tiers)-1].ExtraBPS, amount.MaxScale)
	return e == nil && err == nil && pricing.SpreadFits(base, extra)
}
