package postgres

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestAccountClaim(t *testing.T) {
	a := Account{Entity: "legal", Key: "acct", Category: "EQUITY", Owner: "owner", Subaccount: "main", Currency: "USD"}
	for _, tc := range []struct {
		category, subaccount, scope string
		want                        bool
	}{
		{"EQUITY", "main", "OTC", true}, {"EQUITY", "main", "SHARED", false}, {"CUSTODY", "hot_vault", "", false},
		{"CLIENT", "wallet_available", "OTC", false}, {"TRADING", "wallet_inventory", "", false},
		{"CLIENT", "wallet_available", ScopeWallet, true}, {"CLIENT", "wallet_withdraw_frozen", ScopeWallet, true},
		{"CLIENT", "wallet_compliance_hold", ScopeWallet, true}, {"CLIENT", "SETTLEMENT", ScopeWallet, false},
		{"CLIENT", "wallet_other", ScopeWallet, false}, {"CUSTODY", "hot_vault:tron", ScopeWallet, true},
		{"BANK", "va_pool", ScopeWallet, true}, {"TRADING", "wallet_inventory", ScopeWallet, true},
		{"FEE", "convert_fee_revenue", ScopeWallet, true}, {"EQUITY", "main", ScopeWallet, true},
		{"VENUE", "main", ScopeWallet, false}, {"BROKER", "main", ScopeWallet, false}, {"MARGIN", "main", ScopeWallet, false},
	} {
		v := a
		v.Category, v.Subaccount, v.Scope = tc.category, tc.subaccount, tc.scope
		other := "wallet:acct"
		if tc.scope == ScopeWallet {
			v.Key, other = other, v.Key
		}
		if v.valid() != tc.want {
			t.Errorf("%+v", tc)
		}
		if v.Key = other; v.valid() {
			t.Errorf("a key served both books: %+v", tc)
		}
	}
	for _, cat := range []string{"VENUE", "CLIENT", "TRADING", "FEE", "EQUITY", "BANK", "BROKER", "MARGIN"} {
		v := a
		v.Category = cat
		if !v.valid() {
			t.Error(cat)
		}
	}
	for _, tc := range []struct {
		scope, category string
		steps           []step
		replay          bool
		want            error
	}{
		{"", "UNKNOWN", nil, false, ErrInvalid},
		{"", "EQUITY", []step{{"OpenLedgerAccount", 1, nil}}, false, nil},
		{ScopeWallet, "EQUITY", []step{{"OpenWalletAccount", 1, nil}}, false, nil},
		{ScopeWallet, "EQUITY", []step{{"OpenWalletAccount", 0, pgx.ErrNoRows}, {"FindLedgerAccount", 1, nil}}, true, nil},
		{"", "EQUITY", []step{{"OpenLedgerAccount", 0, io.EOF}}, false, io.EOF},
		{"", "EQUITY", []step{{"OpenLedgerAccount", 0, pgx.ErrNoRows}, {"FindLedgerAccount", 1, nil}}, true, nil},
		{"", "EQUITY", []step{{"OpenLedgerAccount", 0, pgx.ErrNoRows}, {"FindLedgerAccount", 0, pgx.ErrNoRows}}, false, ErrConflict},
	} {
		a.Category, a.Scope, a.Key = tc.category, tc.scope, "acct"
		if tc.scope == ScopeWallet {
			a.Key = "wallet:acct"
		}
		tx := &fakeTx{t: t, steps: tc.steps}
		var result Result
		err := New(tx).WithinFacts(t.Context(), func(f *Facts) error {
			var err error
			result, err = f.OpenAccount(t.Context(), a)
			return err
		})
		if !errors.Is(err, tc.want) || len(tx.steps) != 0 || result.Replay != tc.replay || (result.ID > 0) != (tc.want == nil) {
			t.Fatalf("%+v %v", result, err)
		}
	}
}

type trialRows struct {
	pgx.Rows
	data [][]string
}

func (r *trialRows) Close()     {}
func (r *trialRows) Err() error { return nil }
func (r *trialRows) Next() bool { return len(r.data) > 0 }
func (r *trialRows) Scan(dst ...any) error {
	for i, x := range r.data[0] {
		*dst[i].(*string) = x
	}
	r.data = r.data[1:]
	return nil
}

type trialTx struct {
	*fakeTx
	rows *trialRows
}

func (tx *trialTx) BeginTx(ctx context.Context, o pgx.TxOptions) (pgx.Tx, error) {
	_, err := tx.fakeTx.BeginTx(ctx, o)
	return tx, err
}
func (tx *trialTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	return tx.rows, tx.take(sql, args).err
}
func TestTrialSnapshot(t *testing.T) {
	row := []string{"desk", "bank", "BANK", "institution", "cash", "HKD", "OTC", "10", "12", "-2", "-2", "0", "0"}
	for _, tc := range []struct {
		entity             string
		lines              int
		index              int
		value              string
		read, commit, want error
		ok                 bool
	}{
		{"", 0, 0, "", nil, nil, ErrInvalid, false},
		{"desk", 0, 0, "", io.EOF, nil, io.EOF, false},
		{"desk", 0, 0, "", nil, nil, nil, false},
		{"desk", 1, 0, "other", nil, nil, ErrInvalid, false},
		{"desk", 1, 2, "OTHER", nil, nil, ErrInvalid, false},
		{"desk", 1, 6, "WALLET", nil, nil, nil, true},
		{"desk", 1, 6, "WALLET", nil, nil, ErrInvalid, false}, // Still keyed "bank".
		{"desk", 1, 1, "wallet:bank", nil, nil, ErrInvalid, false},
		{"desk", 1, 6, "OTHER", nil, nil, ErrInvalid, false},
		{"desk", 1, 12, "0", nil, io.EOF, ErrCommitUnknown, false},
		{"desk", 1, 11, "0.01", nil, nil, nil, false},
		{"desk", 1, 12, "-0.01", nil, nil, nil, false},
		{"desk", 1, 12, "0", nil, nil, nil, true},
	} {
		rows := &trialRows{}
		if tc.lines > 0 {
			r := append([]string{}, row...)
			r[tc.index] = tc.value
			if tc.ok && tc.value == ScopeWallet {
				r[1] = "wallet:bank"
			}
			rows.data = [][]string{r}
		}
		tx := &trialTx{&fakeTx{t: t, steps: []step{{"RebuildLedger", 0, tc.read}}, commitErr: tc.commit}, rows}
		result, err := New(tx).TrialBalance(t.Context(), tc.entity)
		if !errors.Is(err, tc.want) || result.Balanced != tc.ok || (err != nil && len(result.Accounts) > 0) || (err == nil && len(result.Accounts) != tc.lines) {
			t.Fatalf("trial %+v err %v", result, err)
		}
		if result.Balanced && (result.Accounts[0].Rebuilt != "-2" || result.Accounts[0].Owner != "institution") {
			t.Fatal("projection")
		}
	}
}
