#!/usr/bin/env python3
"""Run a disposable, non-trading T43/T63 settlement rehearsal. No external inputs."""
import argparse
import base64
from contextlib import contextmanager, ExitStack, suppress
from datetime import datetime
import http.client
import json
import os
from pathlib import Path
import re
import select
import shutil
import signal
import socket
import stat
import subprocess
import sys
import tempfile
import time
from zoneinfo import ZoneInfo

import local_demo as app
import material_ledger as ledger
from local_demo import LocalError, require

PLATFORM = "platform.localhost:5173"
OPERATIONS = "ops.localhost:5174"
ROLES = {"customer", "platform-reader", "dealer", "operator", "ops-reader"}


def receive(proc, timeout, stage):
    # select() followed by readline() can still wait forever for a missing LF.
    # Read exactly one line with an absolute deadline and no buffered lookahead.
    deadline = time.monotonic() + timeout
    line = bytearray()
    while len(line) < 80:
        remaining = deadline - time.monotonic()
        require(not app.STOP and remaining > 0, stage)
        if not select.select([proc.stdout], [], [], min(remaining, 0.25))[0]:
            continue
        char = os.read(proc.stdout.fileno(), 1)
        require(char and proc.poll() is None, stage)
        if char == b"\n":
            return bytes(line)
        line.extend(char)
    raise LocalError(stage)


def command(proc, line):
    try:
        require(not app.STOP and proc.poll() is None and proc.stdin.write(line) == len(line), "材料进程无法接收指令")
        proc.stdin.flush()
    except OSError:
        raise LocalError("材料进程已断开") from None


@contextmanager
def issuer(root, *, rollback=False, purpose="settlement"):
    # The key travels only over the anonymous peer channel, never through
    # the launcher, argv, the application UI, a log or a configuration file.
    with ExitStack() as stack:
        service, source = socket.socketpair()
        stack.enter_context(service)
        stack.enter_context(source)
        programs = {"reversal": "local_reversal.py", "recon": "local_recon.py", "settlement": "local_statement.py", "policy": "local_approval.py", "venue": "local_venue.py"}
        require(purpose in programs and (not rollback or purpose == "settlement"), "未知的受信来源")
        program = Path(__file__).with_name(programs[purpose]).resolve()
        proc = subprocess.Popen([sys.executable, "-I", "-B", "-S", str(program), str(source.fileno())],
                                stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                cwd=root, env=app.environment(root), start_new_session=True,
                                pass_fds=(source.fileno(),), bufsize=0)
        source.close()
        try:
            digest = receive(proc, 10, "独立材料进程未就绪")
            require(re.fullmatch(rb"[0-9a-f]{64}", digest), "缺少本轮来源标识")
            yield proc, service, digest.decode("ascii")
            if rollback:
                require(proc.poll() == 1, "故障演练未拒收")
            else:
                command(proc, b"END\n")
                require(proc.wait(timeout=5) == 0, "独立材料进程提前退出")
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait()
            proc.stdin.close()
            proc.stdout.close()

@contextmanager
def session(root, users, role, *, ports=None):
    port, host, prefix = (8081, OPERATIONS, "/ops/v1") if role in {"operator", "ops-reader"} else (8080, PLATFORM, "/v1")
    if ports:
        site = "ops" if prefix == "/ops/v1" else "platform"
        web, port = ports[site]
        host = f"{site}.localhost:{web}"
    record = users[role]
    status, headers, raw = app.request(root, port, host, prefix + "/session/login", app.login_body(record))
    cookie = headers.get("Set-Cookie", "")
    require(status == 200 and cookie.startswith("__Host-lpmm-"), "联验登录被拒")
    ticket = json.loads(raw)
    require(ticket["role"] == role and ticket["principal"] == record["username"], "联验身份不符")
    credentials = {"Cookie": cookie.split(";")[0], "X-CSRF-Token": ticket["csrf"]}

    def send(path, body=None, *, account=None, want=200, error=None):
        fields = dict(credentials)
        if account is not None:
            fields["X-Account-ID"] = account
        code, _, data = app.request(root, port, host, prefix + path, body, fields)
        require(code == want, f"接口复验 HTTP {code}，预期 {want}")
        answer = json.loads(data)
        require(isinstance(answer, dict) and (not error or answer.get("code") == error), "接口应答不符")
        return answer

    try:
        yield send
    finally:
        require(app.request(root, port, host, prefix + "/session/logout", {}, credentials)[0] == 204,
                "联验会话未关闭")


def trade(root, records):
    row = records["customer"]
    code, headers, body = app.request(root, 8080, PLATFORM, "/v1/session/login", app.login_body(row))
    cookie = headers.get("Set-Cookie", "")
    require(code == 200 and cookie.startswith("__Host-lpmm-"), "客户登录被拒")
    ticket = json.loads(body)
    require(ticket["role"] == "customer" and ticket["principal"] == row["username"] and
            ticket["account"] == "client", "客户身份与账本不符")
    session = {"Cookie": cookie.split(";")[0], "X-CSRF-Token": ticket["csrf"]}
    result = app.synthetic_trade(root, 8080, PLATFORM, {**session, "X-Account-ID": "client"})
    require(app.request(root, 8080, PLATFORM, "/v1/session/logout", {}, session)[0] == 204, "客户退出被拒")
    return result


def fixture(root, records, receipt=None):
    require(set(records) == ROLES, "一次性账户范围异常")
    users = {}
    for role, row in records.items():
        value = row["totpSha256Base32"]
        seed = base64.b32decode(value + "=" * (-len(value) % 8))
        require(len(seed) == 32, "一次性身份不完整")
        users[role] = dict(username=row["username"], password=row["password"],
                           secret=base64.b64encode(seed).decode("ascii"))
    path = root / "users"
    with os.fdopen(os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "w") as out:
        data = dict(users=users, party="client", internalAccount="internal", pair="BTC/USDT", quantity="0.05")
        if receipt is not None:
            data["trade"] = receipt
        json.dump(data, out, separators=(",", ":"))
    return path


TITLES = {"reversal": "未核销收款与独立冲正", "recon": "固定批次对账差异与独立更正", "before": "独立原件与同笔客户成交", "after": "独立原件与同笔客户成交", "policy": "审批同名替换与模板生效",
          "venue": "原号外单查证与部分成交"}


def rendezvous(browser, sync, on_ready, marker):
    require(marker in (b"REPLACED\n", b"VERIFIED\n"), "联验同步信号无效")
    deadline = time.monotonic() + 60
    while browser.poll() is None:
        require(not app.STOP and time.monotonic() < deadline, "等待复核界面超时")
        try:
            fd = os.open(sync / "ready", os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        except FileNotFoundError:
            time.sleep(0.05)
            continue
        with os.fdopen(fd, "rb") as raw:
            info = os.fstat(raw.fileno())
            require(stat.S_ISREG(info.st_mode) and info.st_uid == os.geteuid() and info.st_nlink == 1
                    and not info.st_mode & 0o077 and info.st_size <= 6, "联验同步目录异常")
            if info.st_size < 6:
                time.sleep(0.02)
                continue
            require(raw.read(7) == b"READY\n", "首次复核不完整")
        on_ready()
        with (sync / "pending").open("xb") as out:
            os.fchmod(out.fileno(), 0o600)
            out.write(marker)
        os.replace(sync / "pending", sync / "done")
        return


def wait_browser(proc):
    # The launcher catches signals itself. Keep the original 160-second
    # deadline while also responding to a stop between output reads.
    until = time.monotonic() + 160
    while not app.STOP:
        remaining = until - time.monotonic()
        if remaining <= 0:
            raise subprocess.TimeoutExpired("playwright", 160)
        try:
            raw, _ = proc.communicate(timeout=min(0.25, remaining))
        except subprocess.TimeoutExpired:
            continue
        if not app.STOP:
            return raw
    raise LocalError("网页联验中断")


def stop_browser(proc, grace=5):
    # Playwright owns its detached web servers. Let its teardown run first,
    # draining any reporter output so a full pipe cannot stall shutdown.
    try:
        if proc.poll() is not None:
            return
        proc.send_signal(signal.SIGINT)
        try:
            proc.communicate(timeout=grace)
        except subprocess.TimeoutExpired:
            if proc.poll() is None:
                # Only this launcher-created session, never a port owner.
                with suppress(ProcessLookupError):
                    os.killpg(proc.pid, signal.SIGKILL)
                with suppress(subprocess.TimeoutExpired):
                    proc.wait(timeout=2)
    finally:
        proc.stdout.close()


def browser(root, inputs, phase, *, coordinate=None, external=None, batch=None, cut_at=None):
    require(phase in TITLES and (coordinate is None if phase == "before" else callable(coordinate)), "网页核验阶段无效")
    if phase in ("venue", "recon"):
        require(type(external) is str and re.fullmatch(r"H-[1-9][0-9]{0,18}", external), "缺少本轮原外单")
    else:
        require(external is None, "不能跨场次传入单号")
    if phase == "recon":
        require(type(batch) is str and re.fullmatch(r"B-[1-9][0-9]{0,18}", batch), "缺少本轮核对批次")
        require(type(cut_at) is str and re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{6}Z", cut_at),
                "缺少本轮核对截点")
        datetime.strptime(cut_at, "%Y-%m-%dT%H:%M:%S.%fZ")
    else:
        require(batch is None and cut_at is None, "不能跨场次传入批次")
    node = shutil.which("node")
    require(node and all((app.WEB / f"apps/{app_name}/dist/index.html").is_file()
                         for app_name in ("platform", "ops")), "请先完成两站构建")
    required = json.loads((app.WEB / "package.json").read_text())["engines"]["node"]
    require(app.run([node, "--version"], root, "Node 版本").strip() == f"v{required}".encode(), "Node 版本不符")
    env = {k: os.environ[k] for k in ("PATH", "HOME", "LANG", "TMPDIR", "LPMM_CHROME",
                                      "PLAYWRIGHT_BROWSERS_PATH", "CI", "PNPM_HOME", "XDG_CACHE_HOME") if k in os.environ}
    env.update(LPMM_MATERIALS_PHASE=phase, LPMM_PLATFORM_API="https://127.0.0.1:8080", LPMM_OPS_API="https://127.0.0.1:8081",
               LPMM_CONNECTED_FIXTURE=str(inputs), LPMM_LOCAL_CERT=str(root / "crt"),
               LPMM_LOCAL_KEY=str(root / "key"), LPMM_LOCAL_CA=str(root / "ca"))
    name = "materials.spec.ts" if phase in ("before", "after") else phase + ".spec.ts"
    if coordinate:
        sync = root / (phase + "-sync")
        sync.mkdir(mode=0o700)
        env["LPMM_" + phase.upper() + "_SYNC"] = str(sync)
        if batch:
            env["LPMM_RECON_BATCH"] = batch
            env["LPMM_RECON_CUT"] = cut_at
        if external:
            env["LPMM_REVIEW_ID"] = external
    args = [node, "node_modules/@playwright/test/cli.js", "test",
            "--config", "playwright.connected.ts", name]
    proc = subprocess.Popen(args, cwd=app.WEB, env=env, stdin=subprocess.DEVNULL,
                            stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, start_new_session=True)
    try:
        if coordinate:
            coordinate(proc, sync)
        raw = wait_browser(proc)
    finally:
        stop_browser(proc)
    check_browser(proc.returncode, raw, phase)


def check_browser(code, raw, phase):
    # Only the exact, complete phase sequence counts. An early return can
    # otherwise leave Playwright green without exercising a required step.
    result = raw.decode("utf-8", "replace").splitlines()
    if (phase not in TITLES or code != 0 or len(result) != 3 or
            result[1:] != [f"LPMM_MATERIALS_{phase.upper()}_OK", "联调 passed"] or not re.fullmatch(
                rf"passed · {TITLES[phase]} · 注销、清理与跨站检查 · [0-9]+ ms", result[0])):
        positions = re.findall(r"\b(?:materials[.]spec|policy[.]spec|venue[.]spec|recon[.]spec|reversal[.]spec|operations|browser|fixture)[.]ts:[0-9]{1,5}:[0-9]{1,4}\b", "\n".join(result))
        raise LocalError("业务页面复验未通过 " + " ".join(positions[:4]))


def next_login(last):
    # Separate browser processes cannot share their in-memory one-time code
    # windows. Cross the boundary instead of reusing the first challenge.
    deadline = time.monotonic() + 35
    while int(time.time()) // 30 <= last:
        require(not app.STOP and time.monotonic() < deadline, "未能切换到下一个动态码周期")
        time.sleep(0.2)


def exercise(root, tools, accounts, service, source, *, api_only, rollback):
    zone = ZoneInfo("Asia/Hong_Kong")
    day = datetime.now(zone).date()
    receipt = trade(root, accounts)
    before = ledger.before(root, tools, receipt)
    if rollback:
        ledger.install_failure(before)
        command(source, b"SETTLE\n")
        require(source.wait(timeout=30) == 1 and service.wait(timeout=30) == 1, "第二件故障没有中止导入")
        ledger.rolled_back(before)
        return
    if not api_only:
        inputs = fixture(root, accounts, receipt)
        browser(root, inputs, "before")
        window = int(time.time()) // 30
        ledger.unchanged(before)
    command(source, b"SETTLE\n")
    require(receive(source, 30, "材料校验或事务失败") == b"SETTLED", "材料未入库")
    proofs = ledger.recorded(before)
    if not api_only:
        next_login(window)
        settled = None

        def verify(proc, sync):
            nonlocal settled
            collected = None
            final = sync / "settled"

            def receipt():
                nonlocal collected
                collected = ledger.collected(proofs)
                # The second signal cannot predate a verified first snapshot.
                final.mkdir(mode=0o700)

            def delivery():
                nonlocal settled
                settled = ledger.settled(collected)

            rendezvous(proc, sync, receipt, b"VERIFIED\n")
            require(collected is not None, "缺少收款核销截点")
            rendezvous(proc, final, delivery, b"VERIFIED\n")

        browser(root, inputs, "after", coordinate=verify)
        require(settled is not None, "缺少交付核销截点")
        ledger.replayed(settled)
    require(day == datetime.now(zone).date(), "演练跨业务日，须在同一业务日重新验收")
    app.healthy([source, service])


@contextmanager
def sites(root, *, rollback=False, purpose="settlement"):
    require(not any(k.upper().startswith("PG") or k.upper().endswith(("_DSN", "DATABASE_URL"))
                    for k in os.environ), "请移除现有数据库环境变量")
    tools = Path(os.environ.get("LPMM_TEST_PG_BIN", ""))
    body = app.migrations(app.BACKEND / "db" / "migrations")
    with issuer(root, rollback=rollback, purpose=purpose) as (source, port, run):
        descriptor = port.fileno()
        app.build(root, body, materials=f"{descriptor}:{run}")
        app.certificate(root)
        require(not app.STOP, "执行中断")
        with app.database(root, tools), app.child([root / "lpmm", "--local-demo"], root, app.api_environment(root),
                                                body=body, pass_fds=(descriptor,)) as service:
            port.close()
            for api, host, health in ((8080, PLATFORM, "/healthz"), (8081, OPERATIONS, "/ops/healthz")):
                app.wait_for(root, [source, service], api, host, health)
            require(not app.STOP and (root / "users.json").stat().st_mode & 0o777 == 0o600,
                    "一次性环境未启动或隔离异常")
            accounts = json.loads((root / "users.json").read_bytes())
            yield tools, accounts, service, source
            require(not app.STOP, "执行中断")


def launch(root, api_only, *, rollback=False):
    with sites(root, rollback=rollback) as trial:
        exercise(root, *trial, api_only=api_only, rollback=rollback)


@contextmanager
def temporary():
    root = Path(tempfile.mkdtemp(prefix="lpmm-demo-", dir="/tmp")).resolve()
    try:
        yield root
    finally:
        require(not (root / "data/postmaster.pid").exists(), "数据库仍在运行")
        shutil.rmtree(root)
    require(not app.STOP, "执行中断")


def run_case(api_only, *, rollback):
    with temporary() as root:
        launch(root, api_only, rollback=rollback)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--api-only", action="store_true")
    args = parser.parse_args(argv)
    os.umask(0o077)
    for sig in (signal.SIGINT, signal.SIGTERM):
        signal.signal(sig, app.stop)
    run_case(True, rollback=True)
    print("独立故障库验证第二件失败，双侧凭据回滚，分录与余额不变。")
    run_case(args.api_only, rollback=False)

    print("合成客户成交、独立双侧凭据导入、错件拒绝和原件重放通过。")
    print("未执行浏览器登记与核销。" if args.api_only else "经办人登记、分段核销、收款截点反例、原号回放前后查账及内部只读查询通过。")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except LocalError as error:
        print("本机联验中止", error, file=sys.stderr)
    except (OSError, ValueError, KeyError, IndexError, TypeError, subprocess.SubprocessError, http.client.HTTPException):
        print("本机联验中止，输入或执行环境异常", file=sys.stderr)
    sys.exit(1)
