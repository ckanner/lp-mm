package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

const underReview = "PENDING_REVIEW"

func (s *WalletAuth) recovery(ctx context.Context, f *Facts, uid string) (walletauth.Recovery, walletauth.Refusal, error) {
	row, err := f.q.WalletRecovery(ctx, db.WalletRecoveryParams{EntityID: s.entity, Uid: uid, LifeUs: micros(s.rules.Review)})
	if errors.Is(err, pgx.ErrNoRows) {
		return walletauth.Recovery{}, walletauth.ErrMissing, nil
	}
	return walletauth.Recovery{ID: row.RecoveryID, Kind: row.Kind, Status: row.Status, SubmittedAt: moment(row.CreatedAt), DecidedAt: moment(row.DecidedAt)}, granted, err
}

// recoveryReview is what the log of the customer calls the work of the staff.
const recoveryReview = "RECOVERY_REVIEW"

// overdue closes a request that nobody has decided in time, and says whether
// there was one.
func overdue(ctx context.Context, f *Facts, entity string, who subject, uid string, life time.Duration) (bool, error) {
	n, err := f.q.EndWalletRecovery(ctx, db.EndWalletRecoveryParams{EntityID: entity, Uid: uid, LifeUs: micros(life)})
	if err != nil || n == 0 {
		return false, err
	}
	return true, remember(ctx, f, entity, who, uid, recoveryReview, "EXPIRED")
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
		if _, err = overdue(ctx, f, s.entity, who, c.UID, s.rules.Review); err != nil {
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
