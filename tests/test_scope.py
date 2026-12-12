"""Independent arithmetic for the engineering examples. Does not authorize any activity."""
import json
import unittest
from decimal import Decimal
from pathlib import Path

EXAMPLE = json.loads((Path(__file__).resolve().parents[1] /
                      "contracts/examples/discovery.json").read_text(encoding="utf-8"))


class ScopeTest(unittest.TestCase):
    def test_no_venue_or_production_batch_implied(self):
        self.assertEqual(EXAMPLE["scope"], "local-simulation")
        self.assertIsNone(EXAMPLE["releaseBatch"])
        self.assertEqual(EXAMPLE["plannedVenues"], ["Binance", "Bitstamp", "Kraken"])
        self.assertEqual(EXAMPLE["firstTestVenue"], "Binance")
        self.assertEqual(EXAMPLE["activeVenues"], [])
        self.assertEqual(EXAMPLE["pair"], "BTC/HKD")
        self.assertEqual(EXAMPLE["prefund"]["currency"], "USD")

    def test_money_is_decimal_text(self):
        for group in ("prefund", "credit"):
            for key, value in EXAMPLE[group].items():
                if key == "currency":
                    continue
                for entry in value if isinstance(value, list) else [value]:
                    self.assertIsInstance(entry, str)
                    self.assertRegex(entry, r"^(0|[1-9]\d*)(\.\d+)?$")

    def test_credit_settles_only_after_delivery(self):
        row = EXAMPLE["credit"]
        due = Decimal(row["quantityBTC"]) * Decimal(row["priceHKD"])
        self.assertEqual(due, Decimal(row["dueHKD"]))
        reservation = due / Decimal(row["hkdPerUSD"])
        self.assertEqual(reservation, Decimal(row["reserveUSD"]))
        used = Decimal(row["usedUSD"]) + reservation
        self.assertEqual(used, Decimal(row["nearUSD"]))
        self.assertLess(used, Decimal(row["limitUSD"]))
        self.assertEqual(len(row["receiptsHKD"]), 2)
        self.assertEqual(len(row["outstandingAfterReceipt"]), 2)
        for receipt, remaining in zip(row["receiptsHKD"], row["outstandingAfterReceipt"]):
            self.assertGreater(Decimal(receipt), 0)
            due -= Decimal(receipt)
            self.assertEqual(due, Decimal(remaining))
            self.assertGreaterEqual(due, 0)
        self.assertEqual(due, 0)
        self.assertEqual(used, Decimal(row["afterFinalReceiptUSD"]))
        self.assertEqual(used - reservation, Decimal(row["afterDeliveryUSD"]))

    def test_downgrade_preserves_cash_and_exposure(self):
        example = EXAMPLE["prefund"]
        row = {k: Decimal(v) for k, v in example.items() if k != "currency"}
        self.assertEqual(row["principal"] * row["multiplier"], row["ceiling"])
        self.assertLessEqual(row["used"], row["ceiling"])
        after = row["principal"] * row["newMultiplier"]
        self.assertGreater(row["used"], after)
        self.assertEqual(row["used"] - after, row["shortfall"])
        self.assertEqual(row["principal"], row["cashAfterDowngrade"])
        self.assertNotEqual(row["ceiling"], row["cashAfterDowngrade"])
