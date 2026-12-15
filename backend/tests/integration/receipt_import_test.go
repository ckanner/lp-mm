//go:build integration

package integration

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
)

func TestReceiptImport(t *testing.T) {
	ctx := t.Context()
	d := boardSetup(t)
	for _, name := range []string{"00031_ops_recon", "00032_ops_ledger", "00033_ops_payments"} {
		extendSchema(t, d.database, name)
	}
	d.save(t, registry.DictionaryChange{Edit: regEdit("chain"), Kind: "CHANNEL", Code: "ETHEREUM", Name: "Ethereum", ChannelType: "CHAIN"})
	x := clientImport("test-alpha")
	x.Assets = []string{"BTC", "USDT"}
	var client postgres.ClientAccounts
	apply(ctx, d.a, importClient(x, &client)).check(t, nil, false)
	var before string
	const snapshot = `SELECT jsonb_agg(jsonb_build_array(id,balance) ORDER BY id)::text FROM ledger_accounts`
	requireOK(t, d.a.QueryRow(ctx, snapshot).Scan(&before))
	at := orderClock(t, d.database).UTC()
	leg := mv.Leg{LegID: "in", Proof: "receipt-one", ExternalID: "alpha-demo", ExternalVersion: "1", LedgerKey: "inventory", Channel: "ETHEREUM", Network: "ETHEREUM", Currency: "USDT", Amount: "1.45", Reference: strings.Repeat("a", 64), Source: "user-credit"}
	v := mv.Verification{Entity: "issuer", Party: "client", Verifier: "receipt-source", Kind: "RECEIPT", Legs: []mv.Evidence{{Leg: leg, Counter: "suspense", OccurredAt: at.Format(mv.Stamp)}}}
	importer := func(doc mv.Verification) operation {
		return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
			return f.ImportReceipt(ctx, doc)
		}
	}
	lookup := func(entity, proof string, want bool) {
		t.Helper()
		err := postgres.New(d.b).WithinFacts(ctx, func(f *postgres.Facts) error {
			found, err := f.LookupReceipt(ctx, entity, v.Verifier, proof)
			if found != want {
				t.Errorf("lookup %s %s = %v, want %v", entity, proof, found, want)
			}
			return err
		})
		requireOK(t, err)
	}
	lookup(v.Entity, leg.Proof, false)
	for _, alter := range []func(*mv.Verification){
		func(x *mv.Verification) { x.Party = "test-alpha" },
		func(x *mv.Verification) { x.Legs[0].Counter = client.Unallocated },
		func(x *mv.Verification) { x.Legs[0].Leg.ExternalVersion = "2" },
		func(x *mv.Verification) { x.Legs[0].Leg.LedgerKey = "desk" },
		func(x *mv.Verification) { x.Legs[0].Leg.ExternalID = "wrong" },
		func(x *mv.Verification) { x.Legs[0].OccurredAt = at.Add(-time.Hour).Format(mv.Stamp) },
		func(x *mv.Verification) { x.Legs[0].OccurredAt = at.Add(time.Hour).Format(mv.Stamp) },
	} {
		bad := v
		bad.Legs = []mv.Evidence{v.Legs[0]}
		alter(&bad)
		apply(ctx, d.b, importer(bad)).check(t, postgres.ErrInvalid, false)
	}
	winner, other := d.contend(t, importer(v), importer(v), false)
	if winner != other.check(t, nil, true) {
		t.Fatal("changed receipt identity on replay")
	}
	lookup(v.Entity, leg.Proof, true)
	lookup("other", leg.Proof, false)
	original := v.Legs[0]
	v.Legs[0].Leg.Amount = "1.46"
	apply(ctx, d.b, importer(v)).check(t, postgres.ErrConflict, false)
	v.Legs[0] = original
	v.Legs[0].Leg.Proof = "receipt-two"
	v.Legs[0].Leg.Reference = "0x" + strings.ToUpper(leg.Reference)
	apply(ctx, d.b, importer(v)).check(t, postgres.ErrConflict, false)
	lookup(v.Entity, v.Legs[0].Leg.Proof, false)
	v.Party, v.Legs[0].Counter, v.Legs[0].Leg.Reference = x.Party, client.Unallocated, strings.Repeat("b", 64)
	apply(ctx, d.b, importer(v)).check(t, nil, false)
	lookup(v.Entity, v.Legs[0].Leg.Proof, true)
	// Each change below is visible only inside a transaction whose failed
	// receipt import must roll it back. Even a disabled login is a business
	// identity and cannot serve as an independent verifier.
	v.Legs[0].Leg.Proof, v.Legs[0].Leg.Reference = "receipt-three", strings.Repeat("c", 64)
	for _, change := range []string{
		`UPDATE budget_heads SET revision=revision+1,policy=jsonb_set(policy,'{Frozen}','true')
		   WHERE institution_id='test-alpha' AND asset=''`,
		`UPDATE budget_heads SET revision=revision+1,policy=jsonb_set(policy,'{UntilUS}','2')
		   WHERE institution_id='test-alpha' AND asset=''`,
		`UPDATE ledger_accounts SET registry_active=false,registry_revision=2
		   WHERE category='CLIENT' AND owner_key='test-alpha' AND subaccount='UNALLOCATED' AND currency='USDT'`,
		`UPDATE registry_codes SET active=false,revision=revision+1 WHERE kind='CHANNEL' AND code='ETHEREUM'`,
		`INSERT INTO access_users(entity_id,principal,revision,profile,salt,password_hash,encrypted_factor,enabled)
		   VALUES('issuer','receipt-source',1,'{"Organization":"issuer","Principal":"receipt-source"}',
		     repeat('a',16)::bytea,repeat('b',32)::bytea,repeat('c',60)::bytea,false)`,
	} {
		tx, err := d.a.Begin(ctx)
		requireOK(t, err)
		tag, err := tx.Exec(ctx, change)
		requireOK(t, err)
		if tag.RowsAffected() != 1 {
			t.Fatal("missing test fixture")
		}
		err = postgres.New(paymentTx{tx}).WithinFacts(ctx, func(f *postgres.Facts) error {
			_, e := f.ImportReceipt(ctx, v)
			return e
		})
		if !errors.Is(err, postgres.ErrInvalid) {
			t.Fatal("accepted inactive or conflicting authorization", err)
		}
	}
	// A concurrent registry editor commits its disable while the importer
	// waits. The post-lock read must see that commit before accepting proof.
	disable := func(ctx context.Context, _ *postgres.Facts) (postgres.Result, error) {
		_, err := d.a.Exec(ctx, `UPDATE registry_guards SET entity_id=entity_id WHERE entity_id='issuer';
		 UPDATE registry_externals SET active=false,revision=revision+1,disabled_at=clock_timestamp()
		 WHERE entity_id='issuer' AND id='alpha-demo'`)
		return postgres.Result{ID: 1}, err
	}
	_, blocked := d.contend(t, disable, importer(v), false)
	blocked.check(t, postgres.ErrInvalid, false)
	lookup(v.Entity, v.Legs[0].Leg.Proof, false)
	lookup(v.Entity, leg.Proof, true)
	expect(t, d.a, `(SELECT count(*)=2 AND bool_and(body#>>'{Legs,0,Leg,reference}'=source_hash) FROM ops_movement_proofs)
	AND (SELECT count(*)=2 FROM ops_cash_proofs) AND NOT EXISTS(SELECT FROM ops_movements)
	AND NOT EXISTS(SELECT FROM cash_evidence) AND (`+snapshot+` )=$1`, before)
}
