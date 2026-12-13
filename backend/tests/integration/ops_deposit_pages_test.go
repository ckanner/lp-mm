//go:build integration

package integration

import (
	"strings"
	"testing"

	bk "github.com/ckanner/lp-mm/backend/internal/app/books"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/funding"
)

func TestOpsDepositPages(t *testing.T) {
	d, s, _, _ := bookSchema(t)
	opsTrade(t, d)
	opsCashAccounts(t, d)
	ctx := t.Context()
	s.Grants = append(s.Grants, "OPS_CONTEXT")
	p := depositPolicy()
	p.Conversions["USDT"] = capacity.Discount{Rate: "1", Factor: "0.8"}
	apply(ctx, d.a, limitsFor("client", 1, p)).check(t, nil, false)
	first := opsRegister(t, d, s, opsVerified("deposit-a", "USDT", "500", "DEPOSIT"))
	second := opsRegister(t, d, s, opsVerified("deposit-b", "USD", "300", "DEPOSIT"))
	ordinary := opsRegister(t, d, s, opsVerified("regular", "USDT", "500", "RECEIPT"))
	id := func(j ops.Journal) string { return strings.Replace(j.ID, "J-CASH-", "J-", 1) }
	read := func(cursor string) ops.PartyCapacity {
		t.Helper()
		return opsGet(t, d, s, ops.Query{Resource: "capacity", ID: "client", Limit: 1, Cursor: cursor}, "").(ops.PartyCapacity)
	}
	changed := func(cursor string) {
		t.Helper()
		opsGet(t, d, s, ops.Query{Resource: "capacity", ID: "client", Limit: 1, Cursor: cursor}, "VERSION_CONFLICT")
	}
	a := read("")
	x := a.Capacity.Deposit
	if x.Count != "2" || x.Proof != "" || x.Verified == nil || *x.Verified != "700" || x.Principal != "700" || x.NextCursor == "" || len(x.Items) != 1 || x.Items[0] != (ops.DepositLot{Journal: id(first), Asset: "USDT", Amount: "500", Paid: "0", Frozen: "0"}) {
		t.Fatal("first lot or aggregate mixed units", x)
	}
	b := read(x.NextCursor)
	if y := b.Capacity.Deposit; b.AsOf != a.AsOf || y.NextCursor != "" || y.Count != "2" || y.Proof != "" || len(y.Items) != 1 || y.Items[0] != (ops.DepositLot{Journal: id(second), Asset: "USD", Amount: "300", Paid: "0", Frozen: "0"}) {
		t.Fatal("wrong continuation", y)
	}
	// The capacity view links a generic J-n to the ledger's J-CASH-n
	// alias. Follow both references through the same filter as the UI.
	for i, lot := range []ops.DepositLot{x.Items[0], b.Capacity.Deposit.Items[0]} {
		want := []ops.Journal{first, second}[i]
		q := bk.JournalQuery{ReferenceType: "JOURNAL", Reference: lot.Journal}
		found := bookList(t, d, s, q, "")
		if len(found.Items) != 1 || found.Items[0].ID != want.ID || found.Items[0].Kind != "DEPOSIT" {
			t.Fatal("collateral link resolved to the wrong journal", lot, found)
		}
	}
	limited := s
	limited.AllAccounts = false
	limited.Accounts = []string{"cash"}
	partial := opsLine(t, d, limited).Capacity.Deposit
	if partial.Verified == nil || *partial.Verified != "700" || partial.Items != nil || partial.NextCursor != "" || partial.Proof != "" {
		t.Fatal("partial ledger authority disclosed collateral details")
	}
	apply(ctx, d.a, collateralLock(funding.Freeze{Entity: s.Entity, Actor: s.Actor, Institution: "client", Operation: "hold", EvidenceID: 1, Delta: units(t, "150")})).check(t, nil, false)
	changed(x.NextCursor)
	o := opsDue(t, d, s)
	if len(o.Sources) != 3 {
		t.Fatal(o)
	}
	for _, row := range o.Sources {
		if row.Journal == ordinary.ID {
			if row.Purpose != "RECEIPT" || row.Maximum != "500" {
				t.Fatal(row)
			}
		} else if row.Purpose != "DEPOSIT" || row.Maximum != "0" {
			t.Fatal("ordinary grants cannot allocate collateral", row)
		}
	}
	cmd := opsClaim(o, first, "offset", "200")
	opsDo(t, d, s, cmd, "FORBIDDEN")
	s.Grants = append(s.Grants, "DEPOSIT_ALLOCATE")
	before := read("").Capacity.Deposit
	posted := opsDo(t, d, s, cmd, "")
	source := posted.Current.(ops.Obligation).Sources
	if len(source) != 1 || source[0].Journal != first.ID || source[0].Purpose != "DEPOSIT" || source[0].Remaining != "150" {
		t.Fatal("allocation lost the actual purpose", source)
	}
	sameReceipt(t, posted, opsDo(t, d, s, cmd, ""))
	changed(before.NextCursor)
	after := read("").Capacity.Deposit
	if after.Verified == nil || *after.Verified != "700" || after.Principal != "420" || after.Withdrawal == nil || *after.Withdrawal != "120" || after.Offset == nil || *after.Offset != "160" || len(after.Items) != 1 || after.Items[0].Frozen != "150" || after.Items[0].Paid != "200" {
		t.Fatal("mixed native and discounted amounts", after)
	}
	reverse := ops.Reversal{OperationID: "reverse-b", JournalID: second.ID, ExpectedVersion: "1", Proof: "cor-b", Reason: "chargeback"}
	apply(ctx, d.a, opsCorrection(second.ID, reverse.Proof)).check(t, nil, false)
	opsDo(t, d, s, reverse, "")
	changed(after.NextCursor)
	final := read("").Capacity.Deposit
	if final.Count != "1" || final.Proof != id(first) || final.NextCursor != "" || len(final.Items) != 1 || final.Items[0] != after.Items[0] || final.Verified == nil || *final.Verified != "400" || final.Principal != "120" {
		t.Fatal("reversed posting remained eligible", final)
	}
}
