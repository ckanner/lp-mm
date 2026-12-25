"""Measure the wallet under many attachments of customers who have signed in.

Nobody else gets as far as the body. The documents go to a store of this check,
sealed like any other, so the peak covers the whole way of an attachment.

Real processes on this machine with a fresh PostgreSQL 19 cluster. Nothing is
deployed. The peak is the resident set the kernel reports once a process ended,
not what a container is charged, so compare the growth over an idle process.
"""
import argparse
import base64
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack
import json
import os
from pathlib import Path
import re
import signal
import socket
import ssl
import subprocess
import sys
import tempfile
import threading
import time

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts"))
import document_stubs as stubs  # noqa: E402
import local_demo as local  # noqa: E402
import services as svc  # noqa: E402
from check_services import MailServer  # noqa: E402
from local_demo import environment, request, require  # noqa: E402

PORTS = {"site": 5675, "api": 8682}
HOST = f"wallet.localhost:{PORTS['site']}"
ATTACHMENT = "/wallet/v1/kyc/attachments/{:08x}-0000-4000-8000-000000000000?slot=passport"
# Four customers from two places are the least that fills every slot.
PLACES = ("192.0.2.1", "192.0.2.1", "2001:db8:1:2::1", "2001:db8:1:2::2")
SIZE = 5 << 20
SECONDS = 6


def deployed():
    """The limits and the Node option of the wallet group, as the job sets them."""
    job = (ROOT / "deploy/seoul/nomad/lpmm.nomad.hcl").read_text()
    memory = re.search(r"memory = \{ site = (\d+), api = (\d+) \}", job)
    return dict(zip(("site", "api"), map(int, memory.groups()))), re.search(r'node\s+= "([^"]+)"', job)[1]


def upload(root, port, body, who, number):
    """Send everything but the last byte, wait, then finish. Bodies overlap."""
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    tls.load_verify_locations(cafile=root / "ca")
    name = "127.0.0.1" if port == PORTS["api"] else "wallet.localhost"
    head = (f"PUT {ATTACHMENT.format(number)} HTTP/1.1\r\nHost: {HOST}\r\nOrigin: https://{HOST}\r\n"
            + "".join(f"{key}: {value}\r\n" for key, value in who.items())
            + f"Content-Type: application/pdf\r\nContent-Length: {len(body)}\r\nConnection: close\r\n\r\n").encode()
    reply = b""
    with socket.create_connection(("127.0.0.1", port), timeout=15) as raw, tls.wrap_socket(raw, server_hostname=name) as peer:
        try:
            peer.sendall(head + body[:-1])
            time.sleep(0.3)
            peer.sendall(body[-1:])
        except OSError:
            pass  # Refused while sending. The answer may still be readable.
        try:
            while chunk := peer.recv(1 << 16):
                reply += chunk
        except TimeoutError:
            raise local.LocalError("附件请求 15 秒没有应答") from None
        except OSError:
            pass
    if not reply:
        return "closed"
    if reply.startswith(b"HTTP/1.1 200 "):
        return "stored"
    require(reply.startswith(b"HTTP/1.1 503 ") and b"\r\nretry-after: 10\r\n" in reply.lower(),
            "附件应答状态不符 " + reply[:12].decode("ascii", "replace"))
    return "refused"


def pressure(root, port, count, customers):
    counts, slowest = {"stored": 0, "refused": 0, "closed": 0}, 0.0
    guard, until, body = threading.Lock(), time.monotonic() + SECONDS, b"%PDF-" + b"a" * (SIZE - 5)
    numbers = iter(range(1, 1 << 32))

    def client(who):
        while time.monotonic() < until:
            with guard:
                number = next(numbers)
            result = upload(root, port, body, who, number)
            with guard:
                counts[result] += 1
            time.sleep(0.05)

    with ThreadPoolExecutor(max_workers=max(count, 1)) as pool:
        running = [pool.submit(client, customers[i % len(customers)]) for i in range(count)]
        while time.monotonic() < until:
            begun = time.monotonic()
            status, headers, reply = request(root, port, HOST, "/wallet/v1/session", headers={"X-Lpmm-Client-IP": "192.0.2.9"})
            slowest = max(slowest, time.monotonic() - begun)
            require(status == 401 and json.loads(reply)["code"] == "UNAUTHENTICATED" and headers.get("Retry-After") is None,
                    "普通请求受附件影响")
            time.sleep(0.1)
        for worker in running:
            worker.result()
    return counts, slowest


def commands(root, options):
    api = [*svc.go_command(root, "wallet"), "--wallet", f"127.0.0.1:{PORTS['api']}", "--wallet-origin", f"https://{HOST}",
           "--wallet-proxy", "127.0.0.1", "--wallet-file", root / "wallet.json"]
    site, env = svc.web_command(root, "wallet", ports=(PORTS["site"], PORTS["api"]))
    # This check speaks for customers from several places.
    env.update(NODE_OPTIONS=options, LPMM_SITE_PROXY="127.0.0.1")
    return api, site, env


def registered(root, command, mails):
    """Four customers, each with a verified address, a session and a draft."""
    customers = []
    with local.child(command, root, environment(root)) as process:
        local.wait_for(root, [process], PORTS["api"], HOST, "/wallet/healthz")
        for i, place in enumerate(PLACES):
            source = {"X-Lpmm-Client-IP": f"198.51.100.{i + 1}"}

            def call(path, payload, status, who=None, method=None):
                got, headers, body = request(root, PORTS["api"], HOST, "/wallet/v1" + path, payload, {**source, **(who or {})}, method)
                require(got == status, f"准备测试客户时 {path} 返回 HTTP {got}")
                return headers, body

            form = {"email": f"person-{i}@example.test", "password": base64.urlsafe_b64encode(os.urandom(18)).decode()}
            call("/registration", {**form, "locale": "en-US"}, 200)
            token = mails.letter()[1]
            headers, body = call("/session/login", form, 200)
            who = {"Cookie": headers.get_all("Set-Cookie")[0].split(";")[0], "X-CSRF-Token": json.loads(body)["csrf"]}
            call("/email/verify", {"token": token}, 204, who)
            version = json.loads((ROOT / "contracts/kyc-fields.json").read_text())["version"]
            call("/kyc/draft", {"baseRevision": "0", "applicantType": "INDIVIDUAL", "schemaVersion": version, "fields": {}, "owners": []}, 200, who, "PUT")
            customers.append({**who, "X-Lpmm-Client-IP": place})
    return customers


def measure(root, target, count, options, customers):
    """Fresh processes for each number, because a peak never goes back."""
    procs = {}
    api, site, env = commands(root, options)
    # A customer may send sixty documents a day. This check starts a new day each time.
    local.run(svc.sql_command(root, "lpmm_test"), root, "附件登记清理失败",
              payload=b"SET session_replication_role=replica; DELETE FROM kyc_attachments;")
    peaks = {}
    try:
        for name, command, variables, path in (("api", api, environment(root), "/wallet/healthz"), ("site", site, env, "/app")):
            procs[name] = subprocess.Popen(command, cwd=root, env=variables, stdin=subprocess.DEVNULL,
                                           stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            local.wait_for(root, [procs[name]], PORTS[name], HOST, path)
        result = pressure(root, PORTS[target], count, customers)
        local.healthy(list(procs.values()))
    finally:
        for name in reversed(procs):
            if procs[name].poll() is not None:
                continue  # Ended early and already collected. The check has failed.
            procs[name].send_signal(signal.SIGTERM)
            _, status, usage = os.wait4(procs[name].pid, 0)
            procs[name].returncode = os.waitstatus_to_exitcode(status)
            # Bytes on macOS, KiB on Linux.
            peaks[name] = usage.ru_maxrss / (1 << 20 if sys.platform == "darwin" else 1 << 10)
    return peaks, *result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--uncapped", action="store_true", help="只输出，不判定，用于对照去掉上限的版本")
    uncapped = parser.parse_args().uncapped
    os.umask(0o077)
    reserved, options = deployed()
    with tempfile.TemporaryDirectory(prefix="lpmm-memory-", dir="/tmp") as directory:
        root = svc.home(Path(directory).resolve() / "host", True)
        svc.backend(root)
        svc.build_web("wallet")
        secret = base64.urlsafe_b64encode(os.urandom(18)).decode()
        with svc.database(root, create=True), ExitStack() as stack:
            svc.tls(root)
            for action in ("migrate", "seed"):
                svc.maintenance(root, action)
            mails, bucket = MailServer(root), stubs.Bucket(root, {"wallet": (secret, stubs.WALLET)}, keep=False)
            mails.seen = 1  # Nothing gets lost here.
            stack.enter_context(mails)
            stack.enter_context(bucket)
            (root / "wallet.json").write_text(json.dumps({
                "currentKey": 1, "keys": [{"version": 1, "secret": base64.b64encode(os.urandom(32)).decode()}], "supportEmail": "help@example.test",
                "smtp": {"host": "127.0.0.1", "port": mails.port, "security": "tls", "username": "check", "password": secret,
                         "sender": "no-reply@example.test", "senderName": "Check", "authorityFile": str(root / "ca")},
                "documents": {"endpoint": f"https://127.0.0.1:{bucket.port}", "region": stubs.REGION, "accessKey": "wallet", "secretKey": secret,
                              "authorityFile": str(root / "ca")}}))
            customers = registered(root, commands(root, options)[0], mails)
            for target in ("site", "api"):
                idle = None
                for count in (0, 10, 20, 40):
                    peaks, counts, slowest = measure(root, target, count, options, customers)
                    idle = idle or peaks
                    print(f"{target} 并发 {count}：" + "，".join(
                        f"{name} 峰值 {peaks[name]:.0f} MiB（增 {peaks[name] - idle[name]:.0f}，限额 {reserved[name]}）" for name in peaks)
                        + f"，存入 {counts['stored']}、带 Retry-After 拒绝 {counts['refused']}、未见应答即断开 {counts['closed']}，普通请求最慢 {slowest * 1000:.0f} ms", flush=True)
                    if not uncapped:
                        require(all(peaks[name] <= reserved[name] for name in peaks), "峰值超过作业限额")
                        require(not count or counts["stored"] and counts["refused"] + counts["closed"], "并发上限没有生效")


if __name__ == "__main__":
    main()
