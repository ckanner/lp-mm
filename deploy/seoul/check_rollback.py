"""Rehearse the Seoul upgrade boundary with the previous release's real program.

Build it from the given commit, then use only a fresh PostgreSQL 19 cluster and
processes created here. Nothing is deployed and no installation is touched.
"""
import argparse
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts"))
import local_demo as local  # noqa: E402
import metrics  # noqa: E402
import services as svc  # noqa: E402
from local_demo import environment, request, require  # noqa: E402

PORTS = {"platform": 8680, "ops": 8681}
HOSTS = {site: f"{site}.localhost:{port}" for site, port in PORTS.items()}
ROLES = ("worker", "platform", "ops")
MIGRATION = ROOT / "backend/db/migrations/00037_wallet_ledger.sql"
REFUSED = "常驻服务未启动，请核对独立数据库、版本"


def previous(commit, work):
    source = subprocess.run(["git", "archive", commit, "backend"], cwd=ROOT, check=True, stdout=subprocess.PIPE).stdout
    with tarfile.open(fileobj=io.BytesIO(source)) as archive:
        archive.extractall(work, filter="data")
    require(len(list((work / "backend/db/migrations").glob("*.sql"))) == 36, "旧版本应内嵌 36 个迁移")
    subprocess.run(["go", "build", "-mod=readonly", "-buildvcs=false", "-o", work / "lpmm", "./cmd/lpmm"],
                   cwd=work / "backend", check=True)
    return work / "lpmm"


def install(root, binary):
    shutil.copy(binary, root / "next")
    (root / "next").replace(root / "lpmm")


def command(root, role):
    args = svc.go_command(root, role)
    if role in PORTS:
        args += [f"--{role}", f"127.0.0.1:{PORTS[role]}", f"--{role}-origin", "https://" + HOSTS[role]]
    return args, local.api_environment(root) if role == "platform" else environment(root)


def refuses(root, label, roles=("migrate", *ROLES)):
    for role in roles:
        args, env = command(root, role)
        done = subprocess.run(args, cwd=root, env=env, stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=20)
        require(done.returncode == 1 and REFUSED in done.stderr, f"{label} {role} 应拒绝启动")
    print(f"{label} 拒绝启动 {'、'.join(roles)}", flush=True)


def sql(root, text, *, denied=None):
    done = subprocess.run(svc.sql_command(root, "lpmm_test"), input=text.encode(), cwd=root,
                          env=environment(root), capture_output=True)
    require((done.returncode != 0 and denied in done.stderr.decode()) if denied else done.returncode == 0,
            "数据库步骤结果不符")
    return done.stdout.decode().strip()


def facts(root):
    return sql(root, """SELECT (SELECT count(*) FROM customer_trades),(SELECT count(*) FROM journals),(SELECT count(*) FROM entries),
 (SELECT md5(string_agg(account_key||currency||balance,',' ORDER BY account_key,currency)) FROM ledger_accounts),
 (SELECT max(version) FROM lpmm_runtime_versions)""").split("|")


class Services:
    """The three roles as separate processes, stopped together."""

    def __init__(self, root):
        self.root, self.procs = root, {}

    def __enter__(self):
        try:
            for role in ROLES:
                args, env = command(self.root, role)
                with (self.root / f"{role}.out").open("wb") as out:
                    self.procs[role] = subprocess.Popen(args, cwd=self.root, env=env, stdin=subprocess.DEVNULL, stdout=out, stderr=out)
                if role in PORTS:
                    local.wait_for(self.root, [self.procs[role]], PORTS[role], HOSTS[role], svc.SITES[role][2])
                else:
                    until = time.monotonic() + 20
                    while b"LPMM_WORKER_READY" not in (self.root / "worker.out").read_bytes():
                        require(self.procs[role].poll() is None and time.monotonic() < until, "任务未就绪")
                        time.sleep(0.1)
        except BaseException:
            self.__exit__()
            raise
        return self

    def __exit__(self, *_):
        for proc in reversed(self.procs.values()):
            proc.terminate()
            proc.wait(timeout=20)

    def call(self, site, path, payload=None, auth=None):
        status, _, body = request(self.root, PORTS[site], HOSTS[site], path, payload, auth)
        return status, json.loads(body) if body else {}

    def live(self):
        return all(self.call(site, svc.SITES[site][2])[0] == 200 for site in PORTS)

    def trade(self, customer, reference):
        status, quote = self.call("platform", "/v1/quotes", {"pair": "BTC/USDT", "side": "BUY", "quantity": "0.05"}, customer)
        if status != 200:
            return status, quote.get("code")
        return self.call("platform", "/v1/orders", {"clientOrderId": reference, "quoteId": quote["quoteId"],
                                                     "quantity": "0.05", "seenPrice": quote["levels"][0]["price"]}, customer)[0], None

    def works(self, customer, operator, reference):
        # A restarted worker needs a moment before it quotes again.
        until = time.monotonic() + 20
        while (result := self.trade(customer, reference)) == (422, "NO_QUOTE") and time.monotonic() < until:
            time.sleep(0.2)
        require(result[0] in (200, 201), f"报价或下单失败 {result}")
        require(self.call("platform", "/v1/orders/by-client-id/" + reference, auth=customer)[0] == 200, "查原单失败")
        require(self.call("ops", "/ops/v1/balances?tab=balances&limit=50", auth=operator)[0] == 200, "运营余额失败")


def sign_in(root, site, role, prefix):
    user = json.loads((root / "users.json").read_bytes())[role]
    status, headers, body = request(root, PORTS[site], HOSTS[site], prefix + "/session/login", local.login_body(user))
    require(status == 200, f"{role} 登录失败")
    ticket = json.loads(body)
    auth = {"Cookie": headers["Set-Cookie"].split(";")[0], "X-CSRF-Token": ticket["csrf"]}
    return {**auth, "X-Account-ID": ticket["account"]} if site == "platform" else auth


def rehearse(root, old, new):
    install(root, old)
    with svc.database(root, create=True):
        svc.tls(root)
        svc.maintenance(root, "migrate")
        svc.maintenance(root, "seed")
        # The single node also carries the tables of its own login service.
        sql(root, (ROOT / "deploy/seoul/access/install.sql").read_text(encoding="utf-8"))
        with Services(root) as run:
            customer, operator = sign_in(root, "platform", "customer", "/v1"), sign_in(root, "ops", "operator", "/ops/v1")
            run.works(customer, operator, "before")
        original, check = facts(root), sql(root, "SELECT pg_get_functiondef('public.lpmm_check_schema()'::regprocedure)")
    shutil.copytree(root / "data", root / "backup", symlinks=True)

    with svc.database(root):
        install(root, new)
        refuses(root, "新程序连接未迁移的 00036 库", ROLES)
        install(root, old)
        with Services(root) as run:
            run.works(customer, operator, "serving")
            install(root, new)
            svc.maintenance(root, "migrate")
            # Schema history is read once per connection. Old sessions go on.
            result = run.trade(customer, "unsafe")
            require(result[0] in (200, 201) and run.live(), f"旧进程在迁移后的行为已变化，须复核文档 {result}")
            sql(root, "SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE usename='lpmm_app'")
            time.sleep(2)
            require(run.trade(customer, "later")[0] == 503 and run.live(), "旧进程换连接后应拒绝业务")
            print("迁移时未停的旧进程：旧连接仍可成交，换连接后业务 503，健康检查始终 200", flush=True)
        install(root, old)
        refuses(root, "旧程序连接 00037 库")
        install(root, new)
        with Services(root) as run:
            run.works(customer, operator, "after")
            require(b"lpmm_database_up 1\n" in metrics.collect(root), "采集失败")
        upgraded = facts(root)

        down = "BEGIN;" + MIGRATION.read_text(encoding="utf-8").split("-- +goose Down")[1] + "COMMIT;"
        # The balance is zero. Its mere existence already blocks the way back.
        sql(root, """INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope)
 VALUES ('issuer','wallet:rollback','CUSTODY','issuer','rollback','USDT','WALLET')""")
        sql(root, down, denied="refusing to drop live wallet accounts")
        sql(root, "SET session_replication_role=replica; DELETE FROM ledger_accounts WHERE account_key='wallet:rollback'")
        require(facts(root) == upgraded, "拒绝降级后账务变化")
        print("有钱包账户时拒绝降级，账务不变", flush=True)
        sql(root, down)
        for label, binary in (("旧程序连接只执行过降级 SQL 的库", old), ("新程序连接同一个库", new)):
            install(root, binary)
            refuses(root, label)
        require(b"lpmm_database_up 0\n" in metrics.collect(root), "采集应报告数据库不可用")
        # Only in this disposable cluster: what a supported command would have to do.
        sql(root, "DELETE FROM lpmm_runtime_versions WHERE version=37")
        install(root, old)
        refuses(root, "旧程序连接又删去版本行的库")
        sql(root, check)
        with Services(root) as run:
            run.works(customer, operator, "downgraded")
        require(facts(root)[4] == "36" and int(facts(root)[0]) == int(upgraded[0]) + 1, "降级后成交丢失")
        print("降级须同时处理对象、版本行与检查函数，三者齐全后旧程序恢复且成交保留", flush=True)

    # The other way back: the cluster as it was copied before the upgrade.
    (root / "data").rename(root / "isolated")
    (root / "backup").rename(root / "data")
    with svc.database(root):
        require(facts(root) == original, "恢复内容与升级前不符")
        with Services(root) as run:
            status, _ = run.call("platform", "/v1/orders/by-client-id/after", auth=customer)
            require(status == 404, "升级后的成交不应存在于旧备份")
            run.works(customer, operator, "restored")
    print("升级前冷备恢复后旧程序正常，升级后的写入全部丢失", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--previous", required=True, help="当前运行版本的 Git 提交")
    commit = parser.parse_args().previous
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="lpmm-rollback-", dir="/tmp") as directory:
        base = Path(directory).resolve()
        (base / "old").mkdir()
        old = previous(commit, base / "old")
        root = svc.home(base / "host", True)
        new = svc.backend(root).rename(base / "new")
        rehearse(root, old, new)


if __name__ == "__main__":
    main()
