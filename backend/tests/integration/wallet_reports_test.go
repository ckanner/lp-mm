//go:build integration

package integration

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/deposits"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/jackc/pgx/v5"
)

// What was final once and is not any more by the word of the provider is not booked.
// Somebody is told, and it waits until the provider says that it is final.
func TestWalletReportsRecede(t *testing.T) {
	d := openDeposits(t, usdtContracts)
	x := coin("w1", "TRC20", "r1", "5")
	x.Risk = ports.Unscreened
	d.lists(t, x)
	const waits = "KYT_PENDING w1 - - 3/3/v1 {} OBSERVED>CONFIRMING>KYT_PENDING - ASKED"
	d.news()
	back := x
	back.Status, back.Confirmations, back.Risk = ports.Confirming, 1, ports.RiskClear
	d.says(t, back)
	d.stands(t, x, strings.Replace(waits, "OBSERVED>CONFIRMING>", "OBSERVED>", 1))
	if told := d.news(); !slices.Equal(told, []string{"FINAL_NO_MORE " + x.ID.Key()}) {
		t.Fatal("told", told)
	}
	d.lists(t, back) // An old page of a statement says no more than that either.
	d.stands(t, x, strings.Replace(waits, "OBSERVED>CONFIRMING>", "OBSERVED>", 1))
	x.Risk = ports.RiskClear
	d.says(t, x)
	d.stands(t, x, creditedAs("5"))
}

// A bank numbers its wires as it likes. What no table can hold is filed, and the money
// behind it is not kept waiting.
func TestWalletReportsOddLines(t *testing.T) {
	d := openDeposits(t, usdtContracts)
	odd := wire("w1", "REF 2026/12/24 #5 (a, b)", "5", "Ada Example")
	d.lists(t, odd)
	d.stands(t, odd, adoptedWire0)
	long := wire("w1", strings.Repeat("x y", 80), "5", "Ada Example")
	d.lists(t, long)
	d.stands(t, long, adoptedWire0)
	for name, change := range map[string]func(*ports.Transfer){
		"name":        func(x *ports.Transfer) { x.Counterparty = ports.NewSecret(strings.Repeat("n", 100_000)) },
		"line":        func(x *ports.Transfer) { x.ID.LineIndex = 1 << 31 },
		"destination": func(x *ports.Transfer) { x.Destination = "acct 1" },
		"number":      func(x *ports.Transfer) { x.ID.ExternalTxID = strings.Repeat("7", 257) },
		"letters":     func(x *ports.Transfer) { x.ID.ExternalTxID = "réf" },
		"payment":     func(x *ports.Transfer) { x.PayoutID = "no 5" },
		"early":       func(x *ports.Transfer) { x.At = time.Date(-5000, 1, 1, 0, 0, 0, 0, time.UTC) },
		"late":        func(x *ports.Transfer) { x.At = time.Date(300_000, 1, 1, 0, 0, 0, 0, time.UTC) },
	} {
		x := wire("w1", "bad-"+name, "5", "Ada Example")
		change(&x)
		if err := d.Line(t.Context(), accountOf(x), "page-2", x); err != nil {
			t.Fatal(name, "blocks the statement", err)
		}
	}
	expect(t, d.b, "(SELECT count(*)=8 FROM channel_cases WHERE kind='BAD_LINE' AND provider='bank')")
	after := wire("w1", "after", "5", "Ada Example")
	d.lists(t, after)
	d.stands(t, after, adoptedWire0)
}

const adoptedWire0 = "AVAILABLE w1 PASSED MATCHED 0/0/v0 {} OBSERVED>KYT_PENDING>AVAILABLE WALLET_DEPOSIT:D:wallet:bank:5,WALLET_DEPOSIT:C:wallet:w1:5"

// The first report cannot be kept before it is final: the provider may never say so,
// and then nothing would ever end the deposit. The same content as final is news.
func TestWalletReportsKept(t *testing.T) {
	d := openDecisions(t)
	ctx := t.Context()
	x := coin("w1", "TRC20", "k1", "5")
	_, id := d.contradicts(t, x, func(x *ports.Transfer) { x.Amount = depositValue("6") })
	if _, err := d.Propose(ctx, id, decision("p1", "KEEP")); !errors.Is(err, deposits.ErrRefused) {
		t.Fatal("kept what is not final", err)
	}
	d.state(t, id, "OPEN 0 0")
	// Final and not screened. The other report is not final yet.
	y := coin("w1", "TRC20", "k2", "5")
	y.Risk = ports.Unscreened
	d.lists(t, y)
	other := y
	other.Amount, other.Status = depositValue("6"), ports.Confirming
	d.lists(t, other)
	id = d.about(t, y, "TRANSFER_DIVERGENT")
	d.decided(t, id, "p2", "KEEP")
	requireOK(t, d.Execute(ctx, id))
	d.lists(t, other)
	d.cases(t, y, "TRANSFER_DIVERGENT*1")
	other.Status = ports.Booked
	d.lists(t, other)
	d.cases(t, y, "TRANSFER_DIVERGENT*1 TRANSFER_DIVERGENT*1")
	// After the money is booked as well, but only once.
	z := coin("w1", "TRC20", "k3", "5")
	d.lists(t, z)
	other = z
	other.Amount, other.Status = depositValue("6"), ports.Confirming
	d.lists(t, other)
	d.decided(t, d.about(t, z, "TRANSFER_DIVERGENT"), "p4", "KEEP")
	requireOK(t, d.Execute(ctx, d.about(t, z, "TRANSFER_DIVERGENT")))
	d.lists(t, other)
	d.cases(t, z, "TRANSFER_DIVERGENT*1")
	other.Status = ports.Booked
	d.lists(t, other)
	d.cases(t, z, "TRANSFER_DIVERGENT*1 TRANSFER_DIVERGENT*1")
	d.decided(t, d.about(t, z, "TRANSFER_DIVERGENT"), "p5", "KEEP")
	requireOK(t, d.Execute(ctx, d.about(t, z, "TRANSFER_DIVERGENT")))
	d.lists(t, other)
	d.cases(t, z, "TRANSFER_DIVERGENT*1 TRANSFER_DIVERGENT*1")
}

// Whichever report calls the money risky, nobody but a person lets it through.
func TestWalletReportsRisk(t *testing.T) {
	d := openDecisions(t)
	ctx := t.Context()
	x := coin("w1", "TRC20", "h1", "5")
	x.Risk = ports.Unscreened
	d.lists(t, x)
	other := x
	other.Amount, other.Risk = depositValue("6"), ports.RiskHigh
	other.Status = ports.Confirming
	d.lists(t, other)
	id := d.about(t, x, "TRANSFER_DIVERGENT")
	d.decided(t, id, "p1", "KEEP")
	requireOK(t, d.Execute(ctx, id))
	// Not even a process that forgets about it lets the money through.
	if refused := d.try(ctx, d.a, walletStep("deposit", "D-"+x.ID.Key(), "AVAILABLE", "kyt_result='PASSED'")); !refusedBy(refused, "LP013 called this money risky") {
		t.Fatal("risky money was released", refused)
	}
	if _, at, err := d.Look(ctx, id); err != nil || !slices.Equal(at.Reports, []deposits.Reported{{Final: true}, {Case: id, Risk: ports.RiskHigh}}) {
		t.Fatal("whoever decides does not see the risk", at.Reports, err)
	}
	x.Risk = ports.RiskClear
	d.lists(t, x)
	expect(t, d.b, "(SELECT status='COMPLIANCE_HOLD' AND hold_reasons @> '{HIGH_RISK}' FROM wallet_deposits WHERE transfer_id=$1)", x.ID.Key())
}

// A bank lists one wire under both networks, and only the second report calls it risky.
// What the first one lacks comes later, and does not let the money through.
func TestWalletReportsSpelled(t *testing.T) {
	d := openDecisions(t)
	aba := wire("w1", "S1", "5", "")
	d.lists(t, aba)
	const waits = "KYT_PENDING w1 - - 0/0/v0 {} OBSERVED>KYT_PENDING - ASKED"
	d.stands(t, aba, waits)
	swift := wire("w1", "S1", "5", "Ada Example")
	swift.ID.Network, swift.Risk = "USD_SWIFT", ports.RiskHigh
	d.news()
	d.lists(t, swift)
	d.stands(t, aba, waits)
	d.stands(t, swift, "NOTHING")
	want := []string{"CASE_OPENED SECOND_SPELLING/transfer:bank:" + swift.ID.Key(), "HIGH_RISK_REPORTED " + aba.ID.Key()}
	if told := d.news(); !slices.Equal(told, want) {
		t.Fatal("told", told)
	}
	id := d.about(t, swift, "SECOND_SPELLING")
	if _, at, err := d.Look(t.Context(), id); err != nil || !slices.Equal(at.Reports, []deposits.Reported{{Final: true, Risk: ports.RiskClear}, {Case: id, Risk: ports.RiskHigh}}) {
		t.Fatal("whoever decides does not see the risk", at.Reports, err)
	}
	// Not even a process that forgets about it lets the money through.
	if refused := d.try(t.Context(), d.a, walletStep("deposit", "D-"+aba.ID.Key(), "AVAILABLE", "kyt_result='PASSED',name_result='MATCHED'")); !refusedBy(refused, "LP013 called this money risky") {
		t.Fatal("risky money was released", refused)
	}
	d.decided(t, id, "p1", "DISMISS")
	requireOK(t, d.Execute(t.Context(), id))
	aba.Counterparty = ports.NewSecret("Ada Example")
	d.lists(t, aba)
	expect(t, d.b, "(SELECT status='COMPLIANCE_HOLD' AND hold_reasons='{HIGH_RISK}' FROM wallet_deposits WHERE transfer_id=$1)", aba.ID.Key())
	// On hold already for another reason. It is added there.
	aba = wire("w1", "S2", "5", "Eve Example")
	d.lists(t, aba)
	swift.ID.ExternalTxID = "S2"
	d.lists(t, swift)
	expect(t, d.b, "(SELECT status='COMPLIANCE_HOLD' AND hold_reasons='{MISMATCHED,HIGH_RISK}' FROM wallet_deposits WHERE transfer_id=$1)", aba.ID.Key())
}

// Money is booked for a report that is final by itself. That another one is final says
// nothing about it, whether or not two people have adopted the first.
func TestWalletReportsFinalByAnother(t *testing.T) {
	d := openDecisions(t)
	ctx := t.Context()
	start := func(tx string) (five, six ports.Transfer) {
		five = coin("w1", "TRC20", tx, "5")
		five.Risk = ports.Unscreened
		d.lists(t, five)
		six = five
		six.Amount = depositValue("6")
		return five, six
	}
	early := func(x ports.Transfer) ports.Transfer { x.Status = ports.Confirming; return x }
	const unbooked = "(SELECT status='KYT_PENDING' AND journal_id IS NULL AND amount=$2::int FROM wallet_deposits WHERE transfer_id=$1)"
	five, six := start("j1")
	d.lists(t, early(five), six)
	expect(t, d.b, unbooked, five.ID.Key(), 5)
	d.decided(t, d.about(t, five, "TRANSFER_DIVERGENT"), "p1", "ADOPT")
	requireOK(t, d.Execute(ctx, d.about(t, five, "TRANSFER_DIVERGENT")))
	six.Risk = ports.RiskClear
	d.lists(t, six)
	expect(t, d.b, "(SELECT status='AVAILABLE' AND amount=6 AND journal_id IS NOT NULL FROM wallet_deposits WHERE transfer_id=$1)", six.ID.Key())
	five, six = start("j2")
	d.lists(t, six, early(six))
	d.decided(t, d.about(t, five, "TRANSFER_DIVERGENT"), "p2", "ADOPT")
	requireOK(t, d.Execute(ctx, d.about(t, five, "TRANSFER_DIVERGENT")))
	expect(t, d.b, unbooked, five.ID.Key(), 6)
	five.Risk = ports.RiskClear
	d.lists(t, five)
	expect(t, d.b, unbooked, five.ID.Key(), 6)
}

// The provider does not know money of our own any more that never came to an end. It is
// not asked for ever, and somebody hears of it.
func TestWalletReportsLost(t *testing.T) {
	d := openDecisions(t)
	d.run(t, hotPlace)
	x := coin("w1", "TRC20", "o2", "5")
	x.Destination, x.Status = hotTron, ports.Confirming
	d.lists(t, x)
	d.news()
	for range 3 { // It is still on its way, which uses up nothing.
		d.says(t, x)
	}
	for _, left := range []string{"NOTHING ASKED", "NOTHING"} {
		if told := d.news(); told != nil {
			t.Fatal("told", told)
		}
		requireOK(t, d.Answer(t.Context(), d.question(t, x), ports.Transfer{}, ports.ErrNotFound))
		d.stands(t, x, left)
	}
	expect(t, d.b, "(SELECT recorded AND result='LOST' FROM channel_lookups WHERE reference=$1)", x.ID.Key())
	if told := d.news(); !slices.Equal(told, []string{"MOVEMENT_LOST " + x.ID.Key()}) {
		t.Fatal("told", told)
	}
	x.Status = ports.Booked // The statement finds it after all.
	d.lists(t, x)
	d.stands(t, x, "LISTED")
	// What is on our books is asked about for ever, and not even a wrong process ends that.
	y := coin("w1", "TRC20", "o3", "5")
	y.Status = ports.Confirming
	d.lists(t, y)
	for range 3 {
		requireOK(t, d.Answer(t.Context(), d.question(t, y), ports.Transfer{}, ports.ErrNotFound))
	}
	d.question(t, y)
	if refused := d.try(t.Context(), d.a, "UPDATE channel_lookups SET result='LOST',ended_at=now(),claimed_by=NULL,claimed_until=NULL WHERE reference='"+y.ID.Key()+"'"); !refusedBy(refused, "LP013 on our books") {
		t.Fatal("money on our books was given up", refused)
	}
}

// Money of our own has no amount before it is final. A later change needs two people.
func TestWalletReportsOwn(t *testing.T) {
	d := openDecisions(t)
	d.run(t, hotPlace)
	x := coin("w1", "TRC20", "o1", "5")
	x.Destination, x.Status = hotTron, ports.Confirming
	d.lists(t, x)
	x.Amount, x.Status = depositValue("6"), ports.Booked
	d.lists(t, x)
	d.stands(t, x, "LISTED ASKED")
	d.cases(t, x, "")
	x.Amount, x.Deducted = depositValue("7"), depositValue("1")
	d.lists(t, x)
	id := d.about(t, x, "TRANSFER_DIVERGENT")
	d.decided(t, id, "p1", "ADOPT")
	requireOK(t, d.Execute(t.Context(), id))
	expect(t, d.b, "(SELECT amount=7 AND deducted=1 AND adopted_case_id=$1 FROM channel_transfers WHERE external_tx_id='o1')", id)
}

// Another look that finds nothing comes back to the people.
func TestWalletReportsNotFound(t *testing.T) {
	d := openDecisions(t)
	ctx := t.Context()
	x := coin("w1", "TRC20", "n1", "5")
	x.Contract = usdtContracts["SOL"]
	d.lists(t, x)
	id := d.about(t, x, "FAKE_TOKEN")
	d.decided(t, id, "p1", "RECHECK")
	requireOK(t, d.Execute(ctx, id))
	down := errors.New("timeout")
	for range 3 { // Nobody answered, which says nothing.
		if err := d.Answer(ctx, d.question(t, x), ports.Transfer{}, down); !errors.Is(err, down) {
			t.Fatal("nobody hears of it", err)
		}
	}
	for range 2 {
		d.cases(t, x, "FAKE_TOKEN*1")
		requireOK(t, d.Answer(ctx, d.question(t, x), ports.Transfer{}, ports.ErrNotFound))
	}
	d.cases(t, x, "FAKE_TOKEN*1 FAKE_TOKEN*1")
	// What has gone back to the people is not sent back to them once more.
	expect(t, d.b, "(SELECT result='NOT_FOUND' AND case_ids='{}' FROM channel_lookups WHERE reference=$1)", x.ID.Key())
	// Somebody decides while the provider is being asked. That answer knows nothing of the
	// case and must not be the last one.
	x.ID.ExternalTxID = "n2"
	d.lists(t, x)
	id = d.about(t, x, "FAKE_TOKEN")
	requireOK(t, d.books.Within(ctx, true, func(ctx context.Context, tx depositTx) error {
		return tx.Ask(ctx, inbox.Lookup{Provider: "cobo", Environment: x.ID.Env, Kind: ports.EventTransfer, Reference: x.ID.Key(), Transfer: x.ID}, 0)
	}))
	requireOK(t, d.Answer(ctx, d.question(t, x), ports.Transfer{}, ports.ErrNotFound))
	asked := d.question(t, x)
	d.decided(t, id, "p2", "RECHECK")
	requireOK(t, d.Execute(ctx, id))
	requireOK(t, d.Answer(ctx, asked, ports.Transfer{}, ports.ErrNotFound))
	d.cases(t, x, "FAKE_TOKEN*1")
	requireOK(t, d.Answer(ctx, d.question(t, x), ports.Transfer{}, ports.ErrNotFound))
	d.cases(t, x, "FAKE_TOKEN*1 FAKE_TOKEN*1")
}

// The evidence of a case cannot be read when nothing has come of the look at it. The
// question is put off like any other, and the case comes back once the key is there.
func TestWalletReportsUnreadable(t *testing.T) {
	d := openDecisions(t)
	ctx := t.Context()
	x := coin("w1", "TRC20", "n3", "5")
	x.Contract = usdtContracts["SOL"]
	d.lists(t, x)
	id := d.about(t, x, "FAKE_TOKEN")
	d.decided(t, id, "p1", "RECHECK")
	requireOK(t, d.Execute(ctx, id))
	const bend = "UPDATE channel_cases SET evidence_cipher=set_byte(evidence_cipher,20,get_byte(evidence_cipher,20)#1)"
	d.past(t, bend)
	d.news()
	for n := range 3 {
		requireOK(t, d.Answer(ctx, d.question(t, x), ports.Transfer{}, ports.ErrNotFound))
		expect(t, d.b, "(SELECT ended_at IS NULL AND misses=$2 AND due_at>now()+interval '50 seconds' AND case_ids=ARRAY[$3::bigint] FROM channel_lookups WHERE reference=$1)", x.ID.Key(), n+1, id)
		if told := d.news(); (n > 0) != slices.Equal(told, []string{"CASE_UNREADABLE FAKE_TOKEN/transfer:cobo:" + x.ID.Key()}) {
			t.Fatal("told", n, told)
		}
	}
	d.cases(t, x, "FAKE_TOKEN*1")
	d.past(t, bend)
	requireOK(t, d.Answer(ctx, d.question(t, x), ports.Transfer{}, ports.ErrNotFound))
	d.cases(t, x, "FAKE_TOKEN*1 FAKE_TOKEN*1")
	expect(t, d.b, "(SELECT result='NOT_FOUND' AND case_ids='{}' FROM channel_lookups WHERE reference=$1)", x.ID.Key())
}

// A statement brings the same report again while nothing has come of another look. The
// case is opened once.
func TestWalletReportsReopened(t *testing.T) {
	d := openDecisions(t)
	ctx := t.Context()
	x := coin("w1", "TRC20", "n4", "5")
	x.Contract = usdtContracts["SOL"]
	d.lists(t, x)
	id := d.about(t, x, "FAKE_TOKEN")
	d.decided(t, id, "p1", "RECHECK")
	requireOK(t, d.Execute(ctx, id))
	requireOK(t, d.Answer(ctx, d.question(t, x), ports.Transfer{}, ports.ErrNotFound))
	listed := make(chan error, 1)
	q := d.question(t, x)
	requireOK(t, d.traced(t, &after{name: "ChannelCasesAbout ", nth: 1, do: func(*pgx.Conn) {
		go func() { listed <- d.Line(ctx, accountOf(x), "page-2", x) }()
		d.blocked(t, 1)
	}}).Answer(ctx, q, ports.Transfer{}, ports.ErrNotFound))
	requireOK(t, <-listed)
	d.cases(t, x, "FAKE_TOKEN*1 FAKE_TOKEN*2")
}

// A message about a deposit that is done waits behind the others. One about a hold that
// has no screening yet, or about something that is asked about, does not.
func TestWalletReportsDone(t *testing.T) {
	d := openDeposits(t, usdtContracts)
	done, held, strange := coin("w1", "TRC20", "m1", "5"), coin("w1", "TRC20", "m2", "5"), coin("w1", "TRC20", "m3", "5")
	held.Status = ports.Confirming
	unscreened := coin("w1", "TRC20", "m4", "5")
	unscreened.Destination, unscreened.Risk = coldTron, ""
	d.lists(t, done, held, unscreened)
	expect(t, d.b, "(SELECT status='COMPLIANCE_HOLD' AND kyt_result IS NULL FROM wallet_deposits WHERE transfer_id=$1)", unscreened.ID.Key())
	execute(t, d.b, "UPDATE channel_lookups SET claimed_triggers=triggers,result='CLOSED',ended_at=now() WHERE reference=$1", unscreened.ID.Key()) // Nobody asks.
	want := map[string]inbox.Standing{done.ID.Key(): inbox.Expected, held.ID.Key(): inbox.Recorded, strange.ID.Key(): inbox.Expected, unscreened.ID.Key(): inbox.Recorded}
	rules, err := deposits.Rules[depositTx](1)
	requireOK(t, err)
	for _, x := range []ports.Transfer{done, held, strange, unscreened} {
		e := inbox.Event{Key: inbox.Key{Provider: "cobo", EventID: "e1"}, Kind: ports.EventTransfer, Evidence: inbox.Transfer("cobo", x)}
		requireOK(t, d.books.Within(t.Context(), true, func(ctx context.Context, tx depositTx) error {
			at, err := rules[ports.EventTransfer].Knows(ctx, tx, e)
			if err == nil && at != want[x.ID.Key()] {
				t.Error(x.ID.ExternalTxID, "stands at", at)
			}
			return err
		}))
	}
}

// Money was put on hold for nobody, and then the place turns out to be ours. Whichever
// comes first, the registration or the place in the report, somebody gets a case.
func TestWalletReportsPlaces(t *testing.T) {
	d := openDecisions(t)
	ctx := t.Context()
	early := coin("w1", "TRC20", "s1", "5")
	early.Destination = hotTron
	unnamed := coin("w1", "TRC20", "s2", "5")
	unnamed.Destination = ""
	elsewhere := coin("w1", "TRC20", "s3", "5")
	elsewhere.Destination = coldTron
	d.lists(t, early, unnamed, elsewhere)
	for _, x := range []ports.Transfer{early, unnamed, elsewhere} {
		d.stands(t, x, "COMPLIANCE_HOLD - PASSED - 3/3/v1 {UNMATCHED} OBSERVED>KYT_PENDING>COMPLIANCE_HOLD WALLET_DEPOSIT_HOLD:D:wallet:vault:5,WALLET_DEPOSIT_HOLD:C:wallet:nobody:5")
	}
	d.news()
	_, err := d.ProposeReceiver(ctx, "hot", "ops-1", deposits.Receiver{Account: accountOf(early), Network: "TRC20", Location: hotTron, Asset: "USDT", Vault: "HOT", Pool: "wallet:vault", Reference: "letter-1"})
	requireOK(t, err)
	d.cases(t, early, "")
	_, err = d.Admit(ctx, "hot", "a1", "ops-2")
	requireOK(t, err)
	d.cases(t, early, "OWN_PLACE_UNMATCHED*1")
	d.cases(t, elsewhere, "")
	if told := d.news(); !slices.Equal(told, []string{"CASE_OPENED OWN_PLACE_UNMATCHED/transfer:cobo:" + early.ID.Key()}) {
		t.Fatal("told", told)
	}
	unnamed.Destination = hotTron
	d.lists(t, unnamed)
	d.cases(t, unnamed, "OWN_PLACE_UNMATCHED*1")
	d.lists(t, unnamed)
	d.cases(t, unnamed, "OWN_PLACE_UNMATCHED*1")
	id := d.about(t, unnamed, "OWN_PLACE_UNMATCHED")
	if _, err := d.Propose(ctx, id, decision("p0", "ADOPT")); !errors.Is(err, deposits.ErrRefused) {
		t.Fatal(err)
	}
	d.decided(t, id, "p1", "DISMISS")
	requireOK(t, d.Execute(ctx, id))
	d.state(t, id, "CLOSED DISMISS 1 0")
}

// A decision that cannot be carried out is taken back by two people, who find it among
// the earlier ones.
func TestWalletReportsRecalled(t *testing.T) {
	d := openDecisions(t)
	ctx := t.Context()
	x := coin("w1", "TRC20", "u1", "5")
	x.Contract = usdtContracts["SOL"]
	d.lists(t, x)
	id := d.about(t, x, "FAKE_TOKEN")
	d.decided(t, id, "p1", "DISMISS")
	if _, err := d.Recall(ctx, id, "p1", "r1", "ops-1", "it does not work"); !errors.Is(err, deposits.ErrRefused) {
		t.Fatal("nothing has failed yet", err)
	}
	// Its evidence is broken, so it fails for ever, and the next one is still carried out.
	d.past(t, "UPDATE channel_cases SET evidence_cipher=set_byte(evidence_cipher,20,get_byte(evidence_cipher,20)#1)")
	d.news()
	if err := d.Execute(ctx, id); !errors.Is(err, deposits.ErrSealed) {
		t.Fatal(err)
	}
	if told := d.news(); !slices.Equal(told, []string{"CASE_UNREADABLE FAKE_TOKEN/transfer:cobo:" + x.ID.Key()}) {
		t.Fatal("told", told)
	}
	d.state(t, id, "APPROVED DISMISS 1 0")
	if due, err := d.books.Due(ctx, 10); err != nil || due != nil {
		t.Fatal("tried again at once", due, err)
	}
	// It is taken back while the evidence is still broken: nothing else would end it.
	for _, again := range []bool{false, true} {
		if replay, err := d.Recall(ctx, id, "p1", "r1", "ops-1", "it does not work"); err != nil || replay != again {
			t.Fatal(replay, err)
		}
	}
	if _, err := d.TakeBack(ctx, id, "r1", "ops-1"); !errors.Is(err, deposits.ErrSamePerson) {
		t.Fatal("one person is enough", err)
	}
	for _, again := range []bool{false, true} {
		if replay, err := d.TakeBack(ctx, id, "r1", "ops-3"); err != nil || replay != again {
			t.Fatal(replay, err)
		}
	}
	d.state(t, id, "OPEN 0 1 ops-3 it does not work")
	if _, err := d.Propose(ctx, id, decision("p2", "DISMISS")); !errors.Is(err, deposits.ErrSealed) {
		t.Fatal("somebody decides without the evidence", err)
	}
	d.past(t, "UPDATE channel_cases SET evidence_cipher=set_byte(evidence_cipher,20,get_byte(evidence_cipher,20)#1)")
	_, err := d.Propose(ctx, id, decision("p2", "DISMISS"))
	requireOK(t, err)
	d.past(t, "UPDATE channel_cases SET evidence_cipher=set_byte(evidence_cipher,20,get_byte(evidence_cipher,20)#1)")
	if _, err := d.Approve(ctx, id, "p2", "a2", "ops-2"); !errors.Is(err, deposits.ErrSealed) {
		t.Fatal("somebody agrees without the evidence", err)
	}
	_, err = d.Reject(ctx, id, "p2", "ops-2", "not readable")
	requireOK(t, err)
	d.past(t, "UPDATE channel_cases SET evidence_cipher=set_byte(evidence_cipher,20,get_byte(evidence_cipher,20)#1)")
	expect(t, d.b, "(SELECT rounds->0->>'recall_by'='ops-1' AND rounds->0->>'recall_request'='r1' AND recall_by IS NULL FROM channel_cases WHERE case_id=$1)", id)
	// A number never means two things, also not in another case.
	if _, err := d.Propose(ctx, id, decision("r1", "DISMISS")); !errors.Is(err, deposits.ErrRequest) {
		t.Fatal("a number was used twice", err)
	}
	// Whoever decides sees everything about it, and somebody hears that it waits.
	c, at, err := d.Look(ctx, id)
	if err != nil || c.Kind != "FAKE_TOKEN" || !strings.Contains(c.Evidence.Reveal(), usdtContracts["SOL"]) || at.Status != deposits.CaseOpen || len(at.Before) != 2 {
		t.Fatal(c.Kind, at, err)
	}
	d.news()
	requireOK(t, d.Remind(ctx, time.Hour, 10))
	if told := d.news(); told != nil {
		t.Fatal("too early", told)
	}
	for _, request := range []string{"acc-1", "acc-2", "acc-3"} {
		_, err := d.ProposeAccount(ctx, request, "ops-1", "letter-1", deposits.Account{Provider: "cobo", Environment: "SIMULATED", Number: request})
		requireOK(t, err)
	}
	_, err = d.Admit(ctx, "acc-1", "acc-1-ok", "ops-2")
	requireOK(t, err)
	d.past(t, "UPDATE channel_cases SET first_seen_at=now()-interval '2 hours'")
	d.past(t, "UPDATE channel_registrations SET requested_at=now()-interval '2 hours' WHERE request IN ('acc-1','acc-2')")
	requireOK(t, d.Remind(ctx, time.Hour, 10))
	if told := d.news(); !slices.Equal(told, []string{"CASE_WAITING FAKE_TOKEN/transfer:cobo:" + x.ID.Key(), "REGISTRATION_WAITING channel_accounts/acc-2"}) {
		t.Fatal("told", told)
	}
}
