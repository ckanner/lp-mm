"""Independent wire and stage witnesses for the original-ID rehearsal."""
import io
from pathlib import Path
import sys
import unittest
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import local_venue as source
import rehearse_venue as client
from local_statement import compact

START = dict(ClientOrderID="demo-only", OrderID="O19", FillID="F4", FilledUS=1_000_000,
             ExternalID="H-72", ClientID="H-fdc53ef863c3cbfe1fb29b7721baae3b1c",
             Venue="alpha", Account="demo", Pair="BTC/USDT", Side="BUY", Quantity="0.05",
             Limit="70000", Version=1, State="SENDING", Pending="0.05", ClaimedUS=1_100_000,
             WriteUS=1_101_100, EmptyUS=1_107_100,
             Stats=dict(Sends=1, Writes=1, Lookups=1, Cancels=0, FillQueries=0, Depths=0))
FOUND = dict(Sending=START, Proof="verified-partial", Remote="sim-39-1", Status="PARTIAL",
             Filled="0.02", AtUS=1_103_100, TradeID="sim-39-1-1", Quantity="0.02", Price="70000",
             Fee="0", FeeAsset="USDT", TradeUS=1_103_100, LookupUS=1_108_100, FillsUS=1_109_100,
             Stats=dict(Sends=1, Writes=1, Lookups=2, Cancels=0, FillQueries=1, Depths=0))


def reply(doc, prefix):
    return prefix + compact(doc).encode("ascii")


def altered(doc):
    for name, value in doc.items():
        for change in (None, True, "1", -1, 2**63, 1.5, "wrong"):
            yield {**doc, name: change}
        yield {key: item for key, item in doc.items() if key != name}
        if isinstance(value, dict):
            for change in altered(value):
                yield {**doc, name: change}
    yield {**doc, "unknown": 0}
    yield dict(reversed(doc.items()))


class VenueSource(unittest.TestCase):
    def test_empty_and_partial_are_distinct_ordered_observations(self):
        for doc, prefix, read, extra in [
                (START, b"SENDING ", source.sending, 1050), (FOUND, b"FOUND ", source.found, START)]:
            raw = reply(doc, prefix)
            self.assertEqual(read(raw, extra, 1_110_000), doc)
            for bad in (b"DENIED", raw + b" ", raw.replace(b'"Writes":1', b'"Writes":1,"Writes":1'),
                        raw.replace(b'"Writes":1', b'"Writes":1.0'), raw.replace(b"USDT", b"usdt"),
                        raw.replace(b'"Writes":1', b'"Writes":NaN'), raw.replace(b"0.02", b"0.0200")
                        if doc is FOUND else raw.replace(b"0.05", b"0.050")):
                with self.assertRaises(ValueError):
                    read(bad, extra, 1_110_000)
            for changed in altered(doc):
                with self.assertRaises(ValueError):
                    read(reply(changed, prefix), extra, 1_110_000)

    def test_numeric_ids_and_real_clock_bound_the_simulated_sequence(self):
        self.assertEqual(source.identifier("H-", "H-9223372036854775807"), "H-9223372036854775807")
        for value in ("H-0", "H-1 ", "H-01", "H-9223372036854775808", "H-１", "F3"):
            with self.assertRaises(ValueError):
                source.identifier("H-", value)
        for stamp, now in ((999, 1_110_000), (1101, 1_110_000), (1050, 1_107_099), (1050, 241_000_000)):
            with self.assertRaises(ValueError):
                source.sending(reply(START, b"SENDING "), stamp, now)
        for k, instant in (("FilledUS", 1_100_001), ("ClaimedUS", 1_102_000),
                           ("EmptyUS", 1_107_101), ("WriteUS", 1_101_101)):
            with self.assertRaises(ValueError):
                source.sending(reply({**START, k: instant}, b"SENDING "), 1050, 1_110_000)
        with self.assertRaises(ValueError):
            source.found(reply(FOUND, b"FOUND "), START, 1_109_099)

    def test_only_exact_responses_progress_and_a_wrong_fill_cannot_get_signed(self):
        deny = b"DENIED"
        sequence = [deny]*5 + [reply(START, b"SENDING "), deny, deny, deny,
                              reply(FOUND, b"FOUND ")] + [deny]*5 + [
                                  b"VERIFIED", deny, deny, b"CHECKED", deny]
        for bad_at in [None] + list(range(len(sequence))):
            peer = source.Issuer(None, bytes(32))
            output = io.BytesIO()
            responses = sequence.copy()
            if bad_at is not None:
                responses[bad_at] = b"UNEXPECTED"
            commands = io.BytesIO(b"DISPATCH\nVERIFY\nCHECK\n")
            with patch.object(peer, "exchange", side_effect=responses) as send, \
                    patch.object(source, "now_us", side_effect=[1_050_000]*4 + [1_110_000]*30):
                if bad_at is not None:
                    with self.assertRaises(ValueError):
                        peer.steps(commands, output)
                    self.assertEqual(send.call_count, bad_at+1)
                    continue
                peer.steps(commands, output)
                self.assertEqual(output.getvalue(), b"SENDING O19 F4 H-72\nVERIFY_OK\nCHECK_OK\n")
                self.assertEqual(len(sequence), send.call_count)
                self.assertLess(send.call_count, 40)
                self.assertEqual(peer.sequence, 16)
                self.assertEqual(peer.observed, FOUND)

    def test_child_synchronization_only_accepts_expected_actions(self):
        for cmd in (b"END\n", b"DISPATCH", b"VERIFY\n", b"DISPATCH\nCHECK\n",
                    b"DISPATCH\nVERIFY\nVERIFY\n"):
            peer = source.Issuer(None, bytes(32))
            peer.original = START
            with patch.object(peer, "dispatch"), patch.object(peer, "verify"), \
                    patch.object(peer, "confirm") as check, self.assertRaises(ValueError):
                peer.steps(io.BytesIO(cmd), io.BytesIO())
            check.assert_not_called()


class VenueLauncher(unittest.TestCase):
    def test_original_order_and_fill_are_both_required(self):
        with patch.object(client.trial, "command") as cmd, patch.object(client.trial, "receive") as receive:
            receipt = dict(orderId="O19", fillId="F4")
            good = b"SENDING O19 F4 H-72"
            receive.return_value = good
            self.assertEqual(client.dispatch(None, receipt), "H-72")
            cmd.assert_called_once_with(None, b"DISPATCH\n")
            for line in (b"DENIED", good+b" ", good.replace(b"F4", b"F5"), good.replace(b"O19", b"O1"),
                         good+b"1"*18, good.replace(b"H-72", b"H-0"), good.replace(b"H-72", b"H-9223372036854775808")):
                receive.return_value = line
                with self.assertRaises(client.LocalError):
                    client.dispatch(None, receipt)
            receive.return_value = b"CHECK_OK"
            with self.assertRaises(client.LocalError):
                client.signal_source(None, "VERIFY")
            with self.assertRaises(client.LocalError):
                client.signal_source(None, "DISPATCH")
            client.signal_source(None, "CHECK")

    def test_no_cross_session_browser_or_stage_alias(self):
        header = "passed · 原号外单查证与部分成交 · 注销、清理与跨站检查 · 20 ms"
        result = (header + "\nLPMM_MATERIALS_VENUE_OK\n联调 passed\n").encode()
        client.trial.check_browser(0, result, "venue")
        with self.assertRaises(client.LocalError) as failure:
            client.trial.check_browser(1, b"failed venue.spec.ts:317:9 private-sample/file.ts:1:3", "venue")
        self.assertEqual(str(failure.exception), "业务页面复验未通过 venue.spec.ts:317:9")
        for code, raw, phase in ((1, result, "venue"), (0, result, "policy"),
                                 (0, result.replace(b"VENUE", b"POLICY"), "venue"),
                                 (0, result+b"extra", "venue")):
            with self.assertRaises(client.LocalError):
                client.trial.check_browser(code, raw, phase)
        with patch.object(client.trial.subprocess, "Popen") as start:
            for phase, coord, external in (("policy", Mock(), "H-1"), ("venue", None, "H-1"),
                                           ("venue", Mock(), "H-01"), ("venue", Mock(), None)):
                with self.assertRaises(client.LocalError):
                    client.trial.browser(None, None, phase, coordinate=coord, external=external)
            start.assert_not_called()
