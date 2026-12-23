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

// Provider calls may take effect although the reply is lost. After any error
// other than ports.ErrInvalid, look the original number up.
//
// InitiateWirePayout pays a payout_id at most once. A repeated call with equal
// content returns the current observation of the original.
type Provider interface {
	OpenVirtualAccount(context.Context, AccountRequest) (VirtualAccount, error)
	QueryAccount(ctx context.Context, vendorRef string) (VirtualAccount, error)
	InitiateWirePayout(context.Context, WirePayoutRequest) (PayoutObservation, error)
	QueryPayout(ctx context.Context, payoutID string) (PayoutObservation, error)
	ListBalancesAndTransfers(context.Context, Cursor) (StatementPage, error)
	VerifyWebhook(ports.SignedPayload) (WebhookEvent, error)
}

type AccountRequest struct {
	ports.Redacted
	RequestID     string
	CustomerRef   string // The wallet account. One customer has one open account per currency.
	ApplicantType string
	HolderName    string
	Currency      string
	KYCRef        string // The approved review at the KYC provider.
}

func (r AccountRequest) Valid() bool {
	return orders.ValidID(r.RequestID) && orders.ValidID(r.CustomerRef) && r.HolderName != "" && r.Currency == "USD" && r.KYCRef != "" &&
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
	HolderName, BankName             string
	AccountNumber                    string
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
	HolderName    string
	BankName      string
	AccountNumber string
	RoutingNumber string // USD_ABA only
	SwiftCode     string // USD_SWIFT only
	ChargeBearer  string // SHA or OUR, USD_SWIFT only
	Reference     string
}

// Valid checks the shape. The payout use case has already validated the
// routing number and the policy limits.
func (r WirePayoutRequest) Valid() bool {
	if !orders.ValidID(r.PayoutID) || r.Amount.Asset != "USD" || !r.Amount.Valid() || r.Amount.Value.Sign() == 0 ||
		r.HolderName == "" || r.BankName == "" || r.AccountNumber == "" {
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

// WebhookEvent fills the one field that Kind names. TRANSFER covers deposits
// and bank returns.
type WebhookEvent struct {
	Delivery ports.Delivery
	Kind     ports.EventKind
	Account  VirtualAccount
	Payout   PayoutObservation
	Transfer ports.Transfer
}
