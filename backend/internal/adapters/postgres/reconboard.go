package postgres

import (
	"context"
	"encoding/json"
	"errors"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/reconboard"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

func boardAccess(s ops.Operator) bool {
	return s.Valid() && s.EntityWide() && s.Has(board.Read)
}

// The cut lock also serializes different re-runs against the same external
// bank observation. Read the statement in a new READ COMMITTED snapshot.
func (f *Facts) board(ctx context.Context, entity string, id int64, lock, external bool) (board.Page, int64, error) {
	if id <= 0 {
		return board.Page{}, 0, opInvalid()
	}
	if lock {
		if _, e := f.q.LockReconBoard(ctx, db.LockReconBoardParams{EntityID: entity, ID: id}); e != nil {
			return board.Page{}, 0, boardErr(e)
		}
	}
	raw, e := f.q.ReadReconBoard(ctx, db.ReadReconBoardParams{EntityID: entity, ID: id})
	if e != nil {
		return board.Page{}, 0, boardErr(e)
	}
	var frame board.Frame
	if json.Unmarshal(raw, &frame) != nil {
		return board.Page{}, 0, ErrInvalid
	}
	// Only an authorized GET can add navigation. Never import a route from
	// the statement or include it in a correction command or receipt.
	if external {
		if orders, fills := frame.OrderKeys(); len(orders) != 0 {
			origins, err := f.q.ReconOrderSources(ctx, db.ReconOrderSourcesParams{Entity: entity, Orders: orders, Fills: fills})
			if err != nil {
				return board.Page{}, 0, err
			}
			if json.Unmarshal(origins, &frame.OrderSources) != nil || frame.OrderSources == nil {
				return board.Page{}, 0, ErrInvalid
			}
		}
	}
	p, e := frame.Build(entity, id)
	if e != nil {
		return board.Page{}, 0, ErrInvalid
	}
	return p, frame.Report.Cut.ID, nil
}
func boardErr(e error) error {
	if errors.Is(e, pgx.ErrNoRows) {
		return opMissing()
	}
	return e
}
func (f *Facts) ReadReconBoard(ctx context.Context, s ops.Operator, q board.Query) (board.Page, error) {
	if !boardAccess(s) {
		return board.Page{}, opForbidden()
	}
	page, _, e := f.board(ctx, s.Entity, board.RunID(q.Batch), false, s.Has("EXTERNAL_READ"))
	if e != nil {
		return board.Page{}, e
	}
	v, e := page.Select(q, s.Actor, s.Revision)
	if e != nil {
		return board.Page{}, opInvalid()
	}
	return v, nil
}

// Import only from an authenticated scope registry. No browser route exposes
// this operation. A signed declaration applies only to its exact day and zone.
func (f *Facts) TrustReconScope(ctx context.Context, x board.SignedScope) (Result, error) {
	return f.record(func() (Result, error) {
		if !x.Valid() {
			return Result{}, ErrInvalid
		}
		if x.Limits == nil {
			x.Limits = []board.Tolerance{}
		}
		limits, _ := json.Marshal(x.Limits)
		a := db.SaveBoardScopeParams{Entity: x.Entity, Zone: x.Zone, Day: x.Day, Verifier: x.Verifier, Proof: x.Proof, NoBanks: x.NoBanks, Limits: limits}
		id, e := f.q.SaveBoardScope(ctx, a)
		if errors.Is(e, pgx.ErrNoRows) {
			return replay(f.q.MatchBoardScope(ctx, db.MatchBoardScopeParams(a)))
		}
		return Result{ID: id}, e
	})
}

// A trusted statement correction binds the exact source, field, difference
// and observation version, so a textual note cannot close a missing balance.
func (f *Facts) TrustReconCorrection(ctx context.Context, x board.Correction) (Result, error) {
	return f.record(func() (Result, error) {
		id := board.RunID(x.Batch)
		page, _, e := f.board(ctx, x.Entity, id, true, false)
		if e != nil {
			return Result{}, e
		}
		line, ok := page.Issue(x.FindingID)
		if !ok || !x.Matches(line) {
			return Result{}, ErrInvalid
		}
		a := db.SaveReconCorrectionParams{EntityID: x.Entity, RunID: id, FindingKey: line.ID, Revision: opID(line.Version, ""), Proof: x.Proof, Verifier: x.Verifier, Binding: line.Binding()}
		key, e := f.q.SaveReconCorrection(ctx, a)
		if errors.Is(e, pgx.ErrNoRows) {
			return replay(f.q.MatchReconCorrection(ctx, db.MatchReconCorrectionParams(a)))
		}
		return Result{ID: key}, e
	})
}

// ApplyReconBoard is called after the shared operations command has claimed
// the organization-wide operation ID. The receipt and audit commit together.
func (f *Facts) ApplyReconBoard(ctx context.Context, s ops.Operator, c board.Prepared) (board.Result, error) {
	var out board.Result
	_, err := f.record(func() (Result, error) {
		if !boardAccess(s) || c.Entity() != s.Entity || !s.CanWrite(c.Action()) {
			return Result{}, opForbidden()
		}
		if c.Journal() > 0 {
			if _, e := f.q.LockBoardJournal(ctx, db.LockBoardJournalParams{EntityID: s.Entity, ID: c.Journal()}); e != nil {
				if errors.Is(e, pgx.ErrNoRows) {
					return Result{}, opError("EVIDENCE_MISMATCH")
				}
				return Result{}, e
			}
		}
		p, cut, e := f.board(ctx, s.Entity, c.Run(), true, false)
		if e != nil {
			return Result{}, e
		}
		var id int64
		switch x := c.Command().(type) {
		case board.BankEntry:
			l, ok := p.Bank(x.Account, x.Asset)
			if !ok || p.AsOf != x.AsOf || p.Day != x.Day {
				return Result{}, opError("EVIDENCE_MISMATCH")
			}
			if l.Version != x.ExpectedVersion {
				return Result{}, opVersion(opID(l.Version, ""))
			}
			next := c.Expected() + 1
			id, e = f.q.SaveBankObservation(ctx, db.SaveBankObservationParams{EntityID: s.Entity, CutID: cut, AccountKey: x.Account,
				Currency: x.Asset, Revision: next, Raw: x.Amount, Proof: x.Proof, Actor: s.Actor, Reason: c.Reason(), OperationID: c.CommandID()})
			out = board.Result{Global: true, Section: "reconciliations", ResourceID: l.ID, AccountKey: l.Account, Version: opNumber(next), Currency: l.Asset, OldValue: l.Observed, NewValue: x.Amount}
		case board.Verification:
			l, ok := p.Issue(x.FindingID)
			if !ok {
				return Result{}, opError("EVIDENCE_MISMATCH")
			}
			if l.Version != x.ExpectedVersion {
				return Result{}, opVersion(opID(l.Version, ""))
			}
			a := db.SaveReconExplanationParams{Frozen: l.IsFrozenBalance(), Entity: s.Entity, Batch: c.Run(), Finding: l.ID, Revision: c.Expected(), Proof: x.Proof, Actor: s.Actor,
				Reason: c.Reason(), Operation: c.CommandID(), Binding: l.Binding(), Asset: l.Asset, Journal: c.Journal()}
			if c.Journal() > 0 {
				if l.Layer != board.External || l.Difference == nil || a.Frozen {
					return Result{}, opError("EVIDENCE_MISMATCH")
				}
				a.Account, a.Delta = l.Reference, *l.Difference
				if l.Code == board.Bank {
					a.Account = l.Account
				}
			}
			id, e = f.q.SaveReconExplanation(ctx, a)
			out = board.Result{Global: true, Section: "reconciliations", ResourceID: l.ID, Version: l.Version, Currency: l.Asset, OldValue: "OPEN", NewValue: "VERIFIED"}
		}
		if errors.Is(e, pgx.ErrNoRows) {
			return Result{}, opError("EVIDENCE_MISMATCH")
		}
		return Result{ID: id}, e
	})
	if err != nil {
		return board.Result{}, err
	}
	return out, nil
}
