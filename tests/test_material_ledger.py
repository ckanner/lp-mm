"""Fast, entirely in-memory checks. A real fault requires rehearse_local.py."""
import json
from pathlib import Path
import stat
import sys
from types import SimpleNamespace
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import material_ledger as ledger
import recon_ledger
import reversal_ledger
import venue_ledger

ROOT = Path("/tmp/lpmm-demo-synthetic")
TOOLS = Path("/local/pg19/bin")
RECEIPT = dict(orderId="O17", fillId="F19", quoteId="local-Q8", clientOrderId="demo-only",
               side="BUY", pair="BTC/USDT", quantity="0.05", amount="3503.5", price="70070")
CLUSTER = "7654321098765432100"
IDENTITY = ((10, 40), (10, 41), (10, 42), (10, 43), "911", "1797000000")


def evidence(phase, *, count=None, bad=None, value=False, cluster=CLUSTER, base="a", book=None, docs=None):
    counts = [row[phase] for row in ledger._COUNTS.values()]
    checks = [True] * 6
    if count:
        counts[list(ledger._COUNTS).index(count)] += 1
    if bad is not None:
        checks[bad] = value
    return json.dumps([cluster, counts, checks, base * 64, (book or "bbcf"[phase]) * 64,
                       (docs or "deee"[phase]) * 64]).encode("ascii") + b"\n"


def collected_controls():
    return [evidence(2, bad=2), evidence(2, bad=2), evidence(2, bad=2), evidence(2, bad=0),
            evidence(2, count="applied"), evidence(2, count="applied"), evidence(2, count="applied")]


class LedgerEvidence(unittest.TestCase):
    def setUp(self):
        self.enterContext(patch.object(ledger, "_check_client"))
        self.local = self.enterContext(patch.object(ledger, "_local", return_value=IDENTITY))
        self.call = self.enterContext(patch.object(ledger.app, "run", return_value=evidence(0)))

    def start(self):
        return ledger.before(ROOT, TOOLS, RECEIPT)

    def reject(self, fn, run, data):
        self.call.return_value = data
        with self.assertRaises(ledger.app.LocalError) as exc:
            fn(run)
        self.assertNotIn("private-data", str(exc.exception))

    def test_trade_and_books_fingerprints_match_across_rehearsals(self):
        original, books = ledger.financial_digests()
        self.assertIn("FROM budget_decisions v", original)
        for table in ("budget_heads", "capacity_usage", "settlement_actions", "ops_commands", "ops_receipts"):
            self.assertIn("FROM " + table + " v", books)
        for query in (ledger._query(0, False), ledger._query(3, False), venue_ledger._query(0),
                      venue_ledger._query(4), reversal_ledger._query(), recon_ledger._query()):
            self.assertEqual(query.count(original), 1)
            self.assertEqual(query.count(books), 1)

    def test_normal_sequence_no_writes(self):
        self.call.side_effect = [evidence(i) for i in (0, 0, 1, 2)] + collected_controls() + [evidence(3), evidence(3)]
        before = self.start()
        ledger.unchanged(before)
        proof = ledger.recorded(before)
        collected = ledger.collected(proof)
        final = ledger.settled(collected)
        ledger.replayed(final)
        self.assertNotIn(CLUSTER, repr(proof))
        self.assertEqual(self.call.call_count, 13)
        for i, invocation in enumerate(self.call.call_args_list):
            args, cwd, _ = invocation.args
            self.assertEqual(cwd, ROOT)
            self.assertEqual(args[0], TOOLS / "psql")
            for flag, expected in (("-h", ROOT), ("-p", "59871"), ("-d", "postgres"), ("-U", "lpmm_test")):
                self.assertEqual(args[args.index(flag) + 1], expected)
            self.assertTrue(set(["-w", "-X", "ON_ERROR_STOP=1", "trade=17", "fill=19",
                                 "quote=local-Q8", "cluster=" + (CLUSTER if i else "")]).issubset(args))
            env = invocation.kwargs["env"]
            self.assertFalse(set(env) & {"PGHOST", "PGPASSWORD", "PGSERVICE", "DATABASE_URL", "PGOPTIONS"})
            sql = invocation.kwargs["payload"].decode()
            self.assertIn("REPEATABLE READ READ ONLY", sql)
            self.assertLess(sql.index("current_setting('lpmm.demo'"), sql.index("FROM ledger_accounts"))
            self.assertIn("inet_server_addr() IS NULL", sql)
            self.assertIn("current_setting('listen_addresses')=''", sql)
            self.assertIn("pg_control_system()", sql)
            self.assertIn("r.quote_id=t.quote_id", sql)
            for fact in ("b.asset='BTC' AND b.signed_quantity=0.05",
                         "head.net_qty=CASE WHEN s.closed THEN 0 ELSE b.signed_quantity END",
                         "AND x.net_qty<>0", "WHEN 'internal' THEN used=0",
                         "alloc.snapshot->>'id'='S-'||o.id", "alloc.snapshot->>'usageId'='U-'||o.hold_id",
                         "alloc.snapshot->>'state'=CASE WHEN p.step=1 THEN 'DELIVERY' ELSE 'CLOSED' END",
                         "'journal','J-'||k.id", "alloc.snapshot->'allocationOnly'='true'::jsonb"):
                self.assertIn(fact, sql)
            self.assertNotIn(str(ROOT), sql)
            self.assertNotIn(RECEIPT["quoteId"], sql)
            self.assertNotIn("CREATE TRIGGER", sql)
            self.assertNotIn("nextval(", sql)
            self.assertIn("203503.5,1.95", sql)
            self.assertIn("expected_lines EXCEPT ALL SELECT * FROM actual_lines", sql)
            self.assertIn("actual_lines EXCEPT ALL SELECT * FROM expected_lines", sql)
            self.assertIn(("true" if i >= 11 else "false") + " AS closed", sql)
            if 4 <= i < 11:
                table, predicate, change, _ = ledger._COLLECTED_CONTROLS[i - 4]
                for token in ("jsonb_populate_record", f"FROM public.{table} t", predicate, change):
                    self.assertIn(token, sql)
            else:
                self.assertNotIn("jsonb_populate_record", sql)
            self.assertIn(("true" if i >= 3 else "false") + " AS collected", sql)
            if i == 3:
                for fact in ("a.label='pending' THEN 0.05", "a.label='settle' THEN -0.05",
                             "o.released=s.closed", "WHEN s.collected THEN 1", "s.collected THEN o.receivable",
                             "s.closed THEN o.payable ELSE 0", "h.currency='USD' AND h.amount=3503.86",
                             "u.used=CASE WHEN s.closed THEN 0 ELSE h.amount", "d.consumed=h.amount",
                             "s.collected AND p.step=1", "o.trade_id=:'trade'::bigint", "a.delta=p.amount",
                             "a.action=p.allocation", "a.revision=p.step", "p.step=1 THEN 'HOLD'"):
                    self.assertIn(fact, sql)

    def test_collected_requires_each_named_assertion_not_an_unrelated_failure(self):
        before = self.start()
        self.call.return_value = evidence(1)
        proofs = ledger.recorded(before)
        self.assertEqual(len(ledger._COLLECTED_CONTROLS), 7)
        self.assertEqual(len(set(ledger._COLLECTED_CONTROLS)), 7)
        for i in range(7):
            for row, message in ((evidence(2), "收款核销反例未检出"),
                                 (evidence(2, bad=1), "借贷逐笔不符"),
                                 (b"not a result", "独立账本核验失败")):
                self.call.side_effect = [evidence(2)] + collected_controls()[:i] + [row]
                with self.assertRaisesRegex(ledger.app.LocalError, message):
                    ledger.collected(proofs)

    def test_rollback_requires_transaction_local_signal(self):
        self.call.side_effect = [evidence(0), evidence(0), b"INSTALLED\n", evidence(0)]
        before = self.start()
        ledger.install_failure(before)
        ledger.rolled_back(before)
        self.assertEqual(self.call.call_count, 4)
        install, verify = [c.kwargs["payload"].decode() for c in self.call.call_args_list[2:]]
        self.assertIn("REPEATABLE READ READ WRITE", install)
        self.assertLess(install.index("pg_control_system()"), install.index("CREATE SEQUENCE"))
        self.assertIn("AFTER INSERT ON public.ops_cash_proofs", install)
        self.assertIn("NEW.proof='delivery'", install)
        self.assertIn("'payment','RECEIPT','in','USDT','3503.5'", install)
        self.assertEqual(install.count("xmin=pg_current_xact_id()::xid"), 2)
        self.assertLess(install.index("PERFORM nextval("), install.index("RAISE EXCEPTION"))
        self.assertIn("READ ONLY", verify)
        self.assertIn("is_called AND last_value=1", verify)
        self.assertNotIn("nextval(", verify)
        self.call.side_effect = None
        for row in (evidence(0, bad=5), evidence(0, count="ops_cash_proofs"),
                    evidence(0, docs="f"), evidence(0, book="c"), evidence(0, base="0"), evidence(1)):
            self.reject(ledger.rolled_back, before, row)

    def test_exact_phases_and_immutable_contents(self):
        before = self.start()
        for row in (evidence(1), evidence(0, docs="f"), evidence(0, book="0"), evidence(0, base="c")):
            self.reject(ledger.unchanged, before, row)
        for row in (evidence(1, book="c"), evidence(1, docs="d"), evidence(1, base="d"), evidence(2)):
            self.reject(ledger.recorded, before, row)
        self.call.return_value = evidence(1)
        proofs = ledger.recorded(before)
        for row in (evidence(1), evidence(3), evidence(2, base="f"), evidence(2, book="b"), evidence(2, docs="d"),
                    evidence(2, cluster="7654321098765432101")):
            self.reject(ledger.collected, proofs, row)
        self.call.side_effect = [evidence(2)] + collected_controls()
        collected = ledger.collected(proofs)
        self.call.side_effect = None
        for row in (evidence(1), evidence(2), evidence(3, base="f"), evidence(3, book="b"),
                    evidence(3, book="c"), evidence(3, docs="d")):
            self.reject(ledger.settled, collected, row)
        self.call.return_value = evidence(3)
        final = ledger.settled(collected)
        for row in (evidence(2), evidence(3, book="0"), evidence(3, book="b"), evidence(3, base="1"),
                    evidence(3, docs="d"), evidence(3, cluster="7654321098765432101")):
            self.reject(ledger.replayed, final, row)
        self.call.reset_mock()
        for step, state in ((ledger.collected, before), (ledger.collected, collected), (ledger.settled, proofs),
                            (ledger.replayed, proofs), (ledger.replayed, collected), (ledger.settled, final)):
            with self.assertRaises(ledger.app.LocalError):
                step(state)
        with self.assertRaises(ledger.app.LocalError):
            ledger.settled(before)
        with self.assertRaises(ledger.app.LocalError):
            ledger.install_failure(proofs)
        self.call.assert_not_called()
        self.assertEqual(ledger._COUNTS["journals"], (3, 3, 6, 7))
        self.assertEqual(ledger._COUNTS["entries"], (8, 8, 14, 16))
        self.assertEqual(ledger._COUNTS["ops_movement_proofs"], (0, 2, 2, 2))
        self.assertEqual(ledger._COUNTS["ops_pending_payments"], (0, 2, 0, 0))
        self.assertEqual(ledger._COUNTS["registered"], (0, 0, 2, 2))
        self.assertEqual(ledger._COUNTS["applied"], (0, 0, 1, 2))
        self.assertEqual(ledger._COUNTS["ops_receipts"], (0, 0, 3, 4))
        for phase, step, state in ((2, ledger.collected, proofs), (3, ledger.settled, collected),
                                   (3, ledger.replayed, final)):
            for table in ledger._COUNTS:
                self.reject(step, state, evidence(phase, count=table))
            for index in range(6):
                for value in (False, None, 1, "t"):
                    self.reject(step, state, evidence(phase, bad=index, value=value))

    def test_wrong_run_and_malformed_output_fail_without_leaks(self):
        before = self.start()
        for data in (evidence(0, cluster="7654321098765432101"), b"private-data", b"[]",
                     b"private-data" * 500, evidence(0) * 2, evidence(0, base="z")):
            self.reject(ledger.unchanged, before, data)
        self.call.reset_mock()
        for key, value in (("quoteId", "/tmp"), ("quoteId", "x\n"), ("orderId", "O0"),
                           ("fillId", "F01"), ("quantity", 0.05), ("side", "SELL"), ("pair", "ETH/USDT")):
            with self.assertRaises(ledger.app.LocalError):
                ledger.before(ROOT, TOOLS, {**RECEIPT, key: value})
        with self.assertRaises(ledger.app.LocalError):
            ledger.before(ROOT, Path("pg19/bin"), RECEIPT)
        self.local.return_value = IDENTITY[:-2] + ("912", "1797000000")
        with self.assertRaises(ledger.app.LocalError):
            ledger.unchanged(before)
        self.call.assert_not_called()

    def test_failure_installation_cannot_be_assumed(self):
        before = self.start()
        self.call.side_effect = [evidence(0), b""]
        with self.assertRaises(ledger.app.LocalError):
            ledger.install_failure(before)


class LocalBinding(unittest.TestCase):
    def test_client_must_exist_and_be_executable_in_the_configured_bin(self):
        client = TOOLS / "psql"
        with patch.object(Path, "is_file", return_value=False), patch.object(ledger.os, "access") as access:
            with self.assertRaisesRegex(ledger.app.LocalError, "LPMM_TEST_PG_BIN 缺少 psql"):
                ledger._check_client(client)
            access.assert_not_called()
        with patch.object(Path, "is_file", return_value=True), patch.object(Path, "is_symlink", return_value=True), \
                patch.object(ledger.os, "access", return_value=False) as access:
            with self.assertRaisesRegex(ledger.app.LocalError, "psql 不可执行"):
                ledger._check_client(client)
            access.return_value = True
            ledger._check_client(client)
            access.assert_called_with(client, ledger.os.X_OK)
        with patch.object(Path, "is_file", side_effect=PermissionError("private-data")):
            with self.assertRaisesRegex(ledger.app.LocalError, "无法检查 LPMM_TEST_PG_BIN 中的 psql"):
                ledger._check_client(client)

    def test_guard_checks_the_disposable_cluster_before_psql(self):
        pid = "911\n/tmp/lpmm-demo-synthetic/data\n1797000000\n59871\n/tmp/lpmm-demo-synthetic\n\n0 1\nready   \n"
        kinds = [stat.S_IFDIR, stat.S_IFDIR, stat.S_IFSOCK, stat.S_IFREG]

        def check(text=pid, changed=None, unsafe=0, owner=501, path=ROOT, resolved=ROOT):
            info = [SimpleNamespace(st_mode=(changed if i == 2 and changed else kind) | 0o600 | unsafe,
                                    st_uid=owner, st_size=100, st_dev=10, st_ino=i + 40)
                    for i, kind in enumerate(kinds)]
            with patch.object(ledger.os, "geteuid", return_value=501), patch.object(Path, "resolve", return_value=resolved), \
                    patch.object(Path, "lstat", side_effect=info), patch.object(Path, "read_text", return_value=text):
                return ledger._local(path)

        self.assertEqual(check(), IDENTITY)
        for args in ({"path": Path("/tmp/unrelated")}, {"resolved": Path("/tmp/lpmm-demo-another0")},
                     {"owner": 999}, {"unsafe": 0o040}, {"changed": stat.S_IFLNK}, {"changed": stat.S_IFREG},
                     {"text": "private-data"}, {"text": pid.replace("59871", "5432")},
                     {"text": pid.replace("ready", "starting")}, {"text": pid.replace("\n\n", "\n127.0.0.1\n")}):
            with self.assertRaises(ledger.app.LocalError):
                check(**args)


if __name__ == "__main__":
    unittest.main()
