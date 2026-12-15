package postgres

import (
	"io"
	"strings"
	"testing"

	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	"github.com/jackc/pgx/v5"
)

func sampleReceiptImport() mv.Verification {
	_, v, _ := paymentSample("RECEIPT")
	v.Verifier = "receipt-source"
	l := &v.Legs[0].Leg
	l.Source, l.Currency, l.Channel, l.Network = "user-credit", "USDT", "ETHEREUM", "ETHEREUM"
	l.Reference = strings.Repeat("a", 64)
	return v
}

func TestImportReceipt(t *testing.T) {
	v := sampleReceiptImport()
	write := func(f *Facts) error { _, err := f.ImportReceipt(t.Context(), v); return err }
	for _, change := range []func(*mv.Verification){
		func(v *mv.Verification) { v.Verifier = "operator" },
		func(v *mv.Verification) { v.Kind = "DEPOSIT" },
		func(v *mv.Verification) { v.Replaces = "J-CASH-7" },
		func(v *mv.Verification) { v.Legs = nil },
		func(v *mv.Verification) { v.Legs[0].Counter = "" },
		func(v *mv.Verification) { v.Legs[0].Leg.Source = "other" },
		func(v *mv.Verification) {
			v.Legs[0].Leg.Currency = "BTC"
			v.Legs[0].Leg.Network = "BITCOIN"
			v.Legs[0].Leg.Channel = "BITCOIN"
		},
		func(v *mv.Verification) { v.Legs[0].Leg.Reference = "bad" },
	} {
		v = sampleReceiptImport()
		change(&v)
		orderRun(t, nil, write, ErrInvalid)
	}
	v = sampleReceiptImport()
	guard, allowed, denied := rowOf("ShareRegistry", v.Entity), rowOf("ReceiptScope", true), rowOf("ReceiptScope", false)
	movement, cash := rowOf("ImportMovement", orderUS), rowOf("TrustCash", int64(1))
	success := []sqlStep{guard, allowed, movement, cash, allowed}
	replay := []sqlStep{guard, allowed, sqlError("ImportMovement", pgx.ErrNoRows), rowOf("SameMovementImport", orderUS),
		sqlError("TrustCash", pgx.ErrNoRows), rowOf("SameTrustCash", int64(1)), allowed}
	for i, steps := range [][]sqlStep{success, replay} {
		orderRun(t, steps, func(f *Facts) error {
			got, err := f.ImportReceipt(t.Context(), v)
			if got.ID != orderUS || got.Replay != (i == 1) || v.Legs[0].Leg.Reference != strings.Repeat("a", 64) {
				t.Fatal(got, err)
			}
			return err
		}, nil)
	}
	orderInterrupt(t, success, write)
	orderRun(t, []sqlStep{sqlError("ShareRegistry", pgx.ErrNoRows)}, write, ErrInvalid)
	orderRun(t, []sqlStep{guard, denied}, write, ErrInvalid)
	orderRun(t, []sqlStep{guard, allowed, movement, cash, denied}, func(f *Facts) error {
		_ = write(f)
		return nil // a late refusal must poison even a careless caller
	}, ErrInvalid)
	orderRun(t, []sqlStep{guard, allowed, sqlError("ImportMovement", pgx.ErrNoRows), sqlError("SameMovementImport", pgx.ErrNoRows)}, write, ErrConflict)
}

func TestLookupReceipt(t *testing.T) {
	for _, tc := range []struct {
		entity, verifier, proof string
		present                 bool
		steps                   []sqlStep
		err                     error
	}{
		{"", "receipt-source", "p1", false, nil, ErrInvalid},
		{"desk", "operator", "p1", false, nil, ErrInvalid},
		{"desk", "receipt-source", "", false, nil, ErrInvalid},
		{"desk", "receipt-source", "12345678", false, nil, ErrInvalid},
		{"desk", "receipt-source", "p1", false, []sqlStep{sqlError("LookupReceipt", io.EOF)}, io.EOF},
		{"desk", "receipt-source", "p1", false, []sqlStep{rowOf("LookupReceipt", false)}, nil},
		{"desk", "receipt-source", "p1", true, []sqlStep{rowOf("LookupReceipt", true)}, nil},
	} {
		orderRun(t, tc.steps, func(f *Facts) error {
			got, err := f.LookupReceipt(t.Context(), tc.entity, tc.verifier, tc.proof)
			if got != tc.present {
				t.Fatal(got, err)
			}
			return err
		}, tc.err)
	}
}
