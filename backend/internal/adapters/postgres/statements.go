package postgres

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

func (f *Facts) AppendStatement(ctx context.Context, raw recon.Page) (Result, error) {
	return f.record(func() (Result, error) {
		p, e := raw.Normalize()
		if e != nil {
			return Result{}, e
		}
		data, _ := json.Marshal(p.Items)
		args := db.AppendStatementParams{EntityID: p.Entity, Venue: p.Venue, VenueAccount: p.Account, Profile: p.Profile, Proof: p.Proof, Actor: p.Actor,
			Seq: p.Sequence, Previous: p.Previous, PageCursor: p.Cursor, Amends: p.Amends, CutID: p.CutID, CutUs: p.CutUS, ObservedUs: p.ObservedUS, Complete: p.Complete, Items: data}
		id, err := f.q.AppendStatement(ctx, args)
		if errors.Is(err, pgx.ErrNoRows) {
			return replay(f.q.MatchStatement(ctx, db.MatchStatementParams(args)))
		}
		return Result{ID: id}, err
	})
}

func (f *Facts) StatementHead(ctx context.Context, entity string, s recon.Source) (recon.StatementStatus, error) {
	if !catalog.ValidSubject(entity) || !recon.ValidRef(s.Venue) || !recon.ValidRef(s.Account) {
		return recon.StatementStatus{}, recon.ErrInvalid
	}
	v, e := f.q.StatementHead(ctx, db.StatementHeadParams{EntityID: entity, Venue: s.Venue, VenueAccount: s.Account})
	if e != nil {
		return recon.StatementStatus{}, e
	}
	return recon.StatementStatus{Source: s, Profile: v.Profile, Proof: v.Proof, Cursor: v.PageCursor, Previous: v.Previous, Amends: v.Amends,
		CutID: v.CutID, CutUS: v.CutUs, Sequence: v.Seq, ObservedUS: v.ObservedUs, Complete: v.Complete}, nil
}
func (f *Facts) ReadStatement(ctx context.Context, x recon.Statement) (recon.Sheet, error) {
	if !x.Valid() {
		return recon.Sheet{}, recon.ErrInvalid
	}
	r, e := f.q.StatementRows(ctx, db.StatementRowsParams{EntityID: x.Entity, Venue: x.Venue, VenueAccount: x.Account, CutID: x.CutID, PageCursor: x.Cursor})
	if e != nil {
		return recon.Sheet{}, e
	}
	s := recon.Sheet{Entity: x.Entity, Source: x.Source, Cursor: x.Cursor, CutUS: r.CutUs}
	// An old cursor can still contain a stale snapshot. Only discard row
	// timestamps after checking every surviving cell, including amendments.
	var items []recon.Item
	if json.Unmarshal(r.Cells, &items) != nil || len(items) == 0 {
		return recon.Sheet{}, ErrInvalid
	}
	s.Rows = make([]recon.Datum, len(items))
	for i, item := range items {
		if !item.MatchesCut(s.CutUS) {
			return recon.Sheet{}, recon.ErrCut
		}
		s.Rows[i] = item.Datum
	}
	return s, nil
}

// A historical review identifies the exact completed cursor for every
// source. Later fee or fill amendments never replace a previous report.
func (f *Facts) ReconcileStatements(ctx context.Context, b recon.Batch) (recon.Report, error) {
	x := recon.Request{Entity: b.Entity, Actor: b.Actor, Reference: b.Reference, Owner: b.Owner, CutID: b.CutID}
	if !x.Valid() || len(b.Statements) == 0 || len(b.Statements) > 256 {
		return recon.Report{}, recon.ErrInvalid
	}
	for _, ref := range b.Statements {
		sheet, e := f.ReadStatement(ctx, recon.Statement{Entity: b.Entity, CutID: b.CutID, Source: ref.Source, Cursor: ref.Cursor})
		if e != nil {
			return recon.Report{}, e
		}
		x.Sheets = append(x.Sheets, sheet)
	}
	return f.RunRecon(ctx, x)
}
