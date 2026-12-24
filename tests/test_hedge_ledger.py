"""Local proof shape and fail-closed cases. PostgreSQL execution is a separate rehearsal."""
from copy import deepcopy
import json
from pathlib import Path
import sqlite3
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import hedge_ledger as proof


CLUSTER = "1234567890123456789"
IDENTITY = "a" * 64
TRANSPORT = {
    "offset": ("auto", 2, 0, 0, 0),
    "remainder": ("auto", 4, 1, 1, 0),
    "sale": ("auto", 5, 2, 2, 0),
    "lost": ("lost", 1, 1, 2, 1),
    "partial": ("partial", 1, 1, 3, 1),
}


def stats(phase):
    mode, _, sends, reads, empty = TRANSPORT[phase]
    return dict(mode=mode, writeUs=1797145123000000+sends if sends else 0, writeHash="b"*64 if sends else "",
                sends=sends, writes=sends, lookups=reads, fillQueries=reads-empty, empty=empty,
                reconnects=empty, rebuilds=empty, open=mode == "partial", pending=mode == "partial")


def receipts(phase):
    out = []
    for i in range(1, TRANSPORT[phase][1]+1):
        buy = i in (1, 3)
        qty = "0.05" if i < 4 else "0.02"
        price = "70070" if buy else "69920.01"
        out.append(dict(clientOrderId=f"hedge-{i}", orderId=f"O{i}", fillId=f"F{i}", quoteId=f"Q{i}",
                        pair="BTC/USDT", side="BUY" if buy else "SELL", price=price, quantity=qty,
                        amount="3503.5" if buy else "3496" if i == 2 else "1398.4", usedQuantity=qty,
                        remainingQuantity="0.15" if i < 4 else "0.18", revision="2",
                        remainingLevels=[{"quantity": "0.01", "price": price}],
                        filledAt=f"2026-12-12T09:00:0{i}.321Z"))
    return out


def row():
    return [CLUSTER, IDENTITY] + [True] * len(proof._CHECKS)


class HedgeWitness(unittest.TestCase):
    def setUp(self):
        self.root = Path("/private/tmp/demo")
        self.tools = Path("/local/pg")
        self.files = self.enterContext(patch.object(proof.ledger, "_local", return_value=("local", "started")))
        self.psql = self.enterContext(patch.object(proof.ledger, "_psql", return_value=json.dumps(row()).encode()))

    def read(self, phase="offset", *, previous=None, orders=None, note=None):
        return proof.check(self.root, self.tools, phase, receipts(phase) if orders is None else orders,
                           stats(phase) if note is None else note, previous=previous,
                           rejection="Qrefused" if phase in ("lost", "partial") else None)

    def test_follow_one_cluster_with_no_raw_receipts(self):
        previous = None
        for phase in ("offset", "remainder", "sale"):
            previous = self.read(phase, previous=previous)
            run, sql = self.psql.call_args.args
            self.assertEqual(run.cluster, "" if phase == "offset" else CLUSTER)
            self.assertEqual(run.client, self.tools / "psql")
            self.assertFalse(self.psql.call_args.kwargs)
            self.assertNotIn(CLUSTER, repr(previous))
            for marker in ("2026-12-12", "Q1", "O1", "F1"):
                self.assertNotIn(marker, sql)
                self.assertNotIn(marker, repr(previous))
        for phase in ("lost", "partial"):
            self.read(phase)
            self.assertEqual(self.psql.call_args.args[0].cluster, "")

    def test_wrong_transition_origin_or_cumulative_receipt_rejected_without_query(self):
        first = self.read()
        altered = receipts("remainder")
        altered[1]["quoteId"] = "Qother"
        for phase, previous in (("offset", first), ("lost", first), ("partial", first), ("sale", first),
                                ("remainder", None), ("sale", None), ("unknown", None), ([], None),
                                ("remainder", object())):
            with self.subTest(phase=phase), self.assertRaises(proof.app.LocalError):
                proof.check(self.root, self.tools, phase, receipts("offset"), stats("offset"), previous=previous)
        with self.assertRaises(proof.app.LocalError):
            self.read("remainder", previous=first, orders=altered)
        with self.assertRaises(proof.app.LocalError):
            proof.check(self.root, Path("relative"), "offset", receipts("offset"), stats("offset"))
        self.files.return_value = ("different", "started")
        with self.assertRaises(proof.app.LocalError):
            self.read("remainder", previous=first)
        self.assertEqual(self.psql.call_count, 1)

    def test_receipt_structure_idempotency_and_price_are_not_guessed(self):
        original = receipts("offset")
        for key, value in [
            ("clientOrderId", "hedge-2"), ("orderId", "O2"), ("fillId", "F2"), ("quoteId", "Q2"),
            ("orderId", "O0"), ("fillId", "F0"), ("quoteId", "unsafe|'"), ("side", "SELL"),
            ("price", 70070), ("amount", "3503.50"), ("usedQuantity", "0.04"), ("quantity", "0.5"),
            ("pair", "BTC/USD"), ("revision", 2), ("unexpected", True), ("remainingQuantity", "0"),
            ("filledAt", "not a time"), ("remainingLevels", []), ("remainingLevels", [None]),
            ("remainingLevels", [{"price": "1e4", "quantity": "0.01"}]),
        ]:
            broken = deepcopy(original)
            broken[0][key] = value
            with self.subTest(key=key), self.assertRaises(proof.app.LocalError):
                self.read(orders=broken)
        del original[1]["orderId"]
        for invalid in (original, [], [None, None], {}, list(reversed(receipts("offset")))):
            with self.assertRaises(proof.app.LocalError):
                self.read(orders=invalid)
        self.psql.assert_not_called()

    def test_no_resubmit_or_extra_queries_even_if_the_totals_match(self):
        for phase in ("offset", "partial", "lost"):
            base = stats(phase)
            for key, value in base.items():
                for wrong in ([-1, 2**63, True, 0 if value else 1] if key == "writeUs" else
                              [not value, int(value)] if type(value) is bool else
                              [value+1, float(value), bool(value)] if type(value) is int else ["other"]):
                    with self.subTest(phase=phase, field=key), self.assertRaises(proof.app.LocalError):
                        self.read(phase, note={**base, key: wrong})
            for invalid in ([], {}, {**base, "extra": False}):
                with self.assertRaises(proof.app.LocalError):
                    self.read(phase, note=invalid)
        self.psql.assert_not_called()

    def test_structural_or_fact_failures_are_redacted(self):
        for invalid in [b"bad", b"\xff", None, b"[]", b"{}", json.dumps(row()+[True]).encode(),
                        json.dumps(["foreign"]+row()[1:]).encode(), json.dumps([CLUSTER, "broken"]+row()[2:]).encode()]:
            self.psql.return_value = invalid
            with self.assertRaises(proof.app.LocalError):
                self.read()
        for i, name in enumerate(proof._CHECKS, start=2):
            for flag in (None, False, 1, "private-marker"):
                bad = row()
                bad[i] = flag
                self.psql.return_value = json.dumps(bad).encode()
                with self.assertRaises(proof.app.LocalError) as caught:
                    self.read("partial")
                self.assertIn(name, str(caught.exception))
                for marker in ("private-marker", CLUSTER, "buyer", "hedge-1", "3503.5"):
                    self.assertNotIn(marker, str(caught.exception))

    def test_foreign_cluster_or_changed_immutable_seed_rejected(self):
        initial = self.read()
        for field, value in ((0, "9"*19), (1, "f"*64)):
            bad = row()
            bad[field] = value
            self.psql.return_value = json.dumps(bad).encode()
            with self.assertRaises(proof.app.LocalError):
                self.read("remainder", previous=initial)

    def test_counts_include_query_fill_links_and_the_unresolved_remainder(self):
        for phase in TRANSPORT:
            case = proof._CASES[phase]
            text = proof._counts(case)
            for table, count in (("trading_audit", 2*case.customers+int(case.mode != "auto")),
                                 ("hedge_probes", case.queries), ("hedge_reports", case.queries),
                                 ("pending_hedges", int(phase == "partial")), ("venue_fills", case.orders),
                                 ("external_fill_proofs", case.orders), ("customer_trades", case.customers)):
                self.assertIn(f"count(*)={count} FROM {table})", text)
            self.assertIn("NOT EXISTS(SELECT FROM external_proofs)", text)
            with self.assertRaises(proof.app.LocalError):
                proof._query(case, ["not-a-digest"] * case.customers)

    def test_actual_wire_is_bound_to_order_and_duplicate_rejection_is_bound_to_request(self):
        self.read("lost")
        _, sql = self.psql.call_args.args
        self.assertNotIn("Qrefused", sql)
        self.assertIn(proof.sha256(b"Qrefused").hexdigest(), sql)
        self.assertIn(proof.wire_values(stats("lost")), sql)
        for term in ("w.at_us<a.deadline_us", "w.digest=encode", "o.client_order_id,",
                     "t.reference,'UTF8'", "=s.refusal", ">=a.written_us",
                     # USD held at the stored ask, never the USDT amount.
                     "3503.5,3503.86,", "3496,3496.35,", "1398.4,1398.54,", "h.amount=c.held", "b.notional=c.held"):
            self.assertIn(term, sql)
        for wrong in [None, "", False, "id with spaces", "a"*65]:
            with self.assertRaises(proof.app.LocalError):
                proof.check(self.root, self.tools, "lost", receipts("lost"), stats("lost"), rejection=wrong)
        with self.assertRaises(proof.app.LocalError):
            proof.check(self.root, self.tools, "offset", receipts("offset"), stats("offset"), rejection="rq")
        self.psql.assert_called_once()

    def test_missing_or_out_of_order_wire_cut_rejected(self):
        case = proof._CASES["sale"]
        first, second = (1, 123, "a"*64), (2, 456, "b"*64)
        for bad in ((), (first,), (second, first), (first, first), (first, (2, 456, "invalid"))):
            with self.assertRaises(proof.app.LocalError):
                proof._query(case, ["c"*64]*5, bad)
        with self.assertRaises(proof.app.LocalError):
            proof.wire_values(stats("offset"))

    def test_lot_origin_uses_customer_index_even_after_a_venue_fill(self):
        # Execute the actual pair of join predicates in memory. The venue
        # fill at risk revision five must not hide the fifth customer order.
        query = proof._query(proof._CASES["sale"], ["a" * 64] * 5, ((1, 10, "c"*64), (2, 11, "d"*64)))
        joins = query.split(" FROM expected_hedges x ", 1)[1].split(" JOIN hedge_plans", 1)[0]
        keys = query.split("expected_hedges(", 1)[1].split(",side,", 1)[0]
        self.assertIn("SELECT 2,6,5,'SELL'", query)
        self.assertIn("(5,6,'SELL'", query)
        self.assertIn("(last_leg.detail->>'due_us')::bigint=first_leg.filled_us+8000000", query)
        db = sqlite3.connect(":memory:")
        try:
            rows = db.execute(f"""
                WITH client_legs(i,rev,filled_us) AS (VALUES (3,3,30),(4,4,40),(5,6,60)),
                expected_hedges({keys}) AS (VALUES (1,4,3),(2,6,5))
                SELECT first_leg.filled_us, last_leg.filled_us
                FROM expected_hedges x {joins} ORDER BY x.seq
            """).fetchall()
        finally:
            db.close()
        self.assertEqual(rows, [(30, 40), (60, 60)])

    def test_read_guard_and_witness_anchors(self):
        self.read("partial")
        run, sql = self.psql.call_args.args
        for name in ("order_receipts", "order_intents", "customer_trades", "obligations", "audit_events",
                     "hedge_plans", "hedge_dispatches", "hedge_dispatch_cuts", "hedge_probe_results",
                     "hedge_recovery_queue", "hedge_stock_debits", "venue_fills", "risk_legs",
                     "execution_acks", "hedge-stop", "NO_EVIDENCE", "UNCHANGED", "EXPIRED", "EXCEPT ALL"):
            self.assertIn(name, sql)
        self.assertNotRegex(sql.upper(), r"\b(INSERT|UPDATE|DELETE|TRUNCATE|CREATE|ALTER|COPY|CALL|DO)\b")
        with patch.object(proof.ledger, "_check_client"), patch.object(proof.app, "STOP", False), \
                patch.object(proof.app, "environment", return_value={}), \
                patch.object(proof.app, "run", return_value=b"ok") as execute:
            self.original_psql(run, sql)
        query = execute.call_args.kwargs["payload"].decode()
        self.assertIn("REPEATABLE READ READ ONLY", query)
        self.assertIn("pg_control_system()", query)
        self.assertIn("lpmm.demo", query)
        self.assertIn("verify_registered_payment", query)


HedgeWitness.original_psql = staticmethod(proof.ledger._psql)
