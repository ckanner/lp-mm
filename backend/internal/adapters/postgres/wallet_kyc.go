package postgres

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// Draft implements kyc.Store.
func (s *WalletAuth) Draft(ctx context.Context, uid string) (out kyc.Record, err error) {
	err = s.decide(ctx, "read draft", func(f *Facts) (walletauth.Refusal, error) {
		row, err := f.q.KycDraft(ctx, db.KycDraftParams{EntityID: s.entity, Uid: uid})
		if errors.Is(err, pgx.ErrNoRows) {
			return walletauth.ErrMissing, nil
		}
		if err == nil {
			out, err = s.stored(ctx, f, uid, row)
		}
		return granted, err
	})
	return out, err
}

func (s *WalletAuth) stored(ctx context.Context, f *Facts, uid string, row db.KycDraftRow) (kyc.Record, error) {
	content, err := s.vault.kyc.unseal(row.PayloadKeyVersion, kycDraftPlace(s.entity, uid, row.ApplicationID, row.Revision, row.ApplicantType, row.SchemaVersion), row.PayloadCipher)
	if err != nil {
		return kyc.Record{}, err
	}
	papers, err := s.papers(ctx, f, uid)
	return kyc.Record{ID: row.ApplicationID, Type: row.ApplicantType, Revision: row.Revision, Schema: row.SchemaVersion, Content: content, Papers: papers, SavedAt: moment(row.UpdatedAt)}, err
}

// SaveDraft holds the user, as a submission and a change of keys do. The number
// of the application stays the one of its first draft. The change that is stored
// already, to the letter, gives the same answer again.
func (s *WalletAuth) SaveDraft(ctx context.Context, who kyc.Customer, in kyc.Record) (kyc.Record, error) {
	err := s.decide(ctx, "save draft", func(f *Facts) (walletauth.Refusal, error) {
		user, err := f.q.LockWalletUser(ctx, db.LockWalletUserParams{EntityID: s.entity, Uid: who.UID})
		switch {
		case err != nil:
			return granted, err
		case user.Status != "ACTIVE" || user.IdentityRevision != who.Revision:
			return walletauth.ErrUnauthenticated, nil
		case !user.Verified:
			return walletauth.ErrUnverified, nil
		}
		busy, err := f.q.KycUnderWay(ctx, db.KycUnderWayParams{EntityID: s.entity, Uid: who.UID})
		if err != nil || busy {
			return walletauth.ErrConflict, err
		}
		old, err := f.q.KycDraft(ctx, db.KycDraftParams{EntityID: s.entity, Uid: who.UID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return granted, err
		}
		if err == nil && in.Revision == old.Revision {
			last, err := s.stored(ctx, f, who.UID, old)
			if err != nil {
				return granted, err
			}
			if last.Type == in.Type && last.Schema == in.Schema && bytes.Equal(last.Content, in.Content) {
				in = last
				return granted, nil
			}
		}
		if in.Revision != old.Revision+1 {
			return walletauth.Refusal{Code: kyc.Stale}, nil
		}
		if old.Revision > 0 {
			in.ID = old.ApplicationID
		}
		saved, err := f.q.SaveKycDraft(ctx, db.SaveKycDraftParams{EntityID: s.entity, ApplicationID: in.ID, Uid: who.UID, ApplicantType: in.Type, SchemaVersion: in.Schema, Revision: in.Revision,
			PayloadCipher: s.vault.kyc.seal(kycDraftPlace(s.entity, who.UID, in.ID, in.Revision, in.Type, in.Schema), in.Content), PayloadKeyVersion: s.vault.current})
		if err != nil {
			return granted, err
		}
		in.SavedAt = moment(saved)
		in.Papers, err = s.papers(ctx, f, who.UID)
		return granted, err
	})
	return in, err
}

func (s *WalletAuth) papers(ctx context.Context, f *Facts, uid string) ([]kyc.Paper, error) {
	rows, err := f.q.KycPapers(ctx, db.KycPapersParams{EntityID: s.entity, Uid: uid})
	out := make([]kyc.Paper, len(rows))
	for i, r := range rows {
		out[i] = paper(r.AttachmentID, r.Slot, r.OwnerID, r.MediaType, r.SizeBytes, r.ContentSha256)
		out[i].Status, out[i].SentAt = r.ScanStatus, moment(r.CreatedAt)
	}
	return out, err
}

func paper(id, slot, owner, media string, size int32, content []byte) kyc.Paper {
	return kyc.Paper{Document: kyc.Document{Slot: slot, Owner: owner}, ID: id, MediaType: media, SHA256: hex.EncodeToString(content), Size: uint32(size)}
}
