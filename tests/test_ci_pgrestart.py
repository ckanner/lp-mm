import io
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

from scripts import ci_pgrestart as ci

if __package__:
    from .test_infra import synthetic_markers
else:
    from test_infra import synthetic_markers


def events():
    yield {"Action": "start"}
    cases = {"TestPressureLateCompanion": ci.LATE, "TestBandCrashAndExpiry": ("remaining", "flat")}
    for name in ci.TESTS:
        yield {"Action": "run", "Test": name}
        for test, marker in synthetic_markers():
            if name == test:
                yield {"Action": "output", "Test": name, "Output": "    infra_restart_test.go:1: T43 " + marker + "\n"}
        for case in cases.get(name, ()):
            for action in ("run", "pass"):
                yield {"Action": action, "Test": name + "/" + case}
        if name in {"TestPressureReplay", "TestPressureManagedReplay"}:
            row = {"kind": "run", **ci.SAMPLE, "pg": 190000, "cpus": 2}
            prefix = "    pressure_test.go:57: P44 "
            yield {"Action": "output", "Test": name, "Output": prefix + json.dumps(row)}
            if name == "TestPressureManagedReplay":
                row = dict(kind="managed", migration=44, venue_tables=7, position_tables=2, policy=1,
                           proofs=2, bindings=3, denials=2, account_reads=1)
                yield {"Action": "output", "Test": name, "Output": prefix + json.dumps(row)}
        yield {"Action": "output", "Test": name, "Output": "private test output"}
        yield {"Action": "pass", "Test": name}
    yield {"Action": "pass"}


def verify(items):
    return ci.validate(map(json.dumps, items))


class TestIsolatedPostgres(unittest.TestCase):
    def test_public_summary(self):
        report = verify(events())
        self.assertEqual(report["sample"], {"seed": 44, "rounds": 1, "workers": 2, "quotes": 1})
        self.assertEqual(len(report["passed"]), 10)
        self.assertIn("TestVenueWindowCrash", report["passed"])
        self.assertIn("TestBandCrashAndExpiry", report["passed"])
        self.assertEqual(report["expiryCases"], ["remaining", "flat"])
        self.assertEqual(report["rollbackScope"], "DRILL_PROJECTION_ONLY")
        self.assertEqual(report["restoreProfiles"], ["historical_order_fixture", "managed_00044"])
        self.assertNotIn("a"*64, json.dumps(report))
        self.assertNotIn("c"*64, json.dumps(report))
        self.assertEqual(len(report["lateCases"]), 6)
        self.assertFalse(report["capacityAccepted"] or report["releaseApproved"])
        self.assertNotIn("private", json.dumps(report))

    def test_skip_duplicate_missing_or_wrong_sample_fail(self):
        rows = list(events())
        missing = [row for row in rows if not row.get("Test", "").endswith("/partial")]
        no_sample = [row for row in rows if " P44 " not in row.get("Output", "")]
        wrong = [{**row, "Output": row.get("Output", "").replace('"seed": 44', '"seed": 45')}
                 for row in rows]
        for damaged in (
            [], rows[1:], rows[:-1], rows[:1] + rows[-1:], rows + [rows[-1]],
            rows[:2] + rows[1:], missing, no_sample, wrong,
            [{**row, "Action": "skip"} if i == 3 else row for i, row in enumerate(rows)],
            rows[:-1] + [{"Action": "fail"}],
        ):
            with self.assertRaises(ValueError):
                verify(damaged)

    def test_managed_evidence_is_unique_scoped_and_post_run(self):
        rows = list(events())
        i = next(i for i, row in enumerate(rows) if '"kind": "managed"' in row.get("Output", ""))
        proof = rows[i]
        historical = next(i for i, row in enumerate(rows) if row.get("Test") == "TestPressureReplay"
                          and " P44 " in row.get("Output", ""))
        for bad in (rows[:i] + rows[i+1:], rows[:i+1] + rows[i:],
                    rows[:i-1] + [proof, rows[i-1]] + rows[i+1:],
                    rows[:-1] + [proof] + rows[-1:],
                    rows[:historical+1] + [{**proof, "Test": "TestPressureReplay"}] + rows[historical+1:]):
            with self.assertRaises(ValueError):
                verify(bad)
        for old, new in (('"migration": 44', '"migration": 43'),
                         ('"position_tables": 2', '"position_tables": 1'),
                         ('"position_tables": 2', '"position_tables": 2.0'),
                         ('"venue_tables": 7', '"venue_tables": 6'),
                         ('"venue_tables": 7', '"venue_tables": 7.0'),
                         ('"venue_tables": 7', '"venue_tables": 6, "venue_tables": 7'),
                         ('"proofs": 2', '"proofs": 6'), ("pressure_test.go", "another_test.go")):
            fake = {**proof, "Output": proof["Output"].replace(old, new)}
            with self.assertRaises(ValueError):
                verify(rows[:i] + [fake] + rows[i+1:])

    def test_shared_window_crash_must_run_once(self):
        rows = list(events())
        name = "TestVenueWindowCrash"
        proof = [row for row in rows if row.get("Test") == name]
        self.assertTrue(proof)
        for damaged in ([row for row in rows if row.get("Test") != name], rows + proof):
            with self.assertRaises(ValueError):
                verify(damaged)

    def test_expiry_requires_both_restart_cases(self):
        rows = list(events())
        for name in ("TestBandCrashAndExpiry/remaining", "TestBandCrashAndExpiry/flat"):
            with self.subTest(name=name), self.assertRaises(ValueError):
                verify(row for row in rows if row.get("Test") != name)

    def test_process_pass_requires_both_authentic_test_markers(self):
        rows = list(events())
        for row in rows:
            if "T43 " not in row.get("Output", ""):
                continue
            i = rows.index(row)
            for bad in (rows[:i] + rows[i+1:], rows[:i+1] + rows[i:],
                        rows[:i] + [{**row, "Test": "TestPostgresCrashAndReplay"}] + rows[i+1:],
                        rows[:-1] + [row] + rows[-1:]):
                with self.assertRaises(ValueError):
                    verify(bad)
        with self.assertRaises(ValueError):
            verify([{**r, "Output": r.get("Output", "").replace("reopened=cc", "reopened=bb")} for r in rows])

    def test_payload_only_contains_what_the_tests_read(self):
        def compile_test(command, **options):
            self.assertTrue(options["check"])
            self.assertIn("-race", command)
            self.assertIn("-tags=integration,pgrestart,timetzdata", command)
            folder = Path(command[command.index("-o") + 1])
            self.assertEqual(command[-2:], ["./tests/integration", "./internal/bootstrap"])
            for package in command[-2:]:
                (folder / (Path(package).name + ".test")).touch()

        with tempfile.TemporaryDirectory() as tmp, patch.object(ci.subprocess, "run", compile_test):
            folder = Path(tmp) / "mount"
            ci.payload(folder)
            actual = {f.relative_to(folder) for f in folder.rglob("*") if f.is_file()}
            source = (ci.ROOT / "backend/db/migrations").glob("*.sql")
            expected = {f.relative_to(ci.ROOT) for f in source}
            self.assertEqual(len(expected), 44)
            self.assertEqual(actual, expected | {Path("integration.test"), Path("bootstrap.test"), Path("scripts/metrics.py")})
            self.assertEqual((folder / "scripts/metrics.py").read_bytes(), (ci.ROOT / "scripts/metrics.py").read_bytes())
            for name in ("00034_recon_exchange.sql", "00035_venue_windows.sql", "00036_position_lots.sql", "00037_wallet_ledger.sql",
                         "00038_wallet_auth.sql",
                         "00039_wallet_kyc.sql", "00040_wallet_channels.sql", "00041_wallet_cashflows.sql", "00042_wallet_convert.sql", "00043_wallet_recon.sql", "00044_hedge_endings.sql"):
                path = Path("backend/db/migrations") / name
                self.assertEqual((folder / path).read_bytes(), (ci.ROOT / path).read_bytes())
            self.assertTrue((folder / "backend/tests/integration").is_dir())

    def test_bootstrap_only_runs_in_a_second_isolated_container(self):
        normal = ci.docker_args(Path("/payload"))
        trial = ci.docker_args(Path("/payload"), testnet=True)
        self.assertEqual(trial[:-6], normal[:-6])
        self.assertEqual(trial[-6], "/work/bootstrap.test")
        self.assertEqual(trial[-1], "-test.run=^TestSpotTestnetPostgres$")
        check = [{"Action": "start"}, {"Action": "run", "Test": ci.TESTNET},
                 {"Action": "output", "Test": ci.TESTNET, "Output": "private"},
                 {"Action": "pass", "Test": ci.TESTNET}, {"Action": "pass"}]
        original = check.copy()
        for name in ("upgrade_00036", "upgrade_00037", "upgrade_00041", "upgrade_00043",
                     "unknown_inventory", "public_seed", "dollar_market", "buy", "sell", "partial_cancel", "reject", "evidence", "split", "split_sell"):
            check[-2:-2] = [{"Action": action, "Test": f"{ci.TESTNET}/{name}"} for action in ("run", "pass")]
        for start in range(3, 3 + 2 * len(ci.TRIALS), 2):
            with self.subTest(omitted=check[start]["Test"]), self.assertRaises(ValueError):
                ci.require_testnet(map(json.dumps, check[:start] + check[start+2:]))
        for bad in ([], original, check[:1] + check[-1:], check + check, check[1:], check[:-1],
                    check[:3] + [{"Action": "skip", "Test": ci.TESTNET}] + check[-1:]):
            with self.assertRaises(ValueError):
                ci.require_testnet(map(json.dumps, bad))
        with patch.object(ci, "payload"), patch.object(ci, "run_suite",
                side_effect=[map(json.dumps, events()), map(json.dumps, check)]):
            result = ci.run()
        self.assertEqual(result["passed"], [*ci.TESTS, ci.TESTNET])
        self.assertNotIn("private", json.dumps(result))

    def test_only_pinned_nonroot_disposable_cluster(self):
        workflows = ci.ROOT / ".github/workflows"
        job = (workflows / "pgrestart.yml").read_text()
        current = (workflows / "quality.yml").read_text()
        self.assertEqual(set(re.findall(r"image: (postgres:\S+)", current)), {ci.IMAGE})
        self.assertIn("docker pull " + ci.IMAGE, job)
        self.assertNotIn("services:", job)
        self.assertNotIn("always()", job)
        self.assertEqual(re.findall(r"^ +path: (.+)$", job, re.M),
                         ["${{ runner.temp }}/pgrestart-public.json"])
        args = ci.docker_args(Path("/payload"))
        self.assertEqual(args[args.index(ci.IMAGE) + 1], "-i")
        for flag in ("--user=postgres", "--read-only", "--network=none", "--cap-drop=ALL",
                     "--security-opt=no-new-privileges", "--pull=never", "--rm",
                     "type=bind,src=/payload,dst=/work,readonly"):
            self.assertIn(flag, args)
        self.assertEqual(args.count("--mount"), 1)
        for forbidden in ("LPMM_TEST_DSN", "PGDATA", "PASSWORD", "--privileged", "--publish"):
            self.assertNotIn(forbidden, " ".join(args) + job)

    def test_nonzero_exit_cannot_be_hidden_by_a_pass_record(self):
        calls = []

        def fail(command, **options):
            calls.append(command[0])
            self.assertTrue(options["check"])
            raise subprocess.CalledProcessError(1, command, output=b"PASS\n")

        with patch.object(ci, "payload"), patch.object(ci.subprocess, "run", fail):
            with self.assertRaises(subprocess.CalledProcessError):
                ci.run()
        self.assertEqual(calls, ["docker"])

    def test_a_hanging_suite_fails_and_the_time_is_told(self):
        self.assertEqual((ci.LIMIT, ci.TESTNET_LIMIT), (360, 180))
        done = subprocess.CompletedProcess([], 0, b"")
        for testnet, limit in ((True, 180), (False, 360)):
            with self.subTest(testnet=testnet), patch.object(ci.subprocess, "run", return_value=done) as run, \
                    patch.object(ci.sys, "stderr", io.StringIO()) as told:
                ci.run_suite(Path("/payload"), testnet=testnet)
                self.assertEqual(run.call_args_list[0].kwargs["timeout"], limit)
                self.assertRegex(told.getvalue(), r"^Testnet suite: 0 s of 180 s\n$" if testnet else "^$")
        # A container that prints a pass and then hangs is stopped and fails.
        with tempfile.TemporaryDirectory() as tmp, patch.object(ci, "TESTNET_LIMIT", 1), \
                patch.object(ci, "docker_args", return_value=["/bin/sh", "-c", "echo PASS; exec sleep 30"]), \
                patch.object(ci.sys, "stderr", io.StringIO()) as told, self.assertRaises(subprocess.TimeoutExpired):
            ci.run_suite(Path(tmp), testnet=True)
        self.assertRegex(told.getvalue(), r"^Testnet suite: [12] s of 1 s\n$")

    def explain(self, items, *, stderr=b"", error=None):
        text = "\n".join(x if isinstance(x, str) else json.dumps(x) for x in items).encode()
        error = error or subprocess.CalledProcessError(1, ["docker"], output=b"raw", stderr=stderr)
        with patch.object(ci.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, text)) as convert:
            said = ci.explain(error)
        self.assertEqual(convert.call_args.args[0], ["go", "tool", "test2json"])
        self.assertEqual(convert.call_args.kwargs["input"], error.stdout or b"")
        return said.split("\n")

    def test_failure_names_the_case_and_its_kind(self):
        name = "TestInfraManagedColdRestore"
        def case(output, action="fail", test=name):
            return [{"Action": "start"}, {"Action": "run", "Test": test}, {"Action": "output", "Test": test, "Output": output},
                    *([{"Action": action, "Test": test}] if action else []), {"Action": "fail"}]
        for output, kind in (
            ("x_test.go:1: ERROR: relation \"r\" does not exist (SQLSTATE 42P01)\n", "MISSING_SCHEMA"),
            ("testing.go:1: race detected during execution of test\n", "DATA_RACE"),
            ("could not extend file: No space left on device\n", "NO_SPACE"),
            ("ERROR: disk (SQLSTATE 53100)\n", "NO_SPACE"),
            ("panic: runtime error\n", "PANIC"), ("fatal error: all goroutines are asleep\n", "PANIC"),
            ("panic: test timed out after 5m0s\n", "TEST_TIMEOUT"), ("x_test.go:1: want 1, got 2\n", "NO_KNOWN_KIND"),
        ):
            with self.subTest(output=output):
                self.assertEqual(self.explain(case(output))[1], f"FAILED {name} {kind}")
        self.assertEqual(self.explain(case("x", None))[1], f"UNFINISHED {name} NO_KNOWN_KIND")
        self.assertEqual(self.explain(case("x", "skip"))[1], f"SKIPPED {name} NO_KNOWN_KIND")
        self.assertEqual(self.explain(case("x", "pass")), ["Container exit code 1.", "PROCESS NO_KNOWN_KIND"])
        trial = ci.TESTNET + "/split"
        self.assertEqual(self.explain(case("x", test=trial))[1], f"FAILED {trial} NO_KNOWN_KIND")
        self.assertEqual(self.explain(case("x"), stderr=b"WARNING: DATA RACE\npanic: private")[-1], "PROCESS DATA_RACE PANIC")
        late = subprocess.TimeoutExpired(["docker"], 360)
        self.assertEqual(self.explain([], error=late), ["Container timed out.", "PROCESS NO_KNOWN_KIND"])

    def test_failure_never_quotes_the_output(self):
        secret = "postgres://private:private@private/private"
        # A name can carry data, and so can everything next to a known word.
        rows = [{"Action": "start"}]
        for test in ("TestPressureReplay", "TestPressureReplay/" + secret, secret):
            rows += [{"Action": "run", "Test": test},
                     {"Action": "output", "Test": test, "Output": f"panic: {secret} WARNING: DATA RACE {secret}\n"},
                     {"Action": "fail", "Test": test}]
        said = self.explain([*rows, {"Action": secret, "Test": secret}], stderr=f"panic: {secret}".encode())
        self.assertEqual(said, ["Container exit code 1.", "FAILED TestPressureReplay DATA_RACE PANIC",
                                "FAILED UNLISTED_TEST DATA_RACE PANIC", "PROCESS PANIC"])
        for bad in ([secret], [json.dumps([secret])], [{"Action": "output", "Test": "TestPressureReplay", "Output": 1}], [{"Test": secret}]):
            with self.subTest(bad=bad):
                said = self.explain(bad)
                self.assertIn("Test events are unreadable.", said)
                self.assertNotIn("private", "\n".join(said))
        error = subprocess.CalledProcessError(1, ["docker"], output=secret.encode(), stderr=secret.encode())
        for broken in (subprocess.CalledProcessError(1, [secret], output=secret.encode()), subprocess.TimeoutExpired([secret], 30), OSError(secret)):
            with patch.object(ci.subprocess, "run", side_effect=broken):
                self.assertEqual(ci.explain(error), "Container exit code 1.\nTest events are unreadable.\nPROCESS NO_KNOWN_KIND")

    def test_the_command_fails_and_says_only_that(self):
        test = "TestVenueWindowCrash"
        rows = [{"Action": "start"}, {"Action": "run", "Test": test},
                {"Action": "output", "Test": test, "Output": "private SQLSTATE 42P01 private\n"}, {"Action": "fail", "Test": test}]
        with tempfile.TemporaryDirectory() as tmp:
            folder = Path(tmp)
            (folder / "events").write_text("".join(json.dumps(row) + "\n" for row in rows))
            (folder / "docker").write_text("#!/bin/sh\ncat '" + tmp + "/events'\necho 'private WARNING: DATA RACE' >&2\nexit 2\n")
            (folder / "go").write_text('#!/bin/sh\nif [ "$1" = tool ]; then exec cat; fi\nwhile [ "$1" != -o ]; do shift; done\n'
                                       'touch "$2/integration.test" "$2/bootstrap.test"\n')
            for name in ("docker", "go"):
                (folder / name).chmod(0o700)
            result = subprocess.run([sys.executable, "-B", ci.ROOT / "scripts/ci_pgrestart.py"], capture_output=True, text=True,
                                    env={**os.environ, "PATH": tmp + ":/usr/bin:/bin"}, timeout=60)
        self.assertEqual((result.returncode, result.stdout), (1, ""))
        self.assertEqual(result.stderr.splitlines(), [
            "Isolated PG19 process tests failed or timed out.", "Container exit code 2.",
            f"FAILED {test} MISSING_SCHEMA", "PROCESS DATA_RACE MISSING_SCHEMA"])
