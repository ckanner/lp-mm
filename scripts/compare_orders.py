"""T44 paired benchmark for two trusted local backend revisions. No live orders."""
import argparse
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack
from decimal import Decimal
from hashlib import sha256
import json
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import time

import stream_staircase as stairs
from local_demo import LocalError, PROJECT, require

PORT_PAIRS = (stairs.PORTS, (5677, 8687))
STEPS = (10, 30, 50)


def build(target, revision):
    target.mkdir()
    if revision:
        # Only a locally present commit. Never fetch code during a comparison.
        sha = subprocess.check_output(
            ["git", "rev-parse", "--verify", "--end-of-options", revision + "^{commit}"],
            cwd=PROJECT, text=True).strip()
        archive = target / "source.tar"
        subprocess.run(["git", "archive", "-o", archive, sha, "backend"], cwd=PROJECT, check=True)
        with tarfile.open(archive) as source:
            source.extractall(target, filter="data")
        backend = target / "backend"
    else:
        sha, backend = "working-tree", PROJECT / "backend"
    binary = target / "lpmm"
    env = {k: os.environ[k] for k in ("HOME", "GOPATH", "GOMODCACHE", "GOCACHE", "PATH") if k in os.environ}
    env.update(GOTOOLCHAIN="local", GOENV="off", GOWORK="off", GOPROXY="off", GOVCS="*:off", GOTELEMETRY="off")
    subprocess.run(["go", "build", "-mod=readonly", "-buildvcs=false", "-trimpath", "-o", binary, "./cmd/lpmm"],
                   cwd=backend, check=True, env=env)
    print(json.dumps(dict(arm=target.name, revision=sha, sha256=sha256(binary.read_bytes()).hexdigest())), flush=True)
    return binary


def compare_reads(order, sites, sessions, names, pair):
    # Both arms have the same number of fills before we start measuring.
    # Replaying a POST is only allowed for an already verified receipt.
    arms = {}
    with ThreadPoolExecutor(max_workers=len(names)) as pool:
        for key, (root, ports), (_, auth) in zip(order, sites, sessions, strict=True):
            receipts = stairs.trade(root, pool, auth, 0, ports)
            intents = [dict(clientOrderId=r["clientOrderId"], quoteId=r["quoteId"],
                            quantity=r["quantity"], seenPrice=r["price"]) for r in receipts]
            arms[key] = root, ports, auth, receipts, intents
        for trial in range(10):
            for key in order if trial % 2 == 0 else order[::-1]:
                root, ports, auth, receipts, intents = arms[key]
                time.sleep(.75)
                print(json.dumps(dict(pair=pair, arm=key, trial=trial)), flush=True)
                paths = [("replay", "orders", intents), ("lookup", "orders/by-client-id/stairs-0", None)]
                if trial % 4 >= 2:
                    paths.reverse()
                for group, path, body in paths:
                    reply = stairs.burst(pool, root, group, auth, path, body, ports=ports)
                    require(reply == receipts, "旧单回执发生变化")
                    time.sleep(.35)
    for key, (root, _, _, receipts, _) in arms.items():
        data = stairs.local.run(stairs.svc.sql_command(root, "lpmm_test"), root, "主库核对失败", payload=stairs.BOOKS)
        stairs.verify_books(names, [len(names)], receipts, json.loads(data, parse_float=Decimal))
        print(json.dumps(dict(verified=key, pair=pair, read_pairs=len(names)*10)), flush=True)


def compare(binaries, pairs, reads=False):
    names = ["client"] + [f"test-acc{i}" for i in range(1, max(STEPS))]
    for n in range(pairs):
        order = ("A", "B") if n % 2 == 0 else ("B", "A")
        with ExitStack() as stack:
            sites = [stack.enter_context(stairs.installation(names, ports, binaries[key]))
                     for key, ports in zip(order, PORT_PAIRS, strict=True)]
            sessions = stairs.sign_in(sites, names)
            if reads:
                compare_reads(order, sites, sessions, names, n+1)
                continue
            for key, site, session in zip(order, sites, sessions, strict=True):
                print(json.dumps(dict(pair=n+1, arm=key)), flush=True)
                stairs.exercise(site, session, names, STEPS, 96)
    print(json.dumps(dict(completed=pairs, canScale=False)), flush=True)


def main():
    args = argparse.ArgumentParser(description=__doc__)
    args.add_argument("base", help="trusted local git revision")
    args.add_argument("--candidate", help="trusted git revision, defaults to working tree")
    args.add_argument("--pairs", type=int, default=4)
    args.add_argument("--reads", action="store_true", help="各先成交 50 笔，每组再交替重放、查单 10 轮")
    options = args.parse_args()
    require(1 <= options.pairs <= 10, "对照轮数限定为 1 至 10")
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="lpmm-ab-") as tmp:
        compare({"A": build(Path(tmp)/"A", options.base), "B": build(Path(tmp)/"B", options.candidate)},
                options.pairs, options.reads)


if __name__ == "__main__":
    try:
        main()
    except (OSError, subprocess.SubprocessError, ValueError, LocalError, KeyError) as exc:
        print(str(exc) if isinstance(exc, LocalError) else "成交对照失败，保留本轮失败", file=sys.stderr)
        sys.exit(1)
