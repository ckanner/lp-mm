"""Run only disposable PG19 process tests. Never export subprocess output."""
import json
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import time

if __package__:
    from . import check_infra, replay_pressure
else:
    import check_infra, replay_pressure

ROOT = Path(__file__).resolve().parents[1]
IMAGE = "postgres:19.0@sha256:4ea94de574c17f0372722806c949757050fbb1cd7648410fe45d6bba275cc00e"
BIN = "/usr/lib/postgresql/19/bin"
TESTNET = "TestSpotTestnetPostgres"
TRIALS = ("upgrade_00036", "upgrade_00037", "upgrade_00041", "upgrade_00043",
          "unknown_inventory", "public_seed", "dollar_market", "buy", "sell", "partial_cancel", "reject", "evidence", "split", "split_sell")
TESTS = (
    "TestPostgresCrashAndReplay",
    "TestVenueWindowCrash",
    "TestBandCrashAndExpiry",
    "TestFaultsPrimaryCrash",
    *check_infra.NAMES,
    "TestPressureReplay",
    "TestPressureManagedReplay",
    "TestPressureLateCompanion",
)
EXPIRY = ("remaining", "flat")
LATE = ("open", "partial", "canceled", "remainder-canceled", "full", "delayed-full")
SAMPLE = {"seed": 44, "rounds": 1, "workers": 2, "quotes": 1}
NAMES = (*TESTS, *(f"TestPressureLateCompanion/{name}" for name in LATE),
         *(f"TestBandCrashAndExpiry/{name}" for name in EXPIRY), TESTNET, *(f"{TESTNET}/{name}" for name in TRIALS))
# What a failed run may say about itself. Only these words leave the runner.
KINDS = (
    ("DATA_RACE", rb"WARNING: DATA RACE|race detected during execution of test"),
    ("TEST_TIMEOUT", rb"panic: test timed out after"),
    ("PANIC", rb"(?m)^\s*(?:panic: (?!test timed out after)|fatal error: )"),
    ("NO_SPACE", rb"[Nn]o space left on device|SQLSTATE 53100"),
    ("MISSING_SCHEMA", rb"SQLSTATE 42(?:P01|703|883)\b"),
)
CHECK = """
test "$(id -u)" -ne 0
test ! -w /var/lib/postgresql
case "$(postgres --version)" in
    "postgres (PostgreSQL) 19.0"|"postgres (PostgreSQL) 19.0 (Debian "*) ;;
    *) exit 1 ;;
esac
exec "$@"
"""


def payload(directory):
    migrations = directory / "backend/db/migrations"
    migrations.mkdir(parents=True)
    (directory / "backend/tests/integration").mkdir(parents=True)
    for sql in sorted((ROOT / "backend/db/migrations").glob("*.sql")):
        if sql.is_symlink() or not sql.is_file():
            raise ValueError("unexpected migration")
        target = migrations / sql.name
        shutil.copyfile(sql, target)
        target.chmod(0o444)
    if not any(migrations.iterdir()):
        raise ValueError("no migrations")
    # The evidence trial asks for the alert value with the exporter's own query.
    (directory / "scripts").mkdir()
    shutil.copyfile(ROOT / "scripts/metrics.py", directory / "scripts/metrics.py")
    (directory / "scripts/metrics.py").chmod(0o444)
    for path in [directory, *directory.rglob("*")]:
        if path.is_dir():
            path.chmod(0o755)
    subprocess.run([
        "go", "test", "-race", "-c", "-trimpath", "-buildvcs=false", "-mod=readonly",
        "-tags=integration,pgrestart,timetzdata", "-o", directory, "./tests/integration", "./internal/bootstrap",
    ], cwd=ROOT / "backend", check=True, stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL, timeout=900)
    for binary in ("integration.test", "bootstrap.test"):
        (directory / binary).chmod(0o555)


# Against a hang, not a performance goal. The evidence trial waits for its second look by design.
LIMIT, TESTNET_LIMIT = 360, 180


def docker_args(directory, *, testnet=False):
    # Replace the image's declared volume too. All clusters use private /tmp sockets.
    return [
        "docker", "run", "--rm", "--init", "--pull=never", "--log-driver=none",
        "--network=none", "--read-only", "--user=postgres", "--cpus=2",
        "--cap-drop=ALL", "--security-opt=no-new-privileges",
        "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=768m,mode=1777",
        "--tmpfs", "/var/lib/postgresql:ro,noexec,nosuid,nodev,size=1m,mode=0555",
        "--mount", f"type=bind,src={directory},dst=/work,readonly",
        "--workdir=/work/backend/tests/integration", "--entrypoint=/usr/bin/env",
        IMAGE, "-i", f"PATH={BIN}:/usr/bin:/bin", "HOME=/tmp", "TMPDIR=/tmp",
        f"LPMM_TEST_PG_BIN={BIN}", "GOMAXPROCS=2",
        *(f"LPMM_PRESSURE_{key.upper()}={value}" for key, value in SAMPLE.items()),
        "/bin/sh", "-ec", CHECK, "pgrestart",
        "/work/bootstrap.test" if testnet else "/work/integration.test",
        "-test.count=1", "-test.parallel=1", "-test.timeout=5m", "-test.v=test2json",
        f"-test.run=^{TESTNET}$" if testnet else "-test.run=^(" + "|".join(TESTS) + ")$",
    ]


def validate(lines):
    expected = {name for name in NAMES if name.partition("/")[0] != TESTNET}
    active, passed, samples = set(), set(), set()
    markers, proofs = [], []
    started = ended = False
    for line in lines:
        event = json.loads(line, object_pairs_hook=replay_pressure.unique_fields)
        action, test = event["Action"], event.get("Test")
        if ended:
            raise ValueError("trailing event")
        if not started:
            if action != "start" or test is not None:
                raise ValueError("missing package start")
            started = True
        elif action == "run" and test in expected - active - passed:
            active.add(test)
        elif action == "pass" and test in active:
            active.remove(test)
            passed.add(test)
        elif action == "pass" and test is None and passed == expected:
            ended = True
        elif action == "output":
            if "T43 " in event["Output"]:
                if test not in active or test not in check_infra.NAMES:
                    raise ValueError("unexpected recovery evidence")
                markers.append((test, event["Output"].partition("T43 ")[2].rstrip("\r\n")))
            if "P44 " in event["Output"]:
                if test not in active:
                    raise ValueError("unexpected pressure evidence")
                values = replay_pressure.decode_marker(event["Output"])
                if values["kind"] == "run":
                    required = {**SAMPLE, "pg": 190000, "cpus": 2}
                    if test not in (replay_pressure.TEST, replay_pressure.MANAGED_TEST) or test in samples or any(
                        type(values[key]) is not int or values[key] != value
                        for key, value in required.items()
                    ):
                        raise ValueError("unexpected sample")
                    samples.add(test)
                elif values["kind"] == "managed":
                    if test != replay_pressure.MANAGED_TEST or test not in samples:
                        raise ValueError("unexpected managed evidence")
                    proofs.append(values)
        else:
            raise ValueError("failed, skipped, duplicate or unexpected test")
    if not ended or len(samples) != 2:
        raise ValueError("incomplete process checks")
    check_infra.recovery_summary(markers)
    replay_pressure.check_profile_proof(proofs, SAMPLE["rounds"], managed=True)
    return {
        "restoreProfiles": check_infra.RESTORE_PROFILES, "rollbackScope": check_infra.ROLLBACK_SCOPE,
        "scope": "SYNTHETIC_PROCESS_SMOKE", "postgres": "19.0",
        "passed": list(TESTS), "lateCases": list(LATE), "expiryCases": list(EXPIRY), "sample": SAMPLE,
        "capacityAccepted": False, "releaseApproved": False,
    }


def run_suite(directory, *, testnet=False):
    start = time.monotonic()
    try:
        result = subprocess.run(docker_args(directory, testnet=testnet), check=True,
                                capture_output=True, timeout=TESTNET_LIMIT if testnet else LIMIT)
    finally:
        # Standard output is the report. The workflow log keeps the time, also of a failure.
        if testnet:
            print(f"Testnet suite: {time.monotonic() - start:.0f} s of {TESTNET_LIMIT} s", file=sys.stderr, flush=True)
    events = subprocess.run(["go", "tool", "test2json"], input=result.stdout,
                            check=True, capture_output=True, timeout=30)
    return events.stdout.splitlines()


def require_testnet(lines):
    # An empty -run selection produces a successful process exit as well.
    events = [json.loads(line, object_pairs_hook=replay_pressure.unique_fields) for line in lines]
    observed = [(row["Action"], row.get("Test")) for row in events if row["Action"] != "output"]
    expected = [("start", None), ("run", TESTNET)]
    for case in TRIALS:
        expected.extend((action, f"{TESTNET}/{case}") for action in ("run", "pass"))
    expected.extend([("pass", TESTNET), ("pass", None)])
    if observed != expected:
        raise ValueError("missing isolated testnet workflow")


def kinds(output):
    return [kind for kind, pattern in KINDS if re.search(pattern, output)]


def explain(error):
    """Name the failed cases and the kind of failure. Never quote the output.

    A case is named from the list above, not from the output, since a subtest
    can carry any text in its name.
    """
    output, stderr = error.stdout or b"", error.stderr or b""
    timed_out = isinstance(error, subprocess.TimeoutExpired)
    lines = ["Container timed out." if timed_out else f"Container exit code {int(error.returncode)}."]
    logs, state = {}, {}
    try:
        events = subprocess.run(["go", "tool", "test2json"], input=output, check=True, capture_output=True, timeout=30)
        for line in events.stdout.splitlines():
            event = json.loads(line)
            test = event.get("Test")
            if test is None:
                continue
            name = test if test in NAMES else "UNLISTED_TEST"
            if event["Action"] == "output":
                logs[name] = logs.get(name, b"") + event["Output"].encode()
            elif event["Action"] == "run":
                state.setdefault(name, "UNFINISHED")
            elif event["Action"] in ("fail", "skip"):
                state[name] = {"fail": "FAILED", "skip": "SKIPPED"}[event["Action"]]
            elif event["Action"] == "pass" and state.get(name) == "UNFINISHED":
                state[name] = "PASSED"
    except (subprocess.SubprocessError, OSError, ValueError, KeyError, TypeError, AttributeError):
        lines.append("Test events are unreadable.")
    for name in (*NAMES, "UNLISTED_TEST"):
        if state.get(name, "PASSED") != "PASSED":
            lines.append(" ".join([state[name], name, *(kinds(logs.get(name, b"")) or ["NO_KNOWN_KIND"])]))
    # The race detector and a crash write to stderr, which names no case.
    lines.append(" ".join(["PROCESS", *(kinds(output + b"\n" + stderr) or ["NO_KNOWN_KIND"])]))
    return "\n".join(lines)


def run():
    with tempfile.TemporaryDirectory() as tmp:
        directory = Path(tmp) / "payload"
        payload(directory)
        report = validate(run_suite(directory))
        require_testnet(run_suite(directory, testnet=True))
        report["passed"].append(TESTNET)
        return report


if __name__ == "__main__":
    try:
        print(json.dumps(run(), sort_keys=True))
    except (subprocess.CalledProcessError, subprocess.TimeoutExpired) as error:
        if error.cmd[0] == "docker":
            sys.exit("Isolated PG19 process tests failed or timed out.\n" + explain(error))
        if error.cmd[1] == "test":
            sys.exit("Compiling the Go race test binary failed or timed out.")
        sys.exit("Converting Go test events failed or timed out.")
    except (OSError, ValueError, KeyError, TypeError):
        sys.exit("Check the local environment, migrations and mandatory PG19 results.")
