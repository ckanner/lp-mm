package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// HasOpenProbes includes unresolved orders even when no query is due. It asks what
// TradeAllowed asks before a quote, so hedging and quoting stop together.
func (s *Store) HasOpenProbes(ctx context.Context, scope hedge.Scope) (bool, error) {
	if !scope.Valid() {
		return false, ErrInvalid
	}
	var open bool
	err := s.WithinFacts(ctx, func(f *Facts) error {
		var err error
		open, err = f.q.HasOpenProbes(ctx, db.HasOpenProbesParams{Entity: scope.Entity, Conversion: scope.Desk == risk.ConversionDesk, Accounts: scope.Keys()})
		return err
	})
	return open && err == nil, err
}

// UnsentHedges pages reserved plans lacking a committed send. The caller
// must still re-evaluate each plan, or withdraw the never-sent reservation.
func (s *Store) UnsentHedges(ctx context.Context, scope hedge.Scope, after int64, limit int32) ([]hedge.Unsent, error) {
	if !scope.Valid() || after < 0 || limit < 1 || limit > 1000 {
		return nil, ErrInvalid
	}
	var out []hedge.Unsent
	err := s.WithinFacts(ctx, func(f *Facts) error {
		rows, err := f.q.UnsentHedges(ctx, db.UnsentHedgesParams{Entity: scope.Entity, Accounts: scope.Keys(), AfterID: after, PageSize: limit})
		if err != nil {
			return err
		}
		for _, row := range rows {
			out = append(out, hedge.Unsent{ID: row.ID, Intent: hedge.Intent{Key: risk.Key{Entity: scope.Entity, Instrument: row.Instrument}, Trigger: row.TriggerRef}})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) ClaimProbe(ctx context.Context, scope hedge.Scope, worker string, lease time.Duration) (hedge.Probe, error) {
	var p hedge.Probe
	if !scope.Valid() || !identifier.MatchString(worker) || lease < time.Microsecond || lease%time.Microsecond != 0 {
		return p, ErrInvalid
	}
	err := s.WithinFacts(ctx, func(f *Facts) error {
		x, err := f.q.ClaimProbe(ctx, db.ClaimProbeParams{Entity: scope.Entity, Accounts: scope.Keys(), Worker: worker, Lease: lease.Microseconds()})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		q, e1 := amount.ParsePositive(x.Qty, amount.MaxScale)
		price, e2 := amount.ParsePositive(x.Price, amount.MaxScale)
		p = hedge.Probe{ID: x.ID, OrderID: x.OrderID, Attempt: x.Attempt, Worker: worker,
			Dispatched: time.UnixMicro(x.ClaimedUs).UTC(), Started: time.UnixMicro(x.StartedUs).UTC(), Until: time.UnixMicro(x.LeaseUs).UTC(),
			Intent: hedge.Intent{Key: risk.Key{Entity: scope.Entity, Instrument: x.Instrument}, Trigger: x.TriggerRef},
			Order:  venue.Order{Key: venue.Key{Venue: x.Venue, Account: x.VenueAccount, Pair: x.Instrument, ClientID: x.ClientOrderID}, Side: venue.Side(x.Side), Quantity: q, Limit: price}}
		if e1 != nil || e2 != nil || !validOrder(scope.Entity, p.Order) || !p.Valid() || p.ClientID() != x.ClientOrderID {
			return ErrInvalid
		}
		return nil
	})
	if err != nil {
		return hedge.Probe{}, err
	}
	return p, nil
}

func (s *Store) FinishProbe(ctx context.Context, p hedge.Probe, o hedge.Observation) (hedge.ProbeResult, error) {
	var result hedge.ProbeResult
	r, err := p.Report(o)
	if err != nil {
		return result, ErrInvalid
	}
	err = s.WithinFacts(ctx, func(f *Facts) error {
		var a hedge.Assessment
		if err := f.saveHedgeReport(ctx, r, &a); err != nil {
			return err
		}
		x, err := f.q.FinishProbe(ctx, db.FinishProbeParams{Entity: p.Entity, Worker: p.Worker, OrderID: p.OrderID, ProbeID: p.ID, ReportID: a.Version,
			Reason: string(o.Reason), DelayUs: o.Delay.Microseconds(), Escalated: o.Escalated || a.Review})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrConflict
		}
		result = hedge.ProbeResult{Probe: p, Reason: o.Reason, Assessment: a, Manual: x.Manual, Next: time.UnixMicro(x.NextUs).UTC()}
		return err
	})
	if err != nil {
		return hedge.ProbeResult{}, err
	}
	return result, nil
}
