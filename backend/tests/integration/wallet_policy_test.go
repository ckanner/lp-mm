//go:build integration

package integration

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/walletpolicy"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

// Policies are published the way the console does it: each step under a command of its
// own, with its receipt. test_propose writes down what somebody proposes about the
// current version, test_decide what a second person says, and test_apply writes the
// version itself. Whatever change names there differs from the proposal.
const policyPeople = `CREATE FUNCTION test_command(person text,number text,act text DEFAULT 'WALLET_POLICY_TEST') RETURNS void LANGUAGE sql AS $$
 WITH c AS (INSERT INTO ops_commands(entity_id,actor,operation_id,auth_revision,action,fingerprint) VALUES('issuer',person,number,1,act,repeat('0',64)) RETURNING id)
 INSERT INTO ops_receipts(entity_id,command_id,party,subject_id,account_key,global_access,receipt) SELECT 'issuer',id,'','','',false,jsonb_build_object('operationId',number,'audit','{}'::jsonb) FROM c$$;
CREATE FUNCTION test_version(kind text,item text) RETURNS bigint LANGUAGE sql AS $$
 SELECT coalesce(max(v),0) FROM (SELECT version FROM withdraw_auto_policies WHERE entity_id='issuer' AND kind='WITHDRAW_LIMITS' AND currency=item UNION ALL
  SELECT revision FROM withdraw_fee_policies WHERE entity_id='issuer' AND kind='WITHDRAW_FEES' AND concat_ws('/',rail,charge_bearer)=item UNION ALL
  SELECT version FROM wallet_controls WHERE kind='WALLET_CONTROL' AND control=item) x(v)$$;
CREATE FUNCTION test_propose(person text,number text,kind text,item text,content jsonb,life interval DEFAULT '1 day') RETURNS void LANGUAGE sql AS $$
 SELECT test_command(person,number);
 INSERT INTO wallet_policy_proposals(entity_id,proposal_id,kind,key,expected_version,content,reason,requested_by,expires_at)
  VALUES('issuer',number,kind,item,test_version(kind,item),content,'case-1',person,clock_timestamp()+life)$$;
CREATE FUNCTION test_decide(person text,number text) RETURNS void LANGUAGE sql AS $$
 SELECT test_command(person,number||'-ok');
 UPDATE wallet_policy_proposals SET decided_by=person,decided_at=now(),decision_id=number||'-ok',decision_reason='checked' WHERE proposal_id=number$$;
CREATE FUNCTION test_apply(number text,change jsonb DEFAULT '{}') RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 p wallet_policy_proposals%ROWTYPE;
 row jsonb;
 place text;
BEGIN
 SELECT * INTO STRICT p FROM wallet_policy_proposals WHERE proposal_id=number;
 place:=CASE p.kind WHEN 'WITHDRAW_LIMITS' THEN 'withdraw_auto_policies' WHEN 'WITHDRAW_FEES' THEN 'withdraw_fee_policies' ELSE 'wallet_controls' END;
 row:=p.content||jsonb_build_object('entity_id',p.entity_id,'proposal_id',number,'requested_by',p.requested_by,'approved_by',CASE WHEN NOT p.stop THEN p.decided_by END,'reason',p.reason,'created_at',now(),'changed_at',now())
  ||CASE p.kind WHEN 'WITHDRAW_LIMITS' THEN jsonb_build_object('currency',p.key,'version',test_version(p.kind,p.key)+1)
   WHEN 'WITHDRAW_FEES' THEN jsonb_build_object('rail',split_part(p.key,'/',1),'charge_bearer',nullif(split_part(p.key,'/',2),''),'revision',(SELECT coalesce(max(revision),0)+1 FROM withdraw_fee_policies))
   ELSE jsonb_build_object('control',p.key,'version',test_version(p.kind,p.key)+1) END||change;
 IF p.kind='WALLET_CONTROL' AND test_version(p.kind,p.key)>0 THEN
  UPDATE wallet_controls c SET version=n.version,halted=n.halted,proposal_id=n.proposal_id,requested_by=n.requested_by,approved_by=n.approved_by,reason=n.reason
  FROM jsonb_populate_record(NULL::wallet_controls,row) n WHERE c.control=n.control;
 ELSE
  EXECUTE format('INSERT INTO %1$I SELECT (jsonb_populate_record(NULL::%1$I,$1)).*',place) USING row;
 END IF;
END$$;
CREATE FUNCTION test_publish(number text,kind text,item text,content jsonb) RETURNS void LANGUAGE sql AS $$
 SELECT test_propose('admin',number,kind,item,content);SELECT test_decide('lead',number);SELECT test_apply(number)$$;
CREATE FUNCTION test_stop(number text,kind text,item text,content jsonb,change jsonb DEFAULT '{}') RETURNS void LANGUAGE sql AS $$
 SELECT test_command('admin',number);
 INSERT INTO wallet_policy_proposals(entity_id,proposal_id,kind,key,expected_version,content,stop,reason,requested_by,expires_at,decided_by,decided_at,decision_id,decision_reason)
  VALUES('issuer',number,kind,item,test_version(kind,item),content,true,'case-1','admin',clock_timestamp()+interval '1 day','admin',now(),number,'case-1');
 SELECT test_apply(number,change)$$;`

func policyLimits(single, day, hour, total, cooldown, review string) string {
	return `jsonb_build_object('single_limit','` + single + `','client_day_limit','` + day + `','global_hour_limit','` + hour + `','global_day_limit','` + total + `','target_cooldown_hours','` + cooldown + `','review_single_limit',` + review + `)`
}

func policyFees(fixed, rate, least, most string) string {
	return `jsonb_build_object('fixed_fee','` + fixed + `','fee_rate','` + rate + `','min_amount','` + least + `','max_amount','` + most + `')`
}

// switched is what two people decide about a switch, and halted what one of them does.
func switched(number, control, halted string) string {
	return "SELECT test_publish('" + number + "','WALLET_CONTROL','" + control + "',jsonb_build_object('halted','" + halted + "'))"
}

func halted(number, control string) string {
	return "SELECT test_stop('" + number + "','WALLET_CONTROL','" + control + "','{\"halted\":\"true\"}')"
}

const (
	limitsKind  = "WITHDRAW_LIMITS"
	feesKind    = "WITHDRAW_FEES"
	controlKind = "WALLET_CONTROL"
	reconKind   = "RECON_LIMITS"
)

func limitsOf(single string) string {
	return policyLimits(single, "5000", "10000", "50000", "24", "'2000'")
}

// decided is a proposal that a second person has approved, and written the version of
// with a change.
func decided(number, kind, item, content, change string) string {
	return "SELECT test_propose('admin','" + number + "','" + kind + "','" + item + "'," + content + ");SELECT test_decide('lead','" + number + "');SELECT test_apply('" + number + "','" + change + "')"
}

// The tables themselves let nothing pass that two people have not decided, whoever
// writes them.
func TestPolicyTables(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	fees := policyFees("1", "0.001", "10", "50000")
	d.run(t, policyPeople, "SELECT test_publish('l1','WITHDRAW_LIMITS','USDT',"+limitsOf("1000")+")", "SELECT test_publish('f1','WITHDRAW_FEES','TRC20',"+fees+")",
		switched("c1", "PAYOUT", "false"), "SELECT test_propose('admin','open','WITHDRAW_LIMITS','USDT',"+limitsOf("900")+")", "SELECT test_propose('admin','late','WITHDRAW_LIMITS','USDT',"+limitsOf("800")+",'1 millisecond')",
		"SELECT test_propose('admin','other','WITHDRAW_LIMITS','USD',"+limitsOf("700")+")", "SELECT test_propose('admin','fee','WITHDRAW_FEES','SOL',"+fees+")")
	proposal := "INSERT INTO wallet_policy_proposals(entity_id,proposal_id,kind,key,expected_version,content,reason,requested_by,expires_at,status) SELECT 'issuer','c0','WITHDRAW_LIMITS','USDT',1,jsonb_build_object('a','1'),'case','admin',now()+interval '1 day','PROPOSED'"
	command := "SELECT test_command('admin','c0');"
	direct := "INSERT INTO withdraw_auto_policies(entity_id,currency,version,single_limit,client_day_limit,global_hour_limit,global_day_limit,target_cooldown_hours,review_single_limit,proposal_id,requested_by,approved_by) VALUES('issuer','USDT',2,900,5000,10000,50000,24,2000,"
	stop := func(change string) string {
		return "SELECT test_stop('s1','WITHDRAW_LIMITS','USDT'," + policyLimits("0", "0", "0", "0", "24", "'2000'") + ",'" + change + "')"
	}
	stopped := strings.Replace(stop("{}"), "'24'", "'25'", 1)
	answered := func(by, status string) string {
		return "UPDATE wallet_policy_proposals SET status='" + status + "',decided_by='" + by + "',decided_at=now(),decision_id='open-ok',decision_reason='checked' WHERE proposal_id='open'"
	}
	cases := []refusal{
		// People.
		{"decided by its author", "23514 wallet_policy_proposal_people", "SELECT test_decide('admin','open')"},
		{"decided by its author in capitals", "23514 wallet_policy_proposals_decided_by_check", "SELECT test_decide('Admin','open')"},
		{"decided under the number of the proposal", "23514 wallet_policy_proposal_people", "UPDATE wallet_policy_proposals SET decided_by='lead',decided_at=now(),decision_id='open',decision_reason='checked' WHERE proposal_id='open'"},
		{"decided by nobody", "23514 wallet_policy_proposal_decision", "UPDATE wallet_policy_proposals SET status='REJECTED' WHERE proposal_id='open'"},
		{"decided and left", "LP013 not carried out", "SELECT test_decide('lead','open')"},
		{"decided twice", "LP013 was already decided", "SELECT test_decide('lead','open');SELECT test_command('other','open-no');UPDATE wallet_policy_proposals SET decided_by='other',decision_id='open-no' WHERE proposal_id='open'"},
		{"approved by somebody else", "LP013 nobody has approved this version of withdraw_auto_policies", decided("p1", limitsKind, "USDT", limitsOf("900"), `{"approved_by":"other"}`)},
		{"proposed by somebody else", "LP013 nobody has approved this version of withdraw_auto_policies", decided("p1", limitsKind, "USDT", limitsOf("900"), `{"requested_by":"other"}`)},
		// The person behind a number is the one who has sent the command.
		{"proposed for another", "LP013 somebody else has sent this command", strings.Replace(command, "admin", "other", 1) + proposal},
		{"approved by its author for another", "LP013 somebody else has sent this command", "SELECT test_command('admin','open-ok');" + answered("lead", "PROPOSED") + ";SELECT test_apply('open')"},
		{"refused for another", "LP013 somebody else has sent this command", "SELECT test_command('other','open-ok');" + answered("lead", "REJECTED")},
		{"taken back for its author", "LP013 somebody else has sent this command", "SELECT test_command('other','open-ok');" + answered("admin", "REJECTED")},
		{"a stop for another", "LP013 somebody else has sent this command", "SELECT test_command('other','s1');INSERT INTO wallet_policy_proposals(entity_id,proposal_id,kind,key,expected_version,content,stop,reason,requested_by,expires_at,decided_by,decided_at,decision_id,decision_reason) VALUES('issuer','s1','WALLET_CONTROL','PAYOUT',1,'{\"halted\":\"true\"}',true,'case-1','admin',now()+interval '1 day','admin',now(),'s1','case-1');SELECT test_apply('s1')"},
		// Only a stop ends what others have proposed.
		{"ended without a stop", "LP013 nobody has stopped this", "SELECT test_command('other','open-ok');" + answered("other", "STALE")},
		{"approved and then ended", "LP013 nobody has stopped this", "SELECT test_decide('lead','open');UPDATE wallet_policy_proposals SET status='STALE' WHERE proposal_id='open'"},
		{"ended for another", "LP013 somebody else has sent this command", "SELECT test_command('other','open-ok','WALLET_POLICY_STOP');" + answered("lead", "STALE")},
		{"ended by nobody", "23514 wallet_policy_proposal_decision", "UPDATE wallet_policy_proposals SET status='STALE' WHERE proposal_id='open'"},
		{"ended and then refused", "LP013 was already decided", "SELECT test_command('other','open-ok','WALLET_POLICY_STOP');" + answered("other", "STALE") + ";UPDATE wallet_policy_proposals SET status='REJECTED' WHERE proposal_id='open'"},
		{"ended and carried out", "LP013 nobody has approved this version of withdraw_auto_policies", "SELECT test_command('other','open-ok','WALLET_POLICY_STOP');" + answered("other", "STALE") + ";SELECT test_apply('open')"},
		{"a stop that is ended", "23514 wallet_policy_proposal_stop", command + "INSERT INTO wallet_policy_proposals(entity_id,proposal_id,kind,key,expected_version,content,stop,reason,requested_by,expires_at,decided_by,decided_at,decision_id,decision_reason) VALUES('issuer','c0','WITHDRAW_LIMITS','USDT',1,'{\"a\":\"1\"}',true,'case','admin',now()+interval '1 day','admin',now(),'c0','case');UPDATE wallet_policy_proposals SET status='STALE' WHERE proposal_id='c0'"},
		// Ways around.
		{"version without a decision", "LP013 nobody has approved this version of withdraw_auto_policies", direct + "'open','admin','lead')"},
		{"version of an earlier proposal", "LP013 nobody has approved this version of withdraw_auto_policies", direct + "'l1','admin','lead')"},
		{"version of another series", "LP013 nobody has approved this version of withdraw_auto_policies", "SELECT test_decide('lead','other');" + direct + "'other','admin','lead')"},
		{"version of another kind", "LP013 nobody has approved this version of withdraw_auto_policies", "SELECT test_decide('lead','fee');" + direct + "'fee','admin','lead')"},
		{"version without a proposal", "23503 withdraw_auto_policies_entity_id_proposal_id_fkey", direct + "'none','admin','lead')"},
		{"published by hand", "LP003 write its history", "SELECT test_command('lead','open-ok');UPDATE wallet_policy_proposals SET status='PUBLISHED',published_version=2,decided_by='lead',decided_at=now(),decision_id='open-ok',decision_reason='checked' WHERE proposal_id='open'"},
		{"published from the start", "LP013 cannot start", command + strings.Replace(proposal, "'PROPOSED'", "'PUBLISHED'", 1)},
		{"switch without a proposal", "LP013 nobody has approved this version of wallet_controls", "UPDATE wallet_controls SET version=2,halted=true WHERE control='PAYOUT'"},
		{"content changed", "LP003", "UPDATE wallet_policy_proposals SET content='{\"a\":\"1\"}' WHERE proposal_id='open'"},
		{"proposal removed", "LP003", "DELETE FROM wallet_policy_proposals WHERE proposal_id='open'"},
		// Time and versions.
		{"too late", "LP013 the proposal has expired", "SELECT test_decide('lead','late');SELECT test_apply('late')"},
		{"overtaken", "LP013 another version was published since the proposal", "SELECT test_publish('l2','WITHDRAW_LIMITS','USDT'," + limitsOf("700") + ");SELECT test_decide('lead','open');SELECT test_apply('open')"},
		{"open for longer than a week", "23514 wallet_policy_proposal_life", "SELECT test_propose('admin','p1','WITHDRAW_LIMITS','USDT'," + limitsOf("900") + ",'8 days')"},
		{"a reason of nothing", "23514 wallet_policy_proposals_reason_check", command + strings.Replace(proposal, "'case'", "' '", 1)},
		{"a number in the content", "23514 wallet_policy_proposals_content_text", command + strings.Replace(proposal, "'a','1'", "'a',1", 1)},
		{"no content", "23514 wallet_policy_proposals_content_text", command + strings.Replace(proposal, "'a','1'", "", 1)},
		{"no command", "23503 wallet_policy_proposals_entity_id_proposal_id_fkey", proposal},
		// Stops.
		{"a stop that changes more", "LP013 one person may stop, and change nothing else", stopped},
		{"a stop that says otherwise", "LP013 this is not what was proposed", stop(`{"target_cooldown_hours":25}`)},
		{"a stop with an approval", "LP013 nobody has approved this version of withdraw_auto_policies", stop(`{"approved_by":"lead"}`)},
		{"a stop that is not one", "LP013 one person may stop, and change nothing else", "SELECT test_stop('s1','WITHDRAW_LIMITS','USDT'," + limitsOf("900") + ")"},
		{"a stop that opens", "LP013 one person may stop, and change nothing else", "SELECT test_stop('s1','WALLET_CONTROL','PAYOUT','{\"halted\":\"false\"}')"},
		{"a stop of nothing", "LP013 one person may stop, and change nothing else", "SELECT test_stop('s1','WALLET_CONTROL','WITHDRAWAL','{\"halted\":\"true\"}')"},
		{"a stop of a fee", "23502", "SELECT test_stop('s1','WITHDRAW_FEES','TRC20'," + fees + ")"},
		{"a stop that is refused", "23514 wallet_policy_proposal_stop", command + "INSERT INTO wallet_policy_proposals(entity_id,proposal_id,kind,key,expected_version,content,stop,reason,requested_by,expires_at) VALUES('issuer','c0','WITHDRAW_LIMITS','USDT',1,'{\"a\":\"1\"}',true,'case','admin',now()+interval '1 day')"},
		// Fees that make no sense, whoever has approved them.
		{"a fee that leaves nothing", "23514 withdraw_fee_net", "SELECT test_publish('p1','WITHDRAW_FEES','TRC20'," + policyFees("9", "0.1", "10", "50000") + ")"},
		{"a fee that rounds up to everything", "23514 withdraw_fee_net", "SELECT test_publish('p1','WITHDRAW_FEES','TRC20'," + policyFees("9.999999", "0.00000001", "10", "50000") + ")"},
		{"a fee without a range", "23514 withdraw_fee_range", "SELECT test_publish('p1','WITHDRAW_FEES','TRC20'," + policyFees("1", "0.001", "10", "9.999999") + ")"},
		{"a chain with a bearer", "23514 withdraw_fee_bearer", decided("p1", feesKind, "TRC20", fees, `{"charge_bearer":"SHA"}`)},
		{"a fee by one person", "23514 withdraw_fee_two_people", decided("p1", feesKind, "TRC20", fees, `{"approved_by":"admin"}`)},
		{"a switch by one person", "23514 wallet_control_two_people", decided("p1", controlKind, "PAYOUT", "'{\"halted\":\"true\"}'", `{"approved_by":"admin"}`)},
		{"a fee changed", "LP003", "UPDATE withdraw_fee_policies SET fixed_fee=2"},
		// A column that comes later belongs to the content at once.
		{"a new column", "LP013 this is not what was proposed", "ALTER TABLE withdraw_auto_policies ADD weekend_limit numeric;SELECT test_publish('p1','WITHDRAW_LIMITS','USDT'," + limitsOf("900") + ")"},
		{"a new column of a switch", "LP013 this is not what was proposed", "ALTER TABLE wallet_controls ADD note text;" + switched("p1", "PAYOUT", "true")},
		{"another reason", "LP013 this is not what was proposed", decided("p1", controlKind, "PAYOUT", "'{\"halted\":\"true\"}'", `{"reason":"other"}`)},
		{"the same switch", "LP013 this is not what was proposed", decided("p1", controlKind, "PAYOUT", "'{\"halted\":\"true\"}'", `{"halted":false}`)},
	}
	for column, value := range map[string]string{"single_limit": "900.000001", "client_day_limit": "5000.000001", "global_hour_limit": "9999.999999", "global_day_limit": "50000.000001", "target_cooldown_hours": "23", "review_single_limit": "null"} {
		cases = append(cases, refusal{"limits with another " + column, "LP013 this is not what was proposed", decided("p1", limitsKind, "USDT", limitsOf("900"), `{"`+column+`":`+value+`}`)})
	}
	for column, value := range map[string]string{"fixed_fee": "1.000001", "fee_rate": "0.00100001", "min_amount": "10.000001", "max_amount": "50000.000001"} {
		cases = append(cases, refusal{"fees with another " + column, "LP013 this is not what was proposed", decided("p1", feesKind, "TRC20", fees, `{"`+column+`":`+value+`}`)})
	}
	d.refuse(t, cases)
	// More zeros at the end are the same number.
	d.run(t, decided("p1", limitsKind, "USDT", limitsOf("900"), `{"single_limit":900.000000,"review_single_limit":2000.00}`), stopNow("s1"))
	expect(t, d.b, "(SELECT single_limit=0 AND target_cooldown_hours=24 AND review_single_limit=2000 AND approved_by IS NULL AND version=3 FROM withdraw_auto_policies ORDER BY version DESC LIMIT 1)")
	// Fees share one count, and a series need not have the number before.
	for i, key := range []string{"SOL", "USD_SWIFT/OUR", "USD_SWIFT/SHA", "TRC20", "SOL"} {
		d.run(t, fmt.Sprintf("SELECT test_publish('fees-%d','WITHDRAW_FEES','%s',%s)", i, key, policyFees(fmt.Sprint(i), "0.001", "10", "50000")))
	}
	expect(t, d.b, "(SELECT array_agg(expected_version||'>'||published_version ORDER BY published_version)=ARRAY['0>1','0>2','0>3','0>4','1>5','2>6'] FROM wallet_policy_proposals WHERE kind='WITHDRAW_FEES' AND status='PUBLISHED')")
}

func stopNow(number string) string {
	return "SELECT test_stop('" + number + "','WITHDRAW_LIMITS','USDT'," + policyLimits("0", "0", "0", "0", "24", "'2000'") + ")"
}

// Whoever writes a version is alone with it until the end of the transaction, and whoever
// acts under a switch shares it. These names are also those of the program.
func TestPolicyLocks(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.cashflows(t)
	has := func(lock, mode, sql string) refusal {
		return refusal{lock + " as " + mode, "P0001 has its lock", sql + ";DO $a$ BEGIN IF EXISTS (SELECT FROM pg_locks WHERE pid=pg_backend_pid() AND locktype='advisory' AND granted AND mode='" + mode + "' AND (classid::bigint<<32|objid::bigint)=hashtextextended('" + lock + "',0)) THEN RAISE EXCEPTION 'has its lock'; END IF; END $a$"}
	}
	request := strings.TrimSuffix(walletRequest("W-x1", "client-x1"), ";")
	d.refuse(t, []refusal{
		has("withdraw/quota/issuer/USD", "ExclusiveLock", "SELECT test_publish('a1','WITHDRAW_LIMITS','USD',"+limitsOf("900")+")"),
		has("withdraw/fees/issuer", "ExclusiveLock", "SELECT test_publish('a2','WITHDRAW_FEES','SOL',"+policyFees("1", "0.001", "10", "50000")+")"),
		has("wallet/halt/issuer/WITHDRAWAL", "ExclusiveLock", halted("a3", "WITHDRAWAL")), has("wallet/halt/issuer/PAYOUT", "ExclusiveLock", halted("a4", "PAYOUT")),
		has("wallet/halt/issuer/WITHDRAWAL", "ShareLock", request), has("withdraw/fees/issuer", "ShareLock", request),
		has("withdraw/quota/issuer/USDT", "ExclusiveLock", "SELECT withdraw_limits_now('issuer','USDT')"),
		has("withdraw/client/issuer/w1/USDT", "ExclusiveLock", "SELECT wallet_policy_lock('WITHDRAW_CLIENT','issuer','w1/USDT',true)"),
		has("wallet/halt/issuer/PAYOUT", "ShareLock", strings.Join([]string{request, walletAuto("W-x1"), walletPayout("p1", "W-x1"), walletStep("withdrawal", "W-x1", "DISPATCHING", ""), walletSend("p1")}, ";")),
	})
}

// Whoever has looked at the switch before the stop does not act under it afterwards,
// also where a transaction sees everything as it was when it began.
func TestPolicySnapshot(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.cashflows(t)
	d.run(t, walletRequest("W-x1", "client-x1")+walletAuto("W-x1"), walletPayout("p1", "W-x1"), walletStep("withdrawal", "W-x1", "DISPATCHING", ""))
	for control, act := range map[string]string{"WITHDRAWAL": walletRequest("W-x2", "client-x2"), "PAYOUT": walletSend("p1")} {
		tx, err := d.a.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
		requireOK(t, err)
		var open bool
		requireOK(t, tx.QueryRow(t.Context(), "SELECT NOT halted FROM wallet_controls WHERE control=$1", control).Scan(&open))
		_, err = d.b.Exec(t.Context(), halted("stop-"+control, control))
		requireOK(t, err)
		_, err = tx.Exec(t.Context(), walletSQL(act))
		if failure, ok := errors.AsType[*pgconn.PgError](err); !open || !ok || failure.Code != "40001" {
			t.Errorf("%s after the stop: %v", control, err)
		}
		requireOK(t, tx.Rollback(t.Context()))
	}
	expect(t, d.b, "(SELECT count(*)=1 FROM wallet_withdrawals) AND (SELECT dispatched_at IS NULL FROM wallet_payouts)")
}

// The kinds of the program and the triggers of the database are the same, with the same
// names, series and stops.
func TestPolicyKinds(t *testing.T) {
	d := openTables(t, "00044_hedge_endings")
	rows, err := d.b.Query(t.Context(), `SELECT string_to_array(encode(g.tgargs,'escape'),'\000') FROM pg_trigger g JOIN pg_proc p ON p.oid=g.tgfoid WHERE p.proname='wallet_policy_publish' AND p.pronamespace=current_schema()::regnamespace`)
	requireOK(t, err)
	found, err := pgx.CollectRows(rows, pgx.RowTo[[]string])
	requireOK(t, err)
	there := map[string]string{}
	for _, args := range found {
		there[args[0]] = args[2]
	}
	if len(there) != len(walletpolicy.Kinds) || len(found) != len(there) {
		t.Fatal(there)
	}
	for _, kind := range walletpolicy.Kinds {
		raw, ok := there[kind.Name]
		var stop walletpolicy.Columns
		if raw != "" {
			requireOK(t, json.Unmarshal([]byte(raw), &stop))
		}
		if !ok || !stop.Equal(kind.Stop) || (stop == nil) != (kind.Stop == nil) {
			t.Error(kind.Name, raw)
		}
		for _, key := range kind.Keys {
			d.run(t, "SELECT wallet_policy_lock('"+kind.Name+"','issuer','"+key+"',false)")
		}
	}
	d.refuse(t, []refusal{{"a kind without a lock", "LP014 nothing to lock", "SELECT wallet_policy_lock('CONVERT_TERMS','issuer','USD',true)"}})
}

// The fee that the customer agreed to is that of the database, to the last unit.
func TestPolicyFeeRule(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	kind, _ := walletpolicy.Find(feesKind, "TRC20")
	wire, _ := walletpolicy.Find(feesKind, "USD_ABA")
	for _, c := range []struct {
		kind                         walletpolicy.Kind
		key, least, fixed, rate, fee string
	}{
		{kind, "TRC20", "10", "1", "0.001", "1.01"}, {kind, "TRC20", "10.000001", "0", "0.00000001", "0.000001"}, {kind, "TRC20", "1.000001", "1", "0", "1"},
		{wire, "USD_ABA", "26.01", "26", "0", "26"}, {wire, "USD_ABA", "33.33", "1.5", "0.0015", "1.55"}, {wire, "USD_ABA", "100.01", "1.5", "0.0015", "1.66"},
	} {
		var asset, fee string
		asset = "USDT"
		if c.key == "USD_ABA" {
			asset = "USD"
		}
		requireOK(t, d.b.QueryRow(t.Context(), "SELECT trim_scale(withdraw_fee($1,$2::text::numeric,$3::text::numeric,$4::text::numeric))::text", asset, c.least, c.fixed, c.rate).Scan(&fee))
		most := "100000"
		if _, err := c.kind.Check(c.key, walletpolicy.Columns{"fixed_fee": &c.fixed, "fee_rate": &c.rate, "min_amount": &c.least, "max_amount": &most}); fee != c.fee || err != nil {
			t.Error(c.key, c.least, fee, err)
		}
	}
}

// policyDesk is two people who decide, one who may only stop, and one who only reads.
type policyDesk struct {
	*walletTables
	store         *postgres.Store
	ann, ben      *staff
	guard, viewer *staff
}

func openPolicies(t *testing.T) *policyDesk {
	t.Helper()
	d := openTables(t, "00044_hedge_endings")
	d.run(t, policyPeople)
	out := &policyDesk{walletTables: d, store: postgres.New(inboxPool(t, d.cfg.RuntimeParams["search_path"]))}
	out.ann, out.ben = d.staff(t, out.store, "policy-a", id.Operator, id.WalletPolicies), d.staff(t, out.store, "policy-b", id.Operator, id.WalletPolicies)
	out.guard, out.viewer = d.staff(t, out.store, "duty", id.Operator, id.WalletStops), d.staff(t, out.store, "viewer", id.OpsReader, id.WalletPayoutsRead)
	return out
}

func columns(t *testing.T, raw string) (out walletpolicy.Columns) {
	t.Helper()
	requireOK(t, json.Unmarshal([]byte(raw), &out))
	return out
}

func policyNumber(kind string) string { return kind + "-" + strings.ToLower(rand.Text()) }

const (
	limitsJSON = `{"client_day_limit":"5000","global_day_limit":"50000","global_hour_limit":"10000","review_single_limit":null,"single_limit":"1000.5","target_cooldown_hours":"24"}`
	feesJSON   = `{"fee_rate":"0.001","fixed_fee":"1","max_amount":"50000","min_amount":"10"}`
	reconJSON  = `{"booked_ahead_seconds":null,"confirming_lag_seconds":"600","cost_listed_seconds":null,"health_seconds":"300","kyt_pending_seconds":"3600","payout_listed_seconds":null,"platform_unclaimed_seconds":null,"return_listed_seconds":null,"statement_seconds":"43200","window_seconds":"7200","zone":"Asia/Hong_Kong"}`
	openJSON   = `{"halted":"false"}`
	haltJSON   = `{"halted":"true"}`
	zeroJSON   = `{"client_day_limit":"0","global_day_limit":"0","global_hour_limit":"0","review_single_limit":null,"single_limit":"0","target_cooldown_hours":"24"}`
)

func proposed(t *testing.T, kind, key, version, content string) ops.PolicyProposal {
	t.Helper()
	return ops.PolicyProposal{OperationID: policyNumber("propose"), Kind: kind, Key: key, ExpectedVersion: version, Content: columns(t, content), Reason: "case 7"}
}

func answerTo(number, consent string) ops.PolicyDecision {
	return ops.PolicyDecision{OperationID: policyNumber("decide"), ProposalID: number, Consent: consent, Reason: "compared"}
}

func stopOf(kind, key string) ops.PolicyStop {
	return ops.PolicyStop{OperationID: policyNumber("stop"), Kind: kind, Key: key, Reason: "on duty"}
}

// does sends a command that has a receipt with this status, or is refused with this code.
func (s *staff) does(t *testing.T, c ops.Command, want string) ops.Receipt {
	t.Helper()
	data, err := s.send(t, ops.Request{Command: c})
	got, _ := data.(ops.Receipt)
	if code := consoleCode(err); err != nil && code != want || err == nil && got.Status != want {
		t.Fatalf("%s: want %s, got %q %+v", s.user.Principal, want, code, got)
	}
	return got
}

// publishes is one version that both have decided about.
func (d *policyDesk) publishes(t *testing.T, kind, key, version, content string) ops.PolicyProposal {
	t.Helper()
	c := proposed(t, kind, key, version, content)
	d.ann.does(t, c, ops.PolicyProposed)
	d.ben.does(t, answerTo(c.OperationID, ops.Agree), ops.PolicyPublished)
	return c
}

func (s *staff) policy(t *testing.T, kind, key string) ops.WalletPolicy {
	t.Helper()
	page := s.asks(t, ops.Request{Query: ops.Query{Resource: "wallet-policies"}}, "").(ops.WalletPolicyPage)
	i := slices.IndexFunc(page.Items, func(p ops.WalletPolicy) bool { return p.Kind == kind && p.Key == key })
	if i < 0 || len(page.Items) != 11 {
		t.Fatal(kind, key, page)
	}
	return page.Items[i]
}

func (s *staff) proposals(t *testing.T, q ops.Query) ops.WalletProposalPage {
	t.Helper()
	q.Resource = "wallet-proposals"
	return s.asks(t, ops.Request{Query: q}, "").(ops.WalletProposalPage)
}

// Two people publish, for every kind. Until then nothing applies and no number is shown.
func TestPolicyPeople(t *testing.T) {
	d := openPolicies(t)
	for _, c := range []struct{ kind, key, content string }{{limitsKind, "USD", limitsJSON}, {feesKind, "USD_SWIFT/SHA", feesJSON}, {feesKind, "SOL", feesJSON}, {controlKind, "PAYOUT", openJSON}, {reconKind, "WALLET", reconJSON}} {
		before := d.viewer.policy(t, c.kind, c.key)
		if (c.kind == feesKind || c.kind == reconKind) == before.Stoppable || before.Stopped != before.Stoppable || before.Content != nil || before.Version != "0" || before.PublishedAt != nil {
			t.Fatalf("%+v", before)
		}
		in := proposed(t, c.kind, c.key, "0", c.content)
		if got := d.ann.does(t, in, ops.PolicyProposed); got.Audit.OldValue != "" || got.Audit.NewValue != c.content || got.Audit.Version != "0" {
			t.Fatalf("%+v", got.Audit)
		}
		if after := d.viewer.policy(t, c.kind, c.key); !reflect.DeepEqual(after, before) {
			t.Fatalf("%+v", after)
		}
		d.ann.does(t, answerTo(in.OperationID, ops.Agree), "SAME_PERSON")
		got := d.ben.does(t, answerTo(in.OperationID, ops.Agree), ops.PolicyPublished)
		now := d.viewer.policy(t, c.kind, c.key)
		if got.Audit.Version != now.Version || got.Audit.ResourceID != c.kind+":"+c.key || got.Audit.OldValue != "" || got.Audit.NewValue != c.content || got.Audit.Actor != "policy-b" {
			t.Fatalf("%+v", got.Audit)
		}
		if now.Content.Text() != c.content || now.Stopped || now.RequestedBy != "policy-a" || now.ApprovedBy != "policy-b" || now.ProposalID != in.OperationID || now.Reason != in.Reason || now.PublishedAt == nil {
			t.Fatalf("%+v", now)
		}
		d.ben.does(t, answerTo(in.OperationID, ops.Refuse), ops.PolicyDecided)
		d.ben.does(t, answerTo(in.OperationID, ops.Agree), ops.PolicyDecided)
		d.ann.does(t, proposed(t, c.kind, c.key, now.Version, c.content), ops.PolicySame)
	}
	// One person refuses, and the author takes back.
	for _, who := range []*staff{d.ben, d.ann} {
		in := proposed(t, limitsKind, "USD", "1", strings.Replace(limitsJSON, "1000.5", "900", 1))
		d.ann.does(t, in, ops.PolicyProposed)
		who.does(t, answerTo(in.OperationID, ops.Refuse), ops.PolicyRejected)
		d.ben.does(t, answerTo(in.OperationID, ops.Agree), ops.PolicyDecided)
	}
	if got := d.viewer.policy(t, limitsKind, "USD"); got.Version != "1" || got.Content.Text() != limitsJSON {
		t.Fatalf("%+v", got)
	}
	if got := d.viewer.proposals(t, ops.Query{Kind: feesKind, ResourceID: "SOL"}).Items; len(got) != 1 || got[0].Key != "SOL" || got[0].PublishedVersion != "2" {
		t.Fatalf("%+v", got)
	}
	d.ben.does(t, answerTo("nothing", ops.Agree), "NOT_FOUND")
	every := `{"booked_ahead_seconds":"1","confirming_lag_seconds":"2","cost_listed_seconds":"3","health_seconds":"4","kyt_pending_seconds":"5","payout_listed_seconds":"6","platform_unclaimed_seconds":"7","return_listed_seconds":"8","statement_seconds":"9","window_seconds":"10","zone":"UTC"}`
	d.publishes(t, reconKind, "WALLET", "1", every)
	if got := d.viewer.policy(t, reconKind, "WALLET"); got.Version != "2" || got.Content.Text() != every {
		t.Fatalf("%+v", got)
	}
	expect(t, d.b, "(SELECT array_agg(revision||':'||rail||':'||coalesce(charge_bearer,'') ORDER BY revision)=ARRAY['1:USD_SWIFT:SHA','2:SOL:'] FROM withdraw_fee_policies) AND (SELECT NOT halted AND approved_by='policy-b' FROM wallet_controls) AND (SELECT version=1 AND requested_by='policy-a' AND approved_by='policy-b' AND (zone,window_seconds,statement_seconds,health_seconds,kyt_pending_seconds,confirming_lag_seconds)=('Asia/Hong_Kong',7200,43200,300,3600,600) FROM wallet_recon_policies WHERE version=1)")
}

// Who sees the pages, who decides, and who stops.
func TestPolicyRoles(t *testing.T) {
	d := openPolicies(t)
	in, stop := proposed(t, controlKind, "PAYOUT", "0", openJSON), stopOf(controlKind, "WITHDRAWAL")
	approver := d.staff(t, d.store, "approver", id.Operator, id.WalletPayouts)
	compliance := d.staff(t, d.store, "compliance", id.Operator, id.WalletCompliance)
	d.ann.does(t, in, ops.PolicyProposed)
	for who, c := range map[*staff]struct{ reads, decides, stops bool }{d.ben: {true, true, false}, d.guard: {true, false, true}, d.viewer: {true, false, false}, approver: {true, false, false}, compliance: {}} {
		page, writes, halts := "", "NOT_FOUND", ops.PolicyUnchanged
		if !c.reads {
			page = "FORBIDDEN"
		}
		if !c.decides {
			writes = "DENIED"
		}
		if !c.stops {
			halts = "DENIED"
		}
		who.asks(t, ops.Request{Query: ops.Query{Resource: "wallet-policies"}}, page)
		if data := who.asks(t, ops.Request{Query: ops.Query{Resource: "wallet-proposals"}}, page); c.reads {
			want := []string{}
			if c.decides {
				want = []string{ops.Agree, ops.Refuse}
			}
			if got := data.(ops.WalletProposalPage).Items; len(got) != 1 || !reflect.DeepEqual(got[0].Actions, want) {
				t.Errorf("%s %+v", who.user.Principal, got)
			}
		}
		who.does(t, answerTo("nothing", ops.Agree), writes)
		who.does(t, stop, halts)
		if other := proposed(t, controlKind, "WITHDRAWAL", "0", openJSON); !c.decides {
			who.does(t, other, "DENIED")
		}
	}
	for _, c := range []ops.Command{
		proposed(t, "CONVERT_TERMS", "USD", "0", openJSON), proposed(t, controlKind, "USD", "0", openJSON), proposed(t, controlKind, "PAYOUT", "", openJSON), proposed(t, controlKind, "PAYOUT", "00", openJSON), proposed(t, controlKind, "PAYOUT", "-1", openJSON),
		proposed(t, controlKind, "PAYOUT", "0", limitsJSON), answerTo(in.OperationID, "MAYBE"), answerTo("no number", ops.Agree),
	} {
		d.ben.does(t, c, "INVALID_CONFIG")
	}
	d.guard.does(t, stopOf(feesKind, "SOL"), "INVALID_CONFIG")
	d.guard.does(t, stopOf(reconKind, "WALLET"), "INVALID_CONFIG")
	d.guard.does(t, stopOf(controlKind, "SOL"), "INVALID_CONFIG")
}

// Every way in which a proposal is no longer what somebody has approved.
func TestPolicyStale(t *testing.T) {
	d := openPolicies(t)
	d.publishes(t, limitsKind, "USD", "0", limitsJSON)
	lower := func(single string) ops.PolicyProposal {
		return proposed(t, limitsKind, "USD", "1", strings.Replace(limitsJSON, "1000.5", single, 1))
	}
	one, two, three := lower("900"), lower("800"), lower("700")
	d.ann.does(t, one, ops.PolicyProposed)
	d.ann.does(t, two, ops.PolicyProposed)
	d.ann.does(t, three, ops.PolicyProposed)
	state := func(c ops.PolicyProposal, want string, actions ...string) {
		t.Helper()
		items := d.ben.proposals(t, ops.Query{Kind: c.Kind, ResourceID: c.Key}).Items
		i := slices.IndexFunc(items, func(p ops.WalletProposal) bool { return p.ProposalID == c.OperationID })
		if i < 0 || items[i].Status != want || !slices.Equal(items[i].Actions, actions) {
			t.Fatalf("want %s, got %+v", want, items)
		}
	}
	state(two, "PROPOSED", ops.Agree, ops.Refuse)
	d.ben.does(t, answerTo(one.OperationID, ops.Agree), ops.PolicyPublished)
	state(one, "PUBLISHED")
	state(two, "STALE", ops.Refuse)
	_, err := d.ben.send(t, ops.Request{Command: answerTo(two.OperationID, ops.Agree)})
	if failure, ok := errors.AsType[*ops.Failure](err); !ok || failure.Code != "VERSION_CONFLICT" || failure.CurrentVersion != "2" {
		t.Fatal(err)
	}
	d.ann.does(t, lower("600"), "VERSION_CONFLICT")
	// Clearing it away is always possible.
	d.ben.does(t, answerTo(two.OperationID, ops.Refuse), ops.PolicyRejected)
	state(two, "REJECTED")
	d.ann.does(t, answerTo(three.OperationID, ops.Refuse), ops.PolicyRejected)
	state(three, "WITHDRAWN")

	// Another version is published while this approval waits.
	waits := proposed(t, limitsKind, "USD", "2", limitsJSON)
	d.ann.does(t, waits, ops.PolicyProposed)
	err = d.overtakes(t, "SELECT wallet_policy_lock('WITHDRAW_LIMITS','issuer','USD',true)", "SELECT test_publish('quicker','WITHDRAW_LIMITS','USD',"+limitsOf("500")+")", func() error {
		_, err := d.ben.send(t, ops.Request{Command: answerTo(waits.OperationID, ops.Agree)})
		return err
	})
	if failure, ok := errors.AsType[*ops.Failure](err); !ok || failure.Code != "VERSION_CONFLICT" || failure.CurrentVersion != "3" {
		t.Fatal(err)
	}

	// The time ends before the decision, or while it waits.
	d.run(t, "SELECT test_propose('policy-a','short','WITHDRAW_LIMITS','USD',"+limitsOf("400")+",'1 millisecond')", "SELECT test_propose('policy-a','ends','WITHDRAW_LIMITS','USD',"+limitsOf("400")+",'1 second')", "SELECT pg_sleep(0.01)")
	d.ben.does(t, answerTo("short", ops.Agree), ops.PolicyLate)
	if err = d.overtakes(t, "SELECT wallet_policy_lock('WITHDRAW_LIMITS','issuer','USD',false)", "SELECT pg_sleep(1.2)", func() error {
		_, err := d.ben.send(t, ops.Request{Command: answerTo("ends", ops.Agree)})
		return err
	}); consoleCode(err) != ops.PolicyLate {
		t.Fatal(err)
	}
	state(ops.PolicyProposal{OperationID: "short", Kind: limitsKind, Key: "USD"}, "EXPIRED", ops.Refuse)
	d.ben.does(t, answerTo("short", ops.Refuse), ops.PolicyRejected)

	// Two approvals of two proposals about one version, at the same moment.
	for i := range 5 {
		version := d.viewer.policy(t, controlKind, "PAYOUT").Version
		content := []string{openJSON, haltJSON}[i%2]
		a, b := proposed(t, controlKind, "PAYOUT", version, content), proposed(t, controlKind, "PAYOUT", version, content)
		d.ann.does(t, a, ops.PolicyProposed)
		d.ben.does(t, b, ops.PolicyProposed)
		won, lost := both(func() error {
			_, err := d.ben.send(t, ops.Request{Command: answerTo(a.OperationID, ops.Agree)})
			return err
		}, func() error {
			_, err := d.ann.send(t, ops.Request{Command: answerTo(b.OperationID, ops.Agree)})
			return err
		})
		if won != nil || consoleCode(lost) != "VERSION_CONFLICT" {
			t.Fatal(won, lost)
		}
	}
	// One proposal, which another person publishes while its author takes it back.
	for i := range 5 {
		in := proposed(t, limitsKind, "USDT", d.viewer.policy(t, limitsKind, "USDT").Version, strings.Replace(limitsJSON, "1000.5", fmt.Sprint(i+1), 1))
		d.ann.does(t, in, ops.PolicyProposed)
		if won, lost := both(func() error {
			_, err := d.ben.send(t, ops.Request{Command: answerTo(in.OperationID, ops.Agree)})
			return err
		}, func() error {
			_, err := d.ann.send(t, ops.Request{Command: answerTo(in.OperationID, ops.Refuse)})
			return err
		}); won != nil || consoleCode(lost) != ops.PolicyDecided {
			t.Fatal(won, lost)
		}
	}
	expect(t, d.b, "(SELECT version=5 FROM wallet_controls) AND (SELECT count(*)=5 FROM wallet_control_events) AND (SELECT count(*)=5 FROM wallet_policy_proposals WHERE kind='WALLET_CONTROL' AND status='PUBLISHED')")
}

// Whoever has left, or lost the right, proposes nothing any more. Coming back does not
// bring the proposal back, and another right on top changes nothing.
func TestPolicyProposerGone(t *testing.T) {
	d := openPolicies(t)
	in := proposed(t, controlKind, "PAYOUT", "0", openJSON)
	d.ann.does(t, in, ops.PolicyProposed)
	other := d.ann.user
	other.Grants = []string{id.WalletStops}
	requireOK(t, d.ann.update(t, postgres.IdentityChange{Profile: other, Enabled: true, Expected: 1}))
	d.ben.does(t, answerTo(in.OperationID, ops.Agree), kyc.Lapsed)
	requireOK(t, d.ann.update(t, postgres.IdentityChange{Profile: d.ann.user, Enabled: false, Expected: 2}))
	d.ben.does(t, answerTo(in.OperationID, ops.Agree), kyc.Lapsed)
	requireOK(t, d.ann.update(t, postgres.IdentityChange{Profile: d.ann.user, Enabled: true, Expected: 3}))
	d.ben.does(t, answerTo(in.OperationID, ops.Agree), kyc.Lapsed)
	d.ben.does(t, answerTo(in.OperationID, ops.Refuse), ops.PolicyRejected)
	d.run(t, "UPDATE access_users SET last_step=0 WHERE principal='policy-a'")
	d.ann.ticket = d.ann.login(t)
	in = proposed(t, controlKind, "PAYOUT", "0", openJSON)
	d.ann.does(t, in, ops.PolicyProposed)
	other.Grants = []string{id.WalletPolicies, id.WalletStops}
	requireOK(t, d.ann.update(t, postgres.IdentityChange{Profile: other, Enabled: true, Expected: 4}))
	d.ben.does(t, answerTo(in.OperationID, ops.Agree), ops.PolicyPublished)
}

// One person stops, whatever the page has shown. Opening again takes two.
func TestPolicyStop(t *testing.T) {
	d := openPolicies(t)
	d.guard.does(t, stopOf(limitsKind, "USD"), ops.PolicyUnchanged)
	expect(t, d.b, "NOT EXISTS (SELECT FROM wallet_policy_proposals)")
	d.publishes(t, limitsKind, "USD", "0", limitsJSON)
	d.publishes(t, controlKind, "PAYOUT", "0", openJSON)
	raise := proposed(t, limitsKind, "USD", "1", strings.Replace(limitsJSON, "1000.5", "2000", 1))
	d.ann.does(t, raise, ops.PolicyProposed)
	for _, c := range []struct{ kind, key, before, after string }{{limitsKind, "USD", limitsJSON, zeroJSON}, {controlKind, "PAYOUT", openJSON, haltJSON}} {
		in := stopOf(c.kind, c.key)
		got := d.guard.does(t, in, ops.PolicyPublished)
		if got.Audit.Version != "2" || got.Audit.OldValue != c.before || got.Audit.NewValue != c.after {
			t.Fatalf("%+v", got.Audit)
		}
		now := d.viewer.policy(t, c.kind, c.key)
		if !now.Stopped || now.Content.Text() != c.after || now.RequestedBy != "duty" || now.ApprovedBy != "" || now.Version != "2" {
			t.Fatalf("%+v", now)
		}
		if again := d.guard.does(t, in, ops.PolicyPublished); !reflect.DeepEqual(again, got) {
			t.Fatalf("%+v", again)
		}
		if again := d.guard.does(t, stopOf(c.kind, c.key), ops.PolicyUnchanged); again.Audit.Version != "2" || again.Audit.OldValue != c.after || again.Audit.NewValue != c.after {
			t.Fatalf("%+v", again.Audit)
		}
	}
	// What was proposed before the stop does not undo it.
	d.ben.does(t, answerTo(raise.OperationID, ops.Agree), "VERSION_CONFLICT")
	history := d.viewer.proposals(t, ops.Query{Kind: limitsKind, ResourceID: "USD", Status: ops.PolicyPublished}).Items
	if len(history) != 2 || !history[0].Stop || history[0].PublishedVersion != "2" || history[0].DecidedBy != "duty" || history[1].Stop {
		t.Fatalf("%+v", history)
	}
	d.publishes(t, controlKind, "PAYOUT", "2", openJSON)
	if now := d.viewer.policy(t, controlKind, "PAYOUT"); now.Stopped || now.Version != "3" || now.ApprovedBy != "policy-b" {
		t.Fatalf("%+v", now)
	}
	// Somebody else publishes while the stop waits. It stops what is there then.
	requireOK(t, d.overtakes(t, "SELECT wallet_policy_lock('WITHDRAW_LIMITS','issuer','USD',true)", "SELECT test_publish('quicker','WITHDRAW_LIMITS','USD',"+policyLimits("1", "2", "3", "4", "48", "'5'")+")", func() error {
		_, err := d.guard.send(t, ops.Request{Command: stopOf(limitsKind, "USD")})
		return err
	}))
	expect(t, d.b, "(SELECT version=4 AND single_limit=0 AND target_cooldown_hours=48 AND review_single_limit=5 FROM withdraw_auto_policies ORDER BY version DESC LIMIT 1)")
}

// Somebody else has the series for longer than one try. The second one stops it, and when
// that fails too, whoever stops hears that nothing is stopped.
func TestPolicyStopHeld(t *testing.T) {
	d := openPolicies(t)
	d.publishes(t, controlKind, "WITHDRAWAL", "0", openJSON)
	for _, c := range []struct {
		held, least time.Duration
		want        string
		halted      bool
	}{{9 * time.Second, 7 * time.Second, ops.PolicyHeld, false}, {5 * time.Second, 5 * time.Second, "", true}} {
		type answer struct {
			err  error
			took time.Duration
		}
		done, start := make(chan answer, 1), time.Now()
		requireOK(t, pgx.BeginFunc(t.Context(), d.a, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), "SELECT wallet_policy_lock('WALLET_CONTROL','issuer','WITHDRAWAL',false)")
			go func() {
				_, err := d.guard.send(t, ops.Request{Command: stopOf(controlKind, "WITHDRAWAL")})
				done <- answer{err, time.Since(start)}
			}()
			time.Sleep(c.held)
			return err
		}))
		got := <-done
		if got.err != nil && consoleCode(got.err) != c.want || (got.err == nil) != (c.want == "") || got.took < c.least || got.took > 8*time.Second {
			t.Error(c.held, got.err, got.took)
		}
		expect(t, d.b, "(SELECT halted=$1 FROM wallet_controls WHERE control='WITHDRAWAL')", c.halted)
	}
}

// A stop ends whatever was proposed until then, also where nothing was open. Starting
// again takes a new proposal.
func TestPolicyStopEnds(t *testing.T) {
	d := openPolicies(t)
	d.publishes(t, controlKind, "WITHDRAWAL", "0", openJSON)
	d.guard.does(t, stopOf(controlKind, "WITHDRAWAL"), ops.PolicyPublished)
	other := proposed(t, limitsKind, "USD", "0", limitsJSON)
	d.ann.does(t, other, ops.PolicyProposed)
	for control, version := range map[string]string{"PAYOUT": "0", "WITHDRAWAL": "2"} { // Never published, and stopped.
		in, late, stop := proposed(t, controlKind, control, version, openJSON), proposed(t, controlKind, control, version, openJSON), stopOf(controlKind, control)
		d.ann.does(t, in, ops.PolicyProposed)
		d.ben.does(t, late, ops.PolicyProposed)
		d.guard.does(t, stop, ops.PolicyUnchanged)
		_, err := d.ben.send(t, ops.Request{Command: answerTo(in.OperationID, ops.Agree)})
		if failure, ok := errors.AsType[*ops.Failure](err); !ok || failure.Code != "VERSION_CONFLICT" || failure.CurrentVersion != version {
			t.Fatal(control, err)
		}
		d.ben.does(t, answerTo(in.OperationID, ops.Refuse), ops.PolicyDecided)
		d.ann.does(t, answerTo(late.OperationID, ops.Agree), "VERSION_CONFLICT")
		items := d.ben.proposals(t, ops.Query{Kind: controlKind, ResourceID: control, Status: "STALE"}).Items
		if len(items) != 2 || items[0].DecidedBy != "duty" || items[0].DecisionReason != stop.Reason || items[0].DecidedAt == nil || len(items[0].Actions) != 0 || items[1].ProposalID != in.OperationID {
			t.Fatalf("%+v", items)
		}
		if now := d.viewer.policy(t, controlKind, control); !now.Stopped || now.Version != version {
			t.Fatalf("%+v", now)
		}
		// The same stop once more is not a new one.
		in = proposed(t, controlKind, control, version, openJSON)
		d.ann.does(t, in, ops.PolicyProposed)
		d.guard.does(t, stop, ops.PolicyUnchanged)
		d.ben.does(t, answerTo(in.OperationID, ops.Agree), ops.PolicyPublished)
	}
	// A stop that writes a version records it in the same way, and touches no other series.
	in := proposed(t, controlKind, "PAYOUT", "1", haltJSON)
	d.ann.does(t, in, ops.PolicyProposed)
	stop := stopOf(controlKind, "PAYOUT")
	d.guard.does(t, stop, ops.PolicyPublished)
	expect(t, d.b, "(SELECT (status,decided_by,decision_id)=('STALE','duty','"+stop.OperationID+"') FROM wallet_policy_proposals WHERE proposal_id='"+in.OperationID+"')")
	d.guard.does(t, stopOf(limitsKind, "USDT"), ops.PolicyUnchanged)
	d.ben.does(t, answerTo(other.OperationID, ops.Agree), ops.PolicyPublished)
	// Whoever stops may have proposed it too. That is no withdrawal.
	lead := d.staff(t, d.store, "lead", id.Operator, id.WalletPolicies, id.WalletStops)
	in = proposed(t, limitsKind, "USDT", "0", limitsJSON)
	lead.does(t, in, ops.PolicyProposed)
	lead.does(t, stopOf(limitsKind, "USDT"), ops.PolicyUnchanged)
	if got := d.viewer.proposals(t, ops.Query{Kind: limitsKind, ResourceID: "USDT"}).Items; len(got) != 1 || got[0].Status != "STALE" || got[0].DecidedBy != "lead" {
		t.Fatalf("%+v", got)
	}
}

// An approval and a stop at the same moment: whoever is first, it is stopped afterwards.
func TestPolicyStopMeets(t *testing.T) {
	d := openPolicies(t)
	for i := range 12 {
		control := []string{"PAYOUT", "WITHDRAWAL"}[i%2]
		in := proposed(t, controlKind, control, d.viewer.policy(t, controlKind, control).Version, openJSON)
		d.ann.does(t, in, ops.PolicyProposed)
		var approved error
		if first, second := both(func() error {
			_, approved = d.ben.send(t, ops.Request{Command: answerTo(in.OperationID, ops.Agree)})
			return nil
		}, func() error {
			_, err := d.guard.send(t, ops.Request{Command: stopOf(controlKind, control)})
			return err
		}); first != nil || second != nil || approved != nil && consoleCode(approved) != "VERSION_CONFLICT" {
			t.Fatal(first, second, approved)
		}
		if now := d.viewer.policy(t, controlKind, control); !now.Stopped {
			t.Fatalf("%+v", now)
		}
	}
	expect(t, d.b, "NOT EXISTS (SELECT FROM wallet_policy_proposals WHERE status='PROPOSED')")
	// A stop that is under way comes before the approval that waits for it, and before a
	// proposal that is still being written.
	in := proposed(t, controlKind, "PAYOUT", d.viewer.policy(t, controlKind, "PAYOUT").Version, openJSON)
	d.ann.does(t, in, ops.PolicyProposed)
	alone := "SELECT wallet_policy_lock('WALLET_CONTROL','issuer','PAYOUT',true)"
	ends := "SELECT test_command('duty','ends','WALLET_POLICY_STOP');UPDATE wallet_policy_proposals SET status='STALE',decided_by='duty',decided_at=now(),decision_id='ends',decision_reason='on duty' WHERE proposal_id='" + in.OperationID + "'"
	if err := d.overtakes(t, alone, ends, func() error {
		_, err := d.ben.send(t, ops.Request{Command: answerTo(in.OperationID, ops.Agree)})
		return err
	}); consoleCode(err) != "VERSION_CONFLICT" {
		t.Fatal(err)
	}
	requireOK(t, d.overtakes(t, alone, "SELECT 1", func() error {
		_, err := d.ann.send(t, ops.Request{Command: proposed(t, controlKind, "PAYOUT", in.ExpectedVersion, openJSON)})
		return err
	}))
}

// A stream of customers without a gap does not delay a stop, and nobody is still at work
// under the open switch once it is committed.
func TestPolicyStopUnderLoad(t *testing.T) {
	d := openPolicies(t)
	d.publishes(t, controlKind, "WITHDRAWAL", "0", openJSON)
	ctx, cancel := context.WithCancel(t.Context())
	pool := inboxPool(t, d.cfg.RuntimeParams["search_path"])
	var group sync.WaitGroup
	defer group.Wait()
	defer cancel()
	const customers, work = 8, 100 * time.Millisecond
	begun, broken := make(chan bool, customers), make(chan string, customers)
	for i := range customers {
		group.Go(func() {
			time.Sleep(time.Duration(i) * work / customers)
			for first := true; ctx.Err() == nil; first = false {
				err := pgx.BeginFunc(context.WithoutCancel(ctx), pool, func(tx pgx.Tx) error {
					var before, after bool
					if _, err := tx.Exec(t.Context(), "SELECT wallet_policy_lock('WALLET_CONTROL','issuer','WITHDRAWAL',false)"); err != nil {
						return err
					}
					if first {
						begun <- true
					}
					read := "SELECT halted FROM wallet_controls WHERE control='WITHDRAWAL'"
					err := tx.QueryRow(t.Context(), read+" FOR SHARE").Scan(&before) // As the tables do it.
					time.Sleep(work)
					if err = errors.Join(err, tx.QueryRow(t.Context(), read).Scan(&after)); err == nil && before != after {
						err = errors.New("stopped under a customer")
					}
					return err
				})
				if err != nil {
					broken <- err.Error()
					return
				}
			}
		})
	}
	for range customers {
		<-begun
	}
	started := time.Now()
	d.guard.does(t, stopOf(controlKind, "WITHDRAWAL"), ops.PolicyPublished)
	if took := time.Since(started); took > 2*time.Second {
		t.Fatal("the stop waited for", took)
	}
	time.Sleep(2 * work)
	cancel()
	group.Wait()
	select {
	case reason := <-broken:
		t.Fatal(reason)
	default:
	}
}

// Whoever waits for the lock while a version is published goes by that version, for
// every kind.
func TestPolicyTakesEffect(t *testing.T) {
	d := openPolicies(t)
	for _, c := range []struct{ kind, key, first, next, table string }{
		{limitsKind, "USD", limitsJSON, zeroJSON, "withdraw_auto_policies"}, {feesKind, "SOL", feesJSON, strings.Replace(feesJSON, `"1"`, `"2"`, 1), "withdraw_fee_policies"}, {controlKind, "PAYOUT", openJSON, haltJSON, "wallet_controls"},
	} {
		d.publishes(t, c.kind, c.key, "0", c.first)
		var seen int
		requireOK(t, d.overtakes(t, "SELECT test_publish('next-"+c.key+"','"+c.kind+"','"+c.key+"','"+c.next+"')", "SELECT 1", func() error {
			return pgx.BeginFunc(t.Context(), d.b, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), "SELECT wallet_policy_lock($1,'issuer',$2,false)", c.kind, c.key); err != nil {
					return err
				}
				return tx.QueryRow(t.Context(), "SELECT count(*) FROM "+c.table+" WHERE proposal_id=$1", "next-"+c.key).Scan(&seen)
			})
		}))
		if seen != 1 {
			t.Error("the old version of", c.kind)
		}
	}
}

// What was accepted under a fee is paid out under it.
func TestPolicyFeeKeepsAccepted(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.cashflows(t)
	d.run(t, walletRequest("W-x1", "client-x1")+walletAuto("W-x1"), "SELECT test_publish('fees-9','WITHDRAW_FEES','TRC20',"+policyFees("500", "0.5", "2000", "3000")+")",
		"SELECT test_publish('limits-9','WITHDRAW_LIMITS','USDT',"+policyLimits("1", "1", "1", "1", "1", "NULL")+")", walletPayout("p1", "W-x1"), walletStep("withdrawal", "W-x1", "DISPATCHING", ""), walletSend("p1"))
	expect(t, d.b, "(SELECT fee=2 AND requested=1000 AND fee_revision=1 FROM wallet_withdrawals WHERE withdrawal_id='W-x1') AND (SELECT amount=998 FROM wallet_payouts WHERE payout_id='p1')")
}

// A lost answer comes again under the same number, and nobody else gets it.
func TestPolicyReplay(t *testing.T) {
	d := openPolicies(t)
	in := proposed(t, limitsKind, "USD", "0", limitsJSON)
	got := d.ann.does(t, in, ops.PolicyProposed)
	yes := answerTo(in.OperationID, ops.Agree)
	done := d.ben.does(t, yes, ops.PolicyPublished)
	halt := stopOf(limitsKind, "USD")
	ended := d.guard.does(t, halt, ops.PolicyPublished)
	receipt := func(s *staff, number, want string) any {
		t.Helper()
		return s.asks(t, ops.Request{Query: ops.Query{Resource: "operations", ID: number}}, want)
	}
	for who, c := range map[*staff]struct {
		command ops.Command
		answer  ops.Receipt
	}{d.ann: {in, got}, d.ben: {yes, done}, d.guard: {halt, ended}} {
		if again := who.does(t, c.command, c.answer.Status); !reflect.DeepEqual(again, c.answer) {
			t.Errorf("%+v", again)
		}
		if again := receipt(who, c.command.CommandID(), ""); !reflect.DeepEqual(again, c.answer) {
			t.Errorf("%+v", again)
		}
	}
	receipt(d.ben, in.OperationID, "NOT_FOUND")
	receipt(d.viewer, in.OperationID, "NOT_FOUND")
	d.ben.does(t, in, "OPERATION_MISMATCH")
	for _, change := range []func(*ops.PolicyProposal){func(c *ops.PolicyProposal) { c.Reason = "other" }, func(c *ops.PolicyProposal) { c.Key = "USDT" }, func(c *ops.PolicyProposal) { c.Content = columns(t, zeroJSON) }} {
		other := in
		change(&other)
		d.ann.does(t, other, "OPERATION_MISMATCH")
	}
	no := yes
	no.Consent = ops.Refuse
	d.ben.does(t, no, "OPERATION_MISMATCH")
	halt.Key = "USDT"
	d.guard.does(t, halt, "OPERATION_MISMATCH")
	expect(t, d.b, "(SELECT count(*)=2 FROM wallet_policy_proposals) AND (SELECT count(*)=2 FROM withdraw_auto_policies)")
	// Without the right not even the own receipt.
	other := d.ann.user
	other.Grants = []string{id.WalletStops}
	requireOK(t, d.ann.update(t, postgres.IdentityChange{Profile: other, Enabled: true, Expected: 1}))
	d.run(t, "UPDATE access_users SET last_step=0 WHERE principal='policy-a'")
	d.ann.ticket = d.ann.login(t)
	receipt(d.ann, in.OperationID, "FORBIDDEN")
	page := d.viewer.proposals(t, ops.Query{Limit: 1})
	next := d.viewer.proposals(t, ops.Query{Limit: 1, Cursor: page.NextCursor})
	if len(page.Items) != 1 || len(next.Items) != 1 || page.Items[0].ProposalID != halt.OperationID || next.Items[0].ProposalID != in.OperationID || next.NextCursor != "" {
		t.Fatalf("%+v %+v", page, next)
	}
	for _, q := range []ops.Query{{Status: "OPEN"}, {Kind: limitsKind}, {ResourceID: "USD"}, {Kind: limitsKind, ResourceID: "SOL"}, {Limit: 1, Status: ops.PolicyPublished, Cursor: page.NextCursor}} {
		q.Resource = "wallet-proposals"
		d.viewer.asks(t, ops.Request{Query: q}, "INVALID_CONFIG")
	}
}

// The log keeps who changed what, from what, to what and why.
func TestPolicyAudit(t *testing.T) {
	d := openPolicies(t)
	reader := d.staff(t, d.store, "auditor", id.OpsReader, "OPS_CONTEXT", "AUDIT_READ", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS")
	d.run(t, "INSERT INTO budget_heads(entity_id,institution_id,asset,revision,actor,policy) VALUES('issuer','','',1,'admin','{\"Zone\":\"Asia/Shanghai\",\"Currency\":\"USD\",\"Party\":\"issuer\"}')")
	d.publishes(t, feesKind, "USD_SWIFT/OUR", "0", feesJSON)
	d.publishes(t, controlKind, "PAYOUT", "0", openJSON)
	d.guard.does(t, stopOf(controlKind, "PAYOUT"), ops.PolicyPublished)
	d.guard.does(t, stopOf(controlKind, "PAYOUT"), ops.PolicyUnchanged)
	in := proposed(t, controlKind, "PAYOUT", "2", openJSON)
	d.ann.does(t, in, ops.PolicyProposed)
	d.ben.does(t, answerTo(in.OperationID, ops.Refuse), ops.PolicyRejected)
	for _, scope := range []string{"operations", "configuration"} {
		log := func(resource string) (out []string) {
			t.Helper()
			page := reader.asks(t, ops.Request{Query: ops.Query{Resource: "audit-log", Scope: scope, ResourceID: resource}}, "").(ops.AuditLog)
			for _, x := range page.Items {
				out = append(out, strings.Join([]string{x.Section, x.Actor, x.Kind, x.OldValue, x.NewValue, x.Reason, x.Result}, "|"))
			}
			return out
		}
		if got, want := log("WALLET_CONTROL:PAYOUT"), []string{
			"wallet-policy|policy-b|WALLET_POLICY_REJECT|PROPOSED|REJECTED|compared|SUCCESS", "wallet-policy|policy-a|WALLET_POLICY_PROPOSE|" + haltJSON + "|" + openJSON + "|case 7|SUCCESS",
			"wallet-policy|duty|WALLET_POLICY_STOP|" + haltJSON + "|" + haltJSON + "|on duty|SUCCESS", "wallet-policy|duty|WALLET_POLICY_STOP|" + openJSON + "|" + haltJSON + "|on duty|SUCCESS",
			"wallet-policy|policy-b|WALLET_POLICY_APPROVE||" + openJSON + "|compared|SUCCESS", "wallet-policy|policy-a|WALLET_POLICY_PROPOSE||" + openJSON + "|case 7|SUCCESS",
		}; !slices.Equal(got, want) {
			t.Errorf("%s: %q", scope, got)
		}
		if got := log("WITHDRAW_FEES:USD_SWIFT/OUR"); len(got) != 2 {
			t.Errorf("%s: %q", scope, got)
		}
	}
	// A refusal stays in the log of who came in.
	d.ann.does(t, answerTo(in.OperationID, ops.Agree), ops.PolicyDecided)
	expect(t, d.b, "EXISTS (SELECT FROM access_events WHERE principal='policy-a' AND resource='WALLET_POLICY_ADMIN' AND outcome='REJECTED')")
}
