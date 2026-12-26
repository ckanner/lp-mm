package postgres

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// reviewDesk is what the operator console has of the wallet. Without keys the
// list still works, and shows that the names are missing.
type reviewDesk struct {
	keys *Vault
	Reviewing
}

// Reviewing is what the console knows about applications and their documents.
type Reviewing struct {
	Forms kyc.Archive
	Guide kyc.Guide
	Views kyc.ViewRules
	// Whether this process can draw a document. Without that nobody has seen one,
	// so nobody approves anything here.
	Preview bool
}

// ReviewWallet lets the console open applications. Call it before the store
// serves requests. Without keys it only knows how to say so.
func (s *Store) ReviewWallet(keys *ReviewKeys, with Reviewing) {
	s.reviews.Reviewing = with
	if keys != nil {
		s.reviews.keys = keys.vault
	}
}

func opWalletResource(name string) bool {
	return name == "wallet-customers" || name == "wallet-application" || name == "wallet-recoveries" || name == "wallet-recovery" || name == "wallet-policies" || name == "wallet-proposals"
}

func (f *Facts) readWallet(ctx context.Context, s ops.Operator, d reviewDesk, q ops.Query) (any, error) {
	switch q.Resource {
	case "wallet-customers":
		return f.walletCustomers(ctx, s, d, q)
	case "wallet-recoveries":
		return f.walletRecoveries(ctx, s, q)
	case "wallet-policies":
		return f.walletPolicies(ctx, s)
	case "wallet-proposals":
		return f.walletProposals(ctx, s, q)
	}
	if !s.ReviewsCustomers() {
		return nil, opForbidden()
	}
	if q.Resource == "wallet-recovery" {
		return f.walletRecovery(ctx, s, d, q.ID)
	}
	version := int64(0)
	if q.Version != "" {
		if version = opID(q.Version, ""); version == 0 {
			return nil, opInvalid()
		}
	}
	at, err := f.walletApplication(ctx, s.Entity, d, q.ID, version)
	if err != nil {
		return nil, opPublicError(err)
	}
	f.opened = q.Resource + ":" + q.ID + ":" + opNumber(at.Version)
	return f.walletDetail(ctx, s, d, at)
}

func (f *Facts) walletCustomers(ctx context.Context, s ops.Operator, d reviewDesk, q ops.Query) (ops.WalletCustomerPage, error) {
	none := ops.WalletCustomerPage{}
	if !s.ReadsCustomers() {
		return none, opForbidden()
	}
	since, until := auditBoundary(q.From, 0), auditBoundary(q.Until, math.MaxInt64)
	statuses, known := kyc.Statuses(q.Status)
	if since < 0 || until <= since || !known || q.Kind != "" && q.Kind != kyc.Individual && q.Kind != kyc.Business || q.Search != "" && !identifier.MatchString(q.Search) {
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
	rows, err := f.q.WalletCustomers(ctx, db.WalletCustomersParams{Entity: s.Entity, Balances: s.Has("BALANCE_READ"), Statuses: statuses, Kind: q.Kind, Search: q.Search, SinceUs: since, UntilUs: until,
		BeforeUs: c.At, BeforeUid: c.Last, MaxRows: size + 1})
	if err != nil {
		return none, err
	}
	page := ops.WalletCustomerPage{AsOf: opStamp(now), Items: []ops.WalletCustomer{}}
	if len(rows) > int(size) {
		rows = rows[:size]
		c.Last, c.At = rows[size-1].Uid, rows[size-1].RegisteredUs
		page.NextCursor = c.encode()
	}
	for _, r := range rows {
		x := ops.WalletCustomer{UID: r.Uid, ApplicationID: r.ApplicationID, Kind: r.ApplicantType, Content: ops.ContentNone, Email: r.EmailMasked, Status: r.Status, Group: kyc.Group(r.Status), RegisteredAt: opStamp(r.RegisteredUs)}
		if r.Balance != "" {
			x.Balance = &r.Balance
		}
		if r.Version > 0 {
			x.Version = opNumber(r.Version)
			var in kyc.Dossier
			x.Content = d.open(r.PayloadKeyVersion, kycVersionPlace(s.Entity, r.Uid, r.ApplicationID, r.Version, r.ApplicantType, r.SchemaVersion), r.PayloadCipher, &in)
			if x.Content == ops.ContentShown {
				if x.Name, x.Country, known = d.Forms.Caption(r.SchemaVersion, r.ApplicantType, in.Fields); !known {
					x.Content = ops.ContentUnknown
				}
			}
		}
		page.Items = append(page.Items, x)
	}
	return page, nil
}

// open reads what a customer has sealed, or says why nobody can.
func (d reviewDesk) open(version int32, place, sealed []byte, out any) string {
	if d.keys == nil {
		return ops.ContentLocked
	}
	text, err := d.keys.unseal(version, place, sealed)
	if err != nil || json.Unmarshal(text, out) != nil {
		return ops.ContentUnreadable
	}
	return ops.ContentShown
}

// dossier is a version together with what the staff may see of its content.
type dossier struct {
	db.WalletApplicationRow
	id      string
	content string
	fields  []ops.WalletField
	owners  []ops.WalletOwner
	// The answers as they are, by owner. The applicant himself has none.
	plain map[string]map[string]string
}

func (f *Facts) walletApplication(ctx context.Context, entity string, d reviewDesk, id string, version int64) (dossier, error) {
	row, err := f.q.WalletApplication(ctx, db.WalletApplicationParams{Entity: entity, ApplicationID: id, Version: version})
	if err != nil {
		return dossier{}, err
	}
	out := dossier{WalletApplicationRow: row, id: id, plain: map[string]map[string]string{}}
	owners, err := f.q.WalletOwners(ctx, db.WalletOwnersParams{Entity: entity, ApplicationID: id, Version: row.Version})
	if err != nil {
		return dossier{}, err
	}
	var in kyc.Dossier
	if out.content = d.open(row.PayloadKeyVersion, kycVersionPlace(entity, row.Uid, id, row.Version, row.ApplicantType, row.SchemaVersion), row.PayloadCipher, &in); out.content != ops.ContentShown {
		return out, nil
	}
	out.plain[""] = in.Fields
	fields, known := d.Forms.Fields(row.SchemaVersion, row.ApplicantType, in.Fields)
	out.fields = d.opFields(row.ApplicantType, false, fields)
	for _, o := range owners {
		var answers map[string]string
		if state := d.open(o.DetailsKeyVersion, kycOwnerPlace(entity, row.Uid, id, row.Version, o.OwnerID, o.Principal, o.Percent, o.Controls), o.DetailsCipher, &answers); state != ops.ContentShown {
			out.content, out.fields, out.owners, out.plain = state, nil, nil, nil
			return out, nil
		}
		out.plain[o.OwnerID] = answers
		shown, complete := d.Forms.Owner(row.SchemaVersion, answers)
		known = known && complete
		out.owners = append(out.owners, ops.WalletOwner{OwnerID: o.OwnerID, Principal: o.Principal, Controls: o.Controls, Percent: o.Percent, Fields: d.opFields(row.ApplicantType, true, shown)})
	}
	if !known { // Half of a form would look like all of it.
		out.content, out.fields, out.owners, out.plain = ops.ContentUnknown, nil, nil, nil
	}
	return out, nil
}

func (d reviewDesk) opFields(applicant string, owner bool, all []kyc.Shown) []ops.WalletField {
	out := []ops.WalletField{}
	for _, x := range all {
		out = append(out, ops.WalletField{Field: x.ID, Tier: x.Tier, Section: d.Guide.Section(applicant, owner, x.ID), Value: x.Value})
	}
	return out
}

// The lists that WalletApplication gives beside the row.
type (
	walletEvent struct {
		Revision, At                                           int64
		Actor, Source, From, To, Code, Reference, Reason, Pair string
		Note                                                   bool
		Checklist                                              int64
		Checked                                                string
	}
	walletReview struct {
		ID, Kind, Status, By, Code, Reference, Decider, DecisionCode, DecisionReference string
		Revision, At, Due, Decided                                                      int64
	}
	walletStep struct {
		Step, Status, External, Code string
		Attempts, Sent, Next         int64
	}
)

func (f *Facts) walletDetail(ctx context.Context, s ops.Operator, d reviewDesk, at dossier) (ops.WalletApplication, error) {
	var events []walletEvent
	var reviews []walletReview
	var steps []walletStep
	none := ops.WalletApplication{}
	if json.Unmarshal(at.Events, &events) != nil || json.Unmarshal(at.Reviews, &reviews) != nil || json.Unmarshal(at.Steps, &steps) != nil {
		return none, ErrInvalid
	}
	papers, err := f.q.WalletPapers(ctx, db.WalletPapersParams{Entity: s.Entity, ApplicationID: at.id, Version: at.Version})
	if err != nil {
		return none, err
	}
	look, err := f.q.OpsKycHealth(ctx, s.Entity)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return none, err
	}
	out := ops.WalletApplication{AsOf: opStamp(at.NowUs), UID: at.Uid, ApplicationID: at.id, Version: opNumber(at.Version), LatestVersion: opNumber(at.Latest), SchemaVersion: opNumber(int64(at.SchemaVersion)),
		Kind: at.ApplicantType, Purpose: at.Purpose, Status: at.Status, Group: kyc.Group(at.Status), Revision: opNumber(at.Revision), SubmittedAt: opStamp(at.SubmittedUs), StatusAt: opStamp(at.StatusUs),
		RegisteredAt: opStamp(at.RegisteredUs), Email: at.EmailMasked, UserStatus: at.UserStatus, AccountStatus: at.AccountStatus, FinalRefusal: at.RefusalFinal, Released: at.Released, Content: at.content,
		Fields: append([]ops.WalletField{}, at.fields...), Owners: append([]ops.WalletOwner{}, at.owners...), Papers: []ops.WalletPaper{}, Events: []ops.WalletEvent{}, Reviews: []ops.WalletReview{}, Steps: []ops.WalletStep{}, Preview: d.preview(), Unseen: []string{},
		// Nobody has looked yet where no provider was ever set up.
		Channel: ops.WalletChannel{Status: cmp.Or(look.Status, "UNKNOWN"), Code: look.ErrorCode, LastCheckAt: opOptionalTime(look.CheckedAt.Time.UnixMicro())}}
	for _, p := range papers {
		out.Papers = append(out.Papers, opPaper(p))
	}
	for _, e := range events {
		list, checked := "", []string{}
		if e.Checklist > 0 {
			list, checked = opNumber(e.Checklist), strings.Split(e.Checked, ",")
		}
		out.Events = append(out.Events, ops.WalletEvent{Revision: opNumber(e.Revision), At: opStamp(e.At), Actor: e.Actor, Source: e.Source, From: e.From, To: e.To, ReasonCode: e.Code, Reference: e.Reference,
			CustomerReason: e.Reason, HasNote: e.Note, PairID: e.Pair, ChecklistVersion: list, Checklist: checked})
	}
	for _, r := range reviews {
		out.Reviews = append(out.Reviews, ops.WalletReview{PairID: r.ID, Action: r.Kind, State: r.Status, Revision: opNumber(r.Revision), ProposedBy: r.By, ProposedAt: opStamp(r.At), DueAt: opStamp(r.Due), ReasonCode: r.Code,
			Reference: r.Reference, DecidedBy: r.Decider, DecidedAt: opOptionalTime(r.Decided), DecisionCode: r.DecisionCode, DecisionReference: r.DecisionReference})
	}
	for _, x := range steps {
		out.Steps = append(out.Steps, ops.WalletStep{Step: x.Step, Status: x.Status, Attempts: opNumber(x.Attempts), Applicant: kyc.Remote(x.External), ErrorCode: x.Code, SentAt: opOptionalTime(x.Sent), NextAt: opOptionalTime(x.Next)})
	}
	out.Checklist = ops.WalletChecklist{Version: opNumber(d.Guide.Version), Confirmed: d.Guide.Confirmed, Items: []ops.WalletCheck{}}
	for _, c := range d.Guide.Checklist(at.ApplicantType) {
		out.Checklist.Items = append(out.Checklist.Items, ops.WalletCheck{CheckID: c.ID, Text: c.Text})
	}
	if at.Status == kyc.Submitted {
		if out.Unseen, err = f.unseenOf(ctx, s, at, papers); err != nil {
			return none, err
		}
	}
	out.Actions, out.Disputed, err = f.walletActions(ctx, s.Entity, d, at, steps)
	if len(out.Unseen) > 0 {
		out.Actions = slices.DeleteFunc(out.Actions, func(a string) bool { return a == string(kyc.Approve) })
	}
	return out, err
}

func opPaper(p db.WalletPapersRow) ops.WalletPaper {
	return ops.WalletPaper{AttachmentID: p.AttachmentID, Slot: p.Slot, OwnerID: p.OwnerID, MediaType: p.MediaType, SizeBytes: opNumber(int64(p.SizeBytes)), State: p.State,
		UploadedAt: opStamp(p.UploadedUs), ScannedAt: opOptionalTime(p.ScannedUs), PurgedAt: opOptionalTime(p.PurgedUs)}
}

// needsContent says which decisions nobody may take without having seen the
// application. Stopping an account is always possible.
func needsContent(a kyc.Action) bool { return a == kyc.Approve || a == kyc.Reject || a.Paired() }

// walletActions leaves out what would be refused for certain. Whoever decides
// is checked again under the locks. It also says whether a contradiction of the
// provider is why nobody can resume.
func (f *Facts) walletActions(ctx context.Context, entity string, d reviewDesk, at dossier, steps []walletStep) ([]string, bool, error) {
	sent := walletStep{}
	if i := slices.IndexFunc(steps, func(s walletStep) bool { return s.Step == "KYC_SUBMIT" }); i >= 0 {
		sent = steps[i]
	}
	open := slices.ContainsFunc(steps, func(s walletStep) bool { return s.Status == "SENDING" || s.Status == "UNKNOWN" })
	out, contradicted := []string{}, false
	for _, action := range []kyc.Action{kyc.Approve, kyc.Reject, kyc.Suspend, kyc.Resume, kyc.Close, kyc.Retry, kyc.Release} {
		if action.From(at.Status) == "" || action == kyc.Approve && !d.Preview || needsContent(action) && at.content != ops.ContentShown || action == kyc.Release && (!at.RefusalFinal || at.Released) || action == kyc.Close && open ||
			action == kyc.Retry && (sent.Status != "FAILED" || sent.Code == kyc.Lost || sent.Code == kyc.Divergent) {
			continue
		}
		if action == kyc.Resume {
			var err error
			if contradicted, err = (kycDesk{entity, d.keys}).disputed(ctx, f, at.Uid); err != nil {
				return nil, false, err
			}
			if contradicted {
				continue
			}
		}
		out = append(out, string(action))
	}
	return out, contradicted, nil
}

// decideWallet records the decision, its receipt and the application together.
func (f *Facts) decideWallet(ctx context.Context, s ops.Operator, d reviewDesk, c ops.WalletDecision) (ops.Receipt, error) {
	if !s.ReviewsCustomers() {
		return ops.Receipt{}, opForbidden()
	}
	in, err := c.Order(s.Actor)
	if err != nil {
		return ops.Receipt{}, opInvalid()
	}
	intent, desk := c.Intent(s.Entity), kycDesk{s.Entity, d.keys}
	if in.Action.Paired() && in.Pair == "" {
		intent = intent.Proposal()
	}
	return f.WriteOperations(ctx, s, preparedCommand{protectedIntent: intent,
		apply: func(ctx context.Context) (opResult, error) {
			if in.Action == kyc.Approve && !d.Preview {
				return opResult{}, opError(kyc.NoPreview)
			}
			at, err := f.walletApplication(ctx, s.Entity, d, in.ID, in.Version)
			if err != nil {
				return opResult{}, err
			}
			if needsContent(in.Action) && at.content != ops.ContentShown {
				return opResult{}, opError(kyc.Unopened)
			}
			if in.Action == kyc.Approve {
				if whole, err := f.reviewed(ctx, s, d, at, in); err != nil {
					return opResult{}, err
				} else if !whole {
					return opResult{}, opError(kyc.HalfReviewed)
				}
			}
			out, _, refused, err := desk.review(ctx, f, in)
			if err = reviewFailure(refused, err); err != nil {
				return opResult{}, err
			}
			a := ops.Audit{Section: "wallet", Kind: intent.Action(), ResourceID: in.ID, OldValue: at.Status, NewValue: out.Status, Version: opNumber(out.Revision)}
			if out.Outcome != "" {
				a.OldValue, a.NewValue = out.Status, out.Status+" / "+out.Outcome
			}
			return opResult{Receipt: ops.Receipt{Status: out.Outcome, Audit: &a}}, nil
		},
		// The records know the number and what was decided, not in which words.
		verify: func(ctx context.Context, _ ops.Receipt) error {
			was, _, err := desk.earlier(ctx, f, in)
			if err = reviewFailure(granted, err); err != nil {
				return err
			}
			if was == nil || *was != in {
				return opError("OPERATION_MISMATCH")
			}
			return nil
		}})
}

// reviewed says whether this person has confirmed the whole list and seen every
// document that came with this version.
func (f *Facts) reviewed(ctx context.Context, s ops.Operator, d reviewDesk, at dossier, in kyc.Order) (bool, error) {
	if !d.Guide.Complete(at.ApplicantType, in.Checklist, in.Checked) {
		return false, nil
	}
	if at.Status != kyc.Submitted { // Nobody can approve it any more, and that is the better answer.
		return true, nil
	}
	papers, err := f.q.WalletPapers(ctx, db.WalletPapersParams{Entity: s.Entity, ApplicationID: at.id, Version: at.Version})
	if err != nil {
		return false, err
	}
	left, err := f.unseenOf(ctx, s, at, papers)
	return len(left) == 0, err
}

// reviewFailure gives a refusal its name on the console. What the database says
// stays as it is, because some of it is tried again.
func reviewFailure(refused walletauth.Refusal, err error) error {
	if back, ok := errors.AsType[withdrawn](err); ok {
		refused, err = back.Refusal, nil
	}
	if errors.Is(err, ErrVaultKeys) || errors.Is(err, errTampered) || errors.Is(err, inbox.ErrIncomparable) {
		return opError(kyc.Unopened)
	}
	if err == nil && refused != granted {
		return opError(refused.Code)
	}
	return err
}
