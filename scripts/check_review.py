"""Independent proof, API, worker restart and Prometheus checks. Disposable PG19 only."""
from contextlib import ExitStack
import json
import os
from pathlib import Path
import shutil
import tempfile
import time

import local_demo as local
from local_demo import require
import metrics
from rehearse_local import session
from rehearse_policy import stopped, control
import resume_review as review
import services as svc


def denied(call):
    try:
        call()
    except (local.LocalError, FileExistsError):
        return
    raise local.LocalError("越界审批没有被阻止")


def exercise(root, base):
    tool = [shutil.which("node"), Path(__file__).with_name("review-sign.mjs").resolve()]
    key, wrong, cut = (base / name for name in ("private", "other", "challenge"))

    def signer(action, *args):
        local.run([*tool, action, *args], base, "审批工具执行失败")

    for name in (key, wrong):
        signer("generate", name)
    review.execute(root, "pin", base / "private.pub")
    denied(lambda: review.execute(root, "pin", base / "other.pub"))
    ports = {"platform": (5773, 8780), "ops": (5774, 8781)}
    users = json.loads((root / "users.json").read_bytes())
    with ExitStack() as stack:
        for site in ports:
            stack.enter_context(svc.service(root, site, ports=ports[site]))
        dealer, lead, observer = [stack.enter_context(session(root, users, role, ports=ports))
                                  for role in ("dealer", "operator", "ops-reader")]
        control(dealer("/trader/control"), 1)
        dealer("/trader/halt", {"commandId": "offline-stop"})
        denied(lambda: review.execute(root, "capture", cut, 2))
        with svc.service(root, "worker"):
            snapshot = stopped(dealer, "offline-stop", 2)
            require(b"lpmm_sending_halted 1\n" in metrics.collect(root), "停发未被观测")
            review.execute(root, "capture", cut, 2)
            stale = json.loads(cut.read_bytes())["at"] - 121000000
            denied(lambda: review.capture(root, 2, stale))
            denied(lambda: signer("sign", key, cut, "1", "200000", "0"))
            signer("sign", wrong, cut, "2", "200000", "0")
            denied(lambda: review.execute(root, "approve", cut))
            (base / "challenge.sig").unlink()
            signer("sign", key, cut, "2", "200000", "0")
            proof = review.execute(root, "approve", cut)
            denied(lambda: review.execute(root, "approve", cut))
        with svc.service(root, "worker"):
            require(snapshot == dealer("/trader/control"), "重启改变了停发")
            # A periodic refresh must not invalidate unchanged synthetic inventory.
            time.sleep(5.2)
            data = dict(operationId="resume-approved", expectedVersion="2", proof=proof, reason="独立核对模拟库存及敞口")
            observer("/resume", dict(data, operationId="bad-reader"), want=403, error="FORBIDDEN")
            lead("/resume", dict(data, operationId="bad-proof", proof="missing"), want=404, error="NOT_FOUND")
            result = lead("/resume", data)
            require(result["audit"]["newValue"] == "RUNNING" and result == lead("/resume", data), "恢复不幂等")
            control(dealer("/trader/control"), 3)
            require(b"lpmm_sending_halted 0\n" in metrics.collect(root), "恢复未被观测")
        with svc.service(root, "worker"):
            control(dealer("/trader/control"), 3)
            snapshot = stopped(dealer, "second-stop", 4)
            lead("/resume", dict(data, operationId="old-proof", expectedVersion="4"), want=404, error="NOT_FOUND")
            require(snapshot == dealer("/trader/control"), "旧证明跨代恢复")
            denied(lambda: review.execute(root, "approve", cut))
            review.execute(root, "capture", base / "new", 4)


def check_signals(root):
    cmd = svc.sql_command(root, "lpmm_test")
    local.run(cmd, root, "写入合成行情时点失败", payload=b"""
        INSERT INTO lpmm_runtime_signals(name,observed,state,pending)
        SELECT name||suffix,statement_timestamp()-age,state,false
        FROM (VALUES ('binance',interval '0s','ONLINE'),
                     ('bitstamp',interval '4s','ONLINE'),('kraken',interval '1s','DISCONNECTED')) v(name,age,state)
        CROSS JOIN (VALUES ('-market'),('-market-last-online')) h(suffix)
        WHERE suffix='-market' OR state='ONLINE';
        INSERT INTO lpmm_runtime_signals(name,observed,state,pending) VALUES('testnet-pause',to_timestamp(4000000000.2),'PAUSED',false),
          ('testnet-recon-unconfirmed',statement_timestamp(),'12',false);
        INSERT INTO access_events(entity_id,request_id,site,peer,principal,revision,action,target,resource,outcome,occurred_at,arrived_at)
        SELECT 'issuer','probe','platform','probe',who,0,'HALT','','probe',outcome,statement_timestamp()-age,statement_timestamp()-age-late
        FROM (VALUES ('LOST','dealer',interval '0s',interval '60s'),('LOST','dealer','2h','60s'),('LOST','','0s','60s'),
                     ('OK','dealer','0s','11s'),('OK','dealer','1s','12s'),('OK','dealer','0s','9s'),
                     ('OK','dealer','2h','60s'),('DENIED','dealer','0s','60s')) v(outcome,who,age,late);
    """)
    sample = metrics.collect(root)
    for name, value in (("binance", 1), ("bitstamp", 0), ("kraken", 0)):
        require(f'lpmm_market_up{{venue="{name}"}} {value}\n'.encode() in sample, "三路时效串用")
    require(b'lpmm_market_age_seconds{venue="kraken"} -1' in sample, "无有效行情却显示上次在线")
    require(b"lpmm_reconciliation_differences 4" in sample, "合成对账缺口未暴露")
    require(b"\nlpmm_testnet_paused_until 4000000001\n" in sample, "限流停顿的截止时刻未暴露")
    require(b"\nlpmm_reconciliation_unconfirmed 12\n" in sample, "看到却未入库的差异批次未暴露")
    require(b"\nlpmm_lost_halts 1\n" in sample and b"\nlpmm_late_halts 2\n" in sample, "未生效与迟到的急停未暴露")
    local.run(cmd, root, "结束合成停顿失败", payload=b"UPDATE lpmm_runtime_signals SET observed=statement_timestamp() WHERE name='testnet-pause';")
    require(b"\nlpmm_testnet_paused_until 0\n" in metrics.collect(root), "已结束的停顿仍在显示")


def main():
    os.umask(0o077)
    with tempfile.TemporaryDirectory(dir="/tmp", prefix="lpmm-review-") as tmp:
        base = Path(tmp).resolve()
        root = svc.home(base / "host", True)
        svc.backend(root, fixture=True)
        svc.tls(root)
        with svc.database(root, create=True):
            svc.maintenance(root, "migrate")
            svc.maintenance(root, "seed")
            # Simulate a pre-upgrade installation without changing its migration history.
            cmd = svc.sql_command(root, "lpmm_test")
            local.run(cmd, root, "设置旧版本模拟授权失败",
                      payload=b"GRANT INSERT,UPDATE ON ops_resume_proofs TO lpmm_app;")
            svc.maintenance(root, "migrate")
            for permission in (b"INSERT", b"UPDATE"):
                allowed = local.run(cmd, root, "升级授权核验失败", payload=
                                    b"SELECT has_table_privilege('lpmm_app','ops_resume_proofs','" + permission + b"');")
                require(allowed.strip() == b"f", "升级后仍保留签发权")
            exercise(root, base)
            check_signals(root)
        require(metrics.collect(root).splitlines() == [b"# TYPE lpmm_database_up gauge", b"lpmm_database_up 0"],
                "断库后仍展示业务正常")
    print("独立签署、权限拒绝、停发应答、重启、恢复与再次停发、观测降级通过")


if __name__ == "__main__":
    main()
