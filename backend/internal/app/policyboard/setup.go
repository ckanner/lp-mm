package policyboard

import (
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/checkup"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

// PairSetup is only accepted by the independent board importer. The bank
// binding, all account keys and the executable policy stay on the server.
type PairSetup struct {
	ID, Party, Pair, Currency, BankID, BankKey string
	Product                                    catalog.Product
	Policies                                   []SetupPolicy
}

type SetupPolicy struct {
	Subject string
	Policy  orders.Policy
}

// SetupDetail is the selected, non-executable projection. FiatVersion is the
// closed switch observed at review time. Zero means create it closed. The
// product and every listed subject start at revision one together.
type SetupDetail struct {
	Currency      string         `json:"currency"`
	FiatVersion   string         `json:"fiatVersion"`
	Spot          string         `json:"spot"`
	FX            string         `json:"fx"`
	FXOp          string         `json:"fxOp"`
	QuantityScale int            `json:"quantityScale"`
	PriceScale    int            `json:"priceScale"`
	AmountScale   int            `json:"amountScale"`
	Always        bool           `json:"always"`
	Sessions      []Window       `json:"sessions"`
	AnchorAsset   string         `json:"anchorAsset"`
	AnchorRate    string         `json:"anchorRate"`
	DepegLower    string         `json:"depegLower"`
	DepegUpper    string         `json:"depegUpper"`
	HoldingLimit  string         `json:"holdingLimit"`
	Until         string         `json:"until"`
	Subjects      []SetupSubject `json:"subjects"`
}

type SetupSubject struct {
	Subject        string       `json:"subject"`
	PairBPS        string       `json:"pairBps"`
	GlobalBPS      string       `json:"globalBps"`
	ManualBPS      string       `json:"manualBps"`
	LongUSD        string       `json:"longUsd"`
	ShortUSD       string       `json:"shortUsd"`
	TTLMS          string       `json:"ttlMs"`
	SettleWithinUS string       `json:"settleWithinUs"`
	SingleUse      bool         `json:"singleUse"`
	Tiers          []Tier       `json:"tiers"`
	Routes         []SetupRoute `json:"routes"`
}

type SetupRoute struct {
	Instrument  string `json:"instrument"`
	Venue       string `json:"venue"`
	Account     string `json:"account"`
	CustomerBPS string `json:"customerBps"`
}

// ValidFor checks the complete signed selection. A good mark, a live bank or
// a supported cash scale alone cannot designate a fiat product.
func (x PairSetup) ValidFor(r Runtime, at int64) bool {
	k := catalog.Key{Entity: r.Entity, Institution: x.Party, Pair: x.Pair}
	p, a := x.Product, x.Product.Settlement
	_, quote, _ := strings.Cut(x.Pair, "/")
	if !orders.ValidID(x.ID) || x.ID == "UNCONFIGURED" || !orders.ValidID(x.BankID) || !orders.ValidID(x.BankKey) ||
		quote != x.Currency || !p.Enabled || !a.PermitAnchor || p.Validate(k) != nil || !orders.SettlementSupported(k.Pair, a.Asset) ||
		a.Rate != r.AnchorRate || a.Lower != r.DepegLower || a.Upper != r.DepegUpper || len(x.Policies) > 8 ||
		len(p.Hours.Sessions) > 128 || !representable(r.UntilUS) ||
		len(p.Hours.Sessions) != 0 && !representable(p.Hours.Sessions[len(p.Hours.Sessions)-1].End) {
		return false
	}
	seen := map[string]bool{}
	for _, v := range x.Policies {
		if seen[v.Subject] || !catalog.ValidSubject(v.Subject) || !x.validPolicy(r, k, v.Policy, at) {
			return false
		}
		seen[v.Subject] = true
	}
	// The desk resolves the ordinary customer as Subject=Institution.
	return seen[x.Party]
}

func representable(us int64) bool { return time.UnixMicro(us).UTC().Year() <= 9999 }

func (x PairSetup) validPolicy(r Runtime, k catalog.Key, p orders.Policy, at int64) bool {
	if _, err := p.Rules(k, 1); err != nil || len(p.Tiers) > 4 || !positive(p.LongUSD) || !positive(p.ShortUSD) ||
		p.Valuation.From != x.Currency || len(p.Routes) > 16 {
		return false
	}
	one, _ := amount.Parse("1", 0)
	if _, err := p.Valuation.Convert(one, time.UnixMicro(at)); err != nil {
		return false
	}
	for _, tier := range p.Tiers {
		if _, err := amount.ParsePositive(tier.Through, x.Product.QuantityScale); err != nil {
			return false
		}
	}
	price := checkup.Policy{CustomerBPS: p.CustomerBPS, PairBPS: p.PairBPS, GlobalBPS: p.GlobalBPS, Tiers: p.Tiers}
	spot, fx := x.Product.Spot, x.Product.FX
	routed, venues := map[string]bool{}, map[string]bool{}
	for _, route := range p.Routes {
		_, found := r.Source(route.Venue, route.Pair, route.Account, route.Inventory)
		_, _, controlled := r.Control(route.Pair)
		if route.Disabled || !found || !controlled || route.Pair != spot && route.Pair != fx ||
			(route.Pair == spot || spot == "") && !price.CanPrice(route.Venue) {
			return false
		}
		routed[route.Pair], venues[route.Venue] = true, true
	}
	for venue := range p.CustomerBPS {
		if !venues[venue] {
			return false
		}
	}
	return (spot == "" || routed[spot]) && (fx == "" || routed[fx]) && (len(p.Routes) != 0 || price.CanPrice(""))
}
