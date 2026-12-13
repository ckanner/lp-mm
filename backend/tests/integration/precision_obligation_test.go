//go:build integration

package integration

import (
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/capacity"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/funding"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

// Customer consideration uses the approved instrument precision. An operator
// typing a new cash amount has a separate, stricter limit.
func TestTradeUsesConfiguredPrecision(t *testing.T) {
	b := boardSetup(t)
	d, s := b.database, b.scope
	payments := paymentBench{registryBench: b.registryBench}
	payments.op.Grants = append(payments.op.Grants, "CASH_READ", "CASH_REGISTER")
	for _, name := range []string{"00031_ops_recon", "00032_ops_ledger", "00033_ops_payments"} {
		extendSchema(t, d, name)
	}
	k := catalog.Key{Entity: s.Entity, Institution: s.Institution, Pair: btcRisk.Instrument}
	p := catalog.Product{Enabled: true, PrecisionSet: true, Spot: k.Pair, QuantityScale: 8, PriceScale: 2, AmountScale: 8,
		Hours:      catalog.Calendar{Always: true},
		Settlement: catalog.Stable{Asset: "USDT", Approved: true, SettlementApproved: true, Source: "observed", HoldingLimit: "300000"}}
	ctx := t.Context()
	apply(ctx, d.a, instrumentWrite(k, p, 1, "operator")).check(t, nil, false)
	requireOK(t, b.importPolicy(t, b.approval))
	for _, c := range []struct{ side, order, quantity, amount string }{
		{"BUY", "one", "0.01000001", "700.7007007"},
		{"BUY", "two", "0.01000009", "700.7063063"},
		{"SELL", "three", "0.01000001", "699.2007992"},
	} {
		q := orderQuote(t, d, s, orders.Request{Pair: k.Pair, Side: c.side}, nil)
		x := orders.Intent{ClientOrderID: c.order, QuoteID: q.QuoteID, Quantity: c.quantity, SeenPrice: q.Levels[0].Price}
		var got orders.Receipt
		apply(ctx, d.a, executeOrder(s, x, &got)).check(t, nil, false)
		if got.Amount != c.amount {
			t.Fatal(got)
		}
		apply(ctx, d.b, executeOrder(s, x, &got)).check(t, nil, true)
		if got.Amount != c.amount || got.Mismatch {
			t.Fatal(got)
		}
	}
	expect(t, d.b, `(SELECT count(*) FROM obligations)=3 AND (SELECT count(*) FROM order_receipts)=3
 AND EXISTS(SELECT FROM obligations WHERE receive_currency='USDT' AND receivable=700.7007007)
 AND EXISTS(SELECT FROM obligations WHERE pay_currency='USDT' AND payable=699.2007992)`)

	// Only normal-scale cash enters. Leg 1 consumes its exact debt, leaving
	// a seven-place residual which leg 2 must exhaust without any rounding.
	admin := opsAdmin()
	for _, n := range []string{"700.7007007", "700.7007000"} {
		apply(ctx, d.a, opsTrust(opsVerified("invalid", "USDT", n, "RECEIPT"))).check(t, postgres.ErrInvalid, false)
	}
	for _, chain := range []string{"BITCOIN", "ETHEREUM"} {
		payments.save(t, registry.DictionaryChange{Edit: regEdit("add-chain-" + chain), Kind: "CHANNEL", Code: chain, Name: chain, ChannelType: "CHAIN"})
	}
	in := exactPayment(t, &payments, "a", "USDT", "701")
	rest := exactPayment(t, &payments, "b", "USDT", "700.407007")
	coin := exactPayment(t, &payments, "c", "BTC", "-0.0200001")
	btc := exactPayment(t, &payments, "d", "BTC", "0.01000001")
	out := exactPayment(t, &payments, "e", "USDT", "-700")
	due := func(id string) ops.Obligation {
		t.Helper()
		return opsGet(t, d, admin, ops.Query{Resource: "obligations", ID: id}, "").(ops.Obligation)
	}
	use := func(id string, j ops.Journal, op, good string, bad ...string) {
		t.Helper()
		current := due(id)
		for _, n := range bad {
			opsDo(t, d, admin, opsClaim(current, j, op, n), "ALLOCATION_EXCEEDED")
			if now := due(id); now.Version != current.Version || now.CashVersion != current.CashVersion || len(now.Allocations) != len(current.Allocations) {
				t.Fatal("rejected allocation changed state", now)
			}
		}
		cmd := opsClaim(current, j, op, good)
		var receipt ops.Receipt
		if op == "residual" {
			revoked := admin
			revoked.AllAccounts = false
			opsDo(t, d, revoked, cmd, "FORBIDDEN")
			other := cmd
			other.OperationID = "competing"
			_, wait := d.contend(t, opsWrite(admin, cmd, &receipt), opsWrite(admin, other, nil), false)
			opsWant(t, wait.err, "VERSION_CONFLICT")
			padded := cmd
			padded.Amount += "0"
			opsDo(t, d, admin, padded, "OPERATION_MISMATCH")
		} else {
			receipt = opsDo(t, d, admin, cmd, "")
		}
		sameReceipt(t, receipt, opsDo(t, d, admin, cmd, ""))
		o := receipt.Current.(ops.Obligation)
		if !o.AllocationOnly || len(o.Allocations) != 1 || o.Allocations[0].Amount != good {
			t.Fatal(o)
		}
	}
	use("S-1", in, "first", "700.7007007", "0.0000001", "700.7007006", "700.7007008", "700.70070070", "701")
	if due("S-1").State != "DELIVERY" || opsLine(t, d, admin).Capacity.Used == "0" {
		t.Fatal("early release")
	}
	// The two buys and one sell share a budget. Each delivery releases
	// only the original order's amount and signed quantity. Daily usage
	// includes all three completed customer trades throughout.
	outstanding := func(used, net string) {
		t.Helper()
		var gotUsed, gotNet, day string
		requireOK(t, d.b.QueryRow(ctx, `SELECT trim_scale(c.used)::text,trim_scale(b.net_qty)::text,
 (SELECT trim_scale(sum(consumed))::text FROM daily_limits WHERE entity_id=c.entity_id)
 FROM capacity_usage c JOIN budget_heads b USING(entity_id,institution_id)
 WHERE c.entity_id='issuer' AND c.institution_id='client' AND c.currency='USD' AND b.asset='BTC'`).Scan(&gotUsed, &gotNet, &day))
		if gotUsed != used || gotNet != net || day != "2100.63" {
			t.Fatalf("other tickets changed: used=%s BTC=%s daily=%s, want %s/%s/2100.63", gotUsed, gotNet, day, used, net)
		}
	}
	outstanding("2100.63", "0.01000009")
	use("S-1", coin, "ship-one", "0.01000001")
	outstanding("1399.92", "0.00000008")
	use("S-2", in, "residual", "0.2992993", "0.2992992", "0.2992994", "0.29929930", "700.7063063")
	if x := due("S-2").Incoming.Open; x != "700.407007" {
		t.Fatal(x)
	}
	use("S-2", rest, "balance", "700.407007", "700.4070070")
	use("S-2", coin, "ship-two", "0.01000009")
	outstanding("699.21", "-0.01000001")
	use("S-3", btc, "collect", "0.01000001")
	use("S-3", out, "settle", "699.2007992", "699.2007991", "699.2007993", "699.20079920")
	outstanding("0", "0")
	expect(t, d.b, `(SELECT count(*) FROM settlement_status WHERE released AND received=receivable AND delivered=payable)=3
 AND (SELECT count(*) FROM settlement_actions WHERE effect='RELEASE')=3
 AND (SELECT count(*) FROM ops_movements)=5 AND (SELECT count(*) FROM registry_movements)=5
 AND (SELECT count(*) FROM settlement_actions)=7 AND (SELECT used FROM capacity_usage)=0
 AND NOT EXISTS(SELECT FROM ledger_accounts WHERE category='CLIENT' AND subaccount<>'UNALLOCATED' AND balance<>0)
 AND (SELECT balance FROM ledger_accounts WHERE account_key='suspense' AND currency='USDT')=0.7992008`)
}

// A collateral hold is internal risk state. It must be possible to release
// the exact frozen portion even if its precision exceeds the entry form's.
func TestDepositFreezePrecision(t *testing.T) {
	d, _, _ := fundingSchema(t)
	ctx := t.Context()
	cashAccounts(t, d, "client", "USDT")
	policy := depositPolicy()
	policy.Conversions["USDT"] = capacity.Discount{Rate: "1", Factor: "1"}
	apply(ctx, d.a, limitsFor("", 0, dailyRule("5000000"))).check(t, nil, false)
	apply(ctx, d.a, limitsFor("client", 0, policy)).check(t, nil, false)
	p := receiptProof(t, "margin-cash", "USDT", "1")
	p.Kind, p.Counter = funding.Deposit, "margin"
	id := apply(ctx, d.a, registerCash(p)).check(t, nil, false)
	x := funding.Freeze{Entity: "issuer", Institution: "client", Operation: "hold", Actor: "finance", EvidenceID: id, Delta: units(t, "0.0000001")}
	apply(ctx, d.a, collateralLock(x)).check(t, nil, false)
	apply(ctx, d.b, collateralLock(x)).check(t, nil, true)
	expect(t, d.a, "(SELECT frozen FROM deposit_lots)=0.0000001")
	x.Operation, x.Delta = "release", x.Delta.Neg()
	apply(ctx, d.a, collateralLock(x)).check(t, nil, false)
	expect(t, d.a, "(SELECT frozen FROM deposit_lots)=0 AND (SELECT count(*) FROM deposit_freezes)=2 AND (SELECT count(*) FROM journals)=1")
}

// Exercise the current movement proof and customer whitelist with synthetic sources.
func exactPayment(t *testing.T, d *paymentBench, id, asset, qty string) ops.Journal {
	t.Helper()
	ctx := t.Context()
	var key string
	requireOK(t, d.a.QueryRow(ctx, "SELECT account_key FROM registry_bindings WHERE entity_id='issuer' AND external_id='alpha-demo' AND currency=$1", asset).Scan(&key))
	chain, address := "BITCOIN", "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4"
	if asset == "USDT" {
		chain, address = "ETHEREUM", "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed"
	}
	l := mv.Leg{LegID: "in", Proof: "proof-" + id, ExternalID: "alpha-demo", ExternalVersion: "1", LedgerKey: key, Channel: chain, Network: chain, Currency: asset, Amount: qty, Reference: strings.Repeat(id, 64), Source: "customer-alias"}
	kind, targetRef := "RECEIPT", ""
	if strings.HasPrefix(qty, "-") {
		target := registry.RecipientChange{Edit: regEdit("register-" + id), ID: "wallet-" + id, OwnerKind: "CUSTOMER", Party: "client", Currency: asset, Channel: chain, Network: chain, Address: address}
		d.save(t, target)
		fp, e := registry.TargetProof("issuer", nil, target)
		requireOK(t, e)
		kind, l.LegID, l.Source, l.RecipientID, l.RecipientVersion, targetRef = "DELIVERY", "out", "", target.ID, "1", fp
	}
	c := mv.Command{OperationID: "record-" + id, Kind: kind, Party: "client", Reason: "verified locally", Legs: []mv.Leg{l}}
	v := mv.Verification{Entity: "issuer", Kind: kind, Party: "client", Verifier: "auditor", Legs: []mv.Evidence{{Leg: l, Counter: "suspense", TargetRef: targetRef, OccurredAt: d.paymentAt(t)}}}
	apply(ctx, d.a, paymentTrust(v)).check(t, nil, false)
	return *d.submit(t, d.confirmed(t, c), "").Journal
}
