"""Issue one approved scope, an independent statement and a correction for one finding."""
from datetime import datetime
from pathlib import Path
import sys
from zoneinfo import ZoneInfo

if __name__ == "__main__":
    sys.path.insert(0, str(Path(__file__).resolve().parent))
from local_channel import now_us, positive, require
from local_venue import Issuer as VenueIssuer, checked, identifier, read_packet, serve

ZONE = ZoneInfo("Asia/Hong_Kong")
PROOF = "recon-corrected"


def business_day(micros):
    return datetime.fromtimestamp(micros // 1_000_000, ZONE).date().isoformat()


def scope(day):
    return dict(Day=day, Zone=ZONE.key, NoBanks=True, Venue="alpha", Account="demo",
                BTC="0", USDT="0", Proof="recon-scope")


def cut(line, day, issued_ms, now):
    message, raw = read_packet(line, b"CUT ")
    key = positive(message.get("CutID"))
    at = positive(message.get("CutUS"))
    require(issued_ms * 1000 <= at <= now and
            day == business_day(at) == business_day(now) == business_day(issued_ms * 1000))
    return checked(message, raw, dict(CutID=key, CutUS=at, Day=day))


def sheet(snapshot, observed):
    # Only the same rehearsal's authenticated venue observation, never the
    # current ledger or browser form, can supply order/trade identity.
    order = observed["Sending"]
    require(snapshot["CutUS"] >= observed["FillsUS"] and
            snapshot["Day"] == business_day(observed["TradeUS"]) == business_day(order["FilledUS"]))
    return dict(**snapshot, Venue="alpha", Account="demo", Cursor="venue-statement", Pair="BTC/USDT",
                ClientID=order["ClientID"], State="PARTIAL", Side="BUY", Quantity="0.05",
                Filled="0.02", RemoteID=observed["Remote"], TradeID=observed["TradeID"],
                OrderID=order["ClientID"], TradeQuantity="0.02", Price="70000", Fee="0",
                FeeAsset="NONE", ExecutedUS=observed["TradeUS"], BTCAvailable="2.03",
                BTCFrozen="0", USDTAvailable="196500", USDTFrozen="2100")


def batch(line):
    message, raw = read_packet(line, b"BATCH ")
    ref = identifier("B-", message.get("Batch"))
    return checked(message, raw, dict(Batch=ref, FindingID="D-" + ref[2:] + "-1", Version="1"))


def correction(row):
    return dict(Batch=row["Batch"], FindingID=row["FindingID"], ExpectedVersion=row["Version"],
                Venue="alpha", Account="demo", Asset="BTC", Reference="inventory", Field="AVAILABLE",
                Observed="2.03", Corrected="2.02", Proof=PROOF, Operator="finance")


class Issuer(VenueIssuer):
    domain = b"lpmm/local/recon/v1\n"

    def capture(self):
        day = business_day(now_us())
        request = scope(day)
        self.expect("RECON_SHEET", request, b"DENIED")
        self.expect("RECON_CUT", {**request, "NoBanks": False}, b"DENIED")
        self.expect("RECON_CUT", {**request, "BTC": "0.01"}, b"DENIED")
        value = self.exchange(self.packet("RECON_CUT", request))
        snapshot = cut(value, day, self.issued_ms, now_us())
        self.expect("RECON_CUT", request, b"DENIED")
        return snapshot

    def compare(self, snapshot):
        data = sheet(snapshot, self.observed)
        for change in (dict(CutID=snapshot["CutID"]+1), dict(CutUS=snapshot["CutUS"]-1),
                       dict(ExecutedUS=self.observed["TradeUS"]+1), dict(ClientID="wrong")):
            self.expect("RECON_SHEET", {**data, **change}, b"DENIED")
        row = batch(self.exchange(self.packet("RECON_SHEET", data)))
        self.expect("RECON_SHEET", data, b"DENIED")
        return row

    def correct(self, row):
        data = correction(row)
        for change in (dict(FindingID=row["FindingID"]+"0"), dict(Field="FROZEN"),
                       dict(Corrected="2.03"), dict(Operator="local-recon")):
            self.expect("RECON_CORRECTION", {**data, **change}, b"DENIED")
        self.expect("RECON_CORRECTION", data, b"CORRECTED")
        self.expect("RECON_CORRECTION", data, b"REPLAY")

    def steps(self, control, signals):
        super().steps(control, signals)
        require(control.readline(24) == b"CUT\n")
        snapshot = self.capture()
        signals.write(f"CUT {snapshot['CutID']} {snapshot['CutUS']} {snapshot['Day']}\n".encode("ascii"))
        signals.flush()
        require(control.readline(24) == b"SHEET\n")
        row = self.compare(snapshot)
        signals.write(f"BATCH {row['Batch']} {row['FindingID']}\n".encode("ascii"))
        signals.flush()
        require(control.readline(24) == b"CORRECT\n")
        self.correct(row)
        signals.write(b"CORRECTED\n")
        signals.flush()


if __name__ == "__main__":
    try:
        require(len(sys.argv) == 2)
        serve(int(sys.argv[1]), sys.stdin.buffer, sys.stdout.buffer, Issuer)
    except (OSError, ValueError, OverflowError, RecursionError):
        sys.exit(1)
