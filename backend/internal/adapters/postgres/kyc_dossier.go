package postgres

import (
	"context"
	"encoding/json"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// ours runs do while a SEND is still the caller's. Nobody else may read what the
// customer has submitted through this channel.
func (c *KycChannel) ours(ctx context.Context, what string, job kyc.Job, do func(*Facts) error) error {
	return c.auth.decide(ctx, what, func(f *Facts) (walletauth.Refusal, error) {
		_, mine, err := c.theirs(ctx, f, job)
		if err != nil || !mine || job.Task != kyc.Send {
			return walletauth.ErrConflict, err
		}
		return granted, do(f)
	})
}

// Dossier implements kyc.Registry. The keys of the documents stay here.
func (c *KycChannel) Dossier(ctx context.Context, job kyc.Job) (kyc.Dossier, error) {
	var row db.KycDossierRow
	var papers []db.KycDossierPapersRow
	s := c.auth
	if err := c.ours(ctx, "read kyc dossier", job, func(f *Facts) (err error) {
		if row, err = f.q.KycDossier(ctx, db.KycDossierParams{EntityID: s.entity, ApplicationID: job.ID, Version: job.Version}); err != nil {
			return err
		}
		papers, err = f.q.KycDossierPapers(ctx, db.KycDossierPapersParams{EntityID: s.entity, ApplicationID: job.ID, Version: job.Version})
		return err
	}); err != nil {
		return kyc.Dossier{}, err
	}
	var out kyc.Dossier
	text, err := s.vault.kyc.unseal(row.PayloadKeyVersion, kycVersionPlace(s.entity, row.Uid, job.ID, job.Version, row.ApplicantType, row.SchemaVersion), row.PayloadCipher)
	if err != nil || json.Unmarshal(text, &out) != nil {
		return kyc.Dossier{}, kyc.ErrSealed
	}
	for _, p := range papers {
		out.Papers = append(out.Papers, paper(p.AttachmentID, p.Slot, p.OwnerID, p.MediaType, p.SizeBytes, p.ContentSha256))
	}
	return out, nil
}

// Open implements kyc.Registry. The record of who has read the document is there
// before its key is.
func (c *KycChannel) Open(ctx context.Context, job kyc.Job, document string) (out kyc.Held, err error) {
	s := c.auth
	err = c.ours(ctx, "open kyc document", job, func(f *Facts) error {
		out = kyc.Held{}
		papers, err := f.q.KycDossierPapers(ctx, db.KycDossierPapersParams{EntityID: s.entity, ApplicationID: job.ID, Version: job.Version})
		if err != nil {
			return err
		}
		for _, p := range papers {
			if p.AttachmentID == document {
				out = s.held(db.NextUncheckedPaperRow(p))
				return f.q.ViewKycPaper(ctx, db.ViewKycPaperParams{EntityID: s.entity, Uid: p.Uid, AttachmentID: document, Viewer: job.Owner, RequestID: job.RequestID})
			}
		}
		return withdrawn{walletauth.ErrMissing}
	})
	if err != nil {
		return kyc.Held{}, err
	}
	return out, nil
}

// MarkKyc keeps the last look at the provider of identity reviews. It works
// without a provider too, and then says that there is none.
func (s *WalletAuth) MarkKyc(ctx context.Context, provider string, at kyc.Health) error {
	return s.decide(ctx, "mark kyc channel", func(f *Facts) (walletauth.Refusal, error) {
		if at.Status == "ONLINE" {
			hidden, err := f.q.KycHidden(ctx, db.KycHiddenParams{EntityID: s.entity, Provider: provider})
			if err != nil {
				return granted, err
			}
			if hidden {
				at = kyc.Health{Status: "DEGRADED", Code: kyc.Hidden}
			}
		}
		return granted, f.q.MarkChannel(ctx, db.MarkChannelParams{EntityID: s.entity, Provider: provider, Channel: "KYC", Status: at.Status, ErrorCode: at.Code})
	})
}
