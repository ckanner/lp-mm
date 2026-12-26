//go:build integration

package integration

import (
	"strings"
	"testing"
)

// second has the other customer do what the first one would.
func second(sql string) string {
	return strings.NewReplacer("'wallet:w1", "'wallet:w2", "'w1'", "'w2'", "'b1'", "'b2'").Replace(sql)
}

// byItself is a request over 1000 USDT that nobody looks at.
func byItself(id string) string { return walletRequest(id, "client-"+id) + walletAuto(id) }

// quotas has 10000 USDT for each of both customers, and a verified target.
func (d *walletTables) quotas(t *testing.T) {
	t.Helper()
	d.cashflows(t)
	d.run(t, walletArrival("w2", "t20", "USDT", "TRC20", "tx20", "10000", "DEPOSIT")+walletDeposit("d20", "t20", "'w2'", "USDT", "TRC20", "10000"),
		walletStep("deposit", "d20", "KYT_PENDING", walletFinal("USDT")),
		postWallet("WALLET_DEPOSIT", "d20", "credit", "USDT", "D wallet:vault 10000", "C wallet:w2 10000")+walletStep("deposit", "d20", "AVAILABLE", "kyt_result='PASSED',journal_id="+journalOf("WALLET_DEPOSIT", "d20", "credit")),
		"UPDATE wallet_beneficiaries SET verified_at=now(),verified_by='reviewer' WHERE beneficiary_id='b2'")
	d.past(t, "UPDATE wallet_beneficiaries SET verified_at=now()-interval '25 hours' WHERE beneficiary_id='b2'")
}

// judges runs a whole transaction up to its last check, and takes it back.
func (d *walletTables) judges(t *testing.T, name, want, sql string) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		tx, err := d.a.Begin(t.Context())
		requireOK(t, err)
		_, err = tx.Exec(t.Context(), walletSQL(sql+";SET CONSTRAINTS ALL IMMEDIATE"))
		if want == "" && err != nil || want != "" && !refusedBy(err, want) {
			t.Errorf("want %q, got %v", want, err)
		}
		requireOK(t, tx.Rollback(t.Context()))
	})
}

// ended says when a withdrawal was paid out, whatever the clock says.
func ended(id, at string) string {
	return "UPDATE wallet_withdrawals SET status='COMPLETED',settled=998,charged_fee=2,remaining_frozen=0,created_at=" + at + ",completed_at=" + at + " WHERE withdrawal_id='" + id + "'"
}

// The tables hold every limit by themselves, whatever the program has added up.
func TestWithdrawLimits(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.quotas(t)
	// The first customer has 1000 out by itself and 1000 with a person, the second one 1000
	// by itself two hours ago. So 1000 more come to 3000 for the first and 2000 for the
	// second, and for everybody to 2000 within the hour and 3000 within the day.
	d.run(t, byItself("W-a1"), walletRequest("W-a2", "client-a2")+walletManual("W-a2"), second(byItself("W-b1")))
	d.past(t, ended("W-b1", "now()-interval '2 hours'"))
	one := byItself("W-n1")
	two := second(one)
	under := func(request, client, hour, day string) string {
		return "SELECT test_publish('limits-2','WITHDRAW_LIMITS','USDT'," + policyLimits("1000", client, hour, day, "24", "NULL") + ");" + strings.NewReplacer("1000,1)", "1000,2)", "'worker',1", "'worker',2").Replace(request)
	}
	const beyond = "LP013 limits of now"
	d.judges(t, "up to every limit", "", under(two, "2000", "2000", "3000"))
	d.judges(t, "beyond the day of the customer", beyond, under(two, "1999.999999", "2000", "3000"))
	d.judges(t, "beyond the hour of everybody", beyond, under(two, "2000", "1999.999999", "3000"))
	d.judges(t, "beyond the day of everybody", beyond, under(two, "2000", "2000", "2999.999999"))
	d.judges(t, "with what a person decides", "", under(one, "3000", "2000", "3000"))
	d.judges(t, "beyond the day with what a person decides", beyond, under(one, "2999.999999", "2000", "3000"))
	// Another organization has its own fees, limits and withdrawals.
	d.past(t, "INSERT INTO withdraw_fee_policies SELECT (jsonb_populate_record(f,'{\"entity_id\":\"other\",\"revision\":9,\"fixed_fee\":7}')).* FROM withdraw_fee_policies f WHERE f.rail='TRC20';"+
		"INSERT INTO withdraw_auto_policies SELECT (jsonb_populate_record(l,'{\"entity_id\":\"other\",\"version\":9}')).* FROM withdraw_auto_policies l;"+
		"INSERT INTO withdraw_quota_reservations SELECT (jsonb_populate_record(q,'{\"entity_id\":\"other\"}')).* FROM withdraw_quota_reservations q;"+
		"INSERT INTO wallet_withdrawals SELECT (jsonb_populate_record(w,'{\"entity_id\":\"other\"}')).* FROM wallet_withdrawals w")
	d.judges(t, "beside another organization", "", under(two, "2000", "2000", "3000"))
}

// Whatever ended a moment after the time began still counts, and what ended when it began
// does not. What has not ended counts for ever.
func TestWithdrawWindows(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.quotas(t)
	d.run(t, byItself("W-a1"), byItself("W-a2"), walletRequest("W-a3", "client-a3")+walletManual("W-a3"), second(byItself("W-b1")))
	used := func(name, account, judged, at, want string) {
		t.Helper()
		var got string
		requireOK(t, d.b.QueryRow(t.Context(), "SELECT concat_ws(' ',client_day,global_hour,global_day) FROM withdraw_used('issuer','"+account+"','USDT','"+judged+"',"+at+")").Scan(&got))
		if got != want {
			t.Errorf("%s: want %s, got %s", name, want, got)
		}
	}
	used("everything waits", "w1", "-", "now()", "3000 3000 3000")
	used("everything waits for a year", "w2", "-", "now()+interval '1 year'", "1000 3000 3000")
	used("without the one that is judged", "w1", "W-a3", "now()", "2000 3000 3000")
	const end = "'2026-01-02 03:04:05.678901+00'::timestamptz"
	d.past(t, ended("W-a1", end))
	for _, c := range []struct{ after, want string }{
		{"interval '1 hour'-interval '1 microsecond'", "3000 3000 3000"}, {"interval '1 hour'", "3000 2000 3000"},
		{"interval '24 hours'-interval '1 microsecond'", "3000 2000 3000"}, {"interval '24 hours'", "2000 2000 2000"},
	} {
		used("after "+c.after, "w1", "-", end+"+"+c.after, c.want)
	}
	// It was asked for long ago and is paid only now.
	d.past(t, "UPDATE wallet_withdrawals SET created_at=now()-interval '3 days',completed_at=now() WHERE withdrawal_id='W-a1';UPDATE withdraw_quota_reservations SET reserved_at=now()-interval '3 days' WHERE withdrawal_id='W-a1'")
	used("asked for long ago", "w1", "-", "now()", "3000 3000 3000")
	// What came back counts no more, unless a part of it was paid.
	back := postWallet("WALLET_WITHDRAW_RELEASE", "W-a2", "release", "USDT", "D wallet:w1:frozen 1000", "C wallet:w1 1000") + walletStep("withdrawal", "W-a2", "REJECTED_REFUNDED",
		"released=1000,remaining_frozen=0,failure_reason='COMPLIANCE_REJECTED',completed_at=now()", "released=1000", "journal_id="+journalOf("WALLET_WITHDRAW_RELEASE", "W-a2", "release"))
	d.refuse(t, []refusal{{"refunded with its share", "LP016 gives its share back", back}})
	d.run(t, back+walletShare("W-a2"))
	used("refused", "w1", "-", "now()", "2000 2000 2000")
	d.past(t, "UPDATE wallet_withdrawals SET status='FAILED_REFUNDED' WHERE withdrawal_id='W-a2'")
	used("failed", "w1", "-", "now()", "2000 2000 2000")
	d.past(t, "UPDATE wallet_withdrawals SET status='PARTIAL_REFUNDED',settled=600,charged_fee=1,released=399,failure_reason='NETWORK_REJECTED' WHERE withdrawal_id='W-a1'")
	used("paid in part", "w1", "-", "now()", "2000 2000 2000")
	// Money of another kind is limited by itself.
	d.past(t, "UPDATE wallet_withdrawals SET currency='USD' WHERE withdrawal_id IN ('W-a1','W-a3')")
	used("another currency", "w1", "-", "now()", "0 1000 1000")
}

// Only a target that somebody has verified, and long enough ago, is paid by itself.
func TestWithdrawTarget(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.quotas(t)
	const early = "LP013 not verified long enough"
	for _, c := range []struct{ name, at, want string }{
		{"verified by nobody", "NULL", early}, {"verified a moment too late", "now()-interval '23:59:50'", early}, {"verified a day ago", "now()-interval '24 hours'", ""},
	} {
		by := "'reviewer'"
		if c.at == "NULL" {
			by = "NULL"
		}
		d.past(t, "UPDATE wallet_beneficiaries SET verified_at="+c.at+",verified_by="+by+" WHERE beneficiary_id='b1'")
		d.judges(t, c.name, c.want, byItself("W-n1"))
	}
}

// Two customers want the last share for everybody. The second one waits and finds it gone,
// also when he has looked before.
func TestWithdrawLastShare(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.quotas(t)
	d.run(t, "SELECT test_publish('limits-2','WITHDRAW_LIMITS','USDT',"+policyLimits("1000", "1000", "1000", "1000", "24", "NULL")+")")
	now := strings.NewReplacer("1000,1)", "1000,2)", "'worker',1", "'worker',2")
	d.onlyOne(t, now.Replace(byItself("W-a1")), now.Replace(second(byItself("W-b1"))), "LP013 limits of now")
	expect(t, d.b, "(SELECT array_agg(withdrawal_id)=ARRAY['W-a1'] FROM wallet_withdrawals)")
	d.run(t, now.Replace(second(walletRequest("W-b1", "client-b1")+walletManual("W-b1"))))
}

// The steps of one request belong to one transaction, which goes by what is committed.
func TestWithdrawJudged(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.quotas(t)
	d.run(t, byItself("W-a1"))
	request := walletRequest("W-n1", "client-n1")
	unlocked := strings.TrimPrefix(request, quotaLock)
	old := "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ;"
	freeze := func(id, purpose string) string {
		return postWallet("WALLET_WITHDRAW_FREEZE", id, purpose, "USDT", "D wallet:w1 1000", "C wallet:w1:frozen 1000")
	}
	release := func(id, purpose string) string {
		return postWallet("WALLET_WITHDRAW_RELEASE", id, purpose, "USDT", "D wallet:w1:frozen 1000", "C wallet:w1 1000")
	}
	refused := func(id, purpose string) string {
		return release(id, purpose) + walletStep("withdrawal", id, "REJECTED_REFUNDED", "released=1000,remaining_frozen=0,failure_reason='REVIEW_REJECTED',completed_at=now()", "released=1000", "journal_id="+journalOf("WALLET_WITHDRAW_RELEASE", id, purpose))
	}
	named := func(sql string) string { return strings.ReplaceAll(sql, "'freeze'", "'again'") }
	twice := "reasons='{SINGLE_LIMIT,TARGET_UNVERIFIED,SINGLE_LIMIT}'"
	d.refuse(t, []refusal{
		{"nobody judges it", "LP016 judged by the transaction", request},
		{"its share under other limits", "LP016 under other limits", request + walletQuota + "'W-n1','w1','USDT',1000,1);SELECT test_publish('limits-2','WITHDRAW_LIMITS','USDT'," + policyLimits("1000", "20000", "20000", "50000", "24", "NULL") + ");" +
			walletStep("withdrawal", "W-n1", "PENDING_PAYOUT", "", "policy_version=2")},
		{"without the lock of the limits", "LP014 locked first", unlocked + walletAuto("W-n1")},
		{"with the lock shared", "LP014 locked first", strings.Replace(quotaLock, "true", "false", 1) + unlocked + walletAuto("W-n1")},
		{"with the lock of another currency", "LP014 locked first", strings.Replace(quotaLock, "'USDT'", "'USD'", 1) + unlocked + walletAuto("W-n1")},
		// Two numbers of 32 bits name another lock, though they read like one of 64.
		{"with a lock of two halves", "LP014 locked first", "SELECT pg_advisory_xact_lock((n>>32)::int,(n<<32>>32)::int) FROM wallet_policy_name('WITHDRAW_LIMITS','issuer','USDT') n;" + unlocked + walletAuto("W-n1")},
		{"requested by an old view", "LP014 committed now", old + request},
		{"judged by an old view", "LP014 committed now", old + "SELECT withdraw_limits_now('issuer','USDT')"},
		{"a reason given twice", "LP014 given once", request + walletStep("withdrawal", "W-n1", "PENDING_REVIEW", "", "policy_version=1", twice)},
		{"money frozen for nobody", "LP014 names this journal", freeze("W-n1", "freeze")},
		{"money frozen twice for one", "LP014 names this journal", freeze("W-a1", "again")},
		{"money frozen under another name", "LP014 names this journal", named(request) + walletManual("W-n1")},
		{"money given back for nobody", "LP014 names this journal", release("W-n1", "release")},
		{"money given back without a step", "LP014 names this journal", release("W-a1", "release")},
		{"money given back under another name", "LP014 names this journal", refused("W-a1", "again") + walletShare("W-a1")},
	})
	d.judges(t, "refused as it should be", "", refused("W-a1", "release")+walletShare("W-a1"))
	// Without any limits nothing is said about them, but what is known of the target is.
	d.past(t, "DELETE FROM withdraw_auto_policies")
	for _, reason := range []string{"SINGLE_LIMIT", "CLIENT_DAY_LIMIT", "GLOBAL_HOUR_LIMIT", "GLOBAL_DAY_LIMIT"} {
		d.judges(t, "no limits and "+reason, "23514 wallet_withdrawal_event_judged", request+walletStep("withdrawal", "W-n1", "PENDING_REVIEW", "", "reasons='{NO_LIMITS,GLOBAL_NOT_ASSESSED,"+reason+"}'"))
	}
	d.judges(t, "no limits and a target", "", request+walletStep("withdrawal", "W-n1", "PENDING_REVIEW", "", "reasons='{NO_LIMITS,GLOBAL_NOT_ASSESSED,TARGET_UNVERIFIED,TARGET_IS_OURS}'"))
}
