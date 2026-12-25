package postgres

import (
	"context"
	"errors"
	"math"
	"slices"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// Comparison is what somebody has to have seen before agreeing to a request: the
// document that came with it, and those of the version that it is compared with.
// Nobody has to look at anything for a new fund password.
type Comparison struct {
	Entity, RecoveryID, UID, Kind string
	Attachment                    string
	ApplicationID                 string
	Version                       int64
	Papers                        []string // Of that version, as far as they are left.
}

// Viewing says, within the transaction of the decision, whether this person has
// seen all of it.
type Viewing func(ctx context.Context, f *Facts, by string, what Comparison) (bool, error)

// ReleaseAccounts lets two people release an account that its customer cannot use
// any more. Until somebody can say what they have seen, nobody can agree to that.
// Call it before the store serves requests.
func (s *Store) ReleaseAccounts(seen Viewing) { s.reviews.seen = seen }

// The rules of the wallet also hold for the staff. They are the same everywhere.
var recoveryRules = walletauth.Standard()

func (f *Facts) walletRecoveries(ctx context.Context, s ops.Operator, q ops.Query) (ops.WalletRecoveryPage, error) {
	none := ops.WalletRecoveryPage{}
	if !s.ReadsCustomers() {
		return none, opForbidden()
	}
	since, until := auditBoundary(q.From, 0), auditBoundary(q.Until, math.MaxInt64)
	if since < 0 || until <= since || q.Status != "" && !slices.Contains(ops.RecoveryStatus, q.Status) || q.Kind != "" && q.Kind != walletauth.LostTotp && q.Kind != walletauth.LostFundPassword ||
		q.Search != "" && !identifier.MatchString(q.Search) {
		return none, opInvalid()
	}
	c, size, err := pageFor(s, ops.Query{Resource: q.Resource, Section: q.Status, Scope: q.Kind, ID: q.Search, From: q.From, Until: q.Until, Limit: q.Limit, Cursor: q.Cursor})
	if err != nil {
		return none, err
	}
	now, err := f.ClockUS(ctx)
	if err != nil {
		return none, err
	}
	rows, err := f.q.WalletRecoveries(ctx, db.WalletRecoveriesParams{LifeUs: micros(recoveryRules.Review), Entity: s.Entity, Status: q.Status, Kind: q.Kind, Search: q.Search, SinceUs: since, UntilUs: until,
		BeforeUs: c.At, BeforeID: c.Last, MaxRows: size + 1})
	if err != nil {
		return none, err
	}
	page := ops.WalletRecoveryPage{AsOf: opStamp(now), Items: []ops.WalletRecoveryItem{}}
	if len(rows) > int(size) {
		rows = rows[:size]
		c.Last, c.At = rows[size-1].RecoveryID, rows[size-1].SubmittedUs
		page.NextCursor = c.encode()
	}
	for _, r := range rows {
		page.Items = append(page.Items, ops.WalletRecoveryItem{RecoveryID: r.RecoveryID, UID: r.Uid, Email: r.EmailMasked, Kind: r.Kind, Status: r.State, Agreed: r.Agreed,
			SubmittedAt: opStamp(r.SubmittedUs), DueAt: opStamp(r.DueUs), DecidedAt: opOptionalTime(r.DecidedUs)})
	}
	return page, nil
}

func (f *Facts) recoveryCase(ctx context.Context, entity, id string) (db.WalletRecoveryCaseRow, error) {
	return f.q.WalletRecoveryCase(ctx, db.WalletRecoveryCaseParams{LifeUs: micros(recoveryRules.Review), Slots: kyc.IdentityPapers, Entity: entity, RecoveryID: id})
}

func (f *Facts) walletRecovery(ctx context.Context, s ops.Operator, d reviewDesk, id string) (any, error) {
	at, err := f.recoveryCase(ctx, s.Entity, id)
	if err != nil {
		return nil, opPublicError(err)
	}
	out := ops.WalletRecovery{AsOf: opStamp(at.NowUs), RecoveryID: id, UID: at.Uid, Email: at.EmailMasked, UserStatus: at.UserStatus, Kind: at.Kind, Status: at.Progress, SubmittedAt: opStamp(at.SubmittedUs), DueAt: opStamp(at.DueUs),
		Papers: []ops.WalletPaper{}, Enrolled: []ops.WalletPaper{}, AgreedBy: at.ReviewedBy, AgreedAt: opOptionalTime(at.ReviewedUs), AgreedReason: at.ReviewReason,
		DecidedBy: at.DecidedBy, DecidedAt: opOptionalTime(at.DecidedUs), Reason: at.Reason, Actions: []string{}}
	if at.AttachmentID != "" {
		out.Papers = append(out.Papers, opPaper(db.WalletPapersRow{AttachmentID: at.AttachmentID, Slot: at.Slot, MediaType: at.MediaType, SizeBytes: at.SizeBytes, State: at.State, UploadedUs: at.UploadedUs, ScannedUs: at.ScannedUs, PurgedUs: at.PurgedUs}))
		if at.ApplicationID != "" {
			out.ApplicationID, out.Version, out.ApplicationStatus = at.ApplicationID, opNumber(at.Version), at.ApplicationStatus
			papers, err := f.q.WalletPapers(ctx, db.WalletPapersParams{Entity: s.Entity, ApplicationID: at.ApplicationID, Version: at.Version})
			if err != nil {
				return nil, err
			}
			for _, p := range papers {
				if slices.Contains(at.Papers, p.AttachmentID) {
					out.Enrolled = append(out.Enrolled, opPaper(p))
				}
			}
		}
	}
	if at.Progress != underReview {
		return out, nil
	}
	if out.AgreementLapsed, err = f.lapse(ctx, s.Entity, &at); err != nil {
		return nil, err
	}
	out.AgreedBy, out.AgreedAt = at.ReviewedBy, opOptionalTime(at.ReviewedUs)
	out.Actions = []string{ops.Agree, ops.Refuse}
	if out.Blocked, err = d.blocked(ctx, f, s, id, at); out.Blocked != "" {
		out.Actions = out.Actions[1:]
	}
	return out, err
}

// lapse forgets an agreement that says nothing any more, and tells whether there was
// one. The next one to agree is then the first again.
func (f *Facts) lapse(ctx context.Context, entity string, at *db.WalletRecoveryCaseRow) (bool, error) {
	if at.ReviewedBy == "" {
		return false, nil
	}
	if at.Kind != walletauth.LostTotp || at.ReviewApplication == at.ApplicationID && at.ReviewVersion == at.Version {
		if holds, err := f.reviews(ctx, entity, at.ReviewedBy, at.ReviewRequest); err != nil || holds {
			return false, err
		}
	}
	at.ReviewedBy, at.ReviewedUs = "", 0
	return true, nil
}

// blocked says why this person cannot agree. It is asked for the page, and again
// under the lock of the user.
func (d reviewDesk) blocked(ctx context.Context, f *Facts, s ops.Operator, id string, at db.WalletRecoveryCaseRow) (string, error) {
	lost := at.Kind == walletauth.LostTotp
	switch {
	case at.UserStatus != "ACTIVE" || !at.Current:
		return kyc.Conflict, nil
	case at.ReviewedBy == s.Actor:
		return kyc.SamePerson, nil
	}
	switch {
	case lost && at.State != kyc.Passed:
		return ops.RecoveryUnchecked, nil
	case lost && at.ApplicationID == "":
		return ops.RecoveryUnmatched, nil
	case d.seen == nil:
		return kyc.NotOpen, nil
	case !lost:
		return "", nil
	}
	what := Comparison{Entity: s.Entity, RecoveryID: id, UID: at.Uid, Kind: at.Kind, Attachment: at.AttachmentID, ApplicationID: at.ApplicationID, Version: at.Version, Papers: at.Papers}
	if seen, err := d.seen(ctx, f, s.Actor, what); err != nil || seen {
		return "", err
	}
	return ops.RecoveryUnseen, nil
}

// reviews says whether somebody still works here and decides about customers, as
// at every moment since this request. An agreement does not outlast that, and does
// not come back with a new grant.
func (f *Facts) reviews(ctx context.Context, entity, principal, request string) (bool, error) {
	if err := f.q.HoldReviewer(ctx, db.HoldReviewerParams{EntityID: entity, Principal: principal}); err != nil {
		return false, err
	}
	lapsed, err := f.q.ReviewerLapsed(ctx, db.ReviewerLapsedParams{Entity: entity, Request: request, Principal: principal, GrantName: identity.WalletCompliance})
	return !lapsed, err
}

// decideRecovery records the decision, its receipt and what becomes of the account together.
func (f *Facts) decideRecovery(ctx context.Context, s ops.Operator, d reviewDesk, c ops.RecoveryDecision) (ops.Receipt, error) {
	if !s.ReviewsCustomers() {
		return ops.Receipt{}, opForbidden()
	}
	if !c.Valid() {
		return ops.Receipt{}, opInvalid()
	}
	intent := c.Intent(s.Entity)
	return f.WriteOperations(ctx, s, preparedCommand{protectedIntent: intent,
		apply: func(ctx context.Context) (opResult, error) {
			to, outcome, err := f.settleRecovery(ctx, s, d, c)
			return opResult{Receipt: ops.Receipt{Status: outcome, Audit: &ops.Audit{Section: "wallet", Kind: intent.Action(), ResourceID: c.RecoveryID, OldValue: underReview, NewValue: to}}}, err
		},
		verify: func(ctx context.Context, r ops.Receipt) error {
			if r.Status == kyc.SecondExpired { // Of what came too late only the number is kept.
				return nil
			}
			same, err := f.q.SameRecoveryReason(ctx, db.SameRecoveryReasonParams{Request: c.OperationID, Reason: c.Reason, Entity: s.Entity, RecoveryID: c.RecoveryID})
			if err == nil && !same {
				err = opError("OPERATION_MISMATCH")
			}
			return err
		}})
}

// settleRecovery gives the status after the decision, and what has become of the
// decision itself unless it was carried out.
func (f *Facts) settleRecovery(ctx context.Context, s ops.Operator, d reviewDesk, c ops.RecoveryDecision) (to, outcome string, err error) {
	uid, err := f.q.WalletRecoveryOwner(ctx, db.WalletRecoveryOwnerParams{EntityID: s.Entity, RecoveryID: c.RecoveryID})
	if err != nil {
		return "", "", err
	}
	if uid == "" {
		return "", "", opError(walletauth.ErrMissing.Code)
	}
	if _, err = f.q.LockWalletUser(ctx, db.LockWalletUserParams{EntityID: s.Entity, Uid: uid}); err != nil {
		return "", "", err
	}
	at, err := f.recoveryCase(ctx, s.Entity, c.RecoveryID)
	if err != nil {
		return "", "", err
	}
	if at.Status != underReview {
		return "", "", opError(kyc.Conflict)
	}
	who := subject{from: walletauth.Origin{RequestID: s.RequestID}}
	// That it is over stays, so this is an answer and not a refusal.
	if ended, err := overdue(ctx, f, s.Entity, who, uid, recoveryRules.Review); err != nil || ended {
		return "EXPIRED", kyc.SecondExpired, err
	}
	by := pgtype.Text{String: s.Actor, Valid: true}
	decided := db.DecideWalletRecoveryParams{EntityID: s.Entity, RecoveryID: c.RecoveryID, Reviewer: by, Reason: c.Reason, Status: "REJECTED"}
	if c.Consent == ops.Refuse {
		if err = f.q.DecideWalletRecovery(ctx, decided); err == nil {
			err = remember(ctx, f, s.Entity, who, uid, recoveryReview, decided.Status)
		}
		return decided.Status, "", err
	}
	if _, err = f.lapse(ctx, s.Entity, &at); err != nil {
		return "", "", err
	}
	if code, err := d.blocked(ctx, f, s, c.RecoveryID, at); err != nil || code != "" {
		if err == nil {
			err = opError(code)
		}
		return "", "", err
	}
	if at.ReviewedBy == "" {
		first := db.ReviewWalletRecoveryParams{EntityID: s.Entity, RecoveryID: c.RecoveryID, Reviewer: by, Reason: c.Reason, Request: pgtype.Text{String: c.OperationID, Valid: true}}
		if at.Kind == walletauth.LostTotp { // What the second one has to compare as well.
			first.ApplicationID, first.Version = at.ApplicationID, at.Version
		}
		if err = f.q.ReviewWalletRecovery(ctx, first); err == nil {
			err = remember(ctx, f, s.Entity, who, uid, recoveryReview, "")
		}
		return underReview, kyc.SecondWaits, err
	}
	decided.Status = "APPROVED"
	if err = f.q.DecideWalletRecovery(ctx, decided); err == nil {
		err = f.release(ctx, s.Entity, who, at)
	}
	if late, ok := errors.AsType[*pgconn.PgError](err); ok && late.ConstraintName == "wallet_recovery_in_time" {
		err = opError(kyc.Conflict) // The week has ended since it was asked above.
	}
	return decided.Status, "", err
}

// release does what the customer has asked for, after the second approval.
func (f *Facts) release(ctx context.Context, entity string, who subject, at db.WalletRecoveryCaseRow) error {
	if at.Kind == walletauth.LostTotp {
		if err := f.q.RetireWalletFactor(ctx, db.RetireWalletFactorParams{EntityID: entity, Uid: at.Uid}); err != nil {
			return err
		}
	}
	if _, err := f.q.MoveWalletUser(ctx, db.MoveWalletUserParams{EntityID: entity, Uid: at.Uid, FundRevision: at.FundRevision}); err != nil {
		return err
	}
	const kind = "RECOVERY"
	if err := calm(ctx, f, entity, at.Uid, kind, recoveryRules.Cooldown); err != nil {
		return err
	}
	return remember(ctx, f, entity, who, at.Uid, kind, "")
}
