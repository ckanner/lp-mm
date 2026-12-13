"""One synthetic, unallocated customer payment and a separate correction."""
from hashlib import sha256
from pathlib import Path
import re
import sys
from zoneinfo import ZoneInfo
from datetime import datetime

if __name__ == "__main__":
    sys.path.insert(0, str(Path(__file__).resolve().parent))
from local_channel import now_us, positive, require
from local_statement import compact
from local_venue import Issuer as BaseIssuer, checked, identifier, read_packet, serve

ZONE = ZoneInfo("Asia/Hong_Kong")
TARGET = dict(ClientOrderID="demo-only", Proof="payment")
UUID = re.compile(r"[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}")


def payment(at_ms):
    return dict(ClientOrderID="demo-only", Party="client", External="alpha-demo", Version="1", Network="ETHEREUM",
                Currency="USDT", Amount="3503.5", Source="user-credit", Proof="payment", Reference="a"*64, AtMS=at_ms)


def day(ms):
    return datetime.fromtimestamp(ms // 1000, ZONE).date()


def target(line, payment_ms, issued_ms, now_ms):
    data, raw = read_packet(line, b"BOUND ")
    op = data.get("OperationID")
    require(type(op) is str and UUID.fullmatch(op))
    journal = identifier("J-CASH-", data.get("JournalID"))
    at = positive(data.get("PostedMS"))
    require(10**12 <= payment_ms <= at <= issued_ms <= now_ms < 10**13 and day(payment_ms) == day(now_ms))
    return checked(data, raw, dict(OperationID=op, JournalID=journal, Version="1", PostedMS=at))


def notification(row):
    # The coordinator compares a commitment with the independent PG read. No
    # caller-supplied journal or operation ID may be used to choose a payment.
    return b"BOUND " + sha256(compact(row).encode("ascii")).hexdigest().encode("ascii")


class Issuer(BaseIssuer):
    domain = b"lpmm/local/reversal/v1\n"

    def record(self):
        body = payment(now_us() // 1000)
        self.expect("SETTLEMENT_PAIR", body, b"DENIED")
        self.expect("REVERSAL_TARGET", TARGET, b"DENIED")
        for change in (dict(Amount="3503.51"), dict(Party="another"), dict(Currency="BTC"), dict(Source="other")):
            self.expect("PAYMENT_RECEIPT", {**body, **change}, b"DENIED")
        self.expect("PAYMENT_RECEIPT", body, b"RECORDED")
        self.expect("PAYMENT_RECEIPT", body, b"REPLAY")
        self.expect("REVERSAL_TARGET", TARGET, b"DENIED")
        return body

    def bind(self, body):
        self.expect("REVERSAL_TARGET", {**TARGET, "Proof": "other"}, b"DENIED")
        line = self.exchange(self.packet("REVERSAL_TARGET", TARGET))
        row = target(line, body["AtMS"], self.issued_ms, now_us() // 1000)
        self.expect("PAYMENT_RECEIPT", body, b"DENIED")
        return row

    def approve(self, row, body):
        data = dict(Target=row, Payment=body, Correction="payment-correction", Operator="finance")
        for change in (dict(Target={**row, "Version": "2"}), dict(Target={**row, "PostedMS": row["PostedMS"]+1}),
                       dict(Target={**row, "JournalID": row["JournalID"]+"0"}),
                       dict(Payment={**body, "Amount": "3503.51"}), dict(Operator="local-correction"),
                       dict(Correction="unrelated")):
            self.expect("REVERSAL_PROOF", {**data, **change}, b"DENIED")
        self.expect("REVERSAL_PROOF", data, b"AUTHORIZED")
        self.expect("REVERSAL_PROOF", data, b"REPLAY")
        self.expect("REVERSAL_TARGET", TARGET, b"DENIED")

    def steps(self, control, signals):
        require(control.readline(24) == b"PAYMENT\n")
        body = self.record()
        signals.write(f"RECORDED {body['AtMS']}\n".encode("ascii"))
        signals.flush()
        require(control.readline(24) == b"BIND\n")
        row = self.bind(body)
        signals.write(notification(row) + b"\n")
        signals.flush()
        require(control.readline(24) == b"APPROVE\n")
        self.approve(row, body)
        signals.write(b"AUTHORIZED\n")
        signals.flush()


if __name__ == "__main__":
    try:
        require(len(sys.argv) == 2)
        serve(int(sys.argv[1]), sys.stdin.buffer, sys.stdout.buffer, Issuer)
    except (OSError, ValueError, OverflowError, RecursionError):
        sys.exit(1)
