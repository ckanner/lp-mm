"""Run all PostgreSQL mutations locally or verify three complete CI parts."""
import hashlib
import json
import os
from pathlib import Path
import re
import sys

if __package__:
    from . import mutate_postgres, probe_budget
else:
    import mutate_postgres
    import probe_budget

PARTS = ("first", "second", "third")
# Update only after reviewing the change to the mutation inventory.
EXPECTED = (709, 155)


def plan(part):
    cases = []
    mutate_postgres.register(lambda *args: cases.append(args))
    migrations = probe_budget.CASES
    if len(cases) < 2 or not migrations or any(len(set(items)) != len(items) for items in (cases, migrations)):
        raise ValueError("missing or duplicate PostgreSQL mutations")
    # A fixed floor would let additions mask a missing group in a later PR.
    actual = (len(cases), len(migrations))
    if actual != EXPECTED:
        raise ValueError(f"PostgreSQL inventory changed: expected {EXPECTED}, got {actual}")
    if part == "all":
        return tuple(cases), migrations
    # Round robin in registration order. The first job runs all migration copies.
    start = PARTS.index(part)
    return tuple(cases[start::len(PARTS)]), migrations if start == 0 else ()


def digest(sha, part, overlays, migrations):
    if not re.fullmatch("[0-9a-f]{40}", sha):
        raise ValueError("missing checkout revision")
    raw = json.dumps([sha, part, overlays, migrations], separators=(",", ":")).encode()
    return hashlib.sha256(raw).hexdigest()


def check(sha, receipts):
    if set(receipts) != set(PARTS):
        raise ValueError("missing PostgreSQL part")
    for part in PARTS:
        if receipts[part] != digest(sha, part, *plan(part)):
            raise ValueError(f"incomplete or mismatched PostgreSQL part: {part}")


def run(part):
    overlays, migrations = plan(part)
    seen = []
    for case in overlays:
        mutate_postgres.probe(*case)
        seen.append(case)
    applied = probe_budget.main() if migrations else ()
    if (tuple(seen), applied) != (overlays, migrations):
        raise ValueError("incomplete PostgreSQL mutations")
    if part != "all":
        result = digest(os.environ["GITHUB_SHA"], part, seen, applied)
        with Path(os.environ["GITHUB_OUTPUT"]).open("a", encoding="utf-8") as out:
            print(f"{part}={result}", file=out)
    print(f"PostgreSQL {part} | {len(seen)} overlays | {len(applied)} migrations")


def main(args):
    if len(args) != 1:
        raise ValueError("expected an explicit PostgreSQL check")
    command = args[0]
    if command == "verify":
        check(os.environ["GITHUB_SHA"], {k: os.environ[k.upper()] for k in PARTS})
        overlays, migrations = plan("all")
        print(f"PostgreSQL verified | {len(overlays)} overlays | {len(migrations)} migrations")
    else:
        run(command)


if __name__ == "__main__":
    main(sys.argv[1:])
