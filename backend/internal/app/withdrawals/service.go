// Package withdrawals takes the orders of the wallet customers to be paid out. It
// freezes money and sends none.
package withdrawals

import (
	"context"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/payees"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/app/walletpolicy"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

var (
	ErrHalted = walletauth.Refusal{Code: "WITHDRAWALS_HALTED"}
	ErrOwing  = walletauth.Refusal{Code: "OUTSTANDING_DUE"}
)

// Ask is an amount for one rail. Bearer says who pays the banks on the way, for SWIFT only.
type Ask struct{ Rail, Bearer, Amount string }

// Currency is what the rail pays.
func (a Ask) Currency() string { return payees.Target{Rail: a.Rail}.Currency() }

// Terms are what a rail takes now. Both limits are for what is asked, not for what arrives.
type Terms struct {
	Revision                 int64
	Fixed, Rate, Least, Most amount.Decimal
}

// Quote is what an amount costs. Net arrives.
type Quote struct {
	Ask
	Terms
	Requested, Fee, Net amount.Decimal
}

// Price judges an amount by the terms of now.
func (a Ask) Price(t Terms) (Quote, error) {
	currency := a.Currency()
	asked, err := amount.ParsePositive(a.Amount, amount.CashScale(currency))
	if err != nil {
		return Quote{}, walletauth.ErrInvalid
	}
	if asked.Cmp(t.Least) < 0 {
		return Quote{}, walletauth.Refusal{Code: "AMOUNT_BELOW_MINIMUM", Limit: t.Least.String(), Currency: currency}
	}
	if asked.Cmp(t.Most) > 0 {
		return Quote{}, walletauth.Refusal{Code: "AMOUNT_ABOVE_MAXIMUM", Limit: t.Most.String(), Currency: currency}
	}
	fee, err := walletpolicy.Fee(currency, asked, t.Fixed, t.Rate)
	net, tooLong := asked.Sub(fee)
	// The database lets nobody publish a fee that takes everything.
	if err != nil || tooLong != nil || net.Sign() <= 0 {
		return Quote{}, walletauth.ErrUnavailable
	}
	return Quote{Ask: a, Terms: t, Requested: asked, Fee: fee, Net: net}, nil
}

// Order is a withdrawal as its customer sees it.
type Order struct {
	ports.Redacted
	ID, Number, Rail, Bearer, Currency, Shown string
	Requested, Fee, Net                       amount.Decimal
	Settled, Charged, Refunded, Returned      amount.Decimal
	Status, Failure                           string
	CreatedAt, CompletedAt                    time.Time
}

// Detail is the state in the words of the contract. A payment that the bank sent back
// leaves the order completed.
func (o Order) Detail() string {
	if o.Status == "COMPLETED" && o.Returned.Sign() > 0 {
		return "BOUNCED_RECORDED"
	}
	return o.Status
}

// Display is the short state for a list.
func (o Order) Display() string {
	switch o.Status {
	case "COMPLETED", "PARTIAL_REFUNDED":
		return "COMPLETED"
	case "REJECTED_REFUNDED", "FAILED_REFUNDED":
		return "FAILED"
	}
	return "PROCESSING"
}

// Store keeps the orders. Every method is one transaction.
type Store interface {
	// Quote prices an amount for a customer who could withdraw right now, if this
	// installation serves the rail at all. It takes no lock and leaves nothing behind.
	Quote(ctx context.Context, who walletauth.Session, a Ask, served bool) (Quote, error)
	// Order finds one by its number here or by that of the customer.
	Order(ctx context.Context, uid, id, number string) (Order, error)
	// FindWithdrawal looks for the number first, and then whether the customer may
	// withdraw anything at all. Until it is certain that the number is free, a failure
	// is RESULT_UNKNOWN. A refusal means that this request has frozen nothing.
	FindWithdrawal(ctx context.Context, from walletauth.Origin, who walletauth.Session, e Entry) (o Order, found bool, err error)
	// AddWithdrawal looks once more under the same lock that it freezes the money under.
	AddWithdrawal(ctx context.Context, from walletauth.Origin, who walletauth.Session, e Entry, proof walletauth.Proof) (o Order, found bool, err error)
}

type Service struct {
	Store Store
	// Rails are those that this installation can pay on. Without a provider there are
	// none, and nothing is ever frozen for one.
	Rails map[string]bool
	Funds walletauth.Prover
	// Target reads a typed target as it is saved, with what it fails.
	Target func(label string, t payees.Target) (payees.Entry, error)
	Gate   *walletauth.Gate // The one of the payout targets.
}

// Preview shares the room of the numbered requests. It is no reason to turn away an order of
// the same customer that comes meanwhile.
func (s Service) Preview(ctx context.Context, who walletauth.Session, a Ask) (Quote, error) {
	leave := s.Gate.Enter("preview/" + who.UID)
	if leave == nil {
		return Quote{}, walletauth.ErrUnavailable
	}
	defer leave()
	return s.Store.Quote(ctx, who, a, s.Rails[a.Rail])
}

func (s Service) Read(ctx context.Context, who walletauth.Session, id string) (Order, error) {
	return s.Store.Order(ctx, who.UID, id, "")
}

// Lookup finds an order by the number that the customer has given it. Nothing limits it.
func (s Service) Lookup(ctx context.Context, who walletauth.Session, number string) (Order, error) {
	return s.Store.Order(ctx, who.UID, "", number)
}
