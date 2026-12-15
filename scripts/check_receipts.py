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


def browser(root):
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
        subprocess.run([shutil.which("node"), TEST, "verify"], cwd=root, env=session,
                       input=json.dumps(local.login_body(user)).encode(), check=True, timeout=90)
        local.healthy([api, web])


def main():
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="lpmm-receipt-", dir="/tmp") as tmp:
        root = svc.home(Path(tmp).resolve() / "host", True)
        svc.backend(root)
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
            browser(root)
            cli(root, "lookup", "RECORDED", digest, digest)
            require(sql(root, """SELECT count(*) FROM ops_movement_legs
                    WHERE entity_id='issuer' AND proof='receipt-check'""") == "1", "登记笔数错误")
            expected = before.copy()
            expected["issuer", "inventory", "USDT"] += Decimal("1.25")
            expected["issuer", counter, "USDT"] -= Decimal("1.25")
            require(balances(root) == expected, "入账金额、客户待分配款或其他账户余额不符")
            print("逐户余额、单条入账与登记后原摘要查回通过", flush=True)


if __name__ == "__main__":
    try:
        main()
    except (LocalError, OSError, subprocess.SubprocessError) as exc:
        print(str(exc) if isinstance(exc, LocalError) else "收款凭据联验失败", file=sys.stderr)
        sys.exit(1)
