package postgres

import (
	"context"
	"encoding/hex"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
)

// AdmitPaper implements kyc.Store.
func (s *WalletAuth) AdmitPaper(ctx context.Context, who kyc.Customer, in kyc.Paper, terms kyc.Terms) (out kyc.Paper, found bool, err error) {
	err = s.decide(ctx, "admit document", func(f *Facts) (refusal walletauth.Refusal, err error) {
		out, found, refusal, err = s.meets(ctx, f, who, in, terms)
		return refusal, err
	})
	return out, found, err
}

// meets holds the user, as everything does that changes the documents of one.
func (s *WalletAuth) meets(ctx context.Context, f *Facts, who kyc.Customer, in kyc.Paper, terms kyc.Terms) (old kyc.Paper, found bool, _ walletauth.Refusal, _ error) {
	none := func(refusal walletauth.Refusal, err error) (kyc.Paper, bool, walletauth.Refusal, error) {
		return kyc.Paper{}, false, refusal, err
	}
	user, err := f.q.LockWalletUser(ctx, db.LockWalletUserParams{EntityID: s.entity, Uid: who.UID})
	switch {
	case err != nil:
		return none(granted, err)
	case user.Status != "ACTIVE" || user.IdentityRevision != who.Revision:
		return none(walletauth.ErrUnauthenticated, nil)
	}
	// A number belongs to one customer only. The one of somebody else is free here.
	row, err := f.q.KycPaper(ctx, db.KycPaperParams{EntityID: s.entity, Uid: who.UID, AttachmentID: in.ID})
	if err == nil {
		old = paper(in.ID, row.Slot, row.OwnerID, row.MediaType, row.SizeBytes, row.ContentSha256)
		if row.Detached || old != in {
			return none(walletauth.ErrConflict, nil)
		}
		old.Status, old.SentAt = row.ScanStatus, moment(row.CreatedAt)
		return old, true, granted, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return none(granted, err)
	}
	if terms.Fits != nil {
		if refusal, err := s.belongs(ctx, f, who, user.Verified, terms); err != nil || refusal != granted {
			return none(refusal, err)
		}
	}
	free, err := f.q.KycPapersFull(ctx, db.KycPapersFullParams{EntityID: s.entity, Uid: who.UID, Proof: terms.Fits == nil, Others: int32(terms.Most - 1)})
	if errors.Is(err, pgx.ErrNoRows) {
		return none(granted, nil)
	}
	return none(walletauth.Limited(moment(free)), err)
}

// belongs looks for the draft that asks for the document.
func (s *WalletAuth) belongs(ctx context.Context, f *Facts, who kyc.Customer, verified bool, terms kyc.Terms) (walletauth.Refusal, error) {
	if !verified {
		return walletauth.ErrUnverified, nil
	}
	busy, err := f.q.KycUnderWay(ctx, db.KycUnderWayParams{EntityID: s.entity, Uid: who.UID})
	if err != nil || busy {
		return walletauth.ErrConflict, err
	}
	row, err := f.q.KycDraft(ctx, db.KycDraftParams{EntityID: s.entity, Uid: who.UID})
	if errors.Is(err, pgx.ErrNoRows) {
		return walletauth.ErrMissing, nil
	}
	if err != nil {
		return granted, err
	}
	draft, err := s.stored(ctx, f, who.UID, row)
	if err != nil || terms.Fits(draft) {
		return granted, err
	}
	return walletauth.ErrInvalid, nil
}

// AddPaper implements kyc.Store. The clock of the database gives the time.
func (s *WalletAuth) AddPaper(ctx context.Context, who kyc.Customer, in kyc.Paper, terms kyc.Terms, as kyc.Sealed) (out kyc.Paper, err error) {
	err = s.decide(ctx, "add document", func(f *Facts) (walletauth.Refusal, error) {
		old, found, refusal, err := s.meets(ctx, f, who, in, terms)
		if out = old; err != nil || found || refusal != granted {
			return refusal, err
		}
		if err = s.takeBack(ctx, f, who.UID, in.Document); err != nil {
			return granted, err
		}
		content, _ := hex.DecodeString(in.SHA256) // Made by the caller from a digest.
		place := kycDocumentPlace(s.entity, who.UID, in.ID, in.Slot, in.Owner, in.MediaType, int32(in.Size), content, as.Object)
		at, err := f.q.AddKycPaper(ctx, db.AddKycPaperParams{EntityID: s.entity, Uid: who.UID, AttachmentID: in.ID, Slot: in.Slot, OwnerID: pgtype.Text{String: in.Owner, Valid: in.Owner != ""},
			MediaType: in.MediaType, SizeBytes: int32(in.Size), ContentSha256: content, ObjectKey: as.Object, DekCipher: s.vault.kyc.seal(place, []byte(as.Key.Reveal())), DekKeyVersion: s.vault.current})
		out = in
		out.Status, out.SentAt = "QUARANTINED", moment(at)
		return granted, err
	})
	if err != nil {
		return kyc.Paper{}, err
	}
	return out, nil
}

// takeBack ends the use of the current document. It is deleted too, unless it
// was submitted.
func (s *WalletAuth) takeBack(ctx context.Context, f *Facts, uid string, d kyc.Document) error {
	replaced, err := f.q.DetachKycPaper(ctx, db.DetachKycPaperParams{EntityID: s.entity, Uid: uid, Slot: d.Slot, OwnerID: d.Owner})
	for _, id := range replaced {
		err = errors.Join(err, f.q.DeleteKycPaper(ctx, db.DeleteKycPaperParams{EntityID: s.entity, Uid: uid, AttachmentID: id}))
	}
	return err
}

// DropPaper implements kyc.Store. A document that is gone already stays gone. The
// one of a recovery is not of an application, so it is not found here.
func (s *WalletAuth) DropPaper(ctx context.Context, who kyc.Customer, id string) error {
	return s.decide(ctx, "drop document", func(f *Facts) (walletauth.Refusal, error) {
		user, err := f.q.LockWalletUser(ctx, db.LockWalletUserParams{EntityID: s.entity, Uid: who.UID})
		if err != nil {
			return granted, err
		}
		if user.Status != "ACTIVE" || user.IdentityRevision != who.Revision {
			return walletauth.ErrUnauthenticated, nil
		}
		row, err := f.q.KycPaper(ctx, db.KycPaperParams{EntityID: s.entity, Uid: who.UID, AttachmentID: id})
		if errors.Is(err, pgx.ErrNoRows) || err == nil && row.Slot == "recoveryIdentity" {
			return walletauth.ErrMissing, nil
		}
		if err != nil || row.Detached {
			return granted, err
		}
		busy, err := f.q.KycUnderWay(ctx, db.KycUnderWayParams{EntityID: s.entity, Uid: who.UID})
		if err != nil || busy {
			return walletauth.ErrConflict, err
		}
		return granted, s.takeBack(ctx, f, who.UID, kyc.Document{Slot: row.Slot, Owner: row.OwnerID})
	})
}

// held is a document with its key. A key that does not open is left out, and the
// caller reports the document as damaged.
func (s *WalletAuth) held(row db.NextUncheckedPaperRow) kyc.Held {
	place := kycDocumentPlace(s.entity, row.Uid, row.AttachmentID, row.Slot, row.OwnerID, row.MediaType, row.SizeBytes, row.ContentSha256, row.ObjectKey)
	key, _ := s.vault.kyc.unseal(row.DekKeyVersion, place, row.DekCipher)
	return kyc.Held{UID: row.Uid, Paper: paper(row.AttachmentID, row.Slot, row.OwnerID, row.MediaType, row.SizeBytes, row.ContentSha256),
		Sealed: kyc.Sealed{Object: row.ObjectKey, Key: ports.NewSecret(string(key))}}
}

func (s *WalletAuth) nextHeld(ctx context.Context, what string, find func(*Facts) (db.NextUncheckedPaperRow, error)) (out kyc.Held, found bool, err error) {
	err = s.decide(ctx, what, func(f *Facts) (walletauth.Refusal, error) {
		row, err := find(f)
		if errors.Is(err, pgx.ErrNoRows) {
			return granted, nil
		}
		if err == nil {
			out, found = s.held(row), true
		}
		return granted, err
	})
	return out, found, err
}

// NextUnchecked implements kyc.Desk.
func (s *WalletAuth) NextUnchecked(ctx context.Context, after kyc.Held) (kyc.Held, bool, error) {
	return s.nextHeld(ctx, "next unchecked document", func(f *Facts) (db.NextUncheckedPaperRow, error) {
		return f.q.NextUncheckedPaper(ctx, db.NextUncheckedPaperParams{EntityID: s.entity, AfterUid: after.UID, AfterID: after.ID})
	})
}

// NextUseless implements kyc.Desk.
func (s *WalletAuth) NextUseless(ctx context.Context, after kyc.Held) (kyc.Held, bool, error) {
	return s.nextHeld(ctx, "next useless document", func(f *Facts) (db.NextUncheckedPaperRow, error) {
		row, err := f.q.NextUselessPaper(ctx, db.NextUselessPaperParams{EntityID: s.entity, AfterUid: after.UID, AfterID: after.ID})
		return db.NextUncheckedPaperRow(row), err
	})
}

// Decide implements kyc.Desk.
func (s *WalletAuth) Decide(ctx context.Context, h kyc.Held, status, by string) (decided bool, err error) {
	err = s.decide(ctx, "decide document", func(f *Facts) (walletauth.Refusal, error) {
		rows, err := f.q.DecideKycPaper(ctx, db.DecideKycPaperParams{EntityID: s.entity, Uid: h.UID, AttachmentID: h.ID, ScanStatus: status, ScanReport: pgtype.Text{String: by, Valid: true}})
		decided = rows == 1
		return granted, err
	})
	return decided && err == nil, err
}

// RetireProof implements kyc.Desk.
func (s *WalletAuth) RetireProof(ctx context.Context) (found bool, err error) {
	err = s.decide(ctx, "retire proof", func(f *Facts) (walletauth.Refusal, error) {
		found = false
		row, err := f.q.StaleKycProof(ctx, s.entity)
		if errors.Is(err, pgx.ErrNoRows) {
			return granted, nil
		}
		if err == nil {
			_, err = f.q.LockWalletUser(ctx, db.LockWalletUserParams{EntityID: s.entity, Uid: row.Uid})
		}
		if err == nil {
			err = f.q.RetireKycProof(ctx, db.RetireKycProofParams{EntityID: s.entity, Uid: row.Uid, AttachmentID: row.AttachmentID})
		}
		found = err == nil
		return granted, err
	})
	return found && err == nil, err
}

// Purged implements kyc.Desk.
func (s *WalletAuth) Purged(ctx context.Context, h kyc.Held) error {
	return s.decide(ctx, "purge document", func(f *Facts) (walletauth.Refusal, error) {
		return granted, f.q.PurgeKycPaper(ctx, db.PurgeKycPaperParams{EntityID: s.entity, Uid: h.UID, AttachmentID: h.ID})
	})
}

// Needed implements kyc.Desk.
func (s *WalletAuth) Needed(ctx context.Context, area docstore.Area, objects []string) (out []string, err error) {
	if len(objects) == 0 {
		return nil, nil
	}
	err = s.decide(ctx, "needed objects", func(f *Facts) (walletauth.Refusal, error) {
		out, err = f.q.NeededKycObjects(ctx, db.NeededKycObjectsParams{Objects: objects, Clean: area == docstore.Clean})
		return granted, err
	})
	return out, err
}
