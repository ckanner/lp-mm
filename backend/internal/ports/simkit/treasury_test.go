package simkit

import (
	"errors"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

func pool(t *testing.T, x *Treasury, p Pool) ports.Balance {
	t.Helper()
	b := x.pools[p]
	if b == nil {
		t.Fatal("no pool", p)
	}
	return *b
}

func usdt(t *testing.T, id, value string) Intent {
	return Intent{PayoutID: id, Network: "ERC20", Counterparty: ports.NewSecret("0x1"), Target: ports.NewSecret("0x1"), Pool: token, Cost: gas, Amount: dec(t, value), Content: id}
}

func TestTreasuryConfiguration(t *testing.T) {
	h := newHooks(t)
	ok := Opening{cash, dec(t, "1")}
	for name, err := range map[string]error{
		"account": second(NewTreasury(h, "", 1, ok)), "page": second(NewTreasury(h, "a", 0, ok)), "no pool": second(NewTreasury(h, "a", 1)),
		"twice": second(NewTreasury(h, "a", 1, ok, ok)), "asset": second(NewTreasury(h, "a", 1, Opening{Pool: Pool{Asset: "EUR"}})),
		"negative": second(NewTreasury(h, "a", 1, Opening{cash, dec(t, "-1")})),
	} {
		if !errors.Is(err, ports.ErrInvalid) {
			t.Error(name, err)
		}
	}
}

func second[T any](_ T, err error) error { return err }

// 1000 USDT is accepted, 600 arrives, and the rest is either paid or refused.
func TestPartialPayout(t *testing.T) {
	for _, finish := range []bool{true, false} {
		x := newTreasury(t)
		o, err := x.Initiate(t.Context(), usdt(t, "P1", "1000"))
		if err != nil || o.Outcome != ports.Accepted || pool(t, x, token).InTransit != dec(t, "1000") {
			t.Fatal(o, err)
		}
		if err := x.Pay("P1", dec(t, "600"), dec(t, "0.0004")); err != nil {
			t.Fatal(err)
		}
		o, err = x.QueryPayout(t.Context(), "P1")
		if err != nil || o.Outcome != ports.Partial || o.Final() || o.Settled != dec(t, "600") || o.Cost != (ports.Money{Asset: "ETH", Value: dec(t, "0.0004")}) {
			t.Fatal(o, err)
		}
		if b, g := pool(t, x, token), pool(t, x, gas); b.Posted != dec(t, "4400") || b.InTransit != dec(t, "400") || g.Posted != dec(t, "0.0006") {
			t.Fatal(b, g)
		}
		if finish {
			err = x.Settle("P1", dec(t, "0.0001"))
		} else {
			err = x.Fail("P1", "NETWORK_REJECTED")
		}
		if err != nil {
			t.Fatal(err)
		}
		o, _ = x.QueryPayout(t.Context(), "P1")
		b := pool(t, x, token)
		if !o.Final() || !o.Valid() || b.InTransit.Sign() != 0 {
			t.Fatal(o, b)
		}
		if finish && (o.Outcome != ports.Succeeded || b.Posted != dec(t, "4000") || o.Cost.Value != dec(t, "0.0005")) {
			t.Fatal(o, b)
		}
		if !finish && (o.Outcome != ports.Partial || o.Failed != dec(t, "400") || b.Posted != dec(t, "4400")) {
			t.Fatal(o, b)
		}
		if err := x.Fail("P1", "late"); !errors.Is(err, ports.ErrConflict) {
			t.Fatal("a final payout changed", err)
		}
		if err := x.Settle("P1", dec(t, "0")); !errors.Is(err, ports.ErrInvalid) {
			t.Fatal("paid again", err)
		}
	}
}

// However often a payout_id is sent, and whatever happened to the replies, the
// funds leave once.
func TestPayoutOnce(t *testing.T) {
	x := newTreasury(t)
	in := usdt(t, "P1", "1000")
	x.FailNext(OpPayout, UpstreamLost, TimeoutExecuted)
	for range 2 {
		if o, err := x.Initiate(t.Context(), in); !errors.Is(err, ports.ErrUnknown) || o != ports.UnknownPayout("P1") {
			t.Fatal("a lost reply must stay unknown", o, err)
		}
	}
	first, err := x.Initiate(t.Context(), in)
	if err != nil || first.Outcome != ports.Accepted {
		t.Fatal(first, err)
	}
	if err := x.Settle("P1", dec(t, "0.0004")); err != nil {
		t.Fatal(err)
	}
	last, err := x.Initiate(t.Context(), in)
	if err != nil || last.Outcome != ports.Succeeded {
		t.Fatal(last, err)
	}
	other := in
	other.Counterparty = ports.NewSecret("0x2")
	if o, err := x.Initiate(t.Context(), other); !errors.Is(err, ports.ErrConflict) || o != ports.UnknownPayout("P1") {
		t.Fatal(o, err)
	}
	if b := pool(t, x, token); x.Calls(OpPayout) != 5 || b.Posted != dec(t, "4000") || b.InTransit.Sign() != 0 || len(x.booked) != 2 {
		t.Fatal("paid more than once", b, x.booked)
	}
}

// Finding nothing, or getting no reply, says nothing about the outcome.
func TestEmptyQueryIsUnknown(t *testing.T) {
	x := newTreasury(t)
	if o, err := x.QueryPayout(t.Context(), "P1"); !errors.Is(err, ports.ErrNotFound) || !errors.Is(err, ports.ErrUnknown) || o != ports.UnknownPayout("P1") {
		t.Fatal(o, err)
	}
	if _, err := x.Initiate(t.Context(), usdt(t, "P1", "1")); err != nil {
		t.Fatal(err)
	}
	x.FailNext(OpQuery, TimeoutExecuted)
	if o, err := x.QueryPayout(t.Context(), "P1"); !errors.Is(err, ports.ErrTimeout) || o != ports.UnknownPayout("P1") {
		t.Fatal(o, err)
	}
}

func TestAuthoritativeFailures(t *testing.T) {
	x := newTreasury(t)
	o, err := x.Initiate(t.Context(), usdt(t, "P1", "5000.000001"))
	if err != nil || o.Outcome != ports.FailedUnpaid || !o.Final() || o.Reason != "INSUFFICIENT_FUNDS" || pool(t, x, token).InTransit.Sign() != 0 {
		t.Fatal(o, err)
	}
	if _, err = x.Initiate(t.Context(), usdt(t, "P2", "5000")); err != nil {
		t.Fatal(err)
	}
	// Funds in transit are still posted, but they cannot be promised twice.
	if o, _ = x.Initiate(t.Context(), usdt(t, "P3", "0.000001")); o.Outcome != ports.FailedUnpaid || pool(t, x, token).Posted != dec(t, "5000") {
		t.Fatal(o)
	}
	if err = x.Fail("P2", "BANK_REJECTED"); err != nil {
		t.Fatal(err)
	}
	o, _ = x.QueryPayout(t.Context(), "P2")
	if o.Outcome != ports.FailedUnpaid || !o.Valid() || o.Reason != "BANK_REJECTED" || pool(t, x, token).Posted != dec(t, "5000") || len(x.booked) != 0 {
		t.Fatal(o)
	}
	in := usdt(t, "P4", "1")
	in.Pool.Network = "SOL"
	if o, err := x.Initiate(t.Context(), in); !errors.Is(err, ports.ErrInvalid) || o != ports.UnknownPayout("P4") {
		t.Fatal(o, err)
	}
	in = usdt(t, "P4", "1")
	in.Cost.Asset = "TRX"
	if _, err := x.Initiate(t.Context(), in); !errors.Is(err, ports.ErrInvalid) {
		t.Fatal(err)
	}
}

func TestBrokenScripts(t *testing.T) {
	x := newTreasury(t)
	zero, one := dec(t, "0"), dec(t, "1")
	for name, err := range map[string]error{
		"pay": x.Pay("none", one, zero), "settle": x.Settle("none", zero), "fail": x.Fail("none", ""), "return": second(x.Return("none", one, zero)),
	} {
		if !errors.Is(err, ports.ErrNotFound) {
			t.Error(name, err)
		}
	}
	if _, err := x.Initiate(t.Context(), usdt(t, "P1", "10")); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"nothing": x.Pay("P1", zero, zero), "too much": x.Pay("P1", dec(t, "10.000001"), zero), "precision": x.Pay("P1", dec(t, "0.0000001"), zero),
		"negative cost": x.Pay("P1", one, dec(t, "-1")), "no gas": x.Pay("P1", one, dec(t, "0.0011")),
		"unpaid return": second(x.Return("P1", one, zero)),
	} {
		if !errors.Is(err, ports.ErrInvalid) {
			t.Error(name, err)
		}
	}
	if o, _ := x.QueryPayout(t.Context(), "P1"); o.Outcome != ports.Accepted || len(x.booked) != 0 {
		t.Fatal("a refused step had an effect", o)
	}
}

// 998 was paid and completed. The bank returns 980 and keeps 18.
func TestBankReturn(t *testing.T) {
	x := newTreasury(t)
	in := Intent{PayoutID: "P1", Network: "USD_ABA", Counterparty: ports.NewSecret("Ada"), Target: ports.NewSecret("Ada"), Pool: cash, Cost: cash, Amount: dec(t, "998")}
	if _, err := x.Initiate(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if err := x.Settle("P1", dec(t, "0.80")); err != nil {
		t.Fatal(err)
	}
	before, _ := x.QueryPayout(t.Context(), "P1")
	if got := pool(t, x, cash).Posted; got != dec(t, "4001.2") {
		t.Fatal(got)
	}
	for name, err := range map[string]error{
		"over": second(x.Return("P1", dec(t, "998.01"), dec(t, "0"))), "all fee": second(x.Return("P1", dec(t, "18"), dec(t, "18"))),
		"negative": second(x.Return("P1", dec(t, "10"), dec(t, "-1"))), "precision": second(x.Return("P1", dec(t, "10.001"), dec(t, "1"))),
	} {
		if !errors.Is(err, ports.ErrInvalid) {
			t.Error(name, err)
		}
	}
	id, err := x.Return("P1", dec(t, "998"), dec(t, "18"))
	if err != nil || !id.Valid() || pool(t, x, cash).Posted != dec(t, "4981.2") {
		t.Fatal(id, err, pool(t, x, cash))
	}
	after, _ := x.QueryPayout(t.Context(), "P1")
	line := x.booked[len(x.booked)-1]
	if after != before || after.Outcome != ports.Succeeded || line.Kind != ports.PayoutReturn || line.Amount != dec(t, "980") || line.Deducted != dec(t, "18") || line.PayoutID != "P1" {
		t.Fatal("the return must not rewrite the payout", after, line)
	}
	if _, err := x.Return("P1", dec(t, "0.01"), dec(t, "0")); !errors.Is(err, ports.ErrInvalid) {
		t.Fatal("returned more than was paid", err)
	}
}

func receive(t *testing.T, x *Treasury, a Arrival) (id ports.TransferID, err error) {
	t.Helper()
	err = x.Script(func() error { id, err = x.Receive(a); return err })
	return id, err
}

func TestArrivals(t *testing.T) {
	x := newTreasury(t)
	a := Arrival{Pool: token, Network: "ERC20", TxID: "0xabc", Amount: dec(t, "100"), Risk: ports.RiskHigh, Confirming: true}
	id, err := receive(t, x, a)
	if err != nil || id.Env != Env || id.ExternalTxID != "0xabc" || pool(t, x, token).Posted != dec(t, "5000") || len(x.booked) != 0 {
		t.Fatal("unconfirmed funds count", id, err)
	}
	if _, err := receive(t, x, a); !errors.Is(err, ports.ErrConflict) {
		t.Fatal(err)
	}
	a.Line, a.Confirming, a.Risk = 1, false, ports.Unscreened
	if next, err := receive(t, x, a); err != nil || next == id || pool(t, x, token).Posted != dec(t, "5100") {
		t.Fatal("a second line of one transaction is a separate movement", next, err)
	}
	a.TxID = ""
	if next, err := receive(t, x, a); err != nil || next.ExternalTxID == "" {
		t.Fatal(next, err)
	}
	for name, change := range map[string]func(*Arrival){
		"pool": func(a *Arrival) { a.Pool.Vault = "COLD" }, "amount": func(a *Arrival) { a.Amount = amount.Decimal{} }, "risk": func(a *Arrival) { a.Risk = "MAYBE" },
	} {
		bad := a
		change(&bad)
		if _, err := receive(t, x, bad); !errors.Is(err, ports.ErrInvalid) {
			t.Error(name, err)
		}
	}
	var kinds []ports.EventKind
	for _, p := range x.Drain() {
		f, err := x.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		line, err := f.Transfer()
		if err != nil || (f.Kind == ports.EventScreening) != (line.Risk == ports.RiskHigh) {
			t.Fatal("only a screening event may carry a risk", line, err)
		}
		kinds = append(kinds, f.Kind)
	}
	if len(kinds) != 4 || kinds[0] != ports.EventTransfer || kinds[1] != ports.EventScreening {
		t.Fatal(kinds)
	}
	for _, wrong := range []Pool{cash, {Asset: "USDT", Network: "SOL", Vault: "HOT"}} {
		if err := x.Confirm(id, wrong); !errors.Is(err, ports.ErrNotFound) {
			t.Fatal(err)
		}
	}
	if err := x.Confirm(id, token); err != nil {
		t.Fatal(err)
	}
	if err := x.Confirm(id, token); !errors.Is(err, ports.ErrNotFound) {
		t.Fatal("booked twice", err)
	}
	if line := x.booked[2]; line.ID != id || line.Status != ports.Booked || line.Risk != ports.RiskHigh || pool(t, x, token).Posted != dec(t, "5300") {
		t.Fatal(line)
	}
}

// A payment that arrives while pages are being read belongs to the next cut.
func TestStatementCut(t *testing.T) {
	x := newTreasury(t)
	in := Arrival{Pool: cash, Network: "USD_ABA", Amount: dec(t, "10"), Counterparty: ports.NewSecret("Ada")}
	empty, err := x.ListBalancesAndTransfers(t.Context(), "")
	if err != nil || empty.More || len(empty.Transfers) != 0 || len(empty.Balances) != 3 {
		t.Fatal(empty, err)
	}
	for range 3 {
		if _, err := receive(t, x, in); err != nil {
			t.Fatal(err)
		}
	}
	first, err := x.ListBalancesAndTransfers(t.Context(), empty.Next)
	if err != nil || !first.More || len(first.Transfers) != 2 || first.Balances[0].Posted != dec(t, "5030") {
		t.Fatal(first, err)
	}
	if _, err := receive(t, x, in); err != nil {
		t.Fatal(err)
	}
	last, err := x.ListBalancesAndTransfers(t.Context(), first.Next)
	if err != nil || last.More || len(last.Transfers) != 1 || last.Balances[0] != first.Balances[0] {
		t.Fatal("the cut moved", last, err)
	}
	next, err := x.ListBalancesAndTransfers(t.Context(), last.Next)
	if err != nil || next.More || len(next.Transfers) != 1 || next.Balances[0].Posted != dec(t, "5040") || next.Transfers[0] != x.booked[3] {
		t.Fatal(next, err)
	}
	next.Transfers[0].PayoutID, next.Balances[0].Vault = "changed", "changed"
	if again, _ := x.ListBalancesAndTransfers(t.Context(), last.Next); again.Transfers[0].PayoutID != "" || again.Balances[0].Vault != "" {
		t.Fatal("a caller changed the statement")
	}
	for _, c := range []ports.Cursor{"x", "0", "0.x", "x.0", "-1.0", "99.0", "0.-1", "0.1", "1.4"} {
		if page, err := x.ListBalancesAndTransfers(t.Context(), c); !errors.Is(err, ports.ErrInvalid) || page.Balances != nil {
			t.Error("accepted cursor", c, err)
		}
	}
	x.FailNext(OpStatement, UpstreamLost)
	if page, err := x.ListBalancesAndTransfers(t.Context(), ""); !errors.Is(err, ports.ErrUnknown) || page.Balances != nil {
		t.Fatal("an unreadable statement must not look empty", page, err)
	}
}

// The first call was executed and only its answer was lost. A malformed retry
// must not be told that nothing was sent.
func TestMalformedRetryConflicts(t *testing.T) {
	x := newTreasury(t)
	bad := usdt(t, "P1", "1000")
	bad.Malformed = true
	if o, err := x.Initiate(t.Context(), bad); !errors.Is(err, ports.ErrInvalid) || o != ports.UnknownPayout("P1") || x.Calls(OpPayout) != 0 {
		t.Fatal("a new malformed request sends nothing", o, err)
	}
	x.FailNext(OpPayout, TimeoutExecuted)
	if _, err := x.Initiate(t.Context(), usdt(t, "P1", "1000")); !errors.Is(err, ports.ErrTimeout) {
		t.Fatal(err)
	}
	if o, err := x.Initiate(t.Context(), bad); !errors.Is(err, ports.ErrConflict) || errors.Is(err, ports.ErrInvalid) || o != ports.UnknownPayout("P1") {
		t.Fatal(o, err)
	}
	if o, err := x.QueryPayout(t.Context(), "P1"); err != nil || o.Outcome != ports.Accepted {
		t.Fatal(o, err)
	}
}

func TestFrozenFunds(t *testing.T) {
	x := newTreasury(t)
	if err := x.Freeze(token, dec(t, "4000")); err != nil {
		t.Fatal(err)
	}
	if b := pool(t, x, token); b.Frozen != dec(t, "4000") || b.Posted != dec(t, "5000") {
		t.Fatal("frozen funds stay posted", b)
	}
	if o, err := x.Initiate(t.Context(), usdt(t, "P1", "1000.000001")); err != nil || o.Outcome != ports.FailedUnpaid {
		t.Fatal("frozen funds were promised", o, err)
	}
	if o, err := x.Initiate(t.Context(), usdt(t, "P2", "1000")); err != nil || o.Outcome != ports.Accepted {
		t.Fatal(o, err)
	}
	for name, value := range map[string]string{"in transit": "4000.000001", "negative": "-1", "precision": "0.0000001"} {
		if err := x.Freeze(token, dec(t, value)); !errors.Is(err, ports.ErrInvalid) || pool(t, x, token).Frozen != dec(t, "4000") {
			t.Error(name, err)
		}
	}
	if err := x.Freeze(Pool{Asset: "USDT"}, dec(t, "1")); !errors.Is(err, ports.ErrNotFound) {
		t.Fatal(err)
	}
	if err := x.Freeze(token, amount.Decimal{}); err != nil || pool(t, x, token).Frozen.Sign() != 0 {
		t.Fatal(err)
	}
}

// What the provider says may arrive late, change or contradict itself. It never
// becomes another movement, and it moves no balance.
func TestOneMovement(t *testing.T) {
	x := newTreasury(t)
	in := Arrival{Pool: token, Network: "ERC20", TxID: "0xAB", Destination: "0x1", Contract: "0x2", Counterparty: ports.NewSecret("0x3"), Amount: dec(t, "5"), Confirming: true, Confirmations: 3}
	var id ports.TransferID
	if err := x.Script(func() (err error) { id, err = x.Receive(in); return err }); err != nil {
		t.Fatal(err)
	}
	find := func() ports.Transfer {
		t.Helper()
		other := id
		other.ExternalTxID = "0xab"
		line, err := x.QueryTransfer(t.Context(), other)
		if err != nil || line.ID != id {
			t.Fatal(line, err)
		}
		return line
	}
	if line := find(); line.Status != ports.Confirming || line.Confirmations != 3 || line.Risk != ports.Unscreened {
		t.Fatal(line)
	}
	// Fewer than before: the block has been replaced.
	if err := x.Restate(id, func(l *ports.Transfer) { l.Confirmations = 1 }); err != nil || find().Confirmations != 1 {
		t.Fatal(err, find())
	}
	if err := x.Screen(id, ports.RiskClear); err != nil || find().Risk != ports.RiskClear {
		t.Fatal(err, find())
	}
	if err := x.Confirm(id, token); err != nil {
		t.Fatal(err)
	}
	x.Drain()
	if err := x.Screen(id, ports.RiskHigh); err != nil || find().Risk != ports.RiskHigh || find().Status != ports.Booked {
		t.Fatal(err, find())
	}
	f, err := x.Open(x.Drain()[0])
	if err != nil || f.Kind != ports.EventScreening {
		t.Fatal(f.Kind, err)
	}
	if line, err := f.Transfer(); err != nil || line != find() {
		t.Fatal(line, err)
	}
	if err := x.Restate(id, func(l *ports.Transfer) { l.Counterparty = ports.NewSecret("0x4") }); err != nil || find().Counterparty.Reveal() != "0x4" {
		t.Fatal(err)
	}
	before := pool(t, x, token)
	for name, change := range map[string]func(*ports.Transfer){
		"number": func(l *ports.Transfer) { l.ID.LineIndex++ }, "status": func(l *ports.Transfer) { l.Status = ports.Confirming }, "amount": func(l *ports.Transfer) { l.Amount = amount.Decimal{} },
	} {
		if err := x.Restate(id, change); !errors.Is(err, ports.ErrInvalid) {
			t.Error(name, err)
		}
	}
	if err := x.Screen(id, ports.Unscreened); !errors.Is(err, ports.ErrInvalid) {
		t.Error(err)
	}
	none := id
	none.LineIndex = 9
	if err := errors.Join(x.Restate(none, func(*ports.Transfer) {}), x.Screen(none, ports.RiskHigh)); !errors.Is(err, ports.ErrNotFound) {
		t.Error(err)
	}
	if line, err := x.QueryTransfer(t.Context(), none); !errors.Is(err, ports.ErrNotFound) || line != (ports.Transfer{}) {
		t.Error(line, err)
	}
	x.FailNext(OpTransfer, TimeoutExecuted)
	if line, err := x.QueryTransfer(t.Context(), id); !errors.Is(err, ports.ErrTimeout) || line != (ports.Transfer{}) {
		t.Error(line, err)
	}
	if pool(t, x, token) != before {
		t.Error("a statement about a transfer moved money")
	}
}
