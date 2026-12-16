"""T44 paired benchmark for two trusted local backend revisions. No live orders."""
import argparse
from contextlib import ExitStack
from hashlib import sha256
import json
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile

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


def compare(binaries, pairs):
    names = ["client"] + [f"test-acc{i}" for i in range(1, max(STEPS))]
    for n in range(pairs):
        order = ("A", "B") if n % 2 == 0 else ("B", "A")
        with ExitStack() as stack:
            sites = [stack.enter_context(stairs.installation(names, ports, binaries[key]))
                     for key, ports in zip(order, PORT_PAIRS, strict=True)]
            sessions = stairs.sign_in(sites, names)
            for key, site, session in zip(order, sites, sessions, strict=True):
                print(json.dumps(dict(pair=n+1, arm=key)), flush=True)
                stairs.exercise(site, session, names, STEPS, 96)
    print(json.dumps(dict(completed=pairs, canScale=False)), flush=True)


def main():
    args = argparse.ArgumentParser(description=__doc__)
    args.add_argument("base", help="trusted local git revision")
    args.add_argument("--candidate", help="trusted git revision, defaults to working tree")
    args.add_argument("--pairs", type=int, default=4)
    options = args.parse_args()
    require(1 <= options.pairs <= 10, "对照轮数限定为 1 至 10")
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="lpmm-ab-") as tmp:
        compare({"A": build(Path(tmp)/"A", options.base), "B": build(Path(tmp)/"B", options.candidate)}, options.pairs)


if __name__ == "__main__":
    try:
        main()
    except (OSError, subprocess.SubprocessError, ValueError, LocalError, KeyError) as exc:
        print(str(exc) if isinstance(exc, LocalError) else "成交对照失败，保留本轮失败", file=sys.stderr)
        sys.exit(1)
