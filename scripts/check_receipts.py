"""BG09 disposable local import, restart and real operations browser acceptance."""
from decimal import Decimal
from hashlib import sha256
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

from check_services import sql_command
import local_demo as local
from local_demo import LocalError, environment, require, run
import services as svc

SITE, API = 5474, 8481
HOST = f"ops.localhost:{SITE}"
TEST = svc.WEB / "test/receipt-browser.mjs"


def sql(root, query):
    return run(sql_command(root, "lpmm_test"), root, "核实凭据与账本失败",
               payload=query.encode()).decode().strip()


def balances(root):
    data = sql(root, """SELECT jsonb_agg(jsonb_build_array(entity_id,account_key,currency,balance::text))
                     FROM ledger_accounts""")
    return {(owner, key, asset): Decimal(amount) for owner, key, asset, amount in json.loads(data)}


def cli(root, action, status, body=b"", digest=None):
    result = subprocess.run(svc.go_command(root, "receipt-" + action), cwd=root, env=environment(root),
                            input=body, capture_output=True, timeout=15)
    if not status:
        require(result.returncode == 1 and not result.stdout, f"{action} 未按预期拒绝")
        return
    parts = result.stdout.split()
    require(result.returncode == 0 and len(parts) == 2 and parts[0] == status.encode()
            and re.fullmatch(b"[a-f0-9]{64}", parts[1])
            and (digest is None or parts[1] == digest), f"{action} 回执与预期 {status} 不符")
    return parts[1]


def exercise(root):
    scope = cli(root, "scope", "INSTANCE")
    counter = sql(root, """SELECT account_key FROM ledger_accounts WHERE entity_id='issuer'
         AND owner_key='test-receipt' AND category='CLIENT' AND subaccount='UNALLOCATED' AND currency='USDT'""")
    require(re.fullmatch("A-[a-f0-9]{40}", counter), "临时商户待分配户不唯一")
    samples = json.loads(run([shutil.which("node"), TEST, "samples"], root, "生成独立收款样例失败",
                             payload=json.dumps([scope.decode(), counter]).encode()))
    policy = samples["policy"].encode()
    with (root / "receipt-policy.json").open("xb") as stream:
        stream.write(policy)
    raw = samples["valid"].encode()
    digest = sha256(raw).hexdigest().encode()
    before = balances(root)
    cli(root, "import", None, raw)
    cli(root, "lookup", "NOT_FOUND", digest, digest)
    cli(root, "authorize", "AUTHORIZED", digest=sha256(policy).hexdigest().encode())
    cli(root, "import", None, samples["wrongSigner"].encode())
    cli(root, "import", "IMPORTED", raw, digest)
    cli(root, "import", "REPLAY", raw, digest)
    for name in ("sameReference", "sameProof"):
        rejected = samples[name].encode()
        cli(root, "import", None, rejected)
        lookup = sha256(rejected).hexdigest().encode()
        cli(root, "lookup", "NOT_FOUND", lookup, lookup)
    cli(root, "disable", "DISABLED")
    require(sql(root, "SELECT count(*) FROM lpmm_receipt_imports") == "1", "导入凭据数量不符")
    require(balances(root) == before, "凭据导入或重放改变账本余额")
    print("独立授权、错签拒绝、原件重放、同流水换号与同号换额拒绝通过", flush=True)
    return before, counter, digest, samples["revoked"].encode()


def recheck(root, digest, status, remaining, candidate="-"):
    result = run(svc.go_command(root, "receipt-reconcile"), root, "逐笔收付对账失败",
                 payload=digest.encode()).decode().split()
    require(len(result) == 5 and result[:4] == [status, digest, remaining, candidate]
            and re.fullmatch("P-[a-f0-9]{32}", result[4]), f"对账预期 {status} 未满足")


def funded_trade(root):
    """Use a local order through the real API, without a market or venue flag."""
    with svc.service(root, "worker"), svc.service(root, "platform", ports=(5473, 8480)):
        host = "platform.localhost:5473"
        users = json.loads((root / "users.json").read_bytes())
        code, headers, data = local.request(root, 8480, host, "/v1/session/login", local.login_body(users["customer"]))
        require(code == 200, "客户登录失败")
        ticket = json.loads(data)
        customer = {"Cookie": headers["Set-Cookie"].split(";")[0], "X-CSRF-Token": ticket["csrf"],
                    "X-Account-ID": ticket["account"]}
        order = local.synthetic_trade(root, 8480, host, customer)
        del customer["X-Account-ID"]
        require(local.request(root, 8480, host, "/v1/session/logout", {}, customer)[0] == 204,
                "客户退出失败")
    return order["orderId"]


def settlement_samples(root):
    scope = cli(root, "scope", "INSTANCE")
    counter = sql(root, """SELECT DISTINCT account_key FROM ledger_accounts WHERE entity_id='issuer'
         AND owner_key='client' AND category='CLIENT' AND subaccount='UNALLOCATED' AND currency IN ('BTC','USDT')""")
    require(re.fullmatch("A-[a-f0-9]{40}", counter), "客户待分配户无法唯一确认")
    body = json.dumps([scope.decode(), counter]).encode()
    samples = json.loads(run([shutil.which("node"), TEST, "settlement"], root, "生成双向收付样例失败", payload=body))
    digests = {}
    before = balances(root)
    for row in samples:
        policy = row["policy"].encode()
        (root / "receipt-policy.json").write_bytes(policy)
        cli(root, "authorize", "AUTHORIZED", digest=sha256(policy).hexdigest().encode())
        raw = row["envelope"].encode()
        digest = sha256(raw).hexdigest().encode()
        if row["name"].startswith("bad"):
            cli(root, "import", None, raw)
            cli(root, "lookup", "NOT_FOUND", digest, digest)
            continue
        cli(root, "import", "IMPORTED", raw, digest)
        cli(root, "import", "REPLAY", raw, digest)
        digests[row["name"]] = digest.decode()
        recheck(root, digest.decode(), "PENDING", row["amount"].removeprefix("-"))
    cli(root, "disable", "DISABLED")
    require(balances(root) == before and set(digests) == {"cash-in", "cash-out", "btc-in"},
            "导入未覆盖收付两侧或对账改变余额")
    require(sql(root, """SELECT NOT has_table_privilege('lpmm_receipt','entries','SELECT')
        AND NOT has_table_privilege('lpmm_receipt','cash_evidence','INSERT')
        AND NOT has_table_privilege('lpmm_receipt','settlement_actions','INSERT')
        AND NOT has_table_privilege('lpmm_app','lpmm_receipt_checks','SELECT')
        AND NOT has_table_privilege('lpmm_app','lpmm_receipt_matches','SELECT')
        AND NOT has_column_privilege('lpmm_receipt','registry_recipients','address','SELECT')""") == "t",
            "导入或站点角色权限越界")
    print("收付双向绑定、BTC 原件、地址摘要与版本不符拒绝、只核对未入账通过", flush=True)
    return digests


def closed_trade(root, digests, expected):
    for name in ("cash-in", "cash-out"):
        recheck(root, digests[name], "SETTLED", "0")
    recheck(root, digests["btc-in"], "PENDING", "0.001")
    row = sql(root, """SELECT receive_account,pay_account FROM settlement_status WHERE released
        AND received=receivable AND delivered=payable AND received=3503.5 AND delivered=0.05""")
    receive, pay = row.split("|")
    expected["issuer", "inventory", "USDT"] += Decimal("3503.5")
    expected["issuer", receive, "USDT"] -= Decimal("3503.5")
    expected["issuer", "inventory", "BTC"] -= Decimal("0.05")
    expected["issuer", pay, "BTC"] += Decimal("0.05")
    require(balances(root) == expected, "核销后逐账户余额不一致")
    require(sql(root, """SELECT count(*)=4 AND count(*) FILTER (WHERE effect='RELEASE')=1 AND
        bool_and((revision=4)=released) FROM settlement_actions""") == "t", "释放时点不唯一")
    require(sql(root, """SELECT count(*) FILTER (WHERE result='PARTIAL' AND candidate IS NOT NULL)=2
        AND count(*) FILTER (WHERE result='READY' AND candidate IS NOT NULL)=2
        AND count(*) FILTER (WHERE result='SETTLED')=4
        AND count(*) FILTER (WHERE result='ALLOCATED')=1
        AND count(*) FILTER (WHERE result='UNMATCHED')=2
        FROM lpmm_receipt_checks""") == "t", "重复核对、分次核销或差异审计缺失")
    print("两次收款核销、两次交付核销、末次单次释放及重启后逐户对账通过", flush=True)


def browser(root, order, digests, *, registration_only=False):
    require((order is None and digests is None) if registration_only else bool(order and digests),
            "浏览器场景与订单、核销材料不一致")
    args = [*svc.go_command(root, "ops"), "--ops", f"127.0.0.1:{API}",
            "--ops-origin", f"https://{HOST}", "--ops-proxy", "127.0.0.1"]
    site, env = svc.web_command(root, "ops")
    env.update(LPMM_SITE_PORT=str(SITE), LPMM_SITE_ORIGIN=f"https://{HOST}",
               LPMM_SITE_API=f"https://127.0.0.1:{API}")
    with local.child(args, root, environment(root)) as api, local.child(site, root, env) as web:
        local.wait_for(root, [api, web], API, HOST, "/ops/healthz")
        local.wait_for(root, [api, web], SITE, HOST, "/app")
        cache = Path.home() / ("Library/Caches" if sys.platform == "darwin" else ".cache") / "ms-playwright"
        session = dict(environment(root), LPMM_LOCAL_CERT=str(root / "crt"),
                       PLAYWRIGHT_BROWSERS_PATH=os.environ.get("PLAYWRIGHT_BROWSERS_PATH", str(cache)))
        if os.environ.get("LPMM_CHROME", "1" if Path("/Applications/Google Chrome.app").is_dir() else "0") == "1":
            session["LPMM_CHROME"] = "1"
        user = json.loads((root / "users.json").read_bytes())["operator"]
        subprocess.run([shutil.which("node"), TEST, "registration" if registration_only else "verify"], cwd=root, env=session,
                       input=json.dumps([local.login_body(user), order, digests]).encode(), check=True, timeout=90)
        local.healthy([api, web])


def main():
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="lpmm-receipt-", dir="/tmp") as tmp:
        root = svc.home(Path(tmp).resolve() / "host", True)
        svc.backend(root, fixture=True)
        svc.build_web("ops")
        with svc.database(root, create=True):
            svc.tls(root)
            for action in ("migrate", "migrate", "seed"):
                svc.maintenance(root, action)
            svc.maintenance(root, "onboard", "test-receipt")
            before, counter, digest, revoked = exercise(root)
        with svc.database(root):
            cli(root, "import", None, revoked)
            cli(root, "lookup", "RECORDED", digest, digest)
            require(sql(root, """SELECT result,count(*) FROM lpmm_receipt_events
                    GROUP BY result ORDER BY result""").splitlines() == [
                        "AUTHORIZED|1", "DISABLED|1", "IMPORTED|1", "REJECTED|5", "REPLAY|1"],
                    "凭据授权、导入、拒绝或重放的审计计数不符")
            require(balances(root) == before, "重启、撤权或回查改变账务")
            print("重启后撤权仍有效，按摘要查回和导入审计通过", flush=True)
            order = funded_trade(root)
            before = balances(root)
            digests = settlement_samples(root)
            browser(root, order, digests)
            cli(root, "lookup", "RECORDED", digest, digest)
            require(sql(root, """SELECT count(*) FROM ops_movement_legs
                    WHERE entity_id='issuer' AND proof='receipt-check'""") == "1", "登记笔数错误")
            expected = before.copy()
            expected["issuer", "inventory", "USDT"] += Decimal("1.25")
            expected["issuer", counter, "USDT"] -= Decimal("1.25")
            recheck(root, digest.decode(), "UNMATCHED", "1.25")
        with svc.database(root):
            closed_trade(root, digests, expected)


if __name__ == "__main__":
    try:
        main()
    except (LocalError, OSError, subprocess.SubprocessError) as exc:
        print(str(exc) if isinstance(exc, LocalError) else "收款凭据联验失败", file=sys.stderr)
        sys.exit(1)
