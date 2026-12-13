"""One fixed local simulator order. No database, browser, API key or venue configuration."""
import hashlib
import os
from pathlib import Path
import re
import socket
import sys

if __name__ == "__main__":
    sys.path.insert(0, str(Path(__file__).resolve().parent))
from local_channel import Channel, document, exact, now_us, positive, require
from local_statement import compact, frame

DOMAIN = b"lpmm/local/venue/v1\n"
CLIENT = "H-" + hashlib.sha256(b"issuer\x00BTC/USDT\x00demo-only").hexdigest()[:34]
INTENT = dict(ClientOrderID="demo-only")


def identifier(prefix, value):
    require(type(value) is str and re.fullmatch(prefix + r"[1-9]\d{0,18}", value, re.ASCII))
    require(int(value[len(prefix):]) < 2**63)
    return value


def read_packet(line, label):
    require(line.startswith(label))
    raw = line[len(label):]
    value = document(raw)
    # These are Go struct values. Even the order of the keys is significant
    # when the exact original is returned in the next, signed instruction.
    return value, raw


def checked(value, raw, expected):
    require(exact(value, expected) and compact(expected).encode("ascii") == raw)
    return expected


def stats(lookups, fills):
    return dict(Sends=1, Writes=1, Lookups=lookups, Cancels=0, FillQueries=fills, Depths=0)


def sending(line, issued_ms, now):
    message, raw = read_packet(line, b"SENDING ")
    order = identifier("O", message.get("OrderID"))
    fill = identifier("F", message.get("FillID"))
    external = identifier("H-", message.get("ExternalID"))
    filled = positive(message.get("FilledUS"))
    claimed = positive(message.get("ClaimedUS"))
    write = positive(message.get("WriteUS"))
    require(filled <= claimed <= write and filled // 1000 <= issued_ms <= claimed // 1000)
    require(write + 6000 <= now and now - filled < 4 * 60_000_000)
    return checked(message, raw, dict(**INTENT, OrderID=order, FillID=fill, FilledUS=filled,
                                     ExternalID=external, ClientID=CLIENT, Venue="alpha", Account="demo",
                                     Pair="BTC/USDT", Side="BUY", Quantity="0.05", Limit="70000",
                                     Version=1, State="SENDING", Pending="0.05", ClaimedUS=claimed,
                                     WriteUS=write, EmptyUS=write + 6000, Stats=stats(1, 0)))


def found(line, original, now):
    message, raw = read_packet(line, b"FOUND ")
    # The simulator advances 1 ms per event, independent of wall-clock
    # pauses while the user is checking the order.
    at, empty = original["WriteUS"] + 2000, original["EmptyUS"]
    require(at < empty and empty + 2000 <= now)
    return checked(message, raw, dict(Sending=original, Proof="verified-partial", Remote="sim-39-1",
                                     Status="PARTIAL", Filled="0.02", AtUS=at, TradeID="sim-39-1-1",
                                     Quantity="0.02", Price="70000", Fee="0", FeeAsset="USDT",
                                     TradeUS=at, LookupUS=empty + 1000, FillsUS=empty + 2000,
                                     Stats=stats(2, 1)))


class Issuer(Channel):
    domain = DOMAIN

    def __init__(self, source, key):
        super().__init__(source, key)
        self.run = hashlib.sha256(self.domain + key).hexdigest()

    def packet(self, purpose, body):
        self.sequence += 1
        self.issued_ms = now_us() // 1000
        return frame(self.key, self.run, self.sequence, self.issued_ms, body, purpose=purpose)

    def expect(self, purpose, body, outcome):
        require(self.exchange(self.packet(purpose, body)) == outcome)

    def dispatch(self):
        purpose = "VENUE_DISPATCH"
        current = now_us() // 1000
        for run, stamp in ((hashlib.sha256(self.key).hexdigest(), current),
                           (self.run, current - 31_000), (self.run, current + 60_000)):
            require(self.exchange(frame(self.key, run, 1, stamp, INTENT, purpose=purpose)) == b"DENIED")
        self.expect("VENUE_LOOKUP", INTENT, b"DENIED")
        self.expect(purpose, dict(ClientOrderID="another"), b"DENIED")
        issued = self.packet(purpose, INTENT)
        line = self.exchange(issued)
        self.original = sending(line, self.issued_ms, now_us())
        require(self.exchange(issued) == b"DENIED")
        self.expect(purpose, INTENT, b"DENIED")

    def verify(self):
        self.expect("VENUE_LOOKUP", {**self.original, "Pending": "0"}, b"DENIED")
        line = self.exchange(self.packet("VENUE_LOOKUP", self.original))
        self.observed = found(line, self.original, now_us())
        self.expect("VENUE_LOOKUP", self.original, b"DENIED")
        for change in (dict(Quantity="0.05"), dict(Proof="unrelated"), dict(TradeID="wrong"),
                       dict(Sending={**self.original, "Version": 2})):
            self.expect("VENUE_PROOF", {**self.observed, **change}, b"DENIED")
        self.expect("VENUE_PROOF", self.observed, b"VERIFIED")
        self.expect("VENUE_PROOF", self.observed, b"DENIED")

    def confirm(self):
        self.expect("VENUE_CHECK", {**self.observed, "Price": "69999"}, b"DENIED")
        self.expect("VENUE_CHECK", self.observed, b"CHECKED")
        self.expect("VENUE_CHECK", self.observed, b"DENIED")

    def steps(self, control, signals):
        require(control.readline(24) == b"DISPATCH\n")
        self.dispatch()
        row = self.original
        # Only the three synthetic lookup identifiers leave this process.
        signals.write(f"SENDING {row['OrderID']} {row['FillID']} {row['ExternalID']}\n".encode("ascii"))
        signals.flush()
        for task, call in ((b"VERIFY", self.verify), (b"CHECK", self.confirm)):
            require(control.readline(24) == task + b"\n")
            call()
            signals.write(task + b"_OK\n")
            signals.flush()


def serve(fd, control, signals, issuer=Issuer):
    require(fd >= 3)
    with socket.socket(fileno=fd) as source:
        require(source.family == socket.AF_UNIX and source.type == socket.SOCK_STREAM and
                source.getpeername() in ("", b"") and source.getsockname() in ("", b""))
        source.settimeout(15)
        peer = issuer(source, os.urandom(32))
        source.sendall(peer.key)
        signals.write((peer.run + "\n").encode("ascii"))
        signals.flush()
        peer.steps(control, signals)
        require(control.readline(24) == b"END\n")


if __name__ == "__main__":
    try:
        require(len(sys.argv) == 2)
        serve(int(sys.argv[1]), sys.stdin.buffer, sys.stdout.buffer)
    except (OSError, ValueError, OverflowError, RecursionError):
        sys.exit(1)
