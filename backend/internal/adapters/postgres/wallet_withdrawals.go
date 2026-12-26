package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/app/withdrawals"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// readings turns the numbers of the database into amounts. One that does not fit is a
// defect of the program, and the first of them is kept.
type readings struct{ err error }

func (r *readings) amount(text string) amount.Decimal {
	out, err := amount.Parse(text, amount.MaxScale)
	r.err = errors.Join(r.err, err)
	return out
}

// terms are those of now. Without any the rail is closed.
func (s *WalletAuth) terms(ctx context.Context, f *Facts, a withdrawals.Ask) (withdrawals.Terms, walletauth.Refusal, error) {
	row, err := f.q.WithdrawalTerms(ctx, db.WithdrawalTermsParams{EntityID: s.entity, Rail: a.Rail, ChargeBearer: pgtype.Text{String: a.Bearer, Valid: a.Bearer != ""}})
	if errors.Is(err, pgx.ErrNoRows) {
		return withdrawals.Terms{}, withdrawals.ErrHalted, nil
	}
	var r readings
	out := withdrawals.Terms{Revision: row.Revision, Fixed: r.amount(row.FixedFee), Rate: r.amount(row.FeeRate), Least: r.amount(row.MinAmount), Most: r.amount(row.MaxAmount)}
	if err == nil {
		err = r.err
	}
	return out, granted, err
}

// Quote implements withdrawals.Store.
func (s *WalletAuth) Quote(ctx context.Context, who walletauth.Session, a withdrawals.Ask, served bool) (out withdrawals.Quote, err error) {
	err = s.decide(ctx, "price withdrawal", func(f *Facts) (walletauth.Refusal, error) {
		if !who.Verified {
			return walletauth.ErrUnverified, nil
		}
		payer, err := f.q.WalletPayer(ctx, db.WalletPayerParams{EntityID: s.entity, Uid: who.UID})
		if err != nil {
			return granted, err
		}
		if refusal := unopened(payer.Status); refusal != granted {
			return refusal, nil
		}
		open, err := f.q.WithdrawalsOpen(ctx, s.entity)
		if err != nil || !open || !served {
			return withdrawals.ErrHalted, err
		}
		terms, refusal, err := s.terms(ctx, f, a)
		if err != nil || refusal != granted {
			return refusal, err
		}
		priced, wrong := a.Price(terms)
		if refusal, ok := errors.AsType[walletauth.Refusal](wrong); ok {
			return refusal, nil
		}
		owes, err := f.q.WalletOwes(ctx, db.WalletOwesParams{EntityID: s.entity, WalletAccountID: payer.Account})
		if err != nil || owes {
			return withdrawals.ErrOwing, err
		}
		out = priced
		return granted, nil
	})
	return out, err
}

// order gives a record to its customer.
func order(r db.WalletWithdrawalRow) (withdrawals.Order, error) {
	var n readings
	out := withdrawals.Order{ID: r.WithdrawalID, Number: r.ClientWithdrawalID, Rail: r.Rail, Bearer: r.ChargeBearer.String, Currency: r.Currency, Shown: r.DisplayTarget,
		Requested: n.amount(r.Requested), Fee: n.amount(r.Fee), Settled: n.amount(r.Settled), Charged: n.amount(r.ChargedFee), Refunded: n.amount(r.Released), Returned: n.amount(r.Returned),
		Status: r.Status, Failure: r.FailureReason, CreatedAt: moment(r.CreatedAt), CompletedAt: moment(r.CompletedAt)}
	net, err := out.Requested.Sub(out.Fee)
	out.Net = net
	return out, errors.Join(n.err, err)
}

// Order implements withdrawals.Store. Nothing limits it, and it compares nothing.
func (s *WalletAuth) Order(ctx context.Context, uid, id, number string) (out withdrawals.Order, err error) {
	err = s.decide(ctx, "look up withdrawal", func(f *Facts) (walletauth.Refusal, error) {
		row, err := f.q.WalletWithdrawal(ctx, db.WalletWithdrawalParams{EntityID: s.entity, Uid: uid, WithdrawalID: id, ClientWithdrawalID: number})
		if errors.Is(err, pgx.ErrNoRows) {
			return walletauth.ErrMissing, nil
		}
		if err != nil {
			return granted, err
		}
		out, err = order(row)
		return granted, err
	})
	return out, err
}
