package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

// Append a new version only if the actor was editing the current one. The
// primary key arbitrates concurrent editors that saw the same committed row.
func appended(expected, rows int64, err error) (Result, error) {
	if err != nil {
		return Result{}, err
	}
	if rows != 1 {
		return Result{}, ErrConflict
	}
	return Result{ID: expected + 1}, nil
}
func validRevision(expected int64, actor string) bool {
	return expected >= 0 && expected < math.MaxInt64 && identifier.MatchString(actor)
}

func (f *Facts) PutInstrument(ctx context.Context, k catalog.Key, p catalog.Product, expected int64, actor string) (Result, error) {
	return f.record(func() (Result, error) {
		if !validRevision(expected, actor) || p.Validate(k) != nil {
			return Result{}, ErrInvalid
		}
		// Product contains only strings, booleans, bounded integers and windows.
		payload, _ := json.Marshal(p)
		n, err := f.q.AppendInstrument(ctx, db.AppendInstrumentParams{Entity: k.Entity, Institution: k.Institution, Symbol: k.Pair, Expected: expected, Actor: actor, Payload: payload})
		return appended(expected, n, err)
	})
}

func (f *Facts) SetFiat(ctx context.Context, entity, code string, enabled bool, expected int64, actor string) (Result, error) {
	return f.record(func() (Result, error) {
		if _, err := amount.FiatScale(code); err != nil || !catalog.ValidSubject(entity) || !validRevision(expected, actor) {
			return Result{}, ErrInvalid
		}
		n, err := f.q.AppendFiat(ctx, db.AppendFiatParams{Entity: entity, Currency: code, Enabled: enabled, Expected: expected, Actor: actor})
		return appended(expected, n, err)
	})
}

// ResolveProduct reads the current institutional entitlement, entity-wide fiat
// switch and authoritative time in a single statement on the primary.
func (s *Store) ResolveProduct(ctx context.Context, k catalog.Key, m catalog.Observation) (catalog.Plan, error) {
	var plan catalog.Plan
	err := s.WithinFacts(ctx, func(f *Facts) error {
		row, err := f.q.CurrentInstrument(ctx, db.CurrentInstrumentParams{Entity: k.Entity, Institution: k.Institution, Symbol: k.Pair})
		if errors.Is(err, pgx.ErrNoRows) {
			return catalog.ErrDisabled
		}
		if err != nil {
			return err
		}
		v := catalog.Version{Key: k, Revision: row.Revision, FiatRevision: row.FiatRevision, FiatEnabled: row.FiatEnabled}
		reader := json.NewDecoder(bytes.NewReader(row.Definition))
		reader.DisallowUnknownFields()
		if err = reader.Decode(&v.Product); err != nil {
			return errors.Join(ErrInvalid, err)
		}
		plan, err = v.Resolve(time.UnixMicro(row.DbTime), m)
		return err
	})
	if err != nil {
		return catalog.Plan{}, err
	}
	return plan, nil
}
