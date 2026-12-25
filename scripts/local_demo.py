"""Run only the disposable LP-MM training environment. No existing DB, DSN or key file."""
import argparse
import base64
from collections import Counter
import contextlib
from datetime import datetime
from decimal import Decimal, ROUND_CEILING
import hashlib
import hmac
import http.client
import json
import os
from pathlib import Path
import re
import shutil
import signal
import ssl
import struct
import subprocess
import sys
import tempfile
import time
from urllib.parse import urlencode
from zoneinfo import ZoneInfo

PROJECT = Path(__file__).resolve().parents[1]
BACKEND = PROJECT / "backend"
WEB = PROJECT / "web"
MODULE = "github.com/ckanner/lp-mm/backend/internal/bootstrap"
MARKET = "github.com/ckanner/lp-mm/backend/internal/domain/market"
# The simulated venue is compiled only with this tag. deploy/release.py refuses a
# program that was built with any tag.
SIMULATION = "-tags=simulation"
# The only fixed prices a test installation may serve. They are linked into the
# harness binary and never committed as program code. deploy/release.py refuses
# a release that contains the quoted key or the origin.
FIXTURE_ORIGIN = "lpmm-fixture"
FIXTURE_KEY = b'"SyntheticBids"'
FIXTURE_VENUE = "合成盘口"
FIXTURE_WALLET = "bc1qrp33g0q5c5txsp9arysrx4k6zdkfs4nce4xj0gdcccefvpysxf3qccfmv3"
FIXTURE_BOOK = ('{"SyntheticBids":["69990:1"],"SyntheticAsks":["70000:0.05","70039.96:0.05","70079.96:1"],'
                '"SyntheticPeg":"0.9999:1.0001","SyntheticStock":["2","200000"],'
                f'"SyntheticVenue":"{FIXTURE_VENUE}","SyntheticWallet":"{FIXTURE_WALLET}",'
                '"SyntheticDeal":{"Lot":"0.05","Spot":"70000","Price":"70070","Cost":"3500","Amount":"3503.5",'
                '"Delivered":"-0.05","Filled":"0.02","Open":"0.03","Spent":"1400","Held":"2100",'
                '"Free":["2.02","196500"],"Stated":"2.03"}}')
FIXTURE_FLAGS = f"-X {MODULE}.syntheticBook={FIXTURE_BOOK} -X {MARKET}.SyntheticOrigin={FIXTURE_ORIGIN}"
STOP = False


def held(amount):
    """The dollars that an order in USDT holds: its amount at the observed ask, rounded up to the cent."""
    ask = json.loads(FIXTURE_BOOK)["SyntheticPeg"].split(":")[1]
    return f"{(Decimal(amount) * Decimal(ask)).quantize(Decimal('0.01'), ROUND_CEILING).normalize():f}"


class LocalError(Exception):
    """All messages are static stage names. Never log credentials, PG or HTTP bodies."""


def require(condition, stage):
    if not condition:
        raise LocalError(stage)


def stop(*_):
    global STOP
    STOP = True


def environment(root):
    return {"PATH": "/usr/bin:/bin", "LANG": "C", "HOME": str(root), "TMPDIR": str(root)}


# Both institution switches default to off in the binary. Every local or CI
# launcher of the existing sites turns them on by name.
SWITCHES = {"LPMM_ENABLE_OTC_DESK": "true", "LPMM_ENABLE_INSTITUTION_CREDIT": "true"}


def api_environment(root):
    return {**environment(root), **SWITCHES}


def run(args, root, stage, *, env=None, cwd=None, timeout=30, payload=None, failure_stages=None):
    try:
        return subprocess.run(args, cwd=cwd or root, env=env or environment(root), check=True,
                              stdin=subprocess.DEVNULL if payload is None else None, input=payload,
                              stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                              timeout=timeout).stdout
    except subprocess.CalledProcessError as exc:
        # Only the launcher's static stage labels may reach local or CI logs.
        label = (failure_stages or {}).get(exc.returncode)
        raise LocalError(f"{stage}（{label}）" if label else stage) from None
    except (OSError, subprocess.SubprocessError):
        raise LocalError(stage) from None


def migrations(folder):
    chunks = []
    files = sorted(folder.glob("*.sql"))
    required = {"00031_ops_recon.sql", "00032_ops_ledger.sql", "00033_ops_payments.sql",
                "00034_recon_exchange.sql", "00035_venue_windows.sql", "00036_position_lots.sql",
                "00037_wallet_ledger.sql", "00038_wallet_auth.sql",
                "00039_wallet_kyc.sql", "00040_wallet_channels.sql", "00041_wallet_cashflows.sql",
                "00042_wallet_convert.sql", "00043_wallet_recon.sql",
                "00044_hedge_endings.sql"}
    require(required.issubset(p.name for p in files), "缺少对账、账本、资金登记、换汇核对、场所限频、持仓批次、钱包账本、钱包业务表或对冲终态迁移")
    for number, path in enumerate(files, start=1):
        require(path.is_file() and not path.is_symlink() and
                re.fullmatch(f"{number:05d}_[a-z0-9_]+[.]sql", path.name), "迁移文件次序异常")
        raw = path.read_bytes()
        require(raw.count(b"-- +goose Up") == raw.count(b"-- +goose Down") == 1, "迁移边界异常")
        up, _, _ = raw.partition(b"-- +goose Down")
        require(up.partition(b"-- +goose Up")[2].strip(), "缺少升级脚本")
        chunks.append(up)
    body = b"\n".join(chunks)
    require(len(body) < 8 << 20, "迁移过大")
    return body


HEDGE_MODES = ("auto", "lost", "partial")


def build(root, body, *, materials=None, hedge=None):
    go = shutil.which("go")
    require(go, "缺少 Go")
    env = {k: os.environ[k] for k in ("HOME", "GOPATH", "GOMODCACHE", "GOCACHE", "PATH") if k in os.environ}
    env.update(GOTOOLCHAIN="go1.27.5", GOENV="off", GOWORK="off", GOPROXY="off",
               GOVCS="*:off", GOTELEMETRY="off")
    flags = f"-X {MODULE}.localRoot={root} -X {MODULE}.localDigest={hashlib.sha256(body).hexdigest()} {FIXTURE_FLAGS}"
    if hedge is not None:
        require(type(hedge) is str and hedge in HEDGE_MODES and materials is None, "自动模拟模式与材料通道不能混用")
        flags += f" -X {MODULE}.localHedge={hedge}"
    if materials is not None:
        require(re.fullmatch(r"[1-9][0-9]{0,4}:[a-f0-9]{64}", materials), "独立材料通道无效")
        flags += f" -X {MODULE}.localMaterials={materials}"
    run([go, "build", "-mod=readonly", "-buildvcs=false", SIMULATION, "-ldflags", flags, "-o", root / "lpmm", "./cmd/lpmm"],
        root, "Go 1.27.5 离线构建失败，请先准备依赖缓存", env=env, cwd=BACKEND, timeout=180)


def certificate(root, *, days=1):
    openssl = shutil.which("openssl")
    require(openssl, "缺少 openssl")
    (root / "tls.conf").write_text("""[req]
prompt=no
distinguished_name=dn
[dn]
CN=LP-MM temporary simulation
[root]
basicConstraints=critical,CA:TRUE,pathlen:0
keyUsage=critical,keyCertSign,cRLSign
[leaf]
basicConstraints=critical,CA:FALSE
keyUsage=critical,digitalSignature,keyEncipherment
extendedKeyUsage=serverAuth
subjectAltName=DNS:platform.localhost,DNS:ops.localhost,DNS:wallet.localhost,IP:127.0.0.1
""", encoding="ascii")
    req = [openssl, "req", "-new", "-newkey", "rsa:2048", "-nodes", "-sha256", "-config", "tls.conf"]
    run([*req, "-x509", "-extensions", "root", "-days", str(days), "-keyout", "ca.key", "-out", "ca"], root, "生成临时根证书")
    config = root / "tls.conf"
    config.write_text(config.read_text(encoding="ascii").replace("LP-MM temporary simulation", "platform.localhost"), encoding="ascii")
    run([*req, "-keyout", "key", "-out", "leaf.csr"], root, "生成临时站点密钥")
    run([openssl, "x509", "-req", "-in", "leaf.csr", "-CA", "ca", "-CAkey", "ca.key", "-set_serial", "2",
         "-days", str(days), "-sha256", "-extfile", "tls.conf", "-extensions", "leaf", "-out", "crt"], root, "签发临时站点证书")
    (root / "ca.key").unlink()
    require((root / "key").stat().st_mode & 0o777 == 0o600, "密钥权限异常")


@contextlib.contextmanager
def database(root, tools):
    require(tools.is_absolute(), "需要 LPMM_TEST_PG_BIN 绝对目录")
    version = run([tools / "postgres", "--version"], root, "未找到 PostgreSQL").strip()
    require(version.endswith(b"(PostgreSQL) 19.0"), "仅支持 PostgreSQL 19.0")
    data = root / "data"
    run([tools / "initdb", "-D", data, "--encoding=UTF8", "--locale=C", "-U", "lpmm_test",
         "--auth-local=trust", "--auth-host=reject"], root, "初始化一次性数据库")
    with (data / "postgresql.conf").open("a", encoding="ascii") as conf:
        conf.write(f"""
listen_addresses = ''
unix_socket_directories = '{root}'
unix_socket_permissions = 0700
port = 59871
shared_buffers = '16MB'
max_connections = 32
lpmm.demo = '{root}'
log_error_verbosity = terse
""")
    ctl = [tools / "pg_ctl", "-w", "-t", "15", "-D", data]
    try:
        run([*ctl, "-l", root / "server.log", "start"], root, "启动一次性数据库")
        yield
    finally:
        if (data / "postmaster.pid").exists():
            try:
                run([*ctl, "-m", "fast", "stop"], root, "关停数据库")
            except LocalError:
                run([*ctl, "-m", "immediate", "stop"], root, "强制关停一次性数据库失败")


@contextlib.contextmanager
def child(args, cwd, env, *, body=None, pass_fds=()):
    proc = subprocess.Popen(args, cwd=cwd, env=env, start_new_session=True, pass_fds=pass_fds,
                            stdin=subprocess.PIPE if body else subprocess.DEVNULL,
                            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        if body:
            with proc.stdin:
                proc.stdin.write(body)
        yield proc
    finally:
        if proc.poll() is None:
            proc.terminate()
            try:
                status = proc.wait(timeout=15)
                if body:
                    require(status == 0, "Hertz 关停失败")
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
                raise LocalError("本地进程未在时限内退出") from None


def healthy(procs):
    require(all(x.poll() is None for x in procs), "子进程提前退出，请检查端口和隔离条件")


def request(root, port, host, path, payload=None, headers=None, method=None):
    # Always dial a literal loopback IP. Verify the certificate against this
    # run's root only. No system proxy, remote resolver, redirect or retry.
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    tls.load_verify_locations(cafile=root / "ca")
    tls.minimum_version = ssl.TLSVersion.TLSv1_3
    with contextlib.closing(http.client.HTTPSConnection("127.0.0.1", port, timeout=4, context=tls)) as conn:
        fields = {"Host": host, "Origin": f"https://{host}", "Sec-Fetch-Site": "same-origin"}
        body = None
        if payload is not None:
            fields["Content-Type"] = "application/json"
            body = json.dumps(payload)
        fields.update(headers or {})
        conn.request(method or ("POST" if body else "GET"), path, body, fields)
        resp = conn.getresponse()
        return resp.status, resp.headers, resp.read(1 << 20)


def wait_for(root, procs, port, host, path):
    until = time.monotonic() + 20
    while not STOP and time.monotonic() < until:
        healthy(procs)
        try:
            status, _, _ = request(root, port, host, path)
            if status == 200:
                return
        except (OSError, http.client.HTTPException):
            pass
        time.sleep(0.1)
    require(STOP, "回环 TLS 服务未按时就绪")


def otp(secret, second, name="sha256"):
    seed = base64.b32decode(secret + "=" * (-len(secret) % 8))
    digest = hmac.digest(seed, struct.pack(">Q", second // 30), name)
    number = struct.unpack_from(">I", digest, digest[-1] & 15)[0] & 0x7fffffff
    return f"{number % 1000000:06d}"


def login_body(row):
    return {"username": row["username"], "password": row["password"],
            "otp": otp(row["totpSha256Base32"], int(time.time()))}


SMOKE_STAGES = {
    21: "打开双站窗口", 22: "客户只读会话", 23: "交易员会话", 24: "参考盘与停发状态",
    25: "持仓快照", 26: "客户会话隔离", 27: "运营只读会话", 28: "健康检查",
    29: "账本账户", 30: "对账批次", 31: "退出与会话清理", 32: "页面与来源检查",
}


def browser(root, stack, node, check, *, hedge=None, site=None):
    require(site is None or (not check and hedge is None and site in ("platform", "ops")), "浏览器站点选择无效")
    require(hedge is None or (not check and hedge in HEDGE_MODES), "浏览器演示模式不兼容")
    cache = Path.home() / ("Library/Caches" if sys.platform == "darwin" else ".cache")
    browsers = os.environ.get("PLAYWRIGHT_BROWSERS_PATH", str(cache / "ms-playwright"))
    require(Path(browsers).is_absolute(), "浏览器缓存需使用绝对目录")
    env = {**environment(root), "PLAYWRIGHT_BROWSERS_PATH": browsers, "LPMM_LOCAL_CERT": str(root / "crt")}
    if os.environ.get("LPMM_CHROME") == "1":
        env["LPMM_CHROME"] = "1"
    command = [node, PROJECT / "scripts" / "local_demo_browser.mjs"]
    if not check:
        mode = f"open-{site}" if site else "open-hedge" if hedge else "open"
        return stack.enter_context(child([*command, mode], root, env))
    accounts = json.loads((root / "users.json").read_bytes())
    private = {role: login_body(accounts[role]) for role in ("platform-reader", "dealer", "ops-reader")}
    stamp = run([*command, "open-hedge", "smoke"], root, "双站浏览器冒烟失败", env=env, timeout=60,
                payload=json.dumps(private).encode(), failure_stages=SMOKE_STAGES).decode("ascii")
    trading_time(stamp)
    return stamp


def client_accounts(root, port, host, security):
    status, _, body = request(root, port, host, "/ops/v1/accounts?kind=CLIENT&limit=10", headers=security)
    require(status == 200, "客户往来账户查询失败")
    page = json.loads(body)
    items = page["items"]
    expected = {(owner, sub, currency) for owner in ("client", "internal")
                for sub in ("SETTLEMENT", "UNALLOCATED") for currency in ("BTC", "USDT")}
    keys = {}
    require(isinstance(items, list) and len(items) == len(expected) and not page.get("nextCursor"), "客户开户行数异常")
    for item in items:
        key = item["ledgerKey"]
        dimension = item["owner"], item["subaccount"], item["currency"]
        require(dimension in expected and item["role"] == item["category"] == "CLIENT"
                and item["status"] == "ACTIVE" and item["balance"] == "0"
                and re.fullmatch(r"A-[0-9a-f]{40}", key), "客户往来账户维度或余额异常")
        expected.remove(dimension)
        require(keys.setdefault(dimension[:2], key) == key, "同一客户子账户跨币键不同")
    require(len(set(keys.values())) == 4, "不同客户或子账户复用了账本键")


def signal_check(payload, *, pending=False):
    items = payload["items"]
    signals = {item["id"]: item for item in items}
    local = {"system", "database", "sweep", "reconciliation"}
    remote = {f"{name}-{what}" for name in ("binance", "bitstamp", "kraken") for what in ("market", "trade")}
    # No process of the wallet runs here, so nobody has looked at the identity provider.
    remote.update({"broker", "alert", "kyc-vendor"})
    require(len(items) == 13 and set(signals) == local | remote
            and all(signals[key]["state"] == ("UNKNOWN" if pending and key == "sweep" else "ONLINE") for key in local)
            and all(signals[key]["state"] == "UNKNOWN" and not signals[key]["lastHealthyAt"]
                    for key in remote), "健康采样不符")
    for key in ("sweep", "reconciliation"):
        row = signals[key]
        raw = row["diagnostics"]
        fields = {d["label"]: d["value"] for d in raw}
        if pending and key == "sweep":
            require(row.get("summary") == "发现待处理事项，需人工核查", "待处理风险未显示")
        require(len(raw) == 2 and set(fields) == {"code", "ageMs"} and fields["code"] == row["state"]
                and re.fullmatch(r"[0-9]{1,18}", fields["ageMs"])
                and re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}\.[0-9]{3}Z", row["lastHealthyAt"])
                and int(fields["ageMs"]) < (15000 if key == "sweep" else 90000), "定时任务诊断不完整")
    return signals["reconciliation"]["lastHealthyAt"]


def observe_cycle(page, original, board, initial, receipt=None, *, ladder_at=None):
    # Only read from the operations site. A refresh cannot start a new run.
    deadline = time.monotonic() + 80
    while not STOP and time.monotonic() < deadline:
        batches = page("reconciliations?limit=2")["items"]
        if batches and batches[0].get("id") != original["id"]:
            head = batches[0]
            require(len(batches) == 2 and batches[1] == original and head["owner"] == "finance"
                    and re.fullmatch(r"B-[1-9][0-9]*", head["id"]) and head["asOf"] > original["asOf"],
                    "第二个定时批次与前次记录不连续")
            # Only the middle cut can contain an indicative, revision-zero
            # position. The browser must have actually observed the ladder.
            ladder = ladder_at is not None
            latest = read_board(page, head, receipt, flat=ladder and receipt is None)
            previous = read_board(page, original, flat=ladder and receipt is not None)
            require(previous == board, "原截点被改写")
            event = receipt["filledAt"] if receipt is not None else ladder_at
            if event is not None:
                require(trading_time(original["asOf"]) < trading_time(event) <= trading_time(head["asOf"]),
                        "参考盘或成交时间不在相邻对账截点内")
            if receipt is None:
                require(opening_facts(previous) == opening_facts(latest), "成交前期初账务发生变化")
            # The commit and the in-process heartbeat are two different operations.
            # A reader can observe the commit just before the signal is published.
            observed = signal_check(page("health"), pending=receipt is not None)
            if observed > max(initial, original["asOf"]):
                require(observed <= head["asOf"], "定时信号不属于当前截点")
                return head, latest, observed
        time.sleep(1)
    raise LocalError("未观察到下一轮定时对账")


# The smoke uses this run's untouched, two-currency opening ledger. There is no
# external statement or approved no-bank scope. Missing evidence must be visible.
LAYERS = {
    "RECON-01": "TRADING", "RECON-02": "ORDER", "RECON-03": "EXTERNAL", "RECON-04": "TRIAL",
    "RECON-05": "TRADING", "RECON-06": "TRADING", "RECON-07": "TRADING", "RECON-08": "EXTERNAL",
    "RECON-09": "EXTERNAL", **{f"SETTLE-0{i}": "SETTLEMENT" for i in range(1, 5)},
}
# Available and frozen for two assets, 16 accounts plus two trial totals,
# one bank-scope warning and the two customer capacity checks.
OPENING = {"RECON-03": 4, "RECON-04": 18, "RECON-09": 1, "SETTLE-04": 2}
FLAT = {**OPENING, "RECON-01": 1, "RECON-05": 1, "RECON-06": 2}

POST_TRADE = {**OPENING, "RECON-01": 1, "RECON-05": 1, "RECON-06": 3, "RECON-07": 2,
              "SETTLE-01": 1, "SETTLE-02": 1, "SETTLE-04": 4}


def opening_facts(board):
    # Line IDs include the batch number. All other opening facts, including
    # missing observations and the bank warning, must survive unchanged.
    return Counter(json.dumps({k: v for k, v in row.items() if k != "id"}, sort_keys=True)
                   for row in board["items"] if row["code"] in OPENING)


def check_flat_position(rows):
    # Both prices on the indicative ladder go through the same position
    # lock. Neither creates a fill, risk event, obligation or budget hold.
    pair = "BTC/USDT"
    expected = [("RECON-01", "NET"), ("RECON-05", "TRADING"),
                ("RECON-06", "POSITION"), ("RECON-06", "REVISION")]
    actual = [(r["code"], r.get("field"), r.get("asset"), r.get("reference"), r["expected"], r["observed"])
              for r in rows if r["code"] not in OPENING]
    require(Counter(actual) == Counter((code, field, pair, pair, "0", "0") for code, field in expected),
            "参考盘初始化的零持仓或修订不符")


def check_post_trade(lines, receipt, cutoff):
    # Compare the committed receipt to the *next* immutable cut. The
    # external evidence is intentionally absent even after local success.
    order, pair = receipt["orderId"], receipt["pair"]
    qty, amount = receipt["quantity"], receipt["amount"]
    filled = trading_time(receipt["filledAt"]).replace(tzinfo=ZoneInfo("UTC"))
    require(filled <= datetime.fromisoformat(cutoff[:-1]+"+00:00"), "成交晚于新批次")
    day = filled.astimezone(ZoneInfo("Asia/Hong_Kong")).date().isoformat()
    by_code = {key: [line for line in lines if line["code"] == key] for key in POST_TRADE}
    settle = by_code["SETTLE-01"][0]["reference"]
    risk = [x["reference"] for x in by_code["RECON-06"] if x["field"] == "ROLLING"]
    hold = [x["reference"] for x in by_code["SETTLE-04"] if x["field"] == "HOLD"]
    require(re.fullmatch(r"S[1-9][0-9]*", settle) and len(risk) == len(hold) == 1
            and re.fullmatch(r"E[1-9][0-9]*", risk[0])
            and re.fullmatch(r"B[1-9][0-9]*/H[1-9][0-9]*/"+settle, hold[0]), "交收或额度关联异常")
    expected = [
        ("RECON-01", pair, "NET", pair, "-"+qty),
        ("RECON-05", pair, "TRADING", pair, qty),
        ("RECON-06", pair, "POSITION", pair, "-"+qty),
        ("RECON-06", pair, "REVISION", pair, "1"),
        ("RECON-06", pair, "ROLLING", risk[0], "-"+qty),
        ("RECON-07", pair, "PRICE", order, "EXACT"),
        ("RECON-07", pair, "LEG", order, "EXACT"),
        ("SETTLE-01", "USDT", "UNPAID", settle, amount),
        ("SETTLE-02", "BTC", "UNDELIVERED", settle, qty),
        ("SETTLE-04", "USD", "DAILY", day, held(amount)),
        ("SETTLE-04", "USD", "HOLD", hold[0], held(amount)),
        ("SETTLE-04", "USD", "USED", "client", held(amount)),
        ("SETTLE-04", "USD", "USED", "internal", "0"),
    ]
    observed = [(x["code"], x["asset"], x["field"], x["reference"], x["observed"])
                for x in lines if x["code"] not in ("RECON-03", "RECON-04", "RECON-09")]
    require(Counter(observed) == Counter(expected), "新批次未按原单完整核对头寸、价格、应收应付与占用")


def check_board(board, batch, receipt=None, *, flat=False):
    def summary(layer, code, count):
        missing = count if layer == "EXTERNAL" else 0
        state = "UNKNOWN" if missing else "MATCH" if count else "EMPTY"
        return dict(layer=layer, code=code, state=state, count=str(count), missing=str(missing),
                    differences="0", unexplained="0")

    bid, cutoff = batch["id"], board.get("asOf", "")
    require(re.fullmatch(r"B-[1-9][0-9]*", bid) and board.get("batch") == bid
            and board.get("entity") == "issuer" and board.get("owner") == batch["owner"] == "finance"
            and board.get("state") == "UNKNOWN" and board.get("bankScope") == "UNCONFIRMED"
            and board.get("zone") == "Asia/Hong_Kong" and board.get("nextCursor") == ""
            and re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}[.][0-9]{6}Z", cutoff)
            and cutoff[:-4]+"Z" == batch["asOf"], "对账范围、状态或截止时间异常")
    day = datetime.fromisoformat(cutoff[:-1]+"+00:00").astimezone(ZoneInfo("Asia/Hong_Kong")).date()
    require(board.get("day") == day.isoformat(), "对账营业日异常")
    rows = board["items"]
    counts = POST_TRADE if receipt is not None else FLAT if flat else OPENING
    require(isinstance(rows, list) and Counter(row.get("code") for row in rows) == counts, "对账明细不全")
    ids = set()
    for row in rows:
        code = row["code"]
        reason = {"RECON-03": "MISSING_EXTERNAL", "RECON-09": "UNCONFIRMED"}.get(code, "")
        prefix = "K" if code == "RECON-09" else "D" if reason else "M"
        ident = row.get("id", "")
        require(re.fullmatch(f"{prefix}-{bid[2:]}-[0-9]+", ident) and ident not in ids
                and row.get("layer") == LAYERS[code] and row.get("reason") == reason
                and row.get("state") == ("UNKNOWN" if reason else "MATCH")
                and row.get("severity") == ("YELLOW" if reason else "NONE")
                and row.get("verification") is None
                and (reason or row["expected"] == row["observed"]), "对账明细、核实或分层异常")
        ids.add(ident)
    if receipt is not None:
        check_post_trade(rows, receipt, cutoff)
    elif flat:
        check_flat_position(rows)
    expected = {code: summary(layer, code, counts.get(code, 0)) for code, layer in LAYERS.items()}
    totals = Counter(row["layer"] for row in rows)
    groups = {layer: summary(layer, "", totals[layer]) for layer in set(LAYERS.values())}
    for name, key, wanted in (("checks", "code", expected), ("layers", "layer", groups)):
        entries = board.get(name)
        require(isinstance(entries, list) and len(entries) == len(wanted)
                and {row.get(key): row for row in entries} == wanted, "对账汇总与明细不符")


def read_board(page, batch, receipt=None, *, flat=False):
    limit = sum((POST_TRADE if receipt is not None else FLAT if flat else OPENING).values())
    url = "reconciliations/" + batch["id"] + "/board?limit=100"
    header, lines, seen, cursor = None, [], set(), ""
    while True:
        result = page(url + ("&" + urlencode({"cursor": cursor}) if cursor else ""))
        scope = {k: v for k, v in result.items() if k not in {"items", "nextCursor"}}
        require(header is None or header == scope, "对账分页截点或汇总改变")
        header = scope
        rows, cursor = result.get("items"), result.get("nextCursor")
        require(isinstance(rows, list) and rows
                and isinstance(cursor, str) and len(cursor) <= 128 and cursor not in seen, "对账分页不完整")
        require(len(lines) + len(rows) <= limit, "对账明细超出当前阶段预期")
        lines.extend(rows)
        if not cursor:
            board = dict(scope, items=lines, nextCursor="")
            check_board(board, batch, receipt, flat=flat)
            return board
        seen.add(cursor)


def reporting(root, port, host, security, initial=None, *, ladder_at=None):
    def page(path):
        status, _, body = request(root, port, host, "/ops/v1/" + path, headers=security)
        require(status == 200, "运营报表查询失败")
        result = json.loads(body)
        require(isinstance(result["items"], list), "运营报表缺少明细")
        return result

    # The scheduler captures the two opening journals before serving requests.
    require(not page("movements?limit=1")["items"], "存在非预期资金登记")
    batches = page("reconciliations?limit=1")["items"]
    require(len(batches) == 1 and re.fullmatch(r"B-[1-9][0-9]*", batches[0].get("id", ""))
            and batches[0].get("owner") == "finance", "定时对账未生成批次")
    batch = batches[0]
    board = read_board(page, batch)
    if initial is not None:
        batch, board, initial = observe_cycle(page, batch, board, initial, ladder_at=ladder_at)
    journals = page("journals?limit=1")["items"]
    require(len(journals) == 1 and journals[0]["kind"] == "OPENING", "缺少演示期初分录")
    balances = page("balances?tab=balances&currency=USDT&limit=1")
    require(len(balances["items"]) == 1 and balances["items"][0]["currency"] == "USDT"
            and balances["snapshot"], "余额筛选或快照异常")
    intent = dict(operationId="demo-export", tab="balances", currency="USDT", snapshot=balances["snapshot"])
    code, _, raw = request(root, port, host, "/ops/v1/balances/export", intent, security)
    require(code == 200, "合成报表导出失败")
    result = json.loads(raw)
    receipt, download = result["receipt"], result["download"]
    data = base64.b64decode(download["data"], validate=True)
    require(receipt["operationId"] == intent["operationId"] and receipt["status"] == "APPLIED"
            and receipt["audit"]["kind"] == "BALANCE_EXPORT"
            and receipt["audit"]["newValue"] == download["sha256"] == hashlib.sha256(data).hexdigest()
            and download["rows"] > 0 and data.count(b"\r\n") == download["rows"] + 1
            and b"'USDT" in data and b"'BTC" not in data, "合成报表内容或审计摘要异常")
    if initial is not None:
        return lambda receipt: observe_cycle(page, batch, board, initial, receipt, ladder_at=ladder_at)


def trading_time(value):
    require(isinstance(value, str) and re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}[.][0-9]{3}Z", value),
            "合成成交时间格式异常")
    try:
        return datetime.strptime(value, "%Y-%m-%dT%H:%M:%S.%fZ")
    except ValueError:
        raise LocalError("合成成交时间格式异常") from None


def synthetic_trade(root, port, host, security):
    quote = {"pair": "BTC/USDT", "side": "BUY", "quantity": "0.05"}
    status, _, body = request(root, port, host, "/v1/quotes", quote, security)
    require(status == 200, "客户报价失败")
    q = json.loads(body)
    levels = [{"quantity": "0.05", "price": "70070"}, {"quantity": "0.1", "price": "70090"},
              {"quantity": "0.2", "price": "70120.02"}]
    require(isinstance(q, dict) and isinstance(q.get("quoteId"), str) and q["quoteId"]
            and q.get("pair") == quote["pair"] and q.get("side") == quote["side"] and q.get("levels") == levels
            and q.get("revision") == "1" and q.get("usedQuantity") == "0"
            and q.get("remainingQuantity") == q.get("maxQuantity") == "0.2", "合成报价不符")
    order = {"clientOrderId": "demo-only", "quoteId": q["quoteId"], "quantity": quote["quantity"],
             "seenPrice": levels[0]["price"]}
    code, _, body = request(root, port, host, "/v1/orders", order, security)
    require(code in (200, 201), "合成下单失败")
    receipt = json.loads(body)
    expected = dict(quote, clientOrderId=order["clientOrderId"], quoteId=q["quoteId"], price=order["seenPrice"],
                    amount="3503.5", usedQuantity="0.05", remainingQuantity="0.15", revision="2",
                    remainingLevels=[{"quantity": "0.05", "price": "70090"}, {"quantity": "0.15", "price": "70120.02"}])
    require(isinstance(receipt, dict) and set(receipt) == set(expected) | {"orderId", "fillId", "filledAt"}
            and all(receipt[k] == v for k, v in expected.items())
            and re.fullmatch(r"O[1-9][0-9]*", receipt["orderId"]) and re.fullmatch(r"F[1-9][0-9]*", receipt["fillId"])
            and trading_time(q.get("serverTime")) <= trading_time(receipt["filledAt"]) <= trading_time(q.get("expiresAt")),
            "合成成交回执不符")
    code, _, body = request(root, port, host, "/v1/orders/by-client-id/demo-only", headers=security)
    require(code == 200 and receipt == json.loads(body), "查原单不符")
    return receipt


def smoke(root, api_only, cycle=False, *, ladder_at=None):
    accounts = json.loads((root / "users.json").read_bytes())
    customer, operator = "platform.localhost:5173", "ops.localhost:5174"
    platform, ops = (8080, 8081) if api_only else (5173, 5174)
    opened, postcheck = [], None
    for host, port, role, prefix in ((operator, ops, "operator", "/ops/v1"), (customer, platform, "customer", "/v1")):
        row = accounts[role]
        login = login_body(row)
        endpoint = prefix + "/session/login"
        wrong = operator if host == customer else customer
        code, headers, _ = request(root, port, host, endpoint, login, {"Origin": f"https://{wrong}"})
        require(code == 403 and not headers.get("Set-Cookie"), "跨源访问未拒绝")
        accepted = {otp(row["totpSha256Base32"], int(time.time()) + offset) for offset in (-30, 0, 30)}
        wrong_code = next(f"{i:06d}" for i in range(4) if f"{i:06d}" not in accepted)
        code, headers, _ = request(root, port, host, endpoint, {**login, "otp": wrong_code})
        require(code in (401, 403) and not headers.get("Set-Cookie"), "2FA 失败校验")
        code, headers, body = request(root, port, host, endpoint, login)
        cookie = headers.get("Set-Cookie", "")
        require(code == 200 and cookie.startswith("__Host-lpmm-") and all(
            field in cookie.split("; ") for field in ("Secure", "HttpOnly", "Path=/", "SameSite=Strict")), "登录或 Cookie 策略异常")
        # Check the one-use rule now. A check after the two scheduling
        # intervals would only demonstrate expiry.
        replay, again, _ = request(root, port, host, endpoint, login)
        current = int(time.time())
        require(login["otp"] in {otp(row["totpSha256Base32"], current + step) for step in (0, -30)}
                and replay in (401, 403) and not again.get("Set-Cookie"), "有效期内动态口令重复使用未被拒绝")
        ticket = json.loads(body)
        require(ticket["role"] == role and ticket["principal"] == row["username"], "会话作用域异常")
        security = {"Cookie": cookie.split(";")[0], "X-CSRF-Token": ticket["csrf"]}
        session_headers = security.copy()
        if host == customer:
            security["X-Account-ID"] = ticket["account"]
        path = prefix + ("/health" if host == operator else "/pairs")
        incomplete = {k: v for k, v in security.items() if k != "X-CSRF-Token"}
        require(request(root, port, host, path, headers=incomplete)[0] == 403, "缺少 CSRF 仍能访问")
        status, _, body = request(root, port, host, path, headers=security)
        require(status == 200, "认证查询失败")
        if host == operator:
            initial = signal_check(json.loads(body))
            client_accounts(root, port, host, security)
            postcheck = reporting(root, port, host, security, initial if cycle else None, ladder_at=ladder_at)
        else:
            receipt = synthetic_trade(root, port, host, security)
            if cycle:
                postcheck(receipt)
        opened.append((port, host, prefix, path, session_headers, security))
    for port, host, prefix, path, session_headers, security in opened:
        require(request(root, port, host, prefix + "/session/logout", {}, session_headers)[0] == 204, "注销失败")
        require(request(root, port, host, path, headers=security)[0] in (401, 403), "旧凭据仍有效")


def launch(root, args):
    body = migrations(BACKEND / "db" / "migrations")
    build(root, body, hedge=args.hedge)
    certificate(root)
    tools = Path(os.environ.get("LPMM_TEST_PG_BIN", ""))
    node = shutil.which("node")
    if not args.api_only:
        require(node and all((WEB / f"apps/{name}/dist/index.html").is_file() for name in ("platform", "ops")), "需要 Node 和双站生产构建")
        required = json.loads((WEB / "package.json").read_text(encoding="utf-8"))["engines"]["node"]
        require(run([node, "--version"], root, "Node 版本").strip() == f"v{required}".encode(), "Node 版本不符")
    if STOP:
        return
    with database(root, tools), contextlib.ExitStack() as stack:
        env = environment(root)
        proc = stack.enter_context(child([root / "lpmm", "--local-demo"], root, api_environment(root), body=body))
        processes = [proc]
        sites = (("platform", 8080, 5173, "/healthz"), ("ops", 8081, 5174, "/ops/healthz"))
        for site, port, web_port, health in sites:
            host = f"{site}.localhost:{web_port}"
            wait_for(root, processes, port, host, health)
            if STOP:
                return
            if not args.api_only:
                proxy = {**env, f"LPMM_{site.upper()}_API": f"https://127.0.0.1:{port}",
                         "LPMM_LOCAL_CERT": str(root / "crt"), "LPMM_LOCAL_KEY": str(root / "key"), "LPMM_LOCAL_CA": str(root / "ca")}
                processes.append(stack.enter_context(child([node, "scripts/loopback.mjs", site], WEB, proxy)))
                wait_for(root, processes, web_port, host, "/app")
        require((root / "users.json").stat().st_mode & 0o777 == 0o600, "账户文件权限异常")
        if STOP:
            return
        if args.smoke:
            stamp = browser(root, stack, node, True) if args.browser else None
            smoke(root, args.api_only, args.observe_cycle, ladder_at=stamp)
            healthy(processes)
            return
        chrome = browser(root, stack, node, False, hedge=args.hedge) if args.browser else None
        print(f"仅本地合成环境，{args.seconds} 秒后销毁。Ctrl-C 可提前退出。", flush=True)
        if not args.api_only:
            print("https://platform.localhost:5173/app   https://ops.localhost:5174/app", flush=True)
        if args.hedge:
            if args.browser:
                print("客户交易与内网运营在主窗口的两个标签页，交易员在独立窗口。先分别登录，再开始演示。", flush=True)
            print(f"模拟自动对冲 {args.hedge} 已启用，仅本次临时库和模拟场所。停发后只查原单。", flush=True)
        print(f"一次性账户文件 {root / 'users.json'}", flush=True)
        until = time.monotonic() + args.seconds
        while not STOP and time.monotonic() < until:
            healthy(processes)
            if chrome and chrome.poll() is not None:
                require(chrome.returncode == 0, "演示浏览器异常退出")
                return
            time.sleep(0.2)


def main():
    p = argparse.ArgumentParser(description=__doc__)
    mode = p.add_mutually_exclusive_group()
    mode.add_argument("--browser", action="store_true", help="在独立且只信任当次站点证书的 Chromium 中打开，搭配 --smoke 时自动验证")
    mode.add_argument("--api-only", action="store_true", help="只启动受限 TLS 双 API")
    p.add_argument("--hedge", choices=HEDGE_MODES, help="显式开启本机模拟场所的自动对冲，默认只扫描。自动验收另用 rehearse_hedge.py")
    p.add_argument("--smoke", action="store_true", help="运行真实双站会话、健康和报价成交回环后退出")
    p.add_argument("--observe-cycle", action="store_true", help="与 --smoke 一起验证三次定时批次、成交后余额与旧截点")
    p.add_argument("--seconds", type=int, default=900, help="1 到 3300 秒，默认 900")
    args = p.parse_args()
    require(not args.hedge or not args.smoke, "自动对冲请使用 rehearse_hedge.py 验收，常规冒烟只验证扫描")
    require(not args.observe_cycle or args.smoke, "验证相邻批次需要 --smoke")
    require(1 <= args.seconds <= 3300, "演示时长须在 1~3300 秒")
    os.umask(0o077)
    for sig in signal.SIGINT, signal.SIGTERM:
        signal.signal(sig, stop)
    root = Path(tempfile.mkdtemp(prefix="lpmm-demo-", dir="/tmp")).resolve()
    try:
        launch(root, args)
    finally:
        if (root / "data/postmaster.pid").exists():
            raise LocalError("一次性 PG 未退出，请检查私有临时目录")
        shutil.rmtree(root)
    if args.smoke:
        require(not STOP, "冒烟验证中断")
        if args.observe_cycle:
            print("三次定时对账完成，成交进入新批次，原批次与明细保留。外部凭据仍缺，扫描已提示未决。")
        scope = ("双 API（未验网页）" if args.api_only else
                 "双站代理及浏览器只读登录、交易员窗口隔离" if args.browser else "双站代理（未验浏览器交互）")
        print(f"本机合成环境 {scope}。TLS、2FA、CSRF、健康采样、双客户开户、运营报表与导出、合成成交、查原单和退出验证通过")


if __name__ == "__main__":
    try:
        main()
    except LocalError as err:
        sys.exit(str(err))
    except (OSError, ValueError, KeyError, http.client.HTTPException):
        sys.exit("本地环境或回环验证失败，未输出私有数据")
