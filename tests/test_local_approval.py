"""Anonymous-pipe and synthetic-cut tests. No PostgreSQL, browser or network."""
import base64
import contextlib
import copy
import hashlib
import hmac
import json
from pathlib import Path
import select
import socket
import subprocess
import sys
import time
import unittest
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import local_approval as authority


AT = 1_801_234_567_890_000
WRITER = hashlib.sha256(b"synthetic worker").hexdigest()
RUN = "a" * 64


def snapshot(at=AT, halt=2, sample=8, ack=None, observed=None):
    ack = at - 1000 if ack is None else ack
    observed = at - 250 if observed is None else observed
    return dict(
        entity="issuer", halt=halt, nodes=["simulation-1"], acks=[["simulation-1", ack]], policy=2,
        captured_us=at, orders=None, holds=None, brokers=None, reviews=None,
        positions=[dict(entity_id="issuer", instrument="BTC/USDT", revision=0, net=0, average=0,
                        open_cost=0, realized=0, lots=[], stopped=False, route_blocked=False,
                        config_revision=0, control_id=0, excess_us=0, wake_us=0, reason="FLAT")],
        accounts=[["alpha-demo", 1, "CEX", "alpha", "demo", True, "inventory", currency,
                   "VENUE", "alpha", "demo", 1, True, amount, "VENUE"]
                  for currency, amount in (("BTC", 2), ("USDT", 200000))],
        inventory=[dict(entity_id="issuer", venue="alpha", venue_account="demo", asset=currency,
                        ledger_key="inventory", revision=sample, available=amount, observed_us=observed,
                        expires_us=observed+60_000_000, changed_us=observed, refresh_required=False)
                   for currency, amount in (("BTC", 2), ("USDT", 200000))])


def reply(facts=None, *, at=AT, run=RUN, seq=1, halt=2, requested=None, **replace):
    original = snapshot(at) if facts is None else facts
    raw = original if isinstance(original, bytes) else json.dumps(original, sort_keys=True).encode()
    msg = dict(Run=run, Sequence=seq, Entity="issuer", Revision=halt,
               CommandID="policy-stop-first" if halt == 2 else "policy-stop-final",
               RequestedUS=at-1500 if requested is None else requested,
               WriterHash=WRITER, Fingerprint=hashlib.sha256(raw).hexdigest(),
               CapturedUS=at, Facts=base64.b64encode(raw).decode())
    return b"CUT " + json.dumps({**msg, **replace}).encode()


def checked(line, at=AT):
    return authority.verify_cut(line, RUN, 1, WRITER, 2, at)


class CutValidation(unittest.TestCase):
    def test_original_jsonb_bytes_and_decimal_equality(self):
        original = json.dumps(snapshot(), sort_keys=True).encode().replace(b"200000,", b"200000.00,")
        cut = checked(reply(original))
        self.assertEqual(cut.fingerprint, hashlib.sha256(original).hexdigest())
        self.assertEqual((cut.observed, cut.revision, cut.ack), (AT-250, 8, AT-1000))
        for value in (b"200000.000000000000000001", b"2e5", b'"200000"', b"NaN", b"Infinity",
                      b"-0", b"99999999999999999999"):
            with self.subTest(raw=value), self.assertRaises(ValueError):
                checked(reply(original.replace(b"200000.00,", value + b",", 1)))
        for damaged in (b'{"entity":"issuer",' + original[1:], b'{"other":false,' + original[1:],
                        original.replace(b'"revision": 8', b'"revision": 8.0'), b"[]", b"\xff"):
            with self.assertRaises(ValueError):
                checked(reply(damaged))

    def test_a_valid_hash_never_substitutes_for_the_expected_facts(self):
        # Every altered cut below receives its own correct SHA256.
        changes = (
            ("entity", "foreign"), ("halt", 4), ("policy", 1), ("captured_us", AT-1),
            ("acks", None), ("acks", [["simulation-1", AT], ["simulation-1", AT]]),
            ("acks", [["other", AT]]), ("acks", [["simulation-1", AT-1600]]),
            ("acks", [["simulation-1", AT+1]]), ("nodes", ["simulation-1", "simulation-2"]),
            ("orders", [["SENDING"]]), ("holds", [["BTC", 1]]), ("reviews", [["alpha", "demo"]]),
            ("brokers", [["stale"]]), ("positions", None), ("positions", []),
            ("accounts", None), ("inventory", []))
        for field, value in changes:
            with self.subTest(field=field, value=value), self.assertRaises(ValueError):
                checked(reply({**snapshot(), field: value}))
        for group, index, edits in (
            ("positions", 0, dict(instrument="ETH/USDT", entity_id="other", net=1, average=1,
                                  open_cost=1, realized=1, revision=1, lots=[1], stopped=True,
                                  control_id=True, route_blocked=True, reason="STOP")),
            ("inventory", 1, dict(observed_us=AT, expires_us=AT+1, changed_us=AT, revision=7,
                                  available=2, asset="BTC", refresh_required=True, venue="beta",
                                  entity_id="other", venue_account="other", ledger_key="desk")),
            ("accounts", 0, {0: "other", 1: True, 2: "BANK", 3: "beta", 4: "other", 5: 1, 6: "desk",
                             7: "USDT", 8: "BANK", 9: "beta", 10: "other", 11: 2, 12: False,
                             13: 1, 14: "BANK"}),
            ("accounts", 1, {13: 200001}), ("inventory", 0, dict(available="2", revision=0))):
            for key, value in edits.items():
                facts = snapshot()
                facts[group][index][key] = value
                with self.subTest(group=group, field=key), self.assertRaises(ValueError):
                    checked(reply(facts))
        facts = snapshot()
        bank = copy.copy(facts["accounts"][0])
        bank[2] = "BANK"
        facts["accounts"].append(bank)
        with self.assertRaises(ValueError):
            checked(reply(facts))

    def test_exact_channel_envelope_halt_identity_and_clock(self):
        for name, bad in {"Run": "y"*64, "Sequence": True, "Entity": "other", "Revision": 4,
                          "CommandID": "policy-stop-final", "WriterHash": "0"*64, "RequestedUS": AT,
                          "Fingerprint": "b"*64, "CapturedUS": AT+1, "Facts": "?!", "Other": "unknown"}.items():
            with self.subTest(name=name), self.assertRaises(ValueError):
                checked(reply(**{name: bad}))
        for bad in (b"DENIED", b"CUT "+b" "*32768, reply(snapshot(observed=AT+1)),
                    reply(snapshot(observed=AT-60_000_000)), reply().replace(b'"Run":', b'"Run":"x","Run":')):
            with self.assertRaises(ValueError):
                checked(bad)
        for at in (AT-1, AT+1_000_000):
            with self.assertRaises(ValueError):
                checked(reply(), at)

    @staticmethod
    def issuer():
        instance = authority.Issuer(None, bytes(32))
        instance.writer, instance.run = WRITER, RUN
        return instance

    def test_old_snapshot_cannot_be_resigned_or_swapped_between_stops(self):
        first = checked(reply())
        for revised in (snapshot(at=AT+1, ack=first.ack), snapshot(at=AT+1, sample=9, ack=first.ack-1),
                        snapshot(at=AT+1, sample=9, ack=first.ack, observed=first.observed)):
            channel = self.issuer()
            with patch.object(channel, "exchange", return_value=reply(revised, at=AT+1, requested=first.requested)), \
                    patch.object(authority, "now_us", return_value=AT+1), self.assertRaises(ValueError):
                channel.approve(first)

    def test_waits_for_an_actual_refresh_instead_of_changing_the_timestamp(self):
        channel = self.issuer()
        next_at = AT + 4_000_000
        old = reply(snapshot(observed=AT-1_000_000))
        fresh = reply(snapshot(at=next_at, ack=AT-1000, sample=9), at=next_at, seq=2, requested=AT-1500)
        with patch.object(channel, "exchange", side_effect=[old, fresh]), \
                patch.object(authority, "now_us", side_effect=[AT]*3+[next_at]*3), \
                patch.object(authority.time, "sleep") as wait:
            cut = channel.capture(2, None)
        self.assertEqual((cut.captured, cut.revision), (next_at, 9))
        wait.assert_called_once_with(4.05)

    def test_bad_cut_or_halt_preceding_replacement_never_emits_a_proof(self):
        channel = self.issuer()
        for changed, earliest in (({"reviews": [["alpha", "demo"]]}, 0), ({}, AT-1499)):
            channel.replaced_at = earliest
            channel.sequence = 0
            message = reply({**snapshot(), **changed})
            with patch.object(channel, "exchange", return_value=message) as exchange, \
                    patch.object(authority, "now_us", return_value=AT), self.assertRaises(ValueError):
                channel.approve(None)
            self.assertEqual(exchange.call_count, 1)
            self.assertTrue(b'"Purpose":"RESUME_CUT"' in exchange.call_args.args[0])

    def test_exact_frames_and_limits(self):
        for chunks in ([b""], [b"OK", b""], [b"OK\nBAD\n"], [b"OK\r\n"], [b"x"*32768]):
            with self.subTest(size=len(chunks[0])), self.assertRaises(ValueError):
                source = Mock()
                source.recv.side_effect = chunks
                authority.Issuer(source, bytes(32)).exchange(b"request\n")


@contextlib.contextmanager
def child():
    with contextlib.ExitStack() as group:
        service, endpoint = socket.socketpair()
        group.enter_context(service)
        group.enter_context(endpoint)
        service.settimeout(3)
        fd = endpoint.fileno()
        proc = subprocess.Popen([sys.executable, "-I", "-B", "-S", authority.__file__, str(fd)],
                                stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                pass_fds=(fd,), env={})
        endpoint.close()
        try:
            incoming = group.enter_context(service.makefile("rb"))
            key = incoming.read(32)
            run = hashlib.sha256(b"lpmm/local/policy/v1\n"+key).hexdigest()
            if len(key) != 32 or signal_line(proc) != run.encode() + b"\n":
                raise AssertionError("missing isolated handshake")
            yield proc, service, incoming, key, run
        finally:
            if proc.poll() is None:
                proc.kill()
            proc.communicate(timeout=3)


def signal_line(proc):
    if not select.select([proc.stdout], [], [], 3)[0]:
        raise AssertionError("no phase result")
    return proc.stdout.readline(80)


def trigger(proc, name):
    proc.stdin.write(name + b"\n")
    proc.stdin.flush()


class IssuanceProcess(unittest.TestCase):
    def test_only_fixed_commands_in_sequence(self):
        for command in (b"CUT_OLD", b"TEMPLATE {}", b"TEMPLATE\r", b"END"):
            with self.subTest(command=command), child() as (proc, *_):
                trigger(proc, command)
                self.assertEqual(proc.wait(timeout=3), 1)
                self.assertEqual(proc.stdout.read()+proc.stderr.read(), b"")

    def test_independent_process_templates_two_cuts_and_final_observation(self):
        self.play(b"SYNCED")

    def test_missing_sync_or_incorrect_heartbeat_cannot_signal_ready(self):
        for reply in (None, b"DENIED", b"RECORDED"):
            with self.subTest(reply=reply):
                self.play(reply)

    def play(self, sync_reply):
        with child() as (proc, service, incoming, key, run):
            sequence = 0

            def next_message(expected=b"valid"):
                nonlocal sequence
                raw = incoming.readline(8193)
                self.assertTrue(0 < len(raw) < 8193 and raw.endswith(b"\n"))
                tag, body = raw[:-1].split(b" ", 1)
                ok = hmac.compare_digest(tag, hmac.digest(key, b"lpmm/local/v1\n"+body, "sha256").hex().encode())
                self.assertEqual(ok, expected != b"mac")
                item = json.loads(body)
                self.assertEqual(item["Entity"], "issuer")
                if expected == b"domain":
                    self.assertTrue(item["Run"] == hashlib.sha256(key).hexdigest() != run)
                else:
                    self.assertTrue(item["Run"] == run)
                if expected == b"valid":
                    sequence += 1
                self.assertEqual(item["Sequence"], sequence if expected == b"replay" else max(1, sequence))
                return item["Purpose"], json.loads(item["Document"])

            def answer(value=b"DENIED"):
                service.sendall(value+b"\n")

            def ready(stage):
                self.assertEqual(signal_line(proc), stage+b"_OK\n")

            trigger(proc, b"TEMPLATE")
            next_message(b"domain")
            answer()
            next_message(b"mac")
            answer()
            self.assertEqual(next_message()[0], "SETTLEMENT_PAIR")
            answer()
            for _ in range(7):
                self.assertEqual(next_message()[0], "POLICY_CHOICES")
                answer()
            first = next_message()
            self.assertEqual(first, ("POLICY_CHOICES", dict(Party="client", Subject="client", Pair="BTC/USDT",
                             Kind="QUOTE_TEMPLATE", Expected=1, Proof="choice-one", Name="small", Through="0.02",
                             ExtraBPS="1", PrivateThrough="0.06", PrivateExtraBPS="3")))
            answer(b"RECORDED "+WRITER.encode())
            self.assertEqual(next_message(b"replay"), first)
            answer()
            self.assertEqual(next_message(), first)
            answer(b"REPLAY")
            ready(b"TEMPLATE")
            trigger(proc, b"REPLACE")
            self.assertEqual(next_message()[1]["Proof"], "choice-one")
            answer()
            second = next_message()
            self.assertEqual(second, (first[0], {**first[1], "Expected": 2, "Proof": "choice-two",
                                                "Through": "0.03", "ExtraBPS": "17"}))
            answer(b"RECORDED")
            self.assertEqual(next_message(), second)
            answer(b"REPLAY")
            ready(b"REPLACE")
            request = time.time_ns()//1000
            time.sleep(0.002)
            for sample, action in enumerate([b"CUT_OLD", b"CUT_NEW", b"CUT_FINAL"], start=1):
                trigger(proc, action)
                revision = 4 if sample == 3 else 2
                self.assertEqual(next_message(), ("RESUME_CUT", dict(Revision=revision)))
                if revision == 4:
                    request = time.time_ns()//1000
                    time.sleep(0.002)
                at = time.time_ns()//1000
                facts = snapshot(at, revision, sample, ack=request+100)
                cut = reply(facts, at=at, seq=sequence, halt=revision, run=run, requested=request)
                answer(cut)
                if revision == 2:
                    if sample == 1:
                        self.assertNotEqual(next_message()[1]["WriterHash"], WRITER)
                        answer()
                    purpose, proof = next_message()
                    self.assertEqual(purpose, "RESUME_PROOF")
                    self.assertLessEqual(at, proof["VerifiedUS"])
                    self.assertEqual(proof, dict(Revision=2, CommandID="policy-stop-first", Nodes=["simulation-1"],
                                             WriterHash=WRITER, Fingerprint=json.loads(cut[4:])["Fingerprint"],
                                             CapturedUS=at, VerifiedUS=proof["VerifiedUS"], UntilUS=at+15_000_000,
                                             Proof="stock-old" if sample == 1 else "stock-new"))
                    answer(b"RECORDED")
                    self.assertEqual(next_message(), (purpose, proof))
                    answer()
                ready(action)
                if action == b"CUT_NEW":
                    if sync_reply is not None:
                        trigger(proc, b"WAIT_RUNNING")
                        self.assertEqual(next_message(), ("RESUME_SYNC", {"Revision": 3}))
                        answer(sync_reply)
                    else:
                        trigger(proc, b"CUT_FINAL")
                    if sync_reply != b"SYNCED":
                        self.assertEqual(proc.wait(timeout=3), 1)
                        self.assertEqual(proc.stdout.read()+proc.stderr.read(), b"")
                        return
                    ready(b"WAIT_RUNNING")
            trigger(proc, b"END")
            self.assertEqual(proc.wait(timeout=3), 0)
            self.assertEqual(proc.stdout.read()+proc.stderr.read(), b"")
            self.assertEqual(sequence, 22)
