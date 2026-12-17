"""Local-only T43 verifier. Intentionally no cloud deployment or DSN option."""
import json
import os
from pathlib import Path
import re
import subprocess
import sys

if __package__:
    from .infra_probe import Blocked, local_report, require
else:
    from infra_probe import Blocked, local_report, require

ROOT = Path(__file__).resolve().parents[1]
NAMES = ("TestInfraBackupRejectsUnsafeInputs", "TestInfraColdRestoreAndRollback", "TestInfraManagedColdRestore")
RESTORE_PROFILES = ["historical_order_fixture", "managed_00036"]
ROLLBACK_SCOPE = "DRILL_PROJECTION_ONLY"
HEX = r"([0-9a-f]{64})"


def pg_environment(env):
    # Presence alone rejects connection settings. No password, .env, service
    # file or database URL is needed or forwarded to the test subprocess.
    require(not any(k.upper().startswith("PG") or k.upper().endswith(("_DSN", "DATABASE_URL"))
                    for k in env), "remove inherited database settings before the local drill")
    path = Path(env.get("LPMM_TEST_PG_BIN", ""))
    require(path.is_absolute() and not (path / "PG_VERSION").exists() and all(
        (path / name).is_file() and os.access(path / name, os.X_OK) for name in ("initdb", "pg_ctl", "postgres")
    ), "provide the absolute PostgreSQL 19.0 binary directory")
    # Let the PATH-selected Go binary discover its own toolchain. A caller
    # may have exported GOROOT for an older Go version.
    safe = {k: env[k] for k in ("PATH", "HOME", "TMPDIR", "GOCACHE", "GOPATH", "GOMODCACHE", "GOMAXPROCS")
            if k in env}
    safe.update(GOENV="off", GOTOOLCHAIN="local", GOWORK="off", GOFLAGS="", GOPROXY="off", GOSUMDB="off",
                LPMM_TEST_PG_BIN=str(path))
    return safe


def recovery_summary(markers):
    """Require both independent restores. Never infer the schema from the pressure profile."""
    history, current = NAMES[1:]
    require(len(markers) == 3 and {name for name, _ in markers} == {history, current},
            "missing, extra or misplaced recovery evidence")
    past = [row for name, row in markers if name == history]
    new = [row for name, row in markers if name == current]
    require(len(past) == 2 and past[1] == f"LOCAL_ROLLBACK scope={ROLLBACK_SCOPE} "
            "retained_trades=2 stopped=true external_sends=0", "missing projection rollback")
    old = re.fullmatch(rf"LOCAL_COLD_RESTORE sha256={HEX} elapsed_ms=([1-9][0-9]*) read_only=true", past[0])
    now = re.fullmatch(
        rf"MANAGED_COLD_RESTORE migrations=36 venue_tables=7 position_tables=2 sha256={HEX} elapsed_ms=([1-9][0-9]*) "
        rf"before={HEX} read_only={HEX} reopened={HEX} rows_before={HEX} rows_after_replay={HEX} "
        r"policy=1 trades=1 movements=2 allocations=2 recon_runs=1 "
        r"read_only_verified=true halted=true unapproved_resume_denied=true replay=true external_sends=0", new[0])
    require(old and now, "invalid cold restore evidence")
    require(now[3] == now[4] == now[5] and now[6] == now[7] and
            len({old[1], now[1], now[3], now[6], "0"*64}) == 5,
            "inconsistent backup or business digests")
    managed = dict(migrations=36, venueTables=7, positionTables=2, backupSha256=now[1], copyAndVerifyMs=int(now[2]),
                   factsBefore=now[3], factsReadOnly=now[4], factsReopened=now[5],
                   rowsBefore=now[6], rowsAfterReplay=now[7], unapprovedResumeDenied=True,
                   policyRevision=1, trades=1, movements=2, allocations=2, reconRuns=1,
                   readOnlyVerified=True, halted=True, replayVerified=True, externalSends=0)
    return dict(scope="DISPOSABLE_PG19_ONLY", backupSha256=old[1], copyAndVerifyMs=int(old[2]),
                readOnlyVerified=True, tradesAfterRollback=2, halted=True,
                rollbackScope=ROLLBACK_SCOPE, managed=managed)


def pg_evidence(output):
    # Also used on check_postgres.sh's shuffled integration output. These tests
    # run serially. Only markers between a matching RUN and PASS are accepted.
    markers, passed, active = [], set(), None
    for line in output.splitlines():
        run = re.fullmatch(r"=== RUN\s+(\S+)", line)
        if run:
            require(active is None, "interrupted recovery test")
            if run[1] in NAMES:
                require(run[1] not in passed, "duplicate recovery test")
                active = run[1]
        elif line.startswith("--- PASS: "):
            match = re.fullmatch(r"--- PASS: (\S+) \([0-9]+(?:\.[0-9]+)?s\)", line)
            require(match, "malformed recovery pass")
            name = match[1]
            if name in NAMES:
                require(active == name, "unmatched recovery pass")
                passed.add(name)
                active = None
        elif "T43 " in line:
            require(active is not None, "unattributed recovery evidence")
            markers.append((active, line.partition("T43 ")[2]))
        elif line.startswith(("--- SKIP:", "--- FAIL:")):
            raise Blocked("incomplete recovery tests")
    require(active is None and passed == set(NAMES), "missing recovery test")
    return recovery_summary(markers)


def run_pg():
    safe = pg_environment(os.environ)
    version = subprocess.run([str(Path(safe["LPMM_TEST_PG_BIN"]) / "postgres"), "--version"], env=safe,
                             capture_output=True, text=True, timeout=10)
    require(version.returncode == 0 and version.stdout.strip().endswith("(PostgreSQL) 19.0"),
            "the local recovery test requires PostgreSQL 19.0")
    proc = subprocess.run(["go", "test", "-buildvcs=false", "-mod=readonly", "-tags=integration,pgrestart",
                           "-count=1", "-race", "-v", "-timeout=180s", "-run", "^(" + "|".join(NAMES) + ")$",
                           "./tests/integration"], cwd=ROOT / "backend", env=safe, capture_output=True, text=True)
    require(proc.returncode == 0, "local recovery failed, inspect the isolated Go test")
    return pg_evidence(proc.stdout)


def main(args):
    require(args in ([], ["--pg"], ["--require-cloud"]), "usage: check_infra.py [--pg|--require-cloud]")
    report = local_report()
    if args == ["--pg"]:
        report["postgres"] = run_pg()
    print(json.dumps(report, sort_keys=True))
    # No local input, including a successful PG drill, can authorize G2.
    return 3 if args == ["--require-cloud"] else 0


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv[1:]))
    except Blocked as exc:
        print("T43 blocked:", exc, file=sys.stderr)
    except (ValueError, OSError, subprocess.SubprocessError):
        print("T43 blocked: invalid local profile or unavailable tools", file=sys.stderr)
    sys.exit(1)
