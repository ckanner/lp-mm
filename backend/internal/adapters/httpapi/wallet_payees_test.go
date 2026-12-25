package httpapi

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/payees"
	auth "github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/wallet"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// mailed is what the use case of the letter was asked.
type mailed struct {
	Label  string
	Target payees.Target
}

func (k *clerk) Mail(_ context.Context, from auth.Origin, who auth.Session, label string, to payees.Target) (time.Time, error) {
	return walletNow, k.ask("target mail", from, who, mailed{label, to})
}

func (k *clerk) Add(_ context.Context, from auth.Origin, who auth.Session, in payees.Request) (payees.Payee, error) {
	return k.payee, k.ask("add target", from, who, in)
}

func (k *clerk) List(_ context.Context, who auth.Session, after string, limit int) (payees.Page, error) {
	return payees.Page{Items: []payees.Payee{k.payee, k.payee}, Next: "next"}, k.ask("targets", auth.Origin{}, who, [2]any{after, limit})
}

func (k *clerk) Lookup(_ context.Context, who auth.Session, number string) (payees.Payee, error) {
	return k.payee, k.ask("find target", auth.Origin{}, who, number)
}

func (k *clerk) Delete(_ context.Context, from auth.Origin, who auth.Session, id string) error {
	return k.ask("delete target", from, who, id)
}

var (
	bankBody  = &wallet.BankTarget{Rail: "USD_SWIFT", HolderName: "the holder", BankName: "the bank", AccountNumber: "DE00123", SwiftCode: new("BANKDEFF")}
	payeeBody = map[string]proto.Message{
		payeeMailRoute:   &wallet.BeneficiaryMailRequest{Label: "the label", Target: &wallet.BeneficiaryMailRequest_Bank{Bank: bankBody}},
		addPayeeRoute:    &wallet.BeneficiaryRequest{ClientBeneficiaryId: "N1", Label: "the label", FundPassword: "current", Otp: "123456", MailToken: "the link", Target: &wallet.BeneficiaryRequest_Bank{Bank: bankBody}},
		payeesRoute:      nil,
		findPayeeRoute:   nil,
		deletePayeeRoute: nil,
	}
)

// Every route hands over exactly what was typed, and answers with what is stored.
func TestWalletPayees(t *testing.T) {
	c := counterFor(t, browserFor(id.Wallet), newClerk())
	k := c.clerk
	k.payee = payees.Payee{ID: "B1", Number: "N1", Label: "the label", Rail: "USD_SWIFT", Currency: "USD", Holder: "the holder", Bank: "the bank", Shown: "****0123", CreatedAt: walletNow}
	at := "2026-01-02T03:04:05.678Z"
	one := &wallet.Beneficiary{BeneficiaryId: "B1", ClientBeneficiaryId: new("N1"), Label: "the label", Rail: "USD_SWIFT", Currency: "USD", HolderName: "the holder", BankName: "the bank", DisplayTarget: "****0123", CreatedAt: at}
	bank := payees.Target{Rail: "USD_SWIFT", Holder: "the holder", Bank: "the bank", Number: "DE00123", Code: "BANKDEFF"}
	request := payees.Request{Number: "N1", Label: "the label", Target: bank, FundPassword: ports.NewSecret("current"), Code: ports.NewSecret("123456"), Token: ports.NewSecret("the link")}
	for route, want := range map[string]struct {
		call  string
		asked any
		out   proto.Message
	}{
		payeeMailRoute:   {"target mail", mailed{"the label", bank}, &wallet.MailAccepted{ResendAt: at}},
		addPayeeRoute:    {"add target", request, one},
		payeesRoute:      {"targets", [2]any{"", 0}, &wallet.BeneficiaryPage{Items: []*wallet.Beneficiary{one, one}, NextCursor: "next"}},
		findPayeeRoute:   {"find target", "item-1", one},
		deletePayeeRoute: {"delete target", "item-1", nil},
	} {
		k.calls = nil
		got := c.call(route, payeeBody[route])
		if want.out == nil {
			c.expect(route, got, 204, "")
		} else {
			seen := want.out.ProtoReflect().New().Interface()
			if err := protojson.Unmarshal([]byte(got.body), seen); err != nil || got.status != 200 || !proto.Equal(seen, want.out) {
				t.Error(route, "wrong answer", got, err)
			}
		}
		if len(k.calls) != 1 || k.calls[0] != want.call || k.asked != want.asked || k.who != "U1" {
			t.Error(route, "another request arrived", k.calls)
		}
	}
	// One that a withdrawal has saved has no number, and one that is gone says so.
	k.payee = payees.Payee{ID: "B2", Verified: true, CreatedAt: walletNow, DeletedAt: walletNow}
	var seen wallet.Beneficiary
	if got := c.call(findPayeeRoute, nil); protojson.Unmarshal([]byte(got.body), &seen) != nil || !proto.Equal(&seen, &wallet.Beneficiary{BeneficiaryId: "B2", Verified: true, CreatedAt: at, DeletedAt: &at}) {
		t.Error("deleted", got)
	}
	// The other kinds of a target.
	for _, in := range []struct {
		sent *wallet.BeneficiaryRequest
		want payees.Target
	}{
		{&wallet.BeneficiaryRequest{Target: &wallet.BeneficiaryRequest_Bank{Bank: &wallet.BankTarget{Rail: "USD_ABA", RoutingNumber: new("021000021")}}}, payees.Target{Rail: "USD_ABA", Code: "021000021"}},
		{&wallet.BeneficiaryRequest{Target: &wallet.BeneficiaryRequest_Chain{Chain: &wallet.ChainTarget{Network: "SOL", Address: "Abc"}}}, payees.Target{Rail: "SOL", Number: "Abc"}},
	} {
		if c.call(addPayeeRoute, in.sent); k.asked.(payees.Request).Target != in.want {
			t.Error("another target arrived", k.asked)
		}
	}
	for query, want := range map[string][2]any{"?cursor=B1": {"B1", 0}, "?limit=5&cursor=B1": {"B1", 5}, "?limit=5": {"", 5}} {
		if got := c.call(payeesRoute+query, nil); got.status != 200 || k.asked != any(want) {
			t.Error("page", query, got, k.asked)
		}
	}
	k.calls = nil
	for _, query := range []string{"?limit=x", "?limit=", "?limit=5,6", "?limit=-1", "?limit=1&limit=2", "?cursor=a&cursor=b", "?other=1", "?cursor=%zz"} {
		c.expect("page "+query, c.call(payeesRoute+query, nil), 400, "INVALID_REQUEST")
	}
	c.expect("query of another route", c.call(findPayeeRoute+"?limit=5", nil), 400, "INVALID_REQUEST")
	// A number in the path is judged by the contract, like one in a body.
	number := regexp.MustCompile(`^{"[A-Za-z]+":"[A-Za-z0-9][A-Za-z0-9-]{0,63}"}$`)
	c.Decode = func(body []byte, in proto.Message) error {
		if err := protojson.Unmarshal(body, in); err != nil || number.Match(body) {
			return err
		}
		return errors.New("no number")
	}
	for _, route := range []string{findPayeeRoute, deletePayeeRoute} {
		if got := c.call(route, nil); got.status/100 != 2 || k.asked != "item-1" {
			t.Error("a good number", got)
		}
	}
	k.calls = nil
	for name, number := range map[string]string{"a dot": "a.b", "a blank": "a%20b", "nothing in it": "%00", "no text": "%ff", "a sign first": "-a", "too long": strings.Repeat("a", 65)} {
		for _, route := range []string{findPayeeRoute, deletePayeeRoute} {
			c.expect(name, c.call(route[:strings.LastIndex(route, "/")+1]+number, nil), 400, "INVALID_REQUEST")
		}
	}
	if len(k.calls) != 0 {
		t.Error("asked about what is no number", k.calls)
	}
	k.scope = "RECOVERY"
	for route, body := range payeeBody {
		c.expect("recovery session "+route, c.call(route, body), 403, "FORBIDDEN")
	}
	if len(k.calls) != 0 {
		t.Error("asked for a request that nobody may make", k.calls)
	}
}

// broken is a clerk whose sessions cannot be read.
type broken struct{ *clerk }

func (broken) Read(context.Context, authn.Ticket) (auth.Session, error) {
	return auth.Session{}, auth.ErrUnavailable
}

// Only a request with a number of its own may have been accepted before.
func TestWalletPayeesUnknown(t *testing.T) {
	c := counterFor(t, browserFor(id.Wallet), newClerk())
	c.Accounts = broken{c.clerk}
	for route, body := range payeeBody {
		want := "UNAVAILABLE"
		if route == addPayeeRoute {
			want = "RESULT_UNKNOWN"
		}
		c.expect(route, c.call(route, body), 503, want)
	}
	c.Accounts, c.clerk.err = c.clerk, errors.New("the holder")
	c.expect("an error", c.call(addPayeeRoute, payeeBody[addPayeeRoute]), 503, "RESULT_UNKNOWN")
}
