"""Offline counterexamples for the private payment and reversal PG witness."""
from dataclasses import replace
import json
from pathlib import Path
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import reversal_ledger as rev


CLUSTER = "1234567890123456789"
AT = 1797091200123
OP = "b225d850-1929-49fe-876f-2f617c3afe1c"
TARGET = dict(OperationID=OP, JournalID="J-CASH-19", Version="1", PostedMS=AT+432)
STEPS = (rev.before, rev.recorded, rev.registered, rev.authorized, rev.final)

# Independent expected cardinalities. Keep each original receipt and all
# material, deny the first unproven claim, then deny a wrong correction.
# The preview, two denials and the final replay have no command or receipt.
COUNTS = (
    [3, 8, 4,  0, 0, 0, 0, 0, 0,  0, 0, 0, 0,  0, 0, 0, 0,  0, 0, 0, 0, 0, 0, 0,  0, 0, 0,  0, 0, 0, 0, 0],
    [3, 8, 4,  1, 1, 2, 1, 1, 1,  0, 0, 0, 0,  0, 0, 0, 0,  0, 0, 0, 0, 0, 0, 1,  0, 0, 0,  0, 0, 0, 0, 0],
    [4,10, 5,  1, 1, 2, 1, 0, 1,  1, 6, 3, 3,  1, 1, 1, 1,  1, 1, 1, 1, 1, 2, 1,  0, 0, 0,  0, 0, 0, 0, 0],
    [4,10, 5,  1, 1, 2, 2, 0, 1,  1, 6, 3, 3,  1, 1, 1, 1,  1, 1, 1, 1, 1, 2, 1,  1, 1, 1,  0, 0, 0, 0, 0],
    [5,12, 6,  1, 1, 2, 2, 0, 1,  1,12, 6, 6,  2, 2, 2, 2,  1, 1, 1, 1, 1, 2, 1,  1, 1, 1,  1, 1, 1, 1, 1],
)


def record(step):
    ids = [AT if step else 0]
    ids.extend([OP, 19, AT+432] if step >= 2 else ["", 0, 0])
    ids.append(31 if step == 4 else 0)
    books = "bbccd"[step]*64
    balances = "eeffe"[step]*64
    digests = [(str(i) if i <= step else "a")*64 for i in range(5)]
    return [CLUSTER, COUNTS[step].copy(), [True]*6, ids, "a"*64, books, balances, digests]


class ReversalLedger(unittest.TestCase):
    def setUp(self):
        self.root, self.tools = Path("/private-example"), Path("/example")
        self.receipt = {"clientOrderId": "demo-only"}
        self.run = rev.ledger._Run(self.root, self.tools / "psql", ("files",), "5", "9", "Q7",
                                   cluster=CLUSTER, original="a"*64, ledger="b"*64, phase="before")
        self.bind = self.enterContext(patch.object(rev.ledger, "before", return_value=self.run))
        self.db = self.enterContext(patch.object(rev.ledger, "_psql"))

    def invoke(self, step, state, row):
        self.db.return_value = row if type(row) is bytes else json.dumps(row).encode()
        if step == 0:
            return rev.before(self.root, self.tools, self.receipt)
        return STEPS[step](state)

    def start(self, step):
        state = None
        for i in range(step):
            state = self.invoke(i, state, record(i))
        return state

    def reject(self, step, state, row):
        old = replace(state) if state else None
        with self.assertRaises(rev.app.LocalError) as error:
            self.invoke(step, state, row)
        self.assertNotIn("private-example", str(error.exception))
        self.assertEqual(old, state, "failure must not advance or rebind the original receipt")

    def test_five_private_reads_only_two_posts_and_the_exact_bound_target(self):
        state = self.start(1)
        self.bind.assert_called_once_with(self.root, self.tools, self.receipt)
        self.assertEqual((state.at_ms, state.target, state.version), (0, {}, ""))
        self.assertNotIn("private-example", repr(state))
        opening = state.opening
        for i in range(1, 5):
            self.assertIs(self.invoke(i, state, record(i)), state)
            self.assertEqual(state.stage, i+1)
            self.assertEqual(state.at_ms, AT)
            self.assertEqual(state.target, TARGET if i >= 2 else {})
            self.assertEqual(state.reversal_id, "J-CASH-31" if i == 4 else "")
            self.assertEqual(state.balances == opening, i in (1, 4))
            self.assertEqual(state.books == self.run.ledger, i < 2)
            self.assertNotIn(OP, repr(state))
        state.target.clear()
        self.assertEqual(state.target, TARGET)
        self.assertEqual(self.db.call_count, 5)
        for request in self.db.call_args_list:
            run, sql = request.args
            self.assertIs(run, self.run)
            self.assertEqual(request.kwargs, {})
            for private in ("private-example", OP, "password_hash", "access_sessions", "encrypted_factor"):
                self.assertNotIn(private, sql)
            self.assertNotRegex(sql.upper(), r"\b(UPDATE|ALTER|INSERT|DELETE|TRUNCATE|CREATE|DROP|COPY)\b")
            for fact in ("false AS closed", ":'trade'", ":'fill'", ":'quote'", "o.released=s.closed",
                         "d.consumed=h.amount", "h.amount=3503.86", "u.used=CASE WHEN s.closed THEN 0 ELSE h.amount",
                         "h.profile @>", "p.verifier='local-payment'", "p.verifier='local-correction'",
                         "p.occurred_us%1000=0", "p.body=jsonb_build_object", "c.source=jsonb_build_object",
                         "m.source_kind='MOVEMENT'", "a.source_kind='LEGACY'", "c.receipt=jsonb_build_object",
                         "a.pos IN (5,7) THEN 'REJECTED'", "a.pos IN (3,9)", "a.pos=11", "p.xmin=o.xmin",
                         "j.reverses_journal_id=g.journal_id", "c.fingerprint=encode(sha256", "n.xmin=c.tx",
                         "USING(entity_id,line_no,line_count,account_key,currency,amount)", "n.side<>o.side",
                         "NOT EXISTS(SELECT FROM settlement_actions)", "NOT EXISTS(SELECT FROM venue_orders)"):
                self.assertIn(fact, sql)

    def test_customer_and_stage_guards_precede_every_query(self):
        self.bind.side_effect = rev.app.LocalError("isolated")
        with self.assertRaises(rev.app.LocalError):
            self.start(1)
        self.db.assert_not_called()
        self.bind.side_effect = None
        for step in range(1, 6):
            state = self.start(step)
            calls = self.db.call_count
            for other in range(1, 5):
                if other != step:
                    with self.assertRaises(rev.app.LocalError):
                        STEPS[other](state)
            if step < 5:
                with self.assertRaises(rev.app.LocalError):
                    STEPS[step](replace(state, stage=float(step)))
            self.assertEqual(self.db.call_count, calls)
        state = self.start(3)
        self.db.side_effect = rev.app.LocalError("isolated")
        with self.assertRaisesRegex(rev.app.LocalError, "isolated"):
            rev.authorized(state)
        self.assertEqual(state.stage, 3)

    def test_exact_counts_include_both_proof_roles_and_every_http_attempt(self):
        for step, counts in enumerate(COUNTS):
            state = self.start(step)
            for i, count in enumerate(counts):
                for value in (count+1, count-1, bool(count), str(count)):
                    with self.subTest(step=step, i=i, value=value):
                        row = record(step)
                        row[1][i] = value
                        self.reject(step, state, row)

    def test_private_malformed_records_and_non_boolean_checks_fail(self):
        for bad in (b"private-example", b"null", b"{}", b"[]", b"\xff", record(0)[:-1]):
            self.reject(0, None, bad)
        for i in (1, 2, 3, 7):
            for invalid in (None, {}, record(0)[i][:-1]):
                row = record(0)
                row[i] = invalid
                self.reject(0, None, row)
        for i in range(6):
            for value in (False, None, 1):
                row = record(0)
                row[2][i] = value
                self.reject(0, None, row)
        for i, value in ((0, "0"*19), (4, "9"*64), (5, None), (6, "g"*64)):
            row = record(0)
            row[i] = value
            self.reject(0, None, row)
        row = record(0)
        row[7][4] = "private-example"
        self.reject(0, None, row)

    def test_rewritten_proof_registration_or_ledger_is_not_a_reversal(self):
        for step in range(1, 5):
            state = self.start(step)
            for i in range(5):
                row = record(step)
                row[7][i] = state.digests[i] if i == step else "f"*64
                with self.subTest(step=step, digest=i):
                    self.reject(step, state, row)
        for step, i, value in ((0, 5, "c"), (1, 5, "c"), (1, 6, "f"), (2, 5, "b"), (2, 6, "e"),
                               (3, 5, "d"), (3, 6, "a"), (4, 5, "c"), (4, 5, "b"), (4, 6, "f"), (4, 6, "a")):
            state, row = self.start(step), record(step)
            row[i] = value*64
            with self.subTest(step=step, i=i, value=value):
                self.reject(step, state, row)

    def test_dynamic_target_cannot_move_between_import_registration_and_replay(self):
        for step, index, value in (
                (0, 0, True), (0, 0, AT), (0, 1, OP), (0, 2, 19), (0, 3, AT), (0, 4, 31),
                (1, 0, 0), (1, 0, AT*1000), (1, 0, str(AT)), (1, 2, 19),
                (2, 0, AT+1), (2, 1, OP.upper()), (2, 1, OP.replace("49fe", "39fe")), (2, 1, None),
                (2, 2, 0), (2, 2, 2**63-1), (2, 3, AT-1), (2, 3, AT+86_400_000), (2, 4, 31),
                (3, 1, OP.replace("b2", "a2")), (3, 2, 5), (3, 3, AT), (3, 4, 31),
                (4, 0, AT-1), (4, 2, 20), (4, 4, 19), (4, 4, -1), (4, 4, 0), (4, 4, "31")):
            with self.subTest(step=step, index=index, value=value):
                state, row = self.start(step), record(step)
                row[3][index] = value
                self.reject(step, state, row)

    def test_hong_kong_midnight_is_the_boundary_even_one_millisecond_apart(self):
        # Exactly 16:00 UTC changes the HK business day. Crossing 00:00 UTC
        # eight hours later must still allow a same-business-day posting.
        for midnight, accepted in ((1797091200000, False), (1797120000000, True)):
            state, source = self.start(1), record(1)
            source[3][0] = midnight-1
            self.invoke(1, state, source)
            row = record(2)
            row[3] = [midnight-1, OP, 213, midnight, 0]
            if not accepted:
                self.reject(2, state, row)
                continue
            self.invoke(2, state, row)
            self.assertEqual(state.target, dict(OperationID=OP, JournalID="J-CASH-213",
                                                Version="1", PostedMS=midnight))
