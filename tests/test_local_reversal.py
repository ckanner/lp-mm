"""One payment, independent PG and signing channels, no target chosen by the page."""
from hashlib import sha256
import io
from pathlib import Path
import sys
from types import SimpleNamespace
import unittest
from unittest.mock import call, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import local_reversal as source
import local_venue
import rehearse_reversal as client
from local_statement import compact

PAID = 1_800_000_000_100
NOW = PAID + 1000
BOUND = dict(OperationID="aaaaaaaa-aaaa-4aaa-baaa-aaaaaaaaaaaa", JournalID="J-CASH-19", Version="1", PostedMS=PAID+110)
RAW = compact(BOUND).encode("ascii")
BINDING = b"BOUND " + sha256(RAW).hexdigest().encode("ascii")
DENY = b"DENIED"
STEPS = ([DENY]*6 + [b"RECORDED", b"REPLAY", DENY, DENY, b"BOUND "+RAW, DENY]
         + [DENY]*6 + [b"AUTHORIZED", b"REPLAY", DENY])
COMMANDS = b"PAYMENT\nBIND\nAPPROVE\n"


class ReversalSource(unittest.TestCase):
    def test_strict_registration_id_version_and_ordered_business_day(self):
        def read(raw, paid=PAID, issued=NOW, now=NOW):
            return source.target(b"BOUND "+raw, paid, issued, now)

        self.assertEqual(read(RAW), BOUND)
        self.assertEqual(source.notification(BOUND), BINDING)
        for key, values in (("OperationID", ("", None, BOUND["OperationID"].upper(), "wrong", "1"*36)),
                            ("JournalID", ("J-CASH-019", "J-CASH-0", "J-CASH-9223372036854775808", "F-19", None)),
                            ("Version", (1, True, False, None, "2", "01")),
                            ("PostedMS", (True, None, -1, PAID-1, NOW+1, float(BOUND["PostedMS"])))):
            for change in values:
                with self.subTest(key=key, value=change), self.assertRaises(ValueError):
                    read(compact({**BOUND, key: change}).encode("ascii"))
            with self.assertRaises(ValueError):
                read(compact({k: v for k, v in BOUND.items() if k != key}).encode("ascii"))
        for bad in (RAW[:-1], RAW+b" ", RAW.replace(b'"Version":"1"', b'"Version":"1","Version":"1"'),
                    compact(dict(reversed(BOUND.items()))).encode("ascii"), compact(dict(BOUND, extra="")).encode("ascii")):
            with self.assertRaises(ValueError):
                read(bad)
        for issued, now in ((NOW, NOW-1), (NOW, NOW + 86_400_000), (PAID+109, NOW)):
            with self.assertRaises(ValueError):
                read(RAW, issued=issued, now=now)

    def simulate(self, responses, control=COMMANDS, *, stop_after=None):
        issuer = source.Issuer(None, bytes(32))
        signals = io.BytesIO()
        with patch.object(issuer, "exchange", side_effect=responses) as exchange, \
                patch.object(source, "now_us", side_effect=[PAID*1000, NOW*1000]), \
                patch.object(local_venue, "now_us", return_value=NOW*1000):
            if stop_after is not None:
                with self.assertRaises(ValueError):
                    issuer.steps(io.BytesIO(control), signals)
                self.assertEqual(exchange.call_count, stop_after)
                self.assertNotIn(b"AUTHORIZED", signals.getvalue())
            else:
                issuer.steps(io.BytesIO(control), signals)
                self.assertEqual(exchange.call_count, 21)
                self.assertEqual(issuer.sequence, 21)
                self.assertEqual(signals.getvalue(), f"RECORDED {PAID}\n".encode("ascii")+BINDING+b"\nAUTHORIZED\n")
                self.assertNotIn(BOUND["JournalID"].encode("ascii"), signals.getvalue())

    def test_first_unexpected_reply_stops_even_on_replay(self):
        self.simulate(STEPS)
        for i in range(len(STEPS)):
            self.simulate(STEPS[:i]+[b"BAD"]+STEPS[i+1:], stop_after=i+1)

    def test_no_target_or_amount_from_coordinator(self):
        for inputs, attempts in ((b"BIND\n", 0), (b"PAYMENT 3503.5\n", 0), (b"PAYMENT\nAPPROVE\n", 9),
                                 (b"PAYMENT\nBIND J-CASH-19\n", 9), (b"PAYMENT\nBIND\nBIND\n", 12)):
            self.simulate(STEPS, inputs, stop_after=attempts)


class ReversalReview(unittest.TestCase):
    def test_database_capture_precedes_approval_and_receipt_comparison(self):
        state = SimpleNamespace(at_ms=PAID, target=BOUND)
        good = [f"RECORDED {PAID}".encode("ascii"), BINDING, b"AUTHORIZED"]
        expected = [call.recorded(state), call.registered(state), call.authorized(state)]
        commands = [call(None, line+b"\n") for line in COMMANDS.splitlines()]
        for i, bad in ((0, b"RECORDED 1800000000101"), (1, b"BOUND "+RAW), (1, b"BOUND "+b"0"*64),
                       (1, source.notification({**BOUND, "PostedMS": PAID+109})),
                       (1, source.notification({**BOUND, "JournalID": "J-CASH-20"})),
                       (2, b"REPLAY"), (3, None)):
            with patch.object(client.trial, "command") as command, patch.object(client, "proof") as witness, \
                    patch.object(client.trial, "receive", side_effect=good[:i]+[bad]):
                if bad is None:
                    client.record(None, state)
                    client.approve(None, state)
                else:
                    with self.assertRaises(client.LocalError):
                        client.record(None, state)
                        client.approve(None, state)
                self.assertEqual(witness.mock_calls, expected[:(1, 2, 2, 3)[i]])
                self.assertEqual(command.call_args_list, commands[:i+1])

    def test_exact_reversal_only_and_redacted_diagnostic(self):
        good = ("passed · 未核销收款与独立冲正 · 注销、清理与跨站检查 · 100 ms\n"
                "LPMM_MATERIALS_REVERSAL_OK\n联调 passed\n").encode()
        trial = client.trial
        trial.check_browser(0, good, "reversal")
        for code, report, phase in ((0, good, "recon"), (1, good, "reversal"), (0, good+b"extra", "reversal"),
                                    (0, good.replace(b"REVERSAL", b"VENUE"), "reversal")):
            with self.assertRaises(client.LocalError):
                trial.check_browser(code, report, phase)
        with self.assertRaises(client.LocalError) as caught:
            trial.check_browser(1, b"unexpected content reversal.spec.ts:741:8", "reversal")
        self.assertEqual(str(caught.exception), "业务页面复验未通过 reversal.spec.ts:741:8")
