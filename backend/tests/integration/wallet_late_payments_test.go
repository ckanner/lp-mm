//go:build integration

package integration

import (
	"strings"
	"testing"
)

// Money that came back for a payment and covers what its customer owes.
func walletRepaid(id, payout, got, covers string) string {
	return strings.NewReplacer("amount,provider,", "amount,payout_reference,provider,", ",'cobo'", ",'"+payout+"','cobo'").Replace(walletTransfer(id, "USDT", "TRC20", "tx-"+id, got, "PAYOUT_RETURN")) +
		"INSERT INTO wallet_overpayments(entity_id,payout_id,wallet_account_id,currency,kind,amount,transfer_id) VALUES('issuer','" + payout + "','" + map[bool]string{true: "w1", false: "w2"}[payout[0] == 'p'] + "','USDT','RETURNED'," + covers + ",'" + id + "')"
}

// Orders on 100 USDT of the second customer. The first payment is r1-<deposit>.
type lateHold struct {
	*walletTables
}

func (lateHold) report(payout, n, outcome string) string {
	settled, failed := "100", "0"
	if outcome == "FAILED_UNPAID" {
		settled, failed = "0", "100"
	}
	return walletFact(payout, n, "100", outcome, settled, failed)
}

func (lateHold) end(payout, status string) string {
	return "UPDATE wallet_payouts SET status='" + status + "' WHERE payout_id='" + payout + "'"
}

func (lateHold) decide(payout, status, proof string) string {
	return "UPDATE wallet_payouts SET status='" + status + "',resolved_by='lead',resolution_reference='case-1',unpaid_fact_no=" + proof + " WHERE payout_id='" + payout + "'"
}

func (lateHold) giveBack(action, deposit string) string {
	return walletAction(action, deposit, "USDT", "RETURN", "100") + walletStep("deposit", deposit, "RETURNING", "")
}

func (lateHold) payout(id, action string) string {
	return "INSERT INTO wallet_payouts(entity_id,payout_id,source,hold_action_id,currency,rail,provider_account,amount,target_cipher,target_key_version) VALUES('issuer','" + id + "','HOLD_RETURN','" + action + "','USDT','TRC20','pool',100,~origin~,1)"
}

func (lateHold) cancel(action, deposit string) string {
	return "UPDATE wallet_hold_actions SET status='CANCELLED' WHERE action_id='" + action + "';" + walletStep("deposit", deposit, "COMPLIANCE_HOLD", "")
}

func (lateHold) returned(action, deposit string) string {
	return postWallet("WALLET_HOLD_RETURN", action, "end", "USDT", "D wallet:w2:hold 100", "C wallet:vault 100") +
		"UPDATE wallet_hold_actions SET status='COMPLETED',settled=100,journal_id=" + journalOf("WALLET_HOLD_RETURN", action, "end") + " WHERE action_id='" + action + "';" + walletStep("deposit", deposit, "RETURNED", "returned=100,remaining=0")
}

// The end of a release in two parts, so that something can happen in between.
func (lateHold) released(action, deposit string) (string, string) {
	return postWallet("WALLET_HOLD_RELEASE", action, "end", "USDT", "D wallet:w2:hold 100", "C wallet:w2 100") +
		"UPDATE wallet_hold_actions SET status='COMPLETED',settled=100,journal_id=" + journalOf("WALLET_HOLD_RELEASE", action, "end") + " WHERE action_id='" + action + "';", walletStep("deposit", deposit, "AVAILABLE", "released=100,remaining=0")
}

func (lateHold) books(action, deposit, payout, amount string) string {
	return strings.NewReplacer("deposit_id,currency", "deposit_id,late_payout_id,currency", "'"+deposit+"','USDT'", "'"+deposit+"','"+payout+"','USDT'").Replace(walletAction(action, deposit, "USDT", "RETURN", amount)) +
		walletStep("deposit", deposit, "RETURNING", "") + ";"
}

// The payment of the first action failed and the action was cancelled.
func (h lateHold) failed(t *testing.T, deposits ...string) {
	t.Helper()
	for _, id := range deposits {
		h.hold(t, id, "w2", "USDT", "TRC20", "100")
		h.run(t, h.giveBack("a1-"+id, id), h.payout("r1-"+id, "a1-"+id)+";"+walletSend("r1-"+id), h.report("r1-"+id, "1", "FAILED_UNPAID")+";"+h.end("r1-"+id, "FAILED_UNPAID"), h.cancel("a1-"+id, id))
	}
}

func (h lateHold) is(t *testing.T, deposit, status, payout string) {
	t.Helper()
	expect(t, h.b, "(SELECT status='"+status+"' FROM wallet_deposits WHERE deposit_id='"+deposit+"') AND (SELECT status='"+payout+"' FROM wallet_payouts WHERE payout_id='r1-"+deposit+"')")
}

// A payment counts for the money it came from. Another action on that money
// used to hide that the first one had been paid after all.
func TestWalletLateHoldPayments(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.cashflows(t)
	h := lateHold{d}
	late := func(deposit string) string { return h.report("r1-"+deposit, "2", "SUCCEEDED") }
	h.failed(t, "h1", "h2", "h3", "h4", "h5", "h6", "h7", "h8")
	release := func(action, deposit string) string {
		one, two := h.released(action, deposit)
		return walletAction(action, deposit, "USDT", "RELEASE", "100") + one + two
	}
	d.run(t, late("h1"),
		h.giveBack("a2-h2", "h2"), h.payout("r2-h2", "a2-h2"), late("h2"),
		h.giveBack("a2-h3", "h3"), late("h3"),
		walletAction("a2-h4", "h4", "USDT", "RELEASE", "100"), late("h4"))
	end4, step4 := h.released("a2-h4", "h4")
	taken := postWallet("WALLET_HOLD_REVERSAL", "h1", "reversal", "USDT", "D wallet:w2:hold 100", "C wallet:vault 100") + walletStep("deposit", "h1", "REVERSED", "remaining=0,reversed=100,reversal_journal_id="+journalOf("WALLET_HOLD_REVERSAL", "h1", "reversal"))
	d.refuse(t, []refusal{
		{"release after a late payment", "LP013 under review", release("a2", "h1")},
		{"return after a late payment", "LP013 under review", h.giveBack("a2", "h1")},
		{"booking a payment under review", "LP013 under review", h.books("a2", "h1", "r1-h1", "100")},
		{"reversal after a late payment", "LP013 under review", taken},
		{"payment sent after a late payment", "LP013 under review", walletSend("r2-h2")},
		{"payment added after a late payment", "LP013 under review", h.payout("r2-h3", "a2-h3")},
		{"release ended after a late payment", "LP013 has not ended", end4 + step4},
		{"decided unpaid against its report", "LP013 no final report", h.decide("r1-h1", "FAILED_UNPAID", "NULL")},
		{"decided unpaid by an older report", "LP013 no final report", h.decide("r1-h1", "FAILED_UNPAID", "1")},
		{"decided unpaid by its own report", "LP013 no final report", h.decide("r1-h1", "FAILED_UNPAID", "2")},
		{"decided unpaid by the answer to the payment", "LP013 no final report", strings.Replace(h.report("r1-h1", "3", "FAILED_UNPAID"), "'QUERY'", "'RESPONSE'", 1) + ";" + h.decide("r1-h1", "FAILED_UNPAID", "3")},
		{"decided unpaid by an unknown report", "LP013 no final report", h.decide("r1-h1", "FAILED_UNPAID", "3")},
		{"decided paid with a proof against it", "LP013 names its proof", h.report("r1-h1", "3", "FAILED_UNPAID") + ";" + h.decide("r1-h1", "SUCCEEDED", "3")},
	})

	// Paid after all. The money is still on hold until that is booked.
	d.run(t, h.decide("r1-h1", "SUCCEEDED", "NULL"), h.decide("r1-h2", "SUCCEEDED", "NULL"), h.decide("r1-h4", "SUCCEEDED", "NULL"))
	d.refuse(t, []refusal{
		{"release of money that was paid", "LP013 not booked", release("a2", "h1")},
		{"second return of money that was paid", "LP013 not booked", h.giveBack("a2", "h1")},
		{"reversal of money that was paid", "LP013 not booked", taken},
		{"payment sent for money that was paid", "LP013 not booked", walletSend("r2-h2")},
		{"release ended for money that was paid", "LP013 has not ended", end4 + step4},
		{"late payment booked in part", "LP014 came to another amount", h.books("a2", "h1", "r1-h1", "99")},
		{"late payment of other money", "LP014 came to another amount", h.books("a2", "h1", "r1-h2", "100")},
		{"late payment booked as a release", "23514 wallet_hold_late", strings.Replace(h.books("a2", "h1", "r1-h1", "100"), "'RETURN'", "'RELEASE'", 1)},
		{"payment for a late payment", "LP014 does not permit", h.books("a2", "h1", "r1-h1", "100") + h.payout("r9", "a2")},
		{"late payment ended in part", "LP013 has not ended", h.books("a2", "h1", "r1-h1", "100") + strings.ReplaceAll(h.returned("a2", "h1"), "100", "99")},
		{"late payment booked from another pool", "LP014 another pool", h.books("a2", "h1", "r1-h1", "100") + strings.Replace(h.returned("a2", "h1"), "wallet:vault", "wallet:vault:SOL", 1)},
	})
	d.run(t, h.books("a2-h1", "h1", "r1-h1", "100")+h.returned("a2-h1", "h1"),
		h.end("r2-h2", "CANCELLED")+";"+h.cancel("a2-h2", "h2"), h.books("a3-h2", "h2", "r1-h2", "100"), h.returned("a3-h2", "h2"),
		"UPDATE wallet_hold_actions SET status='CANCELLED' WHERE action_id='a2-h4'", h.books("a3-h4", "h4", "r1-h4", "100")+h.returned("a3-h4", "h4"))
	for _, id := range []string{"h1", "h2", "h4"} {
		h.is(t, id, "RETURNED", "SUCCEEDED")
	}

	// Not paid after all, by a later statement. The second action goes on.
	d.run(t, strings.Replace(h.report("r1-h3", "3", "FAILED_UNPAID"), "'QUERY'", "'STATEMENT'", 1), h.decide("r1-h3", "FAILED_UNPAID", "3"),
		h.payout("r2-h3", "a2-h3")+";"+walletSend("r2-h3"), h.report("r2-h3", "1", "SUCCEEDED")+";"+h.end("r2-h3", "SUCCEEDED"), h.returned("a2-h3", "h3"))
	h.is(t, "h3", "RETURNED", "FAILED_UNPAID")
	expect(t, d.b, "NOT EXISTS (SELECT FROM wallet_overpayments)")

	// Both payments left. The hold covers one and the customer owes the other.
	owed := func(want string) {
		t.Helper()
		expect(t, d.b, "(SELECT coalesce(string_agg(payout_id||' '||kind||' '||amount,',' ORDER BY overpayment_id),'')='"+want+"' FROM wallet_overpayments WHERE wallet_account_id='w2')")
	}
	d.run(t, h.giveBack("a2-h5", "h5"), h.payout("r2-h5", "a2-h5")+";"+walletSend("r2-h5"), h.report("r2-h5", "1", "SUCCEEDED")+";"+h.end("r2-h5", "SUCCEEDED"), late("h5"))
	owed("r1-h5 OWED 100")
	d.refuse(t, []refusal{{"return ended beside a payment under review", "LP013 has not ended", h.returned("a2-h5", "h5")}})
	d.run(t, h.decide("r1-h5", "SUCCEEDED", "NULL"), h.returned("a2-h5", "h5"))
	h.is(t, "h5", "RETURNED", "SUCCEEDED")
	d.run(t, walletRepaid("k5", "r2-h5", "100", "100"))
	owed("r1-h5 OWED 100,r2-h5 RETURNED 100")

	// Within one action both payments may have left as well.
	d.run(t, h.giveBack("a2-h6", "h6"), h.payout("r2-h6", "a2-h6")+";"+walletSend("r2-h6"), h.report("r2-h6", "1", "FAILED_UNPAID")+";"+h.end("r2-h6", "FAILED_UNPAID"),
		h.payout("r3-h6", "a2-h6")+";"+walletSend("r3-h6"), h.report("r2-h6", "2", "SUCCEEDED"), h.decide("r2-h6", "SUCCEEDED", "NULL"))
	d.refuse(t, []refusal{
		{"return ended by one payment while another is out", "LP013 has not ended", h.returned("a2-h6", "h6")},
		{"return cancelled after one of its payments", "LP013 has not ended", h.cancel("a2-h6", "h6")},
	})
	d.run(t, h.report("r3-h6", "1", "SUCCEEDED")+";"+h.end("r3-h6", "SUCCEEDED"), h.returned("a2-h6", "h6"), h.report("r2-h6", "3", "FAILED_UNPAID"), strings.Replace(h.decide("r2-h6", "FAILED_UNPAID", "3"), "case-1", "case-2", 1))
	h.is(t, "h6", "RETURNED", "FAILED_UNPAID")
	owed("r1-h5 OWED 100,r2-h5 RETURNED 100,r2-h6 OWED 100,r2-h6 WITHDRAWN 100")

	// A booked payment is reported as failed. Nothing is missing, and still the
	// rest of the hold waits for the decision.
	h.hold(t, "h9", "w2", "USDT", "TRC20", "100")
	for _, id := range []string{"h8", "h9"} {
		d.run(t, strings.Replace(h.giveBack("a2-"+id, id), "'RETURN',100", "'RETURN',40", 1), strings.Replace(h.payout("r2-"+id, "a2-"+id), "'pool',100", "'pool',40", 1)+";"+walletSend("r2-"+id),
			walletFact("r2-"+id, "1", "40", "SUCCEEDED", "40", "0")+";"+h.end("r2-"+id, "SUCCEEDED"),
			strings.NewReplacer(" 100", " 40", "=100", "=40", ",100,", ",40,", "'RETURNED'", "'COMPLIANCE_HOLD'", "remaining=0", "remaining=60").Replace(h.returned("a2-"+id, id)))
	}
	rest := strings.NewReplacer("'RETURN',100", "'RETURN',60", "'RELEASE',100", "'RELEASE',60", "'pool',100", "'pool',60", " 100", " 60", ",100,", ",60,", "=100", "=60")
	d.run(t, rest.Replace(h.giveBack("a3-h8", "h8")), rest.Replace(h.payout("r3-h8", "a3-h8")), rest.Replace(walletAction("a3-h9", "h9", "USDT", "RELEASE", "100")),
		walletFact("r2-h8", "2", "40", "FAILED_UNPAID", "0", "40"), walletFact("r2-h9", "2", "40", "FAILED_UNPAID", "0", "40"))
	one9, two9 := h.released("a3-h9", "h9")
	d.refuse(t, []refusal{
		{"payment sent beside a disputed one", "LP013 under review", walletSend("r3-h8")},
		{"payment replaced beside a disputed one", "LP013 under review", h.end("r3-h8", "CANCELLED") + ";" + rest.Replace(h.payout("r4-h8", "a3-h8"))},
		{"action beside a disputed payment", "LP013 under review", h.end("r3-h8", "CANCELLED") + ";" + h.cancel("a3-h8", "h8") + ";" + rest.Replace(walletAction("a4-h8", "h8", "USDT", "RELEASE", "100"))},
		{"release ended beside a disputed payment", "LP013 has not ended", rest.Replace(one9 + two9)},
		{"reversal beside a disputed payment", "LP013 under review", "UPDATE wallet_hold_actions SET status='CANCELLED' WHERE action_id='a3-h9';" + strings.ReplaceAll(rest.Replace(taken), "h1", "h9")},
		{"decided unpaid after it was booked", "LP013 already booked", h.decide("r2-h8", "FAILED_UNPAID", "2")},
	})
	d.run(t, h.decide("r2-h8", "SUCCEEDED", "NULL"), walletSend("r3-h8"), h.decide("r2-h9", "SUCCEEDED", "NULL"), rest.Replace(one9)+strings.NewReplacer("=100", "=60").Replace(two9))
	expect(t, d.b, "(SELECT remaining=0 AND returned=40 AND released=60 FROM wallet_deposits WHERE deposit_id='h9')")

	// The report comes between the release and the end of the hold. At commit
	// the money is gone twice.
	one, two := h.released("a2-h7", "h7")
	d.run(t, walletAction("a2-h7", "h7", "USDT", "RELEASE", "100")+one+late("h7")+";"+two)
	h.is(t, "h7", "AVAILABLE", "MANUAL_REVIEW")
	owed("r1-h5 OWED 100,r2-h5 RETURNED 100,r2-h6 OWED 100,r2-h6 WITHDRAWN 100,r1-h7 OWED 100")
	walletBalance(t, d.database, "wallet:w2:hold", "USDT", "-60")
	walletBalance(t, d.database, "wallet:w2", "USDT", "-160")
	d.refuse(t, []refusal{{"request of the customer who owes", "LP013 recovered first", strings.NewReplacer("'wallet:w1", "'wallet:w2", "'w1'", "'w2'", "'b1'", "'b2'", "1000,2,1000", "100,1.1,100", "1000", "100").Replace(walletRequest("W-x9", "client-x9"))}})
	d.run(t, walletRequest("W-x1", "client-x1")+walletManual("W-x1"))

	// The payments of one action are smaller than the hold. The action ended with
	// the amount of the last, and the two before it were paid after all.
	h.hold(t, "h10", "w2", "USDT", "TRC20", "100")
	small := strings.NewReplacer("'pool',100", "'pool',20", ",100,", ",20,", " 100", " 20", "=100", "=20")
	d.run(t, h.giveBack("a1-h10", "h10"))
	for _, id := range []string{"r1-h10", "r2-h10", "r3-h10"} {
		d.run(t, small.Replace(h.payout(id, "a1-h10"))+";"+walletSend(id))
		if id != "r3-h10" {
			d.run(t, walletFact(id, "1", "20", "FAILED_UNPAID", "0", "20")+";"+h.end(id, "FAILED_UNPAID"))
		}
	}
	d.run(t, walletFact("r3-h10", "1", "20", "SUCCEEDED", "20", "0")+";"+h.end("r3-h10", "SUCCEEDED"),
		walletFact("r1-h10", "2", "20", "SUCCEEDED", "20", "0"), h.decide("r1-h10", "SUCCEEDED", "NULL"), walletFact("r2-h10", "2", "20", "SUCCEEDED", "20", "0"), h.decide("r2-h10", "SUCCEEDED", "NULL"))
	kept := func(action, total, left string) string {
		return strings.NewReplacer("'RETURNED'", "'COMPLIANCE_HOLD'", "returned=20", "returned="+total, "remaining=0", "remaining="+left).Replace(small.Replace(h.returned(action, "h10")))
	}
	d.run(t, kept("a1-h10", "20", "80"))
	d.refuse(t, []refusal{
		{"hold used before its late payments are booked", "LP013 not booked", walletAction("a2-h10", "h10", "USDT", "RELEASE", "80")},
		{"two late payments booked as one", "LP014 came to another amount", h.books("a2-h10", "h10", "r1-h10", "40")},
		{"payment of the action itself booked as a late one", "LP014 came to another amount", h.books("a2-h10", "h10", "r3-h10", "20")},
	})
	d.run(t, h.books("a2-h10", "h10", "r1-h10", "20"), kept("a2-h10", "40", "60"))
	d.refuse(t, []refusal{{"late payment booked again for another", "LP014 came to another amount", h.books("a3-h10", "h10", "r1-h10", "20")}})
	d.run(t, h.books("a3-h10", "h10", "r2-h10", "20"), kept("a3-h10", "60", "40"))
	d.run(t, strings.Replace(h.giveBack("a4-h10", "h10"), "'RETURN',100", "'RETURN',40", 1))
	expect(t, d.b, "NOT EXISTS (SELECT FROM wallet_overpayments WHERE payout_id LIKE '%h10')")

	// What is owed is charged to a payment that was paid, also when the last
	// decision was about one that was not.
	h.hold(t, "h11", "w2", "USDT", "TRC20", "100")
	d.run(t, h.giveBack("a1-h11", "h11"))
	for _, id := range []string{"r1-h11", "r2-h11"} {
		d.run(t, h.payout(id, "a1-h11")+";"+walletSend(id), h.report(id, "1", "FAILED_UNPAID")+";"+h.end(id, "FAILED_UNPAID"))
	}
	d.run(t, h.payout("r3-h11", "a1-h11")+";"+walletSend("r3-h11"), h.report("r1-h11", "2", "SUCCEEDED"), h.decide("r1-h11", "SUCCEEDED", "NULL"),
		h.report("r2-h11", "2", "SUCCEEDED"), h.report("r2-h11", "3", "FAILED_UNPAID"), h.decide("r2-h11", "FAILED_UNPAID", "3"), h.report("r3-h11", "1", "SUCCEEDED"))
	expect(t, d.b, "(SELECT string_agg(payout_id||' '||kind,',' ORDER BY overpayment_id)='r2-h11 OWED,r2-h11 WITHDRAWN,r1-h11 OWED' FROM wallet_overpayments WHERE payout_id LIKE '%h11')")
}

// The report meets each step that would use the money again. The step loses, or
// the report is kept beside it.
func TestWalletLateHoldPaymentRaces(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.cashflows(t)
	h := lateHold{d}
	late := func(deposit string) string { return h.report("r1-"+deposit, "2", "SUCCEEDED") }
	h.failed(t, "h1", "h2", "h3", "h4", "h5", "h6")
	d.onlyOne(t, late("h1"), h.giveBack("a2-h1", "h1"), "LP013 under review")
	d.run(t, h.giveBack("a2-h2", "h2"), h.giveBack("a2-h3", "h3"), h.payout("r2-h3", "a2-h3"), walletAction("a2-h4", "h4", "USDT", "RELEASE", "100"), walletAction("a2-h5", "h5", "USDT", "RELEASE", "100"),
		h.giveBack("a2-h6", "h6"), h.payout("r2-h6", "a2-h6"))
	d.onlyOne(t, late("h2"), h.payout("r2-h2", "a2-h2"), "LP013 under review")
	d.onlyOne(t, late("h3"), walletSend("r2-h3"), "LP013 under review")
	one, two := h.released("a2-h4", "h4")
	d.onlyOne(t, late("h4"), one+two, "LP013 has not ended")
	for _, id := range []string{"h1", "h2", "h3", "h4"} {
		expect(t, d.b, "(SELECT status='MANUAL_REVIEW' FROM wallet_payouts WHERE payout_id='r1-"+id+"') AND (SELECT remaining=100 FROM wallet_deposits WHERE deposit_id='"+id+"')")
	}
	expect(t, d.b, "NOT EXISTS (SELECT FROM wallet_overpayments)")
	// The same for money that came back after it was paid.
	d.sent(t, "W-x1")
	entry, posted := walletSettle("W-x1", "settle", "WALLET_WITHDRAW_SETTLE", "998", "2", "1000")
	again := func(id string) string {
		return strings.Replace(walletAction(id, "u1", "USDT", "RETURN", "100"), "deposit_id", "bounce_id", 1)
	}
	d.run(t, walletFact("p-x1", "1", "998", "SUCCEEDED", "998", "0")+";"+h.end("p-x1", "SUCCEEDED"),
		entry+walletStep("withdrawal", "W-x1", "COMPLETED", "settled=998,charged_fee=2,remaining_frozen=0,completed_at=now()", "settled=998", "charged_fee=2", "journal_id="+posted),
		walletBounce("u1", "p-x1", "'w1'", "wallet:w1:hold", "100", "0", "100")+walletStep("withdrawal", "W-x1", "COMPLETED", "returned=100,failure_reason='RETURNED_TO_SENDER'", "returned=100", "journal_id="+journalOf("WALLET_PAYOUT_BOUNCE", "u1", "bounce")),
		again("a1-u1"), h.payout("r1-u1", "a1-u1")+";"+walletSend("r1-u1"), h.report("r1-u1", "1", "FAILED_UNPAID")+";"+h.end("r1-u1", "FAILED_UNPAID"), "UPDATE wallet_hold_actions SET status='CANCELLED' WHERE action_id='a1-u1'")
	d.onlyOne(t, late("u1"), strings.TrimSuffix(again("a2-u1"), ";"), "LP013 under review")

	one, two = h.released("a2-h5", "h5")
	for _, pair := range [][2]string{{one + two, late("h5")}, {walletSend("r2-h6"), late("h6")}} {
		if _, err := d.queue(t, pair[0], pair[1]); err != nil {
			t.Fatal("the late report was lost", err)
		}
	}
	h.is(t, "h5", "AVAILABLE", "MANUAL_REVIEW")
	h.is(t, "h6", "RETURNING", "MANUAL_REVIEW")
	expect(t, d.b, "(SELECT array_agg(payout_id||kind||amount)=ARRAY['r1-h5OWED100'] FROM wallet_overpayments)")
}

// The same on the side of the withdrawals. What two payments paid beyond the
// order, or paid after its refund, is owed until it comes back.
func TestWalletOverpayments(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.cashflows(t)
	report := func(payout, n, outcome string) string {
		settled, failed := "998", "0"
		if outcome == "FAILED_UNPAID" {
			settled, failed = "0", "998"
		}
		return walletFact(payout, n, "998", outcome, settled, failed)
	}
	h := lateHold{d}
	refund := func(id string) string {
		return postWallet("WALLET_WITHDRAW_RELEASE", id, "release", "USDT", "D wallet:w1:frozen 1000", "C wallet:w1 1000") + walletStep("withdrawal", id, "FAILED_REFUNDED",
			"released=1000,remaining_frozen=0,failure_reason='NETWORK_REJECTED',completed_at=now()", "released=1000", "journal_id="+journalOf("WALLET_WITHDRAW_RELEASE", id, "release")) + walletShare(id)
	}
	complete := func(id string) string {
		entry, posted := walletSettle(id, "settle", "WALLET_WITHDRAW_SETTLE", "998", "2", "1000")
		return entry + walletStep("withdrawal", id, "COMPLETED", "settled=998,charged_fee=2,remaining_frozen=0,completed_at=now()", "settled=998", "charged_fee=2", "journal_id="+posted)
	}
	owed := func(want string) {
		t.Helper()
		expect(t, d.b, "(SELECT coalesce(string_agg(payout_id||' '||kind||' '||amount,',' ORDER BY overpayment_id),'')='"+want+"' FROM wallet_overpayments WHERE wallet_account_id='w1')")
	}
	for _, id := range []string{"x1", "x2", "x3", "x4"} {
		d.sent(t, "W-"+id)
		d.run(t, report("p-"+id, "1", "FAILED_UNPAID")+";"+h.end("p-"+id, "FAILED_UNPAID"))
	}
	d.run(t, walletPayout("p2-x2", "W-x2")+";"+walletSend("p2-x2"), walletPayout("p2-x3", "W-x3"), refund("W-x4"),
		walletRequest("W-x5", "client-x5")+walletAuto("W-x5"), walletPayout("p-x5", "W-x5"), walletStep("withdrawal", "W-x5", "DISPATCHING", ""))

	// x3: the late report stops the second payment, and the order ends as paid.
	d.run(t, report("p-x3", "2", "SUCCEEDED"))
	d.refuse(t, []refusal{
		{"second payment after a late one", "LP013 under review", walletSend("p2-x3")},
		{"completed under review", "LP013 may still use", complete("W-x3")},
	})
	d.run(t, h.decide("p-x3", "SUCCEEDED", "NULL"))
	d.refuse(t, []refusal{
		{"second payment of paid money", "LP013 not booked", walletSend("p2-x3")},
		{"completed beside an open payment", "LP013 may still use", complete("W-x3")},
		{"refund of paid money", "LP013 may still use", refund("W-x3")},
	})
	d.run(t, h.end("p2-x3", "CANCELLED")+";"+complete("W-x3"))
	owed("")

	// x2: both were paid. The order ends with what it asked for.
	d.run(t, report("p2-x2", "1", "SUCCEEDED")+";"+h.end("p2-x2", "SUCCEEDED"), report("p-x2", "2", "SUCCEEDED"))
	owed("p-x2 OWED 998")
	d.refuse(t, []refusal{{"completed beside a payment under review", "LP013 may still use", complete("W-x2")}})
	d.run(t, h.decide("p-x2", "SUCCEEDED", "NULL"), complete("W-x2"))
	expect(t, d.b, "(SELECT array_agg(status)=ARRAY['COMPLETED','COMPLETED'] FROM wallet_withdrawals WHERE withdrawal_id IN ('W-x2','W-x3')) AND (SELECT array_agg(status ORDER BY payout_id)=ARRAY['SUCCEEDED','SUCCEEDED'] FROM wallet_payouts WHERE withdrawal_id='W-x2')")

	// Until that came back, nothing else is paid out for this customer.
	d.hold(t, "h1", "w1", "USDT", "TRC20", "100")
	direct := "INSERT INTO wallet_overpayments(entity_id,payout_id,wallet_account_id,currency,kind,amount) VALUES('issuer','p-x2','w1','USDT','"
	back := func(id, payout, got, covers string) string { return walletRepaid(id, payout, got, covers) }
	bounce := walletBounce("u1", "p2-x2", "'w1'", "wallet:w1:hold", "500", "0", "500")
	d.refuse(t, []refusal{
		{"request of a customer who owes", "LP013 recovered first", walletRequest("W-x9", "client-x9")},
		{"payment for a customer who owes", "LP013 recovered first", walletSend("p-x5")},
		{"debt written by hand", "LP003", direct + "OWED',1)"},
		{"debt written off by hand", "LP003", direct + "WITHDRAWN',998)"},
		{"debt rewritten", "LP003", "UPDATE wallet_overpayments SET amount=1"},
		{"debt removed", "LP003", "DELETE FROM wallet_overpayments"},
		{"debt covered without a transfer", "23514 wallet_overpayment_evidence", "SET LOCAL session_replication_role=replica;" + direct + "RETURNED',1)"},
		{"debt covered by more than came back", "LP014 does not cover", back("k1", "p2-x2", "500", "501")},
		{"debt covered by less than came back", "LP014 does not cover", back("k1", "p2-x2", "500", "499")},
		{"debt covered beyond itself", "LP014 does not cover", back("k1", "p2-x2", "999", "999")},
		{"debt of one order covered by another", "LP014 does not cover", back("k1", "p-x3", "500", "500")},
		{"debt covered for another customer", "LP014 does not cover", strings.Replace(back("k1", "p2-x2", "500", "500"), "'w1','USDT','RETURNED'", "'w2','USDT','RETURNED'", 1)},
		{"debt covered by a deposit", "LP014 does not cover", strings.Replace(back("k1", "p2-x2", "10000", "998"), "998,'k1'", "998,'t1'", 1)},
		{"debt covered by a deposit for the payment", "LP014 does not cover", strings.NewReplacer("'PAYOUT_RETURN'", "'DEPOSIT'", "nullif('','')", "'nobody'").Replace(back("k1", "p2-x2", "500", "500"))},
		{"debt covered by what another payment returned", "LP014 does not cover", strings.Replace(back("k1", "p2-x2", "500", "500"), "'p2-x2','cobo'", "'p-x3','cobo'", 1)},
		{"debt covered in another currency", "LP014 does not cover", strings.Replace(back("k1", "p2-x2", "500", "500"), "'w1','USDT','RETURNED'", "'w1','USD','RETURNED'", 1)},
		{"debt covered on another network", "LP014 does not cover", strings.Replace(back("k1", "p2-x2", "500", "500"), "'TRC20'", "'ERC20'", 1)},
		{"debt covered in another pool", "LP014 does not cover", strings.Replace(back("k1", "p2-x2", "500", "500"), "'pool'", "'pool-2'", 1)},
		{"money that came back used past the debt", "LP013 covers the debt first", bounce + walletStep("withdrawal", "W-x2", "COMPLETED", "returned=500,failure_reason='RETURNED_TO_SENDER'", "returned=500", "journal_id="+journalOf("WALLET_PAYOUT_BOUNCE", "u1", "bounce"))},
	})
	// Money on hold may still go back to where it came from.
	d.run(t, h.giveBack("b1", "h1"), h.payout("r1", "b1")+";"+walletSend("r1"), back("k1", "p2-x2", "500", "500"))
	d.refuse(t, []refusal{
		{"payment after half of it came back", "LP013 recovered first", walletSend("p-x5")},
		{"decided unpaid after it came back", "LP013 already booked", report("p-x2", "3", "FAILED_UNPAID") + ";" + strings.Replace(h.decide("p-x2", "FAILED_UNPAID", "3"), "case-1", "case-2", 1)},
		{"transfer covers a debt twice", "23505 wallet_overpayment_transfer", strings.Replace(back("k2", "p2-x2", "498", "498"), "498,'k2'", "498,'k1'", 1)},
	})

	// The second transfer covers the rest of the debt, and what is left of it is
	// money of the order that came back.
	entry := func(got, owed string) string {
		return postWallet("WALLET_PAYOUT_BOUNCE", "u2", "bounce", "USDT", "D wallet:vault "+got, "C wallet:w1:hold "+owed) +
			"INSERT INTO wallet_payout_bounces(entity_id,bounce_id,payout_id,transfer_id,wallet_account_id,currency,amount,remaining,journal_id) VALUES('issuer','u2','p-x2','k2','w1','USDT'," + owed + "," + owed + "," + journalOf("WALLET_PAYOUT_BOUNCE", "u2", "bounce") + ");" +
			walletStep("withdrawal", "W-x2", "COMPLETED", "returned="+owed+",failure_reason='RETURNED_TO_SENDER'", "returned="+owed, "journal_id="+journalOf("WALLET_PAYOUT_BOUNCE", "u2", "bounce"))
	}
	d.run(t, back("k2", "p-x2", "598", "498"))
	owed("p-x2 OWED 998,p2-x2 RETURNED 500,p-x2 RETURNED 498")
	d.refuse(t, []refusal{
		{"whole transfer used beside a debt", "LP014 not from this payment", entry("598", "598")},
		{"more than this payment has left", "LP014 not from this payment", walletBounce("u3", "p2-x2", "'w1'", "wallet:w1:hold", "499", "0", "499")},
		{"transfer for a debt that is gone", "LP014 does not cover", back("k3", "p2-x2", "1", "1")},
	})
	d.run(t, entry("100", "100"), walletSend("p-x5"))

	// x4 was refunded in full and turns out to be paid. Then it was not.
	d.run(t, report("p-x4", "2", "SUCCEEDED"))
	d.refuse(t, []refusal{{"request after a refund that was paid", "LP013 recovered first", walletRequest("W-x9", "client-x9")}})
	d.run(t, report("p-x4", "3", "FAILED_UNPAID"), h.decide("p-x4", "FAILED_UNPAID", "3"), walletRequest("W-x9", "client-x9")+walletManual("W-x9"))
	expect(t, d.b, "(SELECT array_agg(kind||amount ORDER BY overpayment_id)=ARRAY['OWED998','WITHDRAWN998'] FROM wallet_overpayments WHERE payout_id='p-x4')")
	d.refuse(t, []refusal{{"decided unpaid after it was settled", "LP013 already booked", report("p-x3", "3", "FAILED_UNPAID") + ";" + strings.Replace(h.decide("p-x3", "FAILED_UNPAID", "3"), "case-1", "case-2", 1)}})

	// x1: part of the second payment had already come back when the first one
	// turned out to be paid. That transfer is spent, and another covers the debt.
	d.run(t, walletPayout("p2-x1", "W-x1")+";"+walletSend("p2-x1"), report("p2-x1", "1", "SUCCEEDED")+";"+h.end("p2-x1", "SUCCEEDED"), complete("W-x1"),
		walletBounce("u3", "p2-x1", "'w1'", "wallet:w1:hold", "50", "0", "50")+walletStep("withdrawal", "W-x1", "COMPLETED", "returned=50,failure_reason='RETURNED_TO_SENDER'", "returned=50", "journal_id="+journalOf("WALLET_PAYOUT_BOUNCE", "u3", "bounce")),
		report("p-x1", "2", "SUCCEEDED"))
	d.refuse(t, []refusal{{"debt covered while it is under review", "LP013 money is under review", back("k4", "p2-x1", "500", "500")}})
	d.run(t, h.decide("p-x1", "SUCCEEDED", "NULL"))
	d.refuse(t, []refusal{{"transfer that is on hold covers a debt", "LP014 does not cover", strings.Replace(back("k9", "p2-x1", "50", "50"), "50,'k9'", "50,'t-u3'", 1)}})
	d.run(t, strings.NewReplacer("amount,payout_reference", "amount,deducted,payout_reference", "500,'p-x1'", "500,5,'p-x1'").Replace(back("k4", "p-x1", "500", "500")), back("k6", "p2-x1", "498", "498"), report("p-x1", "3", "FAILED_UNPAID"),
		// The other payment is still under review, and this return is recorded.
		walletBounce("u5", "p2-x1", "'w1'", "wallet:w1:hold", "10", "0", "10")+walletStep("withdrawal", "W-x1", "COMPLETED", "returned=60,failure_reason='RETURNED_TO_SENDER'", "returned=10", "journal_id="+journalOf("WALLET_PAYOUT_BOUNCE", "u5", "bounce")),
		strings.Replace(h.decide("p-x1", "SUCCEEDED", "NULL"), "case-1", "case-2", 1))
	d.refuse(t, []refusal{{"charge of a transfer that is spent", "LP014 not from this payment", postWallet("WALLET_PAYOUT_BOUNCE", "u4", "bounce", "USDT", "D wallet:cost 5", "C wallet:w1:hold 5") +
		"INSERT INTO wallet_payout_bounces(entity_id,bounce_id,payout_id,transfer_id,wallet_account_id,currency,amount,remaining,journal_id) VALUES('issuer','u4','p-x1','k4','w1','USDT',5,5," + journalOf("WALLET_PAYOUT_BOUNCE", "u4", "bounce") + ")"}})

	// A returned payment is a source of its own.
	late := walletFact("r2", "2", "100", "SUCCEEDED", "100", "0")
	act := func(id, kind string) string {
		return strings.Replace(walletAction(id, "u2", "USDT", kind, "100"), "deposit_id", "bounce_id", 1)
	}
	d.run(t, act("c1", "RETURN"), h.payout("r2", "c1")+";"+walletSend("r2"), h.report("r2", "1", "FAILED_UNPAID")+";"+h.end("r2", "FAILED_UNPAID"), "UPDATE wallet_hold_actions SET status='CANCELLED' WHERE action_id='c1'", late)
	d.refuse(t, []refusal{{"release of a return after a late payment", "LP013 under review", act("c2", "RELEASE")}})
	d.run(t, h.decide("r2", "SUCCEEDED", "NULL"), strings.NewReplacer("bounce_id,currency", "bounce_id,late_payout_id,currency", "'u2',", "'u2','r2',").Replace(act("c3", "RETURN")))
	// Each of them is measured by its own amount.
	of := strings.NewReplacer("'u2'", "'u7'", ",100,", ",150,")
	d.run(t, walletBounce("u7", "p-x2", "'w1'", "wallet:w1:hold", "150", "0", "150")+walletStep("withdrawal", "W-x2", "COMPLETED", "returned=250,failure_reason='RETURNED_TO_SENDER'", "returned=150", "journal_id="+journalOf("WALLET_PAYOUT_BOUNCE", "u7", "bounce")),
		of.Replace(act("c4", "RETURN")), of.Replace(h.payout("r7", "c4"))+";"+walletSend("r7"), walletFact("r7", "1", "150", "FAILED_UNPAID", "0", "150")+";"+h.end("r7", "FAILED_UNPAID"),
		"UPDATE wallet_hold_actions SET status='CANCELLED' WHERE action_id='c4'", walletFact("r7", "2", "150", "SUCCEEDED", "150", "0"))
	expect(t, d.b, "NOT EXISTS (SELECT FROM wallet_overpayments WHERE payout_id='r7')")

	// Nobody owns the deposit when more left than it had. Whoever claims it later
	// neither takes over that debt nor gains when it is taken off again.
	sixty := strings.NewReplacer("'RETURN',100", "'RETURN',60", "'pool',100", "'pool',60", " 100", " 60", "=100", "=60", ",100,", ",60,")
	account := func(id, want string) {
		t.Helper()
		expect(t, d.b, "(SELECT string_agg(kind||amount||coalesce(o.wallet_account_id,'-'),',' ORDER BY overpayment_id)='"+want+"' FROM wallet_overpayments o WHERE payout_id LIKE '%-"+id+"')")
	}
	part := func(payout, n, outcome string) string {
		settled, failed := "60", "0"
		if outcome == "FAILED_UNPAID" {
			settled, failed = "0", "60"
		}
		return walletFact(payout, n, "60", outcome, settled, failed)
	}
	pay := func(payout, action string) string {
		return sixty.Replace(h.payout(payout, action)) + ";" + walletSend(payout)
	}
	for _, id := range []string{"n1", "n2", "n3"} {
		h.hold(t, id, "", "USDT", "SOL", "100")
		sol := strings.NewReplacer("'TRC20','pool'", "'SOL','pool'", "'wallet:vault'", "'wallet:vault:SOL'", "wallet:w2:hold", "wallet:nobody")
		d.run(t, sixty.Replace(h.giveBack("a1-"+id, id)), sol.Replace(pay("r0-"+id, "a1-"+id)), part("r0-"+id, "1", "FAILED_UNPAID")+";"+h.end("r0-"+id, "FAILED_UNPAID"),
			sol.Replace(pay("r1-"+id, "a1-"+id)), part("r1-"+id, "1", "FAILED_UNPAID")+";"+h.end("r1-"+id, "FAILED_UNPAID"), h.cancel("a1-"+id, id),
			sixty.Replace(h.giveBack("a2-"+id, id)), sol.Replace(pay("r2-"+id, "a2-"+id)), part("r2-"+id, "1", "SUCCEEDED")+";"+h.end("r2-"+id, "SUCCEEDED"),
			strings.NewReplacer("'RETURNED'", "'COMPLIANCE_HOLD'", "remaining=0", "remaining=40").Replace(sol.Replace(sixty.Replace(h.returned("a2-"+id, id)))),
			part("r1-"+id, "2", "SUCCEEDED"),
			walletStep("deposit", id, "COMPLIANCE_HOLD", "wallet_account_id='w2',claimed_by='lead',claim_reference='case',claimed_at=now()"))
		account(id, "OWED20-")
	}
	// n1 was not paid. n2 was, and the money comes back in part.
	d.run(t, part("r1-n1", "3", "FAILED_UNPAID"), h.decide("r1-n1", "FAILED_UNPAID", "3"), h.decide("r1-n2", "SUCCEEDED", "NULL"))
	account("n1", "OWED20-,WITHDRAWN20-")
	repaid := strings.NewReplacer("'TRC20'", "'SOL'", "'w2','USDT','RETURNED'", "NULL,'USDT','RETURNED'").Replace(walletRepaid("k-n2", "r1-n2", "15", "15"))
	d.refuse(t, []refusal{{"debt from before the claim covered for the claimant", "LP014 does not cover", strings.Replace(repaid, "NULL,'USDT','RETURNED'", "'w2','USDT','RETURNED'", 1)}})
	d.run(t, repaid)
	account("n2", "OWED20-,RETURNED15-")
	// The rest of that payment is not a debt and is booked with the hold.
	d.run(t, h.books("a3-n2", "n2", "r1-n2", "40"))
	// n4 owed all of it, which came back, before the first payment was taken off.
	h.hold(t, "n4", "", "USDT", "TRC20", "100")
	d.run(t, h.giveBack("a1-n4", "n4"), h.payout("r1-n4", "a1-n4")+";"+walletSend("r1-n4"), h.report("r1-n4", "1", "FAILED_UNPAID")+";"+h.end("r1-n4", "FAILED_UNPAID"),
		h.payout("r2-n4", "a1-n4")+";"+walletSend("r2-n4"), h.report("r2-n4", "1", "SUCCEEDED")+";"+h.end("r2-n4", "SUCCEEDED"), h.report("r1-n4", "2", "SUCCEEDED"), h.decide("r1-n4", "SUCCEEDED", "NULL"),
		strings.Replace(walletRepaid("k-n4", "r2-n4", "100", "100"), "'w2','USDT','RETURNED'", "NULL,'USDT','RETURNED'", 1),
		walletStep("deposit", "n4", "RETURNING", "wallet_account_id='w2',claimed_by='lead',claim_reference='case',claimed_at=now()"),
		h.report("r1-n4", "3", "FAILED_UNPAID"), strings.Replace(h.decide("r1-n4", "FAILED_UNPAID", "3"), "case-1", "case-2", 1))
	account("n4", "OWED100-,RETURNED100-,WITHDRAWN100-")
	// A second late payment adds to the debt that is still open. Once nothing is
	// open, a new debt is the claimant's.
	d.run(t, part("r0-n3", "2", "SUCCEEDED"))
	account("n3", "OWED20-,OWED60-")
	free := func(id, amount string) string {
		return walletAction("a3-"+id, id, "USDT", "RELEASE", amount) + postWallet("WALLET_HOLD_RELEASE", "a3-"+id, "end", "USDT", "D wallet:nobody "+amount, "C wallet:w2 "+amount) +
			"UPDATE wallet_hold_actions SET status='COMPLETED',settled=" + amount + ",journal_id=" + journalOf("WALLET_HOLD_RELEASE", "a3-"+id, "end") + " WHERE action_id='a3-" + id + "';"
	}
	d.run(t, free("n1", "40")+part("r1-n1", "4", "SUCCEEDED")+";"+walletStep("deposit", "n1", "AVAILABLE", "released=40,remaining=0"))
	account("n1", "OWED20-,WITHDRAWN20-,OWED20w2,OWED40w2")
	d.run(t, strings.Replace(h.decide("r1-n1", "SUCCEEDED", "3"), "case-1", "case-2", 1), strings.Replace(walletRepaid("k-n1", "r2-n1", "60", "60"), "'TRC20'", "'SOL'", 1))
	account("n1", "OWED20-,WITHDRAWN20-,OWED20w2,OWED40w2,RETURNED60w2")
}

// The first payment was called paid by mistake, and the second one came back.
// Taken for the debt before anybody decided, the customer's money would be lost.
func TestWalletReturnedUnderReview(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.cashflows(t)
	h := lateHold{d}
	d.sent(t, "W-x1")
	entry, posted := walletSettle("W-x1", "settle", "WALLET_WITHDRAW_SETTLE", "998", "2", "1000")
	d.run(t, walletFact("p-x1", "1", "998", "FAILED_UNPAID", "0", "998")+";"+h.end("p-x1", "FAILED_UNPAID"), walletPayout("p2-x1", "W-x1")+";"+walletSend("p2-x1"),
		walletFact("p2-x1", "1", "998", "SUCCEEDED", "998", "0")+";"+h.end("p2-x1", "SUCCEEDED"),
		entry+walletStep("withdrawal", "W-x1", "COMPLETED", "settled=998,charged_fee=2,remaining_frozen=0,completed_at=now()", "settled=998", "charged_fee=2", "journal_id="+posted),
		walletFact("p-x1", "2", "998", "SUCCEEDED", "998", "0"))
	h.hold(t, "h1", "w2", "USDT", "TRC20", "100")
	d.run(t, h.giveBack("a1-h1", "h1"), h.payout("r1-h1", "a1-h1")+";"+walletSend("r1-h1"), h.report("r1-h1", "1", "FAILED_UNPAID")+";"+h.end("r1-h1", "FAILED_UNPAID"),
		h.payout("r2-h1", "a1-h1")+";"+walletSend("r2-h1"), h.report("r2-h1", "1", "SUCCEEDED")+";"+h.end("r2-h1", "SUCCEEDED"), h.returned("a1-h1", "h1"), h.report("r1-h1", "2", "SUCCEEDED"))
	d.refuse(t, []refusal{
		{"returned payment covers a debt under review", "LP013 money is under review", walletRepaid("k1", "p2-x1", "998", "998")},
		{"returned hold covers a debt under review", "LP013 money is under review", walletRepaid("k2", "r2-h1", "100", "100")},
	})
	d.run(t, walletFact("p-x1", "3", "998", "FAILED_UNPAID", "0", "998"), h.decide("p-x1", "FAILED_UNPAID", "3"), h.report("r1-h1", "3", "FAILED_UNPAID"), h.decide("r1-h1", "FAILED_UNPAID", "3"),
		walletBounce("u1", "p2-x1", "'w1'", "wallet:w1:hold", "998", "0", "998")+walletStep("withdrawal", "W-x1", "COMPLETED", "returned=998,failure_reason='RETURNED_TO_SENDER'", "returned=998", "journal_id="+journalOf("WALLET_PAYOUT_BOUNCE", "u1", "bounce")),
		walletBounce("u2", "r2-h1", "'w2'", "wallet:w2:hold", "100", "0", "100"))
	expect(t, d.b, "(SELECT sum(remaining)=1098 FROM wallet_payout_bounces) AND (SELECT string_agg(payout_id||kind,',' ORDER BY overpayment_id)='p-x1OWED,r1-h1OWED,p-x1WITHDRAWN,r1-h1WITHDRAWN' FROM wallet_overpayments)")
}

// Two reports of the same money at once are owed once, and the request that
// comes with them waits.
func TestWalletOverpaymentRaces(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.cashflows(t)
	h := lateHold{d}
	report := func(payout, n string) string {
		return walletFact(payout, n, "998", "SUCCEEDED", "998", "0")
	}
	for _, id := range []string{"x1", "x2"} {
		d.sent(t, "W-"+id)
		d.run(t, walletFact("p-"+id, "1", "998", "FAILED_UNPAID", "0", "998")+";"+h.end("p-"+id, "FAILED_UNPAID"), walletPayout("p2-"+id, "W-"+id)+";"+walletSend("p2-"+id))
	}
	if _, err := d.queue(t, report("p2-x1", "1"), report("p-x1", "2")); err != nil {
		t.Fatal(err)
	}
	expect(t, d.b, "(SELECT array_agg(payout_id||kind||amount)=ARRAY['p-x1OWED998'] FROM wallet_overpayments)")
	d.run(t, h.decide("p-x1", "SUCCEEDED", "NULL"), walletRepaid("k1", "p-x1", "998", "998"), report("p2-x2", "1"))
	d.onlyOne(t, report("p-x2", "2"), strings.TrimSuffix(walletRequest("W-x9", "W-x9"), ";"), "LP013 recovered first")
	d.run(t, h.decide("p-x2", "SUCCEEDED", "NULL"))
	d.onlyOne(t, walletRepaid("k2", "p-x2", "600", "600"), walletRepaid("k3", "p2-x2", "600", "600"), "LP014 does not cover")
}
