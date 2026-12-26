//go:build integration

package integration

import (
	"strings"
	"testing"
)

func dayCut(account, day, cut, at string) string {
	provider := "cobo"
	if account == "bank-1" {
		provider = "bank"
	}
	return "INSERT INTO channel_day_cuts(entity_id,environment,provider,provider_account,business_day,zone,cut_no,as_of,recorded_at) VALUES('issuer','SIMULATED','" + provider + "','" + account + "'," + day + ",test_zone()," + cut + "," + at + ",'2001-01-01');"
}

// One row for each balance that differs from the one before, and one head for each
// pool that says when it was last confirmed.
func TestChannelBalances(t *testing.T) {
	d := openRules(t)
	cut := func(account, no, ago string, pools ...string) string {
		return "SELECT test_cut('" + account + "'," + no + ",now()-interval '" + ago + "','[" + strings.Join(pools, ",") + "]')"
	}
	usd := func(rest string) string { return `{"currency":"USD",` + rest + "}" }
	hot := func(posted string) string {
		return `{"network":"TRC20","currency":"USDT","vault":"HOT","posted":` + posted + "}"
	}
	cold := `{"network":"TRC20","currency":"USDT","vault":"COLD","posted":50.000001}`
	d.run(t, cut("bank-1", "1", "4 hours", usd(`"posted":-3,"in_transit":0`)),
		cut("pool", "1", "4 hours", hot("50.000001"), cold, `{"network":"TRC20","currency":"USDT","vault":"UNKNOWN","posted":1}`, `{"network":"ERC20","currency":"USDT","vault":"HOT","posted":9}`, `{"network":"ERC20","currency":"ETH","vault":"HOT","posted":0.5}`, `{"network":"TRC20","currency":"TRX","vault":"HOT","posted":0}`),
		cut("pool-2", "1", "4 hours", hot("50.000001"), solPool+`,"posted":0.5}`))
	expect(t, d.b, "(SELECT bool_and(num_nonnulls(prior_cut_no,prior_posted)=0) AND count(*)=9 FROM channel_balance_current)")
	list := func(where string) string {
		return "(SELECT string_agg(concat_ws(' ',provider_account,vault,trim_scale(posted),coalesce(in_transit::text,'-'),cut_no,round(extract(epoch FROM confirmed_at-as_of)/3600),prior_cut_no,trim_scale(prior_posted)),',' ORDER BY provider_account,vault)='" + where + "' FROM channel_balance_current WHERE currency IN ('USD','USDT') AND network IS DISTINCT FROM 'ERC20')"
	}
	// The second answer changes nothing at the bank, a balance here, and leaves out two.
	d.run(t, cut("bank-1", "2", "3 hours", usd(`"posted":-3,"in_transit":0`)), cut("pool", "2", "3 hours", hot("51")))
	expect(t, d.b, list("bank-1 -3 0 2 3 1 -3,pool COLD 50.000001 - 1 4,pool HOT 51 - 2 3 1 50.000001,pool UNKNOWN 1 - 1 4,pool-2 HOT 50.000001 - 1 4")+" AND (SELECT count(*)=10 FROM channel_balance_snapshots)")
	// The balance comes back, which is a fact of its own. So is a source that stops to tell a part of it.
	d.run(t, cut("pool", "4", "2 hours", hot("50.000001")), cut("bank-1", "3", "2 hours", usd(`"posted":-3`)))
	expect(t, d.b, list("bank-1 -3 - 3 2 2 -3,pool COLD 50.000001 - 1 4,pool HOT 50.000001 - 4 2 2 51,pool UNKNOWN 1 - 1 4,pool-2 HOT 50.000001 - 1 4")+" AND (SELECT count(*)=12 FROM channel_balance_snapshots)")

	snapshot := func(source, account, network, currency, vault, posted, cut, at string) string {
		provider := map[bool]string{true: "bank", false: "cobo"}[strings.HasPrefix(account, "bank")]
		return "INSERT INTO channel_balance_snapshots(entity_id,source,environment,provider,provider_account,network,currency,vault,posted,cut_no,source_reference,observed_at) VALUES('issuer','" + source + "','SIMULATED','" + provider + "','" + account + "'," +
			network + ",'" + currency + "'," + vault + "," + posted + "," + cut + ",'resp'," + at + ");"
	}
	head := func(set string) string {
		return "UPDATE channel_balance_heads SET " + set + " WHERE provider_account='pool' AND network='TRC20' AND currency='USDT' AND vault='HOT'"
	}
	d.refuse(t, []refusal{
		{"balance that did not change", "LP013 has not changed", snapshot("CUSTODY", "pool", "'TRC20'", "USDT", "'HOT'", "50.000001", "5", "now()")},
		{"balance without its head", "LP016 needs its head", snapshot("CUSTODY", "pool", "'TRC20'", "USDT", "'HOT'", "7", "5", "now()")},
		{"figure changed", "LP003", "UPDATE channel_balance_snapshots SET posted=1"},
		{"figure erased", "LP003", "DELETE FROM channel_balance_snapshots"},
		{"account that nobody registered", "23503 channel_snapshot_account", snapshot("BANK", "bank-9", "NULL", "USD", "NULL", "1", "5", "now()")},
		{"bank account on a network", "23514 channel_snapshot_place", snapshot("BANK", "bank-1", "'SOL'", "USD", "NULL", "1", "5", "now()")},
		{"bank account in a vault", "23514 channel_snapshot_place", snapshot("BANK", "bank-1", "NULL", "USD", "'HOT'", "1", "5", "now()")},
		{"tokens at the bank", "23514 channel_snapshot_place", snapshot("BANK", "bank-1", "NULL", "USDT", "NULL", "1", "5", "now()")},
		{"tokens on no network", "23514 channel_snapshot_place", snapshot("CUSTODY", "pool", "NULL", "USDT", "'HOT'", "1", "5", "now()")},
		{"tokens in no vault", "23514 channel_snapshot_place", snapshot("CUSTODY", "pool", "'SOL'", "USDT", "NULL", "1", "5", "now()")},
		{"dollars in custody", "23514 channel_snapshot_place", snapshot("CUSTODY", "pool", "'SOL'", "USD", "'HOT'", "1", "5", "now()")},
		{"fuel of another network", "23514 channel_snapshot_place", snapshot("CUSTODY", "pool", "'TRC20'", "ETH", "'HOT'", "1", "5", "now()")},
		{"parts of a cent", "23514 channel_balance_snapshots_posted_amount", snapshot("BANK", "bank-1", "NULL", "USD", "NULL", "1.001", "5", "now()")},
		{"overdrawn vault", "23514 channel_balance_snapshots_posted_amount", snapshot("CUSTODY", "pool", "'SOL'", "USDT", "'HOT'", "-1", "5", "now()")},
		{"figure without an amount", "23502", snapshot("BANK", "bank-1", "NULL", "USD", "NULL", "NULL", "5", "now()")},
		{"figure without a time", "23502", snapshot("BANK", "bank-1", "NULL", "USD", "NULL", "1", "5", "NULL")},
		{"figure from the future", "23514 channel_snapshot_time", snapshot("BANK", "bank-1", "NULL", "USD", "NULL", "1", "5", "now()+interval '6 minutes'")},
		{"cut read twice", "LP013 a later cut", head("cut_no=4,as_of=now()")},
		{"cut before that one", "LP013 a later cut", head("cut_no=3,as_of=now()")},
		{"later cut of an earlier time", "LP013 a later cut", head("cut_no=5,as_of=now()-interval '3 hours'")},
		{"head from the future", "23514 channel_balance_head_time", head("cut_no=5,as_of=now()+interval '6 minutes'")},
		{"head on another pool", "LP014 another pool", head("cut_no=5,snapshot_id=(SELECT snapshot_id FROM channel_balance_heads WHERE vault='UNKNOWN')")},
		{"earlier balance again", "LP014 another cut", head("cut_no=5,snapshot_id=(SELECT snapshot_id FROM channel_balance_snapshots WHERE posted=51)")},
		{"second head", "23505 channel_balance_head_pool", snapshot("BANK", "bank-1", "NULL", "USD", "NULL", "1", "5", "now()") + "INSERT INTO channel_balance_heads(entity_id,environment,provider,provider_account,currency,snapshot_id,cut_no,as_of) SELECT entity_id,environment,provider,provider_account,currency,snapshot_id,cut_no,observed_at FROM channel_balance_snapshots WHERE posted=1 AND source='BANK'"},
		{"head moved to another vault", "LP003", head("cut_no=5,vault='COLD'")},
		{"head erased", "LP003", "DELETE FROM channel_balance_heads"},
	})
	d.run(t, head("cut_no=5,prior_snapshot_id=NULL,prior_cut_no=1,prior_as_of='2026-01-02',confirmed_at='2001-01-01'"))
	expect(t, d.b, "(SELECT prior_cut_no=4 AND prior_posted=50.000001 AND confirmed_at>now()-interval '1 minute' FROM channel_balance_current WHERE cut_no=5)")
}

// The first complete cut after the end of a day belongs to it, and stays that one.
func TestChannelDayCut(t *testing.T) {
	d := openRules(t)
	read := func(cut, at string, posted ...string) string {
		pools := make([]string, len(posted))
		for i, p := range posted {
			pools[i] = `{"network":"TRC20","currency":"USDT","vault":"` + []string{"HOT", "COLD"}[i] + `","posted":` + p + "}"
		}
		return "SELECT test_cut('pool'," + cut + "," + at + ",'[" + strings.Join(pools, ",") + "]');"
	}
	const day, before, early, first, second = "test_day()", "test_end()-interval '25 hours'", "test_end()-interval '1 microsecond'", "test_end()", "test_end()+interval '1 hour'"
	d.run(t, read("1", before, "7", "8"))
	d.refuse(t, []refusal{
		{"day of another zone", "LP014 time zone in force", read("2", first, "7") + strings.Replace(dayCut("pool", day, "2", first), "test_zone()", "'Asia/Hong_Kong'", 1)},
		{"day before any limits", "LP014 time zone in force", history("DELETE FROM wallet_recon_policies") + ";" + read("2", first, "7") + dayCut("pool", day, "2", first)},
		{"day that was not over", "23514 channel_day_cut_after", read("2", early, "7") + dayCut("pool", day, "2", early)},
		{"cut that was not read", "LP014 not the current cut", read("2", first, "7") + dayCut("pool", day, "3", first)},
		{"cut of an account without balances", "LP014 not the current cut", dayCut("pool-2", day, "1", first)},
		{"cut at another time", "LP014 not the current cut", read("2", first, "7") + dayCut("pool", day, "2", second)},
	})
	// One pool was left out of the answer. The day before had no cut of its own either.
	d.run(t, read("2", first, "9")+dayCut("pool", day, "2", first)+dayCut("pool", day+"-1", "2", first), read("3", second, "10", "11"))
	expect(t, d.b, `(SELECT string_agg(concat_ws(' ',test_day()-business_day,vault,posted,cut_no,prior_cut_no,prior_posted),',' ORDER BY business_day DESC)='0 HOT 9 2 1 7,1 HOT 9 2 1 7' FROM channel_balance_closing WHERE as_of=test_end() AND zone=test_zone())
 AND (SELECT string_agg(posted::text,',' ORDER BY posted)='10,11' FROM channel_balance_current)`)
	d.refuse(t, []refusal{
		{"day ended by a later cut", "LP013 an earlier cut", dayCut("pool", day+"-2", "3", second)},
		{"day ended by a cut that is over", "LP014 not the current cut", dayCut("pool", day+"-2", "2", first)},
		{"second end of a day", "23505 channel_day_cuts_pkey", "ALTER TABLE channel_day_cuts DISABLE TRIGGER channel_day_cuts_first;" + dayCut("pool", day, "3", second)},
		{"end of a day changed", "LP003", "UPDATE channel_day_cuts SET cut_no=3"},
		{"end of a day erased", "LP003", "DELETE FROM channel_day_cuts"},
		{"pool added to a day", "LP003 only the change", "INSERT INTO channel_day_cut_pools SELECT (jsonb_populate_record(p,'{\"vault\":\"COLD\"}')).* FROM channel_day_cut_pools p"},
		{"pool of a day changed", "LP003", "UPDATE channel_day_cut_pools SET prior_cut_no=NULL"},
	})
	// The first cut has only one pool and the second only the other.
	one := func(cut, at, vault string) string {
		return "SELECT test_cut('pool-2'," + cut + "," + at + `,'[{"network":"TRC20","currency":"USDT","vault":"` + vault + `","posted":1}]');`
	}
	d.run(t, one("1", before, "HOT")+one("2", first, "COLD"), one("3", second, "HOT"))
	d.refuse(t, []refusal{
		{"day ended by a cut of another pool", "LP013 an earlier cut", dayCut("pool-2", day, "3", second)},
		{"cut that is over for one pool", "LP014 not the current cut", dayCut("pool-2", day, "2", first)},
	})
}
