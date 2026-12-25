package postgres

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

type portfolioMark struct{ Quantity, USDPerBase string }

// Without a price USDPerBase is empty. Nothing was decided on it.
type otherPositions struct{ counted, apart map[string]portfolioMark }

// portfolio adds up what the same desk holds in its other instruments. The other
// desk has a limit of its own: its positions neither use this one nor stop it for
// want of a price. They are only recorded with the decision.
func (f *Facts) portfolio(ctx context.Context, k risk.Key, marks map[string]risk.Mark) (amount.Decimal, otherPositions, error) {
	var gross amount.Decimal
	rows, err := f.q.OtherRiskPositions(ctx, db.OtherRiskPositionsParams{EntityID: k.Entity, Instrument: k.Instrument})
	if err != nil {
		return gross, otherPositions{}, err
	}
	used := otherPositions{make(map[string]portfolioMark, len(rows)), map[string]portfolioMark{}}
	for _, r := range rows {
		q, err := amount.ParseSigned(r.Quantity, amount.MaxScale)
		mark := marks[r.Instrument]
		if err != nil {
			return amount.Decimal{}, otherPositions{}, risk.ErrInvalid
		}
		if risk.DeskOf(r.Instrument) != risk.DeskOf(k.Instrument) {
			note := portfolioMark{Quantity: q.String()}
			if mark.Valid() {
				note.USDPerBase = mark.For(q).String()
			}
			used.apart[r.Instrument] = note
			continue
		}
		if !mark.Valid() {
			return amount.Decimal{}, otherPositions{}, risk.ErrUnpriced
		}
		m := mark.For(q)
		v, _ := q.Abs().Mul(m)
		// Each operand is at most 38 digits, the number of positions is
		// bounded by addressable memory. Preserve all 36 fractional places.
		gross, _ = gross.Add(v)
		used.counted[r.Instrument] = portfolioMark{q.String(), m.String()}
	}
	return gross, used, nil
}

// The bands recorded are the ones this decision used. The approved ones stay
// with the configuration revision.
func riskEvidence(in risk.Input, used otherPositions, d risk.Decision) []byte {
	m := in.USDPerBase
	c, _ := in.Config.Fit(m)
	detail, _ := json.Marshal(map[string]any{
		"long_band": c.Long.Band.String(), "long_max": c.Long.MaxQuantity.String(), "long_usd": c.Long.MaxUSD.String(),
		"short_band": c.Short.Band.String(), "short_max": c.Short.MaxQuantity.String(), "short_usd": c.Short.MaxUSD.String(),
		"bands_set": c.BandsSet, "minimum": c.Minimum.String(), "max_gross": c.MaxGrossUSD.String(), "max_loss": c.MaxLossUSD.String(),
		"tolerance": c.NormalTolerance.String(), "forced_tolerance": c.ForcedTolerance.String(), "max_excess_us": c.MaxExcess.Microseconds(),
		"bid": in.Bid.String(), "ask": in.Ask.String(), "base_usd": m.For(d.Net).String(),
		"mark":      map[string]any{"long": m.Long.String(), "short": m.Short.String(), "source": m.Source, "version": m.Version, "at_us": m.At.UnixMicro()},
		"quote_usd": in.USDPerQuote.String(), "portfolio": used.counted, "apart": used.apart, "other_usd": in.OtherUSD.String(),
		"threshold": in.Threshold.String(), "quantity": in.Quantity.String(), "available": in.VenueAvailable, "halted": in.Halted,
		"prior_control": in.Position.ControlID, "net": d.Net.String(), "pending_buy": d.Pending.Buy.String(), "pending_sell": d.Pending.Sell.String(),
		"target": d.Target.String(), "sendable": d.Sendable.String(), "limit": d.LimitPrice.String(), "mode": d.Mode,
		"excess_us": optionalMicros(d.ExcessSince), "due_us": optionalMicros(d.DueAt), "stop": d.StopLatched, "alarm": d.Alarm,
		"block_buy": d.BlockBuy, "block_sell": d.BlockSell, "band_fallback": d.BandFallback, "band_tightened": d.BandTightened, "route_blocked": d.RouteBlocked,
	})
	return detail
}

// EvaluateRisk recomputes the other instruments' gross notional under the
// entity lock. Pending must be read after LockPosition in this transaction.
// Application code supplies trusted quotes, policy, clock and halt status.
func (f *Facts) EvaluateRisk(ctx context.Context, in risk.Input, marks map[string]risk.Mark) (risk.Decision, error) {
	return f.evaluateRisk(ctx, in, marks, nil)
}

func (f *Facts) evaluateRisk(ctx context.Context, in risk.Input, marks map[string]risk.Mark, executable func(risk.Decision) bool) (risk.Decision, error) {
	p, err := f.lockPosition(ctx, in.Position.Key, true)
	if err != nil {
		return risk.Decision{}, err
	}
	return f.evaluateLocked(ctx, in, p, marks, executable)
}

// p must be the just-read database position, never a request projection.
func (f *Facts) evaluateLocked(ctx context.Context, in risk.Input, p risk.Position, marks map[string]risk.Mark, executable func(risk.Decision) bool) (risk.Decision, error) {
	var d risk.Decision
	result, err := f.record(func() (Result, error) {
		if f.profile != "" {
			var managed board.Runtime
			if json.Unmarshal([]byte(f.profile), &managed) != nil || !managed.Active(p.Entity, in.At.UnixMicro()) {
				return Result{}, risk.ErrPolicy
			}
			cfg, _, ok := managed.Control(p.Instrument)
			if !ok {
				return Result{}, risk.ErrPolicy
			}
			in.Config = cfg
		}
		if p.Revision != in.Position.Revision || p.ControlID != in.Position.ControlID || (in.Config.Revision > 0 && in.Config.Revision < p.ConfigRevision) {
			return Result{}, ErrConflict
		}
		gross, used, err := f.portfolio(ctx, p.Key, marks)
		if err != nil {
			return Result{}, err
		}
		in.Position, in.OtherUSD = p, gross
		d, err = risk.Resolve(in, executable)
		if err != nil {
			return Result{}, err
		}
		wake := optionalMicros(d.DueAt)
		if d.Sendable.Sign() != 0 || d.StopLatched && d.Net.Sign() != 0 {
			wake = d.At.UnixMicro()
		}
		return changed(f.q.RecordRiskAction(ctx, db.RecordRiskActionParams{
			Entity: p.Entity, Instrument: p.Instrument, Revision: p.Revision, ConfigRevision: d.ConfigRevision, PreviousControl: p.ControlID,
			Actor: "SYSTEM", AtUs: d.At.UnixMicro(), Reason: d.Reason, Detail: riskEvidence(in, used, d), Stopped: d.StopLatched,
			ExcessUs: optionalMicros(d.ExcessSince), WakeUs: wake, RouteBlocked: d.RouteBlocked,
		}))
	})
	if err != nil {
		return risk.Decision{}, err
	}
	d.ControlID = result.ID
	return d, nil
}

// RestoreRisk needs a previously authorized operator and the exact observed
// stop action. A new position or a second stop requires a fresh approval.
func (f *Facts) RestoreRisk(ctx context.Context, expected risk.Position, actor string, authorized bool, at time.Time) (Result, error) {
	return f.record(func() (Result, error) {
		if !authorized || !identifier.MatchString(actor) || expected.ControlID <= 0 || at.UnixMicro() <= 0 || at.Nanosecond()%1000 != 0 {
			return Result{}, ErrInvalid
		}
		p, err := f.lockPosition(ctx, expected.Key, true)
		if err != nil {
			return Result{}, err
		}
		if !p.Stopped || expected.ControlID != p.ControlID || expected.Revision != p.Revision {
			return Result{}, ErrConflict
		}
		detail, _ := json.Marshal(map[string]int64{"prior_control": p.ControlID})
		return changed(f.q.RecordRiskAction(ctx, db.RecordRiskActionParams{
			Entity: p.Entity, Instrument: p.Instrument, Revision: p.Revision, PreviousControl: p.ControlID, Actor: actor,
			ConfigRevision: p.ConfigRevision, RouteBlocked: p.RouteBlocked,
			AtUs: at.UnixMicro(), Reason: "STOP_RESTORED", Detail: detail, ExcessUs: optionalMicros(p.ExcessSince), WakeUs: at.UnixMicro(),
		}))
	})
}

type RiskWake struct {
	risk.Key
	At time.Time
}

// DueRisk is a keyset sweep over durable due points. A wake is only a hint.
// It gives one desk's positions. The hedger of the institutions has to skip a
// conversion, but an institutional instrument that it does not know still
// arrives, and stops it.
// Concurrent sweepers must lock again and re-evaluate before reserving.
func (s *Store) DueRisk(ctx context.Context, entity string, desk risk.Desk, through time.Time, after RiskWake, limit int32) ([]RiskWake, error) {
	if !identifier.MatchString(entity) || !desk.Valid() || through.UnixMicro() <= 0 || limit < 1 || limit > 1000 ||
		(after != (RiskWake{}) && (!after.Valid() || after.Entity != entity || after.At.UnixMicro() <= 0)) {
		return nil, ErrInvalid
	}
	var page []RiskWake
	err := s.WithinFacts(ctx, func(f *Facts) error {
		rows, err := f.q.RiskDue(ctx, db.RiskDueParams{Entity: entity, Conversion: desk == risk.ConversionDesk, ThroughUs: through.UnixMicro(), AfterUs: optionalMicros(after.At), AfterInstrument: after.Instrument, MaxRows: limit})
		if err != nil {
			return err
		}
		for _, r := range rows {
			page = append(page, RiskWake{Key: risk.Key{Entity: entity, Instrument: r.Instrument}, At: time.UnixMicro(r.WakeUs).UTC()})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return page, nil
}

type RiskCheck struct {
	Stored, Rebuilt risk.Position
	Matches         bool
}

// RebuildRisk replays only immutable movement evidence, in commit order.
// Operational controls are not accounting balances and are compared separately.
func (s *Store) RebuildRisk(ctx context.Context, k risk.Key) (RiskCheck, error) {
	var check RiskCheck
	err := s.WithinFacts(ctx, func(f *Facts) error {
		p, err := f.LockPosition(ctx, k)
		if err != nil {
			return err
		}
		rows, err := f.q.RiskMovements(ctx, db.RiskMovementsParams{EntityID: k.Entity, Instrument: k.Instrument})
		if err != nil {
			return err
		}
		rebuilt := risk.Position{Key: k}
		for _, r := range rows {
			q, e1 := amount.ParseSigned(r.LQuantity, amount.MaxScale)
			v, e2 := amount.ParseSigned(r.LCounterValue, amount.MaxScale)
			if e1 != nil || e2 != nil || r.Revision != rebuilt.Revision+1 {
				return ErrInvalid
			}
			m := risk.Movement{Quantity: q, Value: v, At: time.UnixMicro(r.ConfirmedUs).UTC()}
			if r.WindowRevision > 0 {
				m.Window = risk.Window{Key: k, Revision: r.WindowRevision, LongWait: time.Duration(r.LongUs) * time.Microsecond, ShortWait: time.Duration(r.ShortUs) * time.Microsecond}
			}
			rebuilt, err = rebuilt.Apply(r.EventID, m)
			if err != nil {
				return err
			}
		}
		check = RiskCheck{Stored: p, Rebuilt: rebuilt, Matches: rebuilt.Revision > 0 && p.Revision == rebuilt.Revision && p.Net == rebuilt.Net && p.Average == rebuilt.Average &&
			p.OpenCost == rebuilt.OpenCost && p.Realized == rebuilt.Realized && slices.Equal(p.Lots, rebuilt.Lots)}
		return nil
	})
	if err != nil {
		return RiskCheck{}, err
	}
	return check, nil
}
