"""Installation owner's offline handoff. There is deliberately no resume operation here."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import secrets
import shutil
import sys

import services as svc
from local_demo import require

# Only the synthetic alpha account, without any private trading channel.
# Independently reconcile inventory against its ledger and block unknown work.
BASE = """
SET LOCAL lock_timeout='1s';
SET LOCAL statement_timeout='3s';
SET LOCAL lpmm.runtime=:'installation';
SET LOCAL search_path=pg_catalog,public;
"""
CUT = """
WITH t AS (SELECT (extract(epoch FROM statement_timestamp())*1000000)::bigint AS now_us),
 cut AS (SELECT s.*,coalesce(nullif(:'at'::bigint,0),t.now_us) AS at_us,t.now_us
 FROM ops_resume_state s CROSS JOIN t
 WHERE entity_id='issuer' AND revision=:'revision'::bigint
 AND s.facts->'nodes'='["simulation-1"]'::jsonb
 AND s.facts->>'holds' IS NULL AND s.facts->>'orders' IS NULL
 AND s.facts->>'brokers' IS NULL AND s.facts->>'reviews' IS NULL
 AND NOT EXISTS(SELECT FROM hedge_recovery_queue WHERE NOT closed)
 AND NOT EXISTS(SELECT FROM hedge_plans p
   WHERE NOT EXISTS(SELECT FROM hedge_withdrawals w WHERE (w.entity_id,w.plan_id)=(p.entity_id,p.id))
   AND NOT EXISTS(SELECT FROM hedge_dispatches d WHERE (d.entity_id,d.plan_id)=(p.entity_id,p.id)))
 AND NOT EXISTS(SELECT FROM venue_orders WHERE state NOT IN ('FILLED','CANCELED','REJECTED'))
 AND NOT EXISTS(SELECT FROM positions WHERE entity_id<>'issuer' OR instrument<>'BTC/USDT')
 AND NOT EXISTS(SELECT FROM ledger_accounts WHERE category IN ('BROKER','BANK')
   OR (category='VENUE' AND (account_key<>'inventory' OR currency NOT IN ('BTC','USDT'))))
 AND (SELECT count(*)=2 FROM hedge_inventory)
 AND (SELECT count(DISTINCT i.asset)=2 FROM hedge_inventory i JOIN ledger_accounts a
   ON (a.entity_id,a.account_key,a.currency)=(i.entity_id,i.ledger_key,i.asset)
   WHERE i.venue='alpha' AND i.entity_id='issuer' AND i.ledger_key='inventory'
   AND NOT i.refresh_required AND a.category='VENUE' AND a.registry_active
   AND a.balance=i.available AND i.available>=0)
 AND EXISTS(SELECT FROM lpmm_runtime_seed WHERE singleton AND keys_hash=:'seed')
 AND public.lpmm_check_schema() AND inet_server_addr() IS NULL AND current_setting('listen_addresses')=''
 AND NOT has_table_privilege('lpmm_app','public.ops_resume_proofs','INSERT')
 AND EXISTS(SELECT FROM access_users WHERE entity_id='issuer' AND principal='finance'
   AND enabled AND NOT locked AND profile->'Grants' ? 'RESUME_SENDING' AND profile->>'TradingLead'='true')),
 valid AS (SELECT *,ops_resume_hash(facts,at_us) AS digest,at_us+120000000 AS deadline
 FROM cut WHERE at_us>=verified_after AND at_us<=now_us AND at_us+120000000>now_us
 AND at_us+120000000<=policy_until)
"""
CAPTURE = "BEGIN READ ONLY;" + BASE + CUT + """
SELECT jsonb_build_object('revision',revision,'digest',digest,'at',at_us,'expires',deadline,
 'btc',(SELECT trim_scale(available)::text FROM hedge_inventory WHERE asset='BTC'),
 'usdt',(SELECT trim_scale(available)::text FROM hedge_inventory WHERE asset='USDT'),
 'net',coalesce((SELECT trim_scale(net)::text FROM positions),'0')) FROM valid;
COMMIT;
"""
APPROVE = "BEGIN;" + BASE + """
SELECT pg_advisory_xact_lock(hashtextextended('lpmm/resume/issuer',0));
""" + CUT + """
INSERT INTO ops_resume_proofs(entity_id,revision,proof,verifier,writer,required,until_us,captured_us,verified_us,fingerprint)
SELECT entity_id,revision,:'proof','offline-review',:'writer',ARRAY['simulation-1'],deadline,at_us,now_us,digest
 FROM valid WHERE digest=:'digest' RETURNING proof;
COMMIT;
"""


def private(path, data):
    with os.fdopen(os.open(path, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600), "wb") as stream:
        stream.write(data)


def read(path):
    require(path.is_file() and not path.is_symlink() and path.stat().st_size <= 4096, "审批文件无效")
    return path.read_bytes()


def node(root, action, data):
    tool = shutil.which("node")
    require(tool, "需要 Node.js")
    return svc.run([tool, Path(__file__).with_name("review-sign.mjs").resolve(), action],
                   root, "独立复核签名未通过", payload=data)


def query(root, sql, revision, stamp="null", **args):
    seed = read(root / "keys.json")
    require(not json.loads(seed).get("SandboxID") and type(revision) is int and revision >= 2,
            "限无测试网配置的本机模拟安装，必须指定停发版本")
    params = dict(installation=root, seed=hashlib.sha256(seed).hexdigest(), revision=revision, at=stamp, **args)
    cmd = svc.sql_command(root, "lpmm_test")
    for k, v in params.items():
        cmd.extend(["-v", f"{k}={v}"])
    data = svc.run(cmd, root, "审批写入失败或已使用", payload=sql.encode()).strip()
    require(data, "等待全部节点停发、核对库存与账本、未决委托、安装权限或审批有效期")
    return data


def capture(root, revision, stamp=None):
    values = json.loads(query(root, CAPTURE, revision, stamp or 0))
    values.update(installation=hashlib.sha256(read(root / "keys.json")).hexdigest(), purpose="LP-MM/resume/local/v1", node="simulation-1", entity="issuer",
                  reviewer=hashlib.sha256(read(root / "review.pub")).hexdigest())
    return json.dumps(values, sort_keys=True, separators=(",", ":")).encode()


def execute(root, action, path, revision=None):
    svc.home(root)
    pub = root / "review.pub"
    if action == "pin":
        private(pub, node(root, "pin", read(path)))
        return "已绑定模拟复核公钥"
    if action == "capture":
        private(path, capture(root, revision))
        return "已导出复核单，120 秒内需完成独立签名、导入和负责人确认"
    require(action == "approve", "审批动作无效")
    body = read(path)
    entry = json.loads(body)
    require(isinstance(entry, dict), "审批材料结构不符")
    signature = read(Path(str(path) + ".sig"))
    node(root, "verify", json.dumps(dict(cert=read(pub).decode(), body=body.decode(), signature=signature.hex())).encode())
    require(body == capture(root, entry["revision"], entry["at"]), "停发后状态变化，请重新核对")
    proof = "review-" + hashlib.sha256(signature).hexdigest()[:32]
    return query(root, APPROVE, entry["revision"], entry["at"], digest=entry["digest"],
                 proof=proof, writer=secrets.token_hex(20)).decode()


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("action", choices=("pin", "capture", "approve"))
    parser.add_argument("path", type=Path)
    parser.add_argument("--revision", type=int)
    args = parser.parse_args()
    try:
        root = Path(os.environ.get("LPMM_DEV_ROOT", svc.PROJECT / ".local/services"))
        print(execute(root, args.action, args.path, args.revision))
    except (svc.LocalError, OSError, ValueError, KeyError, TypeError) as exc:
        sys.exit(str(exc) if isinstance(exc, svc.LocalError) else "模拟审批失败，检查材料或安装目录")
