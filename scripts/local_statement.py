"""One-use synthetic statement issuer. No customer data, database or HTTP input."""
import hashlib
import hmac
import json
import os
import socket
import sys
import time


def compact(value):
    return json.dumps(value, ensure_ascii=True, separators=(",", ":"), allow_nan=False)


def statement(occurred):
    return dict(Party="client", External="alpha-demo", Version="1", Source="user-credit",
                Recipient="wallet", RecipientVersion="1", Received="3503.5", Delivered="-0.05",
                IncomingRef="a" * 64, OutgoingRef="b" * 64, AtMS=occurred)


def frame(key, run, sequence, issued, document, *, entity="issuer", purpose="SETTLEMENT_PAIR"):
    envelope = dict(Run=run, Sequence=sequence, Entity=entity, Purpose=purpose,
                    IssuedMS=issued, Document=compact(document))
    raw = compact(envelope).encode("ascii")
    tag = hmac.digest(key, b"lpmm/local/v1\n" + raw, "sha256").hex()
    return tag.encode("ascii") + b" " + raw + b"\n"


def check(source, line, expected):
    source.sendall(line)
    answer = bytearray()
    while len(answer) <= 16:
        part = source.recv(17)
        if not part:
            break
        answer.extend(part)
        if b"\n" in answer:
            break
    if answer != expected + b"\n":
        raise ValueError("unexpected outcome")


def settle(source, key, run):
    # Deliberately independent of the UI values and of the order receipt.
    at = time.time_ns() // 1_000_000
    body = statement(at)
    first = frame(key, run, 1, at, body)
    denied = b"DENIED"
    # Rejected transport frames must not consume the next sequence.
    for bad in (first.replace(b"3503.5", b"3503.6"), frame(os.urandom(32), run, 1, at, body),
                frame(key, "0" * 64, 1, at, body), frame(key, run, 2, at, body),
                frame(key, run, 1, at, body, entity="someone-else"),
                frame(key, run, 1, at - 31_000, body), frame(key, run, 1, at + 60_000, body)):
        check(source, bad, denied)
    # A source-valid frame is consumed, even if its scope or document is rejected.
    check(source, frame(key, run, 1, at, body, purpose="RESUME"), denied)
    seq = 2
    for patch in (dict(Received="3503.6"), dict(Delivered="-0.5"), dict(Party="internal"),
                  dict(Version="2"), dict(RecipientVersion="2"), dict(Source="merchant"),
                  dict(OutgoingRef=body["IncomingRef"]), dict(AtMS=at+1), dict(Asset="ETH")):
        check(source, frame(key, run, seq, at, {**body, **patch}), denied)
        seq += 1
    original = frame(key, run, seq, at, body)
    check(source, original, b"RECORDED")
    check(source, original, denied)
    check(source, frame(key, run, seq+1, at, body), b"REPLAY")


def serve(fd, control, signals):
    if fd < 3:
        raise ValueError("inherited socket required")
    with socket.socket(fileno=fd) as source:
        if (source.family != socket.AF_UNIX or source.type != socket.SOCK_STREAM or
                source.getpeername() not in ("", b"") or source.getsockname() not in ("", b"")):
            raise ValueError("private socket required")
        source.settimeout(20)
        key = os.urandom(32)
        run = hashlib.sha256(key).hexdigest()
        source.sendall(key)
        signals.write((run + "\n").encode("ascii"))
        signals.flush()
        # The parent may trigger this preset exactly once, never supply amounts.
        if control.readline(32) != b"SETTLE\n":
            raise ValueError("no trigger")
        settle(source, key, run)
        signals.write(b"SETTLED\n")
        signals.flush()
        if control.readline(32) != b"END\n":
            raise ValueError("missing end")


if __name__ == "__main__":
    try:
        if len(sys.argv) != 2:
            raise ValueError("private child only")
        serve(int(sys.argv[1]), sys.stdin.buffer, sys.stdout.buffer)
    except (OSError, ValueError, OverflowError):
        sys.exit(1)
