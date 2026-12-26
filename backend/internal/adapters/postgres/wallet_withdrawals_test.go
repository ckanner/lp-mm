package postgres

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/app/withdrawals"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

func quantity(t *testing.T, text string) amount.Decimal {
	t.Helper()
	out, err := amount.Parse(text, amount.MaxScale)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWalletWithdrawalQuote(t *testing.T) {
	who, ask, served := payeeOwner, withdrawals.Ask{Rail: "USD_SWIFT", Bearer: "SHA", Amount: "100"}, true
	who.Verified = true
	var got withdrawals.Quote
	price := func(s *WalletAuth) (err error) {
		got, err = s.Quote(t.Context(), who, ask, served)
		return err
	}
	payer := func(status string) sqlStep { return payerRow(status, false, false, stamp(walletAt)) }
	open, terms := rowOf("WithdrawalsOpen", true), rowOf("WithdrawalTerms", int64(7), "2.5", "0", "10", "1000")
	steps := []sqlStep{payer("ACTIVE"), open, terms, rowOf("WalletOwes", false)}
	walletPath(t, "quote", steps, nil, price)
	if err := walletRun(t, steps, nil, price); err != nil || got.Ask != ask || got.Revision != 7 || got.Net != quantity(t, "97.5") || got.Least != quantity(t, "10") || got.Most != quantity(t, "1000") {
		t.Error("quote", got, err)
	}
	for name, c := range map[string]struct {
		steps []sqlStep
		want  error
	}{
		"no account":      {[]sqlStep{payer("")}, errKYC},
		"suspended":       {[]sqlStep{payer("SUSPENDED")}, errSuspended},
		"stopped":         {[]sqlStep{payer("ACTIVE"), rowOf("WithdrawalsOpen", false)}, withdrawals.ErrHalted},
		"no fee":          {[]sqlStep{payer("ACTIVE"), open, sqlError("WithdrawalTerms", pgx.ErrNoRows)}, withdrawals.ErrHalted},
		"too little":      {[]sqlStep{payer("ACTIVE"), open, rowOf("WithdrawalTerms", int64(7), "2.5", "0", "100.01", "1000")}, walletauth.Refusal{Code: "AMOUNT_BELOW_MINIMUM", Limit: "100.01", Currency: "USD"}},
		"what is no fee":  {[]sqlStep{payer("ACTIVE"), open, rowOf("WithdrawalTerms", int64(7), "x", "0", "10", "1000")}, walletauth.ErrUnavailable},
		"more than asked": {[]sqlStep{payer("ACTIVE"), open, rowOf("WithdrawalTerms", int64(7), "100", "0", "10", "1000")}, walletauth.ErrUnavailable},
		"owing":           {[]sqlStep{payer("ACTIVE"), open, terms, rowOf("WalletOwes", true)}, withdrawals.ErrOwing},
	} {
		if err := walletRun(t, c.steps, nil, price); err != c.want || got != (withdrawals.Quote{}) {
			t.Error(name, err)
		}
	}
	served = false
	if err := walletRun(t, []sqlStep{payer("ACTIVE"), open}, nil, price); err != withdrawals.ErrHalted {
		t.Error("no provider", err)
	}
	who.Verified = false
	if err := walletRun(t, nil, nil, price); err != walletauth.ErrUnverified {
		t.Error("no address", err)
	}
}

func TestWalletWithdrawalOrder(t *testing.T) {
	row := []any{"W1", "W-1", "N1", []byte("digest"), int32(1), "USD_SWIFT", "USD", pgtype.Text{String: "SHA", Valid: true}, "****0123", "100", "2.5", "60", "1.5", "38.5", "5", "PARTIAL_REFUNDED", "BANK_REJECTED",
		stamp(walletAt), stamp(walletAt.Add(time.Hour))}
	var got withdrawals.Order
	find := func(s *WalletAuth) (err error) {
		got, err = s.Order(t.Context(), "U1", "W-1", "")
		return err
	}
	n := func(text string) amount.Decimal { return quantity(t, text) }
	walletPath(t, "order", []sqlStep{rowOf("WalletWithdrawal", row...)}, nil, find)
	if err := walletRun(t, []sqlStep{rowOf("WalletWithdrawal", row...)}, nil, find); err != nil || got != (withdrawals.Order{ID: "W-1", Number: "N1", Rail: "USD_SWIFT", Bearer: "SHA", Currency: "USD", Shown: "****0123",
		Requested: n("100"), Fee: n("2.5"), Net: n("97.5"), Settled: n("60"), Charged: n("1.5"), Refunded: n("38.5"), Returned: n("5"), Status: "PARTIAL_REFUNDED", Failure: "BANK_REJECTED",
		CreatedAt: walletAt, CompletedAt: walletAt.Add(time.Hour)}) {
		t.Error("order", got.Net, got.CreatedAt, got.CompletedAt, err)
	}
	if err := walletRun(t, []sqlStep{sqlError("WalletWithdrawal", pgx.ErrNoRows)}, nil, find); err != walletauth.ErrMissing {
		t.Error("nothing", err)
	}
	broken := slices.Clone(row)
	broken[11] = "x"
	if err := walletRun(t, []sqlStep{rowOf("WalletWithdrawal", broken...)}, nil, find); err != walletauth.ErrUnavailable {
		t.Error("what is no amount", err)
	}
}
