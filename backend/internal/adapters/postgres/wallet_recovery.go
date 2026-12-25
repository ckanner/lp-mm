package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

const underReview = "PENDING_REVIEW"

func (s *WalletAuth) recovery(ctx context.Context, f *Facts, uid string) (walletauth.Recovery, walletauth.Refusal, error) {
	row, err := f.q.WalletRecovery(ctx, db.WalletRecoveryParams{EntityID: s.entity, Uid: uid, LifeUs: micros(s.rules.Review)})
	if errors.Is(err, pgx.ErrNoRows) {
		return walletauth.Recovery{}, walletauth.ErrMissing, nil
	}
	return walletauth.Recovery{ID: row.RecoveryID, Kind: row.Kind, Status: row.Status, SubmittedAt: moment(row.CreatedAt), DecidedAt: moment(row.DecidedAt)}, granted, err
}

// overdue closes a request that nobody has decided in time.
func (s *WalletAuth) overdue(ctx context.Context, f *Facts, who subject, uid string) error {
	n, err := f.q.EndWalletRecovery(ctx, db.EndWalletRecoveryParams{EntityID: s.entity, Uid: uid, LifeUs: micros(s.rules.Review)})
	if err != nil || n == 0 {
		return err
	}
	return s.log(ctx, f, who, uid, "RECOVERY_REVIEW", "EXPIRED")
}

func (s *WalletAuth) Recovery(ctx context.Context, uid string) (walletauth.Recovery, error) {
	var out walletauth.Recovery
	err := s.decide(ctx, "read recovery", func(f *Facts) (refusal walletauth.Refusal, err error) {
		out, refusal, err = s.recovery(ctx, f, uid)
		return refusal, err
	})
	return out, err
}

// Recover changes nothing but its own request. Everything else waits for the
// two people who review it.
func (s *WalletAuth) Recover(ctx context.Context, from walletauth.Origin, c walletauth.Challenge, in walletauth.Request) (walletauth.Recovery, error) {
	var out walletauth.Recovery
	const kind = "RECOVERY_REQUEST"
	who := s.about(from, c.Email)
	err := s.decide(ctx, "recover", func(f *Facts) (walletauth.Refusal, error) {
		refusal, err := s.hold(ctx, f, who, c, kind)
		if err != nil || refusal != granted {
			return refusal, err
		}
		if err = s.overdue(ctx, f, who, c.UID); err != nil {
			return granted, err
		}
		last, _, err := s.recovery(ctx, f, c.UID)
		if err != nil {
			return granted, err
		}
		if last.Status == underReview {
			return walletauth.ErrConflict, s.log(ctx, f, who, c.UID, kind, "ALREADY_OPEN")
		}
		next := db.AddWalletRecoveryParams{EntityID: s.entity, RecoveryID: in.ID, Uid: c.UID, Kind: in.Kind, IdentityRevision: c.Identity}
		if in.Attachment != "" {
			next.AttachmentID = pgtype.Text{String: in.Attachment, Valid: true}
			_, err = f.q.LockWalletDocument(ctx, db.LockWalletDocumentParams{EntityID: s.entity, Uid: c.UID, AttachmentID: in.Attachment})
			if errors.Is(err, pgx.ErrNoRows) {
				return walletauth.ErrDocument, s.log(ctx, f, who, c.UID, kind, "NO_DOCUMENT")
			}
			if err != nil {
				return granted, err
			}
		}
		used, err := f.q.UseWalletToken(ctx, db.UseWalletTokenParams{TokenHash: in.Token, Uid: c.UID, Purpose: walletauth.Recover.Purpose, IdentityRevision: c.Identity})
		if err != nil {
			return granted, err
		}
		if used == 0 {
			return walletauth.ErrToken, s.log(ctx, f, who, c.UID, kind, "TOKEN_INVALID")
		}
		if in.Fund != nil {
			if next.FundRevision, err = s.funds(ctx, f, c.UID, *in.Fund); err != nil {
				return granted, err
			}
		}
		if err = f.q.AddWalletRecovery(ctx, next); err != nil {
			return granted, err
		}
		if err = s.log(ctx, f, who, c.UID, kind, ""); err != nil {
			return granted, err
		}
		out, refusal, err = s.recovery(ctx, f, c.UID)
		return refusal, err
	})
	return out, err
}

func (s *WalletAuth) Review(ctx context.Context, from walletauth.Origin, in walletauth.Review) (walletauth.Recovery, error) {
	var out walletauth.Recovery
	const kind = "RECOVERY_REVIEW"
	who, by := s.about(from, ports.Secret{}), pgtype.Text{String: in.By, Valid: true}
	err := s.decide(ctx, "review", func(f *Facts) (walletauth.Refusal, error) {
		uid, err := f.q.WalletRecoveryOwner(ctx, db.WalletRecoveryOwnerParams{EntityID: s.entity, RecoveryID: in.ID})
		if err != nil {
			return granted, err
		}
		if uid == "" {
			return walletauth.ErrMissing, nil
		}
		user, err := f.q.LockWalletUser(ctx, db.LockWalletUserParams{EntityID: s.entity, Uid: uid})
		if err != nil {
			return granted, err
		}
		if err = s.overdue(ctx, f, who, uid); err != nil {
			return granted, err
		}
		row, err := f.q.ReadWalletRecovery(ctx, db.ReadWalletRecoveryParams{EntityID: s.entity, RecoveryID: in.ID})
		if err != nil {
			return granted, err
		}
		if row.Status != underReview {
			return walletauth.ErrConflict, nil
		}
		switch decided := (db.DecideWalletRecoveryParams{EntityID: s.entity, RecoveryID: in.ID, Reviewer: by, Reason: in.Reason, Status: "APPROVED"}); {
		case !in.Approve:
			decided.Status = "REJECTED"
			if err = f.q.DecideWalletRecovery(ctx, decided); err == nil {
				err = s.log(ctx, f, who, uid, kind, "REJECTED")
			}
		case user.Status != "ACTIVE" || user.IdentityRevision != row.IdentityRevision:
			return walletauth.ErrConflict, nil
		case row.ReviewedBy == in.By:
			return walletauth.ErrForbidden, nil
		case !row.Checked:
			return walletauth.ErrDocument, nil
		case row.ReviewedBy == "":
			if err = f.q.ReviewWalletRecovery(ctx, db.ReviewWalletRecoveryParams{EntityID: s.entity, RecoveryID: in.ID, Reviewer: by, Reason: in.Reason}); err == nil {
				err = s.log(ctx, f, who, uid, kind, "")
			}
		default:
			if err = f.q.DecideWalletRecovery(ctx, decided); err == nil {
				err = s.release(ctx, f, who, uid, row)
			}
		}
		if err != nil {
			return granted, err
		}
		var refusal walletauth.Refusal
		out, refusal, err = s.recovery(ctx, f, uid)
		return refusal, err
	})
	return out, err
}

// release does what the customer has asked for, after the second approval.
func (s *WalletAuth) release(ctx context.Context, f *Facts, who subject, uid string, row db.ReadWalletRecoveryRow) error {
	if row.Kind == walletauth.LostTotp {
		if err := f.q.RetireWalletFactor(ctx, db.RetireWalletFactorParams{EntityID: s.entity, Uid: uid}); err != nil {
			return err
		}
	}
	if _, err := f.q.MoveWalletUser(ctx, db.MoveWalletUserParams{EntityID: s.entity, Uid: uid, FundRevision: row.FundRevision}); err != nil {
		return err
	}
	const kind = "RECOVERY"
	if err := s.calm(ctx, f, uid, kind); err != nil {
		return err
	}
	return s.log(ctx, f, who, uid, kind, "")
}
