"""Run all PostgreSQL mutations locally or verify every CI part and the suite."""
import os
from pathlib import Path
import re
import sys

if __package__:
    from . import mutate_go, mutate_postgres, parts, probe_budget
else:
    import mutate_go
    import mutate_postgres
    import parts
    import probe_budget

ROOT = Path(__file__).resolve().parents[1]
PARTS = ("first", "second", "third", "fourth", "fifth", "sixth",
         "seventh", "eighth", "ninth", "tenth", "eleventh", "twelfth",
         "thirteenth", "fourteenth", "fifteenth", "sixteenth")
# Three jobs run the complete integration suite, each in its own random order,
# so that a test depending on its predecessor rarely slips through. The others
# only mutate.
SUITES = ("suite", "repeat", "again")
# Update only after reviewing the change to the mutation inventory.
EXPECTED = (1385, 1159)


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
    return parts.split(cases, PARTS, part), parts.split(migrations, PARTS, part)


def suite(tags):
    """Name every top level integration test compiled with these build tags."""
    names = []
    for file in sorted((ROOT / "backend/tests/integration").rglob("*_test.go")):
        source = file.read_text(encoding="utf-8")
        limits = re.findall(r"^//go:build (.+)$", source, re.M)
        if len(limits) != 1 or not re.fullmatch(r"\w+(?: && \w+)*", limits[0]):
            raise ValueError(f"unknown build constraint: {file.name}")
        if set(limits[0].split(" && ")) <= tags:
            names += re.findall(r"^func (Test\w*)\(\w+ \*testing\.T\)", source, re.M)
    if not names or len(set(names)) != len(names):
        raise ValueError("missing or duplicate integration tests")
    return tuple(sorted(names))


def finish_suite(name):
    """Accept the suite only if its log shows exactly the tests of this checkout."""
    tags = {"integration"} | ({"pgrestart"} if os.environ.get("LPMM_TEST_PG_BIN") else set())
    names = suite(tags)
    log = (ROOT / "backend/artifacts/integration/replay.log").read_text(encoding="utf-8")
    passed = re.findall(r"^--- PASS: (\w+) ", log, re.M)
    if tuple(sorted(passed)) != names:
        raise ValueError(f"incomplete suite: {sorted(set(names) ^ set(passed))}")
    parts.emit(name, names)
    print(f"PostgreSQL {name} | {len(names)} tests")


def expected():
    tests = suite({"integration"})
    return {**{name: (tests,) for name in SUITES}, **{part: plan(part) for part in PARTS}}


def run(part):
    overlays, migrations = plan(part)
    mutate_go.baseline([(*case, "tests/integration") for case in overlays])
    seen = []
    for case in overlays:
        mutate_postgres.probe(*case)
        seen.append(case)
    applied = probe_budget.main(migrations)
    if (tuple(seen), applied) != (overlays, migrations):
        raise ValueError("incomplete PostgreSQL mutations")
    if part != "all":
        parts.emit(part, seen, applied)
    print(f"PostgreSQL {part} | {len(seen)} overlays | {len(applied)} migrations")


def main(args):
    if len(args) != 1:
        raise ValueError("expected an explicit PostgreSQL check")
    command = args[0]
    if command == "verify":
        work = expected()
        parts.check(os.environ["GITHUB_SHA"], parts.collected(work), work)
        overlays, migrations = plan("all")
        print(f"PostgreSQL verified | {len(SUITES)} x {len(work[SUITES[0]][0])} tests | {len(overlays)} overlays | {len(migrations)} migrations")
    elif command in SUITES:
        finish_suite(command)
    else:
        run(command)


if __name__ == "__main__":
    main(sys.argv[1:])
