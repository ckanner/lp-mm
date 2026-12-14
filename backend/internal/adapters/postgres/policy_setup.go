package postgres

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strings"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
)

const setupKind = "PAIR_SETUP"
const setupInitial = "UNCONFIGURED"

type setupBank struct{ ID, Key, Currency string }

type setupCandidate struct {
	Template           board.PairSetup
	Approved, Accounts bool
}

// Private data used to bind the operator's review. It must never appear in
// Rule, RuleHistory or a generic receipt.
type setupOffer struct {
	Template       board.PairSetup
	Until          int64
	Ready, Allowed bool
}
type setupGroup struct {
	Actor                                             string
	Auth, Imported, Fiat, Customer, Direction, Global int64
	Offers                                            []setupOffer
}

// PairSetupGrants is also used by the trusted provisioning side. An existing
// closed switch is read-only here. A new switch needs its own field grant.
func PairSetupGrants(entity string, x board.PairSetup, createFiat bool) []string {
	grants := []string{ops.ResourceID(entity, setupKind, x.Party, "", x.Pair), ops.ResourceID(entity, "PAIR_ENABLED", x.Party, "", x.Pair)}
	if createFiat {
		grants = append(grants, ops.ResourceID(entity, "FIAT_ENABLED", "", "", x.Currency))
	}
	for _, v := range x.Policies {
		for _, kind := range []string{"PAIR_BPS", "GLOBAL_BPS", "MANUAL_BPS", "QUOTE_TEMPLATE", "QUOTE_TTL", "USD_LONG", "USD_SHORT"} {
			grants = append(grants, ops.ResourceID(entity, kind, x.Party, v.Subject, x.Pair))
		}
		for _, r := range v.Policy.Routes {
			grants = append(grants, ops.VenueResourceID(entity, x.Party, v.Subject, x.Pair, r.Venue, r.Pair, r.Account, r.Inventory))
			if _, ok := v.Policy.CustomerBPS[r.Venue]; ok {
				grants = append(grants, ops.ResourceID(entity, "CUSTOMER_BPS", x.Party, v.Subject, x.Pair+"@"+r.Venue+"@"+r.Account))
			}
		}
	}
	slices.Sort(grants)
	return slices.Compact(grants)
}

func setupGranted(s ops.Operator, grants []string) bool {
	return s.TradingLead && s.CanWrite("RULE_MANAGE") && s.Has("REGISTRY_READ") &&
		!slices.ContainsFunc(grants, func(g string) bool { return !s.CanWrite(g) })
}

func (b boardFrame) approvedSetup(x board.PairSetup) bool {
	id := ops.ResourceID(b.Entity, setupKind, x.Party, "", x.Pair)
	switchID := ops.ResourceID(b.Entity, "FIAT_ENABLED", "", "", x.Currency)
	return slices.Contains(b.Profile.Choices[id], x.ID) && slices.Equal(b.Profile.Choices[switchID], []string{"false"}) &&
		slices.Contains(b.Banks, setupBank{x.BankID, x.BankKey, x.Currency}) && x.ValidFor(b.Profile, b.at)
}

func (b boardFrame) validSetupImport() bool {
	templates := b.Profile.PairSetups
	if len(templates) > 16 {
		return false
	}
	seen := map[[3]string]bool{}
	groups := map[string]*setupGroup{}
	for _, x := range templates {
		// The same alias can belong to different customer-pair scopes.
		// Reserve the six required console grants under identity.Profile's limit.
		key := [3]string{x.Party, x.Pair, x.ID}
		if seen[key] || !b.approvedSetup(x) || len(PairSetupGrants(b.Entity, x, true)) > 122 {
			return false
		}
		seen[key] = true
		id := ops.ResourceID(b.Entity, setupKind, x.Party, "", x.Pair)
		if groups[id] == nil {
			groups[id] = &setupGroup{Fiat: math.MaxInt64}
		}
		groups[id].Offers = append(groups[id].Offers, setupOffer{Template: x, Until: b.Profile.UntilUS})
	}
	// Each customer-pair is reviewed in a single row. Reuse the public
	// projection with every option, the longer unavailable description and
	// a full-width fiat revision. A later permission or readiness change
	// can only shorten this row. Never truncate a signed selection.
	for id, g := range groups {
		f := b.setupField(id, g)
		if f.describe(b.Entity) != nil {
			return false
		}
	}
	return true
}

// Account state is checked on the same primary snapshot as the current
// policy. The immutable import supplies the party, not the browser.
func (b boardFrame) setupFields(s ops.Operator) []boardField {
	if !b.active() || !s.Has("REGISTRY_READ") {
		return nil
	}
	var ids []string
	groups := map[string]*setupGroup{}
	for _, c := range b.Candidates {
		x := c.Template
		if !c.Approved || !b.approvedSetup(x) {
			continue
		}
		var fiat boardFiat
		for _, f := range b.Fiat {
			if f.Currency == x.Currency {
				fiat = f
			}
		}
		if fiat.Enabled {
			continue
		}
		id := ops.ResourceID(b.Entity, setupKind, x.Party, "", x.Pair)
		base, _, _ := strings.Cut(x.Pair, "/")
		customer := b.one("CREDIT_LIMIT", x.Party, "")
		if customer.Version == 0 {
			customer = b.one("DEPOSIT_LIMIT", x.Party, "")
		}
		var budget capacity.Policy
		usable := json.Unmarshal(customer.Policy, &budget) == nil && budget.Validate() == nil && !budget.Frozen &&
			budget.FromUS <= b.at && b.at < budget.UntilUS && budget.Currency == b.one("SINGLE_LIMIT", "", "").Unit
		g := groups[id]
		if g == nil {
			g = &setupGroup{Actor: s.Actor, Auth: s.Revision, Imported: b.Profile.ImportedUS, Fiat: fiat.Revision,
				Customer: customer.Version, Direction: b.one("LONG_LIMIT", x.Party, base).Version, Global: b.one("SINGLE_LIMIT", "", "").Version}
			groups[id] = g
			ids = append(ids, id)
		}
		v := setupOffer{Template: x, Until: b.Profile.UntilUS, Allowed: s.Actor != b.Profile.Verifier && setupGranted(s, PairSetupGrants(b.Entity, x, g.Fiat == 0)),
			Ready: usable && c.Accounts && customer.Enabled && g.Customer > 0 && g.Direction > 0 && g.Global > 0}
		if usable {
			v.Until = min(v.Until, budget.UntilUS)
		}
		for _, p := range x.Policies {
			v.Until = min(v.Until, p.Policy.Valuation.UntilUS)
			v.Ready = v.Ready && b.ladder(p.Policy, x.Pair, "")
			for _, r := range p.Policy.Routes {
				source, _ := b.Profile.Source(r.Venue, r.Pair, r.Account, r.Inventory)
				v.Ready = v.Ready && b.bound(source)
			}
		}
		g.Offers = append(g.Offers, v)
	}
	var out []boardField
	for _, id := range ids {
		out = append(out, b.setupField(id, groups[id]))
	}
	return out
}

func (b boardFrame) setupField(id string, g *setupGroup) boardField {
	x := g.Offers[0].Template
	f := boardField{original: boardOriginal{setup: g}, Rule: board.Rule{
		ResourceID: id, Version: opNumber(b.Profile.Revision), Kind: setupKind, Section: "pairs", Name: "法币币对首配", Source: "ops_policy_versions",
		Unit: "模板", Party: x.Party, Pair: x.Pair, Value: setupInitial, Sensitive: true,
		Description: "将建立客户币对和全部主体策略，法人法币开关仍关闭。开通须另行授权。"}}
	f.Editable = slices.ContainsFunc(g.Offers, func(v setupOffer) bool { return v.Ready && v.Allowed })
	if f.Editable {
		g.Offers = slices.DeleteFunc(g.Offers, func(v setupOffer) bool { return !v.Ready || !v.Allowed })
	} else if !slices.ContainsFunc(g.Offers, func(v setupOffer) bool { return v.Ready }) {
		f.Description = "请先核对双币结算、待分配户、交易户、场所绑定、客户及方向额度与单笔上限。法币仍关闭。"
	}
	for _, v := range g.Offers {
		f.Options = append(f.Options, v.Template.ID)
	}
	return f
}

func (v setupOffer) detail(fiat int64) board.Selection {
	x := v.Template
	p, a := x.Product, x.Product.Settlement
	d := &board.SetupDetail{Currency: x.Currency, FiatVersion: opNumber(fiat), Spot: p.Spot, FX: p.FX, FXOp: "NONE",
		QuantityScale: p.QuantityScale, PriceScale: p.PriceScale, AmountScale: p.AmountScale,
		Always: p.Hours.Always, Sessions: []board.Window{}, AnchorAsset: a.Asset, AnchorRate: a.Rate, DepegLower: a.Lower, DepegUpper: a.Upper, HoldingLimit: a.HoldingLimit, Until: boardTime(v.Until)}
	if p.FX != "" {
		d.FXOp = string(catalog.Multiply)
		if strings.HasSuffix(p.FX, "/USD") {
			d.FXOp = string(catalog.Divide)
		}
	}
	for _, w := range p.Hours.Sessions {
		d.Sessions = append(d.Sessions, board.Window{Start: boardTime(w.Start), End: boardTime(w.End)})
	}
	for _, sp := range x.Policies {
		q := sp.Policy
		sub := board.SetupSubject{Subject: sp.Subject, GlobalBPS: q.GlobalBPS, PairBPS: q.PairBPS, ManualBPS: q.ManualBPS,
			LongUSD: q.LongUSD, ShortUSD: q.ShortUSD, TTLMS: opNumber(q.TTL.Milliseconds()), SettleWithinUS: opNumber(q.SettleWithin.Microseconds()), SingleUse: q.SingleUse, Routes: []board.SetupRoute{}}
		for _, t := range q.Tiers {
			sub.Tiers = append(sub.Tiers, board.Tier{Through: t.Through, ExtraBPS: t.ExtraBPS})
		}
		for _, r := range q.Routes {
			sub.Routes = append(sub.Routes, board.SetupRoute{Instrument: r.Pair, Venue: r.Venue, Account: r.Account, CustomerBPS: q.CustomerBPS[r.Venue]})
		}
		d.Subjects = append(d.Subjects, sub)
	}
	return board.Selection{Value: x.ID, Setup: d}
}

func (f *Facts) installSetup(ctx context.Context, s ops.Operator, x board.PairSetup, createFiat bool) (Result, error) {
	k := catalog.Key{Entity: s.Entity, Institution: x.Party, Pair: x.Pair}
	if createFiat {
		if _, err := f.SetFiat(ctx, s.Entity, x.Currency, false, 0, s.Actor); err != nil {
			return Result{}, err
		}
	}
	product, err := f.PutInstrument(ctx, k, x.Product, 0, s.Actor)
	if err != nil {
		return Result{}, err
	}
	for _, p := range x.Policies {
		if _, err = f.PutTradingPolicy(ctx, k, p.Subject, p.Policy, 0, s.Actor); err != nil {
			return Result{}, err
		}
	}
	return product, nil
}
