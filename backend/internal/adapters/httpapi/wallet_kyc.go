package httpapi

import (
	"context"
	"strconv"

	"github.com/cloudwego/hertz/pkg/app"
	"google.golang.org/protobuf/proto"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	auth "github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/wallet"
	routes "github.com/ckanner/lp-mm/backend/internal/gen/walletroutes"
)

// Applications are the use cases of kyc.Service.
type Applications interface {
	ReadDraft(context.Context, kyc.Customer) (kyc.Draft, error)
	SaveDraft(context.Context, kyc.Customer, kyc.Change) (kyc.Draft, error)
	// Expects judges an upload without its body.
	Expects(kyc.Customer, kyc.Upload) error
	Upload(context.Context, kyc.Customer, kyc.Upload) (kyc.Paper, error)
	DropPaper(ctx context.Context, who kyc.Customer, id string) error
}

const (
	readDraftRoute = routes.ReadKycDraftMethod + " " + routes.ReadKycDraftPath
	saveDraftRoute = routes.SaveKycDraftMethod + " " + routes.SaveKycDraftPath
)

func applicant(who auth.Session) kyc.Customer {
	return kyc.Customer{UID: who.UID, Revision: who.Revision, Verified: who.Verified}
}

func (w Wallet) readDraft(ctx context.Context, _ *app.RequestContext, _ auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	return drafted(w.Applications.ReadDraft(ctx, applicant(who)))
}

func (w Wallet) saveDraft(ctx context.Context, c *app.RequestContext, _ auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	var in wallet.KycDraftRequest
	if err := w.decode(c, &in); err != nil {
		return nil, err
	}
	// The contract has checked the revision. A version that does not fit is none.
	base, err := strconv.ParseInt(in.BaseRevision, 10, 64)
	if err != nil {
		return nil, auth.ErrInvalid
	}
	form := kyc.Form{Type: in.ApplicantType, Fields: in.Fields}
	for _, o := range in.Owners {
		form.Owners = append(form.Owners, kyc.Owner{ID: o.OwnerId, Fields: o.Fields})
	}
	return drafted(w.Applications.SaveDraft(ctx, applicant(who), kyc.Change{Base: base, Schema: int32(min(in.SchemaVersion, 1<<31-1)), Form: form}))
}

func drafted(d kyc.Draft, err error) (proto.Message, error) {
	if err != nil {
		return nil, err
	}
	out := &wallet.KycDraft{ApplicationId: d.ID, Revision: strconv.FormatInt(d.Revision, 10), ApplicantType: d.Form.Type, SchemaVersion: uint32(d.Schema), Fields: d.Form.Fields, SavedAt: instant(d.SavedAt)}
	for _, o := range d.Form.Owners {
		out.Owners = append(out.Owners, &wallet.KycOwner{OwnerId: o.ID, Fields: o.Fields})
	}
	for _, p := range d.Papers {
		out.Attachments = append(out.Attachments, attachment(p))
	}
	return out, nil
}

func attachment(p kyc.Paper) *wallet.KycAttachment {
	return &wallet.KycAttachment{AttachmentId: p.ID, Slot: p.Slot, OwnerId: p.Owner, MediaType: p.MediaType, Size: p.Size, Sha256: p.SHA256,
		ScanStatus: p.Status, UploadedAt: instant(p.SentAt)}
}
