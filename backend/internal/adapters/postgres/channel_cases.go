package postgres

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"math"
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

// File implements deposits.Tx. A report belongs to the open case about the same one. If
// that has been decided for good, it needs none. A case that led to another look says
// nothing about what the look finds.
func (x *DepositTx) File(ctx context.Context, c deposits.Case) (int64, bool, error) {
	vault, text := x.vault.review, []byte(c.Evidence.Reveal())
	confirmations, required, policy := finalCount(c.Final)
	rows, err := x.q.ChannelCasesAbout(ctx, db.ChannelCasesAboutParams{EntityID: x.entity, Kind: c.Kind, Subject: c.Subject})
	if err != nil {
		return 0, false, x.fail(err)
	}
	for _, row := range rows {
		key, err := vault.key(row.ContentHmacKeyVersion)
		if err != nil {
			return 0, false, x.fail(err)
		}
		if row.Decision == "RECHECK" && row.Status == "CLOSED" || !hmac.Equal(caseDigest(key.digest, x.entity, c.Kind, c.Subject, text), row.ContentHmac) {
			continue
		}
		if row.Status == "CLOSED" {
			return 0, false, nil
		}
		return row.CaseID, false, x.fail(x.q.SeeChannelCase(ctx, db.SeeChannelCaseParams{EntityID: x.entity, CaseID: row.CaseID,
			Confirmations: confirmations, RequiredConfirmations: required, PolicyVersion: policy}))
	}
	id, err := x.q.AddChannelCase(ctx, db.AddChannelCaseParams{EntityID: x.entity, Provider: c.Provider, Environment: c.Environment, ProviderAccount: c.Number, Kind: c.Kind, Subject: c.Subject,
		TransferID: c.Transfer, SourceChannel: string(c.Source.Channel), SourceReference: c.Source.Reference, KeyVersion: vault.current,
		ContentHmac:    caseDigest(vault.keys[vault.current].digest, x.entity, c.Kind, c.Subject, text),
		EvidenceCipher: vault.seal(casePlace("evidence", x.entity, c.Kind, c.Subject), text), Confirmations: confirmations, RequiredConfirmations: required, PolicyVersion: policy})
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

// Case implements deposits.Cases.
func (x *CaseTx) Case(ctx context.Context, id int64) (deposits.Case, error) {
	row, err := x.q.ChannelCase(ctx, db.ChannelCaseParams{EntityID: x.entity, CaseID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		err = deposits.ErrNoCase
	}
	if err != nil {
		return deposits.Case{}, x.fail(err)
	}
	text, err := x.review.unseal(row.EvidenceKeyVersion, casePlace("evidence", x.entity, row.Kind, row.Subject), row.EvidenceCipher)
	return deposits.Case{Account: deposits.Account{Provider: row.Provider, Environment: row.Environment, Number: row.ProviderAccount}, Kind: row.Kind, Subject: row.Subject, Transfer: row.TransferID,
		Source: inbox.Source{Channel: inbox.Channel(row.SourceChannel), Reference: row.SourceReference}, Evidence: ports.NewSecret(string(text))}, x.fail(err)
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
	Returned string `json:"returned_by"`
	Reason   string `json:"return_reason"`
}

func (e earlier) round() deposits.Round {
	out := deposits.Round{Decision: deposits.Decision{Request: e.Request, By: e.By, Choice: e.Decision, Grounds: e.Grounds}, Approval: e.Approval, ApprovedBy: e.Approver, ReturnedBy: e.Returned, Reason: e.Reason}
	_ = json.Unmarshal([]byte(e.Movement), &out.Movement) // Empty, or written by Propose.
	return out
}

// Ruling implements deposits.Cases. The facts are read once the case is locked.
func (x *CaseTx) Ruling(ctx context.Context, id int64) (deposits.Ruling, error) {
	row, err := x.q.LockChannelCase(ctx, db.LockChannelCaseParams{EntityID: x.entity, CaseID: id})
	if err != nil {
		return deposits.Ruling{}, x.fail(err)
	}
	out := deposits.Ruling{Status: deposits.CaseStatus(row.Status), Digest: row.DecidedDigest, Attempts: int(row.Attempts), Due: row.Due, Overdue: row.Overdue,
		Now: earlier{Decision: row.Decision, Movement: row.AskedMovement, Grounds: row.Grounds, By: row.ProposedBy, Request: row.ProposeRequest, Approver: row.ApprovedBy, Approval: row.ApproveRequest}.round()}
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
	out.Basis, err = x.q.ChannelCaseBasis(ctx, db.ChannelCaseBasisParams{EntityID: x.entity, CaseID: id})
	return out, x.fail(err)
}

// Record implements deposits.Cases.
func (x *CaseTx) Record(ctx context.Context, key string) (deposits.Record, error) {
	row, err := x.q.DepositRecord(ctx, db.DepositRecordParams{EntityID: x.entity, TransferID: key})
	if errors.Is(err, pgx.ErrNoRows) {
		return deposits.Record{}, nil
	}
	if err != nil {
		return deposits.Record{}, x.fail(err)
	}
	value, _ := amount.Parse(row.Amount, 18) // The columns admit nothing else.
	deducted, _ := amount.Parse(row.Deducted, 18)
	out := deposits.Record{Deposit: row.DepositID, Status: deposits.Status(row.Status), Adopted: row.Adopted, Transfer: ports.Transfer{
		ID:   ports.TransferID{Env: row.Environment, ProviderAccount: row.ProviderAccount, Asset: row.Asset, Network: row.Network, ExternalTxID: row.ExternalTxID, LineIndex: uint32(max(row.LineIndex, 0))},
		Kind: ports.TransferKind(row.Kind), Amount: value, Deducted: deducted, Contract: row.Contract, Destination: row.Destination, PayoutID: row.PayoutReference}}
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

// Adopt implements deposits.Tx. The deposit follows with a step of its own.
func (x *DepositTx) Adopt(ctx context.Context, id int64, key string, next deposits.Replacement) error {
	value := ""
	if next.Amount.Sign() > 0 {
		value = next.Amount.String()
	}
	cipher, version := x.payer(key, next.Payer)
	return x.one(x.q.AdoptMovement(ctx, db.AdoptMovementParams{EntityID: x.entity, TransferID: key, CaseID: id, Amount: value, CounterpartyCipher: cipher, CounterpartyKeyVersion: version}))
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

// Receiver implements deposits.ReviewTx.
func (x *CaseTx) Receiver(ctx context.Context, id string) (deposits.Receiver, error) {
	row, err := x.q.OwnReceiver(ctx, db.OwnReceiverParams{EntityID: x.entity, ReceiverID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return deposits.Receiver{}, deposits.ErrNoReceiver
	}
	return deposits.Receiver{ID: id, Account: deposits.Account{Provider: row.Provider, Environment: row.Environment, Number: row.ProviderAccount}, Network: row.Network, Location: row.Location, Asset: row.Asset,
		Vault: row.Vault, Pool: row.PoolKey, Ends: row.EndedReceiverID, RequestedBy: row.RequestedBy, ApprovedBy: row.ApprovedBy, Reference: row.Reference}, x.fail(err)
}

// Register implements deposits.ReviewTx. The database refuses a place of a customer.
func (x *CaseTx) Register(ctx context.Context, r deposits.Receiver) error {
	return x.fail(x.q.AddOwnReceiver(ctx, db.AddOwnReceiverParams{EntityID: x.entity, ReceiverID: r.ID, Provider: r.Provider, Environment: r.Environment, ProviderAccount: r.Number, Network: r.Network,
		Location: r.Location, Asset: r.Asset, Vault: r.Vault, PoolKey: r.Pool, EndedReceiverID: r.Ends, RequestedBy: r.RequestedBy, ApprovedBy: r.ApprovedBy, Reference: r.Reference}))
}
