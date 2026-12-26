package httpapi

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	auth "github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/app/withdrawals"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/wallet"
)

// payouts is the clerk for withdrawals, whose use cases share names with others.
type payouts struct{ *clerk }

func (k payouts) Preview(_ context.Context, who auth.Session, a withdrawals.Ask) (withdrawals.Quote, error) {
	return k.quote, k.ask("preview", auth.Origin{}, who, a)
}

func (k payouts) Read(_ context.Context, who auth.Session, id string) (withdrawals.Order, error) {
	return k.paid, k.ask("read order", auth.Origin{}, who, id)
}

func (k payouts) Lookup(_ context.Context, who auth.Session, number string) (withdrawals.Order, error) {
	return k.paid, k.ask("find order", auth.Origin{}, who, number)
}

func TestWalletWithdrawals(t *testing.T) {
	c := counterFor(t, browserFor(id.Wallet), newClerk())
	k := c.clerk
	n := func(text string) amount.Decimal {
		t.Helper()
		out, err := amount.Parse(text, 2)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	ask := withdrawals.Ask{Rail: "USD_SWIFT", Bearer: "SHA", Amount: "100.00"}
	k.quote = withdrawals.Quote{Ask: ask, Terms: withdrawals.Terms{Revision: 7, Least: n("10"), Most: n("1000")}, Requested: n("100"), Fee: n("2.5"), Net: n("97.5")}
	k.paid = withdrawals.Order{ID: "W-1", Number: "N1", Rail: "USD_SWIFT", Bearer: "SHA", Currency: "USD", Shown: "****0123", Requested: n("100"), Fee: n("2"), Net: n("98"),
		Settled: n("60"), Charged: n("1.2"), Refunded: n("38.8"), Returned: n("5"), Status: "PARTIAL_REFUNDED", Failure: "BANK_REJECTED", CreatedAt: walletNow, CompletedAt: walletNow}
	at := "2026-01-02T03:04:05.678Z"
	one := &wallet.Withdrawal{WithdrawalId: "W-1", ClientWithdrawalId: "N1", Currency: "USD", Rail: "USD_SWIFT", DisplayTarget: "****0123", RequestedAmount: "100", FeeAmount: "2", NetAmount: "98",
		SettledAmount: "60", ChargedFeeAmount: "1.2", RefundedAmount: "38.8", ReturnedAmount: "5", DisplayStatus: "COMPLETED", DetailStatus: "PARTIAL_REFUNDED", CreatedAt: at, CompletedAt: &at,
		FailureReasonCode: new("BANK_REJECTED"), ChargeBearer: new("SHA")}
	body := &wallet.WithdrawalPreviewRequest{Rail: "USD_SWIFT", Amount: "100.00", ChargeBearer: new("SHA")}
	for route, want := range map[string]struct {
		call   string
		body   proto.Message
		asked  any
		out    proto.Message
		peeked int
	}{
		previewRoute: {"preview", body, ask, &wallet.WithdrawalPreview{Rail: "USD_SWIFT", Currency: "USD", RequestedAmount: "100", FeeAmount: "2.5", NetAmount: "97.5", Minimum: "10", Maximum: "1000", FeeRevision: "7", ChargeBearer: new("SHA")}, 0},
		// A page that waits asks these over and over. That is no sign of the customer.
		readWithdrawalRoute: {"read order", nil, "item-1", one, 1},
		findWithdrawalRoute: {"find order", nil, "item-1", one, 1},
	} {
		k.calls, k.peeked = nil, 0
		got := c.call(route, want.body)
		seen := want.out.ProtoReflect().New().Interface()
		if err := protojson.Unmarshal([]byte(got.body), seen); err != nil || got.status != 200 || !proto.Equal(seen, want.out) {
			t.Error(route, "wrong answer", got, err)
		}
		if len(k.calls) != 1 || k.calls[0] != want.call || k.asked != want.asked || k.who != "U1" || k.peeked != want.peeked {
			t.Error(route, "another request arrived", k.calls, k.asked, k.peeked)
		}
		k.err = auth.ErrMissing
		c.expect(route, c.call(route, want.body), 503, "NOT_FOUND")
		k.err = nil
	}
	k.peeked = 0
	if c.call(readRoute, nil); k.peeked != 0 {
		t.Error("the customer opens a page unseen")
	}
	// What is not there is left out.
	k.paid = withdrawals.Order{ID: "W-2", Number: "N2", Rail: "SOL", Currency: "USDT", Status: "PENDING_REVIEW", CreatedAt: walletNow}
	var seen wallet.Withdrawal
	if got := c.call(findWithdrawalRoute, nil); protojson.Unmarshal([]byte(got.body), &seen) != nil || seen.CompletedAt != nil || seen.FailureReasonCode != nil || seen.ChargeBearer != nil || seen.DisplayStatus != "PROCESSING" || seen.SettledAmount != "0" {
		t.Error("waiting", got)
	}
	k.err = auth.Refusal{Code: "AMOUNT_BELOW_MINIMUM", Limit: "10", Currency: "USD"}
	c.expect("limit", c.call(previewRoute, body), 503, "AMOUNT_BELOW_MINIMUM 10USD")
	k.calls = nil
	c.expect("no request", c.call(previewRoute, &wallet.WalletSession{Uid: "U1"}), 400, "INVALID_REQUEST")
	for _, route := range []string{readWithdrawalRoute, findWithdrawalRoute} {
		c.expect("a query", c.call(route+"?limit=1", nil), 400, "INVALID_REQUEST")
	}
	// The contract judges a number in the path, and nothing is asked for one it refuses.
	decode := c.Decode
	c.Decode = func([]byte, proto.Message) error { return errors.New("no number") }
	for _, route := range []string{readWithdrawalRoute, findWithdrawalRoute} {
		c.expect("no number", c.call(route, nil), 400, "INVALID_REQUEST")
	}
	c.Decode, k.scope = decode, "RECOVERY"
	for _, route := range []string{previewRoute, readWithdrawalRoute, findWithdrawalRoute} {
		c.expect("recovery session", c.call(route, nil), 403, "FORBIDDEN")
	}
	if len(k.calls) != 0 {
		t.Error("asked for a request that nobody may make", k.calls)
	}
}
