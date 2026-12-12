package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// VerifyMovement is an importer, never a browser action. An unposted proof
// remains visible in ops_pending_payments even after an operator attempt rolls
// back. Only reference hashes and the trusted binding metadata are persisted.
func (f *Facts) VerifyMovement(ctx context.Context, request mv.Verification) (Result, error) {
	return f.record(func() (Result, error) {
		v, err := request.Seal()
		if err != nil {
			return Result{}, ErrInvalid
		}
		raw, _ := json.Marshal(v)
		// Consistent order for two-sided import races. Identity of the post is
		// unchanged by the order in which its evidence rows were acquired.
		legs := slices.Clone(v.Legs)
		slices.SortFunc(legs, func(a, b mv.Evidence) int { return strings.Compare(a.Leg.Reference, b.Leg.Reference) })
		var result Result
		for i, l := range legs {
			n, e := f.q.ImportMovement(ctx, db.ImportMovementParams{Entity: v.Entity, Proof: l.Leg.Proof, Verifier: v.Verifier, Physical: v.Key(l), Occurred: l.At().UnixMicro(),
				Body: raw, SourceHash: l.Leg.Reference, Original: l.Physical(), Previous: v.Previous()})
			prior := errors.Is(e, pgx.ErrNoRows)
			if prior {
				n, e = f.q.SameMovementImport(ctx, db.SameMovementImportParams{EntityID: v.Entity, Proof: l.Leg.Proof, Body: raw, PhysicalKey: v.Key(l)})
			}
			if errors.Is(e, pgx.ErrNoRows) || e == nil && i > 0 && result.Replay != prior {
				return Result{}, ErrConflict
			}
			if e != nil {
				return Result{}, e
			}
			result = Result{ID: n, Replay: prior}
		}
		if v.Party != "" {
			category := "BANK"
			if v.Legs[0].Leg.Network != "" {
				category = "VENUE"
			}
			_, err = f.VerifyCash(ctx, VerifiedCash{Entity: v.Entity, Verifier: v.Verifier, AssetClass: category, Counter: v.Legs[0].Counter, Event: v.Cash()})
		}
		return result, err
	})
}

func (f *Facts) movementInput(ctx context.Context, s ops.Operator, p mv.Prepared, commit bool) (mv.Verification, []registry.Movement, error) {
	var v mv.Verification
	cmd := p.Request()
	var ids []string
	for _, leg := range cmd.Legs {
		ids = append(ids, leg.Proof)
	}
	if commit {
		if _, err := f.q.LockMovementProofs(ctx, db.LockMovementProofsParams{Entity: s.Entity, Proofs: ids}); err != nil {
			return v, nil, err
		}
	}
	// This separate statement sees the previous owner's commit after a wait.
	row, err := f.q.MovementProofs(ctx, db.MovementProofsParams{Entity: s.Entity, Proofs: ids})
	if err != nil {
		return v, nil, err
	}
	if json.Unmarshal(row.Body, &v) != nil || v.Verifier == "" || v.Verifier == s.Actor {
		return v, nil, opForbidden()
	}
	legs, err := p.Match(v)
	if err != nil {
		return v, nil, opError("EVIDENCE_MISMATCH")
	}
	if row.Used {
		return v, nil, opError("DUPLICATE_CASH_EVENT")
	}
	return v, legs, nil
}

func (f *Facts) checkMovementRecipients(ctx context.Context, s ops.Operator, legs []registry.Movement) error {
	for _, m := range legs {
		ok, e := f.q.PreviewRegistryLeg(ctx, db.PreviewRegistryLegParams{Entity: s.Entity, Actor: s.Actor, AuthRevision: s.Revision,
			OperationID: m.OperationID, LegID: m.LegID, Direction: m.Direction, OwnerKind: m.OwnerKind, Party: m.Party, Channel: m.Channel, Network: m.Network,
			LedgerKey: m.LedgerKey, Currency: m.Currency, AmountText: m.Amount, ExternalID: m.ExternalID, ExternalRevision: m.ExternalRevision,
			RecipientID: m.RecipientID, RecipientRevision: m.RecipientRevision, Proof: m.Proof, RevealID: m.RevealID,
			SessionRef: registry.SessionRef(s.Entity, m.Session), Occurred: m.At.Format(time.RFC3339Nano)})
		if e != nil {
			return e
		}
		if !ok {
			return opError("EVIDENCE_MISMATCH")
		}
	}
	return nil
}

func (f *Facts) lockMovement(ctx context.Context, s ops.Operator, v mv.Verification, legs []registry.Movement) error {
	if v.Party != "" {
		src, err := f.opSource(ctx, s, v.Legs[0].Leg.Proof, 0)
		if err != nil {
			return err
		}
		if src.Source != v.Cash() || src.Counter != v.Legs[0].Counter || src.Verifier != v.Verifier || src.Evidence != 0 {
			return opError("EVIDENCE_MISMATCH")
		}
	}
	if _, e := f.LockRegistryBatch(ctx, s, legs); e != nil {
		return e
	}
	if v.Party != "" {
		if err := f.lockSettlement(ctx, s.Entity, v.Party); err != nil {
			return err
		}
	}
	_, e := f.q.LockMovementAccounts(ctx, db.LockMovementAccountsParams{Entity: s.Entity, Accounts: v.Accounts(), Party: v.Party, Currency: legs[0].Currency})
	return e
}
func (f *Facts) movementPlan(ctx context.Context, s ops.Operator, p mv.Prepared, commit bool) (mv.Preview, error) {
	if !p.ValidateAccess(s) {
		return mv.Preview{}, opForbidden()
	}
	cmd := p.Request()
	if commit != (cmd.Snapshot != "") {
		return mv.Preview{}, opInvalid()
	}
	if b := cmd.Broker; b != nil {
		at, e := f.q.MovementBroker(ctx, db.MovementBrokerParams{Entity: s.Entity, ExternalID: b.ExternalID, Revision: b.ExternalVersion, Pair: b.Pair})
		if e != nil {
			return mv.Preview{}, e
		}
		return p.BrokerPreview(opStamp(at)), nil
	}
	v, legs, err := f.movementInput(ctx, s, p, commit)
	if err != nil {
		return mv.Preview{}, err
	}
	if commit {
		err = f.lockMovement(ctx, s, v, legs)
	} else {
		err = f.checkMovementRecipients(ctx, s, legs)
	}
	if err != nil {
		return mv.Preview{}, err
	}
	if v.Kind == "TRANSFER" && legs[0].Network == "" {
		ok, e := f.q.MovementBankTarget(ctx, db.MovementBankTargetParams{EntityID: s.Entity, ID: legs[0].RecipientID, ID_2: legs[1].ExternalID})
		if e != nil {
			return mv.Preview{}, e
		}
		if !ok {
			return mv.Preview{}, opError("EVIDENCE_MISMATCH")
		}
	}
	snapshot, e := f.q.MovementAccounts(ctx, db.MovementAccountsParams{Entity: s.Entity, Party: v.Party, Currency: legs[0].Currency, Accounts: v.Accounts()})
	if e != nil {
		return mv.Preview{}, e
	}
	var accounts []mv.Account
	if json.Unmarshal(snapshot.Accounts, &accounts) != nil {
		return mv.Preview{}, ErrInvalid
	}
	preview, e := p.Plan(s, v, accounts, snapshot.Net, opStamp(snapshot.AtUs))
	if e != nil {
		return mv.Preview{}, opError("EVIDENCE_MISMATCH")
	}
	if commit && preview.Snapshot != cmd.Snapshot {
		return mv.Preview{}, opError("VERSION_CONFLICT")
	}
	return preview, nil
}

func (f *Facts) PreviewMovement(ctx context.Context, s ops.Operator, p mv.Prepared) (mv.Preview, error) {
	v, e := f.movementPlan(ctx, s, p, false)
	return v, opPublicError(e)
}
func (f *Facts) postMovement(ctx context.Context, s ops.Operator, c mv.Command, v mv.Preview) (int64, *ops.Journal, error) {
	if c.Party != "" {
		src, e := f.opSource(ctx, s, c.Legs[0].Proof, 0)
		if e != nil {
			return 0, nil, e
		}
		event := src.Source
		event.OperationID, event.Reason = c.OperationID, c.Reason
		r, e := f.opRegister(ctx, s, event)
		if e != nil {
			return 0, nil, e
		}
		return opID(r.Journal.ID, "J-CASH-"), r.Journal, nil
	}
	j := Journal{Entity: s.Entity, Kind: c.Kind, Reference: cashReference("movement", c.OperationID), Purpose: "verified", Actor: s.Actor}
	for _, entry := range v.Entries {
		j.Lines = append(j.Lines, Entry{Account: entry.LedgerKey, Currency: entry.Currency, Side: entry.Side, Amount: strings.TrimPrefix(entry.Amount, "-")})
	}
	r, e := f.Post(ctx, j)
	if r.Replay {
		return 0, nil, opError("DUPLICATE_CASH_EVENT")
	}
	return r.ID, nil, e
}
func (f *Facts) ApplyMovement(ctx context.Context, s ops.Operator, p mv.Prepared) (mv.Result, error) {
	var out mv.Result
	_, err := f.record(func() (Result, error) {
		preview, e := f.movementPlan(ctx, s, p, true)
		if e != nil {
			return Result{}, e
		}
		c := p.Request()
		posted, journal, e := f.postMovement(ctx, s, c, preview)
		if e != nil {
			return Result{}, e
		}
		if e = f.q.SaveMovement(ctx, db.SaveMovementParams{EntityID: s.Entity, OperationID: c.OperationID, Kind: c.Kind, Party: c.Party, JournalID: posted, Memo: c.Memo}); e != nil {
			return Result{}, e
		}
		for _, leg := range c.Legs {
			if e = f.q.SaveMovementLeg(ctx, db.SaveMovementLegParams{EntityID: s.Entity, OperationID: c.OperationID, LegID: leg.LegID, Proof: leg.Proof}); e != nil {
				return Result{}, e
			}
		}
		asset := c.Legs[0].Currency
		for _, line := range preview.Entries {
			if line.Currency != asset {
				asset = ""
			}
		}
		out = mv.Result{Party: c.Party, Global: c.Party == "", Journal: journal, Current: mv.Current{JournalID: opCashID(posted), Kind: c.Kind, Status: "POSTED"},
			Audit: ops.Audit{Section: "cash", Kind: "CASH_REGISTER", Version: "1", ResourceID: c.OperationID, Currency: asset, OldValue: "UNPOSTED", NewValue: "POSTED"}}
		if c.Party != "" {
			out.AccountKey = c.Legs[0].LedgerKey
		}
		return Result{ID: posted}, nil
	})
	return out, opPublicError(err)
}
