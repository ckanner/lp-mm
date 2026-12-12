//go:build integration

package integration

import (
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
)

func TestLedgerAccountAndJournalContention(t *testing.T) {
	ctx := t.Context()
	for _, rollback := range []bool{false, true} {
		d, _, _ := catalogSchema(t)
		extendSchema(t, d, "00004_ledger")
		a := postgres.Account{Entity: "issuer", Key: "e", Category: "EQUITY", Owner: "desk", Subaccount: "capital", Currency: "USD"}
		first, out := d.contend(t, openAccount(a), openAccount(a), rollback)
		id := out.check(t, nil, !rollback)
		if !rollback && id != first {
			t.Fatal(first, id)
		}
		b := a
		b.Key = "bank"
		b.Category = "BANK"
		apply(ctx, d.a, openAccount(b)).check(t, nil, false)
		j := postgres.Journal{Entity: "issuer", Kind: "OPEN", Reference: "capital-in", Purpose: "bank", Actor: "admin", Lines: []postgres.Entry{
			{Account: "bank", Currency: "USD", Side: "D", Amount: "0.01"},
			{Account: "e", Currency: "USD", Side: "C", Amount: "0.0100"},
		}}
		first, out = d.contend(t, post(j), post(j), rollback)
		id = out.check(t, nil, !rollback)
		if !rollback && id != first {
			t.Fatal(first, id)
		}
		changed := j
		changed.Lines = append([]postgres.Entry{}, j.Lines...)
		changed.Lines[0].Amount = "0.02"
		changed.Lines[1].Amount = "0.02"
		apply(ctx, d.b, post(changed)).check(t, postgres.ErrConflict, false)
		changed.Reference = "off"
		changed.Lines[1].Amount = "0.01"
		apply(ctx, d.b, post(changed)).check(t, postgres.ErrUnbalanced, false)
		s := postgres.New(d.a)
		trial, err := s.TrialBalance(ctx, "issuer")
		requireOK(t, err)
		if !trial.Balanced || len(trial.Accounts) != 2 || trial.Accounts[0].Debits != "0.01" || trial.Accounts[1].Credits != "0.01" || trial.Accounts[0].Stored != "0.01" || trial.Accounts[1].Rebuilt != "-0.01" {
			t.Fatal(trial)
		}
		// Same account and references at another issuer must remain separate.
		a.Entity = "other"
		b.Entity = "other"
		j.Entity = "other"
		apply(ctx, d.b, openAccount(a)).check(t, nil, false)
		apply(ctx, d.b, openAccount(b)).check(t, nil, false)
		apply(ctx, d.b, post(j)).check(t, nil, false)
		_, out = d.contend(t, reverse("issuer", "undo1", id), reverse("issuer", "undo2", id), rollback)
		if rollback {
			out.check(t, nil, false)
		} else {
			out.check(t, postgres.ErrConflict, false)
		}
		trial, err = s.TrialBalance(ctx, "issuer")
		requireOK(t, err)
		if !trial.Balanced || len(trial.Accounts) != 2 || trial.Accounts[0].Stored != "0" || trial.Accounts[1].Rebuilt != "0" {
			t.Fatal(trial)
		}
		trial, err = s.TrialBalance(ctx, "other")
		requireOK(t, err)
		if !trial.Balanced || len(trial.Accounts) != 2 || trial.Accounts[0].Stored != "0.01" || trial.Accounts[1].Rebuilt != "-0.01" {
			t.Fatal(trial)
		}
	}
}
