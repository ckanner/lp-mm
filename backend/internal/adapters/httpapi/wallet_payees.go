package httpapi

import (
	"context"
	"encoding/json"
	"net/url"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
	"google.golang.org/protobuf/proto"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/payees"
	auth "github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/gen/wallet"
	routes "github.com/ckanner/lp-mm/backend/internal/gen/walletroutes"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Payees are the use cases of payees.Service.
type Payees interface {
	Mail(ctx context.Context, from auth.Origin, who auth.Session, label string, t payees.Target) (time.Time, error)
	Add(context.Context, auth.Origin, auth.Session, payees.Request) (payees.Payee, error)
	List(ctx context.Context, who auth.Session, after string, limit int) (payees.Page, error)
	Lookup(ctx context.Context, who auth.Session, number string) (payees.Payee, error)
	Delete(ctx context.Context, from auth.Origin, who auth.Session, id string) error
}

const (
	payeeMailRoute   = routes.SendBeneficiaryMailMethod + " " + routes.SendBeneficiaryMailPath
	addPayeeRoute    = routes.AddBeneficiaryMethod + " " + routes.AddBeneficiaryPath
	payeesRoute      = routes.ListBeneficiariesMethod + " " + routes.ListBeneficiariesPath
	findPayeeRoute   = routes.LookupBeneficiaryMethod + " " + routes.LookupBeneficiaryPath
	deletePayeeRoute = routes.DeleteBeneficiaryMethod + " " + routes.DeleteBeneficiaryPath
)

// wanted reads the one target of a decoded request.
func wanted(bank *wallet.BankTarget, chain *wallet.ChainTarget) payees.Target {
	if chain != nil {
		return payees.Target{Rail: chain.Network, Number: chain.Address}
	}
	return payees.Target{Rail: bank.GetRail(), Holder: bank.GetHolderName(), Bank: bank.GetBankName(), Number: bank.GetAccountNumber(), Code: bank.GetRoutingNumber() + bank.GetSwiftCode()}
}

func (w Wallet) mailPayee(ctx context.Context, c *app.RequestContext, from auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	var in wallet.BeneficiaryMailRequest
	if err := w.decode(c, &in); err != nil {
		return nil, err
	}
	return accepted(w.Payees.Mail(ctx, from, who, in.Label, wanted(in.GetBank(), in.GetChain())))
}

func (w Wallet) addPayee(ctx context.Context, c *app.RequestContext, from auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	var in wallet.BeneficiaryRequest
	if err := w.decode(c, &in); err != nil {
		return nil, err
	}
	return saved(w.Payees.Add(ctx, from, who, payees.Request{Number: in.ClientBeneficiaryId, Label: in.Label, Target: wanted(in.GetBank(), in.GetChain()),
		FundPassword: ports.NewSecret(in.FundPassword), Code: ports.NewSecret(in.Otp), Token: ports.NewSecret(in.MailToken)}))
}

func saved(p payees.Payee, err error) (proto.Message, error) {
	if err != nil {
		return nil, err
	}
	return beneficiary(p), nil
}

func beneficiary(p payees.Payee) *wallet.Beneficiary {
	return &wallet.Beneficiary{BeneficiaryId: p.ID, Label: p.Label, Currency: p.Currency, Rail: p.Rail, HolderName: p.Holder, BankName: p.Bank, DisplayTarget: p.Shown, Verified: p.Verified,
		CreatedAt: instant(p.CreatedAt), ClientBeneficiaryId: known(p.Number), DeletedAt: known(instant(p.DeletedAt))}
}

func (w Wallet) listPayees(ctx context.Context, c *app.RequestContext, _ auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	var in wallet.BeneficiaryFilter
	if err := w.filter(string(c.URI().QueryString()), &in); err != nil {
		return nil, err
	}
	page, err := w.Payees.List(ctx, who, in.GetCursor(), int(in.GetLimit()))
	if err != nil {
		return nil, err
	}
	out := &wallet.BeneficiaryPage{NextCursor: page.Next}
	for _, p := range page.Items {
		out.Items = append(out.Items, beneficiary(p))
	}
	return out, nil
}

// filter reads the address like a body, so the contract judges both alike. Only the
// limit is a number.
func (w Wallet) filter(query string, in proto.Message) error {
	all, err := url.ParseQuery(query)
	if err != nil {
		return auth.ErrInvalid
	}
	fields := map[string]any{}
	for name, values := range all {
		if len(values) != 1 {
			return auth.ErrInvalid
		}
		fields[name] = values[0]
		if name == "limit" {
			fields[name] = json.RawMessage(values[0])
		}
	}
	body, err := json.Marshal(fields)
	if err != nil || w.Decode(body, in) != nil {
		return auth.ErrInvalid
	}
	return nil
}

// named reads the one part of a path like a body, so that no other spelling of a number
// gets any further.
func (w Wallet) named(name string, c *app.RequestContext, in proto.Message) error {
	body, _ := json.Marshal(map[string]string{name: c.Param(name)}) // Texts only.
	if w.Decode(body, in) != nil {
		return auth.ErrInvalid
	}
	return nil
}

func (w Wallet) findPayee(ctx context.Context, c *app.RequestContext, _ auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	var in wallet.ClientBeneficiaryLookup
	if err := w.named("clientBeneficiaryId", c, &in); err != nil {
		return nil, err
	}
	return saved(w.Payees.Lookup(ctx, who, in.ClientBeneficiaryId))
}

func (w Wallet) deletePayee(ctx context.Context, c *app.RequestContext, from auth.Origin, _ authn.Ticket, who auth.Session) (proto.Message, error) {
	var in wallet.BeneficiaryLookup
	if err := w.named("beneficiaryId", c, &in); err != nil {
		return nil, err
	}
	return nil, w.Payees.Delete(ctx, from, who, in.BeneficiaryId)
}
