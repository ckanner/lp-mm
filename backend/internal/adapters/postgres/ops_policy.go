package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

// PolicyChoices enters through the trusted onboarding process only. Proof is
// an immutable, previously verified reference, never an uploaded document.
// An empty, non-nil map explicitly withdraws this choice set.
type PolicyChoices struct {
	Entity, Party, Subject, Pair, Actor, Proof string
	Expected                                   int64
	Ratings                                    map[string]string
	Templates                                  map[string][]orders.Tier
}

func (x PolicyChoices) payload() ([]byte, error) {
	if !validRevision(x.Expected, x.Actor) || x.Expected == 0 || !recon.ValidRef(x.Proof) ||
		!catalog.ValidSubject(x.Entity) || !catalog.ValidSubject(x.Party) || len(x.Ratings)+len(x.Templates) > 32 {
		return nil, ErrInvalid
	}
	if x.Ratings != nil && x.Templates == nil && x.Subject == "" && x.Pair == "" {
		return json.Marshal(x.Ratings)
	}
	k := catalog.Key{Entity: x.Entity, Institution: x.Party, Pair: x.Pair}
	if x.Ratings == nil && x.Templates != nil && k.Valid() && catalog.ValidSubject(x.Subject) {
		return json.Marshal(x.Templates)
	}
	return nil, ErrInvalid
}

// ApprovePolicyChoices makes each replacement a new policy revision. Existing
// terms remain unchanged. A browser command racing the replacement must retry
// against its new revision and cannot apply a withdrawn option.
func (f *Facts) ApprovePolicyChoices(ctx context.Context, x PolicyChoices) (Result, error) {
	return f.record(func() (Result, error) {
		data, err := x.payload()
		if err != nil {
			return Result{}, err
		}
		claim := db.ClaimChoicesParams{EntityID: x.Entity, InstitutionID: x.Party, SubjectID: x.Subject, Pair: x.Pair, Revision: x.Expected + 1, Actor: x.Actor, Proof: x.Proof, Options: data}
		_, err = f.q.ClaimChoices(ctx, claim)
		if errors.Is(err, pgx.ErrNoRows) {
			return replay(f.q.MatchingChoices(ctx, db.MatchingChoicesParams(claim)))
		}
		if err != nil {
			return Result{}, err
		}
		if x.Ratings != nil {
			return f.approveRatings(ctx, x)
		}
		return f.approveTemplates(ctx, x)
	})
}
func (f *Facts) approveRatings(ctx context.Context, x PolicyChoices) (Result, error) {
	var p capacity.Policy
	row, err := f.lockRule(ctx, x.Entity, x.Party, "", &p)
	if err != nil {
		return Result{}, err
	}
	if row.Revision != x.Expected {
		return Result{}, ErrConflict
	}
	if p.Mode != capacity.Deposit || len(x.Ratings) > 0 && x.Ratings[p.Rating] != p.Multiplier {
		return Result{}, ErrInvalid
	}
	for name, factor := range x.Ratings {
		check := p
		check.Rating, check.Multiplier = name, factor
		if !orders.ValidID(name) || check.Validate() != nil {
			return Result{}, ErrInvalid
		}
	}
	return f.PutBudget(ctx, BudgetEdit{Entity: x.Entity, Institution: x.Party, Expected: x.Expected, Actor: x.Actor}, p)
}
func (f *Facts) approveTemplates(ctx context.Context, x PolicyChoices) (Result, error) {
	k := catalog.Key{Entity: x.Entity, Institution: x.Party, Pair: x.Pair}
	row, err := f.q.TradingPolicy(ctx, db.TradingPolicyParams{EntityID: x.Entity, InstitutionID: x.Party, SubjectID: x.Subject, Pair: x.Pair})
	if err != nil {
		return Result{}, err
	}
	if row.Revision != x.Expected {
		return Result{}, ErrConflict
	}
	var p orders.Policy
	if json.Unmarshal(row.Definition, &p) != nil {
		return Result{}, ErrInvalid
	}
	seen := map[string]bool{}
	for name, tiers := range x.Templates {
		check := p
		check.Tiers = tiers
		rules, e := check.Rules(k, x.Expected+1)
		if !orders.ValidID(name) || e != nil || len(tiers) > 4 {
			return Result{}, ErrInvalid
		}
		// Compare exact numbers rather than their original decimal formatting.
		key := ""
		for _, tier := range rules.Tiers {
			key += tier.Through.String() + "@" + tier.ExtraBPS.String() + "|"
		}
		if seen[key] {
			return Result{}, ErrInvalid
		}
		seen[key] = true
	}
	return f.PutTradingPolicy(ctx, k, x.Subject, p, x.Expected, x.Actor)
}

func (f *Facts) editPolicy(ctx context.Context, s ops.Operator, o opResource, value string) (Result, error) {
	if o.Kind == "NEAR_LIMIT" || o.Kind == "RATING" {
		var p capacity.Policy
		if json.Unmarshal(o.Policy, &p) != nil {
			return Result{}, opInvalid()
		}
		if o.Kind == "NEAR_LIMIT" {
			p.Near = value
		} else {
			var choices map[string]string
			if p.Mode != capacity.Deposit || json.Unmarshal(o.Choices, &choices) != nil || choices[p.Rating] != p.Multiplier || choices[value] == "" {
				return Result{}, opInvalid()
			}
			p.Rating, p.Multiplier = value, choices[value]
		}
		return f.PutBudget(ctx, BudgetEdit{Entity: s.Entity, Institution: o.Party, Actor: s.Actor, Expected: o.Version}, p)
	}
	var p orders.Policy
	if json.Unmarshal(o.Policy, &p) != nil {
		return Result{}, opInvalid()
	}
	if o.Kind == "QUOTE_TEMPLATE" {
		var choices map[string][]orders.Tier
		if json.Unmarshal(o.Choices, &choices) != nil || len(choices[value]) == 0 {
			return Result{}, opInvalid()
		}
		p.Tiers = choices[value]
	} else {
		i := slices.Index(p.Routes, o.Route)
		if i < 0 || o.Account == "" || o.Account != o.Route.Inventory {
			return Result{}, opInvalid()
		}
		p.Routes[i].Disabled = value == "false"
	}
	return f.PutTradingPolicy(ctx, catalog.Key{Entity: s.Entity, Institution: o.Party, Pair: o.Symbol}, o.Subject, p, o.Version, s.Actor)
}
