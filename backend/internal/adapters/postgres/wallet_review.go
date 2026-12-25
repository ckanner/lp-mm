package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Sources of an event. The customer writes the first one himself.
const (
	byOperator = "OPERATOR"
	byVendor   = "KYC_VENDOR"
	bySystem   = "SYSTEM"
)

// application is one version while its row is locked.
type application struct {
	db.LockKycApplicationRow
	id      string
	version int64
}

func (s *WalletAuth) application(ctx context.Context, f *Facts, id string, version int64) (application, error) {
	row, err := f.q.LockKycApplication(ctx, db.LockKycApplicationParams{EntityID: s.entity, ApplicationID: id, Version: version})
	return application{row, id, version}, err
}

// advance writes the next state of the version together with its event, and keeps
// the application up to date for the next move.
func (s *WalletAuth) advance(ctx context.Context, f *Facts, at *application, to db.MoveKycApplicationParams, e db.AddKycReviewParams) (time.Time, error) {
	to.EntityID, to.ApplicationID, to.Version = s.entity, at.id, at.version
	if err := f.q.MoveKycApplication(ctx, to); err != nil {
		return time.Time{}, err
	}
	e.EntityID, e.ApplicationID, e.Version, e.Revision, e.FromStatus, e.ToStatus = s.entity, at.id, at.version, at.Revision+1, at.Status, to.Status
	when, err := f.q.AddKycReview(ctx, e)
	at.Status, at.Revision = to.Status, e.Revision
	return moment(when), err
}

func (s *WalletAuth) notePlace(uid string, e db.AddKycReviewParams) []byte {
	return kycNotePlace(s.entity, uid, db.KycNoteKeysRow{ApplicationID: e.ApplicationID, Version: e.Version, Revision: e.Revision, Actor: e.Actor, Source: e.Source, FromStatus: e.FromStatus, ToStatus: e.ToStatus,
		ReasonCode: e.ReasonCode, CustomerReason: e.CustomerReason, RequestID: e.RequestID, Reference: e.Reference})
}

func refuse(code string) walletauth.Refusal { return walletauth.Refusal{Code: code} }

// ReviewApplication carries out what a member of the staff has decided. Everything that
// belongs to the decision commits together. The caller has checked who it is.
func (s *WalletAuth) ReviewApplication(ctx context.Context, in kyc.Order) (out kyc.Verdict, err error) {
	if err = in.Check(); err != nil {
		return out, err
	}
	first := false
	err = s.conclude(ctx, "review application", &first, func(f *Facts) (walletauth.Refusal, error) {
		out, first = kyc.Verdict{}, false
		if err := s.guard(ctx, f, in.ID, in.Version); err != nil {
			return granted, err
		}
		at, err := s.application(ctx, f, in.ID, in.Version)
		if errors.Is(err, pgx.ErrNoRows) {
			return walletauth.ErrMissing, nil
		}
		if err != nil {
			return granted, err
		}
		// Asked under the lock, so that the same order cannot overtake itself.
		old, err := f.q.KycReviewRequest(ctx, db.KycReviewRequestParams{EntityID: s.entity, RequestID: in.RequestID})
		if err == nil {
			same, err := s.sameOrder(in, old)
			if err != nil || !same {
				return walletauth.ErrConflict, err
			}
			out = kyc.Verdict{Status: old.ToStatus, Revision: old.Revision, At: moment(old.CreatedAt)}
			return granted, nil
		}
		if first = errors.Is(err, pgx.ErrNoRows); !first {
			return granted, err
		}
		if at.Revision != in.Revision {
			return refuse(kyc.Stale), nil
		}
		to := in.Action.From(at.Status)
		if to == "" || in.Action == kyc.Release && (!at.RefusalFinal || at.Released) {
			return walletauth.ErrConflict, nil
		}
		if refused, err := s.reviewed(ctx, f, at, in.Action, to); refused != granted || err != nil {
			return refused, err
		}
		change := db.MoveKycApplicationParams{Status: to}
		if in.Action == kyc.Release {
			change.RefusalFinal, change.ReleasedBy, change.ReleaseReference = true, pgtype.Text{String: in.By, Valid: true}, pgtype.Text{String: in.Reference, Valid: true}
		}
		event := db.AddKycReviewParams{ApplicationID: at.id, Version: at.version, Revision: at.Revision + 1, Actor: in.By, Source: byOperator, FromStatus: at.Status, ToStatus: to,
			ReasonCode: in.Code, CustomerReason: in.Reason, RequestID: in.RequestID, Reference: in.Reference}
		if in.Note != "" {
			event.NoteCipher, event.KeyVersion = s.vault.kyc.seal(s.notePlace(at.Uid, event), []byte(in.Note)), s.vault.current
		}
		when, err := s.advance(ctx, f, &at, change, event)
		if refused, ok := errors.AsType[*pgconn.PgError](err); ok && refused.ConstraintName == "kyc_review_request" {
			return granted, withdrawn{walletauth.ErrConflict} // Taken meanwhile, for another application.
		}
		out = kyc.Verdict{Status: at.Status, Revision: at.Revision, At: when}
		if err == nil && in.Action == kyc.Close {
			err = f.q.CloseChannelLookup(ctx, db.CloseChannelLookupParams{EntityID: s.entity, Kind: string(ports.EventDecision), Reference: kycRequest(at.id, at.version)})
		}
		return granted, err
	})
	if err != nil {
		return kyc.Verdict{}, err
	}
	return out, nil
}

// reviewed changes what else a decision is about: the request to the provider or
// the account of the customer.
func (s *WalletAuth) reviewed(ctx context.Context, f *Facts, at application, action kyc.Action, to string) (walletauth.Refusal, error) {
	switch {
	case action == kyc.Approve:
		// Nobody has to be there who sends it. It waits until somebody is.
		return granted, f.q.AddKycStep(ctx, db.AddKycStepParams{EntityID: s.entity, ApplicationID: at.id, Version: at.version, RequestID: kycRequest(at.id, at.version)})
	case to == kyc.Suspended || action == kyc.Resume:
		if action == kyc.Resume {
			if disputed, err := f.q.KycDisputed(ctx, db.KycDisputedParams{EntityID: s.entity, Uid: at.Uid}); err != nil || disputed {
				return refuse(kyc.Disputed), err
			}
		}
		n, err := f.q.SetWalletAccountStatus(ctx, db.SetWalletAccountStatusParams{EntityID: s.entity, Uid: at.Uid, Status: to})
		if err == nil && n != 1 {
			err = ErrInvalid // An open account without one contradicts itself.
		}
		return granted, err
	case action == kyc.Close:
		open, err := f.q.KycStepsOpen(ctx, db.KycStepsOpenParams{EntityID: s.entity, ApplicationID: at.id, Version: at.version})
		if err != nil || open {
			return refuse(kyc.RequestOpen), err
		}
		bank, err := f.q.KycBankOpen(ctx, db.KycBankOpenParams{EntityID: s.entity, Uid: at.Uid})
		if err != nil || bank && at.Purpose == "OPENING" {
			return refuse(kyc.BankOpen), err
		}
	case action == kyc.Retry:
		step, err := s.step(ctx, f, at.id, at.version)
		if err != nil {
			return granted, err
		}
		if step.ErrorCode == kyc.Lost {
			return refuse(kyc.Lost), nil
		}
		if step.Status != "FAILED" || step.ErrorCode == kyc.Divergent {
			return walletauth.ErrConflict, nil
		}
		return granted, f.q.ResendKycStep(ctx, db.ResendKycStepParams{EntityID: s.entity, ApplicationID: at.id, Version: at.version, Forgiven: step.Attempts})
	}
	return granted, nil
}

// sameOrder compares an order with what its number has decided. The note does
// not open without its key, and then nobody can tell.
func (s *WalletAuth) sameOrder(in kyc.Order, old db.KycReviewRequestRow) (bool, error) {
	note := ""
	if old.NoteCipher != nil {
		text, err := s.vault.kyc.unseal(old.NoteKeyVersion, s.notePlace(old.Uid, db.AddKycReviewParams{ApplicationID: old.ApplicationID, Version: old.Version, Revision: old.Revision, Actor: old.Actor, Source: byOperator,
			FromStatus: old.FromStatus, ToStatus: old.ToStatus, ReasonCode: old.ReasonCode, CustomerReason: old.CustomerReason, RequestID: in.RequestID, Reference: old.Reference}), old.NoteCipher)
		if err != nil {
			return false, err
		}
		note = string(text)
	}
	was := kyc.Order{RequestID: in.RequestID, By: old.Actor, Reference: old.Reference, ID: old.ApplicationID, Version: old.Version, Revision: old.Revision - 1, Action: in.Action,
		Code: old.ReasonCode, Reason: old.CustomerReason, Note: note}
	return was == in && in.Action.From(old.FromStatus) == old.ToStatus, nil
}

func (s *WalletAuth) step(ctx context.Context, f *Facts, id string, version int64) (db.LockKycStepRow, error) {
	return f.q.LockKycStep(ctx, db.LockKycStepParams{EntityID: s.entity, ApplicationID: id, Version: version})
}
