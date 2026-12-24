"""Unit tests with entirely synthetic subprocesses. No databases or load."""
from pathlib import Path
from contextlib import redirect_stdout
from io import StringIO
from unittest.mock import patch
from types import SimpleNamespace
import json
import tempfile
import unittest
import sys
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import run_t44 as run
sys.path.pop(0)
if __package__:
    from .test_infra import cli, synthetic_markers
else:
    from test_infra import cli, synthetic_markers


class Offline(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        self.folder = self.root / "capture"
        self.script = self.root / 'run_t44.py'
        self.script.touch()
        binding = patch.object(run, '__file__', str(self.script))
        binding.start()
        self.addCleanup(binding.stop)
        self.info = dict(sourceSha256="a" * 64)
        self.calls = []
        self.pressure = dict(profile="managed_00044", params=run.PARAMS,
                             events=[dict(kind="managed", migration=44, venue_tables=7, position_tables=2, policy=1,
                                          proofs=6, bindings=3, denials=2, account_reads=1)],
                             summary=dict(timelines=dict(F15=[0]*6,F16=[0]*15)))
        self.infra = dict(postgres=cli.recovery_summary(synthetic_markers()))
        self.audit = dict(**run.NEVER, **run.restore_evidence(self.infra["postgres"]),
                          status="LOCAL_ONLY",profile="managed_00044",
                          faultRows=17,maximumNs={"F15":1,"F16":2})
        self.fail_step = None

    def synthetic(self, cmd, *, cwd, env, stdout, stderr):
        self.calls.append(cmd)
        if self.fail_step == len(self.calls):
            return SimpleNamespace(returncode=1)
        if len(self.calls) == 2:
            run.save(Path(cmd[cmd.index("--output")+1]), self.pressure)
        else:
            stdout.write(json.dumps(self.audit if len(self.calls)==3 else self.infra).encode())
        return SimpleNamespace(returncode=0)

    def invoke(self):
        with patch.object(run.subprocess, "run", self.synthetic), patch.object(run, "identity", return_value=self.info):
            return run.execute(self.root, {}, self.folder, "managed_00044", self.info)

    def test_default_never_starts_work(self):
        with patch.object(run,"environment",return_value={}), patch.object(run,"precheck",return_value=self.info), \
             patch.object(run.subprocess,"run") as cmd, redirect_stdout(StringIO()) as out:
            self.assertEqual(run.main(["--root", str(self.root)]),0)
            self.assertEqual(json.loads(out.getvalue())["status"],"CHECK_ONLY")
            cmd.assert_not_called()

    def test_busy_runner_stops_before_precheck(self):
        with self.script.open("rb") as guard, patch.object(run, "environment", return_value={}), \
                patch.object(run, "precheck") as precheck, redirect_stdout(StringIO()) as out:
            run.fcntl.flock(guard, run.fcntl.LOCK_EX)
            self.assertEqual(run.main(["--root", str(self.root)]), 1)
            self.assertEqual(json.loads(out.getvalue())["status"], "BLOCKED")
            precheck.assert_not_called()

    def test_order_and_fresh_folder(self):
        actual=self.invoke()
        self.assertEqual(actual["status"],"LOCAL_ONLY")
        self.assertEqual(self.calls[0][-2:],["scripts/check_infra.py","--pg"])
        self.assertEqual(self.calls[1][:2],["sh","scripts/with_pg19.sh"])
        self.assertIn("--managed",self.calls[1])
        self.assertIn("--with-faults",self.calls[1])
        self.assertIn("scripts/audit_local.py",self.calls[2])
        self.assertEqual(actual["sha256"]["pressure.json"],run.sha(self.folder/"pressure.json"))
        self.assertTrue(all(actual[k] is False for k in run.NEVER))
        self.assertEqual(actual["restoreProfiles"], ["historical_order_fixture", "managed_00044"])
        self.assertEqual(actual["rollbackScope"], "DRILL_PROJECTION_ONLY")
        self.assertEqual(actual["restoreSha256"], self.audit["restoreSha256"])
        with self.assertRaises(FileExistsError):
            self.invoke()
        self.assertEqual(len(self.calls),3)

    def test_history_keeps_own_fault_series(self):
        second=run.commands(self.folder,"historical_replay")[1][1]
        self.assertNotIn("--managed",second)
        self.assertIn("--with-faults",second)

    def test_stale_profile_is_not_historical(self):
        for stale in ("managed_00034", "managed_00035", "managed_00036"):
            with self.assertRaisesRegex(run.Blocked, "UNKNOWN_PROFILE"):
                run.commands(self.folder, stale)

    def test_profile_requires_its_raw_managed_proof(self):
        self.invoke()
        path = self.folder / "pressure.json"
        proof, = self.pressure["events"]
        for rows in ([], [proof, proof], [dict(proof, migration=34)], [dict(proof, migration=35)],
                     [dict(proof, migration=36)],
                     [dict(proof, venue_tables=6)], [dict(proof, position_tables=1)],
                     [dict(proof, proofs=2)], [dict(proof, policy=True)]):
            path.write_text(json.dumps(dict(self.pressure, events=rows)))
            with self.assertRaisesRegex(run.Blocked, "WORKLOAD_PROFILE_PROOF"):
                run.verify(self.folder, "managed_00044")
        for name, data in (("audit", self.audit), ("pressure", self.pressure)):
            (self.folder / (name+".json")).write_text(json.dumps(dict(data, profile="historical_replay")))
        with self.assertRaisesRegex(run.Blocked, "WORKLOAD_PROFILE_PROOF"):
            run.verify(self.folder, "historical_replay")

    def test_existing_database_settings(self):
        for key in ["PGHOST","LPMM_TEST_DSN","SERVICE_DATABASE_URL"]:
            with self.assertRaisesRegex(run.Blocked,"INHERITED_DATABASE_SETTINGS"):
                run.environment({key:""})

    def test_keep_failure_without_retry(self):
        self.fail_step=2
        with self.assertRaisesRegex(run.Blocked,"PRESSURE.LOG_FAILED"):
            self.invoke()
        result=json.loads((self.folder/"run.json").read_text())
        self.assertEqual(result["status"],"BLOCKED")
        self.assertEqual(len(self.calls),2)
        self.assertEqual(result["steps"][-1]["code"],1)

    def source(self):
        required = {31: "ops_recon", 32: "ops_ledger", 33: "ops_payments", 34: "recon_exchange", 35: "venue_windows",
                    36: "position_lots", 37: "wallet_ledger", 38: "wallet_auth", 39: "wallet_kyc",
                    40: "wallet_channels", 41: "wallet_cashflows",
                    42: "wallet_convert", 43: "wallet_recon", 44: "hedge_endings"}
        for name in ["go.mod", "go.sum"]:
            path = self.root / "backend" / name
            path.parent.mkdir(exist_ok=True)
            path.touch()
        for folder, names in [("scripts", run.SCRIPTS), ("deploy", ["local-drill.json"]),
                              ("backend/tests/integration", run.FIXTURES)]:
            directory = self.root / folder
            directory.mkdir(exist_ok=True, parents=True)
            for name in names:
                (directory / name).touch()
        directory = self.root / "backend/db/migrations"
        directory.mkdir(parents=True)
        for i in range(1, 45):
            name = f"{i:05d}_{required.get(i, 'demo')}.sql"
            (directory / name).write_text("-- +goose Up\nSELECT 1;\n-- +goose Down\n")
        return directory

    def test_pinned_toolchain_owns_its_root(self):
        for name in ("initdb", "pg_ctl", "postgres"):
            path = self.root / name
            path.touch(mode=0o700)
        env = run.environment({"LPMM_TEST_PG_BIN": str(self.root), "GOROOT": "/another-go"})
        self.assertNotIn("GOROOT", env)

    def test_recovery_module_bound_to_run(self):
        self.source()
        before = run.identity(self.root)
        path = self.root / "scripts/load_recovery.py"
        path.write_text("# changed")
        self.assertNotEqual(run.identity(self.root), before)
        path.unlink()
        with self.assertRaisesRegex(run.Blocked, "MISSING_OR_FOREIGN_SOURCE"):
            run.identity(self.root)

    def test_migration_baseline(self):
        directory = self.source()
        before = run.identity(self.root)
        for name in ("00002_demo.sql", "00031_ops_recon.sql", "00032_ops_ledger.sql", "00033_ops_payments.sql",
                     "00034_recon_exchange.sql", "00035_venue_windows.sql", "00036_position_lots.sql",
                     "00037_wallet_ledger.sql", "00038_wallet_auth.sql",
                     "00039_wallet_kyc.sql", "00040_wallet_channels.sql", "00041_wallet_cashflows.sql", "00042_wallet_convert.sql", "00043_wallet_recon.sql", "00044_hedge_endings.sql"):
            path = directory / name
            original = path.read_text()
            path.unlink()
            with self.subTest(name=name), self.assertRaisesRegex(run.Blocked, "CHECK_MIGRATION_BASELINE"):
                run.identity(self.root)
            path.write_text(original)
        for name in ("00034_recon_exchange.sql", "00035_venue_windows.sql", "00036_position_lots.sql",
                     "00037_wallet_ledger.sql", "00038_wallet_auth.sql",
                     "00039_wallet_kyc.sql", "00040_wallet_channels.sql", "00041_wallet_cashflows.sql", "00042_wallet_convert.sql", "00043_wallet_recon.sql", "00044_hedge_endings.sql"):
            tail = directory / name
            valid = tail.read_text()
            tail.write_text(valid.replace("SELECT 1;", "SELECT 2;"))
            self.assertNotEqual(run.identity(self.root), before)
            tail.write_text(valid.replace("-- +goose Down", ""))
            with self.assertRaisesRegex(run.Blocked, "CHECK_MIGRATION_BASELINE"):
                run.identity(self.root)
            tail.write_text(valid)
            renamed = tail.with_name(name[:5] + "_other.sql")
            tail.rename(renamed)
            with self.assertRaisesRegex(run.Blocked, "CHECK_MIGRATION_BASELINE"):
                run.identity(self.root)
            renamed.rename(tail)
            self.assertEqual(run.identity(self.root), before)
        (directory / "00042_future.sql").write_text(valid)
        with self.assertRaisesRegex(run.Blocked, "CHECK_MIGRATION_BASELINE"):
            run.identity(self.root)

    def test_source_changed(self):
        with patch.object(run.subprocess,"run",self.synthetic), \
                patch.object(run,"identity",side_effect=[self.info,dict(sourceSha256="b"*64)]):
            with self.assertRaisesRegex(run.Blocked,"SOURCE_CHANGED"):
                run.execute(self.root,{},self.folder,"managed_00044",self.info)
        self.assertEqual(len(self.calls),1)

    def test_pg_not_run(self):
        self.audit["pgRestore"]="NOT_RUN"
        with self.assertRaisesRegex(run.Blocked,"INCOMPLETE_AUDIT"):
            self.invoke()

    def test_historical_only_cannot_be_managed_restore(self):
        del self.infra["postgres"]["managed"]
        with self.assertRaisesRegex(run.Blocked, "INCOMPLETE_RESTORE"):
            self.invoke()

    def test_replaced_valid_dump_breaks_audit_binding(self):
        self.infra["postgres"]["managed"]["backupSha256"] = "e"*64
        with self.assertRaisesRegex(run.Blocked, "INCOMPLETE_AUDIT"):
            self.invoke()

    def test_different_restarted_cut(self):
        self.infra["postgres"]["managed"]["factsReopened"] = "f"*64
        with self.assertRaisesRegex(run.Blocked, "INCOMPLETE_RESTORE"):
            self.invoke()

    def test_wrong_load(self):
        self.pressure["params"]=dict(run.PARAMS, rounds=1)
        with self.assertRaisesRegex(run.Blocked,"WORKLOAD_DRIFT"):
            self.invoke()

    def test_lost_f16(self):
        self.pressure["summary"]["timelines"]["F16"].pop()
        with self.assertRaisesRegex(run.Blocked,"WORKLOAD_INCOMPLETE"):
            self.invoke()


if __name__=="__main__":
    unittest.main()
