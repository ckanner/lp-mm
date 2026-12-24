"""No PG, network or service. Real SQL and physical writes have separate witnesses."""
import json
from pathlib import Path
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import venue_ledger as venue


CLUSTER = "1234567890123456789"
STEPS = (None, venue.pending, venue.verified, venue.final, venue.observed)


def record(step, fresh=True):
    return [CLUSTER, "a"*64, ("b" if step < 3 else "c")*64, ("d" if step == 0 else "e")*64,
            ("f" if step < 4 else "0")*64, ("1" if step < 2 else "2")*64,
            ("3" if step < 3 else "4")*64, fresh] + [True]*7


def encoded(row):
    return json.dumps(row).encode()


class VenueLedger(unittest.TestCase):
    def setUp(self):
        self.root, self.tools = Path("/temporary"), Path("/local")
        self.receipt = dict(clientOrderId="demo-only")
        self.run = venue.ledger._Run(self.root, self.tools / "psql", ("local",), "5", "9", "Q7",
                                     cluster=CLUSTER, original="a"*64, ledger="b"*64, phase="before")
        self.bind = self.enterContext(patch.object(venue.ledger, "before", return_value=self.run))
        self.db = self.enterContext(patch.object(venue.ledger, "_psql"))

    def start(self, step=1):
        self.db.return_value = encoded(record(0))
        state = venue.before(self.root, self.tools, self.receipt)
        for index in range(1, step):
            self.db.return_value = encoded(record(index))
            STEPS[index](state)
        return state

    def test_same_cluster_and_customer_all_the_way_to_post_review_stock(self):
        state = self.start()
        self.bind.assert_called_once_with(self.root, self.tools, self.receipt)
        self.assertNotIn(str(self.root), repr(state))
        for step in range(1, 5):
            fresh = step != 3
            self.db.return_value = encoded(record(step, fresh))
            self.assertIs(STEPS[step](state), state)
            self.assertIs(state.stock_fresh, fresh)
        self.assertEqual(self.db.call_count, 5)
        for step, request in enumerate(self.db.call_args_list):
            run, sql = request.args
            self.assertIs(run, self.run)
            self.assertEqual(request.kwargs, {})
            self.assertNotIn(str(self.root), sql)
            self.assertIn(":'trade'", sql)
            self.assertIn(":'fill'", sql)
            self.assertIn(":'quote'", sql)
            self.assertIn("h.held=n.pending*p.limit_price", sql)
            self.assertIn("h.held+h.spent=3500", sql)
            self.assertIn("h.amount=3503.86", sql)
            self.assertIn("ledger_accounts", sql)
            self.assertEqual("r.channel='MANUAL'" in sql, step >= 3)
            self.assertIn(f"count(*)={int(step >= 1)} FROM venue_orders", sql)
            self.assertIn(f"count(*)={int(step >= 2)} FROM external_proofs", sql)
            self.assertIn(f"count(*)={int(step >= 3)} FROM venue_fills", sql)
            self.assertIn(f"count(*)={3+int(step >= 3)} FROM journals", sql)

    def test_order_and_first_stage_authority_are_mandatory(self):
        self.bind.side_effect = venue.app.LocalError("isolated")
        with self.assertRaises(venue.app.LocalError):
            self.start()
        self.db.assert_not_called()
        self.bind.side_effect = None
        state = self.start()
        for skipped in (venue.verified, venue.final, venue.observed):
            with self.assertRaises(venue.app.LocalError):
                skipped(state)
        self.assertEqual(self.db.call_count, 1)
        self.db.return_value = encoded(record(1))
        venue.pending(state)
        with self.assertRaises(venue.app.LocalError):
            venue.pending(state)
        self.assertEqual(self.db.call_count, 2)

    def test_malformed_cluster_stages_and_failed_checks_are_not_evidence(self):
        state = self.start()
        for value in (b"private", b"null", b"{}", b"[]", encoded(record(1)[:-1])):
            self.db.return_value = value
            with self.assertRaises(venue.app.LocalError) as error:
                venue.pending(state)
            self.assertNotIn("private", str(error.exception))
        for index in range(15):
            values = ("private",) if index < 8 else (False, 1, None)
            for bad in values:
                with self.subTest(index=index, bad=bad):
                    candidate = record(1)
                    candidate[index] = bad
                    self.db.return_value = encoded(candidate)
                    with self.assertRaises(venue.app.LocalError) as error:
                        venue.pending(state)
                    self.assertNotIn("private", str(error.exception))
                    self.assertEqual(state.stage, 1)

    def test_resend_early_booking_lost_proof_and_double_booking_on_refresh_fail(self):
        for step, index, replacement in (
                (1, 0, "9"*19), (1, 1, "9"*64), (1, 2, "9"*64),  # original
                (2, 2, "9"*64), (2, 3, "9"*64), (2, 5, "1"*64),  # import
                (3, 2, "b"*64), (3, 3, "9"*64), (3, 4, "9"*64), (3, 5, "9"*64),  # book
                (4, 4, "f"*64), (4, 5, "9"*64), (4, 6, "9"*64), (4, 7, False)):  # refresh
            state = self.start(step)
            row = record(step)
            row[index] = replacement
            self.db.return_value = encoded(row)
            with self.subTest(step=step, index=index), self.assertRaises(venue.app.LocalError):
                STEPS[step](state)
            self.assertEqual(state.stage, step)
