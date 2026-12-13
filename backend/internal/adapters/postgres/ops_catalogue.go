package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

type opResource struct {
	ChangedUS                                                             int64 `json:"changed_us"`
	Managed                                                               bool
	Latest                                                                *ops.Audit `json:"latest_audit"`
	ResourceID                                                            string     `json:"resource_id"`
	Party, Subject, Section, Kind, Symbol, Raw, Unit, Mode, Used, Account string
	Choices                                                               json.RawMessage
	Route                                                                 orders.Route
	Version                                                               int64
	Enabled                                                               bool
	Policy                                                                json.RawMessage
}

func (o opResource) visible(s ops.Operator) bool {
	return (o.Party != "" || s.AllParties) && s.Within(o.Party, o.Account) && s.Within(o.Subject, "")
}
func (o opResource) view(s ops.Operator) ops.Resource {
	r := ops.Resource{ResourceID: o.ResourceID, Section: o.Section, Kind: o.Kind, Version: opNumber(o.Version),
		Value: o.Raw, Currency: o.Unit, Mode: o.Mode, PartyID: o.Party, Pair: o.Symbol, Used: o.Used, Enabled: o.Enabled, Options: []string{},
		Scale: amount.MaxScale, Minimum: "0", Editable: s.CanWrite(o.ResourceID)}
	r.DisplayName = o.Party
	if r.DisplayName == "" {
		r.DisplayName = s.Entity
	}
	switch o.Kind {
	case "RATING", "QUOTE_TEMPLATE":
		var choices map[string]json.RawMessage
		if json.Unmarshal(o.Choices, &choices) == nil && len(choices) > 0 {
			r.Options = slices.Sorted(maps.Keys(choices))
		} else {
			r.Editable = false
		}
		r.Scale = 0
	case "NEAR_LIMIT":
		r.Scale, _ = amount.FiatScale(o.Unit)
		var p capacity.Policy
		if json.Unmarshal(o.Policy, &p) == nil {
			r.Maximum = p.Absolute
		}
	case "PAIR_ENABLED", "VENUE_ENABLED":
		if o.Kind == "VENUE_ENABLED" {
			r.DisplayName = strings.Join([]string{o.Party, o.Route.Venue, o.Route.Account, o.Route.Pair}, " / ")
		}
		r.Options = []string{"true", "false"}
		r.Scale = 0
	case "PAIR_BPS":
		r.Maximum = "9999.999999999999999999"
	case "CREDIT_LIMIT", "SINGLE_LIMIT", "DAILY_LIMIT", "DEPOSIT_LIMIT":
		r.Scale, _ = amount.FiatScale(o.Unit)
	}
	if o.Kind == "POSITION" || o.Kind == "DEPOSIT_LIMIT" || o.Managed && (!s.Has("RULE_MANAGE") || !canReadBoard(s)) {
		r.Editable = false
	}
	if !r.Editable {
		r.Reason = "READ_ONLY"
	}
	return r
}
func (f *Facts) opCatalogue(ctx context.Context, s ops.Operator, q ops.Query, c opCursor, size int32) (ops.Catalogue, error) {
	if !q.Category() {
		return ops.Catalogue{}, opInvalid()
	}
	row, e := f.q.ListResources(ctx, db.ListResourcesParams{Entity: s.Entity, Section: q.Section, GlobalAccess: s.AllParties,
		Parties: s.Parties, Accounts: s.Accounts, AllAccounts: s.AllAccounts, BeforeUs: c.At, AfterID: c.Last, MaxRows: size + 1})
	if e != nil {
		return ops.Catalogue{}, e
	}
	var records []opResource
	if json.Unmarshal(row.Resources, &records) != nil {
		return ops.Catalogue{}, ErrInvalid
	}
	page := ops.Catalogue{AsOf: opStamp(row.NowUs), Revision: opNumber(row.NowUs), Items: []ops.Resource{}, Audit: []ops.Audit{}}
	for i, item := range records {
		if i == int(size) {
			page.NextCursor = c.encode()
			break
		}
		resource := item.view(s)
		if item.Managed && namedChoice(item.Kind) {
			// The legacy form cannot bind a reviewed option or compute the
			// intersection of approvals. Publish only the effective value.
			// A read-only form must not expose the unfiltered names either.
			resource.Options = []string{}
			resource.Editable, resource.Reason = false, "READ_ONLY"
		}
		page.Items = append(page.Items, resource)
		if item.Latest != nil {
			page.Audit = append(page.Audit, *item.Latest)
		}
		c.Last, c.At = item.ResourceID, max(1, item.ChangedUS)
	}
	return page, nil
}
func (f *Facts) changeBound(ctx context.Context, s ops.Operator, o opResource, value string) (Result, error) {
	edit := BudgetEdit{Entity: s.Entity, Institution: o.Party, Actor: s.Actor, Expected: o.Version}
	key := catalog.Key{Entity: s.Entity, Institution: o.Party, Pair: o.Symbol}
	switch o.Kind {
	case "NEAR_LIMIT", "RATING", "VENUE_ENABLED", "QUOTE_TEMPLATE":
		return f.editPolicy(ctx, s, o, value)
	case "CREDIT_LIMIT":
		var p capacity.Policy
		if json.Unmarshal(o.Policy, &p) != nil || p.Mode != capacity.Credit {
			return Result{}, opInvalid()
		}
		p.CreditLine = value
		return f.PutBudget(ctx, edit, p)
	case "SINGLE_LIMIT", "DAILY_LIMIT":
		var g capacity.Global
		if json.Unmarshal(o.Policy, &g) != nil {
			return Result{}, opInvalid()
		}
		if o.Kind == "SINGLE_LIMIT" {
			g.Single = value
		} else {
			g.Day = value
		}
		return f.PutBudget(ctx, edit, g)
	case "LONG_LIMIT", "SHORT_LIMIT", "QUANTITY_THRESHOLD":
		var d capacity.Direction
		if json.Unmarshal(o.Policy, &d) != nil || d.Asset != o.Symbol {
			return Result{}, opInvalid()
		}
		switch o.Kind {
		case "LONG_LIMIT":
			d.Long = value
		case "SHORT_LIMIT":
			d.Short = value
		default:
			d.Threshold = value
		}
		return f.PutBudget(ctx, edit, d)
	case "PAIR_BPS":
		var p orders.Policy
		if json.Unmarshal(o.Policy, &p) != nil {
			return Result{}, opInvalid()
		}
		p.PairBPS = value
		return f.PutTradingPolicy(ctx, key, o.Subject, p, o.Version, s.Actor)
	case "PAIR_ENABLED":
		var p catalog.Product
		if value == "true" {
			// Re-enable only an approved, previously valid definition. Live
			// market, settlement and risk gates are still mandatory at quote.
			if json.Unmarshal(o.Policy, &p) != nil || !p.Enabled {
				return Result{}, opInvalid()
			}
		}
		return f.PutInstrument(ctx, key, p, o.Version, s.Actor)
	default:
		return Result{}, opForbidden()
	}
}
func (f *Facts) opChange(ctx context.Context, s ops.Operator, x ops.Change) (opResult, error) {
	raw, e := f.q.OperationResource(ctx, db.OperationResourceParams{EntityID: s.Entity, ResourceID: x.ResourceID})
	if e != nil {
		return opResult{}, e
	}
	var o opResource
	if json.Unmarshal(raw, &o) != nil || o.ResourceID != x.ResourceID {
		return opResult{}, ErrInvalid
	}
	if o.Managed {
		r, e := f.ApplyLegacyPolicy(ctx, s, x)
		if e != nil {
			return opResult{}, e
		}
		audit := ops.Audit{Section: r.Section, ResourceID: r.ResourceID, Kind: o.Kind, OldValue: r.OldValue, NewValue: r.NewValue, Currency: r.Currency, Version: r.Version}
		return opResult{party: r.Party, subject: r.Subject, account: r.AccountKey, global: r.Global, Receipt: ops.Receipt{Audit: &audit}}, nil
	}
	view := o.view(s)
	if !o.visible(s) || !view.Editable {
		return opResult{}, opForbidden()
	}
	if opID(x.ExpectedVersion, "") != o.Version {
		return opResult{}, opVersion(o.Version)
	}
	if len(view.Options) > 0 {
		if !slices.Contains(view.Options, x.Value) {
			return opResult{}, opInvalid()
		}
	} else {
		n, e := amount.Parse(x.Value, view.Scale)
		if e != nil {
			return opResult{}, opInvalid()
		}
		x.Value = n.String()
	}
	res, e := f.changeBound(ctx, s, o, x.Value)
	if errors.Is(e, ErrInvalid) || errors.Is(e, orders.ErrInvalid) {
		return opResult{}, opInvalid()
	}
	if e != nil {
		return opResult{}, e
	}
	audit := ops.Audit{Section: o.Section, ResourceID: x.ResourceID, Kind: o.Kind, OldValue: o.Raw, NewValue: x.Value, Currency: o.Unit, Version: opNumber(res.ID)}
	return opResult{party: o.Party, subject: o.Subject, account: o.Account, global: o.Party == "", Receipt: ops.Receipt{Audit: &audit}}, nil
}
