//go:build integration

package integration

import (
	"testing"
)

// Policies are published the way the console does it: each step under a command of its
// own, with its receipt. test_propose writes down what somebody proposes about the
// current version, test_decide what a second person says, and test_apply writes the
// version itself. Whatever change names there differs from the proposal.
const policyPeople = `CREATE FUNCTION test_command(person text,number text) RETURNS void LANGUAGE sql AS $$
 WITH c AS (INSERT INTO ops_commands(entity_id,actor,operation_id,auth_revision,action,fingerprint) VALUES('issuer',person,number,1,'WALLET_POLICY_TEST',repeat('0',64)) RETURNING id)
 INSERT INTO ops_receipts(entity_id,command_id,party,subject_id,account_key,global_access,receipt) SELECT 'issuer',id,'','','',false,jsonb_build_object('operationId',number,'audit','{}'::jsonb) FROM c$$;
CREATE FUNCTION test_version(kind text,item text) RETURNS bigint LANGUAGE sql AS $$
 SELECT coalesce(max(v),0) FROM (SELECT version FROM withdraw_auto_policies WHERE kind='WITHDRAW_LIMITS' AND currency=item UNION ALL
  SELECT revision FROM withdraw_fee_policies WHERE kind='WITHDRAW_FEES' AND concat_ws('/',rail,charge_bearer)=item UNION ALL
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

func TestPolicyTables(t *testing.T) {
	d := openTables(t, "00041_wallet_cashflows")
	d.run(t, policyPeople, "SELECT test_publish('l1','WITHDRAW_LIMITS','USDT',"+policyLimits("1000", "5000", "10000", "50000", "24", "'2000'")+")")
}
