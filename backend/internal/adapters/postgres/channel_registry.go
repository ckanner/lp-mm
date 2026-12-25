package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/deposits"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// Enter implements deposits.Registry.
func (x *CaseTx) Enter(ctx context.Context, r deposits.Registration) (bool, error) {
	n, err := x.q.AddChannelRegistration(ctx, db.AddChannelRegistrationParams{EntityID: x.entity, Request: r.Request, Kind: r.Kind, Content: r.Content, RequestedBy: r.By})
	return n == 1, x.fail(request(err))
}

// Registration implements deposits.Registry.
func (x *CaseTx) Registration(ctx context.Context, number, content string) (deposits.Registration, bool, error) {
	row, err := x.q.LockChannelRegistration(ctx, db.LockChannelRegistrationParams{EntityID: x.entity, Request: number, Same: content})
	if errors.Is(err, pgx.ErrNoRows) {
		err = deposits.ErrNoProposal
	}
	return deposits.Registration{Request: number, By: row.RequestedBy, Kind: row.Kind, Content: row.Content, Status: deposits.CaseStatus(row.Status), DecidedBy: row.DecidedBy, Decision: row.DecisionRequest,
		Reason: row.ReturnReason}, row.Same, x.fail(err)
}

// Decide implements deposits.Registry.
func (x *CaseTx) Decide(ctx context.Context, number string, to deposits.CaseStatus, by, decision, reason string) error {
	n, err := x.q.DecideChannelRegistration(ctx, db.DecideChannelRegistrationParams{EntityID: x.entity, Request: number, Status: string(to), DecidedBy: by, DecisionRequest: decision, ReturnReason: reason})
	return x.one(n, request(err))
}

// Apply implements deposits.Registry. The database compares the row with what was
// approved, and refuses a place of a customer.
func (x *CaseTx) Apply(ctx context.Context, r deposits.Registration) error {
	switch r.Kind {
	case "channel_accounts":
		return x.one(x.q.ApplyChannelAccount(ctx, db.ApplyChannelAccountParams{EntityID: x.entity, Request: r.Request}))
	case "channel_own_receivers":
		return x.one(x.q.ApplyOwnReceiver(ctx, db.ApplyOwnReceiverParams{EntityID: x.entity, Request: r.Request}))
	}
	return x.one(x.q.ApplyDepositPolicy(ctx, db.ApplyDepositPolicyParams{EntityID: x.entity, Request: r.Request}))
}

// Receiver implements deposits.Registry.
func (x *CaseTx) Receiver(ctx context.Context, id string) (deposits.Receiver, error) {
	row, err := x.q.OwnReceiver(ctx, db.OwnReceiverParams{EntityID: x.entity, ReceiverID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		err = deposits.ErrNoReceiver
	}
	return deposits.Receiver{Account: deposits.Account{Provider: row.Provider, Environment: row.Environment, Number: row.ProviderAccount}, Network: row.Network, Location: row.Location, Asset: row.Asset,
		Vault: row.Vault, Pool: row.PoolKey}, x.fail(err)
}

// Unmatched implements deposits.Registry.
func (x *CaseTx) Unmatched(ctx context.Context, receiver string) ([]string, error) {
	keys, err := x.q.UnmatchedAtReceiver(ctx, db.UnmatchedAtReceiverParams{EntityID: x.entity, ReceiverID: receiver})
	return keys, x.fail(err)
}
