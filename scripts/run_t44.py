#!/usr/bin/env python3
"""T43/T44 local verification. Default mode only checks source and tool versions."""
import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import time

from audit_local import restore_evidence
from local_demo import LocalError, migrations as migration_sql
from replay_pressure import check_profile_proof, unique_fields
from venue_evidence import EvidenceError, load_pack

PARAMS = dict(seed=44, rounds=3, workers=5, quotes=20)
PROFILES = ("managed_00036", "historical_replay")
SCRIPTS = ("check_infra.py", "infra_probe.py", "with_pg19.sh", "replay_pressure.py",
           "replay_faults.py", "audit_local.py", "release_gate.py", "release_checks.py", "venue_evidence.py",
           "local_demo.py", "load_recovery.py")
FIXTURES = ("pressure_test.go", "pressure_managed_test.go", "pressure_faults_test.go",
            "pressure_venue_test.go", "pressure_cost_test.go", "pressure_late_test.go", "infra_restart_test.go")
NEVER = dict(canTrade=False, canRelease=False, canScale=False)


class Blocked(ValueError):
    pass


def require(condition, code):
    if not condition:
        raise Blocked(code)


def environment(env):
    require(not any(k.upper().startswith("PG") or k.upper().endswith(("_DSN", "DATABASE_URL"))
                    for k in env), "INHERITED_DATABASE_SETTINGS")
    pg = Path(env.get("LPMM_TEST_PG_BIN", ""))
    require(pg.is_absolute() and not (pg / "PG_VERSION").exists() and
            all((pg / name).is_file() and os.access(pg / name, os.X_OK)
                for name in ("initdb", "postgres", "pg_ctl")), "PG19_BIN")
    # As in check_infra.py, let the pinned Go binary determine its own GOROOT.
    safe = {k: env[k] for k in ("PATH", "HOME", "TMPDIR", "GOCACHE", "GOPATH", "GOMODCACHE") if k in env}
    safe.update(GOENV="off", GOWORK="off", GOFLAGS="", GOTOOLCHAIN="local", GOPROXY="off",
                GOSUMDB="off", PYTHONDONTWRITEBYTECODE="1", LPMM_TEST_PG_BIN=str(pg))
    return safe


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def identity(root):
    names = [root / "backend" / x for x in ("go.mod", "go.sum")]
    names += [root / "scripts" / x for x in SCRIPTS]
    names += [root / "deploy/local-drill.json"]
    for name in FIXTURES:
        require((root / "backend/tests/integration" / name).is_file(), "MISSING_FIXTURE")
    # The managed fixture explicitly applies through 00036. A new tail must
    # get its own fixture and profile. Missing earlier migrations also block.
    folder = root / "backend/db/migrations"
    try:
        migration_sql(folder)
    except LocalError:
        raise Blocked("CHECK_MIGRATION_BASELINE") from None
    require(len(list(folder.glob("*.sql"))) == 36, "CHECK_MIGRATION_BASELINE")
    names += [p for p in (root / "backend").rglob("*") if p.suffix in (".go", ".sql") and
              "artifacts" not in p.parts and p.is_file()]
    digest = hashlib.sha256()
    for name in sorted(names):
        require(name.is_file() and name.resolve().is_relative_to(root), "MISSING_OR_FOREIGN_SOURCE")
        digest.update(f"{sha(name)}  {name.relative_to(root).as_posix()}\n".encode())
    return dict(files=len(names), sourceSha256=digest.hexdigest())


def precheck(root, env):
    def version(cmd):
        return subprocess.check_output(cmd, cwd=root, env=env, timeout=10, text=True).strip()
    info = identity(root)
    require(version(["go", "env", "GOVERSION"]) == "go1.27.5", "GO_VERSION")
    pg = version([str(Path(env["LPMM_TEST_PG_BIN"]) / "postgres"), "--version"])
    require(pg.endswith("(PostgreSQL) 19.0"), "PG_VERSION")
    return dict(**info, go="go1.27.5", postgres="19.0", cpus=os.cpu_count(), runnerSha256=sha(Path(__file__)))


def record_host():
    return dict(utcNs=time.time_ns(), loadAverage=[str(x) for x in os.getloadavg()])


def save(path, body):
    with path.open("x", encoding="utf-8") as output:
        print(json.dumps(body, sort_keys=True, indent=2), file=output)


def commands(folder, profile):
    require(profile in PROFILES, "UNKNOWN_PROFILE")
    py = [sys.executable, "-B"]
    pressure = ["sh", "scripts/with_pg19.sh", *py, "scripts/replay_pressure.py",
                "--seed", "44", "--rounds", "3", "--workers", "5", "--quotes", "20",
                "--with-faults", "--output", str(folder / "pressure.json")]
    if profile == "managed_00036":
        pressure.append("--managed")
    return (
        ("infra.json", [*py, "scripts/check_infra.py", "--pg"]),
        ("pressure.log", pressure),
        ("audit.json", [*py, "scripts/audit_local.py", "--pressure", str(folder / "pressure.json"),
                        "--infra", str(folder / "infra.json")]),
    )


def verify(folder, profile):
    audit = load_pack(folder / "audit.json")
    try:
        restore = restore_evidence(load_pack(folder / "infra.json")["postgres"])
    except (EvidenceError, KeyError):
        raise Blocked("INCOMPLETE_RESTORE") from None
    require(audit.get("status") == "LOCAL_ONLY" and audit.get("profile") == profile and
            restore["pgRestore"] == "LOCAL_ONLY" and all(audit.get(k) == v for k, v in restore.items()) and
            audit.get("faultRows") == 17 and
            all(audit.get(k) is False for k in NEVER), "INCOMPLETE_AUDIT")
    pressure = json.loads((folder / "pressure.json").read_text(), object_pairs_hook=unique_fields)
    require(profile in PROFILES and pressure["params"] == PARAMS and pressure["profile"] == profile, "WORKLOAD_DRIFT")
    try:
        proofs = [row for row in pressure["events"] if row["kind"] == "managed"]
        check_profile_proof(proofs, PARAMS["rounds"], profile == "managed_00036")
    except (KeyError, TypeError, ValueError):
        raise Blocked("WORKLOAD_PROFILE_PROOF") from None
    counts = {key: len(rows) for key, rows in pressure["summary"]["timelines"].items()}
    require(counts == {"F15": 6, "F16": 15}, "WORKLOAD_INCOMPLETE")
    return dict(measurements=counts, maximumNs=audit["maximumNs"], restore=restore["pgRestore"],
                restoreProfiles=restore["restoreProfiles"], rollbackScope=restore["rollbackScope"],
                restoreSha256=restore["restoreSha256"])


def execute(root, env, folder, profile, info):
    folder.mkdir(mode=0o700, parents=True, exist_ok=False)
    report = dict(**NEVER, **info, status="BLOCKED", profile=profile, workload=PARAMS, steps=[])
    save(folder / "input.json", report)
    try:
        for name, cmd in commands(folder, profile):
            require(identity(root)["sourceSha256"] == info["sourceSha256"], "SOURCE_CHANGED")
            step = dict(output=name, start=record_host())
            report["steps"].append(step)
            print("running", name, file=sys.stderr, flush=True)
            with (folder / name).open("xb") as out, (folder / (name + ".stderr")).open("xb") as err:
                result = subprocess.run(cmd, cwd=root, env=env, stdout=out, stderr=err)
            step.update(code=result.returncode, end=record_host())
            require(result.returncode == 0, name.upper() + "_FAILED")
        require(identity(root)["sourceSha256"] == info["sourceSha256"], "SOURCE_CHANGED")
        report.update(verify(folder, profile), status="LOCAL_ONLY")
    finally:
        report["sha256"] = {p.name: sha(p) for p in sorted(folder.iterdir()) if p.is_file()}
        save(folder / "run.json", report)
    return report


def main(args=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", type=Path, required=True)
    parser.add_argument("--mode", choices=("check", "warm", "run"), default="check")
    parser.add_argument("--profile", choices=PROFILES, default=PROFILES[0])
    parser.add_argument("--output", type=Path)
    opt = parser.parse_args(args)
    try:
        require((opt.mode == "run") == (opt.output is not None), "OUTPUT_ONLY_FOR_FRESH_RUN")
        root = opt.root.resolve(strict=True)
        env = environment(os.environ)
        with Path(__file__).open("rb") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            info = precheck(root, env)
            if opt.mode == "check":
                result = dict(**NEVER, **info, status="CHECK_ONLY")
            elif opt.mode == "warm":
                subprocess.run(["go", "test", "-buildvcs=false", "-mod=readonly",
                                "-tags=integration,pgrestart", "-race", "-count=1", "-run=^$",
                                "./tests/integration"], env=env, cwd=root / "backend",
                               stdout=sys.stderr, check=True)
                result = dict(**NEVER, **info, status="COMPILE_ONLY")
            else:
                result = execute(root, env, opt.output.resolve(), opt.profile, info)
        print(json.dumps(result, sort_keys=True))
        return 0
    except (OSError, KeyError, TypeError, ValueError, subprocess.SubprocessError) as error:
        reason = str(error) if isinstance(error, Blocked) else type(error).__name__
        print(json.dumps(dict(**NEVER, status="BLOCKED", reason=reason)))
        return 1


if __name__ == "__main__":
    sys.exit(main())
