"""T43 negative controls. No PostgreSQL binary or network is needed for discovery."""
import contextlib
import io
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

SCRIPTS = Path(__file__).resolve().parents[1] / "scripts"
sys.path.insert(0, str(SCRIPTS))
import check_infra as cli
import infra_probe as probe
sys.path.pop(0)


def synthetic_markers():
    _, history, managed = cli.NAMES
    return [(history, "LOCAL_COLD_RESTORE sha256=" + "a"*64 + " elapsed_ms=27 read_only=true"),
            (history, "LOCAL_ROLLBACK scope=DRILL_PROJECTION_ONLY retained_trades=2 stopped=true external_sends=0"),
            (managed, "MANAGED_COLD_RESTORE migrations=41 venue_tables=7 position_tables=2 sha256=" + "b"*64 + " elapsed_ms=23 before=" + "c"*64 +
             " read_only=" + "c"*64 + " reopened=" + "c"*64 +
             " rows_before=" + "d"*64 + " rows_after_replay=" + "d"*64 +
             " policy=1 trades=1 movements=2 allocations=2 recon_runs=1 "
             "read_only_verified=true halted=true unapproved_resume_denied=true replay=true external_sends=0")]


class LocalIsolation(unittest.TestCase):
    def test_explicit_routes_and_keys(self):
        bus = probe.LocalBus()
        old = bus.issue("ALERT")
        self.assertTrue(bus.accepts("ALERT", "mock-inbox", "local-alert-sender", old))
        for op, route, alias, key in [
            ("SUBMIT", "mock-inbox", "local-alert-sender", old),
            ("ALERT", "external", "local-alert-sender", old),
            ("ALERT", "mock-inbox", "other", old),
            ("LOOKUP", "mock-status", "local-order-reader", old),
            ("ALERT", "mock-inbox", "local-alert-sender", None),
        ]:
            self.assertFalse(bus.accepts(op, route, alias, key))
        bus.rotate("ALERT")
        self.assertFalse(bus.accepts("ALERT", "mock-inbox", "local-alert-sender", old))
        with patch.object(probe, "token_bytes", return_value=bus.issue("LOOKUP")):
            self.assertRaises(probe.Blocked, bus.rotate, "ALERT")
            self.assertRaises(probe.Blocked, probe.LocalBus)

    def test_reject_unsafe_profiles(self):
        raw = probe.CONFIG.read_text()
        self.assertRaises(probe.Blocked, probe.policy, raw.replace("{", '{"stage":"LOCAL",', 1))
        for k, v in [
            ("stage", "CLOUD"), ("transport", "tcp"), ("productionEgress", True),
            ("submit", True), ("writers", True), ("coldWriters", 1),
            ("routes", {**probe.ROUTES, "LOOKUP": "other"}), ("extra", "secret"),
            ("aliases", {**probe.ALIASES, "LOOKUP": "local-market-reader"}),
            ("demoThresholds", {}), ("demoThresholds", {**probe.policy(), "acknowledgeMs": 0}),
        ]:
            bad = {**json.loads(raw), k: v}
            self.assertRaises(probe.Blocked, probe.policy, json.dumps(bad))

    def test_reconnect(self):
        down = probe.Venue().disconnect()
        self.assertFalse(down.active)
        good = dict(book=True, api=True, balance=True, reconciled=True)
        for change in good:
            self.assertFalse(down.resync(1, 2, **{**good, change: False}).active)
        self.assertFalse(down.resync(1, 1, **good).active)
        self.assertFalse(down.resync(2, 2, **good).active)
        self.assertTrue(down.resync(1, 2, **good).active)
        manual = down.configure(False)
        self.assertFalse(manual.resync(2, 3, **good).active)
        enabled = manual.configure(True)
        self.assertFalse(enabled.active)
        self.assertFalse(enabled.resync(2, 3, **good).active)
        self.assertTrue(enabled.resync(3, 4, **good).active)

    def test_provenance(self):
        def row(stage, source, index):
            return dict(stage=stage, source=source, candidate="release", at=index, account="a" + stage,
                        key="k" + stage, egress="e" + stage, production=False, thirdVenue=False,
                        purpose="ISOLATION", result="PASS")
        local, sandbox, cloud = row("LOCAL", "SIM", 1), row("TESTNET", "VENUE", 2), row("CLOUD", "ISOLATED", 3)
        self.assertEqual(probe.batch_gaps([local]), ["MISSING_TESTNET", "MISSING_CLOUD"])
        # Even complete synthetic metadata has no signing or deployment power.
        self.assertEqual(probe.batch_gaps([local, sandbox, cloud]), [])
        for rows in ([sandbox, local, cloud], [local, cloud], [local, sandbox], [cloud] * 4):
            self.assertTrue(probe.batch_gaps(rows))
        for key, value in (("account", local["account"]), ("egress", sandbox["egress"]), ("key", local["key"]),
                           ("at", 2), ("candidate", "other"), ("purpose", "OTHER"), ("result", "FAILED"),
                            ("production", True), ("thirdVenue", True), ("source", "SIM")):
            self.assertTrue(probe.batch_gaps([local, sandbox, {**cloud, key: value}]))


class Monitoring(unittest.TestCase):
    def test_observation(self):
        t = probe.policy()
        metrics, alarms = probe.Sample().observe(t)
        self.assertFalse(alarms)
        self.assertEqual(metrics["platform"]["quoteFailureRate"], "0.02500000")
        self.assertEqual(metrics["platform"]["errorRate"], "0.00500000")
        self.assertEqual(metrics["instrument"]["floatingPnl"], "-1.25")
        self.assertEqual(metrics["instrument"]["utilization"], "0.01000000")
        self.assertIsNone(probe.rate(0, 0))
        self.assertFalse(probe.Sample(no_price_ms=t["noPriceMs"] - 1, until_due_ms=t["earlyWarningMs"] + 1,
                                     venue_balance="100").observe(t)[1])
        _, alerts = probe.Sample(net="1", usd="-50000", until_due_ms=-1, primary_up=False).observe(t)
        self.assertEqual(alerts, {"POSITION_LIMIT", "USD_LIMIT", "OVERDUE", "PRIMARY_DOWN"})
        for field, value in [
            ("net", 0.1), ("venue_balance", "-1"), ("average", "1e3"), ("position_limit", "0"),
            ("pending", "0." + "1" * 19), ("usd", "1" * 39), ("until_due_ms", True),
            ("login_failures", -1), ("requests", 1), ("api_up", 1), ("quote_failures", 100),
        ]:
            self.assertRaises(probe.Blocked, probe.Sample(**{field: value}).observe, t)

    def test_escalation_boundary(self):
        bus = probe.LocalBus()
        inbox = probe.Inbox(bus, 10)
        inbox.send(bus.issue("ALERT"), "HALTED", 1)
        self.assertEqual(inbox.tick(1, 10)["escalatedTo"], "sim-oncall-B")
        inbox.send(bus.issue("ALERT"), "API_DOWN", 2)
        inbox.acknowledge(2, "sim-oncall-A", 9)
        self.assertIsNone(inbox.tick(2, 11)["escalatedTo"])

    def test_alarm_delivery(self):
        bus = probe.LocalBus()
        t = probe.policy()
        receipts = probe.exercise_alerts(t, bus)
        self.assertEqual({r["code"] for r in receipts}, probe.RUNBOOK.keys())
        self.assertEqual(len(receipts), 36)
        self.assertEqual(len({r["link"] for r in receipts}), 36)
        self.assertEqual(sum(bool(r["escalatedTo"]) for r in receipts), 18)
        for event in receipts:
            self.assertTrue(event["action"] and event["owner"])
            self.assertEqual(event["acknowledgedBy"], event["escalatedTo"] or event["receiver"])
        inbox = probe.Inbox(bus, 10)
        self.assertRaises(probe.Blocked, inbox.send, bus.issue("LOOKUP"), "HALTED", 1)
        key = bus.issue("ALERT")
        inbox.send(key, "HALTED", 1)
        inbox.send(key, "HALTED", 1)
        self.assertRaises(probe.Blocked, inbox.send, key, "API_DOWN", 1)
        self.assertRaises(probe.Blocked, inbox.acknowledge, 1, "sim-oncall-B", 9)
        self.assertIsNone(inbox.tick(1, 9)["escalatedTo"])
        self.assertEqual(inbox.tick(1, 10)["escalatedTo"], "sim-oncall-B")
        self.assertRaises(probe.Blocked, inbox.acknowledge, 1, "sim-oncall-A", 11)
        self.assertRaises(probe.Blocked, inbox.acknowledge, 1, "sim-oncall-B", 9)
        receipt = inbox.acknowledge(1, "sim-oncall-B", 12)
        self.assertEqual(receipt, inbox.acknowledge(1, "sim-oncall-B", 20))
        self.assertEqual(len(inbox.events), 1)


class Evidence(unittest.TestCase):
    def test_entry_blocks_external_input(self):
        for args in ([], ["--require-cloud"], ["--dsn", "hidden-input"]):
            proc = subprocess.run([sys.executable, "-B", str(SCRIPTS / "check_infra.py"), *args],
                                  capture_output=True, text=True, check=False)
            self.assertNotIn("hidden-input", proc.stdout + proc.stderr)
            if args and args[0] == "--dsn":
                self.assertEqual(proc.returncode, 1)
                continue
            self.assertEqual(proc.returncode, 3 if args else 0)
            body = json.loads(proc.stdout)
            self.assertFalse(body["cloudApproved"])
            self.assertEqual(body["externalMessages"], 0)
            self.assertEqual(body["postgres"], "NOT_RUN")
            self.assertIn("C3", body["pending"])
            self.assertIn("D4", body["pending"])

    def test_refuse_database_settings(self):
        with tempfile.TemporaryDirectory() as name:
            tools = Path(name)
            for tool in ("initdb", "pg_ctl", "postgres"):
                (tools / tool).touch(mode=0o700)
            env = dict(LPMM_TEST_PG_BIN=name, HOME="/test", GOROOT="/obsolete", unrelated_key="must-not-pass")
            safe = cli.pg_environment(env)
            self.assertNotIn("unrelated_key", safe)
            self.assertNotIn("GOROOT", safe)
            self.assertEqual(safe["GOPROXY"], "off")
            for key in ("PGDATA", "PGHOST", "PGHOSTADDR", "PGSERVICE", "PGPASSWORD", "PGPASSFILE",
                        "PGOPTIONS", "LPMM_TEST_DSN", "LPMM_DATABASE_URL", "DATABASE_URL"):
                self.assertRaises(probe.Blocked, cli.pg_environment, {**env, key: "unused"})
            (tools / "PG_VERSION").touch()
            self.assertRaises(probe.Blocked, cli.pg_environment, env)
        for root in ("", "relative"):
            self.assertRaises(probe.Blocked, cli.pg_environment, {"LPMM_TEST_PG_BIN": root})

    def test_coverage_receipts(self):
        lines = []
        for name in reversed(cli.NAMES):
            lines.append("=== RUN   " + name)
            lines.extend(f"    infra_restart_test.go:2: T43 {text}" for test, text in synthetic_markers() if test == name)
            lines.append("--- PASS: " + name + " (0.10s)")
        full = "\n".join(lines)
        report = cli.pg_evidence(full)
        self.assertEqual(report["tradesAfterRollback"], 2)
        self.assertEqual(report["rollbackScope"], "DRILL_PROJECTION_ONLY")
        self.assertEqual(report["managed"]["migrations"], 41)
        self.assertEqual(report["managed"]["venueTables"], 7)
        self.assertEqual(report["managed"]["positionTables"], 2)
        self.assertEqual(report["managed"]["factsReopened"], "c"*64)
        self.assertEqual(report["managed"]["copyAndVerifyMs"], 23)
        self.assertEqual(report["managed"]["backupSha256"], "b"*64)
        for line in lines:
            self.assertRaises(probe.Blocked, cli.pg_evidence, full.replace(line, ""))
            self.assertRaises(probe.Blocked, cli.pg_evidence, full.replace(line, line + "\n" + line))
        for bad in (full + "1", full + "\n--- SKIP:", full + "\n--- FAIL:", full + full,
                    full.replace("read_only=true", "read_only=false"),
                    full.replace("external_sends=0", "external_sends=1"),
                    full.replace("migrations=41", "migrations=32"),
                    full.replace("migrations=41", "migrations=33"),
                    full.replace("migrations=41", "migrations=34"),
                    full.replace("migrations=41", "migrations=35"),
                    full.replace("migrations=41", "migrations=36"),
                    full.replace("migrations=41", "migrations=37"),
                    full.replace("migrations=41", "migrations=40"),
                    full.replace("migrations=41", "migrations=42"),
                    full.replace(" position_tables=2", ""),
                    full.replace("position_tables=2", "position_tables=1"),
                    full.replace(" venue_tables=7", ""),
                    full.replace("venue_tables=7", "venue_tables=6"),
                    full.replace("elapsed_ms=23", "elapsed_ms=0"),
                    full.replace("DRILL_PROJECTION_ONLY", "DATABASE"),
                    full.replace("rows_before=dd", "rows_before=ee"), full.replace("d"*64, "c"*64),
                    full.replace("unapproved_resume_denied=true", "unapproved_resume_denied=false"),
                    full.replace("policy=1", "policy=0"), full.replace("allocations=2", "allocations=1"),
                    full.replace("replay=true", "replay=false"), full.replace("halted=true", "halted=false"),
                    full.replace("read_only_verified=true", "read_only_verified=false"),
                    full.replace("b"*64, "a"*64), full.replace("c"*64, "0"*64),
                    full.replace("read_only=cc", "read_only=dd"), full.replace("reopened=cc", "reopened=dd"),
                    full.replace(cli.NAMES[1], "swap").replace(cli.NAMES[2], cli.NAMES[1]).replace("swap", cli.NAMES[2])):
            self.assertRaises(probe.Blocked, cli.pg_evidence, bad)

    def test_local_reports_never_approve(self):
        with patch.object(probe, "batch_gaps", return_value=[]), contextlib.redirect_stdout(io.StringIO()) as out:
            self.assertEqual(cli.main(["--require-cloud"]), 3)
        self.assertFalse(json.loads(out.getvalue())["cloudApproved"])
