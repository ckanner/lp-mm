//go:build integration

package integration

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const reconMigration = "00043_wallet_recon"

var (
	reconTables   = []string{"wallet_recon_policies", "wallet_recon_runs", "wallet_recon_items", "wallet_recon_debts", "wallet_recon_heads", "wallet_recon_notes"}
	channelTables = []string{"channel_balance_snapshots", "channel_balance_heads", "channel_day_cuts", "channel_day_cut_pools", "channel_health"}
)

// A round as its job will write it: the results, all rows below them, then the heads.
// Whatever a case names replaces the right value, and the coverage repeats each pool
// and counts each currency unless a case does it by hand. ZONE has a midnight long ago and
// another one far ahead, whenever the test runs.
const reconFunctions = `CREATE FUNCTION test_today() RETURNS date LANGUAGE sql AS $$SELECT (now() AT TIME ZONE 'ZONE')::date$$;
CREATE FUNCTION test_zone() RETURNS text LANGUAGE sql AS $$SELECT 'ZONE'$$;
CREATE FUNCTION test_day() RETURNS date LANGUAGE sql AS $$SELECT test_today()-1$$;
CREATE FUNCTION test_end() RETURNS timestamptz LANGUAGE sql AS $$SELECT wallet_day_end(test_day(),'ZONE')$$;
CREATE OR REPLACE FUNCTION test_version(kind text,item text) RETURNS bigint LANGUAGE sql AS $$
 SELECT coalesce(max(version),0) FROM wallet_recon_policies WHERE kind='RECON_LIMITS' AND scope=item$$;
CREATE FUNCTION test_policy_recon(want jsonb) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 number text:='recon-'||((SELECT count(*) FROM wallet_policy_proposals)+1);
 row wallet_recon_policies:=jsonb_populate_record(NULL::wallet_recon_policies,jsonb_build_object('entity_id','issuer','scope','WALLET','version',test_version('RECON_LIMITS','WALLET')+1,'zone','ZONE',
  'proposal_id',number,'requested_by','admin','approved_by','lead','created_at','2001-01-01')||want);
BEGIN
 PERFORM test_propose('admin',number,'RECON_LIMITS','WALLET',wallet_policy_content(to_jsonb(row),'version','{scope}')||coalesce(want->'said','{}'),
  CASE current_setting('session_replication_role') WHEN 'replica' THEN '2001-01-02'-clock_timestamp() ELSE '1 day' END);
 PERFORM test_decide('lead',number);
 INSERT INTO wallet_recon_policies SELECT row.*;
 IF current_setting('session_replication_role')='replica' THEN
  UPDATE wallet_policy_proposals SET status='PUBLISHED',published_version=row.version WHERE proposal_id=number;
 END IF;
END$$;
CREATE FUNCTION test_cut(account text,cut bigint,at timestamptz,pools jsonb) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 p record;
 who text:=CASE account WHEN 'bank-1' THEN 'bank' ELSE 'cobo' END;
 found_ bigint;
BEGIN
 FOR p IN SELECT * FROM jsonb_to_recordset(pools) AS x(network text,currency text,vault text,posted numeric,held numeric,in_transit numeric) LOOP
  SELECT snapshot_id INTO found_ FROM channel_balance_current c WHERE (c.provider_account,c.network,c.currency,c.vault,c.posted,c.held,c.in_transit) IS NOT DISTINCT FROM (account,p.network,p.currency,p.vault,p.posted,p.held,p.in_transit);
  IF found_ IS NULL THEN
   INSERT INTO channel_balance_snapshots(entity_id,source,environment,provider,provider_account,network,currency,vault,posted,held,in_transit,cut_no,source_reference,observed_at)
    VALUES('issuer',CASE who WHEN 'bank' THEN 'BANK' ELSE 'CUSTODY' END,'SIMULATED',who,account,p.network,p.currency,p.vault,p.posted,p.held,p.in_transit,cut,'resp-'||cut,at) RETURNING snapshot_id INTO found_;
  END IF;
  UPDATE channel_balance_heads c SET snapshot_id=found_,cut_no=cut,as_of=at WHERE (c.provider_account,c.network,c.currency,c.vault) IS NOT DISTINCT FROM (account,p.network,p.currency,p.vault);
  IF NOT FOUND THEN
   INSERT INTO channel_balance_heads(entity_id,environment,provider,provider_account,network,currency,vault,snapshot_id,cut_no,as_of) VALUES('issuer','SIMULATED',who,account,p.network,p.currency,p.vault,found_,cut,at);
  END IF;
 END LOOP;
END$$;
CREATE FUNCTION test_result(day date,chk text,want jsonb) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 run jsonb:=coalesce(want->'run','{}');
 stage text:=coalesce(run->>'phase','INTRADAY');
 ver bigint:=coalesce((run->>'version')::bigint,(SELECT coalesce(max(version),0)+1 FROM wallet_recon_runs WHERE business_day=day AND check_code=chk));
 rows_ jsonb:='[]';
 debts_ jsonb:=coalesce(want->'debts','[]');
 i jsonb;
 n integer:=0;
 out_ wallet_recon_runs;
BEGIN
 FOR i IN SELECT * FROM jsonb_array_elements(coalesce(want->'items','[]')) LOOP
  n:=n+1;
  IF i ? 'provider' THEN
   i:=coalesce((SELECT CASE WHEN i->>'reason'='NOT_LISTED' THEN '{}' ELSE jsonb_build_object('snapshot_id',b.snapshot_id,'cut_no',b.cut_no,'as_of',b.as_of)||CASE WHEN i->>'level'='LINE' THEN '{}' ELSE jsonb_build_object('held',b.held,'in_transit',b.in_transit) END END FROM (
     SELECT provider,provider_account,network,currency,vault,snapshot_id,cut_no,as_of,held,in_transit FROM channel_balance_current WHERE stage='INTRADAY' OR i ? 'now'
     UNION ALL SELECT provider,provider_account,network,currency,vault,snapshot_id,cut_no,as_of,held,in_transit FROM channel_balance_closing WHERE stage='CLOSING' AND business_day=day AND NOT i ? 'now') b
    WHERE (b.provider,b.provider_account,b.network,b.currency,b.vault) IS NOT DISTINCT FROM (i->>'provider',i->>'provider_account',i->>'network',i->>'currency',i->>'vault')),'{}')||'{"environment":"SIMULATED"}'||i;
  END IF;
  rows_:=rows_||(jsonb_build_object('entity_id','issuer','business_day',day,'check_code',chk,'version',ver,'item_no',n,'level','ACCOUNT','state','MATCHED','difference',(i->>'outside')::numeric-(i->>'book')::numeric)||i);
 END LOOP;
 run:=CASE WHEN run->>'result'='FAILED' THEN '{}' ELSE (SELECT jsonb_build_object('compared',count(*) FILTER (WHERE x->>'state'<>'MISSING' AND x->>'level'<>'LINE'),'differences',count(*) FILTER (WHERE x->>'state'='DIFFERENT' AND x->>'reason' IS NOT NULL),
   'missing',count(*) FILTER (WHERE x->>'state'='MISSING'),'unbooked',count(*) FILTER (WHERE x->>'state'='UNBOOKED' AND x->>'reason' IS NOT NULL),'items',count(*),'debts',jsonb_array_length(debts_)) FROM jsonb_array_elements(rows_) x) END||run;
 run:=jsonb_build_object('entity_id','issuer','business_day',day,'check_code',chk,'version',ver,'phase',stage,'environment','SIMULATED','zone','ZONE','cut_at',now(),'policy_version',(SELECT max(version) FROM wallet_recon_policies),
  'result',CASE WHEN (run->>'missing')::int>0 THEN 'MISSING_EXTERNAL' WHEN (run->>'differences')::int>0 THEN 'DIFFERENT' WHEN (run->>'unbooked')::int>0 THEN 'UNBOOKED' WHEN (run->>'compared')::int>0 THEN 'MATCHED' ELSE 'NO_ITEMS' END,
  'started_by','job-1','finished_at','2001-01-01')||run;
 run:=jsonb_build_object('digest',encode(sha256(convert_to(concat(run->>'result',run->>'failure',run->>'policy_version',want->>'items',want->>'debts',want->>'mark'),'UTF8')),'hex'))||run;
 out_:=jsonb_populate_record(NULL::wallet_recon_runs,run);
 IF NOT coalesce(want->'run' ? 'digest',false) AND EXISTS (SELECT FROM wallet_recon_heads h WHERE (h.business_day,h.check_code,h.phase,h.digest)=(day,chk,stage,out_.digest)) THEN
  UPDATE wallet_recon_heads h SET confirmed_at='2001-01-01' WHERE (h.business_day,h.check_code,h.phase)=(day,chk,stage);
  RETURN;
 END IF;
 IF NOT want ? 'headonly' THEN
  INSERT INTO wallet_recon_runs SELECT out_.*;
  INSERT INTO wallet_recon_items SELECT * FROM jsonb_populate_recordset(NULL::wallet_recon_items,rows_);
  INSERT INTO wallet_recon_debts SELECT r.* FROM jsonb_array_elements(debts_) x,jsonb_populate_record(NULL::wallet_recon_debts,jsonb_build_object('entity_id','issuer','business_day',day,'check_code',chk,'version',ver,'booked',true)||x) r;
 END IF;
 IF NOT want ? 'headless' THEN
  INSERT INTO wallet_recon_heads(entity_id,business_day,check_code,phase,version,digest,as_of) VALUES('issuer',day,chk,out_.phase,out_.version,out_.digest,'2001-01-01')
   ON CONFLICT (entity_id,business_day,check_code,phase) DO UPDATE SET version=excluded.version,digest=excluded.digest,confirmed_at='2001-01-01';
 END IF;
END$$;
CREATE FUNCTION test_cover(cover jsonb,bank jsonb,custody jsonb) RETURNS jsonb LANGUAGE sql AS $$
 WITH pools AS (SELECT i,coalesce(i->>'state','MATCHED') AS state,coalesce(i->>'level','ACCOUNT')='ACCOUNT' AS pool FROM (VALUES (bank),(custody)) w(want),jsonb_array_elements(want->'items') i)
 SELECT cover||jsonb_build_object('items',coalesce(cover->'items','[]')||coalesce((
  SELECT jsonb_agg(i||'{"level":"INDICATOR","kind":"EXISTENCE"}'||CASE WHEN state='MATCHED' THEN '{}' ELSE jsonb_build_object('reason',coalesce(i->>'reason','POOL_RESULT')) END) FROM pools WHERE pool AND NOT cover ? 'manual'),'[]')||coalesce((
  SELECT jsonb_agg(jsonb_build_object('level','INDICATOR','kind','EXISTENCE','subject',chk,'state','MISSING','reason','POOL_RESULT')) FROM (VALUES (bank,'RECON-W1'),(custody,'RECON-W2')) w(want,chk) WHERE want->'run'->>'result'='FAILED' AND NOT cover ? 'manual'),'[]')||coalesce((
  SELECT jsonb_agg('{"level":"INDICATOR","kind":"COVERAGE","book":0}'||jsonb_build_object('currency',currency)||CASE WHEN barred THEN '{"state":"MISSING","reason":"POOL_RESULT"}' ELSE jsonb_build_object('outside',assets) END ORDER BY currency)
  FROM (SELECT i->>'currency' AS currency,bool_or(pool AND state IN ('MISSING','DIFFERENT')) AS barred,sum((i->>'book')::numeric) AS assets FROM pools WHERE pool OR i->>'reason'='NEXT_DAY' GROUP BY 1) p
  WHERE NOT cover ? 'bare' AND NOT EXISTS (SELECT FROM jsonb_array_elements(cover->'items') c WHERE c->>'kind'='COVERAGE' AND c->>'currency'=currency)),'[]'))$$;
CREATE FUNCTION test_round(day date,bank jsonb,custody jsonb,cover jsonb) RETURNS void LANGUAGE sql AS $$
 SELECT test_result(day,'RECON-W1',bank) WHERE bank IS NOT NULL;
 SELECT test_result(day,'RECON-W2',custody) WHERE custody IS NOT NULL;
 SELECT test_result(day,'RECON-W3',test_cover(cover,bank,custody)) WHERE cover IS NOT NULL$$;
CREATE FUNCTION test_confirm(day date,stage text) RETURNS void LANGUAGE sql AS $$
 UPDATE wallet_recon_heads SET confirmed_at='2001-01-01' WHERE business_day=day AND phase=stage$$;`

const (
	oneSnapshot = "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ;"
	bankPool    = `"provider":"bank","provider_account":"bank-1","currency":"USD"`
	hotPool     = `"provider":"cobo","provider_account":"pool","network":"TRC20","currency":"USDT","vault":"HOT"`
	bankEqual   = "{" + bankPool + `,"book":100.25,"outside":100.25}`
	hotEqual    = "{" + hotPool + `,"book":50,"outside":50}`
	solPool     = `{"network":"SOL","currency":"SOL","vault":"COLD"`
	usdTrial    = `{"level":"INDICATOR","kind":"TRIAL","currency":"USD","book":0,"outside":0}`
	usdCovered  = `{"level":"INDICATOR","kind":"COVERAGE","currency":"USD","book":90,"outside":100.25}`
)

// found is one result with these items. more goes beside them.
func found(more string, items ...string) string {
	return "{" + more + `"items":[` + strings.Join(items, ",") + "]}"
}

var (
	bankFine  = found("", bankEqual)
	hotFine   = found("", hotEqual)
	coverFine = found("", usdTrial, usdCovered)
)

func reconRound(day, bank, custody, cover string) string {
	sql := oneSnapshot + "SELECT test_round(" + day + ",'" + bank + "','" + custody + "','" + cover + "')"
	return strings.ReplaceAll(sql, "''", "NULL")
}

// closing says the same of the end of the day.
func closing(result string) string {
	return `{"run":{"phase":"CLOSING"},` + result[1:]
}

func reconZone() string {
	switch west := min(time.Now().UTC().Hour()-10, 12); {
	case west > 0:
		return fmt.Sprintf("Etc/GMT+%d", west)
	case west < 0:
		return fmt.Sprintf("Etc/GMT%d", west)
	default:
		return "UTC"
	}
}

func openRecon(t *testing.T) *walletTables {
	t.Helper()
	d := openTables(t, convertMigration)
	d.reversible(t, reconMigration)
	d.names = append(append(append(d.names, reconTables...), channelTables...), "wallet_recon_journals")
	return d
}

const hourOld = `SELECT test_cut('bank-1',1,now()-interval '1 hour','[{"currency":"USD","posted":100.25,"held":1}]'),test_cut('pool',1,now()-interval '1 hour','[{"network":"TRC20","currency":"USDT","vault":"HOT","posted":50}]')`

// dayBefore makes yesterday's results of those of today.
const dayBefore = `UPDATE wallet_recon_runs SET business_day=business_day-1,cut_at=(cut_at AT TIME ZONE zone-interval '1 day') AT TIME ZONE zone;
UPDATE wallet_recon_items SET business_day=business_day-1;UPDATE wallet_recon_heads SET business_day=business_day-1;`

// openRound has two pools with a balance of an hour ago, and limits that allow it.
func openRound(t *testing.T) *walletTables {
	t.Helper()
	d := openRules(t)
	d.run(t, hourOld)
	return d
}

// openRules has accounts and limits from long ago, and no balance yet.
func openRules(t *testing.T) *walletTables {
	t.Helper()
	return openZone(t, reconZone())
}

func openZone(t *testing.T, zone string) *walletTables {
	t.Helper()
	d := openRecon(t)
	_, err := d.a.Exec(t.Context(), policyPeople+strings.ReplaceAll(reconFunctions, "'ZONE'", "'"+zone+"'"))
	requireOK(t, err)
	d.run(t, channelAccounts)
	d.past(t, `SELECT test_policy_recon('{"window_seconds":72000,"statement_seconds":43200}')`)
	return d
}

// amid is one round in a transaction that has just seen something else happen.
func amid(before, round string) string {
	return oneSnapshot + before + ";" + strings.TrimPrefix(round, oneSnapshot)
}

// history changes what cannot be changed.
func history(sql string) string {
	return "SET LOCAL session_replication_role=replica;" + sql + ";SET LOCAL session_replication_role=origin"
}

func TestWalletReconTables(t *testing.T) {
	d := openRound(t)
	const today, limits = "test_today()", "SELECT test_policy_recon('{SET}')"
	policy := func(set string) string { return strings.Replace(limits, "{SET}", "{"+set+"}", 1) }
	d.run(t, policy(`"kyt_pending_seconds":60,"health_seconds":60`))
	d.refuse(t, []refusal{
		{"nobody else approved", "23514 wallet_recon_policy_two_people", policy(`"approved_by":"admin"`)},
		{"approved by somebody else", "LP013 nobody has approved this version of wallet_recon_policies", policy(`"approved_by":"other"`)},
		{"limits that nobody has decided", "LP013 nobody has approved this version of wallet_recon_policies", "SELECT test_propose('admin','open','RECON_LIMITS','WALLET','{\"zone\":\"UTC\"}');INSERT INTO wallet_recon_policies(entity_id,version,zone,proposal_id,requested_by,approved_by) VALUES('issuer',3,'UTC','open','admin','lead')"},
		{"limits without a proposal", "23503 wallet_recon_policies_entity_id_proposal_id_fkey", policy(`"proposal_id":"none"`)},
		{"other limits than proposed", "LP013 this is not what was proposed", policy(`"said":{"health_seconds":"1"}`)},
		{"limits without their lock", "P0001 has its lock", policy("") + ";DO $a$ BEGIN IF EXISTS (SELECT FROM pg_locks WHERE pid=pg_backend_pid() AND locktype='advisory' AND granted AND mode='ExclusiveLock' AND (classid::bigint<<32|objid::bigint)=hashtextextended('recon/limits/issuer',0)) THEN RAISE EXCEPTION 'has its lock'; END IF; END $a$"},
		{"limits skipped a version", "LP013", policy(`"version":9`)},
		{"limits changed", "LP003", "UPDATE wallet_recon_policies SET statement_seconds=1"},
		{"window of two days", "23514 wallet_recon_policies_window_seconds_check", policy(`"window_seconds":82801`)},
		{"zone of nowhere", "LP014 time zone", policy(`"zone":"Mars/Base"`)},
		// Every build of the zone data has this name. Debian leaves out the old ones, such as GMT0.
		{"zone by an abbreviation", "23514 wallet_recon_policies_zone_check", policy(`"zone":"GMT"`)},
		{"second series", "23514 wallet_recon_policies_scope_check", policy(`"scope":"OTHER"`)},
		{"no limit for old balances", "LP014 too old", reconRound(today, bankFine, hotFine, coverFine)},
	})
	d.run(t, policy(`"window_seconds":72000,"statement_seconds":43200,"kyt_pending_seconds":60,"payout_listed_seconds":60`))

	fault := func(run string, items ...string) string {
		return reconRound(today, found(`"run":{`+run+"},", items...), hotFine, coverFine)
	}
	unlisted := "{" + bankPool + `,"book":100.25,"state":"MISSING","reason":"NOT_LISTED"}`
	gap := "{" + bankPool + `,"book":99,"outside":100.25,"state":"DIFFERENT","reason":"BALANCE_GAP"}`
	waiting := "{" + bankPool + `,"book":99.25,"outside":100.25,"state":"UNBOOKED"}`
	line := `{"level":"LINE",` + bankPool + `,"kind":"DEPOSIT","subject":"d1","book":0,"outside":1,"state":"UNBOOKED","reason":"KYT_PENDING"}`
	t.Run("results", func(t *testing.T) {
		d.refuse(t, []refusal{
			{"missing taken as equal", "23514 wallet_recon_result", fault(`"result":"MATCHED"`, unlisted)},
			{"missing taken as a difference", "23514 wallet_recon_result", fault(`"result":"DIFFERENT"`, unlisted, gap)},
			{"difference taken as equal", "23514 wallet_recon_result", fault(`"result":"MATCHED"`, gap)},
			{"difference taken as waiting", "23514 wallet_recon_result", fault(`"result":"UNBOOKED"`, gap, waiting, line)},
			{"waiting taken as equal", "23514 wallet_recon_result", reconRound(today, found(`"run":{"result":"MATCHED"},`, waiting, line), hotFine, found(`"run":{"result":"MATCHED"},`, usdTrial, usdCovered))},
			{"nothing compared taken as equal", "23514 wallet_recon_result", fault(`"result":"MATCHED"`)},
			{"items without settings", "23514 wallet_recon_result", fault(`"result":"NOT_CONFIGURED","compared":0`, bankEqual)},
			{"debts without settings", "23514 wallet_recon_result", fault(`"result":"NOT_CONFIGURED","debts":1`)},
			{"result without a count", "23514 wallet_recon_result", fault(`"items":null`, bankEqual)},
			{"failure with a count", "23514 wallet_recon_result", fault(`"result":"FAILED","failure":"timeout","items":1`)},
			{"failure without a reason", "23514 wallet_recon_failure", fault(`"result":"FAILED"`)},
			{"reason without a failure", "23514 wallet_recon_failure", fault(`"failure":"late"`, bankEqual)},
			{"unknown check", "23514 wallet_recon_runs_check_code_check", oneSnapshot + "SELECT test_result(" + today + ",'RECON-W4','" + bankFine + "')"},
			{"more compared than rows", "LP014 the counts", fault(`"compared":2`, bankEqual)},
			{"difference without its row", "LP014 the counts", fault(`"differences":1`, bankEqual)},
			{"missing without its row", "LP014 the counts", fault(`"missing":1`, bankEqual)},
			{"waiting without its row", "LP014 the counts", fault(`"unbooked":1`, bankEqual)},
			{"more rows than there are", "LP014 the counts", fault(`"items":2`, bankEqual)},
			{"debt without its row", "LP014 the counts", reconRound(today, bankFine, hotFine, found(`"run":{"debts":1},`, usdTrial))},
			{"cut of another time", "LP013 the cut is", fault(`"cut_at":"2026-01-02"`, bankEqual)},
			{"course of a day that is over", "23514 wallet_recon_day", reconRound("test_day()", bankFine, hotFine, coverFine)},
			{"end of a day that is not over", "23514 wallet_recon_day", reconRound(today, closing(bankFine), closing(hotFine), closing(coverFine))},
			{"version skipped", "LP013 must continue", fault(`"version":2`, bankEqual)},
			{"limits of another zone", "23503 wallet_recon_policy", fault(`"zone":"Antarctica/Troll"`, bankEqual)},
			{"several snapshots", "LP013 one snapshot", strings.TrimPrefix(reconRound(today, bankFine, hotFine, coverFine), oneSnapshot)},
			{"result without its head", "LP016 a result", reconRound(today, found(`"headless":1,`, bankEqual), hotFine, coverFine)},
			{"head without its result", "23503", reconRound(today, found(`"headonly":1,`, bankEqual), hotFine, coverFine)},
			{"round without custody", "LP016 a round", reconRound(today, bankFine, "", coverFine)},
			{"limits that were replaced", "LP013 limits in force", reconRound(today, bankFine, hotFine, found(`"run":{"policy_version":1},`, usdTrial))},
			{"limits left out", "LP013 limits in force", fault(`"policy_version":null`, bankEqual)},
			{"round in two environments", "LP016 a round", reconRound(today, bankFine, hotFine, found(`"manual":1,"bare":1,"run":{"environment":"OTHER"},`, usdTrial))},
		})
	})

	item := func(change string) string { return fault("", "{"+bankPool+","+change+"}") }
	row := func(change string) string {
		return fault("", waiting, `{"level":"LINE",`+bankPool+`,"kind":"DEPOSIT","subject":"d1","book":0,"outside":1,"state":"DIFFERENT","reason":"DIVERGENT",`+change+"}")
	}
	figure := func(change string) string {
		return reconRound(today, bankFine, hotFine, found("", `{"level":"INDICATOR","currency":"USD","book":1,"outside":1,`+change+"}"))
	}
	custody := func(change string) string {
		return reconRound(today, bankFine, found("", "{"+hotPool+`,"book":50,"outside":50,`+change+"}"), coverFine)
	}
	t.Run("items", func(t *testing.T) {
		d.refuse(t, []refusal{
			{"missing taken as zero", "23514 wallet_recon_item_state", item(`"book":0,"outside":0,"state":"MISSING","reason":"STALE"`)},
			{"equal without the outside", "23514 wallet_recon_item_state", item(`"book":100.25`)},
			{"difference called equal", "23514 wallet_recon_item_state", item(`"book":100.24,"outside":100.25`)},
			{"equal line called different", "23514 wallet_recon_item_state", row(`"book":1`)},
			{"shortage called covered", "23514 wallet_recon_item_state", figure(`"kind":"COVERAGE","book":2`)},
			{"surplus called short", "23514 wallet_recon_item_state", figure(`"kind":"COVERAGE","book":0,"state":"DIFFERENT","reason":"COVERAGE_SHORT"`)},
			{"figure without the books", "23514 wallet_recon_item_state", item(`"state":"MISSING","reason":"STALE"`)},
			{"rounded difference", "23514 wallet_recon_item_difference", item(`"book":100,"outside":100.25,"difference":0`)},
			{"difference of nothing", "23514 wallet_recon_item_difference", item(`"book":1,"state":"MISSING","reason":"STALE","difference":-1`)},
			{"difference left out", "23514 wallet_recon_item_difference", item(`"book":100,"outside":100.25,"difference":null,"state":"DIFFERENT","reason":"OPENING"`)},
			{"parts of a cent", "23514 wallet_recon_items_book_amount", item(`"book":1.001,"outside":1,"state":"DIFFERENT","reason":"OPENING"`)},
			{"outside parts of a cent", "23514 wallet_recon_items_outside_amount", item(`"book":1,"outside":1.001,"state":"DIFFERENT","reason":"OPENING"`)},
			{"unknown currency", "23514 wallet_recon_items_book_amount", figure(`"kind":"TRIAL","book":0,"outside":0,"currency":"EUR"`)},
			{"pool of another environment", "23503 wallet_recon_item_environment", item(`"environment":"OTHER","book":100.25,"outside":100.25`)},
			{"bank among the custodians", "23514 wallet_recon_item_check", reconRound(today, bankFine, bankFine, coverFine)},
			{"custodian among the banks", "23514 wallet_recon_item_check", reconRound(today, hotFine, hotFine, coverFine)},
			{"pool in the coverage", "23514 wallet_recon_item_check", reconRound(today, bankFine, hotFine, bankFine)},
			{"pool with a document", "23514 wallet_recon_item_kind", item(`"book":1,"outside":1,"subject":"d1"`)},
			{"line without a document", "23514 wallet_recon_item_kind", row(`"subject":null`)},
			{"line without a kind", "23514 wallet_recon_item_kind", row(`"kind":null`)},
			{"indicator with a document", "23514 wallet_recon_item_kind", figure(`"kind":"TRIAL","subject":"d1"`)},
			{"entries of no account", "23514 wallet_recon_item_kind", figure(`"kind":"ENTRIES"`)},
			{"line of a transfer that nobody knows", "23503 wallet_recon_items_entity_id_transfer_id_fkey", row(`"transfer_id":"t-9"`)},
			{"pool without its account", "23514 wallet_recon_item_place", fault("", `{"provider":"bank","currency":"USD","book":1,"state":"MISSING","reason":"NOT_LISTED"}`)},
			{"balance in no vault", "23514 wallet_recon_item_place", custody(`"vault":null,"outside":null,"state":"MISSING","reason":"NOT_LISTED"`)},
			{"fuel of another network", "23514 wallet_recon_item_place", custody(`"currency":"SOL","outside":null,"state":"MISSING","reason":"NOT_LISTED"`)},
			{"tokens at the bank", "23514 wallet_recon_item_place", item(`"currency":"USDT","book":1,"state":"MISSING","reason":"NOT_LISTED"`)},
			{"total of one pool", "23514 wallet_recon_item_place", reconRound(today, bankFine, hotFine, found("", `{"level":"INDICATOR","kind":"TRIAL",`+bankPool+`,"book":0,"outside":0}`))},
			{"nothing at all", "23514 wallet_recon_item_place", figure(`"kind":"ENTRIES","subject":"RECON-W1","currency":null,"book":null,"outside":null,"state":"MISSING","reason":"POOL_RESULT"`)},
			{"difference without a reason", "23514 wallet_recon_item_reason", row(`"reason":null`)},
			{"pool that waits for a line", "23514 wallet_recon_item_reason", item(`"book":99.25,"outside":100.25,"state":"UNBOOKED","reason":"KYT_PENDING"`)},
			{"time for what time does not cure", "23514 wallet_recon_item_reason", row(`"state":"UNBOOKED"`)},
			{"reason of a missing balance", "23514 wallet_recon_item_reason", item(`"book":99,"outside":100.25,"state":"DIFFERENT","reason":"STALE"`)},
			{"missing without a reason", "23514 wallet_recon_item_reason", item(`"book":1,"state":"MISSING"`)},
			{"reason of another figure", "23514 wallet_recon_item_reason", figure(`"kind":"TRIAL","book":0,"state":"DIFFERENT","reason":"ENTRIES_BROKEN"`)},
			{"equal but for a reason", "23514 wallet_recon_item_reason", item(`"book":100.25,"outside":100.25,"reason":"POOL_RESULT"`)},
			{"balance of no evidence", "23514 wallet_recon_item_evidence", item(`"book":100.25,"outside":100.25,"snapshot_id":null,"cut_no":null,"as_of":null,"held":null`)},
			{"evidence without its cut", "23514 wallet_recon_item_evidence", item(`"book":100.25,"outside":100.25,"cut_no":null`)},
			{"evidence of what was not listed", "23514 wallet_recon_item_evidence", item(`"book":1,"state":"MISSING","reason":"NOT_LISTED","snapshot_id":1,"cut_no":1,"as_of":"2026-01-02"`)},
			{"line with the held money", "23514 wallet_recon_item_evidence", row(`"held":1`)},
			{"evidence for a total", "23514 wallet_recon_item_evidence", figure(`"kind":"TRIAL","snapshot_id":1,"cut_no":1,"as_of":"2026-01-02"`)},
			{"state better than that of its lines", "LP014 the state of an account", fault("", waiting, strings.Replace(line, `"UNBOOKED","reason":"KYT_PENDING"`, `"DIFFERENT","reason":"DIVERGENT"`, 1))},
			{"state worse than that of its lines", "LP014 the state of an account", fault("", waiting)},
			{"balance that nobody reported", "LP014 balance that counts", item(`"book":101,"outside":101`)},
			{"held money left out", "LP014 balance that counts", item(`"book":100.25,"outside":100.25,"held":null`)},
			{"balance of another cut", "LP014 cut that counts", item(`"book":100.25,"outside":100.25,"cut_no":2`)},
			{"line of another cut", "LP014 cut that counts", fault("", waiting, line[:len(line)-1]+`,"cut_no":2}`)},
			{"line that nobody has given time", "LP014 lets this line wait", fault("", waiting, strings.Replace(line, "KYT_PENDING", "CONFIRMING_LAG", 1))},
			{"next day in the course of a day", "LP014 lets this line wait", fault("", bankEqual, `{"level":"LINE",`+bankPool+`,"kind":"PAYOUT","subject":"p1","book":1,"outside":1,"reason":"NEXT_DAY"}`)},
		})
	})

	debt := func(set string) string {
		return reconRound(today, bankFine, hotFine, found(`"debts":[{"kind":"OVERPAID","currency":"USD","amount":1,"customers":1`+set+"}],", usdTrial))
	}
	d.refuse(t, []refusal{
		{"debt of nothing", "23514 wallet_recon_debts_amount_amount", debt(`,"amount":0`)},
		{"debt of nobody", "23514 wallet_recon_debts_customers_check", debt(`,"customers":0`)},
		{"debt to the bank", "23514 wallet_recon_debt_check", reconRound(today, found(`"debts":[{"kind":"OVERPAID","currency":"USD","amount":1,"customers":1}],`, bankEqual), hotFine, coverFine)},
	})

	// Every kind of row at once, then rounds that find the same.
	busy := []string{
		found("", waiting, line, `{"level":"LINE",`+bankPool+`,"kind":"PAYOUT","transfer_id":"t-1","book":0,"outside":-2,"state":"UNBOOKED","reason":"PAYOUT_LISTED"}`),
		found("", `{"provider":"cobo","provider_account":"pool","network":"TRC20","currency":"TRX","vault":"HOT","book":0,"state":"MISSING","reason":"NOT_LISTED"}`, hotEqual),
		found(`"run":{"digest":"`+strings.Repeat("0", 64)+`"},"debts":[{"kind":"WALLET_RECOVERY","currency":"USD","amount":7.5,"customers":2},{"kind":"OVERPAID","currency":"USD","amount":1,"customers":1,"booked":false}],`, usdTrial,
			`{"level":"INDICATOR","kind":"COVERAGE","currency":"TRX","book":0,"state":"MISSING","reason":"POOL_RESULT"}`, `{"level":"INDICATOR","kind":"EXISTENCE","subject":"RECON-W1","state":"MISSING","reason":"POOL_RESULT"}`,
			`{"level":"INDICATOR","kind":"ENTRIES","subject":"wallet:w1","currency":"USD","book":1,"outside":2,"state":"DIFFERENT","reason":"ENTRIES_BROKEN"}`),
	}
	d.run(t, walletTransfer("t-1", "USD", "USD_ABA", "tx-1", "2", "PAYOUT"), reconRound(today, busy[0], busy[1], busy[2]))
	expect(t, d.b, `(SELECT string_agg(concat_ws(' ',check_code,version,result,compared,differences,missing,unbooked,items,debts),',' ORDER BY check_code)
  ='RECON-W1 1 UNBOOKED 1 0 0 2 3 0,RECON-W2 1 MISSING_EXTERNAL 1 0 1 0 2 0,RECON-W3 1 MISSING_EXTERNAL 6 1 3 1 9 2' FROM wallet_recon_current)
 AND (SELECT bool_and(confirmed_at=cut_at AND finished_at>=cut_at AND cluster=(SELECT system_identifier FROM pg_control_system())) AND count(DISTINCT snapshot::text)=1 FROM wallet_recon_current)`)
	var before, after time.Time
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT min(confirmed_at) FROM wallet_recon_heads").Scan(&before))
	d.run(t, oneSnapshot+"SELECT test_confirm(test_today(),'INTRADAY')")
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT max(confirmed_at) FROM wallet_recon_heads").Scan(&after))
	if !after.After(before) {
		t.Fatal("the later round left no time", before, after)
	}
	expect(t, d.b, "(SELECT count(*)=3 AND max(version)=1 FROM wallet_recon_runs)")
	d.refuse(t, []refusal{
		{"same finding as a new version", "LP013 has not changed", reconRound(today, bankFine, hotFine, found(`"run":{"digest":"`+strings.Repeat("0", 64)+`"},`, usdTrial))},
		{"one of three confirmed", "LP016 a round", oneSnapshot + "UPDATE wallet_recon_heads SET confirmed_at=now() WHERE check_code='RECON-W1'"},
		{"result changed", "LP003", "UPDATE wallet_recon_runs SET result='MATCHED'"},
		{"result erased", "LP003", "DELETE FROM wallet_recon_runs"},
		{"row changed", "LP003", "UPDATE wallet_recon_items SET reason=NULL"},
		{"debt changed", "LP003", "UPDATE wallet_recon_debts SET amount=1"},
		{"head of another day", "LP003", oneSnapshot + "UPDATE wallet_recon_heads SET business_day='2026-01-05'"},
		{"head erased", "LP003", "DELETE FROM wallet_recon_heads"},
		{"row added later", "LP013 is complete", "INSERT INTO wallet_recon_items SELECT (jsonb_populate_record(i,'{\"item_no\":9}')).* FROM wallet_recon_items i WHERE check_code='RECON-W1' AND item_no=1"},
		{"debt added later", "LP013 is complete", "INSERT INTO wallet_recon_debts SELECT (jsonb_populate_record(i,'{\"currency\":\"USDT\"}')).* FROM wallet_recon_debts i WHERE booked"},
	})
	d.run(t, reconRound(today, bankFine, hotFine, coverFine))
	d.refuse(t, []refusal{
		{"earlier version again", "LP013 a later round", oneSnapshot + "UPDATE wallet_recon_heads h SET version=1,digest=r.digest FROM wallet_recon_runs r WHERE r.version=1 AND r.check_code=h.check_code"},
	})
	d.run(t, reconRound(today, found(`"run":{"result":"FAILED","failure":"no answer"},`), hotFine, found("", usdTrial)))
	expect(t, d.b, "(SELECT result='FAILED' AND version=3 AND num_nonnulls(compared,items,as_of)=0 FROM wallet_recon_current WHERE check_code='RECON-W1')")

	health := func(environment, channel, status, code string) string {
		return "INSERT INTO channel_health(entity_id,provider,environment,channel,status,error_code,checked_at,last_success_at) VALUES('issuer','sim','" + environment + "','" + channel + "','" + status + "'," + code + ",'2001-01-01','2001-01-01');"
	}
	d.run(t, health("SIMULATED", "BANK", "ONLINE", "NULL"), health("SIMULATED", "KYT", "DISCONNECTED", "'TIMEOUT'"), health("OTHER", "BANK", "DEGRADED", "'SLOW'"), health("UNCONFIGURED", "KYC", "UNKNOWN", "'NOT_CONFIGURED'"))
	const bank = " WHERE channel='BANK' AND environment='SIMULATED'"
	var success, checked time.Time
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT last_success_at FROM channel_health"+bank+" AND last_success_at=checked_at AND checked_at>now()-interval '1 minute'").Scan(&success))
	expect(t, d.b, "(SELECT last_success_at IS NULL FROM channel_health WHERE channel='KYT')")
	d.run(t, "UPDATE channel_health SET status='DISCONNECTED',error_code='TIMEOUT',last_success_at=now()"+bank)
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT checked_at FROM channel_health"+bank+" AND last_success_at=$1", success).Scan(&checked))
	if !checked.After(success) {
		t.Fatal("the failed check left no time", checked, success)
	}
	d.run(t, "UPDATE channel_health SET status='ONLINE',error_code=NULL"+bank)
	expect(t, d.b, "(SELECT last_success_at=checked_at AND checked_at>'"+checked.Format(time.RFC3339Nano)+"' FROM channel_health"+bank+")")
	d.refuse(t, []refusal{
		{"trouble without a reason", "23514 channel_health_reason", "UPDATE channel_health SET status='DEGRADED'" + bank},
		{"reason without trouble", "23514 channel_health_reason", "UPDATE channel_health SET error_code='TIMEOUT'" + bank},
		{"answer from nobody", "23514 channel_health_configured", health("UNCONFIGURED", "KYT", "ONLINE", "NULL")},
		{"report moved to another environment", "LP003", "UPDATE channel_health SET environment='X'"},
		{"report erased", "LP003", "DELETE FROM channel_health"},
		{"second report on a channel", "23505 channel_health_pkey", health("SIMULATED", "BANK", "ONLINE", "NULL")},
	})

	t.Run("notes", func(t *testing.T) { d.reconNotes(t, busy) })
	t.Run("malformed", func(t *testing.T) {
		d.run(t, "SELECT test_cut('pool-2',1,test_end(),'["+solPool+",\"posted\":1}]')", dayCut("pool-2", "test_day()", "1", "test_end()"),
			"INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope) VALUES('issuer','wallet:bank','BANK','bank-1','va_pool','USD','WALLET'),('issuer','wallet:wire','FEE','issuer','channel_cost_wire','USD','WALLET')",
			postWallet("WALLET_CHANNEL_COST", "c1", "cost", "USD", "D wallet:wire 1", "C wallet:bank 1"))
		d.past(t, "UPDATE wallet_recon_policies SET created_at=now() WHERE version=1")
		d.malformed(t, "channel_balance_snapshots.posted channel_balance_snapshots.currency wallet_recon_items.currency wallet_recon_items.book wallet_recon_items.outside wallet_recon_items.difference wallet_recon_debts.currency",
			append(append([]string{"wallet_recon_journals"}, reconTables...), channelTables...)...)
	})
	t.Run("downgrade", func(t *testing.T) {
		d.keeps(t, reconMigration, append(append([]string{}, reconTables...), channelTables...)...)
	})
}

// A note needs two people, and says nothing about any other amount.
func (d *walletTables) reconNotes(t *testing.T, busy []string) {
	t.Helper()
	note := func(version, item, no, verifies, actor, request string) string {
		return "INSERT INTO wallet_recon_notes(entity_id,business_day,check_code,version,item_no,note_no,verifies,body,actor,request) VALUES('issuer',test_today(),'RECON-W3'," + strings.Join([]string{version, item, no, verifies}, ",") + ",'known','" + actor + "','" + request + "')"
	}
	open := func(want string) {
		t.Helper()
		expect(t, d.b, "(SELECT coalesce(string_agg(check_code||version||'/'||item_no,',' ORDER BY check_code),'')='"+want+"' FROM wallet_recon_unexplained)")
	}
	d.run(t, reconRound("test_today()", busy[0], busy[1], busy[2]))
	open("RECON-W34/4")
	d.refuse(t, []refusal{{"note that verifies itself", "23514 wallet_recon_note_order", note("4", "4", "1", "1", "ops", "r-0")}})
	d.run(t, note("4", "4", "1", "NULL", "ops", "r-1"))
	open("RECON-W34/4")
	d.refuse(t, []refusal{
		{"own note verified", "LP013 another person", note("4", "4", "2", "1", "ops", "r-2")},
		{"note on what is missing", "LP013 no such difference", note("4", "2", "1", "NULL", "ops", "r-2")},
		{"note on what is equal", "LP013 no such difference", note("4", "1", "1", "NULL", "ops", "r-2")},
		{"unknown note verified", "23503 wallet_recon_note_verified", note("4", "4", "2", "0", "lead", "r-2")},
		{"same request again", "23505 wallet_recon_note_request", note("4", "4", "2", "NULL", "ops", "r-1")},
		{"note skipped", "LP013 must continue", note("4", "4", "3", "NULL", "ops", "r-2")},
	})
	d.run(t, note("4", "4", "2", "1", "lead", "r-2"))
	open("")
	d.refuse(t, []refusal{
		{"verified twice", "23505 wallet_recon_note_once", note("4", "4", "3", "1", "third", "r-3")},
		{"verification verified", "LP013 another person", note("4", "4", "3", "2", "third", "r-3")},
		{"note changed", "LP003", "UPDATE wallet_recon_notes SET body='other'"},
	})
	expect(t, d.b, "(SELECT result='MISSING_EXTERNAL' AND differences=1 FROM wallet_recon_current WHERE check_code='RECON-W3')")
	// The same difference between other figures, and then another difference.
	again := func(old, figures string) string {
		return strings.Replace(strings.Replace(busy[2], strings.Repeat("0", 64), strings.Repeat(old, 64), 1), `"book":1,"outside":2`, figures, 1)
	}
	d.run(t, reconRound("test_today()", busy[0], busy[1], again("1", `"book":3,"outside":4`)))
	open("")
	d.run(t, reconRound("test_today()", busy[0], busy[1], again("2", `"book":3,"outside":5`)))
	open("RECON-W36/4")
	// A pool is explained where it was found, and not in the coverage as well.
	d.run(t, reconRound("test_today()", found("", "{"+bankPool+`,"book":99,"outside":100.25,"state":"DIFFERENT","reason":"BALANCE_GAP"}`), busy[1], again("3", `"book":3,"outside":5`)))
	expect(t, d.b, "(SELECT string_agg(check_code||item_no,',' ORDER BY check_code)='RECON-W11,RECON-W34' FROM wallet_recon_unexplained)")
	d.refuse(t, []refusal{{"note on an earlier amount", "LP013 no such difference", note("5", "4", "1", "NULL", "ops", "r-4")}})
}

// The end of a day is judged by the first cut after it, within its window only.
func TestWalletReconClosing(t *testing.T) {
	d := openRules(t)
	expect(t, d.b, `(SELECT array_agg(wallet_day_end(day,'America/New_York')-wallet_day_end(day-1,'America/New_York') ORDER BY day)=ARRAY['24 hours','23 hours','25 hours']::interval[] FROM (VALUES ('2026-01-05'::date),('2026-03-08'),('2026-11-01')) v(day))
 AND wallet_day_end('2026-01-05','Asia/Hong_Kong')='2026-01-05 16:00Z'`)
	const day = "test_day()"
	reads := func(cut, at, usd string) string {
		return "SELECT test_cut('bank-1'," + cut + "," + at + `,'[{"currency":"USD","posted":` + usd + `}]'),test_cut('pool',` + cut + "," + at + `,'[{"network":"TRC20","currency":"USDT","vault":"HOT","posted":50}]')`
	}
	d.run(t, reads("1", "test_end()-interval '1 hour'", "7"))
	late := closing(found("", "{"+bankPool+`,"book":100.25,"state":"MISSING","reason":"NOT_LISTED"}`))
	lateHot := closing(found("", "{"+hotPool+`,"book":50,"state":"MISSING","reason":"NOT_LISTED"}`))
	equal, short := closing(bankFine), closing(found("", "{"+bankPool+`,"now":true,"book":90,"outside":90}`))
	round := func(day, bank string) string { return reconRound(day, bank, closing(hotFine), closing(coverFine)) }
	d.refuse(t, []refusal{{"day without its cut", "LP014 cut that counts", reconRound(day, closing(found("", "{"+bankPool+`,"book":7,"outside":7,"snapshot_id":1,"cut_no":1,"as_of":"2026-01-02"}`)), lateHot, closing(found("", usdTrial)))}})
	d.run(t, reads("2", "test_end()+interval '30 minutes'", "100.25")+";"+dayCut("bank-1", day, "2", "test_end()+interval '30 minutes'")+dayCut("pool", day, "2", "test_end()+interval '30 minutes'"),
		reads("3", "now()-interval '1 hour'", "90"))
	const publish = `;SELECT test_policy_recon('{"window_seconds":82800,"statement_seconds":82800}')`
	limits := func(set, more string) string {
		return amid(history("UPDATE wallet_recon_policies SET "+set)+more, round(day, equal))
	}
	d.refuse(t, []refusal{
		{"balance of now", "LP014 cut that counts", round(day, short)},
		{"round after the window", "LP014 too late", limits("window_seconds=3600", "")},
		{"day without a window", "LP014 too late", limits("window_seconds=NULL", "")},
		{"window that came after the day", "LP014 too late", limits("window_seconds=NULL", publish)},
		{"longer window that came after the day", "LP014 too late", limits("window_seconds=3600", publish)},
		{"first limits that came after the day", "LP014 too late", limits("created_at=now()", "")},
		{"zone that came after the day", "LP014 too late", limits("zone='Asia/Hong_Kong'", publish)},
	})
	next := `{"level":"LINE",` + bankPool + `,"kind":"PAYOUT","subject":"p1","book":-1,"outside":-1,"reason":"NEXT_DAY"}`
	d.refuse(t, []refusal{{"covered without the next day", "LP014 the coverage", round(day, closing(found("", bankEqual, next)))}})
	d.run(t, round(day, equal), reconRound("test_today()", found("", "{"+bankPool+`,"book":90,"outside":90}`), hotFine, found("", usdTrial)), reconRound(day, closing(found("", bankEqual, next)), closing(hotFine), closing(found("", usdTrial, strings.Replace(usdCovered, "100.25", "99.25", 1)))))
	expect(t, d.b, `(SELECT string_agg(concat_ws(' ',phase,version,cut_no,trim_scale(posted)),',' ORDER BY phase,version)='CLOSING 1 2 100.25,CLOSING 2 2 100.25,INTRADAY 1 3 90' FROM wallet_recon_bases WHERE check_code='RECON-W1')
 AND (SELECT count(*)=3 FROM wallet_recon_bases WHERE provider='cobo' OR version=2)`)

	// After a dump was loaded elsewhere, what an earlier round could see says nothing.
	d.past(t, "UPDATE wallet_recon_runs SET cluster=1 WHERE phase='INTRADAY'")
	expect(t, d.b, "(SELECT count(*)=3 AND bool_and(phase='CLOSING') FROM wallet_recon_bases)")

	// The day before is over. It gets its first result, and no other one.
	d.run(t, reconRound("test_day()-1", late, lateHot, closing(found("", usdTrial))))
	d.refuse(t, []refusal{
		{"closed day opened again", "LP013 the day is closed", reconRound("test_day()-1", closing(found(`"mark":1,`, "{"+bankPool+`,"book":1,"state":"MISSING","reason":"NOT_LISTED"}`)), lateHot, closing(found("", usdTrial)))},
		{"closed day confirmed", "LP013 the day is closed", oneSnapshot + "SELECT test_confirm(test_day()-1,'CLOSING')"},
	})

	// Earlier days, each with one thing that decides. A day began DAY days before.
	was := func(day, before, set, only string) string {
		return strings.NewReplacer("DAY", day, "BEFORE", before, "SET", set, "ONLY", only).Replace(`WITH e AS (SELECT test_day()-DAY AS day,wallet_day_end(test_day()-DAY,test_zone())+interval '20 hours'-interval 'BEFORE' AS at),
 r AS (INSERT INTO wallet_recon_runs SELECT (jsonb_populate_record(r,jsonb_build_object('business_day',e.day,'cut_at',e.at,'version',1)||SET)).* FROM wallet_recon_runs r,e WHERE r.business_day=test_day() AND r.version=1 AND r.phase='CLOSING' RETURNING *)
 INSERT INTO wallet_recon_heads(entity_id,business_day,check_code,phase,version,digest,confirmed_at) SELECT entity_id,business_day,check_code,phase,version,digest,cut_at FROM r WHERE ONLY`)
	}
	d.past(t, strings.Join([]string{
		was("2", "1 hour", "'{}'", "true"),
		was("3", "13 hours", "'{}'", "true"),
		was("4", "-1 second", "'{}'", "true"),
		was("5", "1 hour", "'{}'", "check_code<>'RECON-W2'"),
		was("6", "1 hour", `CASE check_code WHEN 'RECON-W2' THEN '{"result":"UNBOOKED","unbooked":1}'::jsonb ELSE '{}' END`, "true"),
		was("7", "1 hour", `'{"zone":"Asia/Hong_Kong"}'`, "true"),
		"INSERT INTO wallet_recon_runs SELECT (jsonb_populate_record(r,jsonb_build_object('version',9,'phase','INTRADAY','cut_at',test_end()-interval '1 hour'))).* FROM wallet_recon_runs r WHERE business_day=test_day() AND version=1 AND check_code='RECON-W2'",
		"INSERT INTO wallet_recon_heads(entity_id,business_day,check_code,phase,version,digest) SELECT entity_id,business_day,check_code,phase,version,digest FROM wallet_recon_runs WHERE version=9",
	}, ";"))
	// What is published later is not for these days.
	for range 2 {
		var days string
		requireOK(t, d.b.QueryRow(t.Context(), "SELECT string_agg(concat_ws(' ',test_day()-business_day,state,closes_at-wallet_day_end(business_day,test_zone())),',' ORDER BY business_day DESC) FROM wallet_recon_days").Scan(&days))
		if days != "0 OPEN 20:00:00,1 BROKEN 20:00:00,2 MATCHED 20:00:00,3 BROKEN 20:00:00,4 BROKEN 20:00:00,5 BROKEN 20:00:00,6 BROKEN 20:00:00,7 BROKEN" {
			t.Fatal(days)
		}
		d.run(t, publish[1:])
	}
	expect(t, d.b, "(SELECT string_agg(concat_ws(' ',check_code,phase,version),',' ORDER BY check_code)='RECON-W1 CLOSING 2,RECON-W2 CLOSING 1,RECON-W3 CLOSING 2' FROM wallet_recon_current WHERE business_day=test_day())")
}

// A round that finds nothing new speaks of the balances of its own time all the same,
// leaves out no pool, and agrees with itself.
func TestWalletReconConfirm(t *testing.T) {
	d := openRound(t)
	const confirm = "SELECT test_confirm(test_today(),'INTRADAY')"
	const today = "test_today()"
	bank := func(cut, at, rest string) string {
		return "SELECT test_cut('bank-1'," + cut + "," + at + `,'[{"currency":"USD",` + rest + "}]')"
	}
	d.run(t, reconRound(today, bankFine, hotFine, coverFine), bank("2", "now()-interval '20 minutes'", `"posted":90`), bank("3", "now()-interval '10 minutes'", `"posted":100.25,"held":1`),
		"SELECT test_cut('pool',2,now()-interval '30 minutes','[{\"network\":\"TRC20\",\"currency\":\"USDT\",\"vault\":\"HOT\",\"posted\":50}]')")
	// The same money at a later cut is the same finding.
	d.run(t, oneSnapshot+confirm)
	expect(t, d.b, `(SELECT bool_and(h.version=1 AND h.confirmed_at>r.cut_at) AND string_agg(round(extract(epoch FROM h.confirmed_at-h.as_of)/60)::text,',' ORDER BY check_code)='10,30,30'
 FROM wallet_recon_heads h JOIN wallet_recon_runs r USING (entity_id,business_day,check_code,version))`)
	gap := "{" + bankPool + `,"book":99,"outside":100.25,"state":"DIFFERENT","reason":"BALANCE_GAP"}`
	broken := `"run":{"result":"FAILED","failure":"no answer"},`
	noCover := strings.Replace(usdCovered, `,"outside":100.25`, `,"state":"MISSING","reason":"POOL_RESULT"`, 1)
	covered := func(assets string) string { return strings.Replace(usdCovered, "100.25", assets, 1) }
	hand := func(items ...string) string { return found(`"manual":1,`, items...) }
	exists := func(item, state string) string {
		return `{"level":"INDICATOR","kind":"EXISTENCE",` + strings.TrimSuffix(item[1:], "}") + state + "}"
	}
	stale := func(item string) string {
		return strings.Replace(item, `,"outside":`, `,"state":"MISSING","reason":"STALE","was":`, 1)
	}
	const strange = `{"level":"INDICATOR","kind":"EXISTENCE","provider":"cobo","provider_account":"pool","network":"TRC20","currency":"TRX","vault":"HOT","book":0,"state":"MISSING","reason":"NOT_LISTED"}`
	d.refuse(t, []refusal{
		{"balance that has moved", "LP014 balance that counts", amid(bank("4", "now()", `"posted":90,"held":1`), confirm)},
		{"held money that has moved", "LP014 balance that counts", amid(bank("4", "now()", `"posted":100.25,"held":2`), confirm)},
		{"held money no longer told", "LP014 balance that counts", amid(bank("4", "now()", `"posted":100.25`), confirm)},
		{"balance that has grown old", "LP014 too old", amid(history("UPDATE channel_balance_heads SET as_of=now()-interval '12 hours 1 millisecond' WHERE provider='bank'"), confirm)},
		{"pool that has appeared", "LP014 left out", amid("SELECT test_cut('pool-2',1,now(),'["+solPool+",\"posted\":1}]')", confirm)},
		{"limits that have been replaced", "LP013 limits in force", amid(`SELECT test_policy_recon('{"statement_seconds":43200}')`, confirm)},
		{"result of yesterday", "LP013 this day has gone by", amid(history(dayBefore), "SELECT test_confirm(test_today()-1,'INTRADAY')")},
		{"time of a balance made up", "LP003", oneSnapshot + "UPDATE wallet_recon_heads SET as_of=now(),confirmed_at=now()"},
		{"pool left out", "LP014 left out", reconRound(today, bankFine, found(""), found("", usdTrial))},
		{"pool that is said not to be configured", "LP014 left out", reconRound(today, found(`"run":{"result":"NOT_CONFIGURED"},`), hotFine, found("", usdTrial))},
		{"pool compared twice", "23505 wallet_recon_item_once", reconRound(today, found("", bankEqual, bankEqual), hotFine, coverFine)},
		{"coverage without a pool", "LP014 the coverage", reconRound(today, bankFine, hotFine, hand(exists(bankEqual, ""), usdTrial))},
		{"coverage of a pool that nobody compared", "LP014 the coverage", reconRound(today, bankFine, hotFine, found("", strange, strange))},
		{"coverage that hides a difference", "LP014 the coverage", reconRound(today, found("", gap), hotFine, hand(exists(bankEqual, ""), exists(hotEqual, "")))},
		{"coverage that says less", "LP014 the coverage", reconRound(today, found("", gap), hotFine, hand(exists(strings.Replace(gap, `,"state":"DIFFERENT","reason":"BALANCE_GAP"`, "", 1), `,"state":"UNBOOKED","reason":"POOL_RESULT"`), exists(hotEqual, "")))},
		{"coverage with other figures", "LP014 the coverage", reconRound(today, found("", gap), hotFine, hand(exists(strings.Replace(gap, "99", "98", 1), ""), exists(hotEqual, "")))},
		{"covered by money that is missing", "LP014 the coverage", reconRound(today, found("", stale(bankEqual)), hotFine, coverFine)},
		{"covered by money that differs", "LP014 the coverage", reconRound(today, found("", gap), hotFine, found("", usdTrial, covered("99")))},
		{"covered by a check that failed", "LP014 the coverage", reconRound(today, found(broken), hotFine, found("", usdTrial, strings.Replace(covered("0"), "90", "0", 1)))},
		{"currency without its coverage", "LP014 the coverage", reconRound(today, bankFine, hotFine, found(`"bare":1,`, usdTrial, usdCovered))},
		{"currency covered twice", "LP014 the coverage", reconRound(today, bankFine, hotFine, found("", usdCovered, usdCovered))},
		{"covered by money that is not there", "LP014 the coverage", reconRound(today, bankFine, hotFine, found("", covered("101")))},
		{"covered by one pool of two", "LP014 the coverage", amid("SELECT test_cut('pool-2',1,now(),'[{\"network\":\"TRC20\",\"currency\":\"USDT\",\"vault\":\"HOT\",\"posted\":1}]')",
			reconRound(today, bankFine, found("", hotEqual, strings.NewReplacer(`"pool"`, `"pool-2"`, "50", "1").Replace(hotEqual)), found("", strings.NewReplacer("USD", "USDT", "90", "0").Replace(covered("50")))))},
		{"no coverage without a reason", "LP014 the coverage", reconRound(today, bankFine, hotFine, found("", noCover))},
		{"failed check that nobody mentions", "LP014 the coverage", reconRound(today, found(broken), hotFine, hand(exists(hotEqual, ""), noCover))},
	})
	d.run(t, reconRound(today, found("", gap), hotFine, found("", usdTrial, noCover)), reconRound(today, found(broken), hotFine, found("", noCover)), reconRound(today, bankFine, hotFine, found(`"manual":1,"bare":1,`+broken)))
	expect(t, d.b, "(SELECT string_agg(result,',' ORDER BY check_code)='MATCHED,MATCHED,FAILED' FROM wallet_recon_current)")

	// Before anything is published every balance is too old, and one zone holds for all.
	d.past(t, "DELETE FROM wallet_recon_policies")
	none := func(run string) string {
		return reconRound(today, found("", stale(bankEqual)), found("", stale(hotEqual)), found(run, usdTrial))
	}
	d.refuse(t, []refusal{
		{"balance without any limit", "LP014 too old", reconRound(today, found(`"mark":1,`, bankEqual), hotFine, coverFine)},
		{"round in two zones", "LP016 a round", none(`"run":{"zone":"Etc/UTC"},`)},
	})
	d.run(t, none(""))
	expect(t, d.b, "(SELECT bool_and(result='MISSING_EXTERNAL' AND policy_version IS NULL AND as_of IS NULL) FROM wallet_recon_current)")
}

// The business day is that of the zone of the limits. At any time one of these two has
// another date than UTC. Everything is in one transaction, so that no midnight comes
// between a round and its confirmation.
func TestWalletReconZones(t *testing.T) {
	for _, zone := range []string{"Pacific/Kiritimati", "Etc/GMT+12"} {
		t.Run(zone, func(t *testing.T) {
			d := openZone(t, zone)
			d.run(t, hourOld)
			again := func(change, day string) string {
				return reconRound("test_today()", bankFine, hotFine, coverFine) + ";" + history(change+"UPDATE wallet_recon_heads SET confirmed_at=confirmed_at-interval '1 second'") + ";SELECT test_confirm(" + day + ",'INTRADAY')"
			}
			d.refuse(t, []refusal{{"result of yesterday", "LP013 this day has gone by", again(dayBefore, "test_today()-1")}})
			d.run(t, again("", "test_today()"))
			expect(t, d.b, "(SELECT count(*)=3 AND bool_and(h.confirmed_at=r.cut_at AND r.business_day=(r.cut_at AT TIME ZONE '"+zone+"')::date) FROM wallet_recon_heads h JOIN wallet_recon_runs r USING (entity_id,business_day,check_code,version))")
		})
	}
}

// Of two rounds at the same time one is stored.
func TestWalletReconRaces(t *testing.T) {
	d := openRound(t)
	other := func(sql string) string {
		return "BEGIN ISOLATION LEVEL REPEATABLE READ;" + strings.TrimPrefix(sql, oneSnapshot) + ";COMMIT"
	}
	first := reconRound("test_today()", bankFine, hotFine, coverFine)
	for _, c := range []struct{ first, second, want string }{
		{first, first, "23505"},
		{oneSnapshot + "SELECT test_confirm(test_today(),'INTRADAY')", reconRound("test_today()", found("", "{"+bankPool+`,"book":90,"outside":100.25,"state":"DIFFERENT","reason":"OPENING"}`), hotFine, found("", usdTrial)), "40001"},
	} {
		_, err := d.queue(t, c.first, other(c.second))
		if !refusedBy(err, c.want) {
			t.Fatal("want", c.want, "got", err)
		}
		_, err = d.b.Exec(t.Context(), "ROLLBACK")
		requireOK(t, err)
	}
	expect(t, d.b, "(SELECT count(*)=3 FROM wallet_recon_runs)")
}

// The desks have their own journals.
var institutionJournal = `INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency) VALUES('issuer','desk:cash','BANK','desk','cash','USD'),('issuer','desk:client','CLIENT','desk','cash','USD');` +
	postWallet("FILL", "f1", "trade", "USD", "D desk:cash 1", "C desk:client 1")

// A journal that was numbered early and committed late is new to the next round, and
// numbers from another cluster say nothing.
func TestWalletReconJournals(t *testing.T) {
	d := openTables(t, convertMigration)
	d.cashflows(t)
	post := func(ref string) string {
		return postWallet("WALLET_CHANNEL_COST", ref, "cost", "USD", "D wallet:wire 1", "C wallet:bank 1")
	}
	d.run(t, post("old"))
	up, down := extendSchema(t, d.database, reconMigration)
	d.names = append(d.names, "wallet_recon_journals")
	const same = "(SELECT count(*)>1 AND bool_and(j.event_kind LIKE 'WALLET\\_%') AND count(*)=(SELECT count(*) FROM journals WHERE event_kind LIKE 'WALLET\\_%') AND count(*)<(SELECT count(*) FROM journals) FROM wallet_recon_journals r JOIN journals j ON j.id=r.journal_id)"
	d.run(t, institutionJournal)
	expect(t, d.b, same)
	d.run(t, post("before"))
	var seen, since string
	requireOK(t, pgx.BeginFunc(t.Context(), d.b, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), walletSQL(post("slow"))); err != nil {
			return err
		}
		d.run(t, post("fast"))
		return d.a.QueryRow(t.Context(), "SELECT pg_current_snapshot()::text").Scan(&seen)
	}))
	d.run(t, post("after"))
	expect(t, d.b, same+" AND (SELECT s.id<f.id FROM journals s,journals f WHERE s.reference='slow' AND f.reference='fast')")
	read := func() string {
		t.Helper()
		requireOK(t, d.b.QueryRow(t.Context(), "SELECT coalesce(string_agg(j.reference,',' ORDER BY j.id),'') FROM wallet_recon_since('issuer',$1::text::pg_snapshot) JOIN journals j ON j.id=journal_id", seen).Scan(&since))
		return since
	}
	if read() != "slow,after" {
		t.Fatal(since)
	}
	d.refuse(t, []refusal{
		{"journal seen again", "LP003 only the change", "INSERT INTO wallet_recon_journals(entity_id,journal_id) SELECT entity_id,id FROM journals LIMIT 1"},
		{"transaction changed", "LP003", "UPDATE wallet_recon_journals SET xact='1'"},
	})
	d.past(t, "UPDATE wallet_recon_journals SET cluster=1 WHERE journal_id=(SELECT id FROM journals WHERE reference='slow')")
	if read() != "after" {
		t.Fatal(since)
	}
	// The journals themselves lose nothing on the way back and forth.
	requireOK(t, d.migrate(t.Context(), down))
	requireOK(t, d.migrate(t.Context(), up))
	expect(t, d.b, same)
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
	d.sent(t, "W-x1")
	full, fullID := walletSettle("W-x1", "settle", "WALLET_WITHDRAW_SETTLE", "998", "2", "1000")
	d.run(t,
		walletAction("a2", "h1", "USD", "RELEASE", "100"), "UPDATE wallet_hold_actions SET status='CANCELLED' WHERE action_id='a2'",
		walletAction("a3", "h3", "USDT", "RETURN", "100")+walletStep("deposit", "h3", "RETURNING", ""),
		walletAction("a4", "h4", "USDT", "RELEASE", "70")+postWallet("WALLET_HOLD_RELEASE", "a4", "release", "USDT", "D wallet:w2:hold 70", "C wallet:w2 70")+
			"UPDATE wallet_hold_actions SET status='COMPLETED',settled=70,journal_id="+journalOf("WALLET_HOLD_RELEASE", "a4", "release")+" WHERE action_id='a4';"+walletStep("deposit", "h4", "AVAILABLE", "released=70,remaining=0"),
		walletFact("p-x1", "1", "998", "SUCCEEDED", "998", "0")+";UPDATE wallet_payouts SET status='SUCCEEDED' WHERE payout_id='p-x1'",
		full+walletStep("withdrawal", "W-x1", "COMPLETED", "settled=998,charged_fee=2,remaining_frozen=0,completed_at=now()", "settled=998", "charged_fee=2", "journal_id="+fullID),
		// The payment that came back carries the number of a deposit.
		strings.NewReplacer("'t-u1'", "'k-u1'", "'tx-u1'", "'tx-k1'").Replace(walletBounce("u1", "p-x1", "'w1'", "wallet:w1:hold", "500", "0", "500"))+
			walletStep("withdrawal", "W-x1", "COMPLETED", "returned=500,failure_reason='RETURNED_TO_SENDER'", "returned=500", "journal_id="+journalOf("WALLET_PAYOUT_BOUNCE", "u1", "bounce")),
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
