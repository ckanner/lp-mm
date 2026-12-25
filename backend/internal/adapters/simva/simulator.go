// Package simva is a scripted, in-memory virtual account provider. It has no
// network access and is never a fallback for a missing provider.
package simva

import (
	"context"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/fiatrail"
	"github.com/ckanner/lp-mm/backend/internal/ports/simkit"
)

const (
	Provider = "simva"
	Account  = "simva-pool"
)

// Operation names for FailNext and Calls.
const (
	OpOpen      = "open"
	OpFind      = "find"
	OpQuery     = simkit.OpQuery
	OpPayout    = simkit.OpPayout
	OpStatement = simkit.OpStatement
	OpTransfer  = simkit.OpTransfer
)

var dollars = simkit.Pool{Asset: "USD"}

type Config struct {
	Now      func() time.Time
	Next     func(kind string) string
	Keys     []ports.WebhookKey
	PageSize int
	Opening  amount.Decimal
}

type customer struct{ ref, currency string }

type opened struct {
	request fiatrail.AccountRequest
	account *fiatrail.VirtualAccount
}

type Simulator struct {
	*simkit.Treasury
	requests  map[string]opened
	customers map[customer]opened // The pending or open account.
	accounts  map[string]*fiatrail.VirtualAccount
}

func New(cfg Config) (*Simulator, error) {
	core, err := simkit.NewCore(cfg.Now, cfg.Next)
	if err != nil {
		return nil, err
	}
	hooks, err := simkit.NewHooks(core, Provider, cfg.Keys...)
	if err != nil {
		return nil, err
	}
	funds, err := simkit.NewTreasury(hooks, Account, cfg.PageSize, simkit.Opening{Pool: dollars, Posted: cfg.Opening})
	if err != nil {
		return nil, err
	}
	return &Simulator{Treasury: funds, requests: make(map[string]opened), customers: make(map[customer]opened), accounts: make(map[string]*fiatrail.VirtualAccount)}, nil
}

// OpenVirtualAccount returns the original account for a repeated request, and
// also for a new request number about a customer who already has one.
func (s *Simulator) OpenVirtualAccount(ctx context.Context, in fiatrail.AccountRequest) (fiatrail.VirtualAccount, error) {
	if !in.Valid() {
		return fiatrail.VirtualAccount{}, ports.ErrInvalid
	}
	var out fiatrail.VirtualAccount
	err := s.Call(ctx, OpOpen, func() error {
		who := customer{in.CustomerRef, in.Currency}
		old, found := s.requests[in.RequestID]
		if !found {
			old, found = s.customers[who]
			old.request.RequestID = in.RequestID
		}
		if !found {
			old = opened{in, &fiatrail.VirtualAccount{VendorRef: s.NextID("va"), CustomerRef: in.CustomerRef, Currency: in.Currency,
				State: fiatrail.AccountPending, HolderName: in.HolderName, At: s.Now()}}
			s.customers[who], s.accounts[old.account.VendorRef] = old, old.account
			s.Emit(ports.EventAccount, frame(*old.account))
		}
		if old.request != in {
			return ports.ErrConflict
		}
		s.requests[in.RequestID] = old
		out = *old.account
		return nil
	})
	if err != nil {
		return fiatrail.VirtualAccount{}, err
	}
	return out, nil
}

// FindAccount looks a request number up. It is the first step after a lost
// reply, when the caller has no VendorRef yet.
func (s *Simulator) FindAccount(ctx context.Context, requestID string) (fiatrail.VirtualAccount, error) {
	var out fiatrail.VirtualAccount
	err := s.Call(ctx, OpFind, func() error {
		old, found := s.requests[requestID]
		if !found {
			return ports.ErrNotFound
		}
		out = *old.account
		return nil
	})
	if err != nil {
		return fiatrail.VirtualAccount{}, err
	}
	return out, nil
}

func (s *Simulator) QueryAccount(ctx context.Context, vendorRef string) (fiatrail.VirtualAccount, error) {
	out := fiatrail.VirtualAccount{VendorRef: vendorRef}
	err := s.Call(ctx, OpQuery, func() error {
		a := s.accounts[vendorRef]
		if a == nil {
			return ports.ErrNotFound
		}
		out = *a
		return nil
	})
	if err != nil {
		return fiatrail.VirtualAccount{VendorRef: vendorRef}, err
	}
	return out, nil
}

// Approve opens a pending account. The bank details are fictional: no real
// bank has the routing number, and 0 in the BIC location marks a test code.
func (s *Simulator) Approve(vendorRef string) error {
	return s.decide(vendorRef, func(a *fiatrail.VirtualAccount) {
		a.State, a.BankName, a.AccountNumber = fiatrail.AccountOpen, "Simulated Bank", ports.NewSecret(s.NextID("acct"))
		a.RoutingNumber, a.SwiftCode, a.Reference = "999999992", "ZZZZUS00", a.VendorRef
	})
}

// Decline ends the request. The customer may apply again under a new number.
func (s *Simulator) Decline(vendorRef, reason string) error {
	return s.decide(vendorRef, func(a *fiatrail.VirtualAccount) {
		a.State, a.Reason = fiatrail.AccountRejected, reason
		delete(s.customers, customer{a.CustomerRef, a.Currency})
	})
}

func (s *Simulator) decide(vendorRef string, change func(*fiatrail.VirtualAccount)) error {
	return s.Script(func() error {
		a := s.accounts[vendorRef]
		if a == nil {
			return ports.ErrNotFound
		}
		if a.State.Final() {
			return ports.ErrConflict
		}
		change(a)
		a.At = s.Now()
		s.Emit(ports.EventAccount, frame(*a))
		return nil
	})
}

func (s *Simulator) InitiateWirePayout(ctx context.Context, in fiatrail.WirePayoutRequest) (fiatrail.PayoutObservation, error) {
	return s.Initiate(ctx, simkit.Intent{PayoutID: in.PayoutID, Network: in.Rail, Counterparty: in.HolderName, Target: in.Target(),
		Pool: dollars, Cost: dollars, Amount: in.Amount.Value, Content: in, Malformed: !in.Valid()})
}

// Freeze sets the part of the pool the bank holds back.
func (s *Simulator) Freeze(value amount.Decimal) error { return s.Treasury.Freeze(dollars, value) }

// Wire is one incoming transfer. Originator is the name the sending bank
// reports. Whether it matches the holder is for the caller to decide.
type Wire struct {
	VendorRef, Rail, Originator, TxID string
	Line                              uint32
	Amount                            amount.Decimal
}

func (s *Simulator) Deliver(w Wire) (ports.TransferID, error) {
	var out ports.TransferID
	err := s.Script(func() (err error) {
		a := s.accounts[w.VendorRef]
		if a == nil || a.State != fiatrail.AccountOpen || w.Originator == "" {
			return ports.ErrInvalid
		}
		out, err = s.Receive(simkit.Arrival{Pool: dollars, Network: w.Rail, TxID: w.TxID, Line: w.Line, Counterparty: ports.NewSecret(w.Originator),
			Destination: w.VendorRef, Amount: w.Amount})
		return err
	})
	return out, err
}

// accountFrame names every field on purpose: a VirtualAccount encodes as
// redacted text.
type accountFrame struct {
	VendorRef     string                `json:"vendor_ref"`
	CustomerRef   string                `json:"customer_ref"`
	Currency      string                `json:"currency"`
	State         fiatrail.AccountState `json:"state"`
	HolderName    string                `json:"holder_name"`
	BankName      string                `json:"bank_name,omitempty"`
	AccountNumber string                `json:"account_number,omitempty"`
	RoutingNumber string                `json:"routing_number,omitempty"`
	SwiftCode     string                `json:"swift_code,omitempty"`
	Reference     string                `json:"reference,omitempty"`
	Reason        string                `json:"reason,omitempty"`
	At            time.Time             `json:"at"`
}

func frame(a fiatrail.VirtualAccount) accountFrame {
	return accountFrame{a.VendorRef, a.CustomerRef, a.Currency, a.State, a.HolderName.Reveal(), a.BankName, a.AccountNumber.Reveal(),
		a.RoutingNumber, a.SwiftCode, a.Reference, a.Reason, a.At}
}

func (w accountFrame) account() fiatrail.VirtualAccount {
	return fiatrail.VirtualAccount{VendorRef: w.VendorRef, CustomerRef: w.CustomerRef, Currency: w.Currency, State: w.State,
		HolderName: ports.NewSecret(w.HolderName), BankName: w.BankName, AccountNumber: ports.NewSecret(w.AccountNumber),
		RoutingNumber: w.RoutingNumber, SwiftCode: w.SwiftCode, Reference: w.Reference, Reason: w.Reason, At: w.At}
}

func (s *Simulator) VerifyWebhook(p ports.SignedPayload) (fiatrail.WebhookEvent, error) {
	f, err := s.Open(p)
	if err != nil {
		return fiatrail.WebhookEvent{Delivery: f.Delivery}, err
	}
	out := fiatrail.WebhookEvent{Delivery: f.Delivery, Kind: f.Kind}
	switch f.Kind {
	case ports.EventAccount:
		var w accountFrame
		err = f.Into(&w)
		out.Account = w.account()
		if out.Account.VendorRef == "" || out.Account.State != fiatrail.AccountPending && !out.Account.State.Final() {
			err = ports.ErrMalformed
		}
	case ports.EventPayout:
		out.Payout, err = f.Payout()
	case ports.EventTransfer:
		out.Transfer, err = f.Transfer()
	default:
		err = ports.ErrMalformed
	}
	if err != nil {
		return fiatrail.WebhookEvent{Delivery: f.Delivery}, err
	}
	return out, nil
}
