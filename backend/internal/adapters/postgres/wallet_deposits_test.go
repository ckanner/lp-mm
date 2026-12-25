package postgres

import (
	"context"
	"errors"
	"io"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ckanner/lp-mm/backend/internal/app/deposits"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

func depositVault(t *testing.T) *Vault {
	t.Helper()
	v, err := NewWalletVault(walletSecret(2), walletSecret(1))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestNewDeposits(t *testing.T) {
	vault := depositVault(t)
	half, plain := *vault, *vault
	half.kyc, plain.review = nil, nil
	for _, c := range []struct {
		store  *Store
		entity string
		vault  *Vault
		want   error
	}{{New(nil), "issuer", vault, nil}, {nil, "issuer", vault, ErrInvalid}, {New(nil), "", vault, ErrInvalid}, {New(nil), "issuer", nil, ErrVaultKeys},
		{New(nil), "issuer", &half, ErrVaultKeys}, {New(nil), "issuer", &plain, ErrVaultKeys}} {
		if s, err := NewDeposits(c.store, c.entity, c.vault); !errors.Is(err, c.want) || (s == nil) != (c.want != nil) {
			t.Error(c.entity, err)
		}
	}
	tx := &scriptTx{fakeTx: &fakeTx{t: t}}
	s, _ := NewDeposits(New(tx), "issuer", vault)
	if err := s.Within(t.Context(), false, func(_ context.Context, x *DepositTx) error {
		if x.entity != "issuer" || x.vault != vault {
			t.Error("another transaction")
		}
		return nil
	}); err != nil || tx.commit != 1 {
		t.Fatal(err)
	}
}

// Every statement may break, and then nothing of the transaction stays, also if the
// caller ignores the error.
func TestDepositStatements(t *testing.T) {
	vault := depositVault(t)
	five, _ := amount.Parse("5", 6)
	moved := ports.Transfer{ID: ports.TransferID{Env: "SIMULATED", ProviderAccount: "bank-1", Asset: "USD", Network: "USD_ABA", ExternalTxID: "W1"}, Kind: ports.Deposit, Amount: five, Counterparty: ports.NewSecret("Ada"), At: time.Unix(1, 0)}
	key, from := moved.ID.Key(), inbox.Source{Channel: inbox.Query, Reference: "7:1"}
	d := deposits.Deposit{ID: "D1", Asset: "USD", Network: "USD_ABA", Amount: five, Pool: "bank-1", Account: "w1"}
	payer := vault.review.seal(payerPlace("issuer", key), []byte("Ada"))
	content := vault.kyc.seal(kycVersionPlace("issuer", "u1", "app1", 2, "INDIVIDUAL", 3), []byte("{\"fields\":{\"firstName\":\"Ada\",\"lastName\":\"Example\"}}"))
	row := func(change func([]any)) sqlStep {
		values := []any{"D1", "KYT_PENDING", "USD", "USD_ABA", "5", "w1", "", "", "", []string{}, "bank", "bank-1", "acct", payer, int32(2), false, false, false}
		change(values)
		return rowOf("LockWalletDeposit", values...)
	}
	same := func([]any) {}
	name := rowOf("VerifiedKyc", "app1", int64(2), "INDIVIDUAL", int32(3), content, int32(2))
	one := func(name string) sqlStep { return countOf(name, 1) }
	event := one("AddWalletDepositEvent")
	book := []sqlStep{rowOf("WalletDepositAccounts", "wallet:bank", "wallet:w1"), countOf("LockLedgerAccounts", 2), rowOf("ClaimJournal", int64(9)), countOf("WriteEntries", 2), one("AuditJournal"), event, one("BookWalletDeposit")}
	read := func(want func(deposits.Deposit) bool) func(context.Context, *DepositTx) error {
		return func(ctx context.Context, x *DepositTx) error {
			got, err := x.Deposit(ctx, key)
			if err == nil && !want(got) {
				t.Error("read", got.Status, got.Account, got.Active, got.Found, err)
			}
			return err
		}
	}
	step := func(s deposits.Step) func(context.Context, *DepositTx) error {
		return func(ctx context.Context, x *DepositTx) error { return x.Step(ctx, d, s, from) }
	}
	for title, c := range map[string]struct {
		steps []sqlStep
		do    func(context.Context, *DepositTx) error
	}{
		"listing": {[]sqlStep{rowOf("MovementListing", true, true, true, int64(7), true, "t0", true)}, func(ctx context.Context, x *DepositTx) error {
			got, err := x.Listing(ctx, "bank", moved.ID)
			if err == nil && got != (deposits.Listing{Registered: true, Listed: true, Payer: true, Destination: true, Other: "t0", Asked: true, Adopted: 7}) {
				t.Error(got)
			}
			return err
		}},
		"place": {[]sqlStep{rowOf("MovementPlace", "w1", true, "hot")}, func(ctx context.Context, x *DepositTx) error {
			got, err := x.Place(ctx, "bank", moved.ID, "acct")
			if err == nil && got != (deposits.Place{Account: "w1", Ours: true, Receiver: "hot"}) {
				t.Error(got)
			}
			return err
		}},
		"policy": {[]sqlStep{rowOf("DepositPolicy", int64(4), int32(3))}, func(ctx context.Context, x *DepositTx) error {
			got, err := x.Policy(ctx, "SOL")
			if err == nil && got != (deposits.Policy{Version: 4, Required: 3}) {
				t.Error(got)
			}
			return err
		}},
		"list": {[]sqlStep{one("AddMovement")}, func(ctx context.Context, x *DepositTx) error { return x.List(ctx, "bank", "", from, moved) }},
		"complete": {[]sqlStep{one("CompleteMovement")}, func(ctx context.Context, x *DepositTx) error {
			return x.Complete(ctx, "bank", ports.Transfer{ID: moved.ID, Destination: "acct"})
		}},
		"open": {[]sqlStep{one("OpenWalletDeposit"), event}, func(ctx context.Context, x *DepositTx) error { return x.Open(ctx, key, "w1", from) }},
		"wire": {[]sqlStep{row(same), rowOf("LockWalletReceiver", "u1", "ACTIVE"), rowOf("WalletReceiverClosed", false), name}, read(func(d deposits.Deposit) bool {
			return d.Holder.Reveal() == "Ada Example" && d.Payer.Reveal() == "Ada" && d.Active && !d.Found
		})},
		"book": {book, step(deposits.Step{To: deposits.Available, Risk: "PASSED", Name: "MATCHED", Booked: true})},
		"book for nobody": {book, func(ctx context.Context, x *DepositTx) error {
			return x.Step(ctx, deposits.Deposit{ID: "D1", Asset: "USD", Network: "USD_ABA", Amount: five, Pool: "bank-1"}, deposits.Step{To: deposits.Hold, Reasons: []string{"UNMATCHED"}, Booked: true}, from)
		}},
		"confirm":  {[]sqlStep{event, one("ConfirmWalletDeposit")}, step(deposits.Step{To: deposits.KYTPending, Confirmed: &deposits.Confirmed{Confirmations: math.MaxUint32}})},
		"receiver": {[]sqlStep{event, one("NameDepositReceiver")}, step(deposits.Step{To: deposits.Confirming, Receiver: "w1"})},
		"screen":   {[]sqlStep{event, one("ScreenWalletDeposit")}, step(deposits.Step{To: deposits.Hold, Risk: "PASSED"})},
		"compare":  {[]sqlStep{event, one("CompareDepositName")}, step(deposits.Step{To: deposits.Hold, Name: "MATCHED"})},
		"amend":    {[]sqlStep{event, one("AmendWalletDeposit")}, step(deposits.Step{To: deposits.Confirming, Amount: five})},
		"reasons":  {[]sqlStep{event, one("AddDepositReasons")}, step(deposits.Step{To: deposits.Hold, Reasons: []string{"HIGH_RISK"}})},
		"move":     {[]sqlStep{event, one("MoveWalletDeposit")}, step(deposits.Step{To: deposits.Confirming})},
	} {
		t.Run(title, func(t *testing.T) {
			do := func(f *Facts) error {
				return c.do(t.Context(), &DepositTx{&CaseTx{&InboxTx{f, "issuer"}, vault.review}, vault})
			}
			runSQL(t, c.steps, do, nil)
			interruptSQL(t, c.steps, func(f *Facts) error { _ = do(f); return nil })
		})
	}
	bent := slices.Clone(content)
	bent[20] ^= 1
	missing := func(name string) sqlStep { return sqlError(name, pgx.ErrNoRows) }
	active := rowOf("LockWalletReceiver", "u1", "ACTIVE")
	for title, c := range map[string]struct {
		steps []sqlStep
		do    func(context.Context, *DepositTx) error
		want  error
	}{
		"line too large": {nil, func(ctx context.Context, x *DepositTx) error {
			_, err := x.Listing(ctx, "bank", ports.TransferID{LineIndex: math.MaxInt32 + 1})
			return err
		}, ErrInvalid},
		"no policy": {[]sqlStep{missing("DepositPolicy")}, func(ctx context.Context, x *DepositTx) error {
			got, err := x.Policy(ctx, "SOL")
			if got.Version != 0 {
				t.Error(got)
			}
			return err
		}, nil},
		"no deposit": {[]sqlStep{missing("LockWalletDeposit")}, read(func(d deposits.Deposit) bool { return d.ID == "" }), nil},
		"nobody": {[]sqlStep{row(func(v []any) { v[5], v[13] = "", []byte(nil) })}, read(func(d deposits.Deposit) bool {
			return d.ID == "D1" && d.Account == "" && !d.Active && !d.Found && d.Payer == (ports.Secret{}) && d.Amount == five && d.Pool == "bank-1" && d.Provider == "bank"
		}), nil},
		"found, on a chain": {[]sqlStep{row(func(v []any) { v[2], v[5], v[6], v[15], v[16], v[17] = "USDT", "", "w1", true, true, true }), rowOf("LockWalletReceiver", "u1", "SUSPENDED")}, read(func(d deposits.Deposit) bool {
			return d.Account == "w1" && d.Found && !d.Active && d.ReportsDiffer && d.RisksDiffer && d.RiskConfirmed
		}), nil},
		"closed":           {[]sqlStep{row(same), active, rowOf("WalletReceiverClosed", true), missing("VerifiedKyc")}, read(func(d deposits.Deposit) bool { return !d.Active && d.Holder == (ports.Secret{}) }), nil},
		"payer tampered":   {[]sqlStep{row(func(v []any) { v[13] = bent })}, read(nil), errTampered},
		"holder tampered":  {[]sqlStep{row(same), active, rowOf("WalletReceiverClosed", false), rowOf("VerifiedKyc", "app1", int64(2), "INDIVIDUAL", int32(3), bent, int32(2))}, read(nil), errTampered},
		"no pool":          {[]sqlStep{rowOf("WalletDepositAccounts", "", "wallet:w1")}, step(deposits.Step{To: deposits.Available, Booked: true}), ErrNoAccount},
		"no owner account": {[]sqlStep{rowOf("WalletDepositAccounts", "wallet:bank", "")}, step(deposits.Step{To: deposits.Hold, Booked: true}), ErrNoAccount},
		"deposit is gone":  {[]sqlStep{event, countOf("MoveWalletDeposit", 0)}, step(deposits.Step{To: deposits.Confirming}), ErrInvalid},
	} {
		t.Run(title, func(t *testing.T) {
			runSQL(t, c.steps, func(f *Facts) error {
				return c.do(t.Context(), &DepositTx{&CaseTx{&InboxTx{f, "issuer"}, vault.review}, vault})
			}, c.want)
		})
	}
}

func TestDepositCases(t *testing.T) {
	vault := depositVault(t)
	c := deposits.Case{Account: deposits.Account{Provider: "cobo", Environment: "SIMULATED", Number: "pool"}, Kind: "FAKE_TOKEN", Subject: "transfer:cobo:t1", Transfer: "t1",
		Source: inbox.Source{Channel: inbox.Statement, Reference: "p1"}, Evidence: ports.NewSecret("{}")}
	row := func(version int32, status, decision, text string) any {
		return []any{int64(5), status, decision, caseDigest(vault.review.keys[version].digest, "issuer", c.Kind, c.Subject, []byte(text)), version}
	}
	for title, k := range map[string]struct {
		steps  []sqlStep
		opened bool
	}{
		"first":              {[]sqlStep{rowOf("ChannelCasesAbout"), rowOf("AddChannelCase", int64(6))}, true},
		"another report":     {[]sqlStep{rowOf("ChannelCasesAbout", row(2, "OPEN", "", "{1}")), rowOf("AddChannelCase", int64(6))}, true},
		"again":              {[]sqlStep{rowOf("ChannelCasesAbout", row(2, "OPEN", "", "{}")), countOf("SeeChannelCase", 1)}, false},
		"under an older key": {[]sqlStep{rowOf("ChannelCasesAbout", row(2, "CLOSED", "RECHECK", "{}"), row(1, "APPROVED", "RECHECK", "{}")), countOf("SeeChannelCase", 1)}, false},
		"decided for good":   {[]sqlStep{rowOf("ChannelCasesAbout", row(2, "CLOSED", "DISMISS", "{}"))}, false},
		"looked at again":    {[]sqlStep{rowOf("ChannelCasesAbout", row(2, "CLOSED", "RECHECK", "{}")), rowOf("AddChannelCase", int64(6))}, true},
	} {
		t.Run(title, func(t *testing.T) {
			do := func(f *Facts) error {
				id, opened, err := (&DepositTx{&CaseTx{&InboxTx{f, "issuer"}, vault.review}, vault}).File(t.Context(), c)
				if opened != (k.opened && err == nil) || err == nil && id != map[bool]int64{true: 6, false: 5}[opened] && title != "decided for good" {
					t.Error("opened", id, opened, err)
				}
				return err
			}
			runSQL(t, k.steps, do, nil)
			interruptSQL(t, k.steps, do)
		})
	}
	unknown := row(2, "OPEN", "", "{}").([]any)
	unknown[4] = int32(9)
	runSQL(t, []sqlStep{rowOf("ChannelCasesAbout", unknown)}, func(f *Facts) error {
		_, _, err := (&DepositTx{&CaseTx{&InboxTx{f, "issuer"}, vault.review}, vault}).File(t.Context(), c)
		return err
	}, inbox.ErrIncomparable)
}

func TestUnclaimed(t *testing.T) {
	at := time.Unix(1, 0).UTC()
	tx := &scriptTx{fakeTx: &fakeTx{t: t, steps: []step{{name: "UnclaimedMovements"}}},
		script: []sqlStep{rowOf("UnclaimedMovements", []any{"t1", "cobo", "SIMULATED", "pool", "ETH", "ERC20", "DEPOSIT", "0.000000000000000001", "hot", pgtype.Timestamptz{Time: at, Valid: true}})}}
	s, _ := NewDeposits(New(tx), "issuer", depositVault(t))
	wei, _ := amount.Parse("0.000000000000000001", 18)
	want := deposits.Movement{Account: deposits.Account{Provider: "cobo", Environment: "SIMULATED", Number: "pool"}, Transfer: "t1", Asset: "ETH", Network: "ERC20", Kind: "DEPOSIT", Place: "hot", Amount: wei, At: at}
	if got, err := s.Unclaimed(t.Context(), "", 10); err != nil || !slices.Equal(got, []deposits.Movement{want}) {
		t.Fatal(got, err)
	}
	tx.steps, tx.script = []step{{name: "UnclaimedMovements"}}, []sqlStep{sqlError("UnclaimedMovements", io.EOF)}
	if _, err := s.Unclaimed(t.Context(), "", 10); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
}
