package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/deposits"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// finalCount is why a report is final, in the columns of its case.
func finalCount(c *deposits.Confirmed) (confirmations, required pgtype.Int4, policy pgtype.Int8) {
	if c == nil {
		return confirmations, required, policy
	}
	count := func(n uint32) pgtype.Int4 { return pgtype.Int4{Int32: int32(min(n, math.MaxInt32)), Valid: true} }
	return count(c.Confirmations), count(c.Required), pgtype.Int8{Int64: c.Policy, Valid: c.Policy > 0}
}

// File implements deposits.Cases. The report is looked up by its digest under every key
// at hand. If there may be a case under another key, nobody can tell whether it is a new
// one, and nothing is filed. A case that led to another look says nothing about what the
// look finds.
func (x *CaseTx) File(ctx context.Context, c deposits.Case) (int64, bool, error) {
	text := []byte(c.Evidence.Reveal())
	confirmations, required, policy := finalCount(c.Final)
	versions := x.review.versions()
	slices.Sort(versions)
	digests, gaps := make([][]byte, 0, len(versions)), []int32{}
	for i, version := range versions {
		digests = append(digests, caseDigest(x.review.keys[int32(version)].digest, x.entity, c.Kind, c.Subject, text))
		for gap := versions[max(i, 1)-1] + 1; gap < version; gap++ {
			gaps = append(gaps, int32(gap))
		}
	}
	first, last := int32(versions[0]), int32(versions[len(versions)-1])
	missing, err := x.q.ChannelCaseKeys(ctx, db.ChannelCaseKeysParams{EntityID: x.entity, Kind: c.Kind, Subject: c.Subject, First: first, Last: last, Gaps: gaps})
	if err != nil {
		return 0, false, x.fail(err)
	}
	if missing { // The caller decides what becomes of the rest.
		return 0, false, &inbox.Incomparable{Subject: c.Subject, Source: c.Source}
	}
	rows, err := x.q.ChannelCasesAbout(ctx, db.ChannelCasesAboutParams{EntityID: x.entity, Kind: c.Kind, Subject: c.Subject, Digests: digests})
	if err != nil {
		return 0, false, x.fail(err)
	}
	silenced := int64(0)
	for _, row := range rows {
		switch {
		case row.Status != "CLOSED":
			return row.CaseID, false, x.fail(x.q.SeeChannelCase(ctx, db.SeeChannelCaseParams{EntityID: x.entity, CaseID: row.CaseID,
				Confirmations: confirmations, RequiredConfirmations: required, PolicyVersion: policy}))
		case row.Decision == "RECHECK":
		case c.Final != nil && (!row.Final || row.Unbooked):
			// Two people have decided about a report that was not final, or that has
			// not brought the deposit to an end. Now it is news.
			silenced = 0
		default:
			silenced = row.CaseID
		}
	}
	if silenced != 0 {
		return silenced, false, nil
	}
	id, err := x.q.AddChannelCase(ctx, db.AddChannelCaseParams{EntityID: x.entity, Provider: c.Provider, Environment: c.Environment, ProviderAccount: c.Number, Kind: c.Kind, Subject: c.Subject,
		TransferID: c.Transfer, SourceChannel: string(c.Source.Channel), SourceReference: c.Source.Reference, KeyVersion: x.review.current,
		ContentHmac:    caseDigest(x.review.keys[x.review.current].digest, x.entity, c.Kind, c.Subject, text),
		EvidenceCipher: x.review.seal(casePlace("evidence", x.entity, c.Kind, c.Subject), text), Confirmations: confirmations, RequiredConfirmations: required, PolicyVersion: policy})
	return id, err == nil, x.fail(err)
}

// Reviews implements deposits.Store for the operations desk of one legal entity.
type Reviews struct {
	store  *Store
	entity string
	vault  *Vault
}

// CaseTx is a transaction about cases. It opens nothing but their evidence and the
// payers, and has no use for the other keys of the wallet.
type CaseTx struct {
	*InboxTx
	review *Vault
}

// NewReviews needs the keys for the payers and the evidence only.
func NewReviews(store *Store, entity string, vault *Vault) (*Reviews, error) {
	if vault == nil || !vault.review.usable() {
		return nil, ErrVaultKeys
	}
	if store == nil || !identifier.MatchString(entity) {
		return nil, ErrInvalid
	}
	return &Reviews{store, entity, vault}, nil
}

// Within implements deposits.Store.
func (s *Reviews) Within(ctx context.Context, again bool, do func(context.Context, *CaseTx) error) error {
	return s.store.repeat(ctx, again, func(f *Facts) error { return do(ctx, &CaseTx{&InboxTx{f, s.entity}, s.vault.review}) })
}

// Due lists decisions that are approved and not carried out yet, for the process that
// holds the keys.
func (s *Deposits) Due(ctx context.Context, limit int) (out []int64, err error) {
	err = s.store.repeat(ctx, true, func(f *Facts) error {
		out, err = f.q.DueChannelCases(ctx, db.DueChannelCasesParams{EntityID: s.entity, Page: page(limit)})
		return err
	})
	return out, err
}

// Case implements deposits.Cases. The rest of the transaction may go on without the
// evidence.
func (x *CaseTx) Case(ctx context.Context, id int64) (deposits.Case, error) {
	row, err := x.q.ChannelCase(ctx, db.ChannelCaseParams{EntityID: x.entity, CaseID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		err = deposits.ErrNoCase
	}
	if err != nil {
		return deposits.Case{}, x.fail(err)
	}
	text, err := x.review.unseal(row.EvidenceKeyVersion, casePlace("evidence", x.entity, row.Kind, row.Subject), row.EvidenceCipher)
	if err != nil {
		err = errors.Join(deposits.ErrSealed, err)
	}
	return deposits.Case{Account: deposits.Account{Provider: row.Provider, Environment: row.Environment, Number: row.ProviderAccount}, Kind: row.Kind, Subject: row.Subject, Transfer: row.TransferID,
		Source: inbox.Source{Channel: inbox.Channel(row.SourceChannel), Reference: row.SourceReference}, Evidence: ports.NewSecret(string(text))}, err
}

// earlier is a round as the table keeps it.
type earlier struct {
	Decision string `json:"decision"`
	Movement string `json:"asked_movement"`
	Grounds  string `json:"grounds"`
	By       string `json:"proposed_by"`
	Request  string `json:"propose_request"`
	Approver string `json:"approved_by"`
	Approval string `json:"approve_request"`
	Recall   string `json:"recall_request"`
	Recaller string `json:"recall_by"`
	Why      string `json:"recall_reason"`
	Returned string `json:"returned_by"`
	Reason   string `json:"return_reason"`
}

func (e earlier) round() deposits.Round {
	out := deposits.Round{Decision: deposits.Decision{Request: e.Request, By: e.By, Choice: e.Decision, Grounds: e.Grounds}, Approval: e.Approval, ApprovedBy: e.Approver,
		Recall: e.Recall, RecalledBy: e.Recaller, RecallReason: e.Why, ReturnedBy: e.Returned, Reason: e.Reason}
	_ = json.Unmarshal([]byte(e.Movement), &out.Movement) // Empty, or written by Propose.
	return out
}

// Ruling implements deposits.Cases. The facts are read once the case is locked.
func (x *CaseTx) Ruling(ctx context.Context, id int64) (deposits.Ruling, error) {
	row, err := x.q.LockChannelCase(ctx, db.LockChannelCaseParams{EntityID: x.entity, CaseID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		err = deposits.ErrNoCase
	}
	if err != nil {
		return deposits.Ruling{}, x.fail(err)
	}
	out := deposits.Ruling{Environment: row.Environment, Kind: row.Kind, Subject: row.Subject, Status: deposits.CaseStatus(row.Status), Digest: row.DecidedDigest, Attempts: int(row.Attempts), Due: row.Due, Overdue: row.Overdue,
		Now: earlier{Decision: row.Decision, Movement: row.AskedMovement, Grounds: row.Grounds, By: row.ProposedBy, Request: row.ProposeRequest, Approver: row.ApprovedBy, Approval: row.ApproveRequest,
			Recall: row.RecallRequest, Recaller: row.RecallBy, Why: row.RecallReason}.round()}
	if row.Confirmations.Valid {
		out.Final = &deposits.Confirmed{Confirmations: uint32(max(row.Confirmations.Int32, 0)), Required: uint32(max(row.RequiredConfirmations.Int32, 0)), Policy: row.PolicyVersion.Int64}
	}
	var before []earlier
	if json.Unmarshal(row.Rounds, &before) != nil {
		return deposits.Ruling{}, x.fail(ErrInvalid)
	}
	for _, e := range before {
		out.Before = append(out.Before, e.round())
	}
	if out.Basis, err = x.q.ChannelCaseBasis(ctx, db.ChannelCaseBasisParams{EntityID: x.entity, CaseID: id}); err != nil {
		return deposits.Ruling{}, x.fail(err)
	}
	reports, err := x.q.ChannelCaseReports(ctx, db.ChannelCaseReportsParams{EntityID: x.entity, CaseID: id})
	for _, r := range reports {
		out.Reports = append(out.Reports, deposits.Reported{Case: r.CaseID, Final: r.Final, Risk: ports.Risk(r.Risk)})
	}
	return out, x.fail(err)
}

// Record implements deposits.Cases.
func (x *CaseTx) Record(ctx context.Context, key string) (deposits.Record, error) {
	row, err := x.q.MovementRecord(ctx, db.MovementRecordParams{EntityID: x.entity, TransferID: key})
	if errors.Is(err, pgx.ErrNoRows) {
		return deposits.Record{}, nil
	}
	if err != nil {
		return deposits.Record{}, x.fail(err)
	}
	value, _ := amount.Parse(row.Amount, 18) // The columns admit nothing else.
	deducted, _ := amount.Parse(row.Deducted, 18)
	out := deposits.Record{Deposit: row.DepositID, Status: deposits.Status(row.Status), Adopted: row.Adopted, Final: row.Final, Transfer: ports.Transfer{
		ID:   ports.TransferID{Env: row.Environment, ProviderAccount: row.ProviderAccount, Asset: row.Asset, Network: row.Network, ExternalTxID: row.ExternalTxID, LineIndex: uint32(max(row.LineIndex, 0))},
		Kind: ports.TransferKind(row.Kind), Amount: value, Deducted: deducted, Contract: row.Contract, Destination: row.Destination, PayoutID: row.PayoutReference, At: moment(row.OccurredAt)}}
	if row.CounterpartyCipher != nil {
		var name []byte
		name, err = x.review.unseal(row.CounterpartyKeyVersion, payerPlace(x.entity, key), row.CounterpartyCipher)
		out.Counterparty = ports.NewSecret(string(name))
	}
	return out, x.fail(err)
}

// one is a statement that has to change the case under the lock of Ruling.
func (x *InboxTx) one(n int64, err error) error {
	if err == nil && n != 1 {
		err = ErrInvalid
	}
	return x.fail(err)
}

// request tells a number that belongs to another request from any other conflict.
func request(err error) error {
	var refused *pgconn.PgError
	if errors.As(err, &refused) && refused.Code == "23505" {
		return errors.Join(deposits.ErrRequest, err)
	}
	return err
}

// Propose implements deposits.ReviewTx.
func (x *CaseTx) Propose(ctx context.Context, id int64, d deposits.Decision, facts []byte) error {
	movement := ""
	if d.Movement != (ports.TransferID{}) {
		text, _ := json.Marshal(d.Movement) // Texts and a number.
		movement = string(text)
	}
	n, err := x.q.ProposeChannelCase(ctx, db.ProposeChannelCaseParams{EntityID: x.entity, CaseID: id, Decision: d.Choice, AskedMovement: movement, Grounds: d.Grounds, DecidedDigest: facts,
		ProposedBy: d.By, ProposeRequest: d.Request})
	return x.one(n, request(err))
}

// Approve implements deposits.ReviewTx.
func (x *CaseTx) Approve(ctx context.Context, id int64, number, by string, term time.Duration) error {
	n, err := x.q.ApproveChannelCase(ctx, db.ApproveChannelCaseParams{EntityID: x.entity, CaseID: id, ApprovedBy: by, ApproveRequest: number, TermUs: term.Microseconds()})
	return x.one(n, request(err))
}

// Return implements deposits.Cases.
func (x *CaseTx) Return(ctx context.Context, id int64, by, reason string) error {
	return x.one(x.q.ReturnChannelCase(ctx, db.ReturnChannelCaseParams{EntityID: x.entity, CaseID: id, ReturnedBy: by, ReturnReason: reason}))
}

// Recall implements deposits.ReviewTx.
func (x *CaseTx) Recall(ctx context.Context, id int64, number, by, reason string) error {
	n, err := x.q.RecallChannelCase(ctx, db.RecallChannelCaseParams{EntityID: x.entity, CaseID: id, RecallBy: by, RecallRequest: number, RecallReason: reason})
	return x.one(n, request(err))
}

// Waiting implements deposits.Tx.
func (x *CaseTx) Waiting(ctx context.Context, age time.Duration, limit int) (out []deposits.Case, err error) {
	rows, err := x.q.WaitingChannelCases(ctx, db.WaitingChannelCasesParams{EntityID: x.entity, AgeUs: age.Microseconds(), Page: page(limit)})
	for _, row := range rows {
		out = append(out, deposits.Case{Kind: row.Kind, Subject: row.Subject})
	}
	return out, x.fail(err)
}

// Proposed implements deposits.Tx.
func (x *CaseTx) Proposed(ctx context.Context, age time.Duration, limit int) (out []deposits.Registration, err error) {
	rows, err := x.q.WaitingRegistrations(ctx, db.WaitingRegistrationsParams{EntityID: x.entity, AgeUs: age.Microseconds(), Page: page(limit)})
	for _, row := range rows {
		out = append(out, deposits.Registration{Request: row.Request, Kind: row.Kind})
	}
	return out, x.fail(err)
}

// Adopt implements deposits.Tx. The deposit follows with a step of its own.
func (x *DepositTx) Adopt(ctx context.Context, id int64, key string, next deposits.Replacement) error {
	value, deducted := "", ""
	if next.Amount.Sign() > 0 {
		value = next.Amount.String()
	}
	if next.Deducted != nil {
		deducted = next.Deducted.String()
	}
	cipher, version := x.payer(key, next.Payer)
	return x.one(x.q.AdoptMovement(ctx, db.AdoptMovementParams{EntityID: x.entity, TransferID: key, CaseID: id, Amount: value, Deducted: deducted, CounterpartyCipher: cipher, CounterpartyKeyVersion: version}))
}

// Close implements deposits.Tx. What was replaced belongs to the case it was replaced for.
func (x *DepositTx) Close(ctx context.Context, id int64, was ports.Secret) error {
	in := db.CloseChannelCaseParams{EntityID: x.entity, CaseID: id}
	if was != (ports.Secret{}) {
		c, err := x.Case(ctx, id)
		if err != nil {
			return err
		}
		in.ReplacedCipher = x.review.seal(casePlace("replaced", x.entity, c.Kind, c.Subject), []byte(was.Reveal()))
		in.ReplacedKeyVersion = pgtype.Int4{Int32: x.review.current, Valid: true}
	}
	return x.one(x.q.CloseChannelCase(ctx, in))
}

// Postpone implements deposits.Tx.
func (x *DepositTx) Postpone(ctx context.Context, id int64, wait time.Duration) error {
	return x.one(x.q.PostponeChannelCase(ctx, db.PostponeChannelCaseParams{EntityID: x.entity, CaseID: id, WaitUs: wait.Microseconds()}))
}
