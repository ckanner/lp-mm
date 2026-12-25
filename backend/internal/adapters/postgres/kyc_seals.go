package postgres

import (
	"context"
	"crypto/hmac"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// kycPlace is the row and column that a sealed text belongs to, together with
// the plain columns beside it. Moved to another customer or version, or with one
// of those columns changed, the text does not open any more.
func kycPlace(table, column string, parts ...any) []byte {
	names := []string{table, column}
	for _, part := range parts {
		names = append(names, fmt.Sprint(part))
	}
	return []byte(ports.Canonical(names...).Reveal())
}

func kycDraftPlace(entity, uid, application string, revision int64, applicant string, schema int32) []byte {
	return kycPlace("kyc_drafts", "payload", entity, uid, application, revision, applicant, schema)
}

func kycVersionPlace(entity, uid, application string, version int64, applicant string, schema int32) []byte {
	return kycPlace("kyc_applications", "payload", entity, uid, application, version, applicant, schema)
}

func kycOwnerPlace(entity, uid, application string, version int64, owner string, principal bool, percent string, controls bool) []byte {
	return kycPlace("kyc_beneficial_owners", "details", entity, uid, application, version, owner, principal, percent, controls)
}

func kycDocumentPlace(entity, uid, attachment, slot, owner, media string, size int32, content []byte, object string) []byte {
	return kycPlace("kyc_attachments", "dek", entity, uid, attachment, slot, owner, media, size, hex.EncodeToString(content), object)
}

func kycNotePlace(entity, uid string, e db.KycNoteKeysRow) []byte {
	return kycPlace("kyc_review_events", "note", entity, uid, e.ApplicationID, e.Version, e.Revision, e.Actor, e.Source, e.FromStatus, e.ToStatus, e.ReasonCode, e.CustomerReason, e.RequestID, e.Reference)
}

// The two texts of a review by two people. What the second one says belongs to
// what was asked as well.
func kycReasonPlace(entity, uid string, p db.KycPairKeysRow) []byte {
	return kycPlace("kyc_paired_reviews", "reason", entity, uid, p.ReviewID, p.ApplicationID, p.Version, p.Kind, p.Revision, p.ProposedBy, p.ReasonCode, p.Reference)
}

func kycDecisionPlace(entity, uid string, p db.KycPairKeysRow) []byte {
	return kycPlace("kyc_paired_reviews", "decision", entity, uid, p.ReviewID, p.ApplicationID, p.Version, p.Kind, p.Revision, p.ProposedBy, p.ReasonCode, p.Reference, p.Status, p.DecidedBy, p.DecisionRequest, p.DecisionCode, p.DecisionReference)
}

// kycContent is what a submitted version seals beside the answers. The digest of
// the content lies in the text itself, so that another key can sign it again.
type kycContent struct {
	Digest string `json:"digest"`
}

func kycDigest(key []byte, entity, uid, application string, version int64, digest string) []byte {
	return keyed(key, "kyc_applications", entity, uid, application, fmt.Sprint(version), digest)
}

// again opens a text and seals it with the current key, for the same place. What has
// that key already stays as it is: the rest of its row may be older.
func (v *Vault) again(version int32, place, sealed []byte) (text, next []byte, ok bool) {
	text, err := v.unseal(version, place, sealed)
	if err != nil {
		return nil, nil, false
	}
	if version >= v.current {
		return text, sealed, true
	}
	return text, v.seal(place, text), true
}

// rekeyKYC moves everything that is sealed for one customer. A row that does not
// open stays as it is, and is counted as left at the end.
func (s *WalletAuth) rekeyKYC(ctx context.Context, f *Facts, after string) (string, []int64, error) {
	uid, err := f.q.NextWalletKycKey(ctx, db.NextWalletKycKeyParams{EntityID: s.entity, After: after, KeyVersion: s.vault.current})
	if err != nil {
		return after, nil, err
	}
	who := db.KycDraftKeysParams{EntityID: s.entity, Uid: uid, KeyVersion: s.vault.current}
	tables := []func(context.Context, *db.Queries, db.KycDraftKeysParams) (int64, error){s.rekeyDrafts, s.rekeyApplications, s.rekeyOwners, s.rekeyPairs, s.rekeyNotes, s.rekeyDocuments}
	moved := make([]int64, len(tables))
	for i, table := range tables {
		if moved[i], err = table(ctx, f.q, who); err != nil {
			return after, nil, err
		}
	}
	return uid, moved, nil
}

// resealed counts the rows that were written again.
func resealed[R any](rows []R, err error, write func(R) (bool, error)) (moved int64, _ error) {
	for _, r := range rows {
		done, err := write(r)
		if err != nil {
			return moved, err
		}
		if done {
			moved++
		}
	}
	return moved, err
}

func (s *WalletAuth) rekeyDrafts(ctx context.Context, q *db.Queries, who db.KycDraftKeysParams) (int64, error) {
	rows, err := q.KycDraftKeys(ctx, who)
	return resealed(rows, err, func(r db.KycDraftKeysRow) (bool, error) {
		_, next, ok := s.vault.kyc.again(r.PayloadKeyVersion, kycDraftPlace(who.EntityID, who.Uid, r.ApplicationID, r.Revision, r.ApplicantType, r.SchemaVersion), r.PayloadCipher)
		if !ok {
			return false, nil
		}
		return true, q.RekeyKycDraft(ctx, db.RekeyKycDraftParams{EntityID: who.EntityID, ApplicationID: r.ApplicationID, KeyVersion: who.KeyVersion, PayloadCipher: next})
	})
}

func (s *WalletAuth) rekeyApplications(ctx context.Context, q *db.Queries, who db.KycDraftKeysParams) (int64, error) {
	rows, err := q.KycApplicationKeys(ctx, db.KycApplicationKeysParams(who))
	return resealed(rows, err, func(r db.KycApplicationKeysRow) (bool, error) {
		place := kycVersionPlace(who.EntityID, who.Uid, r.ApplicationID, r.Version, r.ApplicantType, r.SchemaVersion)
		text, next, ok := s.vault.kyc.again(r.PayloadKeyVersion, place, r.PayloadCipher)
		var content kycContent
		old, missing := s.vault.kyc.key(r.ContentHmacKeyVersion)
		if !ok || missing != nil || json.Unmarshal(text, &content) != nil ||
			!hmac.Equal(kycDigest(old.digest, who.EntityID, who.Uid, r.ApplicationID, r.Version, content.Digest), r.ContentHmac) {
			return false, nil
		}
		return true, q.RekeyKycApplication(ctx, db.RekeyKycApplicationParams{EntityID: who.EntityID, ApplicationID: r.ApplicationID, Version: r.Version, KeyVersion: who.KeyVersion, PayloadCipher: next,
			ContentHmac: kycDigest(s.vault.kyc.keys[who.KeyVersion].digest, who.EntityID, who.Uid, r.ApplicationID, r.Version, content.Digest)})
	})
}

func (s *WalletAuth) rekeyOwners(ctx context.Context, q *db.Queries, who db.KycDraftKeysParams) (int64, error) {
	rows, err := q.KycOwnerKeys(ctx, db.KycOwnerKeysParams(who))
	return resealed(rows, err, func(r db.KycOwnerKeysRow) (bool, error) {
		place := kycOwnerPlace(who.EntityID, who.Uid, r.ApplicationID, r.Version, r.OwnerID, r.Principal, r.Percent, r.Controls)
		_, next, ok := s.vault.kyc.again(r.DetailsKeyVersion, place, r.DetailsCipher)
		if !ok {
			return false, nil
		}
		return true, q.RekeyKycOwner(ctx, db.RekeyKycOwnerParams{EntityID: who.EntityID, ApplicationID: r.ApplicationID, Version: r.Version, OwnerID: r.OwnerID, KeyVersion: who.KeyVersion, DetailsCipher: next})
	})
}

// Either text may have been written under the current key already.
func (s *WalletAuth) rekeyPairs(ctx context.Context, q *db.Queries, who db.KycDraftKeysParams) (int64, error) {
	rows, err := q.KycPairKeys(ctx, db.KycPairKeysParams(who))
	return resealed(rows, err, func(r db.KycPairKeysRow) (bool, error) {
		to, ok := db.RekeyKycPairParams{EntityID: who.EntityID, ReviewID: r.ReviewID, KeyVersion: who.KeyVersion}, true
		if r.ReasonKeyVersion < who.KeyVersion {
			_, to.ReasonCipher, ok = s.kyc.again(r.ReasonKeyVersion, kycReasonPlace(who.EntityID, who.Uid, r), r.ReasonCipher)
		}
		if ok && r.DecisionCipher != nil && r.DecisionKeyVersion < who.KeyVersion {
			_, to.DecisionCipher, ok = s.kyc.again(r.DecisionKeyVersion, kycDecisionPlace(who.EntityID, who.Uid, r), r.DecisionCipher)
		}
		if !ok {
			return false, nil
		}
		return true, q.RekeyKycPair(ctx, to)
	})
}

func (s *WalletAuth) rekeyNotes(ctx context.Context, q *db.Queries, who db.KycDraftKeysParams) (int64, error) {
	rows, err := q.KycNoteKeys(ctx, db.KycNoteKeysParams(who))
	return resealed(rows, err, func(r db.KycNoteKeysRow) (bool, error) {
		_, next, ok := s.vault.kyc.again(r.NoteKeyVersion, kycNotePlace(who.EntityID, who.Uid, r), r.NoteCipher)
		if !ok {
			return false, nil
		}
		return true, q.RekeyKycNote(ctx, db.RekeyKycNoteParams{EventID: r.EventID, KeyVersion: who.KeyVersion, NoteCipher: next})
	})
}

// Only the key of a document is sealed again. The object in the store stays.
func (s *WalletAuth) rekeyDocuments(ctx context.Context, q *db.Queries, who db.KycDraftKeysParams) (int64, error) {
	rows, err := q.KycDocumentKeys(ctx, db.KycDocumentKeysParams(who))
	return resealed(rows, err, func(r db.KycDocumentKeysRow) (bool, error) {
		place := kycDocumentPlace(who.EntityID, who.Uid, r.AttachmentID, r.Slot, r.OwnerID, r.MediaType, r.SizeBytes, r.ContentSha256, r.ObjectKey)
		_, next, ok := s.vault.kyc.again(r.DekKeyVersion, place, r.DekCipher)
		if !ok {
			return false, nil
		}
		return true, q.RekeyKycDocument(ctx, db.RekeyKycDocumentParams{EntityID: who.EntityID, Uid: who.Uid, AttachmentID: r.AttachmentID, KeyVersion: who.KeyVersion, DekCipher: next})
	})
}
