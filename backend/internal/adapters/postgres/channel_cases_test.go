package postgres

import (
	"context"
	"errors"
	"io"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/deposits"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

func TestNewReviews(t *testing.T) {
	vault := depositVault(t)
	only := &Vault{review: vault.review} // It needs no other key.
	for _, c := range []struct {
		store  *Store
		entity string
		vault  *Vault
		want   error
	}{{New(nil), "issuer", only, nil}, {nil, "issuer", only, ErrInvalid}, {New(nil), "", only, ErrInvalid}, {New(nil), "issuer", nil, ErrVaultKeys}, {New(nil), "issuer", &Vault{}, ErrVaultKeys}} {
		if s, err := NewReviews(c.store, c.entity, c.vault); !errors.Is(err, c.want) || (s == nil) != (c.want != nil) {
			t.Error(c.entity, err)
		}
	}
	tx := &scriptTx{fakeTx: &fakeTx{t: t}}
	s, _ := NewReviews(New(tx), "issuer", only)
	if err := s.Within(t.Context(), false, func(_ context.Context, x *CaseTx) error {
		if x.entity != "issuer" || x.review != vault.review {
			t.Error("another transaction")
		}
		return nil
	}); err != nil || tx.commit != 1 {
		t.Fatal(err)
	}
}

// Everything about a case comes back as it was written, whatever breaks stops the
// transaction, and no statement may miss its row.
func TestCaseStatements(t *testing.T) {
	vault := depositVault(t)
	five, _ := amount.Parse("5", 6)
	id := ports.TransferID{Env: "SIMULATED", ProviderAccount: "bank-1", Asset: "USD", Network: "USD_ABA", ExternalTxID: "W1", LineIndex: 3}
	key := id.Key()
	sealed := vault.review.seal(casePlace("evidence", "issuer", "BAD_LINE", "line:bank:bank-1"), []byte("?"))
	payer := vault.review.seal(payerPlace("issuer", key), []byte("Ada"))
	kase := func(cipher []byte) sqlStep {
		return rowOf("ChannelCase", "bank", "SIMULATED", "bank-1", "BAD_LINE", "line:bank:bank-1", "", "STATEMENT", "p1", cipher, int32(2))
	}
	named := asJSON(id)
	locked := func(final, required pgtype.Int4, policy pgtype.Int8, rounds string) sqlStep {
		return rowOf("LockChannelCase", "APPROVED", "RECHECK", string(named), "why", []byte("digest"), "ops-1", "p2", "ops-2", "a2", []byte(rounds), int32(4), final, required, policy, true, true)
	}
	number := func(n int32) pgtype.Int4 { return pgtype.Int4{Int32: n, Valid: true} }
	rounds := `[{"decision":"DISMISS","asked_movement":null,"grounds":"no","proposed_by":"ops-3","propose_request":"p1","approved_by":null,"approve_request":null,"returned_by":"ops-4","return_reason":"wrong","attempts":0}]`
	before := []deposits.Round{{Decision: deposits.Decision{Request: "p1", By: "ops-3", Choice: "DISMISS", Grounds: "no"}, ReturnedBy: "ops-4", Reason: "wrong"}}
	now := deposits.Round{Decision: deposits.Decision{Request: "p2", By: "ops-1", Choice: "RECHECK", Grounds: "why", Movement: id}, Approval: "a2", ApprovedBy: "ops-2"}
	record := func(cipher []byte) sqlStep {
		return rowOf("DepositRecord", "D1", "CONFIRMING", "DEPOSIT", "SIMULATED", "bank-1", "USD", "USD_ABA", "W1", int32(3), "5", "0", "", "acct", "", cipher, int32(2), true)
	}
	one := func(name string) []sqlStep { return []sqlStep{countOf(name, 1)} }
	hot := deposits.Receiver{ID: "r2", Account: deposits.Account{Provider: "cobo", Environment: "SIMULATED", Number: "pool"}, Network: "SOL", Location: "x", Asset: "USDT", Vault: "HOT", Pool: "vault", Ends: "r1",
		RequestedBy: "ops-1", ApprovedBy: "ops-2", Reference: "c1"}
	place := rowOf("OwnReceiver", "cobo", "SIMULATED", "pool", "SOL", "x", "USDT", "HOT", "vault", "r1", "ops-1", "ops-2", "c1")
	ruling := func(want deposits.Ruling) func(context.Context, *DepositTx) error {
		return func(ctx context.Context, x *DepositTx) error {
			got, err := x.Ruling(ctx, 7)
			if err == nil && !reflect.DeepEqual(got, want) {
				t.Errorf("%+v", got)
			}
			return err
		}
	}
	ruled := deposits.Ruling{Status: deposits.CaseApproved, Now: now, Before: before, Digest: []byte("digest"), Basis: "facts", Attempts: 4, Due: true, Overdue: true, Final: &deposits.Confirmed{Confirmations: 4, Required: 3, Policy: 2}}
	fresh := ruled
	fresh.Before, fresh.Final = nil, nil
	for title, c := range map[string]struct {
		steps []sqlStep
		do    func(context.Context, *DepositTx) error
	}{
		"case": {[]sqlStep{kase(sealed)}, func(ctx context.Context, x *DepositTx) error {
			got, err := x.Case(ctx, 7)
			if want := (deposits.Case{Account: deposits.Account{Provider: "bank", Environment: "SIMULATED", Number: "bank-1"}, Kind: "BAD_LINE", Subject: "line:bank:bank-1",
				Source: inbox.Source{Channel: inbox.Statement, Reference: "p1"}, Evidence: ports.NewSecret("?")}); err == nil && got != want {
				t.Error(got.Subject)
			}
			return err
		}},
		"ruling":    {[]sqlStep{locked(number(4), number(3), pgtype.Int8{Int64: 2, Valid: true}, rounds), rowOf("ChannelCaseBasis", "facts")}, ruling(ruled)},
		"not final": {[]sqlStep{locked(pgtype.Int4{}, pgtype.Int4{}, pgtype.Int8{}, "[]"), rowOf("ChannelCaseBasis", "facts")}, ruling(fresh)},
		"record": {[]sqlStep{record(payer)}, func(ctx context.Context, x *DepositTx) error {
			got, err := x.Record(ctx, key)
			if want := (deposits.Record{Deposit: "D1", Status: deposits.Confirming, Adopted: true, Transfer: ports.Transfer{ID: id, Kind: ports.Deposit, Amount: five, Destination: "acct", Counterparty: ports.NewSecret("Ada")}}); err == nil && got != want {
				t.Error(got.Deposit, got.ID, got.Counterparty.Reveal())
			}
			return err
		}},
		"propose": {one("ProposeChannelCase"), func(ctx context.Context, x *DepositTx) error {
			return x.Propose(ctx, 7, now.Decision, []byte("digest"))
		}},
		"approve": {one("ApproveChannelCase"), func(ctx context.Context, x *DepositTx) error { return x.Approve(ctx, 7, "a2", "ops-2", time.Hour) }},
		"return":  {one("ReturnChannelCase"), func(ctx context.Context, x *DepositTx) error { return x.Return(ctx, 7, "ops-2", "no") }},
		"adopt": {one("AdoptMovement"), func(ctx context.Context, x *DepositTx) error {
			return x.Adopt(ctx, 7, key, deposits.Replacement{Amount: five, Payer: ports.NewSecret("EVE")})
		}},
		"adopt the payer": {one("AdoptMovement"), func(ctx context.Context, x *DepositTx) error {
			return x.Adopt(ctx, 7, key, deposits.Replacement{Payer: ports.NewSecret("EVE")})
		}},
		"close":           {one("CloseChannelCase"), func(ctx context.Context, x *DepositTx) error { return x.Close(ctx, 7, ports.Secret{}) }},
		"close, replaced": {[]sqlStep{kase(sealed), countOf("CloseChannelCase", 1)}, func(ctx context.Context, x *DepositTx) error { return x.Close(ctx, 7, ports.NewSecret("{}")) }},
		"postpone":        {one("PostponeChannelCase"), func(ctx context.Context, x *DepositTx) error { return x.Postpone(ctx, 7, time.Minute) }},
		"receiver": {[]sqlStep{place}, func(ctx context.Context, x *DepositTx) error {
			got, err := x.Receiver(ctx, "r2")
			if err == nil && got != hot {
				t.Error(got)
			}
			return err
		}},
		"register": {one("AddOwnReceiver"), func(ctx context.Context, x *DepositTx) error { return x.Register(ctx, hot) }},
	} {
		t.Run(title, func(t *testing.T) {
			do := func(f *Facts) error {
				return c.do(t.Context(), &DepositTx{&CaseTx{&InboxTx{f, "issuer"}, vault.review}, vault})
			}
			runSQL(t, c.steps, do, nil)
			interruptSQL(t, c.steps, func(f *Facts) error { _ = do(f); return nil })
		})
	}
	bent := slices.Clone(sealed)
	bent[20] ^= 1
	for title, c := range map[string]struct {
		steps []sqlStep
		do    func(context.Context, *DepositTx) error
		want  error
	}{
		"no case":           {[]sqlStep{sqlError("ChannelCase", pgx.ErrNoRows)}, func(ctx context.Context, x *DepositTx) error { _, err := x.Case(ctx, 7); return err }, deposits.ErrNoCase},
		"evidence tampered": {[]sqlStep{kase(bent)}, func(ctx context.Context, x *DepositTx) error { _, err := x.Case(ctx, 7); return err }, errTampered},
		"rounds broken":     {[]sqlStep{locked(pgtype.Int4{}, pgtype.Int4{}, pgtype.Int8{}, "")}, func(ctx context.Context, x *DepositTx) error { _, err := x.Ruling(ctx, 7); return err }, ErrInvalid},
		"payer tampered":    {[]sqlStep{record(bent)}, func(ctx context.Context, x *DepositTx) error { _, err := x.Record(ctx, key); return err }, errTampered},
		"no record": {[]sqlStep{sqlError("DepositRecord", pgx.ErrNoRows)}, func(ctx context.Context, x *DepositTx) error {
			if got, err := x.Record(ctx, key); got != (deposits.Record{}) || err != nil {
				t.Error(got.Deposit, err)
			}
			return nil
		}, nil},
		"no payer": {[]sqlStep{record(nil)}, func(ctx context.Context, x *DepositTx) error {
			got, err := x.Record(ctx, key)
			if got.Counterparty != (ports.Secret{}) {
				t.Error("a payer out of nowhere")
			}
			return err
		}, nil},
		"no receiver": {[]sqlStep{sqlError("OwnReceiver", pgx.ErrNoRows)}, func(ctx context.Context, x *DepositTx) error {
			if _, err := x.Receiver(ctx, "r2"); !errors.Is(err, deposits.ErrNoReceiver) {
				t.Error(err)
			}
			return nil // The next statement registers it.
		}, nil},
		"case is gone": {[]sqlStep{countOf("ReturnChannelCase", 0)}, func(ctx context.Context, x *DepositTx) error { return x.Return(ctx, 7, "ops-2", "no") }, ErrInvalid},
		"number is used": {[]sqlStep{sqlError("ProposeChannelCase", &pgconn.PgError{Code: "23505"})}, func(ctx context.Context, x *DepositTx) error {
			err := x.Propose(ctx, 7, deposits.Decision{}, nil)
			if !errors.Is(err, deposits.ErrRequest) {
				t.Error(err)
			}
			return err
		}, ErrConflict},
	} {
		t.Run(title, func(t *testing.T) {
			runSQL(t, c.steps, func(f *Facts) error {
				return c.do(t.Context(), &DepositTx{&CaseTx{&InboxTx{f, "issuer"}, vault.review}, vault})
			}, c.want)
		})
	}
	// A count that no column can hold is as large as one can be.
	if n, m, p := finalCount(&deposits.Confirmed{Confirmations: math.MaxUint32, Policy: 0}); n != number(math.MaxInt32) || m != number(0) || p.Valid {
		t.Error(n, m, p)
	}
}

func TestDue(t *testing.T) {
	tx := &scriptTx{fakeTx: &fakeTx{t: t, steps: []step{{name: "DueChannelCases"}}}, script: []sqlStep{rowOf("DueChannelCases", []any{int64(7)}, []any{int64(9)})}}
	s, _ := NewDeposits(New(tx), "issuer", depositVault(t))
	if got, err := s.Due(t.Context(), 10); err != nil || !slices.Equal(got, []int64{7, 9}) {
		t.Fatal(got, err)
	}
	tx.steps, tx.script = []step{{name: "DueChannelCases"}}, []sqlStep{sqlError("DueChannelCases", io.EOF)}
	if _, err := s.Due(t.Context(), 10); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
}
