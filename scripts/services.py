"""Foreground service supervisor for the persistent, local-only T43 installation."""
import argparse
from contextlib import contextmanager, ExitStack
import fcntl
import os
from pathlib import Path
import select
import shutil
import socket
import ssl
import signal
import stat
import subprocess
import sys
import tempfile
import time

import local_demo as local
from local_demo import PROJECT, WEB, BACKEND, LocalError, api_environment, require, environment, run

SITES = {"platform": (5173, 8080, "/healthz"), "ops": (5174, 8081, "/ops/healthz")}
ROLES = ("worker", "platform", "ops", "web-platform", "web-ops")
# The wallet shares only the database. "dev" keeps starting the institution
# sites, and both wallet processes start and stop on their own.
WALLET = ("wallet", "web-wallet")
KNOWN = {**SITES, "wallet": (5175, 8082, "/wallet/healthz")}
MARKER = "LP-MM persistent local test environment v1\n"


def home(location, create=False):
    # The default is Git-ignored. Never initialize the root of an unrelated tree.
    require(location.is_absolute() and len(os.fsencode(location)) <= 84
            and not any(c in str(location) for c in "'\\,\n\r\t")
            and location == location.resolve(), "运行目录须为真实绝对路径，最多 84 字节，不能包含引号、反斜杠、逗号或控制字符")
    marker = location / ".lpmm-local"
    if create and not location.exists():
        location.mkdir(parents=True, mode=0o700)
        with marker.open("x", encoding="utf8") as out:
            out.write(MARKER + str(location))
    require(location.is_dir() and location.stat().st_uid == os.getuid()
            and stat.S_IMODE(location.stat().st_mode) == 0o700
            and not marker.is_symlink() and marker.is_file()
            and marker.read_text() == MARKER + str(location),
            "运行目录未初始化、已移动或权限异常。请先运行 mise run db:migrate")
    return location


@contextmanager
def lock(root, name, *, block=False):
    fd = os.open(root / (name + ".lock"), os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600)
    try:
        try:
            fcntl.flock(fd, fcntl.LOCK_EX if block else fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise LocalError(f"{name} 已在运行") from None
        yield
    finally:
        os.close(fd)


def tls(root):
    files = ("ca", "crt", "key")
    # Issue a new leaf at startup only when needed. No system trust changes.
    if any((root / name).exists() for name in files):
        require(all((root / name).is_file() and not (root / name).is_symlink() for name in files),
                "本机 TLS 文件不完整")
        openssl = shutil.which("openssl")
        require(openssl, "需要 openssl")
        if subprocess.run([openssl, "x509", "-checkend", "86400", "-in", root / "crt", "-noout"],
                          stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode == 0:
            return
    with tempfile.TemporaryDirectory(dir=root) as tmp:
        local.certificate(Path(tmp), days=365)
        for name in files:
            (Path(tmp) / name).replace(root / name)


def wallet_certificate(root):
    # Replacing an installed leaf would silently void the trust already
    # granted to the other two sites. Ask instead.
    require((root / "crt").is_file(), "请先运行 mise run dev:cert init")
    text = run(["openssl", "x509", "-in", root / "crt", "-noout", "-text"], root, "无法检查站点证书")
    require(b"DNS:wallet.localhost" in text,
            "本机站点证书早于钱包站点。请先停止全部本机服务，移走运行目录中的 ca、crt、key，再运行 mise run dev:cert init，原先授予的浏览器信任需重新设置")


def pg_tools():
    tools = Path(os.environ.get("LPMM_TEST_PG_BIN", PROJECT / ".local/pg19/bin"))
    require(tools.is_absolute() and all(os.access(tools / exe, os.X_OK) for exe in ("initdb", "pg_ctl", "postgres")),
            "请指定 PostgreSQL 19.0 工具目录 LPMM_TEST_PG_BIN")
    return tools


def sql_command(root, user):
    # Only use the private installation socket. Ignore client startup files.
    # Never grant UPDATE(balance) just to allow an account to be closed.
    psql = pg_tools() / "psql"
    if not psql.exists():
        psql = shutil.which("psql")
    require(psql, "常驻服务联验需要 psql")
    return [psql, "-X", "-w", "-qAt", "-v", "ON_ERROR_STOP=1", "-h", root, "-p", "59871",
            "-d", "postgres", "-U", user]


def initdb(root, tools):
    data = root / "data"
    if data.exists() or data.is_symlink():
        require(not data.is_symlink() and (data / "PG_VERSION").read_text().strip() == "19",
                "拒绝沿用异常数据库目录")
        return
    # A failed initdb never replaces an existing cluster.
    with tempfile.TemporaryDirectory(dir=root) as work:
        fresh = Path(work) / "data"
        run([tools / "initdb", "-D", fresh, "--encoding=UTF8", "--locale=C", "-U", "lpmm_test",
             "--auth-local=trust", "--auth-host=reject"], root, "初始化独立 PG19 失败")
        with (fresh / "postgresql.conf").open("a", encoding="utf8") as conf:
            conf.write(f"""
listen_addresses = ''
unix_socket_directories = '{root}'
unix_socket_permissions = 0700
port = 59871
shared_buffers = '32MB'
lpmm.runtime = '{root}'
log_error_verbosity = terse
""")
        fresh.rename(data)


@contextmanager
def database(root, dedicated=False, create=False, *, share=False):
    tools = pg_tools()
    require(run([tools / "postgres", "--version"], root, "检查 PG 失败").strip().endswith(b"(PostgreSQL) 19.0"),
            "只支持 PostgreSQL 19.0")
    data = root / "data"
    ctl = [tools / "pg_ctl", "-w", "-t", "20", "-D", data]
    # Keep the mutex through short maintenance actions. A short-lived
    # owner must never lend its temporary process to a long-lived server.
    with ExitStack() as control:
        control.enter_context(lock(root, "pg-control"))
        if create:
            initdb(root, tools)
        require(not data.is_symlink() and (data / "PG_VERSION").is_file(), "请先执行 mise run db:migrate")
        status = subprocess.run([*ctl, "status"], cwd=root, env=environment(root),
                                stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode
        require(status in (0, 3), "检查本机 PG 失败")
        owned = status == 3
        require(owned or not dedicated, "数据库已在运行")
        if owned:
            run([*ctl, "-l", root / "postgres.log", "start"], root, "本机 PG 启动失败，检查私有目录中的 postgres.log")
        if dedicated or share:
            control.close()
        try:
            yield
        finally:
            if owned:
                if dedicated or share:
                    control.enter_context(lock(root, "pg-control", block=True))
                run([*ctl, "-m", "fast", "stop"], root, "本机 PG 未正常停止，数据已保留")


def backend(root, *, fixture=False):
    # A harness asks for the test program by name. Every other build is the released one.
    flags = [local.SIMULATION, "-ldflags", local.FIXTURE_FLAGS] if fixture else ["-trimpath"]
    binary = root / "lpmm"
    env = {k: os.environ[k] for k in ("HOME", "GOPATH", "GOMODCACHE", "GOCACHE", "PATH") if k in os.environ}
    env.update(GOTOOLCHAIN="local", GOENV="off", GOWORK="off", GOPROXY="off", GOVCS="*:off", GOTELEMETRY="off")
    with tempfile.TemporaryDirectory(dir=root) as tmp:
        dest = Path(tmp) / "lpmm"
        subprocess.run(["go", "build", "-mod=readonly", "-buildvcs=false", *flags, "-o", dest, "./cmd/lpmm"],
                       cwd=BACKEND, env=env, check=True)
        dest.replace(binary)
    return binary


def build_web(site=None):
    target = "build" + (":" + site if site else "")
    # Some Linux pnpm launchers rely on the shell's exec format fallback.
    # Keep the script static and pass the build target as a positional arg.
    subprocess.run(["sh", "-ec", 'pnpm exec node scripts/runtime.mjs && pnpm run "$1"', "build", target],
                   cwd=WEB, check=True)


def go_command(root, action):
    return [root / "lpmm", "--runtime", root, "--action", action]


def worker_command(root):
    """Name the fixed book of a harness binary. Any other worker needs a source of its own."""
    binary = root / "lpmm"
    fixed = binary.is_file() and local.FIXTURE_KEY in binary.read_bytes()
    return go_command(root, "worker") + (["--market", "synthetic"] if fixed else [])


PUBLIC_MARKETS = ("binance", "bitstamp", "kraken", "multi")


def market_flags(root, mode):
    if mode in PUBLIC_MARKETS:
        return ["--market", mode]
    require(mode == "testnet" and root != (PROJECT / ".local/services").resolve(),
            "测试网必须设置 LPMM_DEV_ROOT 指向独立新目录")
    grant = Path(os.environ.get("LPMM_TESTNET_FILE", ""))
    require(grant.is_absolute() and grant.is_file(), "请通过 LPMM_TESTNET_FILE 指定测试网授权文件绝对路径")
    return ["--market", mode, "--testnet-file", grant]


def maintenance(root, action, merchant=None, *, flags=()):
    args = go_command(root, action) + list(flags)
    if merchant is not None:
        args += ["--merchant", merchant]
    subprocess.run(args, cwd=root, env=environment(root), check=True, stdin=subprocess.DEVNULL)
    print(f"本机 {action} 完成", flush=True)


def web_command(root, site, *, ports=None):
    port, api = KNOWN[site][:2] if ports is None else ports
    env = dict(environment(root), LPMM_SITE_CERT=str(root / "crt"), LPMM_SITE_KEY=str(root / "key"),
               LPMM_SITE_CA=str(root / "ca"), LPMM_SITE_LISTEN="127.0.0.1", LPMM_SITE_PORT=str(port),
               LPMM_SITE_API=f"https://127.0.0.1:{api}", LPMM_SITE_ORIGIN=f"https://{site}.localhost:{port}")
    return [shutil.which("node"), WEB / "artifacts/sites" / site / "site.mjs", site], env


@contextmanager
def service(root, role, *, database_file=None, flags=(), ports=None):
    with lock(root, role):
        web = role.startswith("web-")
        site = role.removeprefix("web-")
        # As in the cluster, only the platform API is told about the switches.
        args, env = web_command(root, site, ports=ports) if web else (
            go_command(root, role), api_environment(root) if role == "platform" else environment(root))
        if role == "worker":
            args = [*args, *flags] if flags else worker_command(root)
        else:
            port, api = KNOWN[site][:2] if ports is None else ports
            host = f"{site}.localhost:{port}"
            if ports is not None and not web:
                args.extend((f"--{site}", f"127.0.0.1:{api}", f"--{site}-origin", f"https://{host}"))
        if database_file is not None:
            require(role == "worker", "仅用于验证独立任务进程")
            args.extend(("--database-file", database_file))
        proc = subprocess.Popen(args, env=env, cwd=root, stdin=subprocess.DEVNULL,
                                stdout=subprocess.PIPE if role == "worker" else subprocess.DEVNULL, start_new_session=True)
        try:
            if role == "worker":
                require(select.select([proc.stdout], [], [], 60 if flags else 20)[0] and
                        proc.stdout.readline(128) == b"LPMM_WORKER_READY\n" and proc.poll() is None,
                        "后台任务未就绪，检查主库和单实例锁")
            else:
                local.wait_for(root, [proc], port if web else api, host, "/app" if web else KNOWN[site][2])
            print(f"已启动 {role}  PID {proc.pid}", flush=True)
            yield proc
        finally:
            if proc.stdout is not None:
                proc.stdout.close()
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=18)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait()
                    raise LocalError(f"{role} 未在时限内关闭") from None


def wait(procs):
    while not local.STOP:
        for name, proc in procs.items():
            if proc.poll() is not None:
                raise LocalError(f"{name} 意外退出")
        time.sleep(0.25)


def check_sites(root, site=None):
    sites = [site] if site else list(SITES)
    require(all(k in KNOWN for k in sites), "未识别的本机站点")
    expected = ssl.PEM_cert_to_DER_cert((root / "crt").read_text(encoding="ascii"))
    tls_client = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    tls_client.load_verify_locations(cafile=root / "ca")
    tls_client.minimum_version = ssl.TLSVersion.TLSv1_3
    links = []
    for k in sites:
        port = KNOWN[k][0]
        host = k + ".localhost"
        try:
            with socket.create_connection(("127.0.0.1", port), timeout=3) as sock, \
                    tls_client.wrap_socket(sock, server_hostname=host) as peer:
                require(peer.getpeercert(binary_form=True) == expected, "站点与本机服务证书不符")
        except OSError:
            raise LocalError(f"{host} 不可用，请先启动对应本机站点并核对证书") from None
        links.append(f"https://{host}:{port}/app")
    return links


def open_default(root, site):
    for url in check_sites(root, site):
        opener = ["/usr/bin/open"] if sys.platform == "darwin" else ["xdg-open"]
        subprocess.run([*opener, url], check=True, timeout=15)
        print(url)


def running(root):
    # A repeated dev invocation must not rebuild or terminate another terminal's services.
    active = []
    for name in ROLES:
        try:
            with lock(root, name):
                pass
        except LocalError:
            active.append(name)
    if not active:
        return False
    require(len(active) == len(ROLES), "部分服务已在独立运行，请分别启动其余进程。已运行 " + ", ".join(active))
    links = check_sites(root)
    for site, (port, api, health) in SITES.items():
        status, _, _ = local.request(root, api, f"{site}.localhost:{port}", health)
        require(status == 200, f"{site} API 尚未就绪")
    print("本机服务已在运行，继续使用原终端和数据库。", *links, sep="\n")
    print("打开站点用 mise run dev:browser，查看测试账号用 mise run dev:accounts")
    return True


def start(root, roles, *, flags=()):
    with ExitStack() as stack:
        procs = {name: stack.enter_context(service(root, name, flags=flags)) for name in roles}
        for site, (port, _, _) in KNOWN.items():
            if "web-" + site in roles:
                print(f"https://{site}.localhost:{port}/app", flush=True)
        print("本机测试环境。Ctrl-C 停止本次启动的服务，保留数据。", flush=True)
        if len(roles) > 1:
            print("另开终端执行 mise run dev:browser，查看测试账号用 mise run dev:accounts。", flush=True)
        wait(procs)


def execute(root, command, argument=None):
    if command == "browser":
        open_default(root, argument)
    elif command == "dev" and running(root):
        require(not argument, "切换行情前请先停止原服务，当前模式没有更改")
        return
    elif command == "onboard":
        merchant = argument
        with lock(root, "onboard"), database(root):
            backend(root)
            maintenance(root, "onboard", merchant)
            print(f"测试商户账号文件 {root / ('users-' + merchant + '.json')}，请勿外传。")
    elif command == "db":
        with database(root, dedicated=True):
            print("本机 PG19 已启动。Ctrl-C 关闭数据库，数据保留。", flush=True)
            wait({})
    elif command in (*ROLES, *WALLET):
        if command in WALLET:
            wallet_certificate(root)
        if command.startswith("web-"):
            build_web(command[4:])
        else:
            backend(root)
        start(root, [command], flags=market_flags(root, "multi") if command == "worker" else ())
    else:
        argument = argument or "multi"
        flags = market_flags(root, argument) if command == "dev" else ()
        with lock(root, "maintenance"):
            if command == "dev":
                build_web()
            backend(root)
            with database(root, create=command in ("migrate", "dev"), share=command == "dev"):
                if command in ("migrate", "dev"):
                    tls(root)
                    maintenance(root, "migrate")
                if command in ("seed", "dev"):
                    maintenance(root, "seed", flags=flags if argument == "testnet" else ())
                if command == "dev":
                    print("行情模式", argument, flush=True)
                    start(root, ROLES, flags=flags)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("command", choices=(*ROLES, *WALLET, "dev", "db", "browser", "migrate", "seed", "onboard"))
    parser.add_argument("argument", nargs="?")
    args = parser.parse_args()
    if args.command == "browser":
        if args.argument is not None and args.argument not in KNOWN:
            parser.error("browser 后可指定 platform、ops 或 wallet")
    elif args.command == "dev":
        if args.argument not in (None, *PUBLIC_MARKETS, "testnet"):
            parser.error("dev 仅支持 binance、bitstamp、kraken、multi 公开行情或 testnet 独立测试网")
    elif (args.command == "onboard") != (args.argument is not None):
        parser.error("仅 onboard 需要一个商户代号，例如 test-alpha")
    os.umask(0o077)
    for sig in signal.SIGTERM, signal.SIGINT:
        signal.signal(sig, local.stop)
    try:
        location = Path(os.environ.get("LPMM_DEV_ROOT", PROJECT / ".local/services"))
        root = home(location, args.command in ("migrate", "dev"))
        execute(root, args.command, args.argument)
        return 0
    except (LocalError, OSError, subprocess.SubprocessError) as exc:
        print(str(exc) if isinstance(exc, LocalError) else f"{args.command} 失败，请检查依赖、数据库及服务配置", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
