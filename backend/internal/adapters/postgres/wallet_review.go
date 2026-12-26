package postgres

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Sources of an event. The customer writes the first one himself.
const (
	byOperator = "OPERATOR"
	byVendor   = "KYC_VENDOR"
	bySystem   = "SYSTEM"
)

// kycDesk is where the staff decide. It has the keys of the documents and of
// nothing else, so another process than the wallet can have one as well.
type kycDesk struct {
	entity string
	kyc    *Vault
}

// application is one version while its row is locked.
type application struct {
	db.LockKycApplicationRow
	id      string
	version int64
}

func (d kycDesk) application(ctx context.Context, f *Facts, id string, version int64) (application, error) {
	row, err := f.q.LockKycApplication(ctx, db.LockKycApplicationParams{EntityID: d.entity, ApplicationID: id, Version: version})
	return application{row, id, version}, err
}

// advance writes the next state of the version together with its event, and keeps
// the application up to date for the next move.
func (d kycDesk) advance(ctx context.Context, f *Facts, at *application, to db.MoveKycApplicationParams, e db.AddKycReviewParams) (time.Time, error) {
	to.EntityID, to.ApplicationID, to.Version = d.entity, at.id, at.version
	if err := f.q.MoveKycApplication(ctx, to); err != nil {
		return time.Time{}, err
	}
	e.EntityID, e.ApplicationID, e.Version, e.Revision, e.FromStatus, e.ToStatus = d.entity, at.id, at.version, at.Revision+1, at.Status, to.Status
	when, err := f.q.AddKycReview(ctx, e)
	at.Status, at.Revision = to.Status, e.Revision
	return moment(when), err
}

func (d kycDesk) notePlace(uid string, e db.AddKycReviewParams) []byte {
	return kycNotePlace(d.entity, uid, db.KycNoteKeysRow{ApplicationID: e.ApplicationID, Version: e.Version, Revision: e.Revision, Actor: e.Actor, Source: e.Source, FromStatus: e.FromStatus, ToStatus: e.ToStatus,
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
	err = s.conclude(ctx, "review application", &first, func(f *Facts) (refused walletauth.Refusal, err error) {
		out, first, refused, err = s.review(ctx, f, in)
		return refused, err
	})
	if err != nil {
		return kyc.Verdict{}, err
	}
	return out, nil
}

// ownNumbers are the rules that a number breaks which another request has used meanwhile.
var ownNumbers = []string{"kyc_review_request", "kyc_paired_reviews_pkey", "kyc_pair_request"}

// once turns such a refusal of the database into an answer.
func once(err error) error {
	if refused, ok := errors.AsType[*pgconn.PgError](err); ok && slices.Contains(ownNumbers, refused.ConstraintName) {
		return withdrawn{walletauth.ErrConflict}
	}
	return err
}

// review decides within the transaction of the caller. The order is checked. It
// reports whether this was the first time.
func (d kycDesk) review(ctx context.Context, f *Facts, in kyc.Order) (out kyc.Verdict, first bool, refused walletauth.Refusal, err error) {
	if err = d.guard(ctx, f, in.ID, in.Version); err != nil {
		return out, false, granted, err
	}
	at, err := d.application(ctx, f, in.ID, in.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, false, walletauth.ErrMissing, nil
	}
	if err != nil {
		return out, false, granted, err
	}
	// Asked under the lock, so that the same order cannot overtake itself.
	was, out, err := d.earlier(ctx, f, in)
	if err != nil || was != nil {
		if err == nil && *was != in {
			return kyc.Verdict{}, false, walletauth.ErrConflict, nil
		}
		return out, false, granted, err
	}
	out, refused, err = d.settle(ctx, f, &at, in)
	return out, true, refused, once(err)
}

func (d kycDesk) settle(ctx context.Context, f *Facts, at *application, in kyc.Order) (kyc.Verdict, walletauth.Refusal, error) {
	none := kyc.Verdict{}
	if at.Revision != in.Revision {
		return none, refuse(kyc.Stale), nil
	}
	to := in.Action.From(at.Status)
	if to == "" || in.Action == kyc.Release && (!at.RefusalFinal || at.Released) {
		return none, walletauth.ErrConflict, nil
	}
	if d.kyc == nil && in.Note != "" {
		return none, refuse(kyc.Unopened), nil
	}
	if in.Action.Paired() {
		if out, refused, err := d.pair(ctx, f, *at, in); out.Outcome != "" || refused != granted || err != nil {
			return out, refused, err
		}
	}
	if refused, err := d.reviewed(ctx, f, *at, in.Action, to); refused != granted || err != nil {
		if err == nil && in.Pair != "" {
			err = withdrawn{refused} // The second person has not agreed to what does not happen.
		}
		return none, refused, err
	}
	change := db.MoveKycApplicationParams{Status: to}
	if in.Action == kyc.Release {
		change.RefusalFinal, change.ReleasedBy, change.ReleaseReference = true, pgtype.Text{String: in.By, Valid: true}, pgtype.Text{String: in.Reference, Valid: true}
	}
	event := db.AddKycReviewParams{ApplicationID: at.id, Version: at.version, Revision: at.Revision + 1, Actor: in.By, Source: byOperator, FromStatus: at.Status, ToStatus: to,
		ReasonCode: in.Code, CustomerReason: in.Reason, RequestID: in.RequestID, Reference: in.Reference, PairedReview: in.Pair, ChecklistVersion: in.Checklist, ChecklistItems: in.Checked}
	if in.Note != "" && in.Pair == "" { // Two people keep theirs beside their review.
		event.NoteCipher, event.KeyVersion = d.kyc.seal(d.notePlace(at.Uid, event), []byte(in.Note)), d.kyc.current
	}
	when, err := d.advance(ctx, f, at, change, event)
	if err == nil && in.Action == kyc.Close {
		err = f.q.CloseChannelLookup(ctx, db.CloseChannelLookupParams{EntityID: d.entity, Kind: string(ports.EventDecision), Reference: kycRequest(at.id, at.version)})
	}
	return kyc.Verdict{Status: at.Status, Revision: at.Revision, At: when, Pair: in.Pair}, granted, err
}

// endsItself is who ends a review that no second person has decided in time.
const endsItself = "system:expiry"

// pair opens a review by two people or ends one. Without an outcome the second
// person has agreed, and the action goes on.
func (d kycDesk) pair(ctx context.Context, f *Facts, at application, in kyc.Order) (out kyc.Verdict, _ walletauth.Refusal, _ error) {
	row, err := f.q.LockKycPair(ctx, db.LockKycPairParams{EntityID: d.entity, ReviewID: in.Pair, ApplicationID: at.id, Version: at.version, Kind: string(in.Action)})
	missing := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !missing {
		return out, granted, err
	}
	answer := kyc.Verdict{Status: at.Status, Revision: at.Revision, Pair: in.Pair}
	end := func(status, by, request, outcome string) error {
		p := db.EndKycPairParams{EntityID: d.entity, ReviewID: row.ReviewID, Status: status, DecidedBy: by, DecisionRequest: request}
		if by == in.By {
			p.DecisionCode, p.DecisionReference, p.KeyVersion = in.Code, in.Reference, d.kyc.current
			p.DecisionCipher = d.kyc.seal(kycDecisionPlace(d.entity, at.Uid, db.KycPairKeysRow{ReviewID: row.ReviewID, ApplicationID: at.id, Version: at.version, Kind: row.Kind, Revision: row.Revision, ProposedBy: row.ProposedBy,
				ReasonCode: row.ReasonCode, Reference: row.Reference, Status: status, DecidedBy: by, DecisionRequest: request, DecisionCode: in.Code, DecisionReference: in.Reference}), []byte(in.Note))
		}
		when, err := f.q.EndKycPair(ctx, p)
		answer.Outcome, answer.At = outcome, moment(when)
		return err
	}
	if in.Pair != "" {
		if missing || row.ApplicationID != at.id || row.Version != at.version || row.Kind != string(in.Action) || row.Status != "PENDING" {
			return out, walletauth.ErrConflict, nil
		}
		switch {
		case row.Expired:
			err = end("REJECTED", endsItself, in.RequestID, kyc.SecondExpired)
		case in.Refuse:
			err = end("REJECTED", in.By, in.RequestID, kyc.SecondRefused)
		case row.Revision != at.Revision:
			return out, refuse(kyc.Stale), nil
		case row.ProposedBy == in.By:
			return out, refuse(kyc.SamePerson), nil
		default:
			// Whoever refuses this review can ask for another one.
			if there, err := f.stillMay(ctx, d.entity, row.ProposedBy, identity.WalletCompliance, row.ReviewID); err != nil || !there {
				return out, refuse(kyc.Lapsed), err
			}
			err = end("APPROVED", in.By, in.RequestID, "")
		}
		return answer, granted, err
	}
	if in.Action == kyc.Resume { // Nobody is asked for what cannot be done.
		if disputed, err := d.disputed(ctx, f, at.Uid); err != nil || disputed {
			return out, refuse(kyc.Disputed), err
		}
	}
	if !missing {
		if !row.Expired {
			return out, refuse(kyc.Awaited), nil
		}
		if err = end("REJECTED", endsItself, "", ""); err != nil {
			return out, granted, err
		}
	}
	p := db.AddKycPairParams{EntityID: d.entity, ReviewID: in.RequestID, ApplicationID: at.id, Version: at.version, Kind: string(in.Action), Revision: at.Revision, ProposedBy: in.By, ReasonCode: in.Code, Reference: in.Reference, KeyVersion: d.kyc.current}
	p.ReasonCipher = d.kyc.seal(kycReasonPlace(d.entity, at.Uid, db.KycPairKeysRow{ReviewID: p.ReviewID, ApplicationID: at.id, Version: at.version, Kind: p.Kind, Revision: p.Revision, ProposedBy: in.By, ReasonCode: in.Code, Reference: in.Reference}), []byte(in.Note))
	when, err := f.q.AddKycPair(ctx, p)
	answer.Pair, answer.Outcome, answer.At = in.RequestID, kyc.SecondWaits, moment(when)
	return answer, granted, err
}

func (d kycDesk) disputed(ctx context.Context, f *Facts, uid string) (bool, error) {
	return f.q.KycDisputed(ctx, db.KycDisputedParams{EntityID: d.entity, Uid: uid})
}

// earlier gives the order that this number has carried out before, and the
// answer it got. Texts that do not open leave nobody able to tell.
func (d kycDesk) earlier(ctx context.Context, f *Facts, in kyc.Order) (was *kyc.Order, out kyc.Verdict, err error) {
	old, err := f.q.KycReviewRequest(ctx, db.KycReviewRequestParams{EntityID: d.entity, RequestID: in.RequestID})
	if err == nil && old.PairedReview == "" {
		note, err := d.opened(old.NoteKeyVersion, d.notePlace(old.Uid, db.AddKycReviewParams{ApplicationID: old.ApplicationID, Version: old.Version, Revision: old.Revision, Actor: old.Actor, Source: byOperator,
			FromStatus: old.FromStatus, ToStatus: old.ToStatus, ReasonCode: old.ReasonCode, CustomerReason: old.CustomerReason, RequestID: in.RequestID, Reference: old.Reference}), old.NoteCipher)
		was = &kyc.Order{RequestID: in.RequestID, By: old.Actor, Reference: old.Reference, ID: old.ApplicationID, Version: old.Version, Revision: old.Revision - 1, Action: in.Action,
			Code: old.ReasonCode, Reason: old.CustomerReason, Note: note, Checklist: old.ChecklistVersion, Checked: old.ChecklistItems}
		if in.Action.From(old.FromStatus) != old.ToStatus {
			was.Action = ""
		}
		return was, kyc.Verdict{Status: old.ToStatus, Revision: old.Revision, At: moment(old.CreatedAt)}, err
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, out, err
	}
	pair, err := f.q.KycPairRequest(ctx, db.KycPairRequestParams{EntityID: d.entity, RequestID: in.RequestID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, out, nil
	}
	if err != nil {
		return nil, out, err
	}
	at := db.KycPairKeysRow{ReviewID: pair.ReviewID, ApplicationID: pair.ApplicationID, Version: pair.Version, Kind: pair.Kind, Revision: pair.Revision, ProposedBy: pair.ProposedBy, ReasonCode: pair.ReasonCode, Reference: pair.Reference,
		Status: pair.Status, DecidedBy: pair.DecidedBy, DecisionRequest: pair.DecisionRequest, DecisionCode: pair.DecisionCode, DecisionReference: pair.DecisionReference}
	was = &kyc.Order{RequestID: in.RequestID, ID: pair.ApplicationID, Version: pair.Version, Revision: pair.Revision, Action: kyc.Action(pair.Kind)}
	out = kyc.Verdict{Status: before[was.Action], Revision: pair.Revision, Pair: pair.ReviewID}
	if pair.ReviewID == in.RequestID {
		was.By, was.Reference, was.Code = pair.ProposedBy, pair.Reference, pair.ReasonCode
		was.Note, err = d.opened(pair.ReasonKeyVersion, kycReasonPlace(d.entity, pair.Uid, at), pair.ReasonCipher)
		out.Outcome, out.At = kyc.SecondWaits, moment(pair.CreatedAt)
		return was, out, err
	}
	was.Pair, out.At = pair.ReviewID, moment(pair.DecidedAt)
	if pair.DecidedBy == endsItself { // Of what came too late only the number is kept.
		was.Revision, was.By, was.Reference, was.Code, was.Note, was.Refuse = in.Revision, in.By, in.Reference, in.Code, in.Note, in.Refuse
		out.Outcome = kyc.SecondExpired
		return was, out, nil
	}
	was.By, was.Reference, was.Code, was.Refuse = pair.DecidedBy, pair.DecisionReference, pair.DecisionCode, pair.Status == "REJECTED"
	was.Note, err = d.opened(pair.DecisionKeyVersion, kycDecisionPlace(d.entity, pair.Uid, at), pair.DecisionCipher)
	if out.Outcome = kyc.SecondRefused; !was.Refuse {
		out.Status, out.Revision, out.At, out.Outcome = old.ToStatus, old.Revision, moment(old.CreatedAt), ""
	}
	return was, out, err
}

// before is where an application stands while two people decide.
var before = map[kyc.Action]string{kyc.Resume: kyc.Suspended, kyc.Release: kyc.RejectedVendor}

func (d kycDesk) opened(version int32, place, sealed []byte) (string, error) {
	if sealed == nil {
		return "", nil
	}
	if d.kyc == nil {
		return "", ErrVaultKeys
	}
	text, err := d.kyc.unseal(version, place, sealed)
	return string(text), err
}

// reviewed changes what else a decision is about: the request to the provider or
// the account of the customer.
func (d kycDesk) reviewed(ctx context.Context, f *Facts, at application, action kyc.Action, to string) (walletauth.Refusal, error) {
	switch {
	case action == kyc.Approve:
		// Nobody has to be there who sends it. It waits until somebody is.
		return granted, f.q.AddKycStep(ctx, db.AddKycStepParams{EntityID: d.entity, ApplicationID: at.id, Version: at.version, RequestID: kycRequest(at.id, at.version)})
	case to == kyc.Suspended || action == kyc.Resume:
		if action == kyc.Resume {
			if disputed, err := d.disputed(ctx, f, at.Uid); err != nil || disputed {
				return refuse(kyc.Disputed), err
			}
		}
		n, err := f.q.SetWalletAccountStatus(ctx, db.SetWalletAccountStatusParams{EntityID: d.entity, Uid: at.Uid, Status: to})
		if err == nil && n != 1 {
			err = ErrInvalid // An open account without one contradicts itself.
		}
		return granted, err
	case action == kyc.Close:
		open, err := f.q.KycStepsOpen(ctx, db.KycStepsOpenParams{EntityID: d.entity, ApplicationID: at.id, Version: at.version})
		if err != nil || open {
			return refuse(kyc.RequestOpen), err
		}
		bank, err := f.q.KycBankOpen(ctx, db.KycBankOpenParams{EntityID: d.entity, Uid: at.Uid})
		if err != nil || bank && at.Purpose == "OPENING" {
			return refuse(kyc.BankOpen), err
		}
	case action == kyc.Retry:
		step, err := d.step(ctx, f, at.id, at.version)
		if err != nil {
			return granted, err
		}
		if step.ErrorCode == kyc.Lost {
			return refuse(kyc.Lost), nil
		}
		if step.Status != "FAILED" || step.ErrorCode == kyc.Divergent {
			return walletauth.ErrConflict, nil
		}
		return granted, f.q.ResendKycStep(ctx, db.ResendKycStepParams{EntityID: d.entity, ApplicationID: at.id, Version: at.version, Forgiven: step.Attempts})
	}
	return granted, nil
}

func (d kycDesk) step(ctx context.Context, f *Facts, id string, version int64) (db.LockKycStepRow, error) {
	return f.q.LockKycStep(ctx, db.LockKycStepParams{EntityID: d.entity, ApplicationID: id, Version: version})
}
