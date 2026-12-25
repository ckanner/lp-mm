"""Offline counterexamples for the six PG witness boundaries, no server or browser."""
from dataclasses import replace
import json
from pathlib import Path
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import recon_ledger as recon


CLUSTER = "1234567890123456789"
CUT_US = 1797091200000000  # 2026-12-13 midnight in Hong Kong
BINDING = "133cff378a180dc08aa1e100fe234c998148ba26396f84d85c6715b5be014ad1"
STEPS = (recon.before, recon.cut, recon.captured, recon.unproven, recon.corrected, recon.final)
# Independent of the production count generator. Each row fixes:
# authority/trade, cut and source, run and raw finding, notes/banks,
# HTTP events/attempts/request IDs, correction, explanation and all operations.
COUNTS = (
    [1, 1,  0, 0, 0, 0,  0, 0, 0, 0, 0,  0, 0,  0, 0, 0,  0, 0,  0, 0, 0,  1, 1],
    [1, 1,  1, 1, 1, 1,  0, 0, 0, 0, 0,  0, 0,  0, 0, 0,  0, 0,  0, 0, 0,  1, 1],
    [1, 1,  1, 1, 1, 1,  1, 1, 1, 1, 1,  0, 0,  0, 0, 0,  0, 0,  0, 0, 0,  1, 1],
    [1, 1,  1, 1, 1, 1,  1, 1, 1, 1, 1,  0, 0,  2, 1, 1,  0, 0,  0, 0, 0,  1, 1],
    [1, 1,  1, 1, 1, 1,  1, 1, 1, 1, 1,  0, 0,  2, 1, 1,  1, 1,  0, 0, 0,  1, 1],
    [1, 1,  1, 1, 1, 1,  1, 1, 1, 1, 0,  0, 0,  8, 4, 4,  1, 1,  1, 1, 1,  2, 2],
)


def record(step):
    # Periodic inventory observations can advance without a new financial entry.
    books = [CLUSTER, "a"*64, "c"*64, "e"*64, str(step)*64, "2"*64, "4"*64] + [True]*8
    identity = [9, CUT_US, "2026-12-13"] if step else [0, 0, ""]
    identity += [13 if step >= 2 else 0, BINDING if step >= 4 else ""]
    digests = [(str(i) if i <= step else "a")*64 for i in range(6)]
    return [books, identity, COUNTS[step].copy(), True, digests]


class ReconLedger(unittest.TestCase):
    def setUp(self):
        run = recon.ledger._Run(Path("/private-example"), Path("/example/psql"), ("files",), "5", "9", "Q7",
                                cluster=CLUSTER, original="a"*64, ledger="b"*64, phase="before")
        self.venue = recon.venue._State(run, 5, True, "e"*64, "d"*64, "2"*64, "4"*64)
        self.db = self.enterContext(patch.object(recon.ledger, "_psql"))

    def start(self, step):
        state = self.venue
        for i in range(step):
            self.db.return_value = json.dumps(record(i)).encode()
            state = STEPS[i](state)
        return state

    def reject(self, step, state, row):
        old = replace(state)
        self.db.return_value = row if isinstance(row, bytes) else json.dumps(row).encode()
        with self.assertRaises(recon.app.LocalError) as error:
            STEPS[step](state)
        self.assertNotIn("private-example", str(error.exception))
        self.assertEqual(old, state, "failure must not advance or rebind any stage")

    def test_correct_then_verify_keeps_the_original_difference_and_all_balances(self):
        original = replace(self.venue)
        state = self.start(1)
        self.assertNotIn("private-example", repr(state))
        for i in range(1, 6):
            self.db.return_value = json.dumps(record(i)).encode()
            self.assertIs(STEPS[i](state), state)
            self.assertEqual((state.cut_id, state.cut_us, state.day), (9, CUT_US, "2026-12-13"))
            self.assertEqual((state.batch, state.finding), ("B-13", "D-13-1") if i >= 2 else ("", ""))
            self.assertEqual(state.stage, i+1)
        self.assertEqual(original, self.venue)
        self.assertEqual(self.db.call_count, 6)
        for request in self.db.call_args_list:
            run, sql = request.args
            self.assertIs(run, self.venue.run)
            self.assertEqual(request.kwargs, {})
            self.assertNotIn("private-example", sql)
            self.assertNotIn("recon_material(", sql)
            self.assertNotRegex(sql.upper(), r"\b(UPDATE|ALTER|INSERT|DELETE|TRUNCATE|CREATE|DROP|COPY)\b")
            self.assertIn(recon.venue._query(4).strip().removesuffix(";"), sql)
            for part in ("FROM public.ops_commands WHERE action='EXTERNAL_REVIEW'", "FROM ops_commands)",
                         "FROM ops_receipts)", "c.material-'BankSnapshot'=", "pg_visible_in_snapshot",
                         "('RECON-05','BTC/USDT','BTC/USDT','TRADING','0.03')",
                         "\"Check\"='RECON-05' AND field='TRADING'",
                         "jsonb_build_object('clientRisk','-0.05','otherPrincipal','0.05')",
                         "s.xmin=c.tx", "b.tx<>c.tx", "'Value',CASE WHEN ord=12 THEN '2.03'",
                         "'Notional','3503.86','Held','3503.86'", '"Into":"USD","Rate":"1.0001","Source":"lpmm-fixture"',
                         "'USD','HOLD','3503.86'", "'USD','DAILY','3503.86'", "'USDT','UNPAID','3503.5'",
                         "'AVAILABLE','2.02'", '"Difference":"0.01"', '"Notes":[]', "s.no_banks",
                         "p.verifier='local-recon'", "x.actor<>p.verifier", "x.journal_id IS NULL",
                         "c.xmin=x.xmin", "c.fingerprint=", "r.receipt=jsonb_build_object",
                         "a.pos IN (1,3) THEN 'REJECTED'", "a.pos=5", "z.tx", "h.profile=u.profile",
                         "jsonb_array_length(h.profile->'Accounts')=2", "jsonb_array_length(h.profile->'Grants')=8"):
                self.assertIn(part, sql)
        with self.assertRaises(recon.app.LocalError):
            recon.final(state)
        self.assertEqual(self.db.call_count, 6)

    def test_complete_venue_and_ordered_transitions_are_prerequisites(self):
        for change in (dict(stage=4), dict(stage=5.0), dict(stock_fresh=False), dict(stock_fresh=1),
                       dict(run=None), dict(run=replace(self.venue.run, phase="start")),
                       dict(run=replace(self.venue.run, cluster="")), dict(run=replace(self.venue.run, original="")),
                       dict(dispatch=""), dict(proof="bad"), dict(observation=None), dict(booked=False)):
            with self.subTest(change=change), self.assertRaises(recon.app.LocalError):
                recon.before(replace(self.venue, **change))
        self.db.assert_not_called()
        for step in range(1, 6):
            state = self.start(step)
            before = self.db.call_count
            for other, call in enumerate(STEPS):
                if other != step:
                    with self.assertRaises(recon.app.LocalError):
                        call(state)
            with self.assertRaises(recon.app.LocalError):
                STEPS[step](replace(state, stage=float(step)))
            self.assertEqual(self.db.call_count, before)

    def test_every_count_is_required_exactly_even_before_the_first_proof(self):
        for step, counts in enumerate(COUNTS):
            state = self.start(step)
            for i, count in enumerate(counts):
                for replacement in (count+1, max(0, count-1) if count else -1, bool(count), str(count)):
                    with self.subTest(step=step, i=i, replacement=replacement):
                        row = record(step)
                        row[2][i] = replacement
                        self.reject(step, state, row)

    def test_changed_originals_repeated_proof_early_receipt_and_rewritten_refusal_fail(self):
        for step in range(1, 6):
            state = self.start(step)
            for i in range(6):
                with self.subTest(step=step, digest=i):
                    row = record(step)
                    row[4][i] = state.digests[i] if i == step else "f"*64
                    self.reject(step, state, row)
            for i in range(15):
                if i == 4:
                    continue  # A new valid inventory observation is permitted.
                with self.subTest(step=step, original=i):
                    row = record(step)
                    row[0][i] = "9"*19 if not i else "9"*64 if i < 7 else 1
                    self.reject(step, state, row)

    def test_invalid_shape_scheduler_stale_stock_and_rollback_never_pass(self):
        for bad in (b"private-example", b"{}", b"null", b"[]", b"\xff", record(0)[:-1]):
            self.reject(0, self.venue, bad)
        for group in (0, 1, 2, 4):
            for value in (None, [], record(0)[group][:-1]):
                row = record(0)
                row[group] = value
                self.reject(0, self.venue, row)
        for group, index, value in ((0, 2, "b"*64), (0, 4, None), (0, 7, False), (0, 10, None),
                                    (0, 14, False), (4, 0, ""), (4, 5, "X"*64)):
            row = record(0)
            row[group][index] = value
            self.reject(0, self.venue, row)
        for invalid in (None, 1, False):
            row = record(0)
            row[3] = invalid
            self.reject(0, self.venue, row)
        state = self.start(4)
        self.db.side_effect = recon.app.LocalError("isolated")
        with self.assertRaisesRegex(recon.app.LocalError, "isolated"):
            recon.corrected(state)
        self.assertEqual(state.stage, 4)

    def test_a_rate_that_agrees_with_itself_must_still_be_the_expected_one(self):
        state = self.start(1)
        with self.assertRaises(recon.app.LocalError):
            recon.check_rate(state)
        state = self.start(2)
        self.db.reset_mock()
        good, wrong = record(1), record(1)
        wrong[2][5] = 0
        good, wrong = (json.dumps(x).encode() for x in (good, wrong))
        self.db.side_effect = [good, wrong, wrong, wrong]
        recon.check_rate(state)
        for request, (field, value) in zip(self.db.call_args_list, recon._RATES, strict=True):
            sql = request.args[1]
            text = json.dumps(value)
            self.assertIn(f"jsonb_set(b.evidence->'FX','{{{field}}}','{text}'::jsonb) AS fx", sql)
            self.assertIn(f"jsonb_set(c.material,'{{Trades,0,charge,FX,{field}}}','{text}'::jsonb)-'BankSnapshot'=", sql)
        self.assertEqual([v for _, v in recon._RATES], ["lpmm-fixture", "another-source", "1.0002", 1])
        other = record(1)
        other[2][5], other[2][4] = 0, 0
        for i, row in ((0, wrong), (1, good), (2, good), (3, good), (1, json.dumps(other).encode()), (0, b"[]"), (0, b"private")):
            self.db.side_effect = [good, wrong, wrong, wrong][:i] + [row]
            with self.subTest(i=i, row=row), self.assertRaises(recon.app.LocalError):
                recon.check_rate(state)

    def test_day_boundary_batch_and_line_binding_fail_closed(self):
        self.assertEqual(recon._binding("D-13-1"), BINDING)
        for step, index, value in (
                (0, 0, 1), (0, 1, False), (0, 2, "2026-12-13"), (0, 3, True), (0, 4, None),
                (1, 0, 0), (1, 0, "9"), (1, 1, CUT_US-1), (1, 1, 10**16), (1, 2, "2026-12-12"),
                (1, 3, 13), (2, 0, 8), (2, 1, CUT_US+1), (2, 3, 0), (2, 3, 2**63-1),
                (3, 3, 10), (3, 4, BINDING), (4, 4, ""), (4, 4, recon._binding("D-12-1")),
                (5, 3, 9), (5, 4, "0"*64)):
            with self.subTest(step=step, index=index, value=value):
                state = self.start(step)
                row = record(step)
                row[1][index] = value
                self.reject(step, state, row)
        state = self.start(1)
        row = record(1)
        row[1][1:3] = [CUT_US-1, "2026-12-12"]
        self.db.return_value = json.dumps(row).encode()
        self.assertEqual(recon.cut(state).day, "2026-12-12")
