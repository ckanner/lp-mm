// Package fiatrail describes a virtual account provider: opening accounts,
// sending wires and reading statements.
package fiatrail

import (
	"context"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

type (
	PayoutObservation = ports.PayoutObservation
	StatementPage     = ports.StatementPage
	Cursor            = ports.Cursor
)

// Provider calls may take effect although the reply is lost. After any error,
// look the original number up. ports.ErrInvalid proves only that this call sent
// nothing.
//
// After an unknown OpenVirtualAccount, call FindAccount with the RequestID
// first. If that is unknown too, repeat the request under the same number.
//
// InitiateWirePayout pays a payout_id at most once. A repeated call with equal
// content returns the current observation of the original.
type Provider interface {
	OpenVirtualAccount(context.Context, AccountRequest) (VirtualAccount, error)
	// FindAccount returns the result of one RequestID. Finding nothing is
	// ports.ErrNotFound and no rejection.
	FindAccount(ctx context.Context, requestID string) (VirtualAccount, error)
	QueryAccount(ctx context.Context, vendorRef string) (VirtualAccount, error)
	InitiateWirePayout(context.Context, WirePayoutRequest) (PayoutObservation, error)
	QueryPayout(ctx context.Context, payoutID string) (PayoutObservation, error)
	ListBalancesAndTransfers(context.Context, Cursor) (StatementPage, error)
	// QueryTransfer returns one movement as the statement lists it, also while it
	// is not final. ports.ErrNotFound does not mean that it was taken back.
	QueryTransfer(context.Context, ports.TransferID) (ports.Transfer, error)
	VerifyWebhook(ports.SignedPayload) (WebhookEvent, error)
}

type AccountRequest struct {
	ports.Redacted
	RequestID     string
	CustomerRef   string // The wallet account. One customer has one open account per currency.
	ApplicantType string
	HolderName    ports.Secret
	Currency      string
	KYCRef        string // The approved review at the KYC provider.
}

func (r AccountRequest) Valid() bool {
	return orders.ValidID(r.RequestID) && orders.ValidID(r.CustomerRef) && r.HolderName != (ports.Secret{}) && r.Currency == "USD" && r.KYCRef != "" &&
		(r.ApplicantType == "INDIVIDUAL" || r.ApplicantType == "BUSINESS")
}

type AccountState string

const (
	AccountUnknown  AccountState = ""
	AccountPending  AccountState = "PENDING"
	AccountOpen     AccountState = "OPEN"
	AccountRejected AccountState = "REJECTED"
)

func (s AccountState) Final() bool { return s == AccountOpen || s == AccountRejected }

// VirtualAccount has bank details only while it is open.
type VirtualAccount struct {
	ports.Redacted
	VendorRef, CustomerRef, Currency string
	State                            AccountState
	HolderName, AccountNumber        ports.Secret
	BankName                         string
	RoutingNumber, SwiftCode         string
	Reference                        string
	Reason                           string
	At                               time.Time
}

type WirePayoutRequest struct {
	ports.Redacted
	PayoutID      string
	Rail          string // USD_ABA or USD_SWIFT
	Amount        ports.Money
	HolderName    ports.Secret
	BankName      string
	AccountNumber ports.Secret
	RoutingNumber string // USD_ABA only
	SwiftCode     string // USD_SWIFT only
	ChargeBearer  string // SHA or OUR, USD_SWIFT only
	Reference     string
}

// Valid checks the shape. The payout use case has already validated the
// routing number and the policy limits.
func (r WirePayoutRequest) Valid() bool {
	if !orders.ValidID(r.PayoutID) || r.Amount.Asset != "USD" || !r.Amount.Valid() || r.Amount.Value.Sign() == 0 ||
		r.HolderName == (ports.Secret{}) || r.BankName == "" || r.AccountNumber == (ports.Secret{}) {
		return false
	}
	switch r.Rail {
	case "USD_ABA":
		return r.RoutingNumber != "" && r.SwiftCode == "" && r.ChargeBearer == ""
	case "USD_SWIFT":
		return r.RoutingNumber == "" && r.SwiftCode != "" && (r.ChargeBearer == "SHA" || r.ChargeBearer == "OUR")
	}
	return false
}

// Target identifies the receiving account in every observation of this payout.
// Names are compared without letter case and extra blanks. It is empty if a part
// of it is missing.
func (r WirePayoutRequest) Target() ports.Secret {
	holder, bank := ports.PlainName(r.HolderName.Reveal()), ports.PlainName(r.BankName)
	if r.Rail == "" || holder == "" || bank == "" || r.AccountNumber == (ports.Secret{}) || r.RoutingNumber+r.SwiftCode == "" {
		return ports.Secret{}
	}
	return ports.Canonical(r.Rail, holder, bank, r.AccountNumber.Reveal(), r.RoutingNumber, r.SwiftCode)
}

// WebhookEvent fills the one field that Kind names. TRANSFER covers deposits
// and bank returns.
type WebhookEvent struct {
	Delivery ports.Delivery
	Kind     ports.EventKind
	Account  VirtualAccount
	Payout   PayoutObservation
	Transfer ports.Transfer
}
