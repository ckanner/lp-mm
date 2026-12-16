package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

// BudgetEdit writes exactly one single-version change. No client order may
// supply overrides for these rules or control the business-day clock.
type BudgetEdit struct {
	Entity, Institution, Actor string
	Expected                   int64
}

func (f *Facts) PutBudget(ctx context.Context, edit BudgetEdit, rule any) (Result, error) {
	return f.record(func() (Result, error) {
		if !catalog.ValidSubject(edit.Entity) || !validRevision(edit.Expected, edit.Actor) {
			return Result{}, ErrInvalid
		}
		key := db.SetBudgetParams{Entity: edit.Entity, Institution: edit.Institution, Actor: edit.Actor, Expected: edit.Expected}
		approved := catalog.ValidSubject(edit.Institution)
		switch r := rule.(type) {
		case capacity.Global:
			if _, err := time.LoadLocation(r.Zone); err != nil || (r.Zone != "UTC" && !strings.Contains(r.Zone, "/")) || !r.Valid() || edit.Institution != "" {
				return Result{}, ErrInvalid
			}
		case capacity.Direction:
			if !approved || !r.Valid() {
				return Result{}, ErrInvalid
			}
			key.Symbol = r.Asset
		case capacity.Policy:
			if !approved || r.Validate() != nil {
				return Result{}, ErrInvalid
			}
		default:
			return Result{}, ErrInvalid
		}
		key.Definition, _ = json.Marshal(rule)
		n, err := f.q.SetBudget(ctx, key)
		result, err := appended(edit.Expected, n, err)
		policy, shared := rule.(capacity.Policy)
		if err != nil || !shared {
			return result, err
		}
		keyUsage := db.InitCapacityParams{EntityID: edit.Entity, InstitutionID: edit.Institution, Currency: policy.Currency}
		n, err = f.q.InitCapacity(ctx, keyUsage)
		if _, err = appended(0, n, err); err != nil {
			return Result{}, err
		}
		_, err = f.RevalueCapacity(ctx, edit.Entity, edit.Institution)
		return result, err
	})
}

// BudgetSnapshot holds database-selected facts, never a caller-provided balance.
// Limits, capacity and the valuation are also used for a non-reserving quote.
type BudgetSnapshot struct {
	Policy                                            capacity.Policy
	Limits                                            capacity.Limits
	State                                             capacity.State
	At                                                time.Time
	Day                                               string
	PolicyRevision, DirectionRevision, GlobalRevision int64
	storedCeiling                                     string
}

func (f *Facts) lockRule(ctx context.Context, entity, owner, symbol string, dst any) (db.LockBudgetRow, error) {
	row, err := f.q.LockBudget(ctx, db.LockBudgetParams{EntityID: entity, InstitutionID: owner, Asset: symbol})
	if errors.Is(err, pgx.ErrNoRows) {
		return row, ErrCapacity
	}
	if err != nil {
		return row, err
	}
	if json.Unmarshal(row.Policy, dst) != nil {
		return row, ErrInvalid
	}
	return row, nil
}

// Callers that post or reverse deposits acquire the same policy lock before
// moving funds. READ COMMITTED obtains a fresh snapshot after lock waits.
func (f *Facts) budget(ctx context.Context, entity, owner, symbol string) (BudgetSnapshot, error) {
	var b BudgetSnapshot
	if !catalog.ValidSubject(entity) || !catalog.ValidSubject(owner) {
		return b, ErrInvalid
	}
	r, err := f.lockRule(ctx, entity, owner, "", &b.Policy)
	if err != nil {
		return b, err
	}
	b.PolicyRevision = r.Revision
	u, err := f.q.LockCapacity(ctx, db.LockCapacityParams{EntityID: entity, InstitutionID: owner})
	if err != nil {
		return b, err
	}
	if u.Currency != b.Policy.Currency {
		return b, ErrInvalid
	}
	b.storedCeiling = u.CeilingText
	var lots []capacity.Lot
	if b.Policy.Mode == capacity.Deposit {
		data, err := f.q.ReadEligible(ctx, db.ReadEligibleParams{Entity: entity, Institution: owner})
		if err != nil {
			return b, err
		}
		if json.Unmarshal(data, &lots) != nil {
			return b, ErrInvalid
		}
	}
	if symbol != "" {
		r, err = f.lockRule(ctx, entity, owner, symbol, &b.Limits.Direction)
		if err != nil {
			return b, err
		}
		b.DirectionRevision, b.Limits.Net = r.Revision, r.Net
		r, err = f.lockRule(ctx, entity, "", "", &b.Limits.Global)
		if err != nil {
			return b, err
		}
		b.GlobalRevision = r.Revision
		if !b.Limits.Global.Valid() || !b.Limits.Direction.Valid() || b.Limits.Asset != symbol || b.Limits.Currency != u.Currency {
			return b, ErrInvalid
		}
	}
	return f.assessBudget(ctx, entity, b, u.UsedText, lots)
}

func (f *Facts) assessBudget(ctx context.Context, entity string, b BudgetSnapshot, used string, lots []capacity.Lot) (BudgetSnapshot, error) {
	zone := "UTC"
	if b.Limits.Asset != "" {
		zone = b.Limits.Zone
	}
	// Every writer for an entity takes the global lock before choosing a
	// business date. Midnight during a wait can never debit the old day's row.
	day, err := f.q.ReadBusinessDay(ctx, db.ReadBusinessDayParams{Entity: entity, Tz: zone})
	if err != nil {
		return b, err
	}
	b.At, b.Day, b.Limits.Daily = time.UnixMicro(day.AtUs).UTC(), day.Today, day.DailyUsed
	b.State, err = b.Policy.Assess(used, lots, b.At)
	return b, err
}

func (f *Facts) setCeiling(ctx context.Context, entity, owner string, b BudgetSnapshot, blocked bool) error {
	ceiling := b.State.Ceiling.String()
	if blocked {
		ceiling = "0"
	}
	n, err := f.q.UpdateCeiling(ctx, db.UpdateCeilingParams{Entity: entity, Institution: owner, Currency: b.Policy.Currency, CeilingValue: ceiling, Expected: b.State.Used.String()})
	_, err = appended(0, n, err)
	return err
}

// RevalueCapacity can reduce the ceiling below current use. It never changes
// the outstanding amount or the ledger, even for a frozen institution.
func (f *Facts) RevalueCapacity(ctx context.Context, entity, owner string) (capacity.State, error) {
	var b BudgetSnapshot
	_, err := f.record(func() (Result, error) {
		var e error
		b, e = f.budget(ctx, entity, owner, "")
		if e != nil && !errors.Is(e, capacity.ErrFrozen) {
			return Result{}, e
		}
		return Result{}, f.setCeiling(ctx, entity, owner, b, e != nil)
	})
	if err != nil {
		return capacity.State{}, err
	}
	return b.State, nil
}

func (f *Facts) QuoteBudget(ctx context.Context, entity, owner, asset string) (BudgetSnapshot, error) {
	if asset == "" {
		return BudgetSnapshot{}, ErrInvalid
	}
	b, err := f.budget(ctx, entity, owner, asset)
	if err != nil {
		return BudgetSnapshot{}, err
	}
	return b, nil
}

type Admission struct {
	Entity, Institution, ClientOrderID, Actor string
	ExpiresAt                                 time.Time
	Demand                                    capacity.Demand
}

type AdmissionProof struct {
	Policy, Direction, Global                                                             int64
	Mode, Rating, Multiplier, Currency, Eligible, Used, Ceiling, Near                     string
	FX                                                                                    capacity.Valuation
	Pair, Side, Quantity, Cash, Net, Daily, Threshold, SingleLimit, DayLimit, Long, Short string
	VenueAvailable                                                                        bool
}

func (b BudgetSnapshot) proof(d capacity.Demand) []byte {
	p, s, l := b.Policy, b.State, b.Limits
	proof, _ := json.Marshal(AdmissionProof{
		Policy: b.PolicyRevision, Direction: b.DirectionRevision, Global: b.GlobalRevision,
		Mode: p.Mode, Rating: p.Rating, Multiplier: p.Multiplier, Currency: p.Currency,
		Eligible: s.Eligible.String(), Used: s.Used.String(), Ceiling: s.Ceiling.String(), Near: s.Near.String(),
		FX: d.Valuation, Pair: d.Pair, Side: d.Side, Quantity: d.Quantity.String(), Cash: d.Cash.String(),
		Net: l.Net, Daily: l.Daily, Threshold: l.Threshold, SingleLimit: l.Single, DayLimit: l.Day, Long: l.Long, Short: l.Short,
		VenueAvailable: d.VenueAvailable,
	})
	return proof
}

var ErrExpired = errors.New("expired after acquiring locks")

// Admit charges one authorized business key. The enclosing fill transaction
// writes the actual order, accounting, risk and receipt or rolls all of it back.
func (f *Facts) Admit(ctx context.Context, a Admission) (Result, error) {
	result, _, err := f.admit(ctx, a, nil)
	return result, err
}

// Only the private path from tradingGate to the first reservation may reuse
// CREDIT rows. All four rows are still locked FOR UPDATE, and neither the
// trade nor the claim inserts change them. Never reuse a day, time, decision
// or deposit valuation. Independent admissions always acquire fresh locks.
func (f *Facts) recheckBudget(ctx context.Context, entity, owner, base string, g *orderGate) (BudgetSnapshot, error) {
	if g == nil || g.budget.Policy.Mode != capacity.Credit {
		return f.QuoteBudget(ctx, entity, owner, base)
	}
	b := g.budget
	if g.lockedBy != f || g.Plan.Entity != entity || g.Plan.Institution != owner || b.Limits.Asset != base {
		return BudgetSnapshot{}, ErrInvalid
	}
	return f.assessBudget(ctx, entity, b, b.State.Used.String(), nil)
}

func (f *Facts) admit(ctx context.Context, a Admission, g *orderGate) (Result, db.RecordLimitRow, error) {
	var row db.RecordLimitRow
	result, err := f.record(func() (Result, error) {
		if !validKeys(a.Entity, a.ClientOrderID, a.Actor) || !catalog.ValidSubject(a.Institution) {
			return Result{}, ErrInvalid
		}
		args := db.BeginBudgetParams{EntityID: a.Entity, InstitutionID: a.Institution, ClientOrderID: a.ClientOrderID}
		id, err := f.q.BeginBudget(ctx, args)
		if errors.Is(err, pgx.ErrNoRows) {
			return replay(f.q.ExistingBudget(ctx, db.ExistingBudgetParams(args)))
		}
		if err != nil {
			return Result{}, err
		}
		d := a.Demand
		base, _, _ := strings.Cut(d.Pair, "/")
		b, err := f.recheckBudget(ctx, a.Entity, a.Institution, base, g)
		if err != nil {
			return Result{}, err
		}
		if !b.At.Before(a.ExpiresAt) {
			return Result{}, ErrExpired
		}
		decision, err := b.Limits.Check(d, b.At)
		if err != nil {
			return Result{}, err
		}
		if err = b.State.Claim(decision.Notional); err != nil {
			return Result{}, err
		}
		// This usage row is still locked FOR UPDATE. Skip a redundant
		// credit write only when the freshly computed ceiling is identical.
		// The hold trigger always checks the actual used amount and ceiling.
		if b.Policy.Mode != capacity.Credit || b.storedCeiling != b.State.Ceiling.String() {
			if err = f.setCeiling(ctx, a.Entity, a.Institution, b, false); err != nil {
				return Result{}, err
			}
		}
		ref := "admission:" + strconv.FormatInt(id, 10)
		hold, err := f.Reserve(ctx, Hold{Entity: a.Entity, Institution: a.Institution, Reference: ref, Currency: b.Policy.Currency, Amount: decision.Notional.String(), Actor: a.Actor})
		if err != nil {
			return Result{}, err
		}
		if hold.Replay {
			return Result{}, ErrConflict
		}
		signed := d.Quantity
		if d.Side == capacity.Sell {
			signed = signed.Neg()
		}
		// Use the actual stored timestamp and hold from INSERT RETURNING.
		// Do not reconstruct the booking time from an application clock.
		row, err = f.q.RecordLimit(ctx, db.RecordLimitParams{
			ClaimID: id, HoldID: hold.ID, Symbol: base, Micros: b.At.UnixMicro(), DayKey: b.Day, Obligation: decision.Notional.String(),
			Qty: signed.String(), ExpectedQty: b.Limits.Net, ExpectedDay: b.Limits.Daily, NextDay: decision.DayAfter.String(), Proof: b.proof(d),
		})
		if err == nil && (row.ID != id || row.EntityID != a.Entity || row.InstitutionID != a.Institution || row.HoldID != hold.ID) {
			return Result{}, ErrConflict
		}
		return changed(row.ID, err)
	})
	return result, row, err
}
