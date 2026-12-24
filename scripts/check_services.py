"""T43 integration check. Start only fresh clusters created by this process."""
import base64
from concurrent.futures import ThreadPoolExecutor
import contextlib
from contextlib import ExitStack
import http.client
import json
import os
import select
from pathlib import Path
import shutil
import socket
import ssl
import subprocess
import sys
import tempfile
import time
from urllib.parse import urlencode

import film
import local_demo as local
from local_demo import LocalError, require, environment, request, run
import services as svc
from services import sql_command

# Separate from both a running developer installation and check_split below.
PORTS = {"platform": (5573, 8580), "ops": (5574, 8581)}
WALLET_PORTS = (5575, 8582)
PLATFORM_PORT = PORTS["platform"][0]
OPS_PORT = PORTS["ops"][0]
PLATFORM_HOST = f"platform.localhost:{PLATFORM_PORT}"
SIGNED_IN = set()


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
    require(len(tables) == 50, "钱包业务表数量不符")
    attempts = [("lpmm_app", f"DELETE FROM {name} WHERE false") for name in tables]
    attempts += [("lpmm_receipt", f"SELECT count(*) FROM {name}") for name in tables]
    attempts += [("lpmm_app", sql) for sql in (
        "UPDATE wallet_users SET uid=uid WHERE false", "UPDATE wallet_withdrawals SET requested=requested WHERE false",
        "UPDATE wallet_payouts SET amount=amount WHERE false", "UPDATE channel_transfers SET amount=amount WHERE false",
        "UPDATE channel_facts SET subject=subject WHERE false", "UPDATE channel_fact_seals SET name=name WHERE false",
        "UPDATE withdraw_auto_policies SET single_limit=single_limit WHERE false",
        "UPDATE wallet_key_versions SET closed_at=NULL WHERE false",
        "INSERT INTO wallet_key_versions(table_name,key_column,key_version,registered_by,reference) VALUES('wallet_beneficiaries','target_key_version',2,'x','x')")]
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
        frozen = [(root / name).read_bytes() for name in ("keys.json", "users.json")]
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
        require(frozen == [(root / name).read_bytes() for name in ("keys.json", "users.json")],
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
    for name in ("lpmm", "keys.json", "ca", "client.crt", "client.key"):
        shutil.copy(root / name, node)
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
            (host, "POST", login, full, 413), (host, "PUT", upload, full + 1, 413)):
        partial_body(root, port, target, method, path, size, some, status=status, after=0, within=2)
    # Five seconds for a request, ten more for an admitted attachment.
    with ThreadPoolExecutor(max_workers=3) as pool:
        waiting = [pool.submit(partial_body, root, port, host, method, path, size, sent, status=408, after=after, within=within)
                   for method, path, size, sent, after, within in (
                       ("POST", login, 100, 0, 4.5, 7), ("POST", login, 20000, some, 4.5, 7), ("PUT", upload, full, some, 9.5, 13))]
        for stalled in waiting:
            stalled.result()
    answer(root, port, host, login, status=503, code="UNAVAILABLE", payload={"value": "a" * (60 << 10)})


def check_wallet_slots(root, port, host):
    # Four stalled attachments fill the process. Leaving them must free it, and
    # through the site also the API behind it, long before their deadline.
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    tls.load_verify_locations(cafile=root / "ca")
    path = "/wallet/v1/recovery/attachments/item-1"

    def attach(size, sent):
        raw = socket.create_connection(("127.0.0.1", port), timeout=4)
        peer = tls.wrap_socket(raw, server_hostname="127.0.0.1")
        peer.sendall((f"PUT {path} HTTP/1.1\r\nHost: {host}\r\nOrigin: https://{host}\r\n"
                      f"Content-Length: {size}\r\n\r\n").encode() + b"a" * sent)
        return peer

    def answered(peer):
        with contextlib.closing(peer):
            reply = peer.recv(1 << 16).lower()
        require(reply.startswith(b"http/1.1 503 "), "附件应答状态不符")
        return b"\r\nretry-after: 10\r\n" in reply

    for _ in range(2):
        with ExitStack() as stack:
            for _ in range(4):
                held = attach(5 << 20, 9000)
                stack.callback(held.close)
            time.sleep(0.5)
            require(answered(attach(5 << 20, 0 if port == WALLET_PORTS[0] else 9000)), "第五个附件未立即拒绝")
            answer(root, port, host, "/wallet/v1/session/login", status=503, code="UNAVAILABLE", payload={})
        until = time.monotonic() + 3
        while answered(attach(2, 2)):
            require(time.monotonic() < until, "断开的附件没有归还名额")
            time.sleep(0.05)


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
        for target in (port, api):
            check_wallet_slots(root, target, host)
        answer(root, port, host, "/wallet/healthz", status=404)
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
    print("三面隔离、钱包正文时限与附件并发上限、开关输出与非法值拒启、机构端关闭与机构信用关闭通过", flush=True)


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
    print("独立应用目录、单站部署包、非默认来源、双向 TLS 数据库与重启查证通过", flush=True)


def main():
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="lpmm-services-", dir="/tmp") as workspace:
        base = Path(workspace).resolve()
        root = svc.home(base / "host", True)
        svc.backend(root, fixture=True)
        svc.build_web()
        order, after, customer, ops = check_local(root)
        check_surfaces(root, order, after, customer, ops)
        check_split(root, order, after)
        check_browser(root, base)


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
    if destination:
        film.render(fresh, destination)


if __name__ == "__main__":
    try:
        main()
    except (LocalError, OSError, subprocess.SubprocessError) as exc:
        print(str(exc) if isinstance(exc, LocalError) else "常驻服务联验失败", file=sys.stderr)
        sys.exit(1)