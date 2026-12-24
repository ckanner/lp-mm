package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/legs"
	"github.com/ckanner/lp-mm/backend/internal/domain/pricing"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

type storedLot struct {
	ID, Opened, Due int64
	Quantity        string
}

func optionalMicros(at time.Time) int64 {
	if at.IsZero() {
		return 0
	}
	return at.UnixMicro()
}
func saveLots(lots []risk.Lot) []byte {
	rows := make([]storedLot, len(lots))
	for i, l := range lots {
		var quantity string
		if i > 0 && l.Quantity == lots[i-1].Quantity {
			quantity = rows[i-1].Quantity
		} else {
			quantity = l.Quantity.String()
		}
		rows[i] = storedLot{l.EventID, l.OpenedAt.UnixMicro(), l.DueAt.UnixMicro(), quantity}
	}
	data, _ := json.Marshal(rows)
	return data
}
func decodePosition(k risk.Key, row db.LockRiskPositionRow) (risk.Position, error) {
	p := risk.Position{Key: k, Revision: row.Revision, ControlID: row.ControlID, Stopped: row.Stopped,
		ConfigRevision: row.ConfigRevision, RouteBlocked: row.RouteBlocked}
	if row.ExcessUs != 0 {
		p.ExcessSince = time.UnixMicro(row.ExcessUs).UTC()
	}
	var err error
	for _, v := range []struct {
		text string
		dst  *amount.Decimal
	}{
		{row.Net, &p.Net}, {row.Average, &p.Average}, {row.OpenCost, &p.OpenCost}, {row.Realized, &p.Realized},
	} {
		if *v.dst, err = amount.ParseSigned(v.text, amount.MaxScale); err != nil {
			return risk.Position{}, ErrInvalid
		}
	}
	var lots []storedLot
	if err = json.Unmarshal(row.Lots, &lots); err != nil || lots == nil {
		return risk.Position{}, ErrInvalid
	}
	if len(lots) > 0 {
		p.Lots = make([]risk.Lot, len(lots))
	}
	var q amount.Decimal
	for i, l := range lots {
		if i == 0 || l.Quantity != lots[i-1].Quantity {
			q, err = amount.ParsePositive(l.Quantity, amount.MaxScale)
			if err != nil {
				return risk.Position{}, ErrInvalid
			}
		}
		p.Lots[i] = risk.Lot{EventID: l.ID, OpenedAt: time.UnixMicro(l.Opened).UTC(), DueAt: time.UnixMicro(l.Due).UTC(), Quantity: q}
	}
	return p, nil
}

func loadPosition(k risk.Key, row db.LockRiskPositionRow) (risk.Position, error) {
	p, err := decodePosition(k, row)
	if err != nil || !p.Valid() {
		return risk.Position{}, ErrInvalid
	}
	return p, nil
}
func (f *Facts) lockBook(ctx context.Context, entity string) error {
	// The common case already has both rows. Only initialize a missing
	// key, and always take the lock on a fresh snapshot after a conflict.
	version, err := f.q.LockRiskBook(ctx, entity)
	if errors.Is(err, pgx.ErrNoRows) {
		if err = f.q.EnsureRiskBook(ctx, entity); err != nil {
			return err
		}
		version, err = f.q.LockRiskBook(ctx, entity)
	}
	f.normalizedLots = version == 2
	return err
}
func (f *Facts) lockInstrument(ctx context.Context, k risk.Key, decision bool) (risk.Position, error) {
	if p, err := f.readPosition(ctx, k, decision); !errors.Is(err, pgx.ErrNoRows) {
		return p, err
	}
	key := db.EnsurePositionParams{EntityID: k.Entity, Instrument: k.Instrument}
	if err := f.q.EnsurePosition(ctx, key); err != nil {
		return risk.Position{}, err
	}
	return f.readPosition(ctx, k, decision)
}

func (f *Facts) readPosition(ctx context.Context, k risk.Key, decision bool) (risk.Position, error) {
	if decision && f.normalizedLots {
		row, err := f.q.LockDecisionPosition(ctx, db.LockDecisionPositionParams{EntityID: k.Entity, Instrument: k.Instrument})
		if err != nil {
			return risk.Position{}, err
		}
		f.profile = row.Profile
		return loadDecisionPosition(k, row)
	}
	row, err := f.q.LockRiskPosition(ctx, db.LockRiskPositionParams{EntityID: k.Entity, Instrument: k.Instrument})
	if err != nil {
		return risk.Position{}, err
	}
	f.profile = row.Profile
	return loadPosition(k, row)
}

// LockPosition includes the portfolio lock. Acquire before shared inventory,
// never across a network call. The position is a private value snapshot.
func (f *Facts) LockPosition(ctx context.Context, k risk.Key) (risk.Position, error) {
	return f.lockPosition(ctx, k, false)
}
func (f *Facts) lockPosition(ctx context.Context, k risk.Key, decision bool) (p risk.Position, err error) {
	_, err = f.record(func() (Result, error) {
		if !k.Valid() {
			return Result{}, ErrInvalid
		}
		if e := f.lockBook(ctx, k.Entity); e != nil {
			return Result{}, e
		}
		p, err = f.lockInstrument(ctx, k, decision)
		return Result{}, err
	})
	return p, err
}

type bookedLeg struct {
	Instrument, Quantity, Value, Price, Residual, Fee, FeeCurrency string
	Window                                                         risk.Window
	Source                                                         pricing.Reference
}
type bookedRisk struct {
	Pair, Institution, Side, Quantity, Price, Cash, CashRounding       string
	PlanRevision, FiatRevision                                         int64
	AnchorAsset, AnchorRate, AnchorQuantity, AnchorUSD, AnchorResidual string
	Legs                                                               []bookedLeg
}

func (b bookedLeg) movement(at time.Time) risk.Movement {
	// All constructors below originate from validated domain decimals.
	q, _ := amount.ParseSigned(b.Quantity, amount.MaxScale)
	v, _ := amount.ParseSigned(b.Value, amount.MaxScale)
	return risk.Movement{Quantity: q, Value: v, At: at, Window: b.Window}
}

func (f *Facts) saveLeg(ctx context.Context, prev risk.Position, eventID int64, at time.Time, leg bookedLeg) error {
	if f.normalizedLots {
		return f.savePositionLeg(ctx, prev, eventID, at, leg)
	}
	p, err := prev.Apply(eventID, leg.movement(at))
	if err != nil {
		return err
	}
	_, err = changed(f.q.SaveRiskLeg(ctx, db.SaveRiskLegParams{
		Entity: prev.Entity, Instrument: leg.Instrument, Revision: p.Revision, EventID: eventID, Qty: leg.Quantity, Price: leg.Price,
		CounterValue: leg.Value, Fee: leg.Fee, FeeCurrency: leg.FeeCurrency, WindowRevision: leg.Window.Revision,
		LongUs: leg.Window.LongWait.Microseconds(), ShortUs: leg.Window.ShortWait.Microseconds(),
		Net: p.Net.String(), Average: p.Average.String(), Cost: p.OpenCost.String(), Realized: p.Realized.String(),
		Lots: saveLots(p.Lots), ExcessUs: optionalMicros(p.ExcessSince), WakeUs: at.UnixMicro(),
	}))
	return err
}

func (f *Facts) book(ctx context.Context, entity, kind, ref string, at time.Time, b bookedRisk, locked *orderGate) (Result, error) {
	data, err := json.Marshal(b)
	if err != nil || !identifier.MatchString(ref) || at.UnixMicro() <= 0 || at.Year() > 9999 || at.Nanosecond()%1000 != 0 {
		return Result{}, ErrInvalid
	}
	// tradingGate locked every instrument in order, before inventory.
	// No position write occurs between that read and this order's legs.
	// An anchor-only order still needs the entity lock for its event.
	if locked == nil || len(b.Legs) == 0 {
		if err = f.lockBook(ctx, entity); err != nil {
			return Result{}, err
		}
	} else if locked.lockedBy != f || locked.Plan.Entity != entity || locked.Plan.Institution != b.Institution || locked.Plan.Pair != b.Pair {
		return Result{}, ErrInvalid
	}
	a := db.AddRiskEventParams{EntityID: entity, Kind: kind, Reference: ref, ConfirmedUs: at.UnixMicro(), Payload: data}
	id, err := f.q.AddRiskEvent(ctx, a)
	if errors.Is(err, pgx.ErrNoRows) {
		return replay(f.q.ReplayRiskEvent(ctx, db.ReplayRiskEventParams(a)))
	}
	if err != nil {
		return Result{}, err
	}
	for _, l := range b.Legs {
		key := risk.Key{Entity: entity, Instrument: l.Instrument}
		var prev risk.Position
		if locked == nil {
			prev, err = f.lockInstrument(ctx, key, true)
			if err != nil {
				return Result{}, err
			}
		} else {
			prev = locked.Controls[l.Instrument].Position
			if prev.Key != key {
				return Result{}, ErrInvalid
			}
		}
		// SaveRiskLeg requires the exact previous revision. A missed
		// update aborts all legs, including any already inserted event.
		if err = f.saveLeg(ctx, prev, id, at, l); err != nil {
			return Result{}, err
		}
	}
	return Result{ID: id}, nil
}

// ApplyExecution uses the stable local venue_fills.id in the same transaction
// as the order, inventory, journal and recovery evidence. A duplicate with a
// different price, side, fee or instrument conflicts.
func (f *Facts) ApplyExecution(ctx context.Context, x risk.Fill) (Result, error) {
	return f.record(func() (Result, error) {
		if !x.Valid() {
			return Result{}, ErrInvalid
		}
		raw, _ := x.Quantity.Mul(x.Price)
		value, _ := raw.Neg().Round(amount.MaxScale, amount.HalfEven)
		residual, _ := raw.Add(value)
		l := bookedLeg{Instrument: x.Instrument, Quantity: x.NetBase().String(), Value: value.String(), Price: x.Price.String(),
			Residual: residual.String(), Fee: x.Fee.String(), FeeCurrency: x.FeeCurrency, Window: x.Window}
		return f.book(ctx, x.Entity, "VENUE", strconv.FormatInt(x.ID, 10), x.At, bookedRisk{Legs: []bookedLeg{l}}, nil)
	})
}

// ApplyConversion adds a wallet conversion to the shared position. The caller
// books its order and journal in the same transaction, or the commit is refused.
// It leaves no institutional trade, credit hold or obligation.
func (f *Facts) ApplyConversion(ctx context.Context, x risk.Conversion) (Result, error) {
	return f.record(func() (Result, error) {
		if !x.Valid() {
			return Result{}, ErrInvalid
		}
		l := bookedLeg{Instrument: x.Instrument, Quantity: x.Quantity.String(), Value: x.Value.String(), Price: x.Price.String(),
			Residual: "0", Fee: "0", Window: x.Window}
		return f.book(ctx, x.Entity, "WALLET", x.Order, x.At, bookedRisk{Legs: []bookedLeg{l}}, nil)
	})
}

func customerBooking(a legs.Allocation, windows []risk.Window) (bookedRisk, error) {
	tier := pricing.Level{Quantity: a.Quantity, Price: a.Price, Amount: a.Amount}
	for _, l := range a.Legs {
		if l.Instrument == a.Plan.Spot {
			tier.Spot = l.Source
		} else {
			tier.FX = l.Source
		}
	}
	original, err := legs.Split(a.Plan, a.Side, tier, a.Quantity)
	if err != nil || !slices.Equal(original.Legs, a.Legs) || original.Anchor != a.Anchor || original.CashRounding != a.CashRounding || original.Receivable != a.Receivable || original.Payable != a.Payable {
		return bookedRisk{}, ErrInvalid
	}
	b := bookedRisk{Pair: a.Plan.Pair, Institution: a.Plan.Institution, Side: a.Side, Quantity: a.Quantity.String(), Price: a.Price.String(), Cash: a.Amount.String(),
		CashRounding: a.CashRounding.String(), PlanRevision: a.Plan.Revision, FiatRevision: a.Plan.FiatRevision, AnchorAsset: a.Anchor.Asset,
		AnchorRate: a.Anchor.Rate.String(), AnchorQuantity: a.Anchor.Quantity.String(), AnchorUSD: a.Anchor.USD.String(), AnchorResidual: a.Anchor.Residual.String()}
	policies := make(map[string]risk.Window, len(windows))
	for _, w := range windows {
		k := risk.Key{Entity: a.Plan.Entity, Instrument: w.Instrument}
		if w.Instrument == "" || !w.ValidFor(k) || policies[w.Instrument].Revision != 0 {
			return bookedRisk{}, ErrInvalid
		}
		policies[w.Instrument] = w
	}
	for _, l := range a.Legs {
		b.Legs = append(b.Legs, bookedLeg{Instrument: l.Instrument, Quantity: l.Quantity.String(), Value: l.Value.String(), Price: l.Price.String(), Residual: l.Residual.String(),
			Fee: "0", Window: policies[l.Instrument], Source: l.Source})
		delete(policies, l.Instrument)
	}
	if len(policies) != 0 {
		return bookedRisk{}, ErrInvalid
	}
	slices.SortFunc(b.Legs, func(a, b bookedLeg) int { return strings.Compare(a.Instrument, b.Instrument) })
	return b, nil
}

// ApplyRisk receives a stable internal trade key unique inside this entity.
// Even an anchor-only allocation keeps an event, with no fictional venue leg.
func (f *Facts) ApplyRisk(ctx context.Context, reference string, a legs.Allocation, at time.Time, windows ...risk.Window) (Result, error) {
	return f.applyRisk(ctx, reference, a, at, windows, nil)
}

func (f *Facts) applyRisk(ctx context.Context, reference string, a legs.Allocation, at time.Time, windows []risk.Window, locked *orderGate) (Result, error) {
	return f.record(func() (Result, error) {
		b, err := customerBooking(a, windows)
		if err != nil {
			return Result{}, err
		}
		return f.book(ctx, a.Plan.Entity, "CLIENT", reference, at, b, locked)
	})
}
