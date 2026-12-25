package postgres

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// Submit implements kyc.Store. It holds the user, so the draft, its documents and
// the versions stay as they are until the end. The answer to a request that was
// accepted before is made of what never changes.
func (s *WalletAuth) Submit(ctx context.Context, who kyc.Customer, in kyc.Request, judge func(kyc.Record) (kyc.Version, error)) (kyc.Standing, error) {
	var out kyc.Standing
	var wrong error
	first := false
	err := s.conclude(ctx, "submit application", &first, func(f *Facts) (walletauth.Refusal, error) {
		out, wrong, first = kyc.Standing{}, nil, false
		user, err := f.q.LockWalletUser(ctx, db.LockWalletUserParams{EntityID: s.entity, Uid: who.UID})
		if err != nil {
			return granted, err
		}
		if user.Status != "ACTIVE" || user.IdentityRevision != who.Revision {
			return walletauth.ErrUnauthenticated, nil
		}
		row, err := f.q.KycSubmission(ctx, db.KycSubmissionParams{EntityID: s.entity, Uid: who.UID, ClientSubmissionID: in.Key})
		if err == nil {
			if row.ApplicationID != in.ID || row.DraftRevision != in.Revision {
				return walletauth.ErrConflict, nil
			}
			out = kyc.Standing{ID: row.ApplicationID, Type: row.ApplicantType, Status: kyc.Submitted, Version: row.Version, SubmittedAt: moment(row.SubmittedAt)}
			return granted, nil
		}
		if first = errors.Is(err, pgx.ErrNoRows); !first {
			return granted, err
		}
		if !user.Verified {
			return walletauth.ErrUnverified, nil
		}
		busy, err := f.q.KycUnderWay(ctx, db.KycUnderWayParams{EntityID: s.entity, Uid: who.UID})
		if err != nil || busy {
			return walletauth.ErrConflict, err
		}
		draft, err := f.q.KycDraft(ctx, db.KycDraftParams{EntityID: s.entity, Uid: who.UID})
		if errors.Is(err, pgx.ErrNoRows) || err == nil && draft.ApplicationID != in.ID {
			return walletauth.ErrMissing, nil
		}
		if err != nil {
			return granted, err
		}
		if draft.Revision != in.Revision {
			return walletauth.Refusal{Code: kyc.Stale}, nil
		}
		record, err := s.stored(ctx, f, who.UID, draft)
		if err != nil {
			return granted, err
		}
		version, refused := judge(record)
		if refused != nil {
			wrong = refused
			return granted, nil
		}
		out, err = s.addVersion(ctx, f, who.UID, in.Key, record, version)
		return granted, err
	})
	if err == nil {
		err = wrong
	}
	if err != nil {
		return kyc.Standing{}, err
	}
	return out, nil
}

// addVersion writes the parts in the order in which they refer to each other.
func (s *WalletAuth) addVersion(ctx context.Context, f *Facts, uid, key string, from kyc.Record, v kyc.Version) (kyc.Standing, error) {
	last, err := f.q.KycStanding(ctx, db.KycStandingParams{EntityID: s.entity, Uid: uid})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return kyc.Standing{}, err
	}
	number, vault := last.Version+1, s.vault.kyc
	at, err := f.q.AddKycApplication(ctx, db.AddKycApplicationParams{EntityID: s.entity, ApplicationID: from.ID, Version: number, Uid: uid, ApplicantType: from.Type, SchemaVersion: from.Schema,
		ClientSubmissionID: key, ContentHmac: kycDigest(vault.keys[s.vault.current].digest, s.entity, uid, from.ID, number, v.Digest), KeyVersion: s.vault.current, DraftRevision: from.Revision,
		PayloadCipher: vault.seal(kycVersionPlace(s.entity, uid, from.ID, number, from.Type, from.Schema), v.Content), OwnerCount: int32(len(v.Owners)), AttachmentCount: int32(len(v.Papers))})
	if err != nil {
		return kyc.Standing{}, err
	}
	for _, o := range v.Owners {
		place := kycOwnerPlace(s.entity, uid, from.ID, number, o.ID, o.Principal, o.Percent, o.Controls)
		if err = f.q.AddKycOwner(ctx, db.AddKycOwnerParams{EntityID: s.entity, ApplicationID: from.ID, Version: number, OwnerID: o.ID, DetailsCipher: vault.seal(place, o.Content), KeyVersion: s.vault.current,
			Principal: o.Principal, Percent: o.Percent, Controls: o.Controls}); err != nil {
			return kyc.Standing{}, err
		}
	}
	if err = f.q.BindKycPapers(ctx, db.BindKycPapersParams{EntityID: s.entity, ApplicationID: from.ID, Version: number, Uid: uid, Attachments: v.Papers}); err != nil {
		return kyc.Standing{}, err
	}
	return kyc.Standing{ID: from.ID, Type: from.Type, Status: kyc.Submitted, Version: number, SubmittedAt: moment(at)},
		f.q.AddKycSubmitted(ctx, db.AddKycSubmittedParams{EntityID: s.entity, ApplicationID: from.ID, Version: number, Uid: uid})
}

// Standing implements kyc.Store. The status is read before its history, which
// then has at least as much to tell.
func (s *WalletAuth) Standing(ctx context.Context, uid string) (out kyc.Standing, err error) {
	err = s.decide(ctx, "read progress", func(f *Facts) (walletauth.Refusal, error) {
		row, err := f.q.KycStanding(ctx, db.KycStandingParams{EntityID: s.entity, Uid: uid})
		if errors.Is(err, pgx.ErrNoRows) {
			out = kyc.Standing{Status: kyc.Unsubmitted}
			return granted, nil
		}
		if err != nil {
			return granted, err
		}
		busy, err := f.q.KycUnderWay(ctx, db.KycUnderWayParams{EntityID: s.entity, Uid: uid})
		if err != nil {
			return granted, err
		}
		reviews, err := f.q.KycReviews(ctx, db.KycReviewsParams{EntityID: s.entity, ApplicationID: row.ApplicationID, Version: row.Version})
		out = kyc.Standing{Again: !busy, ID: row.ApplicationID, Type: row.ApplicantType, Status: row.Status, Version: row.Version, SubmittedAt: moment(row.SubmittedAt), Reached: map[string]time.Time{}}
		for _, r := range reviews {
			if _, before := out.Reached[r.ToStatus]; !before {
				out.Reached[r.ToStatus] = moment(r.CreatedAt)
			}
			if r.ToStatus == row.Status && strings.HasPrefix(r.ToStatus, "REJECTED_") {
				out.Reason = r.CustomerReason
			}
		}
		return granted, err
	})
	return out, err
}
