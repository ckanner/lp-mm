"""Isolated fixed-issue rehearsal. No browser, database or business parameters."""
import base64
from dataclasses import dataclass
from decimal import Decimal
import hashlib
import json
import os
from pathlib import Path
import re
import socket
import sys
import time

if __name__ == "__main__":
    # -I -S excludes even the directory containing this script.
    sys.path.insert(0, str(Path(__file__).resolve().parent))
from local_statement import frame

DOMAIN = b"lpmm/local/policy/v1\n"
NODES = ["simulation-1"]
COMMANDS = {2: "policy-stop-first", 4: "policy-stop-final"}
PERIOD = 5_000_000
FRESH = 500_000
MAX_LINE = 32768


def require(condition):
    if not condition:
        raise ValueError("local evidence rejected")


def unique(pairs):
    result = dict(pairs)
    require(len(result) == len(pairs))
    return result


def fraction(raw):
    # Only exact, positive-sign PostgreSQL numeric text is possible here.
    require(re.fullmatch(r"(?:0|[1-9][0-9]{0,18})\.[0-9]{1,18}", raw))
    return Decimal(raw)


def integer(raw):
    require(not raw.startswith("-") and len(raw) <= 19 and int(raw) < 2**63)
    return int(raw)


def document(raw):
    value = json.loads(raw.decode("ascii"), object_pairs_hook=unique, parse_int=integer,
                       parse_constant=fraction, parse_float=fraction)
    require(type(value) is dict)
    return value


def exact(actual, expected):
    # Python otherwise treats true as 1 and accepts floating-point versions.
    if isinstance(expected, Decimal):
        return type(actual) in (int, Decimal) and actual == expected
    if type(actual) is not type(expected):
        return False
    if isinstance(expected, list):
        return len(actual) == len(expected) and all(exact(a, e) for a, e in zip(actual, expected))
    if isinstance(expected, dict):
        return actual.keys() == expected.keys() and all(exact(actual[k], v) for k, v in expected.items())
    return actual == expected


def positive(raw):
    require(type(raw) is int and raw > 0)
    return raw


@dataclass(frozen=True)
class Cut:
    requested: int
    ack: int
    captured: int
    observed: int
    revision: int
    fingerprint: str


def verify_cut(line, run, sequence, writer, revision, now):
    require(line.startswith(b"CUT ") and len(line) <= MAX_LINE and revision in COMMANDS)
    msg = document(line[4:])
    requested = positive(msg.get("RequestedUS"))
    captured = positive(msg.get("CapturedUS"))
    encoded = msg.get("Facts")
    require(type(encoded) is str)
    original = base64.b64decode(encoded, validate=True)
    fingerprint = hashlib.sha256(original).hexdigest()
    require(exact(msg, dict(Run=run, Sequence=sequence, Entity="issuer", Revision=revision,
                            CommandID=COMMANDS[revision], RequestedUS=requested, WriterHash=writer,
                            Fingerprint=fingerprint, CapturedUS=captured,
                            Facts=base64.b64encode(original).decode("ascii"))))
    # Mirror ops_resume_state, independently deriving every non-clock field
    # from the fixture. Never reserialize the JSONB before hashing it.
    facts = document(original)
    receipts, stocks = facts.get("acks"), facts.get("inventory")
    require(type(receipts) is list and len(receipts) == 1 and
            type(receipts[0]) is list and len(receipts[0]) == 2)
    ack = positive(receipts[0][1])
    require(type(stocks) is list and len(stocks) == 2 and type(stocks[0]) is dict)
    observed = positive(stocks[0].get("observed_us"))
    sample = positive(stocks[0].get("revision"))
    require(requested <= ack <= captured <= now < captured + 1_000_000)
    require(observed <= captured and now < observed + 60_000_000)
    inventory, accounts = [], []
    for asset, amount in (("BTC", Decimal("2")), ("USDT", Decimal("200000"))):
        inventory.append(dict(entity_id="issuer", venue="alpha", venue_account="demo", asset=asset,
                              ledger_key="inventory", revision=sample, available=amount,
                              observed_us=observed, expires_us=observed + 60_000_000,
                              changed_us=observed, refresh_required=False))
        accounts.append(["alpha-demo", 1, "CEX", "alpha", "demo", True, "inventory", asset,
                         "VENUE", "alpha", "demo", 1, True, amount, "VENUE"])
    # A successful plain quote locks/creates the single empty position.
    flat = dict(entity_id="issuer", instrument="BTC/USDT", revision=0, net=Decimal(0),
                average=Decimal(0), open_cost=Decimal(0), realized=Decimal(0), lots=[],
                stopped=False, route_blocked=False, config_revision=0, control_id=0,
                excess_us=0, wake_us=0, reason="FLAT")
    require(exact(facts, dict(entity="issuer", halt=revision, nodes=NODES, acks=[[NODES[0], ack]],
                              policy=2, positions=[flat], orders=None, holds=None,
                              inventory=inventory, accounts=accounts, brokers=None,
                              reviews=None, captured_us=captured)))
    return Cut(requested, ack, captured, observed, sample, fingerprint)


def choice(second):
    return dict(Party="client", Subject="client", Pair="BTC/USDT", Kind="QUOTE_TEMPLATE",
                Expected=2 if second else 1, Proof="choice-two" if second else "choice-one",
                Name="small", Through="0.03" if second else "0.02", ExtraBPS="17" if second else "1",
                PrivateThrough="0.06", PrivateExtraBPS="3")


def now_us():
    return time.time_ns() // 1000


class Issuer:
    def __init__(self, source, key):
        self.source = source
        self.key = key
        self.run = hashlib.sha256(DOMAIN + key).hexdigest()
        self.sequence = 0
        self.replaced_at = 0

    def exchange(self, line):
        self.source.sendall(line)
        answer = bytearray()
        while len(answer) < MAX_LINE and b"\n" not in answer:
            block = self.source.recv(MAX_LINE - len(answer))
            require(block)
            answer.extend(block)
        require(answer.endswith(b"\n") and answer.count(b"\n") == 1 and b"\r" not in answer)
        return bytes(answer[:-1])

    def packet(self, purpose, body):
        self.sequence += 1
        return frame(self.key, self.run, self.sequence, now_us() // 1000, body, purpose=purpose)

    def expect(self, purpose, body, outcome):
        require(self.exchange(self.packet(purpose, body)) == outcome)

    def template(self):
        body = choice(False)
        purpose = "POLICY_CHOICES"
        # A different run domain, a bad MAC and a replayed wire frame do
        # not advance the authenticated request sequence.
        for key, run in ((self.key, hashlib.sha256(self.key).hexdigest()), (os.urandom(32), self.run)):
            require(self.exchange(frame(key, run, 1, now_us() // 1000, body, purpose=purpose)) == b"DENIED")
        self.expect("SETTLEMENT_PAIR", body, b"DENIED")
        for patch in (dict(Party="internal"), dict(Subject="internal"), dict(Pair="ETH/USDT"),
                      dict(Kind="RATING"), dict(Name="private"), dict(ExtraBPS="2"), dict(Expected=2)):
            self.expect(purpose, {**body, **patch}, b"DENIED")
        issued = self.packet(purpose, body)
        response = self.exchange(issued)
        require(re.fullmatch(rb"RECORDED [0-9a-f]{64}", response))
        self.writer = response.split()[1].decode("ascii")
        require(self.writer not in ("0" * 64, hashlib.sha256(b"").hexdigest()))
        require(self.exchange(issued) == b"DENIED")
        self.expect(purpose, body, b"REPLAY")

    def replace(self):
        body = choice(True)
        self.expect("POLICY_CHOICES", {**body, "Proof": "choice-one"}, b"DENIED")
        self.expect("POLICY_CHOICES", body, b"RECORDED")
        self.expect("POLICY_CHOICES", body, b"REPLAY")
        self.replaced_at = now_us()

    def capture(self, revision, previous):
        # Do not delay or pause the publisher. Take another independent cut
        # just after the next normal observation if we missed the short window.
        for _ in range(4):
            reply = self.exchange(self.packet("RESUME_CUT", dict(Revision=revision)))
            cut = verify_cut(reply, self.run, self.sequence, self.writer, revision, now_us())
            require(cut.requested >= self.replaced_at)
            if previous:
                require(cut.captured > previous.captured and cut.fingerprint != previous.fingerprint)
                if revision == 2:
                    require((cut.requested, cut.ack) == (previous.requested, previous.ack))
                    require(cut.revision > previous.revision and cut.observed > previous.observed)
                else:
                    require(cut.requested > previous.captured and cut.revision >= previous.revision)
            now = now_us()
            if cut.observed >= cut.ack and cut.captured <= now < cut.observed + FRESH:
                require(not previous or cut.revision > previous.revision)
                return cut
            time.sleep(max(0.05, (cut.observed + PERIOD - now) / 1_000_000 + 0.05))
        raise ValueError("no fresh observation")

    def approve(self, previous):
        cut = self.capture(2, previous)
        verified = now_us()
        require(cut.captured <= verified < cut.observed + FRESH)
        body = dict(Revision=2, CommandID=COMMANDS[2], Nodes=NODES, WriterHash=self.writer,
                    Fingerprint=cut.fingerprint, CapturedUS=cut.captured,
                    VerifiedUS=verified, UntilUS=cut.captured + 15_000_000,
                    Proof="stock-new" if previous else "stock-old")
        if not previous:
            self.expect("RESUME_PROOF", {**body, "WriterHash": "0" * 64}, b"DENIED")
        self.expect("RESUME_PROOF", body, b"RECORDED")
        self.expect("RESUME_PROOF", body, b"DENIED")
        return cut


def serve(fd, control, signals):
    require(fd >= 3)
    with socket.socket(fileno=fd) as source:
        require(source.family == socket.AF_UNIX and source.type == socket.SOCK_STREAM and
                source.getpeername() in ("", b"") and source.getsockname() in ("", b""))
        source.settimeout(15)
        issuer = Issuer(source, os.urandom(32))
        source.sendall(issuer.key)
        signals.write((issuer.run + "\n").encode("ascii"))
        signals.flush()
        for action in (b"TEMPLATE", b"REPLACE", b"CUT_OLD", b"CUT_NEW", b"WAIT_RUNNING", b"CUT_FINAL"):
            require(control.readline(16) == action + b"\n")
            if action == b"TEMPLATE":
                issuer.template()
            elif action == b"REPLACE":
                issuer.replace()
            elif action == b"CUT_OLD":
                old = issuer.approve(None)
            elif action == b"CUT_NEW":
                new = issuer.approve(old)
            elif action == b"WAIT_RUNNING":
                # No authority is created here. Wait for the normal heartbeat
                # to observe the new writer before the dealer can halt it.
                issuer.expect("RESUME_SYNC", dict(Revision=3), b"SYNCED")
                synced_at = now_us()
            else:
                require(issuer.capture(4, new).requested >= synced_at)
            signals.write(action + b"_OK\n")
            signals.flush()
        require(control.readline(16) == b"END\n")


if __name__ == "__main__":
    try:
        require(len(sys.argv) == 2)
        serve(int(sys.argv[1]), sys.stdin.buffer, sys.stdout.buffer)
    except (OSError, ValueError, OverflowError, RecursionError):
        sys.exit(1)
