//go:build integration

package integration

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/deposits"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/jackc/pgx/v5"
)

// opsDesk is the operations process. It decides, and carries nothing out.
type opsDesk struct {
	*depositDesk
	*deposits.Reviews[*postgres.CaseTx]
}

func openDecisions(t *testing.T) *opsDesk {
	t.Helper()
	d := openDeposits(t, usdtContracts)
	vault, err := postgres.NewWalletVault(walletKey(1))
	requireOK(t, err)
	store, err := postgres.NewReviews(postgres.New(inboxPool(t, d.cfg.RuntimeParams["search_path"])), "issuer", vault)
	requireOK(t, err)
	reviews, err := deposits.NewReviews(store, "SIMULATED", d.hear, 24*time.Hour)
	requireOK(t, err)
	return &opsDesk{d, reviews}
}

// about finds the last case of this kind about the transfer.
func (d *opsDesk) about(t *testing.T, x ports.Transfer, kind string) (id int64) {
	t.Helper()
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT max(case_id) FROM channel_cases WHERE kind=$1 AND subject LIKE '%:'||$2", kind, x.ID.Key()).Scan(&id))
	return id
}

func decision(request, choice string) deposits.Decision {
	return deposits.Decision{Request: request, By: "ops-1", Choice: choice, Grounds: "as the provider wrote"}
}

// decided is a case that two people have agreed on.
func (d *opsDesk) decided(t *testing.T, id int64, request, choice string) {
	t.Helper()
	_, err := d.Propose(t.Context(), id, decision(request, choice))
	requireOK(t, err)
	_, err = d.Approve(t.Context(), id, request, "a-"+request, "ops-2")
	requireOK(t, err)
}

func (d *opsDesk) state(t *testing.T, id int64, want string) {
	t.Helper()
	var got string
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT concat_ws(' ',status,decision,attempts,jsonb_array_length(rounds),returned_by,return_reason) FROM channel_cases WHERE case_id=$1", id).Scan(&got))
	if got != want {
		t.Fatalf("case %d is %q instead of %q", id, got, want)
	}
}

const adoptedWire = "AVAILABLE w1 PASSED MATCHED 0/0/v0 {} OBSERVED>CONFIRMING>KYT_PENDING>AVAILABLE WALLET_DEPOSIT:D:wallet:bank:5,WALLET_DEPOSIT:C:wallet:w1:5"

// contradicts lists a movement on its way, and then a final report that differs.
func (d *opsDesk) contradicts(t *testing.T, x ports.Transfer, change func(*ports.Transfer)) (ports.Transfer, int64) {
	t.Helper()
	x.Status = ports.Confirming
	d.lists(t, x)
	x.Status = ports.Booked
	change(&x)
	d.lists(t, x)
	return x, d.about(t, x, "TRANSFER_DIVERGENT")
}

// Two people adopt another report. Nothing has happened to the money until the process
// with the keys carries it out, and then it has happened once.
func TestWalletDecisionsAdopted(t *testing.T) {
	d := openDecisions(t)
	other := &opsDesk{d.deposits(t, d.keys, usdtContracts), nil}
	ctx := t.Context()
	const waits = "CONFIRMING w1 - - - {} OBSERVED>CONFIRMING - ASKED"
	first := wire("w1", "A1", "5", "Eve Example")
	x, id := d.contradicts(t, first, func(x *ports.Transfer) { x.Counterparty = ports.NewSecret("Ada Example") })
	replay, err := d.Propose(ctx, id, decision("p1", "ADOPT"))
	if err != nil || replay {
		t.Fatal(replay, err)
	}
	d.state(t, id, "PROPOSED ADOPT 0 0")
	if _, err := d.Approve(ctx, id, "p1", "a1", "ops-1"); !errors.Is(err, deposits.ErrSamePerson) {
		t.Fatal("one person is enough", err)
	}
	_, err = d.Approve(ctx, id, "p1", "a1", "ops-2")
	requireOK(t, err)
	// The same requests once more, and their numbers for something else.
	for _, again := range []func() (bool, error){func() (bool, error) { return d.Propose(ctx, id, decision("p1", "ADOPT")) }, func() (bool, error) { return d.Approve(ctx, id, "p1", "a1", "ops-2") }} {
		if replay, err := again(); err != nil || !replay {
			t.Fatal("not the first result", replay, err)
		}
	}
	if _, err := d.Propose(ctx, id, decision("p1", "KEEP")); !errors.Is(err, deposits.ErrRequest) {
		t.Fatal("another content under the same number", err)
	}
	d.state(t, id, "APPROVED ADOPT 0 0")
	d.stands(t, x, waits)
	expect(t, d.b, "(SELECT due_at<=now() AND execute_by BETWEEN approved_at+interval '23 hours' AND approved_at+interval '25 hours' FROM channel_cases WHERE case_id=$1)", id)
	if due, err := d.books.Due(ctx, 10); err != nil || !slices.Equal(due, []int64{id}) {
		t.Fatal(due, err)
	}
	// The same report again is no news.
	d.lists(t, x)
	d.news()
	var all sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		all.Go(func() { errs[i] = []*opsDesk{d, other}[i%2].Execute(ctx, id) })
	}
	all.Wait()
	requireOK(t, errors.Join(errs...))
	d.state(t, id, "CLOSED ADOPT 1 0")
	d.stands(t, x, adoptedWire+" ASKED")
	d.lists(t, x)
	d.says(t, x)
	d.stands(t, x, adoptedWire)
	d.cases(t, x, "TRANSFER_DIVERGENT*2")
	if due, err := d.books.Due(ctx, 10); err != nil || due != nil || d.news() != nil {
		t.Fatal("something is left", due, err)
	}
	// Only the case still knows who it was before.
	var sealed []byte
	requireOK(t, d.b.QueryRow(ctx, "SELECT replaced_cipher FROM channel_cases WHERE case_id=$1", id).Scan(&sealed))
	place := ports.Canonical("channel_cases", "replaced", "issuer", "TRANSFER_DIVERGENT", "transfer:bank:"+x.ID.Key()).Reveal()
	if was, err := labelSeal(t, 1, "octoport-payout-review/v1").Open(nil, sealed[:12], sealed[12:], []byte(place)); err != nil || string(was) != `{"amount":"5","counterparty":"Eve Example"}` {
		t.Fatal("what was replaced", string(was), err)
	}

	// Another amount, below the published minimum: that number is only shown to the customer.
	more, id := d.contradicts(t, coin("w1", "TRC20", "a2", "5"), func(x *ports.Transfer) { x.Amount = depositValue("0.5") })
	d.decided(t, id, "p2", "ADOPT")
	requireOK(t, d.Execute(ctx, id))
	d.stands(t, more, "AVAILABLE w1 PASSED - 3/3/v1 {} OBSERVED>CONFIRMING>CONFIRMING>KYT_PENDING>AVAILABLE WALLET_DEPOSIT:D:wallet:vault:0.5,WALLET_DEPOSIT:C:wallet:w1:0.5 ASKED")
	expect(t, d.b, "(SELECT amount=0.5 AND adopted_case_id=$1 FROM channel_transfers WHERE external_tx_id='a2') AND (SELECT count(*)=1 FROM wallet_deposit_events WHERE reason_code='REPORT_ADOPTED' AND source_reference='case/'||$1::text)", id)
	// The first report again contradicts what was adopted.
	d.lists(t, coin("w1", "TRC20", "a2", "5"))
	d.cases(t, more, "TRANSFER_DIVERGENT*1 TRANSFER_DIVERGENT*1")

	// The screening was about the other amount. The new one has to be screened itself.
	unscreened, id := d.contradicts(t, coin("w1", "TRC20", "a3", "5"), func(x *ports.Transfer) { x.Amount, x.Risk = depositValue("6"), ports.Unscreened })
	d.decided(t, id, "p3", "ADOPT")
	requireOK(t, d.Execute(ctx, id))
	d.stands(t, unscreened, "KYT_PENDING w1 - - 3/3/v1 {} OBSERVED>CONFIRMING>CONFIRMING>KYT_PENDING - ASKED")
	unscreened.Risk = ports.RiskHigh
	d.says(t, unscreened)
	d.stands(t, unscreened, "COMPLIANCE_HOLD w1 HIGH_RISK - 3/3/v1 {HIGH_RISK} OBSERVED>CONFIRMING>CONFIRMING>KYT_PENDING>COMPLIANCE_HOLD WALLET_DEPOSIT_HOLD:D:wallet:vault:6,WALLET_DEPOSIT_HOLD:C:wallet:w1:hold:6")
	// Adopted before it was final, it still has to become so.
	early := coin("w1", "TRC20", "a4", "5")
	early.Status = ports.Confirming
	d.lists(t, early)
	early.Amount = depositValue("6")
	d.lists(t, early)
	id = d.about(t, early, "TRANSFER_DIVERGENT")
	d.decided(t, id, "p4", "ADOPT")
	requireOK(t, d.Execute(ctx, id))
	d.stands(t, early, "CONFIRMING w1 - - - {} OBSERVED>CONFIRMING>CONFIRMING - ASKED")
	early.Status = ports.Booked
	d.says(t, early)
	d.stands(t, early, "AVAILABLE w1 PASSED - 3/3/v1 {} OBSERVED>CONFIRMING>CONFIRMING>KYT_PENDING>AVAILABLE WALLET_DEPOSIT:D:wallet:vault:6,WALLET_DEPOSIT:C:wallet:w1:6")
	// Seen on its way at first and final later, it is credited at once, with the count of
	// the last report.
	late := coin("w1", "TRC20", "a6", "5")
	late.Status = ports.Confirming
	d.lists(t, late)
	late.Amount = depositValue("6")
	d.lists(t, late)
	late.Status, late.Confirmations = ports.Booked, 7
	d.lists(t, late)
	late.Confirmations = 9
	d.lists(t, late)
	id = d.about(t, late, "TRANSFER_DIVERGENT")
	d.decided(t, id, "p6", "ADOPT")
	requireOK(t, d.Execute(ctx, id))
	d.stands(t, late, "AVAILABLE w1 PASSED - 9/3/v1 {} OBSERVED>CONFIRMING>CONFIRMING>KYT_PENDING>AVAILABLE WALLET_DEPOSIT:D:wallet:vault:6,WALLET_DEPOSIT:C:wallet:w1:6 ASKED")

	// The account is looked at again at that moment.
	closed, id := d.contradicts(t, wire("w1", "A5", "5", "Eve Example"), func(x *ports.Transfer) { x.Counterparty = ports.NewSecret("Ada Example") })
	d.decided(t, id, "p5", "ADOPT")
	d.run(t, "UPDATE wallet_accounts SET status='SUSPENDED' WHERE wallet_account_id='w1'")
	requireOK(t, d.Execute(ctx, id))
	d.stands(t, closed, "COMPLIANCE_HOLD w1 PASSED MATCHED 0/0/v0 {ACCOUNT_NOT_ACTIVE} OBSERVED>CONFIRMING>KYT_PENDING>COMPLIANCE_HOLD WALLET_DEPOSIT_HOLD:D:wallet:bank:5,WALLET_DEPOSIT_HOLD:C:wallet:w1:hold:5 ASKED")
}

// What is booked, or arrived somewhere else, cannot be adopted.
func TestWalletDecisionsRefused(t *testing.T) {
	d := openDecisions(t)
	ctx := t.Context()
	refused := func(x ports.Transfer, request string) {
		t.Helper()
		id, before := d.about(t, x, "TRANSFER_DIVERGENT"), d.facts(t)
		if _, err := d.Propose(ctx, id, decision(request, "ADOPT")); !errors.Is(err, deposits.ErrRefused) {
			t.Fatal(request, err)
		}
		if d.facts(t) != before {
			t.Fatal("something was written", request)
		}
	}
	credited := coin("w1", "TRC20", "b1", "5")
	d.lists(t, credited)
	credited.Counterparty = ports.NewSecret("somebody else")
	d.lists(t, credited)
	refused(credited, "credited")
	moved, _ := d.contradicts(t, coin("w1", "TRC20", "b2", "5"), func(x *ports.Transfer) { x.Destination = walletReceivers["w2/TRC20"] })
	refused(moved, "moved")
	// The first report has become final meanwhile, and so the money is on hold.
	x := coin("w1", "TRC20", "b3", "5")
	more, id := d.contradicts(t, x, func(x *ports.Transfer) { x.Amount = depositValue("6") })
	d.lists(t, x)
	d.stands(t, x, "COMPLIANCE_HOLD w1 PASSED - 3/3/v1 {TRANSFER_CONFLICT} OBSERVED>CONFIRMING>KYT_PENDING>COMPLIANCE_HOLD WALLET_DEPOSIT_HOLD:D:wallet:vault:5,WALLET_DEPOSIT_HOLD:C:wallet:w1:hold:5 ASKED")
	refused(more, "on hold")
	// The payer may still be corrected there. The money stays where it is.
	y := wire("w1", "B4", "5", "Eve Example")
	payer, held := d.contradicts(t, y, func(x *ports.Transfer) { x.Counterparty = ports.NewSecret("Ada Example") })
	d.lists(t, y)
	d.decided(t, held, "payer", "ADOPT")
	requireOK(t, d.Execute(ctx, held))
	expect(t, d.b, "(SELECT d.status='COMPLIANCE_HOLD' AND t.adopted_case_id=$1 AND d.hold_reasons @> '{MISMATCHED,TRANSFER_CONFLICT}' FROM wallet_deposits d JOIN channel_transfers t USING(transfer_id) WHERE transfer_id=$2)", held, payer.ID.Key())
	for _, k := range []struct {
		do   func() error
		want error
	}{
		{func() error { _, err := d.Propose(ctx, 999, decision("p1", "KEEP")); return err }, deposits.ErrNoCase},
		{func() error { return d.Execute(ctx, 999) }, deposits.ErrNoCase},
		{func() error { _, err := d.Propose(ctx, id, decision("payer", "KEEP")); return err }, deposits.ErrRequest}, // Of another case.
		{func() error { _, err := d.Propose(ctx, id, decision("no good", "KEEP")); return err }, postgres.ErrInvalid},
		{func() error { _, err := d.Propose(ctx, id, decision("p2", "RECHECK")); return err }, deposits.ErrRefused},
	} {
		if err := k.do(); !errors.Is(err, k.want) {
			t.Fatal(err, "instead of", k.want)
		}
	}
	d.state(t, id, "OPEN 0 0")
}

// A decision holds for the facts that it was made on, and for nothing else.
func TestWalletDecisionsChanged(t *testing.T) {
	d := openDecisions(t)
	ctx := t.Context()
	eve := func(x *ports.Transfer) { x.Counterparty = ports.NewSecret("Ada Example") }
	// A third report, after the approval.
	x, id := d.contradicts(t, wire("w1", "C1", "5", "Eve Example"), eve)
	d.decided(t, id, "p1", "ADOPT")
	third := x
	third.Counterparty = ports.NewSecret("Mallory")
	d.lists(t, third)
	d.news()
	before := d.count(t, "journals")
	requireOK(t, d.Execute(ctx, id))
	if told := d.news(); !slices.Equal(told, []string{"CASE_RETURNED TRANSFER_DIVERGENT/transfer:bank:" + x.ID.Key()}) {
		t.Fatal("told", told)
	}
	d.state(t, id, "OPEN 0 1 wallet-funds FACTS_CHANGED")
	d.stands(t, x, "CONFIRMING w1 - - - {} OBSERVED>CONFIRMING - ASKED")
	if d.count(t, "journals") != before {
		t.Fatal("something was booked")
	}
	expect(t, d.b, "(SELECT adopted_case_id IS NULL FROM channel_transfers WHERE external_tx_id='C1') AND (SELECT rounds->0->>'approved_by'='ops-2' AND rounds->0->>'propose_request'='p1' FROM channel_cases WHERE case_id=$1)", id)
	requireOK(t, d.Execute(ctx, id)) // Nobody has approved anything now.
	// The old numbers still mean what they meant.
	if replay, err := d.Propose(ctx, id, decision("p1", "ADOPT")); err != nil || !replay {
		t.Fatal(replay, err)
	}
	if replay, err := d.Approve(ctx, id, "p1", "a-p1", "ops-2"); err != nil || !replay {
		t.Fatal(replay, err)
	}
	d.state(t, id, "OPEN 0 1 wallet-funds FACTS_CHANGED")
	// Both contradictions are settled one after the other. The first one alone lets no
	// money through.
	d.decided(t, id, "p2", "ADOPT")
	requireOK(t, d.Execute(ctx, id))
	expect(t, d.b, "(SELECT status='COMPLIANCE_HOLD' AND hold_reasons='{TRANSFER_CONFLICT}' FROM wallet_deposits WHERE transfer_id=$1)", x.ID.Key())

	// The money has become final between the proposal and the approval.
	y := wire("w1", "C2", "5", "Eve Example")
	_, id = d.contradicts(t, y, eve)
	if _, err := d.Propose(ctx, id, decision("p3", "ADOPT")); err != nil {
		t.Fatal(err)
	}
	d.lists(t, y)
	if _, err := d.Approve(ctx, id, "p3", "a3", "ops-2"); !errors.Is(err, deposits.ErrChanged) {
		t.Fatal("approved on other facts", err)
	}
	for _, again := range []bool{false, true} {
		if replay, err := d.Reject(ctx, id, "p3", "ops-2", "it is final now"); err != nil || replay != again {
			t.Fatal(replay, err)
		}
	}
	d.state(t, id, "OPEN 0 1 ops-2 it is final now")
	// Another case is news as well, also if no report has added anything of its own.
	z := wire("w1", "C3", "5", "Eve Example")
	_, other := d.contradicts(t, z, eve)
	if _, err := d.Propose(ctx, other, decision("p5", "ADOPT")); err != nil {
		t.Fatal(err)
	}
	z.Status, z.Risk = ports.Confirming, ports.RiskHigh
	d.lists(t, z)
	d.about(t, z, "SCREENING_DIVERGENT")
	if _, err := d.Approve(ctx, other, "p5", "a5", "ops-2"); !errors.Is(err, deposits.ErrChanged) {
		t.Fatal("approved without knowing of another case", err)
	}
	// An approval names its proposal. It does not count for the next one.
	if _, err := d.Propose(ctx, id, decision("p4", "KEEP")); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Approve(ctx, id, "p3", "a4", "ops-2"); !errors.Is(err, deposits.ErrDecided) {
		t.Fatal("approved something else", err)
	}
}

// After an error everything is as before, and it is tried again later. Somebody hears
// of it once it has taken too long.
func TestWalletDecisionsFailed(t *testing.T) {
	d := openDecisions(t)
	ctx := t.Context()
	x, id := d.contradicts(t, wire("w1", "D1", "5", "Eve Example"), func(x *ports.Transfer) { x.Counterparty = ports.NewSecret("Ada Example") })
	d.decided(t, id, "p1", "ADOPT")
	d.news()
	facts := func() (out string) {
		requireOK(t, d.b.QueryRow(ctx, "SELECT concat_ws('|',(SELECT string_agg(j::text,',') FROM journals j),(SELECT string_agg(x::text,',') FROM wallet_deposits x),(SELECT string_agg(x::text,',') FROM channel_transfers x),(SELECT string_agg(f::text,',' ORDER BY subject) FROM channel_facts f))").Scan(&out))
		return out
	}
	before, n, cut := facts(), 1, false
	trace := &after{do: func(c *pgx.Conn) { cut = true; _ = c.PgConn().Conn().Close() }}
	p := d.traced(t, trace)
	for ; ; n++ {
		trace.nth, cut = n, false
		err := p.Execute(ctx, id)
		if !cut || err == nil { // Behind the commit it is done.
			requireOK(t, err)
			break
		}
		if facts() != before {
			t.Fatal("something stayed behind statement", n, err)
		}
		expect(t, d.b, "(SELECT status='APPROVED' AND attempts=$2 AND due_at>now()+interval '50 seconds' FROM channel_cases WHERE case_id=$1)", id, n)
		// Not at once.
		requireOK(t, d.Execute(ctx, id))
		if due, err := d.books.Due(ctx, 10); err != nil || due != nil || facts() != before {
			t.Fatal("tried again at once", due, err)
		}
		if n == 2 {
			expect(t, d.b, "(SELECT due_at>now()+interval '110 seconds' FROM channel_cases)")
			d.past(t, "UPDATE channel_cases SET execute_by=now()-interval '1 second'")
		}
		if told := p.news(); (n > 2) != slices.Equal(told, []string{"CASE_OVERDUE TRANSFER_DIVERGENT/transfer:bank:" + x.ID.Key()}) {
			t.Fatal("told after statement", n, told)
		}
		d.past(t, "UPDATE channel_cases SET due_at=now()-interval '1 second'")
	}
	if n < 20 {
		t.Fatal("only", n, "statements")
	}
	d.stands(t, x, adoptedWire+" ASKED")
	// Nobody can tell whether the commit arrived. It is looked up, and done once.
	pool := &committing{Pool: inboxPool(t, d.cfg.RuntimeParams["search_path"])}
	p = d.on(t, pool, usdtContracts)
	for i, stored := range []bool{true, false} {
		y, id := d.contradicts(t, wire("w1", []string{"D2", "D3"}[i], "5", "Eve Example"), func(x *ports.Transfer) { x.Counterparty = ports.NewSecret("Ada Example") })
		d.decided(t, id, []string{"p2", "p3"}[i], "ADOPT")
		broken := true
		pool.commit = func(store func() error) error {
			if !broken {
				return store()
			}
			broken = false
			if stored {
				requireOK(t, store())
			}
			return errors.New("the answer to the commit is lost")
		}
		requireOK(t, p.Execute(ctx, id))
		d.state(t, id, "CLOSED ADOPT 1 0")
		d.stands(t, y, adoptedWire+" ASKED")
	}
}

// What the screening has found stays or gets worse. Nobody releases money here.
func TestWalletDecisionsScreened(t *testing.T) {
	d := openDecisions(t)
	ctx := t.Context()
	differs := func(tx string) (ports.Transfer, int64) {
		x := coin("w1", "TRC20", tx, "5")
		x.Status = ports.Confirming
		d.lists(t, x)
		x.Risk = ports.RiskHigh
		d.lists(t, x)
		x.Risk, x.Status = ports.RiskClear, ports.Booked
		return x, d.about(t, x, "SCREENING_DIVERGENT")
	}
	kept, id := differs("e1")
	d.decided(t, id, "p1", "KEEP")
	requireOK(t, d.Execute(ctx, id))
	d.lists(t, kept)
	// Kept or not, a report has called it risky. Nobody but a person releases it.
	d.stands(t, kept, "COMPLIANCE_HOLD w1 HIGH_RISK - 3/3/v1 {HIGH_RISK} OBSERVED>CONFIRMING>KYT_PENDING>COMPLIANCE_HOLD WALLET_DEPOSIT_HOLD:D:wallet:vault:5,WALLET_DEPOSIT_HOLD:C:wallet:w1:hold:5 ASKED")
	confirmed, id := differs("e2")
	d.decided(t, id, "p2", "CONFIRM_RISK")
	requireOK(t, d.Execute(ctx, id))
	d.lists(t, confirmed)
	d.stands(t, confirmed, "COMPLIANCE_HOLD w1 HIGH_RISK - 3/3/v1 {HIGH_RISK} OBSERVED>CONFIRMING>KYT_PENDING>COMPLIANCE_HOLD WALLET_DEPOSIT_HOLD:D:wallet:vault:5,WALLET_DEPOSIT_HOLD:C:wallet:w1:hold:5 ASKED")
	held, id := differs("e3")
	d.lists(t, held)
	d.decided(t, id, "p3", "CONFIRM_RISK")
	requireOK(t, d.Execute(ctx, id))
	d.stands(t, held, "COMPLIANCE_HOLD w1 HIGH_RISK - 3/3/v1 {KYT_CONFLICT,HIGH_RISK} OBSERVED>CONFIRMING>KYT_PENDING>COMPLIANCE_HOLD>COMPLIANCE_HOLD>COMPLIANCE_HOLD WALLET_DEPOSIT_HOLD:D:wallet:vault:5,WALLET_DEPOSIT_HOLD:C:wallet:w1:hold:5 ASKED")
	// Once the money is booked, a contradiction about the content that was settled never
	// opens another case.
	x := coin("w1", "TRC20", "e4", "5")
	d.lists(t, x)
	other := x
	other.Amount = depositValue("6")
	d.lists(t, other)
	id = d.about(t, x, "TRANSFER_DIVERGENT")
	d.decided(t, id, "p4", "KEEP")
	requireOK(t, d.Execute(ctx, id))
	d.lists(t, other, x)
	d.cases(t, x, "TRANSFER_DIVERGENT*1")
	d.stands(t, x, creditedAs("5"))
}

// Another look asks the provider, and only its answer counts. A line that nobody could
// read has to be named for that.
func TestWalletDecisionsRechecked(t *testing.T) {
	d := openDecisions(t)
	ctx := t.Context()
	// The list of contracts was wrong. With the right one the same report counts.
	wrong := d.deposits(t, d.keys, map[string]string{"TRC20": "TA4Y62o6YC2Zsck9rZVGTvqW1AQ7X9zTnj"})
	x := coin("w1", "TRC20", "f1", "5")
	requireOK(t, wrong.Line(ctx, accountOf(x), "page-1", x))
	id := d.about(t, x, "FAKE_TOKEN")
	d.decided(t, id, "p1", "RECHECK")
	requireOK(t, d.Execute(ctx, id))
	d.state(t, id, "CLOSED RECHECK 1 0")
	d.stands(t, x, "NOTHING ASKED ONCE")
	d.says(t, x)
	d.stands(t, x, creditedAs("5"))
	// An answer about something else leads back to what was asked.
	q := coin("w1", "TRC20", "f2", "5")
	q.Confirmations = 1
	d.lists(t, q)
	strange := q
	strange.ID.LineIndex = 1
	requireOK(t, d.Answer(ctx, d.question(t, q), strange, nil))
	d.past(t, "UPDATE channel_lookups SET ended_at=now(),result='FINAL',claimed_by=NULL,claimed_until=NULL WHERE ended_at IS NULL")
	id = d.about(t, q, "MISMATCHED_ANSWER")
	d.decided(t, id, "p2", "RECHECK")
	requireOK(t, d.Execute(ctx, id))
	d.question(t, q)
	// A line without any meaning.
	at := deposits.Account{Provider: "cobo", Environment: "SIMULATED", Number: "pool"}
	requireOK(t, d.Refuse(ctx, at, "page-1", ports.NewSecret("??")))
	expect(t, d.b, "(SELECT subject='line:cobo:pool' AND transfer_id IS NULL FROM channel_cases WHERE kind='BAD_LINE')")
	requireOK(t, d.b.QueryRow(ctx, "SELECT case_id FROM channel_cases WHERE kind='BAD_LINE'").Scan(&id))
	line := coin("w1", "TRC20", "f3", "5")
	p := decision("p3", "RECHECK")
	if _, err := d.Propose(ctx, id, p); !errors.Is(err, deposits.ErrRefused) {
		t.Fatal("nobody knows what to ask", err)
	}
	p.Movement = line.ID
	for _, again := range []bool{false, true} {
		if replay, err := d.Propose(ctx, id, p); err != nil || replay != again {
			t.Fatal(replay, err)
		}
	}
	_, err := d.Approve(ctx, id, "p3", "a3", "ops-2")
	requireOK(t, err)
	requireOK(t, d.Execute(ctx, id))
	d.stands(t, line, "NOTHING ASKED ONCE")
	d.says(t, line)
	d.stands(t, line, creditedAs("5"))
}

// A place is ours or a customer's, whoever comes first, and two people say so.
func TestWalletDecisionsReceivers(t *testing.T) {
	d := openDecisions(t)
	ctx := t.Context()
	d.run(t, "INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope) VALUES('issuer','wallet:vault:ERC20','CUSTODY','pool','hot_vault:ERC20','USDT','WALLET')")
	hot := deposits.Receiver{Account: deposits.Account{Provider: "cobo", Environment: "SIMULATED", Number: "pool"}, Network: "ERC20", Location: hotEther, Asset: "USDT", Vault: "HOT", Pool: "wallet:vault:ERC20", Reference: "letter-1"}
	propose := func(request string, r deposits.Receiver) (bool, error) {
		return d.ProposeReceiver(ctx, request, "ops-1", r)
	}
	for _, again := range []bool{false, true} {
		if replay, err := propose("hot", hot); err != nil || replay != again {
			t.Fatal(replay, err)
		}
	}
	if _, err := d.Admit(ctx, "hot", "a1", "ops-1"); !errors.Is(err, deposits.ErrSamePerson) {
		t.Fatal("one person is enough", err)
	}
	if _, err := d.ProposeEnd(ctx, "hot-end", "ops-1", "hot", "letter-2"); !errors.Is(err, deposits.ErrNoReceiver) {
		t.Fatal(err)
	}
	for _, again := range []bool{false, true} {
		if replay, err := d.Admit(ctx, "hot", "a1", "ops-2"); err != nil || replay != again {
			t.Fatal(replay, err)
		}
	}
	other, taken, elsewhere := hot, hot, hot
	other.Reference, taken.Location, elsewhere.Environment = "letter-3", ethAddress, "PRODUCTION"
	if _, err := propose("hot", other); !errors.Is(err, deposits.ErrRequest) {
		t.Fatal("another content under the same number", err)
	}
	if _, err := propose("a1", other); !errors.Is(err, deposits.ErrRequest) {
		t.Fatal("the number of an approval", err)
	}
	if _, err := propose("far", elsewhere); !errors.Is(err, inbox.ErrInvalid) {
		t.Fatal("a place in another environment", err)
	}
	_, err := propose("taken", taken)
	requireOK(t, err)
	if _, err := d.Admit(ctx, "taken", "a2", "ops-2"); !errors.Is(err, postgres.ErrInvalid) {
		t.Fatal("a customer receives money there", err)
	}
	for _, again := range []bool{false, true} {
		if replay, err := d.Decline(ctx, "taken", "a2", "ops-2", "it belongs to a customer"); err != nil || replay != again {
			t.Fatal(replay, err)
		}
	}
	if _, err := d.Admit(ctx, "taken", "a3", "ops-2"); !errors.Is(err, deposits.ErrDecided) {
		t.Fatal(err)
	}
	ours := coin("w1", "ERC20", "9a", "5")
	ours.Destination = hotEther
	d.lists(t, ours)
	d.stands(t, ours, "LISTED")
	customer := cryptoAddress + "'w1','ERC20','" + strings.ToLower(hotEther) + "','cobo','x9')"
	for n := range 2 { // Before and after its end.
		if refused := d.try(ctx, d.a, customer); !refusedBy(refused, "LP014 one of ours") {
			t.Fatal("our place became a customer's", refused)
		}
		if n == 0 {
			_, err := d.ProposeEnd(ctx, "hot-end", "ops-1", "hot", "letter-2")
			requireOK(t, err)
			_, err = d.Admit(ctx, "hot-end", "a4", "ops-2")
			requireOK(t, err)
		}
	}
	expect(t, d.b, "(SELECT count(*)=2 AND count(DISTINCT (location,asset,vault,pool_key))=1 FROM channel_own_receivers WHERE location=lower($1))", hotEther)
	// An account and the next policy of a chain need two people as well.
	_, err = d.ProposeAccount(ctx, "acc", "ops-1", "letter-4", deposits.Account{Provider: "cobo", Environment: "SIMULATED", Number: "pool-3"})
	requireOK(t, err)
	_, err = d.ProposePolicy(ctx, "pol", "ops-1", deposits.DepositPolicy{Network: "TRC20", Version: 2, Finality: "PROVIDER_AND_COUNT", Confirmations: 5, Minimum: depositValue("0.5"), RecheckHours: 24})
	requireOK(t, err)
	for _, request := range []string{"acc", "pol"} {
		_, err := d.Admit(ctx, request, request+"-ok", "ops-2")
		requireOK(t, err)
	}
	expect(t, d.b, "(SELECT approved_by='ops-2' FROM channel_accounts WHERE provider_account='pool-3') AND (SELECT confirmations=5 AND minimum=0.5 AND requested_by='ops-1' FROM wallet_deposit_policies WHERE network='TRC20' AND version=2)")
}
