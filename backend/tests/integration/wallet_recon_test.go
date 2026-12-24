//go:build integration

package integration

import (
	"strings"
	"testing"
	"time"
)

const reconMigration = "00043_wallet_recon"

func reconRun(day, check, version string) string {
	return "INSERT INTO wallet_recon_runs(entity_id,business_day,check_code,version,cut_at,started_by) VALUES('issuer','" + day + "','RECON-" + check + "'," + version + ",'2026-01-03','job-1');"
}

func reconEnd(day, check, version, set string) string {
	return "UPDATE wallet_recon_runs SET finished_at=now()," + set + " WHERE business_day='" + day + "' AND check_code='RECON-" + check + "' AND version=" + version + ";"
}

func snapshot(source, account, network, currency, posted, held, transit, reference, at string) string {
	return "INSERT INTO channel_balance_snapshots(entity_id,source,provider,provider_account,network,currency,posted,held,in_transit,source_reference,observed_at) VALUES('issuer','" + source +
		"','sim'," + account + "," + network + ",'" + currency + "'," + posted + "," + held + "," + transit + ",'" + reference + "'," + at + ");"
}

func openRecon(t *testing.T) *walletTables {
	t.Helper()
	d := openTables(t, convertMigration)
	d.reversible(t, reconMigration)
	d.names = append(d.names, "wallet_recon_runs", "channel_balance_snapshots", "channel_health")
	return d
}

func TestWalletReconTables(t *testing.T) {
	d := openRecon(t)
	const day = "2026-01-02"
	one := `[{"item":"a","outside":null}]`
	d.run(t, reconRun(day, "W1", "1"), reconRun(day, "W2", "1"), reconRun(day, "W3", "1"), reconRun(day, "W4", "1"), reconRun(day, "W5", "1"), reconRun("2026-01-01", "W1", "1"))
	counts := func(compared, differences, missing, findings string) string {
		return "compared=" + compared + ",differences=" + differences + ",missing=" + missing + ",findings='" + findings + "'"
	}
	d.refuse(t, []refusal{
		{"missing outside figure taken as equal", "23514 wallet_recon_result", reconEnd(day, "W1", "1", "result='MATCHED',"+counts("5", "0", "1", one))},
		{"missing outside figure taken as a difference", "23514 wallet_recon_result", reconEnd(day, "W1", "1", "result='DIFFERENT',"+counts("5", "1", "1", "[1,2]"))},
		{"difference taken as equal", "23514 wallet_recon_result", reconEnd(day, "W1", "1", "result='MATCHED',"+counts("5", "1", "0", one))},
		{"nothing compared taken as equal", "23514 wallet_recon_result", reconEnd(day, "W1", "1", "result='MATCHED',"+counts("0", "0", "0", "[]"))},
		{"nothing missing", "23514 wallet_recon_result", reconEnd(day, "W1", "1", "result='MISSING_EXTERNAL',"+counts("5", "0", "0", "[]"))},
		{"result without counts", "23514 wallet_recon_result", reconEnd(day, "W1", "1", "result='MATCHED',compared=5,differences=0,findings='[]'")},
		{"failure with a count", "23514 wallet_recon_result", reconEnd(day, "W1", "1", "result='FAILED',failure='timeout',compared=5")},
		{"failure without a reason", "23514 wallet_recon_failure", reconEnd(day, "W1", "1", "result='FAILED'")},
		{"reason without a failure", "23514 wallet_recon_failure", reconEnd(day, "W1", "1", "result='MATCHED',failure='late',"+counts("5", "0", "0", "[]"))},
		{"more differences than items", "23514 wallet_recon_findings", reconEnd(day, "W1", "1", "result='DIFFERENT',"+counts("1", "2", "0", "[1,2]"))},
		{"difference without its entry", "23514 wallet_recon_findings", reconEnd(day, "W1", "1", "result='DIFFERENT',"+counts("3", "2", "0", one))},
		{"missing figure without its entry", "23514 wallet_recon_findings", reconEnd(day, "W1", "1", "result='MISSING_EXTERNAL',"+counts("3", "1", "1", one))},
		{"end without a result", "23514 wallet_recon_ended", reconEnd(day, "W1", "1", "result='RUNNING'")},
		{"result without an end", "23514 wallet_recon_ended", "UPDATE wallet_recon_runs SET result='FAILED',failure='timeout' WHERE check_code='RECON-W2'"},
		{"count while it runs", "23514 wallet_recon_result", "UPDATE wallet_recon_runs SET missing=0 WHERE check_code='RECON-W2'"},
		{"result of another day", "LP003", "UPDATE wallet_recon_runs SET business_day='2026-01-05' WHERE check_code='RECON-W2'"},
		{"other cut", "LP003", "UPDATE wallet_recon_runs SET cut_at=now() WHERE check_code='RECON-W2'"},
		{"run erased", "LP003", "DELETE FROM wallet_recon_runs WHERE check_code='RECON-W2'"},
		{"second run at the same time", "23505 wallet_recon_one_running", reconRun(day, "W1", "2")},
		{"version skipped", "LP013", reconRun(day, "W6", "2")},
		{"unknown check", "23514 wallet_recon_runs_check_code", reconRun(day, "W8", "1")},
		{"institutional check", "23514 wallet_recon_runs_check_code", reconRun(day, "05", "1")},
		{"run that begins finished", "LP013", swapped(reconRun(day, "W6", "1"), "started_by)", "started_by,result,failure,finished_at)", "'job-1')", "'job-1','FAILED','timeout',now())")},
	})
	d.run(t,
		reconEnd(day, "W1", "1", "result='MISSING_EXTERNAL',"+counts("5", "0", "1", one)),
		reconEnd(day, "W2", "1", "result='DIFFERENT',"+counts("5", "1", "0", one)),
		reconEnd(day, "W3", "1", "result='MATCHED',"+counts("5", "0", "0", "[]")),
		reconEnd(day, "W4", "1", "result='NO_ITEMS',"+counts("0", "0", "0", "[]")),
		reconEnd(day, "W5", "1", "result='FAILED',failure='timeout'"),
	)
	d.refuse(t, []refusal{
		{"finished result changed", "LP013", reconEnd(day, "W1", "1", "result='MATCHED',"+counts("5", "0", "0", "[]"))},
		{"finished result opened again", "LP013", "UPDATE wallet_recon_runs SET result='RUNNING',compared=NULL,differences=NULL,missing=NULL,findings=NULL,finished_at=NULL WHERE check_code='RECON-W2'"},
		{"same version again", "LP013", reconRun(day, "W1", "1")},
	})
	d.run(t, reconRun(day, "W1", "2"), reconEnd(day, "W1", "2", "result='MATCHED',"+counts("6", "0", "0", "[]")))
	expect(t, d.b, `(SELECT array_agg(check_code||version||result ORDER BY business_day,check_code)=ARRAY['RECON-W11RUNNING','RECON-W12MATCHED','RECON-W21DIFFERENT','RECON-W31MATCHED','RECON-W41NO_ITEMS','RECON-W51FAILED'] FROM wallet_recon_current)
 AND (SELECT result='MISSING_EXTERNAL' AND finished_at>=started_at FROM wallet_recon_runs WHERE business_day='2026-01-02' AND check_code='RECON-W1' AND version=1)`)

	bank := snapshot("BANK", "'va-1'", "NULL", "USD", "100.25", "NULL", "0", "stmt-1", "now()-interval '2 hours'")
	d.run(t, bank,
		snapshot("BANK", "'va-1'", "NULL", "USD", "-3", "1", "NULL", "stmt-2", "now()-interval '1 hour'"),
		snapshot("BANK", "'va-1'", "NULL", "USD", "7", "NULL", "NULL", "stmt-0", "now()-interval '3 hours'"),
		snapshot("BANK", "'va-2'", "NULL", "USD", "8", "NULL", "NULL", "stmt-1", "now()"),
		snapshot("CUSTODY", "'vault-1'", "'TRC20'", "USDT", "50.000001", "NULL", "NULL", "resp-1", "'2026-01-02'"),
		snapshot("CUSTODY", "'vault-1'", "'TRC20'", "USDT", "51", "NULL", "NULL", "resp-2", "'2026-01-02'"),
		snapshot("CUSTODY", "'vault-1'", "'ERC20'", "USDT", "9", "NULL", "NULL", "resp-2", "'2026-01-02'"),
		snapshot("HOT_WALLET", "'hot-1'", "'ERC20'", "ETH", "0.5", "NULL", "NULL", "block-1", "'2026-01-02'"),
		snapshot("HOT_WALLET", "'hot-1'", "'TRC20'", "TRX", "0.5", "NULL", "NULL", "block-1", "'2026-01-02'"),
		snapshot("HOT_WALLET", "'hot-1'", "'SOL'", "SOL", "0.5", "NULL", "NULL", "block-1", "'2026-01-02'"),
	)
	expect(t, d.b, `(SELECT array_agg(trim_scale(posted)::text ORDER BY source,provider_account,network,currency)=ARRAY['-3','8','9','51','0.5','0.5','0.5'] FROM channel_balance_latest)
 AND (SELECT held IS NULL AND in_transit=0 FROM channel_balance_snapshots WHERE source_reference='stmt-1' AND provider_account='va-1')`)
	d.refuse(t, []refusal{
		{"same statement twice", "23505 channel_snapshot_once", bank},
		{"figure changed", "LP003", "UPDATE channel_balance_snapshots SET posted=1"},
		{"figure erased", "LP003", "DELETE FROM channel_balance_snapshots"},
		{"bank account on a network", "23514 channel_snapshot_place", snapshot("BANK", "'va-1'", "'SOL'", "USD", "1", "NULL", "NULL", "x", "now()")},
		{"tokens at the bank", "23514 channel_snapshot_place", snapshot("BANK", "'va-1'", "NULL", "USDT", "1", "NULL", "NULL", "x", "now()")},
		{"tokens on no network", "23514 channel_snapshot_place", snapshot("CUSTODY", "'vault-1'", "NULL", "USDT", "1", "NULL", "NULL", "x", "now()")},
		{"dollars in custody", "23514 channel_snapshot_place", snapshot("CUSTODY", "'vault-1'", "'SOL'", "USD", "1", "NULL", "NULL", "x", "now()")},
		{"fuel of another network", "23514 channel_snapshot_place", snapshot("HOT_WALLET", "'hot-1'", "'TRC20'", "ETH", "1", "NULL", "NULL", "x", "now()")},
		{"parts of a cent", "23514 channel_balance_snapshots_posted_amount", snapshot("BANK", "'va-1'", "NULL", "USD", "1.001", "NULL", "NULL", "x", "now()")},
		{"overdrawn vault", "23514 channel_balance_snapshots_posted_amount", snapshot("CUSTODY", "'vault-1'", "'SOL'", "USDT", "-1", "NULL", "NULL", "x", "now()")},
		{"figure without an amount", "23502", snapshot("BANK", "'va-1'", "NULL", "USD", "NULL", "NULL", "NULL", "x", "now()")},
		{"figure without a time", "23502", snapshot("BANK", "'va-1'", "NULL", "USD", "1", "NULL", "NULL", "x", "NULL")},
		{"figure from the future", "23514 channel_snapshot_time", snapshot("BANK", "'va-1'", "NULL", "USD", "1", "NULL", "NULL", "x", "now()+interval '6 minutes'")},
	})

	health := func(provider, channel, status, code string) string {
		return "INSERT INTO channel_health(entity_id,provider,channel,status,error_code,checked_at,last_success_at) VALUES('issuer','" + provider + "','" + channel + "','" + status + "'," + code + ",'2001-01-01','2001-01-01');"
	}
	d.run(t, health("sim", "BANK", "ONLINE", "NULL"), health("sim", "KYT", "DISCONNECTED", "'TIMEOUT'"))
	var success, checked time.Time
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT last_success_at FROM channel_health WHERE channel='BANK' AND last_success_at=checked_at AND checked_at>now()-interval '1 minute'").Scan(&success))
	expect(t, d.b, "(SELECT last_success_at IS NULL FROM channel_health WHERE channel='KYT')")
	d.run(t, "UPDATE channel_health SET status='DISCONNECTED',error_code='TIMEOUT',last_success_at=now() WHERE channel='BANK'")
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT checked_at FROM channel_health WHERE channel='BANK' AND last_success_at=$1", success).Scan(&checked))
	if !checked.After(success) {
		t.Fatal("the failed check left no time", checked, success)
	}
	d.run(t, "UPDATE channel_health SET status='ONLINE',error_code=NULL WHERE channel='BANK'")
	expect(t, d.b, "(SELECT last_success_at=checked_at AND checked_at>'"+checked.Format(time.RFC3339Nano)+"' FROM channel_health WHERE channel='BANK')")
	d.refuse(t, []refusal{
		{"trouble without a reason", "23514 channel_health_reason", "UPDATE channel_health SET status='DEGRADED' WHERE channel='BANK'"},
		{"reason without trouble", "23514 channel_health_reason", "UPDATE channel_health SET error_code='TIMEOUT' WHERE channel='BANK'"},
		{"report moved to another provider", "LP003", "UPDATE channel_health SET provider='other'"},
		{"report erased", "LP003", "DELETE FROM channel_health"},
		{"second report on a channel", "23505 channel_health_pkey", health("sim", "BANK", "ONLINE", "NULL")},
	})

	tables := []string{"wallet_recon_runs", "channel_balance_snapshots", "channel_health"}
	t.Run("malformed", func(t *testing.T) {
		d.malformed(t, "channel_balance_snapshots.posted channel_balance_snapshots.currency", tables...)
	})
	t.Run("downgrade", func(t *testing.T) { d.keeps(t, reconMigration, tables...) })
}

// Money on hold stays in the list until all of it is returned or released, and
// says what is under way.
func TestWalletHeldFunds(t *testing.T) {
	d := openRecon(t)
	d.cashflows(t)
	d.hold(t, "h1", "w1", "USD", "USD_ABA", "100")
	d.hold(t, "h2", "", "USDT", "SOL", "50")
	d.hold(t, "h3", "w2", "USDT", "TRC20", "100")
	d.hold(t, "h4", "w2", "USDT", "TRC20", "70")
	d.hold(t, "u1", "w2", "USDT", "TRC20", "30")
	d.sent(t, "x1")
	full, fullID := walletSettle("x1", "settle", "WALLET_WITHDRAW_SETTLE", "998", "2", "1000")
	d.run(t,
		walletAction("a2", "h1", "USD", "RELEASE", "100"), "UPDATE wallet_hold_actions SET status='CANCELLED' WHERE action_id='a2'",
		walletAction("a3", "h3", "USDT", "RETURN", "100")+walletStep("deposit", "h3", "RETURNING", ""),
		walletAction("a4", "h4", "USDT", "RELEASE", "70")+postWallet("WALLET_HOLD_RELEASE", "a4", "release", "USDT", "D wallet:w2:hold 70", "C wallet:w2 70")+
			"UPDATE wallet_hold_actions SET status='COMPLETED',settled=70,journal_id="+journalOf("WALLET_HOLD_RELEASE", "a4", "release")+" WHERE action_id='a4';"+walletStep("deposit", "h4", "AVAILABLE", "released=70,remaining=0"),
		walletFact("p-x1", "1", "998", "SUCCEEDED", "998", "0")+";UPDATE wallet_payouts SET status='SUCCEEDED' WHERE payout_id='p-x1'",
		full+walletStep("withdrawal", "x1", "COMPLETED", "settled=998,charged_fee=2,remaining_frozen=0,completed_at=now()", "settled=998", "charged_fee=2", "journal_id="+fullID),
		// The payment that came back carries the number of a deposit.
		strings.NewReplacer("'t-u1'", "'k-u1'", "'tx-u1'", "'tx-k1'").Replace(walletBounce("u1", "p-x1", "'w1'", "wallet:w1:hold", "500", "0", "500"))+
			walletStep("withdrawal", "x1", "COMPLETED", "returned=500,failure_reason='RETURNED_TO_SENDER'", "returned=500", "journal_id="+journalOf("WALLET_PAYOUT_BOUNCE", "u1", "bounce")),
		strings.Replace(walletAction("a5", "u1", "USDT", "RETURN", "500"), "deposit_id", "bounce_id", 1),
	)
	var list string
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT string_agg(concat_ws(' ',origin,origin_id,coalesce(wallet_account_id,'-'),trim_scale(remaining),currency,action_id,action_kind),',' ORDER BY origin,origin_id) FROM wallet_held_funds").Scan(&list))
	if list != "BOUNCE u1 w1 500 USDT a5 RETURN,DEPOSIT h1 w1 100 USD,DEPOSIT h2 - 50 USDT,DEPOSIT h3 w2 100 USDT a3 RETURN,DEPOSIT u1 w2 30 USDT" {
		t.Fatal(list)
	}
	bounceRelease := strings.Replace(walletAction("a6", "u1", "USDT", "RELEASE", "500"), "deposit_id", "bounce_id", 1)
	d.run(t, "UPDATE wallet_hold_actions SET status='CANCELLED' WHERE action_id='a5'", bounceRelease+postWallet("WALLET_HOLD_RELEASE", "a6", "release", "USDT", "D wallet:w1:hold 500", "C wallet:w1 500")+
		"UPDATE wallet_payout_bounces SET released=500,remaining=0 WHERE bounce_id='u1';UPDATE wallet_hold_actions SET status='COMPLETED',settled=500,journal_id="+journalOf("WALLET_HOLD_RELEASE", "a6", "release")+" WHERE action_id='a6'")
	expect(t, d.b, "(SELECT count(*)=4 AND bool_and(origin='DEPOSIT') FROM wallet_held_funds)")
}
