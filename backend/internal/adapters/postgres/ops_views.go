package postgres

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// What somebody opens the data of a customer for. The server says so.
const (
	viewReview   = "INITIAL_REVIEW"
	viewAgain    = "RECHECK"
	viewRecovery = "RECOVERY_REVIEW"
)

func (d reviewDesk) preview() string {
	if d.Preview {
		return ops.PreviewReady
	}
	return ops.PreviewUnavailable
}

func viewPurpose(status string) string {
	if status == kyc.Submitted {
		return viewReview
	}
	return viewAgain
}

// viewFields shows one section of the form in full. The record of it, the receipt
// and the answer stand or fall together.
func (f *Facts) viewFields(ctx context.Context, s ops.Operator, d reviewDesk, c ops.FieldView) (ops.FieldLook, error) {
	var out *ops.FieldDisclosure
	receipt, err := f.look(ctx, s, c.Valid(), c.Intent(s.Entity), func(ctx context.Context) (ops.Audit, error) {
		at, err := f.walletApplication(ctx, s.Entity, d, c.ApplicationID, c.At())
		if err != nil {
			return ops.Audit{}, err
		}
		out = &ops.FieldDisclosure{Section: c.Section, OwnerID: c.OwnerID}
		if c.Section == kyc.SectionNotes && c.OwnerID == "" {
			out.Fields, err = f.walletNotes(ctx, s.Entity, d, at)
		} else {
			out.Fields, err = at.section(c.OwnerID, c.Section)
		}
		if err == nil && len(out.Fields) == 0 { // No such section, or no such owner.
			err = opMissing()
		}
		if err != nil {
			return ops.Audit{}, err
		}
		if err = f.limited(ctx, s, d, func() error {
			viewed, err := f.q.AddFieldView(ctx, db.AddFieldViewParams{Entity: s.Entity, ApplicationID: c.ApplicationID, Version: c.At(), OwnerID: c.OwnerID, Section: c.Section, Viewer: s.Actor, Purpose: viewPurpose(at.Status), RequestID: c.OperationID, Reference: c.Reference})
			out.ExpiresAt = opStamp(viewed + ops.ViewTime.Microseconds())
			return err
		}); err != nil {
			return ops.Audit{}, err
		}
		return ops.Audit{ResourceID: c.ApplicationID, NewValue: strings.TrimSpace(c.Section + " " + c.OwnerID), Version: c.Version}, nil
	})
	if err != nil {
		return ops.FieldLook{}, err
	}
	return ops.FieldLook{Receipt: receipt, Disclosure: out}, nil
}

func (at dossier) section(owner, section string) ([]ops.PlainField, error) {
	if at.content != ops.ContentShown {
		return nil, opError(kyc.Unopened)
	}
	fields := at.fields
	if owner != "" {
		fields = nil
		if i := slices.IndexFunc(at.owners, func(o ops.WalletOwner) bool { return o.OwnerID == owner }); i >= 0 {
			fields = at.owners[i].Fields
		}
	}
	var out []ops.PlainField
	for _, x := range fields {
		if x.Section == section {
			out = append(out, ops.PlainField{Field: x.Field, Value: at.plain[owner][x.Field]})
		}
	}
	return out, nil
}

// walletNotes opens what the staff has written about this version, by the event or
// the review that it belongs to. One that does not open is not left out quietly.
func (f *Facts) walletNotes(ctx context.Context, entity string, d reviewDesk, at dossier) (out []ops.PlainField, err error) {
	if d.keys == nil {
		return nil, opError(kyc.Unopened)
	}
	add := func(name string, version int32, place, sealed []byte) {
		if sealed == nil {
			return
		}
		text, e := d.keys.unseal(version, place, sealed)
		if e != nil {
			err = opError(kyc.Unopened)
		}
		out = append(out, ops.PlainField{Field: name, Value: string(text)})
	}
	notes, e := f.q.WalletNotes(ctx, db.WalletNotesParams{Entity: entity, ApplicationID: at.id, Version: at.Version})
	if e != nil {
		return nil, e
	}
	for _, n := range notes {
		add("EVENT:"+opNumber(n.Revision), n.NoteKeyVersion, kycNotePlace(entity, at.Uid, db.KycNoteKeysRow(n)), n.NoteCipher)
	}
	reasons, e := f.q.WalletReasons(ctx, db.WalletReasonsParams{Entity: entity, ApplicationID: at.id, Version: at.Version})
	if e != nil {
		return nil, e
	}
	for _, r := range reasons {
		add("REVIEW:"+r.ReviewID+":REASON", r.ReasonKeyVersion, kycReasonPlace(entity, at.Uid, db.KycPairKeysRow(r)), r.ReasonCipher)
		add("REVIEW:"+r.ReviewID+":DECISION", r.DecisionKeyVersion, kycDecisionPlace(entity, at.Uid, db.KycPairKeysRow(r)), r.DecisionCipher)
	}
	return out, err
}

// viewPaper hands out the key of a document, for one page of it. Nobody has seen
// that page before PaperShown.
func (f *Facts) viewPaper(ctx context.Context, s ops.Operator, d reviewDesk, c ops.PaperView) (ops.PaperLook, error) {
	var out ops.PaperLook
	var err error
	out.Receipt, err = f.look(ctx, s, c.Valid(), c.Intent(s.Entity), func(ctx context.Context) (ops.Audit, error) {
		view := db.AddPaperViewParams{Entity: s.Entity, AttachmentID: c.AttachmentID, ApplicationID: c.ApplicationID, Version: c.At(), RecoveryID: c.RecoveryID, Viewer: s.Actor, RequestID: c.OperationID, Reference: c.Reference, Page: int32(c.Number())}
		if err := f.viewed(ctx, &view); err != nil {
			return ops.Audit{}, err
		}
		if !d.Preview {
			return ops.Audit{}, opError(kyc.NoPreview)
		}
		if d.keys == nil {
			return ops.Audit{}, opError(kyc.Unopened)
		}
		row, err := f.q.WalletPaper(ctx, db.WalletPaperParams{Entity: s.Entity, Uid: view.Uid, AttachmentID: c.AttachmentID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ops.Audit{}, opError(ops.RecoveryUnchecked)
		}
		if err != nil {
			return ops.Audit{}, err
		}
		key, err := d.keys.unseal(row.DekKeyVersion, kycDocumentPlace(s.Entity, row.Uid, row.AttachmentID, row.Slot, row.OwnerID, row.MediaType, row.SizeBytes, row.ContentSha256, row.ObjectKey), row.DekCipher)
		if err != nil {
			return ops.Audit{}, opError(kyc.Unopened)
		}
		if err = f.limited(ctx, s, d, func() (err error) {
			out.View, err = f.q.AddPaperView(ctx, view)
			return err
		}); err != nil {
			return ops.Audit{}, err
		}
		out.Paper = &kyc.Held{UID: row.Uid, Paper: paper(row.AttachmentID, row.Slot, row.OwnerID, row.MediaType, row.SizeBytes, row.ContentSha256),
			Sealed: kyc.Sealed{Object: row.ObjectKey, Key: ports.NewSecret(string(key))}}
		a := ops.Audit{ResourceID: c.ApplicationID, NewValue: ops.PageOf(c.AttachmentID, c.Number()), Version: c.Version}
		if c.RecoveryID != "" {
			a.ResourceID = c.RecoveryID
		}
		return a, nil
	})
	if err != nil {
		return ops.PaperLook{}, err
	}
	return out, nil
}

// viewed completes the record: whose document this is and what it is opened for.
// One that does not belong to what was named does not exist.
func (f *Facts) viewed(ctx context.Context, view *db.AddPaperViewParams) error {
	if view.RecoveryID == "" {
		at, err := f.q.WalletVersion(ctx, db.WalletVersionParams{Entity: view.Entity, ApplicationID: view.ApplicationID, Version: view.Version, AttachmentID: view.AttachmentID})
		if err != nil {
			return err
		}
		if !at.Bound {
			return opMissing()
		}
		view.Uid, view.Purpose = at.Uid, viewPurpose(at.Status)
		return nil
	}
	at, err := f.recoveryCase(ctx, view.Entity, view.RecoveryID)
	if err != nil {
		return err
	}
	switch {
	case at.AttachmentID == "" || at.AttachmentID != view.AttachmentID && !slices.Contains(at.Papers, view.AttachmentID):
		return opMissing()
	case at.Progress != underReview:
		return opError(kyc.Conflict)
	case at.AttachmentID != view.AttachmentID:
		view.ApplicationID, view.Version = at.ApplicationID, at.Version
	}
	view.Uid, view.Purpose = at.Uid, viewRecovery
	return nil
}

// look is what both have in common. A number that was used before gets its receipt
// again and nothing else.
func (f *Facts) look(ctx context.Context, s ops.Operator, valid bool, intent ops.WalletIntent, open func(context.Context) (ops.Audit, error)) (ops.Receipt, error) {
	if !s.ReviewsCustomers() {
		return ops.Receipt{}, opForbidden()
	}
	if !valid {
		return ops.Receipt{}, opInvalid()
	}
	return f.WriteOperations(ctx, s, preparedCommand{protectedIntent: intent, apply: func(ctx context.Context) (opResult, error) {
		a, err := open(ctx)
		a.Section, a.Kind = "wallet", intent.Action()
		return opResult{Receipt: ops.Receipt{Audit: &a}}, err
	}})
}

// limited records a look, and takes it back where it is one too many.
func (f *Facts) limited(ctx context.Context, s ops.Operator, d reviewDesk, add func() error) error {
	if err := f.q.HoldViewer(ctx, db.HoldViewerParams{Entity: s.Entity, Viewer: s.Actor}); err != nil {
		return err
	}
	if err := add(); err != nil {
		return err
	}
	sum, err := f.q.WalletViews(ctx, db.WalletViewsParams{Entity: s.Entity, Viewer: s.Actor})
	if err == nil && d.Views.Exceeded(sum.Hour, sum.Day) {
		err = opError(kyc.ManyViews)
	}
	return err
}

// unseen gives those of the documents that this person has not seen in full.
func (f *Facts) unseen(ctx context.Context, s ops.Operator, of db.UnseenPapersParams) ([]string, error) {
	of.Entity, of.Viewer = s.Entity, s.Actor
	left, err := f.q.UnseenPapers(ctx, of)
	return append([]string{}, left...), err
}

func (f *Facts) unseenOf(ctx context.Context, s ops.Operator, at dossier, papers []db.WalletPapersRow) ([]string, error) {
	of := db.UnseenPapersParams{Uid: at.Uid, ApplicationID: at.id, Version: at.Version, Papers: []string{}}
	for _, p := range papers {
		of.Papers = append(of.Papers, p.AttachmentID)
	}
	return f.unseen(ctx, s, of)
}

// PaperShown records that a page was drawn and how many there are, before anybody
// gets it.
func (s *Store) PaperShown(ctx context.Context, entity string, view int64, pages int) error {
	return s.WithinFacts(ctx, func(f *Facts) error {
		rows, err := f.q.PaperShown(ctx, db.PaperShownParams{Entity: entity, ViewID: view, Pages: int32(pages)})
		if err == nil && rows != 1 {
			err = opError(walletauth.ErrConflict.Code)
		}
		return err
	})
}
