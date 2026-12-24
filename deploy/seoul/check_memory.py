"""Measure the wallet under many attachments nobody has signed in for.

Real processes on this machine with a fresh PostgreSQL 19 cluster. Nothing is
deployed. The peak is the resident set the kernel reports once a process ended,
not what a container is charged, so compare the growth over an idle process.
"""
import argparse
from concurrent.futures import ThreadPoolExecutor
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
import local_demo as local  # noqa: E402
import services as svc  # noqa: E402
from local_demo import environment, request, require  # noqa: E402

PORTS = {"site": 5675, "api": 8682}
HOST = f"wallet.localhost:{PORTS['site']}"
ATTACHMENT = "/wallet/v1/recovery/attachments/item-1"
SIZE = 5 << 20
SECONDS = 6


def deployed():
    """The limits and the Node option of the wallet group, as the job sets them."""
    job = (ROOT / "deploy/seoul/nomad/lpmm.nomad.hcl").read_text()
    memory = re.search(r"memory = \{ site = (\d+), api = (\d+) \}", job)
    return dict(zip(("site", "api"), map(int, memory.groups()))), re.search(r'node\s+= "([^"]+)"', job)[1]


def upload(root, port, body):
    """Send everything but the last byte, wait, then finish. Bodies overlap."""
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    tls.load_verify_locations(cafile=root / "ca")
    name = "127.0.0.1" if port == PORTS["api"] else "wallet.localhost"
    head = (f"PUT {ATTACHMENT} HTTP/1.1\r\nHost: {HOST}\r\nOrigin: https://{HOST}\r\n"
            f"Content-Length: {len(body)}\r\nConnection: close\r\n\r\n").encode()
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
        except OSError:
            pass
    if not reply:
        return "closed"
    require(reply.startswith(b"HTTP/1.1 503 "), "附件应答状态不符")
    return "refused" if b"\r\nretry-after: 10\r\n" in reply.lower() else "read"


def pressure(root, port, count):
    counts, slowest = {"read": 0, "refused": 0, "closed": 0}, 0.0
    guard, until, body = threading.Lock(), time.monotonic() + SECONDS, b"a" * SIZE

    def client():
        while time.monotonic() < until:
            result = upload(root, port, body)
            with guard:
                counts[result] += 1
            time.sleep(0.05)

    with ThreadPoolExecutor(max_workers=max(count, 1)) as pool:
        running = [pool.submit(client) for _ in range(count)]
        while time.monotonic() < until:
            begun = time.monotonic()
            status, headers, reply = request(root, port, HOST, "/wallet/v1/session/login", {})
            slowest = max(slowest, time.monotonic() - begun)
            require(status == 503 and json.loads(reply)["code"] == "UNAVAILABLE" and headers.get("Retry-After") is None,
                    "普通请求受附件影响")
            time.sleep(0.1)
        for worker in running:
            worker.result()
    return counts, slowest


def measure(root, target, count, options):
    """Fresh processes for each number, because a peak never goes back."""
    procs = {}
    api = [*svc.go_command(root, "wallet"), "--wallet", f"127.0.0.1:{PORTS['api']}", "--wallet-origin", f"https://{HOST}"]
    site, env = svc.web_command(root, "wallet", ports=(PORTS["site"], PORTS["api"]))
    env["NODE_OPTIONS"] = options
    peaks = {}
    try:
        for name, command, variables, path in (("api", api, environment(root), "/wallet/healthz"), ("site", site, env, "/app")):
            procs[name] = subprocess.Popen(command, cwd=root, env=variables, stdin=subprocess.DEVNULL,
                                           stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            local.wait_for(root, [procs[name]], PORTS[name], HOST, path)
        result = pressure(root, PORTS[target], count)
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
        with svc.database(root, create=True):
            svc.tls(root)
            for action in ("migrate", "seed"):
                svc.maintenance(root, action)
            for target in ("site", "api"):
                idle = None
                for count in (0, 10, 20, 40):
                    peaks, counts, slowest = measure(root, target, count, options)
                    idle = idle or peaks
                    print(f"{target} 并发 {count}：" + "，".join(
                        f"{name} 峰值 {peaks[name]:.0f} MiB（增 {peaks[name] - idle[name]:.0f}，限额 {reserved[name]}）" for name in peaks)
                        + f"，读完 {counts['read']}、带 Retry-After 拒绝 {counts['refused']}、未见应答即断开 {counts['closed']}，普通请求最慢 {slowest * 1000:.0f} ms", flush=True)
                    if not uncapped:
                        require(all(peaks[name] <= reserved[name] for name in peaks), "峰值超过作业限额")
                        require(not count or counts["read"] and counts["refused"] + counts["closed"], "并发上限没有生效")


if __name__ == "__main__":
    main()
