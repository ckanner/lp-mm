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

import soak_orders as soak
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
    subprocess.run(["go", "build", "-mod=readonly", "-buildvcs=false", "-trimpath", stairs.local.SIMULATION, "-ldflags", stairs.local.FIXTURE_FLAGS,
                    "-o", binary, "./cmd/lpmm"],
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


LOT_CHECK = b"""
WITH position AS (
    SELECT entity_id, instrument, revision, lots FROM positions
    WHERE entity_id='issuer' AND instrument='BTC/USDT'
)
SELECT json_build_array((SELECT revision FROM position), count(*), count(e.id))
FROM position p
CROSS JOIN LATERAL jsonb_array_elements(p.lots) WITH ORDINALITY v(lot, ord)
LEFT JOIN risk_legs l ON l.entity_id=p.entity_id AND l.instrument=p.instrument
    AND l.revision=v.ord AND l.quantity<0
LEFT JOIN risk_events e ON e.entity_id=l.entity_id AND e.id=l.event_id AND e.kind='CLIENT'
    AND v.lot=jsonb_build_object('ID', e.id, 'Quantity', trim_scale(-l.quantity)::text,
        'Opened', e.confirmed_us, 'Due', e.confirmed_us+l.short_us);
"""


def check_lots(root, expected):
    # This experiment only buys BTC, without hedges or reductions. The
    # portfolio must preserve one distinct short lot per booked risk leg.
    raw = stairs.local.run(stairs.svc.sql_command(root, "lpmm_test"), root,
                           "隔离主库持仓复核失败", payload=LOT_CHECK)
    require(json.loads(raw) == [expected]*3, "持仓版本、批次数、顺序或逐笔事实不符")


def compare_growth(order, sites, sessions, names, pair):
    """Hold the same outstanding lots on both sides at the start of each wave.

    This compresses only the gaps. It cannot replace the timed soak, which
    also reauthenticates and checks historical receipts between waves.
    """
    arms = {key: (site, auth, []) for key, site, (_, auth) in zip(order, sites, sessions, strict=True)}
    batches = []
    with ThreadPoolExecutor(max_workers=len(names)) as pool:
        for phase, seconds, interval, size in soak.LONG:
            for _ in range(0, seconds, interval):
                wave = len(batches)
                first = wave * size % len(names)
                batches.append(names[first:first+size])
                for key in order if wave % 2 == 0 else order[::-1]:
                    (root, ports), auth, receipts = arms[key]
                    time.sleep(1)
                    print(json.dumps(dict(pair=pair, arm=key, phase=phase, wave=wave,
                                          outstanding=len(receipts))), flush=True)
                    got = stairs.trade(root, pool, auth[first:first+size], wave, ports, quantity=soak.QUANTITY)
                    require(len(got) == size, "累积对照波次不完整")
                    receipts.extend(got)
                    check_lots(root, len(receipts))
            for key, ((root, _), _, receipts) in arms.items():
                books = soak.snapshot(root, batches, receipts)
                print(json.dumps(dict(pair=pair, verified=key, phase=phase, **books)), flush=True)
    require(len(batches) == 36 and sum(map(len, batches)) == 1725, "累积对照缺少波次或成交")


def compare(binaries, pairs, reads=False, growth=False):
    names = ["client"] + [f"test-acc{i}" for i in range(1, max(STEPS))]
    for n in range(pairs):
        order = ("A", "B") if n % 2 == 0 else ("B", "A")
        with ExitStack() as stack:
            sites = [stack.enter_context(stairs.installation(names, ports, binaries[key]))
                     for key, ports in zip(order, PORT_PAIRS, strict=True)]
            sessions = stairs.sign_in(sites, names)
            if growth:
                compare_growth(order, sites, sessions, names, n+1)
                continue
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
    mode = args.add_mutually_exclusive_group()
    mode.add_argument("--reads", action="store_true", help="各先成交 50 笔，每组再交替重放、查单 10 轮")
    mode.add_argument("--growth", action="store_true", help="按长测波次每库累积 1,725 笔，压缩间隔，只测持仓增长")
    options = args.parse_args()
    require(1 <= options.pairs <= 10, "对照轮数限定为 1 至 10")
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="lpmm-ab-") as tmp:
        compare({"A": build(Path(tmp)/"A", options.base), "B": build(Path(tmp)/"B", options.candidate)},
                options.pairs, options.reads, options.growth)


if __name__ == "__main__":
    try:
        main()
    except (OSError, subprocess.SubprocessError, ValueError, LocalError, KeyError) as exc:
        print(str(exc) if isinstance(exc, LocalError) else "成交对照失败，保留本轮失败", file=sys.stderr)
        sys.exit(1)
