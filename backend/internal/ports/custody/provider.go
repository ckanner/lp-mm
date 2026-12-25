// Package custody describes a chain custodian: deposit addresses, token
// payouts and statements per network and vault.
package custody

import (
	"context"
	"slices"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/address"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

type (
	PayoutObservation = ports.PayoutObservation
	StatementPage     = ports.StatementPage
	Cursor            = ports.Cursor
)

var networks = []string{"ERC20", "TRC20", "SOL"}

// Networks lists the payout rails. Each has its own deposit addresses, token
// inventory and native gas asset.
func Networks() []string { return slices.Clone(networks) }

// Provider has the same lost-reply and at-most-once rules as fiatrail.Provider.
// Allocating again for the same customer and network returns the same address.
type Provider interface {
	AllocateDepositAddress(context.Context, AddressRequest) (DepositAddress, error)
	InitiateCryptoPayout(context.Context, CryptoPayoutRequest) (PayoutObservation, error)
	QueryPayout(ctx context.Context, payoutID string) (PayoutObservation, error)
	ListBalancesAndTransfers(context.Context, Cursor) (StatementPage, error)
	// QueryTransfer returns one movement as the statement lists it, also while it
	// is not final. ports.ErrNotFound does not mean that it was taken back.
	QueryTransfer(context.Context, ports.TransferID) (ports.Transfer, error)
	VerifyWebhook(ports.SignedPayload) (WebhookEvent, error)
}

type AddressRequest struct {
	RequestID, CustomerRef, Asset, Network string
}

func (r AddressRequest) Valid() bool {
	return orders.ValidID(r.RequestID) && orders.ValidID(r.CustomerRef) && r.Asset == "USDT" && slices.Contains(networks, r.Network)
}

type DepositAddress struct {
	RequestID, CustomerRef, Asset, Network string
	Address                                string
	At                                     time.Time
}

type CryptoPayoutRequest struct {
	PayoutID string
	Network  string
	Address  string
	Amount   ports.Money
}

func (r CryptoPayoutRequest) Valid() bool {
	return orders.ValidID(r.PayoutID) && r.Amount.Valid() && r.Amount.Value.Sign() > 0 &&
		address.ValidWallet(r.Amount.Asset, r.Network, r.Address)
}

// Target identifies the receiving address in every observation of this payout.
// It is empty if a part of it is missing.
func (r CryptoPayoutRequest) Target() ports.Secret {
	if r.Network == "" || r.Address == "" {
		return ports.Secret{}
	}
	return ports.Canonical(r.Network, r.Address)
}

// WebhookEvent fills Payout for PAYOUT, and Transfer for TRANSFER and
// SCREENING. A screening result may arrive before the transfer itself.
type WebhookEvent struct {
	Delivery ports.Delivery
	Kind     ports.EventKind
	Payout   PayoutObservation
	Transfer ports.Transfer
}
