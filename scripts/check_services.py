"""T43 integration check. Start only fresh clusters created by this process."""
import base64
from concurrent.futures import ThreadPoolExecutor
import contextlib
from contextlib import ExitStack
import http.client
import json
import os
import queue
import re
import select
from pathlib import Path
import shutil
import socket
import ssl
import subprocess
import sys
import tempfile
import threading
import time
from urllib.parse import urlencode

sys.path.append(str(Path(__file__).resolve().parents[1] / "deploy"))
import document_stubs as stubs  # noqa: E402
import film  # noqa: E402
import local_demo as local  # noqa: E402
from local_demo import LocalError, require, environment, request, run  # noqa: E402
import release  # noqa: E402
import services as svc  # noqa: E402
from services import sql_command  # noqa: E402

# Separate from both a running developer installation and check_split below.
PORTS = {"platform": (5573, 8580), "ops": (5574, 8581)}
WALLET_PORTS = (5575, 8582)
PLATFORM_PORT = PORTS["platform"][0]
OPS_PORT = PORTS["ops"][0]
PLATFORM_HOST = f"platform.localhost:{PLATFORM_PORT}"
SIGNED_IN = set()


def wallet_tables():
    """The number that the program itself insists on before it starts. There is no second copy to forget."""
    text = (local.BACKEND / "internal/bootstrap/runtime_database.go").read_text(encoding="utf-8")
    found = re.findall(r"SELECT count\(\*\)=(\d+) FROM pg_class c", text)
    require(len(found) == 1, "程序中的钱包表数不是恰好一处")
    return int(found[0])


# The synthetic market needs the test program for the worker, the seed and the
# platform that quotes from it. The other processes run the released program.
RELEASED = "lpmm-release"


def programs(root):
    """Build both. The released one has to pass the check of a release and refuse the synthetic market."""
    svc.backend(root).replace(root / RELEASED)
    release.program((root / RELEASED).read_bytes())
    svc.backend(root, fixture=True)
    for command in (["--local-demo"], ["--runtime", root, "--action", "worker", "--market", "synthetic"]):
        outcome = subprocess.run([root / RELEASED, *command], env=environment(root), cwd=root, timeout=10,
                                 stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
        require(outcome.returncode == 1 and "不含模拟场所" in outcome.stderr.decode(), "发布程序没有拒绝模拟场所")


def released(command):
    return [command[0].with_name(RELEASED), *command[1:]]


def check_service(root, role):
    ports = None if role == "worker" else PORTS[role.removeprefix("web-")]
    return svc.service(root, role, ports=ports)


def problem(body):
    try:
        return json.loads(body)["code"]
    except (ValueError, KeyError, TypeError):
        return "无错误码"


def sign_in(root, role, port, accounts="users.json"):
    # A one time code is spent by its first login. Whether a second login passes
    # depends on the 30 second step, so reuse the session and refuse it always.
    require((root, accounts, role) not in SIGNED_IN, f"{role} 重复登录，请复用已有会话")
    SIGNED_IN.add((root, accounts, role))
    site, prefix = ("ops", "/ops/v1") if role in ("ops-reader", "operator") else ("platform", "/v1")
    host = f"{site}.localhost:{port}"
    user = json.loads((root / accounts).read_bytes())[role]
    code, headers, payload = request(root, port, host, prefix + "/session/login", local.login_body(user))
    require(code == 200 and headers.get("Set-Cookie", "").startswith("__Host-lpmm-"),
            f"{role} 登录失败 HTTP {code} {problem(payload)}")
    ticket = json.loads(payload)
    require(ticket["role"] == role and ticket["principal"] == user["username"], "身份错误")
    auth = {"Cookie": headers["Set-Cookie"].split(";")[0], "X-CSRF-Token": ticket["csrf"]}
    if site == "platform":
        auth["X-Account-ID"] = ticket["account"]
    return auth


def query(root, auth, site, port, path, expected=200):
    code, _, data = request(root, port, f"{site}.localhost:{port}", path, headers=auth)
    require(code == expected, f"{site} {path.split('?')[0]} HTTP {code}，预期 {expected}")
    return json.loads(data) if code == 200 else None


def ledger(root, auth, port):
    result = query(root, auth, "ops", port, "/ops/v1/balances?tab=balances&limit=50")
    fields = ("party", "ledgerKey", "currency", "amount", "openIn", "openOut", "used", "limit")
    require(result["items"], "余额表为空")
    return sorted(tuple(str(item[k]) for k in fields) for item in result["items"])


def refused(root, command, extra=None):
    outcome = subprocess.run(command, env={**environment(root), **(extra or {})}, cwd=root, timeout=10, stdin=subprocess.DEVNULL,
                             stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    require(outcome.returncode == 1, "应被拒绝的进程未失败关闭")


def check_registry(root):
    args = sql_command(root, "lpmm_app")
    sql = b"""
BEGIN;
SELECT NOT has_column_privilege('ledger_accounts','balance','UPDATE')
   AND NOT has_column_privilege('ledger_accounts','balance','INSERT')
   AND NOT has_column_privilege('ledger_accounts','id','UPDATE')
   AND has_column_privilege('ledger_accounts','business_scope','INSERT')
   AND NOT has_column_privilege('ledger_accounts','business_scope','UPDATE');
INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency)
VALUES ('issuer','service-check','FEE','issuer','service-check','USDT');
INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency,business_scope)
VALUES ('issuer','wallet:service-check','CUSTODY','issuer','service-check','USDT','WALLET');
UPDATE ledger_accounts SET registry_active=false,registry_revision=registry_revision+1,
 registry_updated_at=clock_timestamp() WHERE account_key='service-check' AND registry_active AND balance=0
 RETURNING NOT registry_active AND registry_revision=2;
ROLLBACK;
"""
    require(run(args, root, "账户新增与停用失败", payload=sql).splitlines() == [b"t", b"t"],
            "账户停用权限或金额列保护不符")


def check_wallet_roles(root):
    # Ask as the role itself. The grant list alone does not show who is refused.
    tables = run(sql_command(root, "lpmm_test"), root, "钱包表清单读取失败", payload=b"""
SELECT relname FROM pg_class WHERE relnamespace='public'::regnamespace AND relkind='r'
 AND relname ~ '^(wallet|kyc|channel|withdraw)_' ORDER BY 1;
""").decode().split()
    require(len(tables) == wallet_tables(), "钱包业务表数量不符")
    attempts = [("lpmm_app", f"DELETE FROM {name} WHERE false") for name in tables]
    attempts += [("lpmm_receipt", f"SELECT count(*) FROM {name}") for name in tables]
    attempts += [("lpmm_app", sql) for sql in (
        "UPDATE wallet_users SET uid=uid WHERE false", "UPDATE wallet_withdrawals SET requested=requested WHERE false",
        "UPDATE wallet_payouts SET amount=amount WHERE false", "UPDATE channel_transfers SET line_index=line_index WHERE false",
        "UPDATE channel_cases SET rounds=rounds WHERE false", "UPDATE channel_own_receivers SET vault=vault WHERE false",
        "UPDATE channel_facts SET subject=subject WHERE false", "UPDATE channel_fact_seals SET name=name WHERE false",
        "UPDATE withdraw_auto_policies SET single_limit=single_limit WHERE false", "UPDATE withdraw_fee_policies SET fixed_fee=fixed_fee WHERE false",
        "UPDATE wallet_policy_proposals SET content=content WHERE false", "UPDATE wallet_control_events SET halted=halted WHERE false",
        "UPDATE wallet_key_versions SET closed_at=NULL WHERE false",
        "INSERT INTO wallet_key_versions(table_name,key_column,key_version,registered_by,reference) VALUES('wallet_beneficiaries','target_key_version',2,'x','x')",
        "INSERT INTO channel_requests(entity_id,request,used_for) VALUES('issuer','x','channel_cases.propose_request')")]
    # A temporary table could stand in for a real one, or carry a trigger that writes history.
    attempts += [(role, "CREATE TEMP TABLE wallet_controls(entity_id text)") for role in ("lpmm_app", "lpmm_receipt")]
    attempts += [("lpmm_app", "PERFORM public.wallet_control_log()")]
    for role in ("lpmm_app", "lpmm_receipt"):
        asked = [sql for user, sql in attempts if user == role]
        body = "\n".join(f"""DO $$ BEGIN {sql if not sql.startswith("SELECT") else "PERFORM" + sql[6:]};
 RAISE EXCEPTION 'permitted'; EXCEPTION WHEN insufficient_privilege THEN NULL; END $$;""" for sql in asked)
        run(sql_command(root, role), root, f"{role} 的钱包表权限过宽", payload=body.encode())
    readable = "\n".join(f"SELECT count(*)>=0 FROM {name};" for name in tables)
    require(set(run(sql_command(root, "lpmm_app"), root, "钱包表读取失败", payload=readable.encode()).split()) == {b"t"},
            "钱包表读取权限不符")


def quote(root, customer, *, live):
    status, _, body = request(root, PLATFORM_PORT, PLATFORM_HOST, "/v1/quotes",
                              {"pair": "BTC/USDT", "side": "BUY", "quantity": "0.05"}, customer)
    if live:
        require(status == 200 and json.loads(body).get("quoteId"), "首帧就绪后未恢复报价")
        return json.loads(body)["quoteId"]
    else:
        require(status == 422 and json.loads(body).get("code") == "NO_QUOTE",
                f"任务中断后的报价状态异常 HTTP {status}")


def lose_lease_while_blocked(root, worker, customer, seen=None):
    # Never use a timing guess to claim the snapshot was already taken.
    # While the test connection owns the row, wait for pg_blocking_pids
    # to identify the application's LockQuoteGuard as our actual waiter.
    args = sql_command(root, "lpmm_test")
    path = "/v1/orders" if seen else "/v1/quotes"
    data = ({"clientOrderId": "during-crash", "quoteId": seen, "quantity": "0.05", "seenPrice": "70070"}
            if seen else {"pair": "BTC/USDT", "side": "BUY", "quantity": "0.05"})

    def wait_for(sql):
        until = time.monotonic() + 2
        while time.monotonic() < until:
            if run(args, root, "锁状态查询失败", payload=sql).strip() == b"t":
                return
            time.sleep(0.02)
        raise LocalError(f"{path} 未观察到预期的数据库锁状态")

    with ThreadPoolExecutor(max_workers=1) as pool, subprocess.Popen(
            args, cwd=root, env=environment(root), stdin=subprocess.PIPE,
            stdout=subprocess.PIPE, stderr=subprocess.DEVNULL) as guard:
        try:
            guard.stdin.write(b"BEGIN; SELECT pg_backend_pid() FROM quote_guards WHERE entity_id='issuer' FOR UPDATE;\n")
            guard.stdin.flush()
            require(select.select([guard.stdout], [], [], 5)[0], "交易锁等待测试未取得专用锁")
            pid = int(guard.stdout.readline())
            pending = pool.submit(request, root, PLATFORM_PORT, PLATFORM_HOST, path, data, customer)
            wait_for(f"""SELECT EXISTS(SELECT FROM pg_stat_activity WHERE usename='lpmm_app'
             AND query LIKE '%LockQuoteGuard%' AND {pid}=ANY(pg_blocking_pids(pid)))""".encode())
            worker.kill()
            worker.wait(timeout=5)
            wait_for(b"""SELECT NOT EXISTS(SELECT FROM pg_locks WHERE locktype='advisory'
             AND classid=0 AND objid=7101072 AND granted) AND EXISTS(SELECT FROM market_heads WHERE active)""")
        finally:
            guard.communicate(b"ROLLBACK;\n", timeout=5)
        status, _, body = pending.result()
        require(status == 422 and json.loads(body).get("code") == "NO_QUOTE",
                f"等待交易锁时失去发布租约，{path} 返回 HTTP {status}")
        print(f"{path} 等待交易锁时失去任务租约，已拒绝并回滚", flush=True)


def check_local(root):
    with svc.database(root, create=True):
        svc.tls(root)
        for action in ("migrate", "seed"):
            svc.maintenance(root, action)
        frozen = [(root / name).read_bytes() for name in ("keys.json", "users.json", "wallet-staff.json")]
        svc.maintenance(root, "onboard", "test-alpha")
        other = (root / "users-test-alpha.json").read_bytes()
        svc.maintenance(root, "onboard", "test-alpha")
        require(other == (root / "users-test-alpha.json").read_bytes(), "开户重放改变登录信息")
        with ExitStack() as stack:
            procs = [stack.enter_context(check_service(root, r)) for r in svc.ROLES]
            local.healthy(procs)
            refused(root, svc.worker_command(root))
            ops = sign_in(root, "operator", OPS_PORT)
            customer = sign_in(root, "customer", PLATFORM_PORT)
            before = ledger(root, ops, OPS_PORT)
            order = local.synthetic_trade(root, PLATFORM_PORT, PLATFORM_HOST, customer)
            after = ledger(root, ops, OPS_PORT)
            require(before != after, "成交前后账务没有变化")
            query(root, ops, "ops", OPS_PORT, "/ops/v1/traces/" + order["orderId"])
            merchant = sign_in(root, "customer", PLATFORM_PORT, "users-test-alpha.json")
            require(merchant["X-Account-ID"] == "test-alpha" and
                    not query(root, merchant, "platform", PLATFORM_PORT, "/v1/orders")["items"], "测试商户订单未隔离")
            # Same client id in another merchant must create a distinct order.
            other_order = local.synthetic_trade(root, PLATFORM_PORT, PLATFORM_HOST, merchant)
            require(other_order["orderId"] != order["orderId"], "跨商户回执混淆")
            after = ledger(root, ops, OPS_PORT)
            local.healthy(procs)
            seen = quote(root, customer, live=True)
            # Abruptly drop our own worker, skipping CloseFeed. The persisted
            # book is still fresh. Its lost lease must block new quotes.
            lose_lease_while_blocked(root, procs[0], customer, seen)
            original = query(root, customer, "platform", PLATFORM_PORT, "/v1/orders/by-client-id/demo-only")
            require(original == order, "任务中断后查证失败")
            quote(root, customer, live=False)
            intent = {"clientOrderId": "after-crash", "quoteId": seen, "quantity": "0.05", "seenPrice": "70070"}
            status, _, body = request(root, PLATFORM_PORT, PLATFORM_HOST, "/v1/orders", intent, customer)
            require(status == 422 and json.loads(body).get("code") == "NO_QUOTE",
                    f"任务中断后持旧报价下单的拒绝结果异常 HTTP {status}")
            intent.update(clientOrderId=order["clientOrderId"], quoteId=order["quoteId"])
            status, _, body = request(root, PLATFORM_PORT, PLATFORM_HOST, "/v1/orders", intent, customer)
            require(status in (200, 201) and json.loads(body) == order, "任务中断后原意图未返回原回执")
            require(ledger(root, ops, OPS_PORT) == after, "任务中断后拒单或重放改变账务")
        print("双站、独立开户、同号隔离、成交与运营穿透通过", flush=True)
    with svc.database(root):
        svc.maintenance(root, "migrate")
        svc.maintenance(root, "seed")
        check_registry(root)
        check_wallet_roles(root)
        require(frozen == [(root / name).read_bytes() for name in ("keys.json", "users.json", "wallet-staff.json")],
                "重启或初始化重放改变了凭证")
        # Neither API depends on its sibling or the worker to read the primary.
        with check_service(root, "web-platform"), check_service(root, "platform"):
            original = query(root, customer, "platform", PLATFORM_PORT, "/v1/orders/by-client-id/demo-only")
            require(original == order, "整库重启后原单回执变化")
            quote(root, customer, live=False)
            with svc.service(root, "worker") as publisher:
                quote(root, customer, live=True)
                lose_lease_while_blocked(root, publisher, customer)
        with check_service(root, "ops"), check_service(root, "web-ops"):
            require(ledger(root, ops, OPS_PORT) == after, "重启后账务变化")
        with svc.service(root, "worker") as worker:
            refused(root, svc.worker_command(root))
            local.healthy([worker])
        print("单一任务进程、重启恢复、原单、余额、两站独立启动通过", flush=True)
    return order, after, customer, ops


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def tcp_cluster(root):
    # This cluster is private to the test. No password, existing service,
    # persistent trust rule or system certificate store is involved.
    openssl = shutil.which("openssl")
    require(openssl, "缺少 openssl")
    run([openssl, "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-sha256", "-days", "1",
         "-subj", "/CN=lpmm_app", "-keyout", "client.key", "-out", "client.crt"],
        root, "生成测试客户端证书")
    port = free_port()
    (root / "data/pg_hba.conf").write_text("hostssl postgres lpmm_app 127.0.0.1/32 cert\n")
    with (root / "data/postgresql.conf").open("a") as cfg:
        cfg.write(f"""
listen_addresses = '127.0.0.1'
port = {port}
ssl = on
ssl_cert_file = '{root}/crt'
ssl_key_file = '{root}/key'
ssl_ca_file = '{root}/client.crt'
ssl_min_protocol_version = 'TLSv1.3'
""")
    return port


def deploy_copy(root, role, port):
    node = root / role
    node.mkdir(mode=0o700)
    for name in ("keys.json", "ca", "client.crt", "client.key"):
        shutil.copy(root / name, node)
    # What is deployed is the released program.
    shutil.copy(root / ("lpmm" if role == "worker" else RELEASED), node / "lpmm")
    if role != "worker":
        for name in ("key", "crt"):
            shutil.copy(root / name, node)
    options = urlencode({"sslmode": "verify-full", "sslrootcert": str(node / "ca"),
                         "sslcert": str(node / "client.crt"), "sslkey": str(node / "client.key")})
    dsn = node / "db"
    dsn.write_text(f"postgresql://lpmm_app@127.0.0.1:{port}/postgres?{options}")
    return node, [*svc.go_command(node, role), "--database-file", dsn]


def answer(root, port, host, path, *, status, code=None, payload=None, headers=None):
    got, _, body = request(root, port, host, path, payload, headers)
    require(got == status and (code is None or problem(body) == code),
            f"{host} {path} 返回 HTTP {got} {problem(body)}，预期 {status} {code or ''}")


def oversize(root, port, host, path, size):
    # Announce the body without sending it. A refusal must not wait for it, and
    # a half written body would turn the answer into a broken pipe.
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    tls.load_verify_locations(cafile=root / "ca")
    tls.minimum_version = ssl.TLSVersion.TLSv1_3
    with contextlib.closing(http.client.HTTPSConnection("127.0.0.1", port, timeout=4, context=tls)) as conn:
        conn.request("POST", path, headers={
            "Host": host, "Origin": f"https://{host}", "Sec-Fetch-Site": "same-origin",
            "Content-Type": "application/json", "Content-Length": str(size)})
        got = conn.getresponse().status
    require(got == 413, f"{host} {path} 声明 {size} 字节返回 HTTP {got}，预期 413")


def partial_body(root, port, host, method, path, size, sent, *, status, after, within):
    # Announce a body, send only a part and wait. An answer that comes at once
    # was decided without the rest. A silent one must end at the read deadline.
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    tls.load_verify_locations(cafile=root / "ca")
    tls.minimum_version = ssl.TLSVersion.TLSv1_3
    head = (f"{method} {path} HTTP/1.1\r\nHost: {host}\r\nOrigin: https://{host}\r\nSec-Fetch-Site: same-origin\r\n"
            f"Content-Type: application/json\r\nContent-Length: {size}\r\n\r\n").encode()
    begun = time.monotonic()
    with socket.create_connection(("127.0.0.1", port), timeout=within + 3) as raw, \
            tls.wrap_socket(raw, server_hostname="127.0.0.1") as peer:
        peer.sendall(head + b"a" * sent)
        reply = b""
        try:
            while chunk := peer.recv(1 << 16):
                reply += chunk
        except ConnectionResetError:
            pass  # The unread body is discarded together with the connection.
        except TimeoutError:
            raise LocalError(f"{method} {path} 连接超过 {within + 3} 秒仍未断开") from None
    spent = time.monotonic() - begun
    line = reply.split(b"\r\n")[0]
    require(line.startswith(b"HTTP/1.1 %d " % status) and reply.count(b"HTTP/1.1 ") == 1 and after <= spent <= within,
            f"{method} {path} 声明 {size} 字节、发送 {sent} 字节后 {spent:.1f} 秒返回 {line.decode('ascii', 'replace')}，预期 {status}")


def check_wallet_bodies(root, port, host):
    login, upload = "/wallet/v1/session/login", "/wallet/v1/recovery/attachments/item-1"
    full, some = 5 << 20, 9000  # Hertz hands over a request after 8 KiB.
    other = f"platform.localhost:{PORTS['platform'][0]}"
    for target, method, path, size, status in (
            (other, "PUT", upload, full, 403), (host, "POST", "/wallet/v1/unknown", full, 404),
            (host, "POST", login, full, 413), (host, "PUT", upload, full + 1, 413), (host, "PUT", upload, full, 503)):
        partial_body(root, port, target, method, path, size, some, status=status, after=0, within=2)
    with ThreadPoolExecutor(max_workers=2) as pool:
        waiting = [pool.submit(partial_body, root, port, host, "POST", login, size, sent, status=408, after=4.5, within=7)
                   for size, sent in ((100, 0), (20000, some))]
        for stalled in waiting:
            stalled.result()
    answer(root, port, host, login, status=503, code="UNAVAILABLE", payload={"value": "a" * (60 << 10)})


def check_wallet_slots(root, port, host, auth):
    # One customer sends slowly. A second attachment is refused at once, a stranger
    # before the body, and leaving frees the slot long before its deadline.
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    tls.load_verify_locations(cafile=root / "ca")
    path = "/wallet/v1/recovery/attachments/00000000-0000-4000-8000-0000000000ff?slot=recoveryIdentity"

    def attach(size, sent, who=auth):
        raw = socket.create_connection(("127.0.0.1", port), timeout=4)
        peer = tls.wrap_socket(raw, server_hostname="127.0.0.1")
        peer.sendall((f"PUT {path} HTTP/1.1\r\nHost: {host}\r\nOrigin: https://{host}\r\nContent-Type: image/png\r\n"
                      + "".join(f"{name}: {value}\r\n" for name, value in who.items())
                      + f"Content-Length: {size}\r\n\r\n").encode())
        with contextlib.suppress(OSError):  # An early answer ends the writing.
            peer.sendall(b"a" * sent)
        return peer

    def answered(peer):
        with contextlib.closing(peer):
            reply = peer.recv(1 << 16).lower()
        return int(reply.split(b" ")[1]), b"\r\nretry-after: 10\r\n" in reply

    # Whoever sends everything without a look at the answer still gets that answer.
    for _ in range(20):
        require(answered(attach(5 << 20, 5 << 20, {})) == (401, False), "提前的应答没有送达")
    for _ in range(2):
        with contextlib.closing(attach(5 << 20, 9000)):
            time.sleep(0.5)
            require(answered(attach(5 << 20, 9000)) == (503, True), "同一客户的第二个附件未立即拒绝")
            require(answered(attach(5 << 20, 9000, {})) == (401, False), "未登录的附件未在读正文前拒绝")
            answer(root, port, host, "/wallet/v1/session", status=200, headers=auth)
        until = time.monotonic() + 3
        # Two bytes are no picture, whatever they are called.
        while (got := answered(attach(2, 2))) != (422, False):
            require(got == (503, True) and time.monotonic() < until, "断开的附件没有归还名额")
            time.sleep(0.05)


def check_documents(root, target, host, auth, bucket, scanner, settings, output, sql):
    """Documents wait in quarantine until the scanner has judged them."""
    good, bad = (b"%PDF-1.7 " + word for word in (b"good sample", stubs.HARMFUL))
    names = {word: f"00000000-0000-4000-8000-0000000000{word}" for word in ("a0", "a1", "a2", "a3")}

    def send(word, slot, body, status=200, method="PUT", media="application/pdf"):
        conn = {**auth, "Content-Type": media}
        query = "" if method == "DELETE" else f"?slot={slot}"
        got, _, reply = raw_request(root, target, host, method, f"/wallet/v1/kyc/attachments/{names[word]}{query}", body, conn)
        require(got == status, f"附件 {slot} HTTP {got} {problem(reply)}，预期 {status}")
        return json.loads(reply) if got == 200 else problem(reply)

    def states():
        rows = sql("SELECT string_agg(scan_status, ',' ORDER BY attachment_id) FROM kyc_attachments WHERE detached_at IS NULL;")
        return rows.decode()

    def settled(want, areas):
        until = time.monotonic() + 15
        while (got := (states(), [name.split("/")[0] for name in bucket.names()])) != (want, areas):
            require(time.monotonic() < until, f"附件检测结果不符 {got}")
            time.sleep(0.1)

    fields = json.loads((svc.PROJECT / "contracts/kyc-fields.json").read_text())
    draft = {"baseRevision": "0", "applicantType": "INDIVIDUAL", "schemaVersion": fields["version"], "fields": {}, "owners": []}
    got, _, reply = request(root, target, host, "/wallet/v1/kyc/draft", draft, auth, "PUT")
    require(got == 200, f"草稿 HTTP {got} {problem(reply)}")
    require(send("a1", "passport", b"<html>", 422) == "ATTACHMENT_INVALID", "伪造的文件未拒绝")
    require(send("a1", "governance", good, 400) == "INVALID_REQUEST", "草稿没有的附件未拒绝")
    require(not bucket.names(), "被拒绝的附件已写入存储")
    first = send("a1", "passport", good)
    require(first["scanStatus"] == "QUARANTINED" and first["size"] == len(good) and send("a1", "passport", good) == first, "重发的附件答复不同")
    require(send("a1", "passport", good + b"!", 409) == "CONFLICT", "同号异内容未拒绝")
    send("a2", "wealthProof", bad)
    send("a3", "chinaIdFront", good)
    send("a3", "", None, 204, "DELETE")
    require(len(bucket.names()) == 3 and all(name.startswith("quarantine/") for name in bucket.names()), "附件没有停在隔离区")
    require(not any(b"sample" in body or b"PDF" in body for body, _ in bucket.objects.values()), "存储里有明文附件")
    # Without a scanner nothing is let through. What the customer took back goes.
    alone = {k: v for k, v in settings.items() if k != "scanner"}
    with documents_process(root, alone, output):
        settled("QUARANTINED,QUARANTINED", ["quarantine", "quarantine"])
        time.sleep(1)
        settled("QUARANTINED,QUARANTINED", ["quarantine", "quarantine"])
    require("未配置病毒扫描器" in output.read_text() and not scanner.seen, "没有扫描器时未提示")
    # The first in line has lost its object. It holds up none of the others.
    before = set(bucket.names())
    send("a0", "selfieWithNote", good)
    lost, = set(bucket.names()) - before
    with bucket.guard:
        del bucket.objects[lost]
    with documents_process(root, settings, output):
        settled("QUARANTINED,CLEAN,REJECTED", ["clean", "quarantine"])
    require("DOCUMENT_STORE_DENIED" in output.read_text(), "缺失的对象没有告警")
    require(sorted(scanner.seen) == sorted((good, bad)), "扫描器收到的内容不符")
    send("a0", "", None, 204, "DELETE")


def check_application(root, target, host, auth, settings, output, sql, secrets):
    """The draft becomes a version once every document has passed, and a refused
    one is followed by the next. The same request always has the same answer."""
    form = json.loads((svc.PROJECT / "contracts/examples/kyc.json").read_text())["forms"]["america"]
    typed = [form["fields"][name] for name in ("passportNumber", "ssn", "phone", "email", "street", "profile", "wealthSource", "birthDate")]
    secrets += typed

    def call(method, path, payload=None, status=200, code=None):
        got, _, reply = request(root, target, host, "/wallet/v1" + path, payload, auth, method)
        require(got == status and (code is None or problem(reply) == code), f"{method} {path} HTTP {got} {problem(reply)}，预期 {status} {code or ''}")
        return json.loads(reply)

    def attach(number, slot):
        path = f"/wallet/v1/kyc/attachments/00000000-0000-4000-8000-0000000000{number}?slot={slot}"
        got, _, reply = raw_request(root, target, host, "PUT", path, b"%PDF-1.7 sample " + number.encode(), {**auth, "Content-Type": "application/pdf"})
        require(got == 200, f"附件 {slot} HTTP {got} {problem(reply)}")

    def checked():
        with documents_process(root, settings, output):
            until = time.monotonic() + 15
            while sql("SELECT count(*) FROM kyc_attachments WHERE scan_status='QUARANTINED' AND deleted_at IS NULL;") != b"0":
                require(time.monotonic() < until, "附件未在时限内检测完")
                time.sleep(0.1)

    empty = call("GET", "/kyc")
    require(empty == {"applicationId": "", "version": 0, "applicantType": "", "status": "UNSUBMITTED", "stages": [],
                      "canResubmit": False, "bankingOpen": False}, "未提交时的进度不符")
    draft = call("GET", "/kyc/draft")
    schema = json.loads((svc.PROJECT / "contracts/kyc-fields.json").read_text())["version"]
    saved = call("PUT", "/kyc/draft", {"baseRevision": draft["revision"], "applicantType": form["applicantType"], "schemaVersion": schema,
                                       "fields": form["fields"], "owners": []})
    ask = {"clientSubmissionId": "submit-1", "applicationId": saved["applicationId"], "revision": saved["revision"]}
    call("POST", "/kyc/submissions", {**ask, "revision": draft["revision"]}, 409, "KYC_STALE")
    # The proof of wealth was found harmful before. Two more were never sent.
    lacking = call("POST", "/kyc/submissions", ask, 422, "KYC_INCOMPLETE")["fields"]
    require(lacking == ["attachments.addressProof", "attachments.selfieWithNote", "attachments.wealthProof"], f"缺少的附件不符 {lacking}")
    for number, slot in (("b1", "wealthProof"), ("b2", "addressProof"), ("b3", "selfieWithNote")):
        attach(number, slot)
    waiting = call("POST", "/kyc/submissions", ask, 409, "ATTACHMENT_PENDING")["fields"]
    require(waiting == ["attachments.addressProof", "attachments.selfieWithNote", "attachments.wealthProof"], f"待检测的附件不符 {waiting}")
    checked()
    first = call("POST", "/kyc/submissions", ask)
    require((first["version"], first["status"], [s["status"] for s in first["stages"]]) == (1, "PENDING_INTERNAL", ["IN_PROGRESS", *["WAITING"] * 3]), "提交结果不符")
    require(call("POST", "/kyc/submissions", ask) == first == call("GET", "/kyc"), "重发的提交答复不同")
    call("POST", "/kyc/submissions", {**ask, "clientSubmissionId": "submit-2"}, 409, "CONFLICT")
    call("PUT", "/kyc/draft", {"baseRevision": saved["revision"], "applicantType": form["applicantType"], "schemaVersion": schema, "fields": {}, "owners": []}, 409, "CONFLICT")
    require(call("GET", "/session")["kycStatus"] == "PENDING_INTERNAL", "提交后会话中的开户状态不符")
    # Nobody can review yet, so the owner of the database refuses this version.
    sql(f"""BEGIN; UPDATE kyc_applications SET status='REJECTED_INTERNAL',revision=2 WHERE application_id='{ask["applicationId"]}';
 INSERT INTO kyc_review_events(entity_id,application_id,version,revision,actor,source,from_status,to_status,reason_code,customer_reason,request_id,reference)
 SELECT entity_id,application_id,version,2,'check','OPERATOR','PENDING_INTERNAL','REJECTED_INTERNAL','TEST','Send the passport again.','check-1','check' FROM kyc_applications; COMMIT;""")
    refused = call("GET", "/kyc")
    require((refused["status"], refused["rejectionReason"], refused["stages"][0]["status"]) == ("REJECTED_INTERNAL", "Send the passport again.", "REJECTED"), "被拒原因未送达客户")
    require(refused["canResubmit"] is True and first["canResubmit"] is False and refused["bankingOpen"] is False, "能否重提或银行开户是否开放不符")
    attach("b4", "passport")
    checked()
    second = call("POST", "/kyc/submissions", {**ask, "clientSubmissionId": "submit-3"})
    require((second["version"], second["status"]) == (2, "PENDING_INTERNAL") and "rejectionReason" not in second, "重提没有产生新版本")
    require(call("POST", "/kyc/submissions", ask) == first and call("GET", "/kyc") == second, "重提改变了首次提交的答复")
    require(sql("""SELECT string_agg(version || right(attachment_id, 2), ',' ORDER BY version, attachment_id) FROM kyc_application_attachments;""") == b"1a1,1b1,1b2,1b3,2b1,2b2,2b3,2b4",
            "两个版本的附件不符")
    kept = sql("""SELECT concat((SELECT jsonb_agg(d) FROM kyc_drafts d), (SELECT jsonb_agg(a) FROM kyc_applications a),
 (SELECT jsonb_agg(t) FROM kyc_attachments t), (SELECT jsonb_agg(e) FROM kyc_review_events e));""").decode()
    require(ask["applicationId"] in kept and not any(value in kept for value in typed), "库中有明文开户资料")


def check_channels(root, settings, output, sql):
    """Without an account at the provider of identity reviews the released process
    says so and leaves the applications alone. Nothing answers in its place."""
    alone = {k: v for k, v in settings.items() if k in ("currentKey", "keys", "documents")}
    before = sql("SELECT string_agg(k::text, '|' ORDER BY version) FROM kyc_applications k;")
    with documents_process(root, alone, output, "wallet-channels"):
        until = time.monotonic() + 15
        while (got := sql("SELECT string_agg(concat_ws(' ', provider, channel, status, error_code), ',') FROM channel_health;")) != b"sumsub KYC UNKNOWN NOT_CONFIGURED":
            require(time.monotonic() < until, f"没有凭据时未记下原因 {got}")
            time.sleep(0.1)
    require("未配置身份核验渠道的凭据" in output.read_text(), "没有凭据时日志未提示")
    require(sql("SELECT string_agg(k::text, '|' ORDER BY version) FROM kyc_applications k;") == before and sql("SELECT count(*) FROM wallet_provisioning_steps;") == b"0",
            "没有凭据时仍动了申请")


@contextlib.contextmanager
def documents_process(root, settings, output, action="wallet-documents"):
    path = root / f"{action}.json"
    path.write_text(json.dumps(settings))
    path.chmod(0o600)
    with output.open("ab") as log, subprocess.Popen(
            [*released(svc.go_command(root, action)), "--wallet-file", path], cwd=root, env=environment(root),
            start_new_session=True, stdin=subprocess.DEVNULL, stdout=log, stderr=log) as proc:
        try:
            yield
            require(proc.poll() is None, f"{action} 提前退出")
        finally:
            proc.terminate()
            try:
                code = proc.wait(timeout=18)
            except subprocess.TimeoutExpired:
                proc.kill()
                raise LocalError(f"{action} 未在时限内关闭") from None
            path.unlink()
        require(code == 0, f"{action} 未正常退出")


def raw_request(root, port, host, method, path, body, headers):
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    tls.load_verify_locations(cafile=root / "ca")
    tls.minimum_version = ssl.TLSVersion.TLSv1_3
    with contextlib.closing(http.client.HTTPSConnection("127.0.0.1", port, timeout=10, context=tls)) as conn:
        conn.request(method, path, body, {"Host": host, "Origin": f"https://{host}", "Sec-Fetch-Site": "same-origin", **headers})
        got = conn.getresponse()
        return got.status, got.headers, got.read(1 << 20)


def check_announced(root):
    # The states come before any other check, so a missing directory suffices.
    desk, credit = local.SWITCHES
    for role, states in (("platform", f"{desk}=true {credit}=false"), ("ops", ""), ("worker", ""), ("wallet", "")):
        outcome = subprocess.run([root / "lpmm", "--runtime", root / "absent", "--action", role], cwd=root, timeout=10,
                                 env={**environment(root), desk: "true"}, stdin=subprocess.DEVNULL,
                                 stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        notes = [line for line in outcome.stderr.decode().splitlines() if "LPMM_ENABLE_" in line]
        require(outcome.returncode == 1 and outcome.stdout == b"" and len(notes) == bool(states)
                and all(line.endswith(states) for line in notes), f"{role} 启动时的开关输出不符")


def check_surfaces(root, order, after, customer, ops):
    """The wallet stands alone, and both institution switches are off unless set."""
    port, api = WALLET_PORTS
    host = f"wallet.localhost:{port}"
    with svc.database(root), svc.service(root, "wallet", ports=WALLET_PORTS), \
            svc.service(root, "web-wallet", ports=WALLET_PORTS):
        for target in (port, api):
            answer(root, target, host, "/wallet/v1/session", status=503, code="UNAVAILABLE")
            answer(root, target, host, "/wallet/v1/session/login", status=503, code="UNAVAILABLE", payload={})
            for path in ("/v1/session", "/ops/v1/session", "/ops/healthz", "/healthz", "/webhooks/v1/kyc"):
                answer(root, target, host, path, status=404)
        # Both the site and the API refuse by route before reading a body.
        oversize(root, port, host, "/wallet/v1/session/login", (64 << 10) + 1)
        answer(root, api, host, "/wallet/v1/session/login", status=413, payload={"value": "a" * (64 << 10)})
        check_wallet_bodies(root, api, host)
        answer(root, port, host, "/wallet/healthz", status=404)
    # Now with the keys of the customers and a mail server, through the site.
    with svc.database(root), svc.service(root, "web-wallet", ports=WALLET_PORTS):
        check_wallet_accounts(root, port)
    port, api = PORTS["platform"]
    command = [*svc.go_command(root, "platform"), "--platform", f"127.0.0.1:{api}",
               "--platform-origin", f"https://{PLATFORM_HOST}"]
    desk, credit = local.SWITCHES
    check_announced(root)
    with svc.database(root):
        for name in local.SWITCHES:
            refused(root, command, {name: "yes"})
        with local.child(command, root, environment(root)) as closed, check_service(root, "web-platform"):
            local.wait_for(root, [closed], api, PLATFORM_HOST, "/healthz")
            upgrade = {"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13",
                       "Sec-WebSocket-Key": base64.b64encode(b"the sample nonce").decode()}
            for target in (port, api):
                answer(root, target, PLATFORM_HOST, "/v1/session", status=503, code="DESK_DISABLED")
                answer(root, target, PLATFORM_HOST, "/v1/session/login", status=503, code="DESK_DISABLED", payload={})
            answer(root, api, PLATFORM_HOST, "/v1/stream", status=503, code="DESK_DISABLED", headers=upgrade)
            answer(root, api, PLATFORM_HOST, "/wallet/v1/session", status=404)
            # The operations site never depends on the institution switches.
            with check_service(root, "ops"), check_service(root, "web-ops"):
                require(ledger(root, ops, OPS_PORT) == after, "关闭机构端后运营余额不符")
        with svc.service(root, "worker"), check_service(root, "web-platform"), \
                local.child(command, root, {**environment(root), desk: "true", credit: "false"}) as limited:
            local.wait_for(root, [limited], api, PLATFORM_HOST, "/healthz")
            answer(root, port, PLATFORM_HOST, "/v1/quotes", status=422, code="LIMIT_EXCEEDED", headers=customer,
                   payload={"pair": "BTC/USDT", "side": "BUY", "quantity": "0.05"})
            require(query(root, customer, "platform", port, "/v1/orders/by-client-id/demo-only") == order,
                    "关闭机构信用后原单查证失败")
    print("三面隔离、钱包正文时限、开关输出与非法值拒启、机构端关闭与机构信用关闭通过", flush=True)


class MailServer(threading.Thread):
    """One TLS submission server for this check. It drops its first connection after
    the whole letter has arrived, so that nobody can tell whether it was accepted."""

    def __init__(self, root):
        super().__init__(daemon=True)
        self.tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        self.tls.minimum_version = ssl.TLSVersion.TLSv1_2
        self.tls.load_cert_chain(root / "crt", root / "key")
        self.listener = socket.create_server(("127.0.0.1", 0))
        self.port = self.listener.getsockname()[1]
        self.letters = queue.Queue()
        self.seen = 0

    def __enter__(self):
        self.start()
        return self

    def __exit__(self, *_):
        self.listener.close()

    def run(self):
        while True:
            try:
                raw, _ = self.listener.accept()
            except OSError:
                return
            with contextlib.suppress(OSError), raw:
                raw.settimeout(10)
                with self.tls.wrap_socket(raw, server_side=True) as peer, peer.makefile("rwb") as stream:
                    self.talk(stream)

    def talk(self, stream):
        def say(line):
            stream.write(line + b"\r\n")
            stream.flush()

        say(b"220 check")
        while line := stream.readline():
            verb = line.split()[0].upper()
            if verb == b"EHLO":
                say(b"250-check\r\n250 AUTH PLAIN")
            elif verb == b"AUTH":
                say(b"235 ok")
            elif verb == b"DATA":
                say(b"354 go")
                text = b""
                while (line := stream.readline()) != b".\r\n":
                    if not line:
                        return
                    text += line
                self.seen += 1
                self.letters.put(text)
                if self.seen == 1:
                    return
                say(b"250 queued")
            elif verb == b"QUIT":
                say(b"221 bye")
                return
            else:
                say(b"250 ok")

    def letter(self, page="verify-email"):
        try:
            head, _, body = self.letters.get(timeout=10).partition(b"\r\n\r\n")
        except queue.Empty:
            raise LocalError("钱包邮件未送达测试发信服务器") from None
        text = base64.b64decode(body).decode()
        number = re.search(rb"^Message-ID: (\S+)", head, re.M)
        link = re.search(rf"/app#/{page}\?token=([\w-]{{43}}) " if page else r"/app() ", text)
        require(number and link, "钱包邮件缺少编号，或不是预期的那一封")
        return number[1], link[1]


@contextlib.contextmanager
def wallet_process(root, settings, output):
    port, api = WALLET_PORTS
    host = f"wallet.localhost:{port}"
    with output.open("ab") as log, subprocess.Popen(
            [*released(svc.go_command(root, "wallet")), "--wallet", f"127.0.0.1:{api}", "--wallet-origin", f"https://{host}", "--wallet-file", settings],
            cwd=root, env=environment(root), start_new_session=True, stdin=subprocess.DEVNULL, stdout=log, stderr=log) as proc:
        try:
            local.wait_for(root, [proc], api, host, "/wallet/healthz")
            yield
        finally:
            proc.terminate()
            try:
                require(proc.wait(timeout=18) == 0, "钱包进程未正常退出")
            except subprocess.TimeoutExpired:
                proc.kill()
                raise LocalError("钱包进程未在时限内关闭") from None


def check_wallet_accounts(root, target):
    """A customer registers, verifies, binds both secrets, loses the password and
    the authenticator, and asks for its recovery in real processes."""
    host = f"wallet.localhost:{WALLET_PORTS[0]}"
    email, password = "person@example.test", base64.urlsafe_b64encode(os.urandom(18)).decode()
    mail_password = base64.urlsafe_b64encode(os.urandom(18)).decode()
    settings, output = root / "wallet.json", root / "wallet.log"
    # Every secret of this customer. None of them may show up in the log.
    fund, later, stranger = (base64.urlsafe_b64encode(os.urandom(18)).decode() for _ in range(3))
    browsers, secrets = [], [email, password, mail_password, fund, later]

    def sql(text):
        return run(sql_command(root, "lpmm_test"), root, "钱包认证核对失败", payload=text.encode()).strip()

    def past(change):
        # Stored times only move here. The triggers would refuse it.
        require(int(sql(f"SET session_replication_role=replica; WITH moved AS ({change} RETURNING 1) SELECT count(*) FROM moved;").split()[-1]) == 1,
                "钱包认证核对的时间准备失败")

    def call(path, payload=None, *, status=200, code=None, auth=None, method=None):
        got, headers, body = request(root, target, host, "/wallet/v1" + path, payload, auth, method)
        require(got == status and (code is None or problem(body) == code), f"/wallet/v1{path} HTTP {got} {problem(body)}，预期 {status} {code or ''}")
        return headers, json.loads(body) if body else None

    def enter(auth=None, path="/session/login", payload=None, method=None):
        headers, session = call(path, {"email": email, "password": password} if payload is None else payload, auth=auth, method=method)
        cookie = headers.get("Set-Cookie", "")
        require(cookie.startswith("__Host-lpmm-wallet=") and all(flag in cookie for flag in ("; Secure", "; HttpOnly", "; SameSite=Strict", "; Path=/")),
                "钱包会话 Cookie 属性不符")
        browsers.extend(c for c in headers.get_all("Set-Cookie") if c.startswith("__Host-lpmm-wallet-device="))
        secrets.append(cookie.split(";")[0].split("=")[1])
        return {"Cookie": cookie.split(";")[0], "X-CSRF-Token": session["csrf"]}, session

    def unsent(count):
        until = time.monotonic() + 5
        while sql("SELECT count(*) FROM wallet_mail_outbox WHERE status<>'SENT';") != str(count).encode():
            require(time.monotonic() < until, "邮件送达后未结案")
            time.sleep(0.05)

    books = """SELECT md5(coalesce(string_agg(a::text, '|' ORDER BY a::text), '')) FROM ledger_accounts a;
 SELECT count(*) FROM journals; SELECT count(*) FROM entries;"""
    before = sql(books)
    # Each process has its own identity at the store, as in the sample policies.
    keys = {name: base64.urlsafe_b64encode(os.urandom(18)).decode() for name in ("wallet", "documents")}
    secrets += keys.values()
    grants = {"wallet": (keys["wallet"], stubs.WALLET), "documents": (keys["documents"], stubs.CHECKER)}
    with MailServer(root) as server, stubs.Bucket(root, grants) as bucket, stubs.Scanner(root) as scanner:
        def store(name):
            return {"endpoint": f"https://127.0.0.1:{bucket.port}", "region": stubs.REGION, "accessKey": name, "secretKey": keys[name], "authorityFile": str(root / "ca")}

        customers = {
            "currentKey": 1, "keys": [{"version": 1, "secret": base64.b64encode(os.urandom(32)).decode()}], "supportEmail": "help@example.test",
            "smtp": {"host": "127.0.0.1", "port": server.port, "security": "tls", "username": "check", "password": mail_password,
                     "sender": "no-reply@example.test", "senderName": "Check", "authorityFile": str(root / "ca")}}
        checker = {**{k: customers[k] for k in ("currentKey", "keys")}, "documents": store("documents"),
                   "scanner": {"address": f"127.0.0.1:{scanner.port}", "authorityFile": str(root / "ca")}}
        settings.write_text(json.dumps({**customers, "documents": store("wallet")}))
        settings.chmod(0o600)
        with wallet_process(root, settings, output):
            form = {"email": email, "password": password, "locale": "en-US"}
            _, accepted = call("/registration", form)
            call("/registration", form, status=429, code="RATE_LIMITED")
            first = server.letter()
            # The same answer for the address that is taken now. Only its owner
            # learns from a letter that there is an account.
            past("UPDATE wallet_login_guards SET window_from=window_from-interval '61 seconds' WHERE kind='SIGNUP'")
            _, again = call("/registration", {**form, "email": email.upper()})
            require(accepted.keys() == again.keys() == {"resendAt"}, "注册答复透露了邮箱是否存在")
            server.letter(None)
            call("/session/login", {"email": email, "password": password + "x"}, status=401, code="INVALID_CREDENTIALS")
            call("/session/login", {"email": "nobody@example.test", "password": password}, status=401, code="INVALID_CREDENTIALS")
            auth, session = enter()
            require(session["emailVerified"] is False and session["scope"] == "FULL", "新客户会话不符")
            # The site relays the second cookie in both directions.
            require(len(browsers) == 1 and all(flag in browsers[0] for flag in ("; Max-Age=7776000", "; Secure", "; HttpOnly", "; SameSite=Strict", "; Path=/")),
                    "熟悉设备的 Cookie 属性不符")
            enter({"Cookie": browsers[0].split(";")[0]}, payload={"email": email, "password": password})
            require(len(browsers) == 2 and browsers[0].split(";")[0] != browsers[1].split(";")[0], "再次登录没有更新设备凭证")
            call("/fund-password", {"loginPassword": password, "newFundPassword": fund}, status=403, code="EMAIL_UNVERIFIED", auth=auth, method="PUT")
            unsent(1)
        # The process has gone while nobody knows about the letter. The next one
        # sends the very same letter, and the session is still there.
        past("UPDATE wallet_mail_outbox SET due_at=clock_timestamp() WHERE status='PENDING'")
        with wallet_process(root, settings, output):
            require(server.letter() == first, "结果未知后重发了另一封邮件")
            call("/session", auth=auth)
            # Whoever opens the link has to be signed in as its customer.
            call("/email/verify", {"token": first[1]}, status=401, code="UNAUTHENTICATED")
            call("/email/verify", {"token": first[1]}, status=204, auth=auth)
            call("/email/verify", {"token": first[1]}, status=400, code="TOKEN_INVALID", auth=auth)
            require(call("/session", auth=auth)[1]["emailVerified"] is True, "验证后邮箱状态不符")
            call("/email/verification", {}, status=409, code="CONFLICT", auth=auth)
            call("/session/renew", {}, status=403, code="FORBIDDEN", auth={"Cookie": auth["Cookie"]})
            renewed, _ = enter(auth, "/session/renew", {})
            call("/session", status=401, code="UNAUTHENTICATED", auth=auth)
            call("/session/logout", {}, status=204, auth=renewed)
            call("/session", status=401, code="UNAUTHENTICATED", auth=renewed)

            # Both secrets of the customer. Each change replaces the session and
            # starts the cooldown.
            old, _ = enter()
            auth, session = enter(old, "/fund-password", {"loginPassword": password, "newFundPassword": fund}, "PUT")
            require(session["fundPasswordSet"] and session["cooldownUntil"], "资金密码或冷静期未生效")
            call("/session", status=401, code="UNAUTHENTICATED", auth=old)
            _, seed = call("/totp/enrollment", {"loginPassword": password}, auth=auth)
            # Three codes are good at one moment, and each of them only once.
            if (left := 30 - time.time() % 30) < 15:
                time.sleep(left)
            now = int(time.time())
            before_now, this, after_now = (local.otp(seed["secret"], now + shift, "sha1") for shift in (-30, 0, 30))
            secrets += [seed["secret"]]
            auth, session = enter(auth, "/totp/confirm", {"enrollmentId": seed["enrollmentId"], "otp": before_now})
            require(session["totpEnabled"], "动态码未绑定")
            check_documents(root, target, host, auth, bucket, scanner, checker, output, sql)
            check_application(root, target, host, auth, checker, output, sql, secrets)
            check_channels(root, checker, output, sql)
            for place in WALLET_PORTS:
                check_wallet_slots(root, place, host, auth)
            change = {"loginPassword": password, "currentFundPassword": fund, "newFundPassword": stranger}
            call("/fund-password", change, status=403, code="OTP_REQUIRED", auth=auth, method="PUT")
            call("/fund-password", {**change, "otp": before_now}, status=403, code="OTP_INVALID", auth=auth, method="PUT")
            call("/session/login", {"email": email, "password": password}, status=403, code="OTP_REQUIRED")
            other, _ = enter(payload={"email": email, "password": password, "otp": this})

            # A forgotten password ends every session, whoever owns it.
            call("/password/forgot", {"email": email}, status=200)
            _, token = server.letter("reset-password")
            secrets.append(token)
            call("/password/reset", {"token": token, "newPassword": later}, status=204)
            call("/password/reset", {"token": token, "newPassword": stranger}, status=400, code="TOKEN_INVALID")
            for ended in (auth, other):
                call("/session", status=401, code="UNAUTHENTICATED", auth=ended)
            call("/session/login", {"email": email, "password": password, "otp": after_now}, status=401, code="INVALID_CREDENTIALS")
            enter(payload={"email": email, "password": later, "otp": after_now})

            # Without the authenticator there is only the recovery. It waits for two
            # people, so nothing has changed yet.
            rescue, session = enter(payload={"email": email, "password": later, "recovery": True})
            require(session["scope"] == "RECOVERY", "恢复会话范围不符")
            call("/email/verification", {}, status=403, code="FORBIDDEN", auth=rescue)
            call("/fund-password", change, status=403, code="FORBIDDEN", auth=rescue, method="PUT")
            call("/recovery/mail", {}, status=429, code="RATE_LIMITED", auth=rescue)
            past("UPDATE wallet_login_guards SET window_from=window_from-interval '61 seconds' WHERE kind='MAIL'")
            call("/recovery/mail", {}, auth=rescue)
            _, token = server.letter("recovery")
            secrets.append(token)
            lost = {"kind": "LOST_TOTP", "loginPassword": later, "mailToken": token, "attachmentId": "00000000-0000-4000-8000-000000000001"}
            call("/recovery", lost, status=422, code="ATTACHMENT_INVALID", auth=rescue)
            proof = b"\x89PNG\r\n\x1a\n synthetic proof"
            for path, status in (("kyc", 403), ("recovery", 200)):
                got, _, reply = raw_request(root, target, host, "PUT", f"/wallet/v1/{path}/attachments/{lost['attachmentId']}?slot=recoveryIdentity",
                                            proof, {**rescue, "Content-Type": "image/png"})
                require(got == status, f"恢复会话上传 {path} 附件 HTTP {got} {problem(reply)}，预期 {status}")
            call("/recovery", lost, auth=rescue)
            require(call("/recovery", auth=rescue)[1]["status"] == "PENDING_REVIEW", "恢复申请未进入复核")
            call("/recovery", lost, status=409, code="CONFLICT", auth=rescue)
            require(sql("SELECT status FROM wallet_totp_factors;") == b"ACTIVE", "复核前动态码已停用")
            unsent(0)
        require(not bucket.refused, f"存储拒绝了请求 {bucket.refused[:3]}")
    require(server.seen == 5, "发出的邮件数量不符")
    require(sql(books) == before, "认证操作改变了资金账本")
    require(sql(f"SELECT count(*) FROM wallet_mail_outbox o, wallet_email_tokens t WHERE position(convert_to('{first[1]}','UTF8') in o.payload_cipher)>0") == b"0",
            "发件箱含明文令牌")
    said = output.read_text()
    require(not any(secret in said for secret in [*secrets, first[1], "sample", "synthetic", *(b.split(";")[0].split("=")[1] for b in browsers)]), "钱包日志含客户信息")
    settings.unlink()
    print("钱包注册、同一封邮件重发、验证、登录、续期、退出、资金密码、动态码、附件隔离与检测、开户提交与重提、附件名额、找回密码、恢复申请与账本不变通过", flush=True)


def check_split(root, order, after):
    port = tcp_cluster(root)
    with svc.database(root), ExitStack() as stack:
        for role in ("worker", "platform", "ops"):
            node, args = deploy_copy(root, role, port)
            if role == "worker":
                worker = stack.enter_context(svc.service(node, "worker", database_file=node / "db"))
                continue
            site_port, api, health = svc.SITES[role]
            # Non-default HTTPS origins and API ports, a standalone website
            # directory with no sibling, no user files and no Go source tree.
            api += 10000
            site_port += 10000
            host = f"{role}.localhost:{site_port}"
            args += [f"--{role}", f"127.0.0.1:{api}", f"--{role}-origin", f"https://{host}",
                     f"--{role}-proxy", "127.0.0.1"]
            # The cluster sets both switches on the platform API alone.
            api_process = stack.enter_context(local.child(
                args, node, local.api_environment(node) if role == "platform" else environment(node)))
            local.wait_for(root, [worker, api_process], api, host, health)
            route = "/v1/session" if role == "platform" else "/ops/v1/session"
            require(request(root, api, host, route)[0] == 403, "缺失代理归属信息仍允许访问")
            web = root / ("web-" + role)
            shutil.copytree(svc.WEB / "artifacts/sites" / role, web)
            for name in ("ca", "crt", "key"):
                shutil.copy(root / name, web)
            _, env = svc.web_command(web, role)
            env.update(LPMM_SITE_PORT=str(site_port), LPMM_SITE_API=f"https://127.0.0.1:{api}",
                       LPMM_SITE_ORIGIN=f"https://{host}")
            with local.child([shutil.which("node"), web / "site.mjs", role], web, env) as website:
                local.wait_for(root, [api_process, website], site_port, host, "/app")
                if role == "platform":
                    auth = sign_in(root, "platform-reader", site_port)
                    original = query(root, auth, role, site_port, "/v1/orders/by-client-id/demo-only")
                    require(original == order, "独立平台原单不符")
                else:
                    auth = sign_in(root, "ops-reader", site_port)
                    require(ledger(root, auth, site_port) == after, "独立运营余额不符")
        local.healthy([worker])
    print("独立应用目录、单站部署包、非默认来源、双向 TLS 数据库与重启查证通过，平台与运营 API 为发布版程序", flush=True)


def main():
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="lpmm-services-", dir="/tmp") as workspace:
        base = Path(workspace).resolve()
        root = svc.home(base / "host", True)
        programs(root)
        svc.build_web()
        order, after, customer, ops = check_local(root)
        check_surfaces(root, order, after, customer, ops)
        check_split(root, order, after)
        check_browser(root, base)


def report_memory(procs):
    """The most real memory that each program has taken so far. The limits of the containers are checked against it."""
    for role, proc in zip(svc.ROLES, procs, strict=True):
        status = Path(f"/proc/{proc.pid}/status")
        if status.exists():  # Only Linux says so, and only there the limits apply.
            most = re.search(r"^VmHWM:\s+(\d+) kB$", status.read_text(), re.MULTILINE)
            print(f"{role} 内存峰值 {int(most[1]) // 1024} MiB")


def check_browser(root, base):
    # Browser writes belong to a separate, fresh installation.
    fresh = svc.home(base / "browser", True)
    shutil.copy(root / "lpmm", fresh / "lpmm")
    with svc.database(fresh, create=True), ExitStack() as stack:
        svc.tls(fresh)
        svc.maintenance(fresh, "migrate")
        svc.maintenance(fresh, "seed")
        procs = [stack.enter_context(check_service(fresh, r)) for r in svc.ROLES]
        local.healthy(procs)
        session = dict(environment(fresh), LPMM_LOCAL_CERT=str(fresh / "crt"),
                       PLAYWRIGHT_BROWSERS_PATH=os.environ.get("PLAYWRIGHT_BROWSERS_PATH",
                           str(Path.home() / ("Library/Caches" if sys.platform == "darwin" else ".cache") / "ms-playwright")))
        if os.environ.get("LPMM_CHROME") == "1" or ("LPMM_CHROME" not in os.environ and Path("/Applications/Google Chrome.app").is_dir()):
            session["LPMM_CHROME"] = "1"
        destination = os.environ.get("LPMM_FILM_OUTPUT")
        if destination:
            session["LPMM_FILM"] = "1"
        subprocess.run([shutil.which("node"), svc.WEB / "test/service-browser.mjs"], cwd=fresh,
                       env=session, input=(fresh / "users.json").read_bytes(), timeout=150, check=True)
        local.healthy(procs)
        report_memory(procs)
    if destination:
        film.render(fresh, destination)


if __name__ == "__main__":
    try:
        main()
    except (LocalError, OSError, subprocess.SubprocessError) as exc:
        print(str(exc) if isinstance(exc, LocalError) else "常驻服务联验失败", file=sys.stderr)
        sys.exit(1)