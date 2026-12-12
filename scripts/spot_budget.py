"""Read public BTCUSDT constraints and estimate test inventory. No signed API, no orders."""
from datetime import datetime, timezone
from decimal import Decimal, ROUND_CEILING, ROUND_FLOOR, localcontext
from json import load
from pathlib import Path
import sys
from urllib.request import HTTPRedirectHandler, build_opener

BASE = "https://data-api.binance.vision/api/v3/"
SYMBOL = "BTCUSDT"


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        raise ValueError("Unexpected public endpoint redirect")


def read_public():
    opener = build_opener(NoRedirect())
    # No credentials or account data are read. Keep this allowlist closed.
    def get(route):
        with opener.open(BASE + route + "?symbol=" + SYMBOL, timeout=10) as response:
            return load(response)

    rules = get("exchangeInfo")
    symbol, = rules["symbols"]
    book = get("ticker/bookTicker")
    filters = {f["filterType"]: f for f in symbol["filters"]}
    if symbol["symbol"] != SYMBOL or book["symbol"] != SYMBOL or symbol["isSpotTradingAllowed"] is not True \
            or symbol["status"] != "TRADING" or "LIMIT" not in symbol["orderTypes"]:
        raise ValueError("Spot limit orders unavailable")
    size, price = filters["LOT_SIZE"], filters["PRICE_FILTER"]
    notional = filters.get("NOTIONAL") or filters["MIN_NOTIONAL"]
    return {
        "at": datetime.now(timezone.utc).isoformat(timespec="seconds"), "symbol": SYMBOL,
        "tick": price["tickSize"], "step": size["stepSize"], "min_qty": size["minQty"],
        "min_notional": notional["minNotional"], "bid": book["bidPrice"], "ask": book["askPrice"],
    }


def calculate(row, fee="0.001", max_cost="10"):
    """One isolated example. Ensure the received asset can still fund one minimum sell."""
    if row["symbol"] != SYMBOL:
        raise ValueError("Unexpected instrument")
    with localcontext() as ctx:
        ctx.prec = 192
        def parse(text):
            if not isinstance(text, str) or not text.isascii() or len(text) > 38 or \
                    not all(part.isdigit() for part in text.split(".")) or text.count(".") > 1:
                raise ValueError("Expected plain decimal text")
            return Decimal(text)

        tick, step, lo, minimum, bid, ask = (
            parse(row[key]) for key in ("tick", "step", "min_qty", "min_notional", "bid", "ask"))
        rate, cap = parse(fee), parse(max_cost)
        if min(tick, step, lo, minimum, bid, ask) <= 0 or bid > ask or bid % tick or ask % tick or rate >= 1:
            raise ValueError("Invalid market inputs")

        def units(qty, rounding):
            return (qty / step).to_integral_value(rounding=rounding) * step

        sell = units(max(lo, minimum / bid), ROUND_CEILING)
        buy = units(max(lo, sell / (1 - rate)), ROUND_CEILING)
        received = buy * (1 - rate)
        if units(received, ROUND_FLOOR) < sell or sell * bid < minimum or buy * ask > cap:
            raise ValueError("Cannot demonstrate both sides inside the example budget")
        return {"sell_qty": sell, "buy_qty": buy, "buy_cost": buy * ask, "net_received": received}


def main():
    if sys.argv[1:] == ["--public"]:
        row = read_public()
    elif len(sys.argv) == 1:
        with (Path(__file__).resolve().parents[1] / "contracts/examples/binance-btcusdt.json").open() as f:
            row = load(f)
    else:
        raise SystemExit("usage: python3 scripts/spot_budget.py [--public]")
    print(row["at"], SYMBOL, "仅供小额测试预算参考，不连接账户，不发单")
    print("最低名义额", row["min_notional"], "USDT，数量步长", row["step"], "BTC")
    for key, value in calculate(row).items():
        print(key, format(value, "f"))


if __name__ == "__main__":
    main()
