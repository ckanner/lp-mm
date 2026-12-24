"""Run the complete integration suite as two random groups, one after the other.

Each group is its own go test process with its own 16 minutes. The seed alone
decides the groups, so LPMM_SUITE_SEED repeats the split of an earlier run.
"""
from collections import Counter
import hashlib
import os
import re
import secrets
import subprocess
import sys

if __package__:
    from . import pg_parts
else:
    import pg_parts

PACKAGE = "./tests/integration/..."


def inventory(text, expected):
    """Read go test -list and require the tests found in the sources."""
    names = []
    for line in text.splitlines():
        if re.fullmatch(r"ok\s+\S+\s+[0-9.]+s", line):
            continue
        # A plain ASCII name needs no escaping in -run. Fuzz targets, examples
        # and benchmarks would escape the receipts, so none may be added here.
        if not re.fullmatch(r"Test[A-Za-z0-9_]*", line):
            raise ValueError(f"not a plain top level test: {line!r}")
        names.append(line)
    if Counter(names) != Counter(expected):
        raise ValueError(f"go test and the sources list different tests: "
                         f"{sorted((Counter(names) - Counter(expected)) + (Counter(expected) - Counter(names)))}")
    return tuple(sorted(names))


def split(names, seed):
    """Halve the tests by a seeded hash, independent of the Python version."""
    order = sorted(names, key=lambda name: hashlib.sha256(f"{seed}:{name}".encode()).digest())
    half = (len(order) + 1) // 2
    return tuple(sorted(order[:half])), tuple(sorted(order[half:]))


def covered(names, groups):
    """Require two non-empty groups which together hold every test exactly once."""
    if len(groups) != 2 or not all(groups) or Counter(name for group in groups for name in group) != Counter(names):
        raise ValueError("the groups do not cover every test exactly once")


def passed_once(log, names):
    passed = Counter(re.findall(r"^--- PASS: (\S+) ", log, re.M))
    if passed != Counter(names):
        raise ValueError(f"not passed exactly once: {sorted(name for name in {*passed, *names} if passed[name] != 1 or name not in names)}")


def go(tags, *args, **options):
    return subprocess.run(["go", "test", "-race", "-count=1", "-tags=" + tags, *args, PACKAGE],
                          cwd=pg_parts.ROOT / "backend", check=False, **options)


def run(tags, seed):
    if not re.fullmatch("[0-9a-f]{16}", seed):
        raise ValueError("LPMM_SUITE_SEED takes 16 lower case hexadecimal digits")
    path = pg_parts.ROOT / "backend/artifacts/integration/replay.log"
    path.write_bytes(b"")
    failed = []
    # Appending keeps the lines written here and by go test in order.
    with path.open("a", encoding="utf-8") as log:
        listed = go(tags, "-list=.", stdout=subprocess.PIPE, stderr=log, text=True)
        if listed.returncode:
            log.write(listed.stdout)
            raise ValueError("go test -list failed")
        names = inventory(listed.stdout, pg_parts.suite(set(tags.split(","))))
        groups = split(names, seed)
        covered(names, groups)
        for number, group in enumerate(groups, 1):
            pattern = "^(" + "|".join(group) + ")$"
            print(f"SUITE seed={seed} group={number}/2 tests={len(group)} run={pattern}", file=log, flush=True)
            start = path.stat().st_size
            # The second group also runs after a failure, as the single process
            # did with the remaining tests. It cannot repair the first result.
            done = go(tags, "-v", "-shuffle=on", "-timeout=16m", "-run=" + pattern, stdout=log, stderr=subprocess.STDOUT)
            try:
                if done.returncode:
                    raise ValueError(f"go test exited with {done.returncode}")
                passed_once(path.read_bytes()[start:].decode("utf-8"), group)
            except ValueError as exc:
                failed.append(f"group {number}: {exc}")
    if failed:
        raise ValueError("; ".join(failed))
    passed_once(path.read_text(encoding="utf-8"), names)
    print(f"PostgreSQL suite | seed {seed} | {' + '.join(str(len(group)) for group in groups)} tests")


def main(args):
    if len(args) != 1:
        raise ValueError("expected the build tags")
    run(args[0], os.environ.get("LPMM_SUITE_SEED") or secrets.token_hex(8))


if __name__ == "__main__":
    main(sys.argv[1:])
