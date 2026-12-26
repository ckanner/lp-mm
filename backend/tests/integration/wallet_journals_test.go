//go:build integration

package integration

import (
	"strconv"
	"strings"
	"testing"
)

// The journals of real payments. Which pool the money left from, on which
// network, and that a channel's charge is what the channel reported.
func TestWalletJournalAccounts(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.cashflows(t)
	d.hold(t, "d2", "w1", "USD", "USD_ABA", "100")
	d.hold(t, "d5", "w2", "USDT", "TRC20", "70")
	h := lateHold{d}
	// The action on d2 has the number of a withdrawal. Their charges stay apart.
	// A report with what the channel charged so far.
	charged := func(payout, n, outcome, settled, asset, cost string) string {
		return strings.NewReplacer("observed_at)", "observed_at,cost_asset,cost_amount)", "now())", "now(),'"+asset+"',"+cost+")").Replace(
			walletFact(payout, n, "(SELECT amount FROM wallet_payouts WHERE payout_id='"+payout+"')", outcome, settled, "0"))
	}
	part := func(id, purpose, settled, total string, lines ...string) string {
		kind, left := "WALLET_WITHDRAW_PARTIAL", "1000-"+total
		return postWallet(kind, id, purpose, "USDT", append([]string{"D wallet:w1:frozen " + settled}, lines...)...) +
			walletStep("withdrawal", id, "PARTIAL_SETTLED", "settled="+total+",remaining_frozen="+left, "settled="+settled, "journal_id="+journalOf(kind, id, purpose))
	}
	for _, id := range []string{"W-x1", "W-x2"} {
		d.sent(t, id)
	}
	d.run(t, charged("p-x1", "1", "PARTIAL", "300", "TRX", "5"), walletFact("p-x2", "1", "998", "PARTIAL", "300", "0"),
		walletAction("W-x1", "d2", "USD", "RETURN", "100")+walletStep("deposit", "d2", "RETURNING", ""),
		strings.NewReplacer("'USDT','TRC20','pool'", "'USD','USD_ABA','bank-1'", ",100,", ",98,").Replace(h.payout("r2", "W-x1"))+";"+walletSend("r2"),
		charged("r2", "1", "SUCCEEDED", "98", "USD", "15")+";"+h.end("r2", "SUCCEEDED"),
		walletTransfer("t9", "USDT", "TRC20", "tx9", "5", "DEPOSIT")+walletDeposit("d9", "t9", "'w1'", "USDT", "TRC20", "5")+walletStep("deposit", "d9", "KYT_PENDING", walletFinal("USDT")))
	credit := func(lines ...string) string {
		return postWallet("WALLET_DEPOSIT", "d9", "credit", "USDT", lines...) + walletStep("deposit", "d9", "AVAILABLE", "kyt_result='PASSED',journal_id="+journalOf("WALLET_DEPOSIT", "d9", "credit"))
	}
	returned := func(lines ...string) string {
		return postWallet("WALLET_HOLD_RETURN", "W-x1", "return", "USD", append([]string{"D wallet:w1:hold 100", "C wallet:recovery 2"}, lines...)...) +
			"UPDATE wallet_hold_actions SET status='COMPLETED',settled=98,charged_fee=2,journal_id=" + journalOf("WALLET_HOLD_RETURN", "W-x1", "return") + " WHERE action_id='W-x1';" + walletStep("deposit", "d2", "RETURNED", "returned=100,remaining=0")
	}
	other, cost := "LP014 journal moved another amount", "LP014 nobody reported"
	d.refuse(t, []refusal{
		{"credit into the pool of another network", other, credit("D wallet:vault:SOL 5", "C wallet:w1 5")},
		{"credit into the pool of another account", other, credit("D wallet:vault:2 5", "C wallet:w1 5")},
		{"credit into the bank", other, credit("D wallet:bank 5", "C wallet:w1 5")},
		{"credit through two pools", other, credit("D wallet:vault 7", "C wallet:vault 2", "C wallet:w1 5")},
		{"payment from the pool of another network", other, part("W-x1", "one", "300", "300", "C wallet:vault:SOL 300")},
		{"payment from the pool of another account", other, part("W-x1", "one", "300", "300", "C wallet:vault:2 300")},
		{"payment from the bank", other, part("W-x1", "one", "300", "300", "C wallet:bank 300")},
		{"payment that brings money in", other, part("W-x1", "one", "300", "300", "C wallet:vault 400", "D wallet:vault 100")},
		{"cost that nobody reported", cost, part("W-x2", "one", "300", "300", "C wallet:vault 300", "D wallet:cost 1 TRX", "C wallet:vault 1 TRX")},
		{"cost above its report", cost, part("W-x1", "one", "300", "300", "C wallet:vault 300", "D wallet:cost 6 TRX", "C wallet:vault 6 TRX")},
		{"cost in the customer's money", cost, part("W-x1", "one", "300", "300", "C wallet:vault 301", "D wallet:cost 1")},
		{"fee in another currency", other, postWallet("WALLET_WITHDRAW_PARTIAL", "W-x1", "one", "USDT", "D wallet:w1:frozen 301", "C wallet:vault 301", "D wallet:cost 1 TRX", "C wallet:fee 1 TRX") +
			walletStep("withdrawal", "W-x1", "PARTIAL_SETTLED", "settled=300,charged_fee=1,remaining_frozen=699", "settled=300", "charged_fee=1", "journal_id="+journalOf("WALLET_WITHDRAW_PARTIAL", "W-x1", "one"))},
		{"cost of a chain as a bank charge", other, part("W-x1", "one", "300", "300", "C wallet:vault 300", "D wallet:wire 5 TRX", "C wallet:vault 5 TRX")},
		{"cost of a bank as gas", other, returned("C wallet:bank 113", "D wallet:cost 15")},
		{"cost of a bank above its report", cost, returned("C wallet:bank 114", "D wallet:wire 16")},
		{"cost that lowers what was paid", other, returned("C wallet:bank 83", "C wallet:cost 15")},
	})
	d.run(t, returned("C wallet:bank 113", "D wallet:wire 15"),
		part("W-x1", "one", "300", "300", "C wallet:vault 300", "D wallet:cost 5 TRX", "C wallet:vault 5 TRX"),
		charged("p-x1", "2", "PARTIAL", "600", "TRX", "8"))
	next := func(cost string) string {
		return part("W-x1", "two", "300", "600", "C wallet:vault 300", "D wallet:cost "+cost+" TRX", "C wallet:vault "+cost+" TRX")
	}
	d.refuse(t, []refusal{{"cost booked again by the next step", cost, next("4")}})
	d.run(t, next("3"), charged("p-x1", "3", "SUCCEEDED", "998", "TRX", "9")+";"+h.end("p-x1", "SUCCEEDED"))
	last := func(cost string) string {
		return postWallet("WALLET_WITHDRAW_SETTLE", "W-x1", "last", "USDT", "D wallet:w1:frozen 400", "C wallet:vault 398", "C wallet:fee 2", "D wallet:cost "+cost+" TRX", "C wallet:vault "+cost+" TRX") +
			walletStep("withdrawal", "W-x1", "COMPLETED", "settled=998,charged_fee=2,remaining_frozen=0,completed_at=now()", "settled=398", "charged_fee=2", "journal_id="+journalOf("WALLET_WITHDRAW_SETTLE", "W-x1", "last"))
	}
	d.refuse(t, []refusal{{"cost booked again by the last step", cost, last("2")}})
	d.run(t, last("1"))
	for account, want := range map[string]string{"wallet:cost": "9", "wallet:vault": "-9", "wallet:w1:frozen": ""} {
		if want != "" {
			walletBalance(t, d.database, account, "TRX", want)
		}
	}
	walletBalance(t, d.database, "wallet:wire", "USD", "15")
	walletBalance(t, d.database, "wallet:bank", "USD", "-13")

	back := walletBounce("u1", "p-x1", "'w1'", "wallet:w1:hold", "480", "20", "500")
	d.refuse(t, []refusal{
		{"return on another network", "LP014 not from this payment", strings.Replace(back, "'pool','USDT','TRC20'", "'pool','USDT','ERC20'", 1)},
		{"return to another account", "LP014 not from this payment", strings.Replace(back, "'pool','USDT','TRC20'", "'pool-2','USDT','TRC20'", 1)},
		{"return into another pool", other, strings.Replace(back, "'wallet:vault'", "'wallet:vault:2'", 1)},
		{"return with its cost as a bank charge", other, strings.Replace(back, "'wallet:cost'", "'wallet:wire'", 1)},
	})

	// Three payments of 20 for one action. It books the charge for the last one,
	// and a payment that was late can only add what was reported since.
	d.hold(t, "d8", "w2", "USDT", "TRC20", "100")
	d.run(t, h.giveBack("a1", "d8"))
	for _, id := range []string{"s1", "s2", "s3"} {
		d.run(t, strings.Replace(h.payout(id, "a1"), "'pool',100", "'pool',20", 1)+";"+walletSend(id))
		if id != "s3" {
			d.run(t, walletFact(id, "1", "20", "FAILED_UNPAID", "0", "20")+";"+h.end(id, "FAILED_UNPAID"))
		}
	}
	d.run(t, charged("s3", "1", "SUCCEEDED", "20", "USDT", "2")+";"+h.end("s3", "SUCCEEDED"),
		// What another action was charged is no allowance for this one.
		walletAction("a9", "d5", "USDT", "RETURN", "70")+walletStep("deposit", "d5", "RETURNING", ""), strings.Replace(h.payout("s9", "a9"), "'pool',100", "'pool',70", 1)+";"+walletSend("s9"),
		charged("s9", "1", "ACCEPTED", "0", "USDT", "7"))
	ends := func(action, total, cost string) string {
		return postWallet("WALLET_HOLD_RETURN", action, "end", "USDT", "D wallet:w2:hold 20", "C wallet:vault 20+"+cost, "D wallet:cost "+cost) +
			"UPDATE wallet_hold_actions SET status='COMPLETED',settled=20,journal_id=" + journalOf("WALLET_HOLD_RETURN", action, "end") + " WHERE action_id='" + action + "';" +
			walletStep("deposit", "d8", "COMPLIANCE_HOLD", "returned="+total+",remaining=100-"+total)
	}
	d.run(t, ends("a1", "20", "2"), charged("s1", "2", "SUCCEEDED", "20", "USDT", "4"), h.decide("s1", "SUCCEEDED", "NULL"),
		walletFact("s2", "2", "20", "SUCCEEDED", "20", "0"), h.decide("s2", "SUCCEEDED", "NULL"), h.books("a2", "d8", "s1", "20"))
	d.refuse(t, []refusal{{"cost of the action booked again with a late payment", cost, ends("a2", "40", "5")}})
	d.run(t, ends("a2", "40", "4"), h.books("a3", "d8", "s2", "20"))
	d.refuse(t, []refusal{{"cost of one late payment booked again with another", cost, ends("a3", "60", "1")}})
	d.run(t, charged("s2", "3", "SUCCEEDED", "20", "USDT", "1"), ends("a3", "60", "1"))
}

// A journal may be named while lines are missing. What it says at commit counts.
func TestWalletJournalsStayChecked(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.cashflows(t)
	d.hold(t, "d5", "w2", "USDT", "TRC20", "70")
	h := lateHold{d}
	d.sent(t, "W-x1")
	d.sent(t, "W-x2")
	entry, posted := walletSettle("W-x1", "settle", "WALLET_WITHDRAW_SETTLE", "998", "2", "1000")
	d.run(t, walletFact("p-x1", "1", "998", "SUCCEEDED", "998", "0")+";"+h.end("p-x1", "SUCCEEDED"), walletFact("p-x2", "1", "998", "PARTIAL", "600", "0"),
		entry+walletStep("withdrawal", "W-x1", "COMPLETED", "settled=998,charged_fee=2,remaining_frozen=0,completed_at=now()", "settled=998", "charged_fee=2", "journal_id="+posted),
		walletTransfer("t9", "USDT", "TRC20", "tx9", "5", "DEPOSIT")+walletDeposit("d9", "t9", "'w1'", "USDT", "TRC20", "5")+walletStep("deposit", "d9", "KYT_PENDING", walletFinal("USDT")))
	d.hold(t, "d6", "w2", "USDT", "TRC20", "100")
	d.run(t, h.giveBack("a6", "d6"), h.payout("r6", "a6")+";"+walletSend("r6"), h.report("r6", "1", "SUCCEEDED")+";"+h.end("r6", "SUCCEEDED"), h.returned("a6", "d6"))
	// The journal announces two more lines, and they follow at the very end.
	open := func(sql string) string {
		return strings.NewReplacer("#,2)", "#,4)", "j.id,2,", "j.id,4,").Replace(sql)
	}
	more := func(journal string, lines ...string) string {
		rows := make([]string, len(lines))
		for i, line := range lines {
			f := strings.Fields(line)
			rows[i] = "('issuer'," + journal + ",4," + strconv.Itoa(i+3) + ",'" + f[0] + "','" + f[1] + "',1,'USDT')"
		}
		return ";INSERT INTO entries(entity_id,journal_id,line_count,line_no,side,account_key,amount,currency) VALUES " + strings.Join(rows, ",")
	}
	taken := []string{"D wallet:w1", "C wallet:vault"}
	credit := open(postWallet("WALLET_DEPOSIT", "d9", "credit", "USDT", "D wallet:vault 5", "C wallet:w1 5")) + walletStep("deposit", "d9", "AVAILABLE", "kyt_result='PASSED',journal_id="+journalOf("WALLET_DEPOSIT", "d9", "credit"))
	release := walletAction("a9", "d5", "USDT", "RELEASE", "70") + open(postWallet("WALLET_HOLD_RELEASE", "a9", "end", "USDT", "D wallet:w2:hold 70", "C wallet:w2 70")) +
		"UPDATE wallet_hold_actions SET status='COMPLETED',settled=70,journal_id=" + journalOf("WALLET_HOLD_RELEASE", "a9", "end") + " WHERE action_id='a9';" + walletStep("deposit", "d5", "AVAILABLE", "released=70,remaining=0")
	paid, paidID := walletSettle("W-x2", "part", "WALLET_WITHDRAW_PARTIAL", "600", "0", "600")
	step := open(paid) + walletStep("withdrawal", "W-x2", "PARTIAL_SETTLED", "settled=600,remaining_frozen=400", "settled=600", "journal_id="+paidID)
	bounceID := journalOf("WALLET_PAYOUT_BOUNCE", "u1", "bounce")
	bounce := open(walletBounce("u1", "r6", "'w2'", "wallet:w2:hold", "48", "0", "48"))
	want := "LP014 journal moved another amount"
	d.refuse(t, []refusal{
		{"credit with later lines", want, credit + more(journalOf("WALLET_DEPOSIT", "d9", "credit"), taken...)},
		{"release with later lines", want, release + more(journalOf("WALLET_HOLD_RELEASE", "a9", "end"), taken...)},
		{"request with later lines", want, open(walletRequest("W-x9", "client-x9")) + more(journalOf("WALLET_WITHDRAW_FREEZE", "W-x9", "freeze"), taken...)},
		{"payment with later lines", want, step + more(paidID, taken...)},
		{"return with later lines", want, strings.TrimSuffix(bounce, ";") + more(bounceID, "D wallet:w2:hold", "C wallet:vault")},
		{"last check asked for early", "LP014 still being written", credit + ";SET CONSTRAINTS wallet_deposits_commit_journal IMMEDIATE" + more(journalOf("WALLET_DEPOSIT", "d9", "credit"), taken...)},
	})
}
