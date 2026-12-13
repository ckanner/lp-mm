"""Exact, bounded messages on the private local rehearsal socket."""
from decimal import Decimal
import json
import re
import time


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


def now_us():
    return time.time_ns() // 1000


class Channel:
    def __init__(self, source, key):
        self.source = source
        self.key = key
        self.sequence = 0

    def exchange(self, line):
        self.source.sendall(line)
        answer = bytearray()
        while len(answer) < MAX_LINE and b"\n" not in answer:
            block = self.source.recv(MAX_LINE - len(answer))
            require(block)
            answer.extend(block)
        require(answer.endswith(b"\n") and answer.count(b"\n") == 1 and b"\r" not in answer)
        return bytes(answer[:-1])
