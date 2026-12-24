"""Deny a different source, cut, finding, statement population or correction."""
from copy import deepcopy
import io
from pathlib import Path
import sys
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import local_recon as source
import local_venue
import rehearse_recon as client
from test_local_venue import START, FOUND, altered, reply

CUT = dict(CutID=2, CutUS=1_110_000, Day="1970-01-01")
ROW = dict(Batch="B-7", FindingID="D-7-1", Version="1")
STATE = SimpleNamespace(batch=ROW["Batch"], finding=ROW["FindingID"], cut_id=2,
                        cut_us=CUT["CutUS"], day=CUT["Day"])


class ReconSource(unittest.TestCase):
    def test_day_and_precision_are_preserved(self):
        midnight = 16 * 3600 * 1_000_000
        self.assertEqual(source.business_day(midnight - 1), "1970-01-01")
        self.assertEqual(source.business_day(midnight), "1970-01-02")
        for fraction in ("000000", "000001", "999999"):
            self.assertEqual(client.cut_timestamp(midnight + int(fraction)), f"1970-01-01T16:00:00.{fraction}Z")
        line = reply({**CUT, "CutUS": midnight - 1}, b"CUT ")
        with self.assertRaises(ValueError):
            source.cut(line, CUT["Day"], midnight//1000 - 1, midnight)
        for issued, now in ((1111, 1_111_001), (1100, 1_109_999)):
            with self.assertRaises(ValueError):
                source.cut(reply(CUT, b"CUT "), CUT["Day"], issued, now)
        for bad in (dict(CutUS=FOUND["FillsUS"]-1), dict(Day="1970-01-02")):
            with self.assertRaises(ValueError):
                source.sheet({**CUT, **bad}, FOUND)

    def test_cut_and_finding_replies_are_exact(self):
        def snapshot(line):
            return source.cut(line, CUT["Day"], 1110, CUT["CutUS"])

        for doc, prefix, read in [(CUT, b"CUT ", snapshot), (ROW, b"BATCH ", source.batch)]:
            raw = reply(doc, prefix)
            self.assertEqual(read(raw), doc)
            for bad in (b"DENIED", raw + b" ", raw[:-1], raw.replace(b"-7-1", b"-7-2") if doc is ROW
                        else raw.replace(b'"CutID":2', b'"CutID":2,"CutID":2')):
                with self.assertRaises(ValueError):
                    read(bad)
            for wrong in altered(doc):
                if doc == wrong:
                    continue
                with self.assertRaises(ValueError):
                    read(reply(wrong, prefix))
            with self.assertRaises(ValueError):
                read(reply(dict(reversed(doc.items())), prefix))

    def test_bad_reply_at_every_stage_stops_before_the_next_signed_request(self):
        deny = b"DENIED"
        sequence = [deny]*5 + [reply(START, b"SENDING "), deny, deny, deny, reply(FOUND, b"FOUND ")]
        sequence += [deny]*5 + [b"VERIFIED", deny, deny, b"CHECKED", deny]
        sequence += [deny]*3 + [reply(CUT, b"CUT "), deny]
        sequence += [deny]*4 + [reply(ROW, b"BATCH "), deny]
        sequence += [deny]*4 + [b"CORRECTED", b"REPLAY"]
        self.assertEqual(len(sequence), 37)
        for bad_at in [None] + list(range(len(sequence))):
            peer = source.Issuer(None, bytes(32))
            output = io.BytesIO()
            responses = sequence.copy()
            if bad_at is not None:
                responses[bad_at] = b"UNEXPECTED"
            commands = io.BytesIO(b"DISPATCH\nVERIFY\nCHECK\nCUT\nSHEET\nCORRECT\n")
            with patch.object(peer, "exchange", side_effect=responses) as send, \
                    patch.object(local_venue, "now_us", side_effect=[1_050_000]*4 + [1_110_000]*90), \
                    patch.object(source, "now_us", return_value=CUT["CutUS"]):
                if bad_at is not None:
                    with self.assertRaises(ValueError):
                        peer.steps(commands, output)
                    self.assertEqual(send.call_count, bad_at+1)
                    continue
                peer.steps(commands, output)
                self.assertEqual(output.getvalue(), b"SENDING O19 F4 H-72\nVERIFY_OK\nCHECK_OK\n"
                                 b"CUT 2 1110000 1970-01-01\nBATCH B-7 D-7-1\nCORRECTED\n")
                self.assertEqual(send.call_count, 37)
                self.assertEqual(source.sheet(CUT, peer.observed)["BTCAvailable"], "2.03")
                self.assertEqual(source.correction(ROW)["Corrected"], "2.02")


class ReconReview(unittest.TestCase):
    def test_private_channel_and_database_must_agree(self):
        good = [b"CUT 2 1110000 1970-01-01", b"BATCH B-7 D-7-1", b"CORRECTED"]
        for index, wrong in ((0, b"CUT 2 1110001 1970-01-01"), (1, b"BATCH B-7 D-8-1"), (2, b"REPLAY")):
            with patch.object(client.trial, "command"), patch.object(client, "proof") as witness, \
                    patch.object(client.trial, "receive", side_effect=good[:index]+[wrong]) as read:
                with self.assertRaises(client.LocalError):
                    client.capture(None, STATE)
                    client.correct(None, STATE)
                self.assertEqual(read.call_count, index+1)
                witness.corrected.assert_not_called()
                self.assertEqual(witness.check_rate.call_count, int(index > 0))

    def test_browser_requires_six_digit_cut_only_for_recon(self):
        for cut in (None, "1970-01-01T00:00:01.110Z", "1970-01-01T00:00:01.110000Z "):
            with self.assertRaises(client.LocalError):
                client.trial.browser(None, None, "recon", coordinate=Mock(), external="H-1", batch="B-7", cut_at=cut)
        with self.assertRaises(client.LocalError):
            client.trial.browser(None, None, "venue", coordinate=Mock(), external="H-1", cut_at="1970-01-01T00:00:01.110000Z")

    def test_missing_or_relabelled_summaries_and_changed_amounts_cannot_pass(self):
        for explained in (False, True):
            layers, checks = client.summaries(explained)
            self.assertEqual([item["count"] for item in layers], ["18", "8", "4", "12", "6"])
            self.assertEqual([item["code"] for item in checks if item["state"] == "EMPTY"],
                             ["RECON-08", "RECON-09", "SETTLE-03"])
            item = dict(id="D-7-1", version="1", layer="EXTERNAL", code="RECON-03", venue="alpha", account="demo",
                        asset="BTC", field="AVAILABLE", reference="inventory", expected="2.02", observed="2.03",
                        difference="0.01", tolerance="0", severity="RED", state="DIFFERENCE", reason="DIFFERENCE")
            if explained:
                item["verification"] = dict(actor="finance", proof="recon-corrected", journalId="", reason=client.REASON)
            data = dict(batch="B-7", asOf="1970-01-01T00:00:01.110000Z", day="1970-01-01", zone="Asia/Hong_Kong",
                        state="DIFFERENCE", owner="finance", entity="issuer", bankScope="NO_ENABLED_BANKS",
                        nextCursor="", items=[item], layers=layers, checks=checks)
            send = Mock(return_value=data)
            self.assertEqual(client.board(send, STATE, explained), data)
            send.assert_called_once_with("/reconciliations/B-7/board?view=issues&layer=EXTERNAL&limit=50")
            changes = [dict(asOf="1970-01-01T00:00:01.110001Z"), dict(day="1970-01-02"), dict(nextCursor="1"),
                       dict(items=[{**item, "difference": "0"}]), dict(items=[{**item, "id": "D-7-2"}]),
                       dict(items=[{**item, "verification": None if explained else {}}])]
            for key in ("layers", "checks"):
                for i in range(len(data[key])):
                    rows = deepcopy(data[key])
                    changes.append({key: rows[:i]+rows[i+1:]})
                    for field in rows[i]:
                        changed = deepcopy(rows)
                        changed[i][field] = "wrong"
                        changes.append({key: changed})
            for change in changes:
                with self.assertRaises(client.LocalError):
                    client.board(Mock(return_value={**data, **change}), STATE, explained)
