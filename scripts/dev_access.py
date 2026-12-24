"""Local CLI only. Never expose test credentials over HTTP or accept an external seed."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import ssl
import stat
import subprocess
import sys
import tempfile
import time

import services as svc
from local_demo import LocalError, otp, require, run

PRIMARY = {"customer": "buyer", "dealer": "dealer", "operator": "finance",
           "platform-reader": "viewer", "ops-reader": "observer"}
SITE_NAMES = {"platform.localhost", "ops.localhost"}


def accounts(root, merchant):
    if merchant:
        require(re.fullmatch(r"test-[a-z][a-z0-9]{1,15}", merchant) and not re.search(r"\d{8}", merchant),
                "商户代号无效，例如 test-alpha")
    names = {"customer": "buyer-" + merchant, "platform-reader": "viewer-" + merchant} if merchant else PRIMARY
    path = root / (f"users-{merchant}.json" if merchant else "users.json")
    with os.fdopen(os.open(path, os.O_NOFOLLOW | os.O_NONBLOCK | os.O_RDONLY), "rb") as f:
        s = os.fstat(f.fileno())
        require(stat.S_ISREG(s.st_mode) and s.st_uid == os.getuid() and s.st_nlink == 1
                and stat.S_IMODE(s.st_mode) == 0o600 and 0 < s.st_size <= 16384, "测试账号文件须为当前用户的 0600 私有文件")
        data = f.read(16385)
    # Match the local seed receipt before parsing a password or generating a code.
    # Connect only over this installation's private socket. No inherited PG* inputs.
    psql = svc.pg_tools() / "psql"
    if not psql.is_file():
        psql = shutil.which("psql")
    require(psql, "本机账号校验需要 psql")
    source = (f"lpmm_runtime_merchants WHERE merchant='{merchant}'" if merchant else "lpmm_runtime_seed WHERE singleton")
    sql = f"""BEGIN READ ONLY; SELECT users_hash FROM public.{source}
       AND inet_server_addr() IS NULL AND current_setting('listen_addresses')=''
       AND current_setting('lpmm.runtime')=:'expected' AND current_setting('unix_socket_directories')=:'expected'
       AND current_setting('data_directory')=current_setting('lpmm.runtime')||'/data'; COMMIT;"""
    digest = run([psql, "-X", "-w", "-qAt", "-v", "ON_ERROR_STOP=1", "-h", root, "-p", "59871",
                  "-v", f"expected={root}", "-d", "postgres", "-U", "lpmm_test"], root, "请先启动本机数据库", payload=sql.encode(), timeout=5)
    require(digest.strip() == hashlib.sha256(data).hexdigest().encode(), "账号文件与本机开户记录不匹配")
    users = json.loads(data)
    require(isinstance(users, dict) and users.keys() == names.keys()
            and all(isinstance(users[k], dict) and users[k].get("username") == v for k, v in names.items()),
            "测试账号信息不完整")
    return users


def show(root, action, role, merchant, out):
    require(action == "accounts" or out.isatty(), "仅在交互终端显示本机测试密码和动态码，禁止重定向")
    users = accounts(root, merchant)
    if action == "accounts":
        for key, user in sorted(users.items()):
            print("运营" if key in ("operator", "ops-reader") else "平台", key, user["username"], file=out)
        return
    require(role in users, "角色不存在，请使用 mise run dev:accounts 查看角色")
    row = users[role]
    if action == "password":
        password = row.get("password")
        require(isinstance(password, str) and re.fullmatch(r"[A-Z2-7]{26}", password), "测试密码格式错误")
        print("测试密码", password, file=out)
        return
    secret = row.get("totpSha256Base32")
    require(isinstance(secret, str) and re.fullmatch(r"[A-Z2-7]{52}", secret), "测试动态码配置无效")
    now = int(time.time())
    if now % 30 >= 25:
        print("即将换码，等待下一期…", file=out, flush=True)
        time.sleep(30 - now % 30)
        now = int(time.time())
    print("动态口令", otp(secret, now), f"（剩余约 {30 - now % 30} 秒，同一期只能使用一次）", file=out)


def certificate(root, action, site=None):
    if action == "init":
        with svc.lock(root, "maintenance"):
            svc.tls(root)
    cert = root / "crt"
    require(cert.is_file() and not cert.is_symlink(), "请先运行 mise run dev:cert init")
    # Only a single leaf with the expected SANs can be installed. Never
    # import the signing CA or request machine-wide trust.
    pem = cert.read_text(encoding="ascii")
    require(pem.count("-----BEGIN") == 1 and pem.strip().endswith("-----END CERTIFICATE-----"), "站点证书格式异常")
    der = ssl.PEM_cert_to_DER_cert(pem)
    digest = hashlib.sha256(der).hexdigest()
    with tempfile.TemporaryDirectory(dir=root) as tmp:
        leaf = Path(tmp) / "site.pem"
        leaf.write_text(ssl.DER_cert_to_PEM_cert(der), encoding="ascii")
        info = run(["openssl", "x509", "-in", leaf, "-noout", "-text"], root, "无法检查站点证书")
        san = re.search(rb"X509v3 Subject Alternative Name:\s*\n\s*([^\n]+)", info)
        # A leaf issued before the wallet site lacks only its name.
        require(b"CA:FALSE" in info and san and set(san[1].split(b", ")) - {b"DNS:wallet.localhost"} ==
                {b"DNS:platform.localhost", b"DNS:ops.localhost", b"IP Address:127.0.0.1"},
                "拒绝信任非本地站点证书")
        print("本机站点证书 SHA-256", digest, flush=True)
        if action == "init":
            return
        require(sys.platform == "darwin", "自动管理信任仅支持 macOS，其他平台请在用户证书管理器中核对站点证书")
        if action == "remove":
            subprocess.run(["/usr/bin/security", "remove-trusted-cert", leaf], check=True)
            print("已移除当前用户对这张站点证书的信任")
            return
        if action == "trust":
            svc.check_sites(root, site)
            run(["openssl", "verify", "-CAfile", root / "ca", leaf], root, "站点证书与本机签发记录不同")
            with svc.lock(root, "certificate"):
                require((root / "crt").read_text(encoding="ascii") == pem, "站点证书已变化，请重试")
                keychain = Path.home() / "Library/Keychains/login.keychain-db"
                require(keychain.is_file() and not keychain.is_symlink(), "未找到当前用户的登录钥匙串，请手动核对站点证书")
                subprocess.run(["/usr/bin/security", "add-trusted-cert", "-r", "trustAsRoot", "-p", "ssl",
                                "-k", keychain, leaf], check=True)
        for host in sorted(SITE_NAMES):
            check = subprocess.run(["/usr/bin/security", "verify-cert", "-p", "ssl", "-s", host, "-c", leaf, "-L", "-q"],
                                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            require(check.returncode == 0, "当前用户尚未信任本站，请在本机双站运行时执行 mise run dev:cert trust")
        print("macOS 当前用户的双站 SSL 检查通过，浏览器信任状态以实际页面为准")


def main():
    parser = argparse.ArgumentParser()
    commands = parser.add_subparsers(dest="action", required=True)
    cert = commands.add_parser("cert")
    cert.add_argument("operation", nargs="?", choices=("status", "init", "trust", "remove"), default="status")
    cert.add_argument("site", nargs="?", choices=tuple(svc.KNOWN))
    for action in ("accounts", "password", "otp"):
        sub = commands.add_parser(action)
        if action != "accounts":
            sub.add_argument("role")
        sub.add_argument("merchant", nargs="?", default="")
    args = parser.parse_args()
    os.umask(0o077)
    try:
        create = args.action == "cert" and args.operation == "init"
        root = svc.home(Path(os.environ.get("LPMM_DEV_ROOT", svc.PROJECT / ".local/services")), create)
        if args.action == "cert":
            if args.site and args.operation != "trust":
                parser.error("仅 trust 可选择单站")
            certificate(root, args.operation, args.site)
        else:
            show(root, args.action, getattr(args, "role", None), args.merchant, sys.stdout)
    except (LocalError, OSError, ValueError, subprocess.SubprocessError) as e:
        print(str(e) if isinstance(e, LocalError) else "本机工具执行失败，请检查测试商户、文件权限或证书设置", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
