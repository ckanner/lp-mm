import json
from contextlib import redirect_stdout
from decimal import Decimal
from io import BytesIO, StringIO
from pathlib import Path
import unittest
from unittest.mock import patch

from scripts.spot_budget import calculate, main, NoRedirect, read_public

ROW = json.loads((Path(__file__).resolve().parents[1] / "contracts/examples/binance-btcusdt.json").read_text())


class SpotBudgetTest(unittest.TestCase):
    def test_public_requests_only_fetch_expected_symbol(self):
        def payload(value):
            return BytesIO(json.dumps(value).encode())

        symbol = {"symbol": "BTCUSDT", "isSpotTradingAllowed": True, "status": "TRADING",
                  "orderTypes": ["LIMIT"], "filters": [
                      {"filterType": "LOT_SIZE", "minQty": ROW["min_qty"], "stepSize": ROW["step"]},
                      {"filterType": "PRICE_FILTER", "tickSize": ROW["tick"]},
                      {"filterType": "NOTIONAL", "minNotional": ROW["min_notional"]}]}
        book = {"symbol": "BTCUSDT", "bidPrice": ROW["bid"], "askPrice": ROW["ask"]}
        with patch("scripts.spot_budget.build_opener") as opener:
            get = opener.return_value.open
            get.side_effect = [payload({"symbols": [symbol]}), payload(book)]
            with patch("sys.argv", ["budget", "--public"]), redirect_stdout(StringIO()) as output:
                main()
            self.assertIn("5.7265248", output.getvalue())
            self.assertEqual([item.args for item in get.call_args_list], [
                ("https://data-api.binance.vision/api/v3/exchangeInfo?symbol=BTCUSDT",),
                ("https://data-api.binance.vision/api/v3/ticker/bookTicker?symbol=BTCUSDT",)])
            for changed in ({"symbol": "BTCUSD"}, {"status": "BREAK"},
                            {"orderTypes": ["MARKET"]}, {"isSpotTradingAllowed": "false"}):
                get.side_effect = [payload({"symbols": [{**symbol, **changed}]}), payload(book)]
                with self.assertRaises(ValueError):
                    read_public()
            get.side_effect = [payload({"symbols": [symbol]}), payload({**book, "symbol": "OTHER"})]
            with self.assertRaises(ValueError):
                read_public()
        with patch("sys.argv", ["budget"]), redirect_stdout(StringIO()) as output:
            main()
        self.assertIn(ROW["at"], output.getvalue())
        with patch("sys.argv", ["budget", "--order"]), self.assertRaises(SystemExit):
            main()

    def test_minimum_sell_survives_fee_rounding(self):
        result = calculate(ROW)
        self.assertEqual(result["sell_qty"], Decimal("0.00011"))
        self.assertEqual(result["buy_qty"], Decimal("0.00012"))
        self.assertEqual(result["buy_cost"], Decimal("5.7265248"))
        self.assertEqual(result["net_received"], Decimal("0.00011988"))
        self.assertLess(result["sell_qty"] * Decimal("0.999"), result["sell_qty"])
        self.assertEqual(calculate(ROW, fee="0")["buy_qty"], result["sell_qty"])

    def test_venue_and_budget_guards(self):
        for patch in ({"symbol": "OTHER"}, {"step": "0"}, {"bid": "1.23e4"}, {"ask": "NaN"},
                      {"bid": 1.5}, {"ask": "1"}, {"bid": "47721.031"}, {"min_qty": "1"}):
            with self.subTest(patch=patch), self.assertRaises(ValueError):
                calculate({**ROW, **patch})
        with self.assertRaises(ValueError):
            calculate(ROW, fee="1")
        with self.assertRaises(ValueError):
            calculate(ROW, max_cost="5.50")
        with self.assertRaises(ValueError):
            NoRedirect().redirect_request(None, None, 302, "", {}, "https://example.invalid")
