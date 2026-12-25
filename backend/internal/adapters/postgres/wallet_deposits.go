package postgres

import (
	"context"
	"errors"
	"math"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/deposits"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	"github.com/ckanner/lp-mm/backend/internal/domain/address"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Deposits implements deposits.Store for one legal entity.
type Deposits struct {
	store  *Store
	entity string
	vault  *Vault
}

// DepositTx is the transaction about one movement. Everything that it books commits
// together with the facts and the question behind it.
type DepositTx struct {
	*CaseTx
	vault *Vault
}

const (
	// Who books deposits.
	depositActor = "wallet-funds"
	// The ledger owner of money that nobody has claimed.
	unmatchedOwner = "unmatched"
)

// NewDeposits takes the vault of the wallet. The payer and the evidence have keys of
// their own in it, and the verified name of a customer is read with those of his
// documents.
func NewDeposits(store *Store, entity string, vault *Vault) (*Deposits, error) {
	if !vault.usable() || !vault.kyc.usable() || !vault.review.usable() {
		return nil, ErrVaultKeys
	}
	if store == nil || !identifier.MatchString(entity) {
		return nil, ErrInvalid
	}
	return &Deposits{store, entity, vault}, nil
}

// Within implements deposits.Store.
func (s *Deposits) Within(ctx context.Context, again bool, do func(context.Context, *DepositTx) error) error {
	return s.store.repeat(ctx, again, func(f *Facts) error {
		return do(ctx, &DepositTx{&CaseTx{&InboxTx{f, s.entity}, s.vault.review}, s.vault})
	})
}

// Listing implements deposits.Books.
func (x *InboxTx) Listing(ctx context.Context, provider string, id ports.TransferID) (deposits.Listing, error) {
	if id.LineIndex > math.MaxInt32 {
		return deposits.Listing{}, x.fail(ErrInvalid)
	}
	row, err := x.q.MovementListing(ctx, db.MovementListingParams{EntityID: x.entity, Provider: provider, Environment: id.Env, ProviderAccount: id.ProviderAccount,
		Asset: id.Asset, ExternalTxID: ports.TransactionID(id.Network, id.ExternalTxID), LineIndex: int32(id.LineIndex), TransferID: id.Key()})
	return deposits.Listing{Registered: row.Registered, Listed: row.Listed, Payer: row.Payer, Destination: row.Destination, Other: row.Other, Asked: row.Asked, Adopted: row.Adopted, Done: row.Done}, x.fail(err)
}

// Place implements deposits.Books.
func (x *InboxTx) Place(ctx context.Context, provider string, id ports.TransferID, destination string) (deposits.Place, error) {
	row, err := x.q.MovementPlace(ctx, db.MovementPlaceParams{EntityID: x.entity, Provider: provider, Environment: id.Env, ProviderAccount: id.ProviderAccount,
		Asset: id.Asset, Network: id.Network, Destination: address.Spelling(id.Network, destination)})
	return deposits.Place{Account: row.Account, Ours: row.Ours, Receiver: row.Receiver}, x.fail(err)
}

// Place implements deposits.Books. Whoever registers the place comes before or after the
// movement, and sees it or is seen.
func (x *DepositTx) Place(ctx context.Context, provider string, id ports.TransferID, destination string) (deposits.Place, error) {
	if err := x.q.HoldChannelPlace(ctx, db.HoldChannelPlaceParams{Asset: id.Asset, Network: id.Network, Provider: provider, Destination: address.Spelling(id.Network, destination)}); err != nil {
		return deposits.Place{}, x.fail(err)
	}
	return x.InboxTx.Place(ctx, provider, id, destination)
}

// Policy implements deposits.Tx.
func (x *DepositTx) Policy(ctx context.Context, network string) (deposits.Policy, error) {
	row, err := x.q.DepositPolicy(ctx, db.DepositPolicyParams{EntityID: x.entity, Network: network})
	if errors.Is(err, pgx.ErrNoRows) {
		return deposits.Policy{}, nil
	}
	return deposits.Policy{Version: row.Version, Required: uint32(max(row.Confirmations, 0))}, x.fail(err)
}

// payer is sealed for its transfer. Without one there is nothing to seal.
func (x *DepositTx) payer(key string, name ports.Secret) ([]byte, pgtype.Int4) {
	if name == (ports.Secret{}) {
		return nil, pgtype.Int4{}
	}
	review := x.vault.review
	return review.seal(payerPlace(x.entity, key), []byte(name.Reveal())), pgtype.Int4{Int32: review.current, Valid: true}
}

// List implements deposits.Tx. What cannot be stored as it is refuses the transaction.
func (x *DepositTx) List(ctx context.Context, provider, receiver string, from inbox.Source, t ports.Transfer) error {
	key := t.ID.Key()
	cipher, version := x.payer(key, t.Counterparty)
	return x.fail(x.q.AddMovement(ctx, db.AddMovementParams{EntityID: x.entity, TransferID: key, Provider: provider, Environment: t.ID.Env, ProviderAccount: t.ID.ProviderAccount,
		Asset: t.ID.Asset, Network: t.ID.Network, ExternalTxID: ports.TransactionID(t.ID.Network, t.ID.ExternalTxID), LineIndex: int32(min(t.ID.LineIndex, math.MaxInt32)), Kind: string(t.Kind),
		Amount: t.Amount.String(), Deducted: t.Deducted.String(), Contract: address.Spelling(t.ID.Network, t.Contract), Destination: address.Spelling(t.ID.Network, t.Destination),
		PayoutReference: t.PayoutID, CounterpartyCipher: cipher, CounterpartyKeyVersion: version, OwnReceiverID: receiver,
		SourceChannel: string(from.Channel), SourceReference: from.Reference, OccurredAt: stamp(t.At)}))
}

// Complete implements deposits.Tx.
func (x *DepositTx) Complete(ctx context.Context, _ string, t ports.Transfer) error {
	key := t.ID.Key()
	cipher, version := x.payer(key, t.Counterparty)
	return x.fail(x.q.CompleteMovement(ctx, db.CompleteMovementParams{EntityID: x.entity, TransferID: key, CounterpartyCipher: cipher, CounterpartyKeyVersion: version,
		Destination: address.Spelling(t.ID.Network, t.Destination)}))
}

// Open implements deposits.Tx. The number follows from the movement, so whoever comes
// first gives the same one.
func (x *DepositTx) Open(ctx context.Context, key, account string, from inbox.Source) error {
	id := "D-" + key
	if err := x.q.OpenWalletDeposit(ctx, db.OpenWalletDepositParams{EntityID: x.entity, DepositID: id, TransferID: key, WalletAccountID: account}); err != nil {
		return x.fail(err)
	}
	return x.fail(x.q.AddWalletDepositEvent(ctx, db.AddWalletDepositEventParams{EntityID: x.entity, DepositID: id, First: true, ToStatus: string(deposits.Observed),
		Actor: depositActor, SourceReference: from.Reference}))
}

// Deposit implements deposits.Tx.
func (x *DepositTx) Deposit(ctx context.Context, key string) (deposits.Deposit, error) {
	row, err := x.q.LockWalletDeposit(ctx, db.LockWalletDepositParams{EntityID: x.entity, TransferID: key})
	if errors.Is(err, pgx.ErrNoRows) {
		return deposits.Deposit{}, nil
	}
	if err != nil {
		return deposits.Deposit{}, x.fail(err)
	}
	value, _ := amount.Parse(row.Amount, 18) // The column admits nothing else.
	out := deposits.Deposit{ID: row.DepositID, Status: deposits.Status(row.Status), Asset: row.Currency, Network: row.Network, Amount: value, Provider: row.Provider, Pool: row.ProviderAccount,
		Risk: row.KytResult, Name: row.NameResult, Reasons: row.HoldReasons, Account: row.WalletAccountID + row.Found, Found: row.Found != "",
		ReportsDiffer: row.ReportsDiffer, RisksDiffer: row.RisksDiffer, RiskConfirmed: row.RiskConfirmed, RiskReported: row.RiskReported}
	if row.CounterpartyCipher != nil {
		name, err := x.vault.review.unseal(row.CounterpartyKeyVersion, payerPlace(x.entity, key), row.CounterpartyCipher)
		if err != nil {
			return deposits.Deposit{}, x.fail(err)
		}
		out.Payer = ports.NewSecret(string(name))
	}
	if out.Account == "" {
		return out, nil
	}
	who, err := x.q.LockWalletReceiver(ctx, db.LockWalletReceiverParams{EntityID: x.entity, WalletAccountID: out.Account})
	if err != nil {
		return deposits.Deposit{}, x.fail(err)
	}
	out.Active = who.Status == "ACTIVE"
	if out.Asset != "USD" {
		return out, nil // An address on a chain has no holder to compare.
	}
	closed, err := x.q.WalletReceiverClosed(ctx, db.WalletReceiverClosedParams{EntityID: x.entity, Provider: row.Provider, Destination: row.Destination})
	if err != nil {
		return deposits.Deposit{}, x.fail(err)
	}
	out.Active = out.Active && !closed
	out.Holder, err = x.holder(ctx, who.Uid)
	return out, x.fail(err)
}

// holder is the name in the last version that the provider has verified. What a bank
// calls the holder of a virtual account may be somebody else.
func (x *DepositTx) holder(ctx context.Context, uid string) (ports.Secret, error) {
	row, err := x.q.VerifiedKyc(ctx, db.VerifiedKycParams{EntityID: x.entity, Uid: uid})
	if errors.Is(err, pgx.ErrNoRows) {
		return ports.Secret{}, nil
	}
	if err != nil {
		return ports.Secret{}, err
	}
	content, err := x.vault.kyc.unseal(row.PayloadKeyVersion, kycVersionPlace(x.entity, uid, row.ApplicationID, row.Version, row.ApplicantType, row.SchemaVersion), row.PayloadCipher)
	return kyc.LegalName(row.ApplicantType, content), err
}

// Step implements deposits.Tx. The journal comes first, since the deposit names it.
func (x *DepositTx) Step(ctx context.Context, d deposits.Deposit, s deposits.Step, from inbox.Source) error {
	journal, holds := int64(0), s.To == deposits.Hold
	if s.Booked {
		var err error
		if journal, err = x.book(ctx, d, holds); err != nil {
			return err
		}
	}
	if err := x.q.AddWalletDepositEvent(ctx, db.AddWalletDepositEventParams{EntityID: x.entity, DepositID: d.ID, ToStatus: string(s.To), Actor: depositActor,
		ReasonCode: s.Reason, SourceReference: from.Reference}); err != nil {
		return x.fail(err)
	}
	var n int64
	var err error
	switch count := func(n uint32) int32 { return int32(min(n, math.MaxInt32)) }; {
	case s.Booked:
		n, err = x.q.BookWalletDeposit(ctx, db.BookWalletDepositParams{EntityID: x.entity, DepositID: d.ID, Status: string(s.To), JournalID: journal, KytResult: s.Risk, NameResult: s.Name,
			HoldReasons: append([]string{}, s.Reasons...), Holds: holds})
	case s.Confirmed != nil:
		n, err = x.q.ConfirmWalletDeposit(ctx, db.ConfirmWalletDepositParams{EntityID: x.entity, DepositID: d.ID, Status: string(s.To),
			Confirmations: count(s.Confirmed.Confirmations), RequiredConfirmations: count(s.Confirmed.Required), PolicyVersion: s.Confirmed.Policy})
	case s.Receiver != "":
		n, err = x.q.NameDepositReceiver(ctx, db.NameDepositReceiverParams{EntityID: x.entity, DepositID: d.ID, WalletAccountID: s.Receiver})
	case s.Risk != "":
		n, err = x.q.ScreenWalletDeposit(ctx, db.ScreenWalletDepositParams{EntityID: x.entity, DepositID: d.ID, KytResult: s.Risk})
	case s.Name != "":
		n, err = x.q.CompareDepositName(ctx, db.CompareDepositNameParams{EntityID: x.entity, DepositID: d.ID, NameResult: s.Name})
	case s.Amount.Sign() > 0:
		n, err = x.q.AmendWalletDeposit(ctx, db.AmendWalletDepositParams{EntityID: x.entity, DepositID: d.ID, Amount: s.Amount.String()})
	case s.Reasons != nil:
		n, err = x.q.AddDepositReasons(ctx, db.AddDepositReasonsParams{EntityID: x.entity, DepositID: d.ID, HoldReasons: s.Reasons})
	default:
		n, err = x.q.MoveWalletDeposit(ctx, db.MoveWalletDepositParams{EntityID: x.entity, DepositID: d.ID, Status: string(s.To)})
	}
	return x.one(n, err)
}

// book credits what has arrived, without what was withheld on the way. No account is
// opened here: whoever forgot one has to be told.
func (x *DepositTx) book(ctx context.Context, d deposits.Deposit, holds bool) (int64, error) {
	kind, purpose, subaccount, owner := "WALLET_DEPOSIT", "credit", "wallet_available", d.Account
	if holds {
		kind, purpose, subaccount = "WALLET_DEPOSIT_HOLD", "hold", "wallet_compliance_hold"
	}
	if owner == "" {
		owner = unmatchedOwner
	}
	accounts, err := x.q.WalletDepositAccounts(ctx, db.WalletDepositAccountsParams{EntityID: x.entity, Currency: d.Asset, ProviderAccount: d.Pool, Network: d.Network, Owner: owner, Subaccount: subaccount})
	if err == nil && (accounts.Pool == "" || accounts.Owner == "") {
		err = ErrNoAccount
	}
	if err != nil {
		return 0, x.fail(err)
	}
	value := d.Amount.String()
	posted, err := x.PostAll(ctx, []Journal{{Entity: x.entity, Kind: kind, Reference: d.ID, Purpose: purpose, Actor: depositActor,
		Lines: []Entry{{Side: "D", Account: accounts.Pool, Amount: value, Currency: d.Asset}, {Side: "C", Account: accounts.Owner, Amount: value, Currency: d.Asset}}}})
	if err != nil {
		return 0, err
	}
	return posted[0].ID, nil
}

// Unclaimed lists movements of our own that nobody has explained, by number.
func (s *Deposits) Unclaimed(ctx context.Context, after string, limit int) (out []deposits.Movement, err error) {
	err = s.store.repeat(ctx, true, func(f *Facts) error {
		out = nil
		rows, err := f.q.UnclaimedMovements(ctx, db.UnclaimedMovementsParams{EntityID: s.entity, After: after, Page: page(limit)})
		for _, r := range rows {
			value, _ := amount.Parse(r.Amount, 18)
			out = append(out, deposits.Movement{Account: deposits.Account{Provider: r.Provider, Environment: r.Environment, Number: r.ProviderAccount}, Transfer: r.TransferID, Asset: r.Asset,
				Network: r.Network, Kind: r.Kind, Place: r.Place, Amount: value, At: moment(r.OccurredAt)})
		}
		return err
	})
	return out, err
}
