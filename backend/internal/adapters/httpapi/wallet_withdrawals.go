package httpapi

import (
	"context"
	"strconv"

	"github.com/cloudwego/hertz/pkg/app"
	"google.golang.org/protobuf/proto"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	auth "github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/app/withdrawals"
	"github.com/ckanner/lp-mm/backend/internal/gen/wallet"
	routes "github.com/ckanner/lp-mm/backend/internal/gen/walletroutes"
)

// Withdrawals are the use cases of withdrawals.Service.
type Withdrawals interface {
	Preview(context.Context, auth.Session, withdrawals.Ask) (withdrawals.Quote, error)
	Read(ctx context.Context, who auth.Session, id string) (withdrawals.Order, error)
	Lookup(ctx context.Context, who auth.Session, number string) (withdrawals.Order, error)
}

const (
	previewRoute        = routes.PreviewWithdrawalMethod + " " + routes.PreviewWithdrawalPath
	readWithdrawalRoute = routes.ReadWithdrawalMethod + " " + routes.ReadWithdrawalPath
	findWithdrawalRoute = routes.LookupWithdrawalMethod + " " + routes.LookupWithdrawalPath
)

func (w Wallet) previewWithdrawal(ctx context.Context, c *app.RequestContext, _ auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	var in wallet.WithdrawalPreviewRequest
	if err := w.decode(c, &in); err != nil {
		return nil, err
	}
	q, err := w.Withdrawals.Preview(ctx, who, withdrawals.Ask{Rail: in.Rail, Amount: in.Amount, Bearer: in.GetChargeBearer()})
	if err != nil {
		return nil, err
	}
	return &wallet.WithdrawalPreview{Rail: q.Rail, Currency: q.Currency(), RequestedAmount: q.Requested.String(), FeeAmount: q.Fee.String(), NetAmount: q.Net.String(),
		Minimum: q.Least.String(), Maximum: q.Most.String(), FeeRevision: strconv.FormatInt(q.Revision, 10), ChargeBearer: known(q.Bearer)}, nil
}

func (w Wallet) readWithdrawal(ctx context.Context, c *app.RequestContext, _ auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	var in wallet.WithdrawalLookup
	if err := w.named("withdrawalId", c, &in); err != nil {
		return nil, err
	}
	return withdrawal(w.Withdrawals.Read(ctx, who, in.WithdrawalId))
}

func (w Wallet) findWithdrawal(ctx context.Context, c *app.RequestContext, _ auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	var in wallet.ClientWithdrawalLookup
	if err := w.named("clientWithdrawalId", c, &in); err != nil {
		return nil, err
	}
	return withdrawal(w.Withdrawals.Lookup(ctx, who, in.ClientWithdrawalId))
}

func withdrawal(o withdrawals.Order, err error) (proto.Message, error) {
	if err != nil {
		return nil, err
	}
	return &wallet.Withdrawal{WithdrawalId: o.ID, ClientWithdrawalId: o.Number, Currency: o.Currency, Rail: o.Rail, DisplayTarget: o.Shown, ChargeBearer: known(o.Bearer),
		RequestedAmount: o.Requested.String(), FeeAmount: o.Fee.String(), NetAmount: o.Net.String(), SettledAmount: o.Settled.String(), ChargedFeeAmount: o.Charged.String(),
		RefundedAmount: o.Refunded.String(), ReturnedAmount: o.Returned.String(), DisplayStatus: o.Display(), DetailStatus: o.Detail(), FailureReasonCode: known(o.Failure),
		CreatedAt: instant(o.CreatedAt), CompletedAt: known(instant(o.CompletedAt))}, nil
}
