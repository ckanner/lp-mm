"""Offline T46/T47/T66 review. No transport, credentials or release action.

The caller must independently authenticate every source, authority, role,
timestamp and redacted reference before populating the digest index. A digest
only binds an already reviewed record. It is not a signature.
"""
import argparse
from collections import Counter, defaultdict
from collections.abc import Mapping
from datetime import date, datetime, time, timedelta, timezone
from fractions import Fraction
from hashlib import sha256
from hmac import compare_digest
import json
from pathlib import Path
import re
import sys
from zoneinfo import ZoneInfo, ZoneInfoNotFoundError

UTC = timezone.utc
CEX = {"BINANCE", "BITSTAMP", "KRAKEN"}
FIAT = {"EUR", "USD", "JPY", "SGD", "HKD", "CAD", "AUD", "CHF", "GBP"}
PHASES = ("PREFLIGHT", "T46", "T47", "T66")
BATCHES = ("SAME", "SPLIT")
DAY_RECORDS = {"D3", "SHADOW", "FEED", "CLOSE", "CUT", "BANK", "NO_BANKS", "EXPLANATION"}
SOURCES = {
    "A2": "AUTHORITY", "D1": "AUTHORITY", "D2": "AUTHORITY", "D3": "AUTHORITY",
    "D4": "AUTHORITY", "TASK": "REVIEW", "CASE": "REGRESSION", "BOOK": "LIVE_LEDGER",
    "STATEMENT": ("LIVE_CEX", "LIVE_FIX"), "REVIEW": "REVIEW", "FLOW": "LIVE_LEDGER",
    "CASH": "LIVE_CASH", "SHADOW": "ISOLATED_MONITOR", "FEED": "LIVE_MARKET",
    "BANK": "MANUAL_BANK_BALANCE", "NO_BANKS": "AUTHORITY", "EXPLANATION": "FINANCE",
    "CLOSE": "FINANCE", "CUT": ("LIVE_CEX", "LIVE_FIX"), "CONTROL": "REHEARSAL",
}


class EvidenceError(ValueError):
    """Fail closed with non-sensitive error codes, never raw input."""


def require(test, message):
    if not test:
        raise EvidenceError(message)


def _unique(pairs):
    require(len(dict(pairs)) == len(pairs), "DUPLICATE_KEY")
    return dict(pairs)


def _no_float(_):
    raise EvidenceError("NON_INTEGER_JSON_NUMBER")


def _integer(raw):
    # The standard JSON decoder folds -0 into 0 before validation.
    require(raw != "-0", "NEGATIVE_ZERO")
    return int(raw)


def load_pack(path):
    try:
        data = json.loads(Path(path).read_text(encoding="utf-8"), object_pairs_hook=_unique,
                          parse_int=_integer, parse_float=_no_float, parse_constant=_no_float)
        require(type(data) is dict, "OBJECT_REQUIRED")
        return data
    except EvidenceError:
        raise
    except (TypeError, ValueError, OSError, RecursionError):
        raise EvidenceError("INVALID_INPUT") from None


def proof_digest(pack, record):
    """Canonical digest for an independent witness, never a trust decision."""
    try:
        material = {key: pack[key] for key in ("entity", "candidate", "batch")}
        material["record"] = record
        body = json.dumps(material, sort_keys=True, separators=(",", ":"), ensure_ascii=False, allow_nan=False)
        return sha256(body.encode("utf-8")).hexdigest()
    except (TypeError, KeyError, ValueError, RecursionError):
        raise EvidenceError("INVALID_PROOF") from None


def fields(row, names):
    require(type(row) is dict and set(row) == set(names.split()), "FIELDS")
    return row


def text(value, pattern=r"[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}"):
    require(type(value) is str and re.fullmatch(pattern, value), "INVALID_IDENTIFIER")
    return value


def build(value):
    return text(value, r"(?:[a-f0-9]{40}|[a-f0-9]{64})")


def integer(value, minimum=0):
    require(type(value) is int and value >= minimum, "INVALID_COUNT")
    return value


def rows(values, minimum=1):
    require(type(values) is list and len(values) >= minimum, "MISSING_ROWS")
    return values


def aliases(values, minimum=1):
    result = {text(x) for x in rows(values, minimum)}
    require(len(result) == len(values), "DUPLICATE_ALIAS")
    return result


def stamp(raw):
    text(raw, r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,6})?Z")
    return datetime.fromisoformat(raw[:-1] + "+00:00")


def business_cut(day, cut, zone):
    """Return the single UTC instant at a local business-day boundary."""
    wall = datetime.combine(day, cut, zone)
    instant = wall.astimezone(UTC)
    require(instant.astimezone(zone) == wall and wall.utcoffset() == wall.replace(fold=1).utcoffset(),
            "AMBIGUOUS_CUT")
    return instant


def pair(raw):
    text(raw, r"[A-Z][A-Z0-9]{1,11}/[A-Z][A-Z0-9]{1,11}")
    base, quote = raw.split("/")
    require(base != quote, "INVALID_PAIR")
    return base, quote


def asset(raw):
    return text(raw, r"[A-Z][A-Z0-9]{1,11}")


def unit(symbol):
    return 0 if symbol == "JPY" else 2 if symbol in FIAT else 18


def amount(raw, currency="", *, signed=False, positive=False):
    require(type(raw) is str and re.fullmatch(r"-?(0|[1-9][0-9]*)(?:\.[0-9]{1,18})?", raw), "DECIMAL_TEXT")
    whole, _, fraction = raw.removeprefix("-").partition(".")
    require(len(whole) + len(fraction) <= 38 and len(fraction) <= unit(currency), "PRECISION")
    value = Fraction(raw)
    require(not raw.startswith("-") or signed and value < 0, "SIGN")
    require(not positive or value > 0, "POSITIVE")
    return value


def cash(symbol, qty, price, buy):
    scale = 10 ** unit(symbol)
    n = qty * price * scale
    return Fraction(-(-n // 1) if buy else n // 1, scale)


def execution_key(x):
    """Compare exact values despite source formatting or out-of-order pages."""
    fields(x, "venue account pair side session order status quantity fills")
    base, quote = pair(x["pair"])
    details = []
    for fill in rows(x["fills"]):
        fields(fill, "fill at quantity price gross feeAsset fee")
        details.append((text(fill["fill"]), stamp(fill["at"]), amount(fill["quantity"], base, positive=True),
                        amount(fill["price"], positive=True), amount(fill["gross"], quote, positive=True),
                        asset(fill["feeAsset"]), amount(fill["fee"], fill["feeAsset"], signed=True)))
    return (text(x["venue"]), text(x["account"]), x["pair"], text(x["side"]), x["session"], text(x["order"]),
            text(x["status"]), amount(x["quantity"], base, positive=True), sorted(details))


def market_scope(a, enabled, initial, broker):
    """Apply the same A2 product and currency rules at T42 and live review."""
    markets = {}
    for item in rows(a["markets"]):
        fields(item, "venue pairs")
        site = text(item["venue"])
        require(site not in markets, "DUPLICATE_MARKET")
        products = {x for x in rows(item["pairs"]) if pair(x)}
        require(len(products) == len(item["pairs"]), "A2_MARKETS")
        markets[site] = products
    require(enabled <= markets.keys() <= CEX | {broker}, "A2_MARKETS")
    fiat, anchors = {}, {}
    for item in rows(a["fiat"]):
        fields(item, "pair spot fx anchor")
        symbol = item["pair"]
        require(symbol not in fiat, "DUPLICATE_FIAT")
        base, currency = pair(symbol)
        spot, fx = item["spot"], item["fx"]
        require(currency in FIAT and base not in FIAT, "A2_FIAT")
        anchor = asset(item["anchor"])
        require(anchor not in FIAT and (spot is None) == (anchor == base), "A2_ANCHOR")
        anchors[symbol] = anchor
        if spot is not None:
            require(pair(spot) == (base, anchor) and any(spot in markets[s] for s in initial), "A2_SPOT")
        # Match PAIR-04 and the approved split rule in catalog.conversion.
        expected_fx = None if currency == "USD" else (
            currency + "/USD" if currency in {"EUR", "GBP", "AUD"} else "USD/" + currency)
        require(fx == expected_fx, "A2_FX")
        fiat[symbol] = (spot, fx)
    require(markets[broker] == {fx for _, fx in fiat.values() if fx}, "A2_RATES")
    return markets, fiat, anchors


# Content checks shared by formal review and isolated synthetic exercises.
# These routines have no access to provenance, approval or release state.
def observation_windows(first, cut, zone):
    cuts = [business_cut(first + timedelta(days=i), cut, zone) for i in range(6)]
    return {(first + timedelta(days=i)).isoformat(): (cuts[i], cuts[i+1]) for i in range(5)}


def feed_activity(products, samples, calendar):
    require(type(samples) is dict and set(samples) == products, "MISSING_PRODUCT_FEED")
    active = {symbol for symbol, count in samples.items() if integer(count) > 0}
    if active != products:
        text(calendar)
    else:
        require(calendar is None, "CLOSED_MARKET")
    return active


def shadow_isolated(x):
    integer(x["simulatedOrders"], 1)
    require(x["productionRoute"] == "BLOCKED" and integer(x["productionSends"]) ==
            integer(x["realOrders"]) == integer(x["gaps"]) == 0, "SHADOW_NOT_ISOLATED")


def advance_cursor(cursor, site, entry):
    before, after = text(entry["fromCursor"]), text(entry["toCursor"])
    require(site not in cursor or cursor[site] == before, "CURSOR_GAP")
    cursor[site] = after


def external_balance(site, balance):
    currency = balance["asset"]
    value = amount(balance["actual"], currency, signed=balance["field"] == "POSITION")
    if site in CEX:
        require(value == amount(balance["available"], currency) + amount(balance["frozen"], currency),
                "FREE_FROZEN")
    return value


def balance_result(actual, ledger, tolerance, currency):
    delta = actual - amount(ledger, currency, signed=True)
    return delta, "MATCH" if not delta else "TOLERATED" if abs(delta) <= tolerance else "DIFFERENCE"


def reconciliation_flags(x):
    require(x["autoAdjusted"] is False and x["brokerPositionChecked"] is True
            and x["marginChecked"] is True, "OPEN_RECONCILIATION")


def reconciliation_runs(x, start, end, order_minutes, banks):
    checks = {"RECON-%02d" % n for n in range(1, 9)}
    if banks:
        checks.add("RECON-09")
    runs = x["runs"]
    require(type(runs) is dict and set(runs) == checks, "RECON_COVERAGE")
    release = {stamp(v) for v in rows(x["deployments"], 0)}
    require(len(release) == len(x["deployments"]) and all(start < v <= end for v in release), "DEPLOYMENT_WINDOW")
    for code, snapshots in runs.items():
        expected = {end}
        if code in {"RECON-01", "RECON-02", "RECON-05", "RECON-06", "RECON-07"}:
            step = timedelta(minutes=order_minutes if code == "RECON-02" else 60)
            at = start + step
            while at < end:
                expected.add(at)
                at += step
        if code == "RECON-04":
            expected |= release
        actual = {stamp(v) for v in rows(snapshots)}
        require(len(actual) == len(snapshots) and expected <= actual and
                all(start < at <= end for at in actual), "RECON_FREQUENCY")
    return checks


def settlement_totals(items, buckets):
    covered = set()
    for item in rows(items):
        fields(item, "party asset owed applied openIn payable delivered openOut principal paid frozen eligible reserved corrections used debit credit")
        key = text(item["party"]), asset(item["asset"])
        require(key in buckets and key not in covered, "RECON_BUCKET")
        covered.add(key)
        v = {k: amount(raw, key[1], signed=k == "corrections") for k, raw in item.items() if k not in ("party", "asset")}
        require(v["owed"] - v["applied"] == v["openIn"] and v["payable"] - v["delivered"] == v["openOut"]
                and v["principal"] - v["paid"] - v["frozen"] == v["eligible"]
                and v["reserved"] + v["corrections"] == v["used"] and v["debit"] == v["credit"],
                "UNBALANCED")
    require(covered == buckets, "SETTLEMENT_COVERAGE")


def leg_buys(buy, product, currency, fx):
    # For a reversed FX cross the customer direction is inverted.
    return buy != (fx and product.startswith(currency + "/"))


class Package:
    def __init__(self, raw, candidate, batch, phase, now, trusted):
        fields(raw, "candidate batch phase entity records")
        require(build(candidate) == raw["candidate"] and batch in BATCHES and raw["batch"] == batch
                and phase in PHASES and raw["phase"] == phase, "SCOPE")
        require(isinstance(now, datetime) and now.utcoffset() is not None, "CLOCK")
        require(isinstance(trusted, Mapping) and trusted, "INDEPENDENT_INDEX_REQUIRED")
        self.now, self.candidate, self.batch, self.phase = now, candidate, batch, phase
        self.entity = text(raw["entity"])
        self.ids, self.seen, self.data = set(), defaultdict(set), defaultdict(list)
        self.counts, self.shadow, self.recon = {}, [], []
        self.accounts, self.balances, self.unresolved = {}, Counter(), {}
        self.daily_digests, self.active_products = [], set()
        self.last_day_evidence = None
        self.previous_release = None
        for entry in rows(raw["records"]):
            fields(entry, "id kind source actor at body")
            name = text(entry["id"])
            require(name not in self.ids, "DUPLICATE_PROOF")
            self.ids.add(name)
            accepted = trusted.get(name)
            require(type(accepted) is str and re.fullmatch(r"[a-f0-9]{64}", accepted)
                    and compare_digest(accepted, proof_digest(raw, entry)), "UNTRUSTED_PROOF")
            kind = text(entry["kind"])
            source = SOURCES.get(kind)
            require(source and entry["source"] in ((source,) if isinstance(source, str) else source), "SOURCE")
            text(entry["actor"])
            require(stamp(entry["at"]) <= now, "FUTURE_EVIDENCE")
            if kind in DAY_RECORDS:
                self.daily_digests.append(accepted)
                self.last_day_evidence = max(self.last_day_evidence or stamp(entry["at"]), stamp(entry["at"]))
            self.data[kind].append(entry)
        self.scope()

    def add(self, group, key):
        require(key not in self.seen[group], "DUPLICATE_" + group)
        self.seen[group].add(key)
        return key

    def take(self, kind):
        return rows(self.data.pop(kind, []))

    def one(self, kind, keys):
        items = self.take(kind)
        require(len(items) == 1, "EXPECTED_ONE_" + kind)
        fields(items[0]["body"], keys)
        return items[0]

    def scope(self):
        a2 = self.one("A2", "initial third broker markets fiat")
        a = a2["body"]
        self.approved = stamp(a2["at"])
        self.a2 = a2["id"]
        self.initial = aliases(a["initial"], 2)
        self.third = text(a["third"])
        self.broker = text(a["broker"])
        require(len(self.initial) == 2 and "BINANCE" in self.initial and self.initial | {self.third} == CEX
                and self.broker not in CEX | {"LOCAL"}, "A2_VENUES")
        self.enabled = self.initial | {self.broker}
        if self.batch == "SAME" or self.phase == "T66":
            self.enabled.add(self.third)
        self.markets, self.fiat, self.anchors = market_scope(a, self.enabled, self.initial, self.broker)

    def dependencies(self, target):
        needed = {"INITIAL": {"T20", "T44", "T45"},
                  "DAYS": {"T20", "T43", "T45"} | ({"T65"} if self.batch == "SAME" else set()),
                  "THIRD": {"T65", "T44", "T45", "T46", "T47" if self.batch == "SAME" else "T49"}}[target]
        complete, builds = {}, {}
        for row in self.take("TASK"):
            item = fields(row["body"], "task candidate result reference")
            task = self.add("TASK", text(item["task"]))
            self.add("TASK_REF", text(item["reference"]))
            require(task in needed and item["result"] == "PASS", "PREREQUISITE")
            builds[task] = build(item["candidate"])
            if not (target == "THIRD" and self.batch == "SPLIT" and task in {"T46", "T49"}):
                require(builds[task] == self.candidate, "TASK_CANDIDATE")
            complete[task] = stamp(row["at"])
        require(set(complete) == needed, "PREREQUISITE")
        if "T49" in complete:
            require(builds["T49"] == builds["T46"] and complete["T49"] >= complete["T46"], "INITIAL_RELEASE")
            self.previous_release = complete["T49"]
        self.ready = max(self.approved, *complete.values())
        self.day_ready = self.ready
        if target == "THIRD" and self.batch == "SAME":
            # T47 already includes the third venue. Its observation records
            # precede the T47 sign-off, not the T66 financial authorization.
            self.day_ready = max(self.approved, complete["T65"], complete["T45"])
            if self.phase == "T66":
                require(self.last_day_evidence is not None and self.last_day_evidence <= complete["T47"],
                        "OBSERVATIONS_AFTER_SIGNOFF")

    def authorization(self):
        d1 = self.one("D1", "target start until stoppedAt executor compliance funding inventory margin fees losses stopRule routes")
        d2 = self.one("D2", "target start until reviewer fiatTargets")
        a, b = d1["body"], d2["body"]
        self.target = a["target"]
        require(self.target in {"INITIAL", "THIRD"} and self.target == b["target"], "TARGET")
        require(self.phase == "PREFLIGHT" or self.phase == {"INITIAL": "T46", "THIRD": "T66"}[self.target], "TARGET")
        self.dependencies(self.target)
        for name in ("executor", "compliance", "funding", "inventory", "margin", "fees", "losses", "stopRule"):
            text(a[name])
        self.executor, self.reviewer = a["executor"], text(b["reviewer"])
        require(self.executor != self.reviewer, "SELF_APPROVAL")
        floor = max(self.approved, self.previous_release or self.approved)
        require(stamp(d1["at"]) >= floor and stamp(d2["at"]) >= floor, "AUTHORITY_ORDER")
        self.start = max(self.ready, stamp(d1["at"]), stamp(d2["at"]), stamp(a["start"]), stamp(b["start"]))
        self.until = min(stamp(a["until"]), stamp(b["until"]))
        if a["stoppedAt"] is not None:
            stopped = stamp(a["stoppedAt"])
            require(stopped <= self.now, "INVALID_STOP")
            self.until = min(self.until, stopped)
        require(self.start < self.until, "NO_WINDOW")
        self.sites = {self.third} if self.target == "THIRD" else self.initial | {self.broker}
        self.routes, scopes = {}, {}
        for rule in rows(a["routes"]):
            fields(rule, "venue account pair minimum minimumSource maxNotional sides orderScope fillScope")
            site, account, symbol = text(rule["venue"]), text(rule["account"]), rule["pair"]
            base, quote = pair(symbol)
            require(site in self.sites and symbol in self.markets[site], "UNAUTHORIZED_PRODUCT")
            require(self.accounts.setdefault(site, account) == account, "ACCOUNT_SCOPE")
            text(rule["minimumSource"])
            sides = aliases(rule["sides"])
            require(sides <= {"BUY", "SELL"}, "SIDE")
            scope = (rule["orderScope"], rule["fillScope"])
            require(set(scope) <= {"ACCOUNT", "PAIR", "SESSION", "SESSION_PAIR"}
                    and scopes.setdefault((site, account), scope) == scope, "IDENTIFIER_SCOPE")
            key = self.add("ROUTE", (site, account, symbol))
            self.routes[key] = (amount(rule["minimum"], base, positive=True),
                                amount(rule["maxNotional"], quote, positive=True), sides, scope)
        require({site for site, _, _ in self.routes} == self.sites, "MISSING_VENUE")
        targets = b["fiatTargets"]
        require(type(targets) is dict and set(targets) == (set(self.fiat) if self.target == "INITIAL" else set()),
                "D2_FIAT_TARGETS")
        self.targets = {k: integer(v, 1) for k, v in targets.items()}
        if self.target == "INITIAL":
            approved = {p for site, _, p in self.routes if site == self.broker}
            spots = {p for site, _, p in self.routes if site != self.broker}
            require(approved == self.markets[self.broker] and
                    all(spot is None or spot in spots for spot, _ in self.fiat.values()), "D1_ROUTE_COVERAGE")
            allowed = {}
            for (site, _, product), (_, _, sides, _) in self.routes.items():
                allowed.setdefault((site == self.broker, product), set()).update(sides)
            for symbol, (spot, fx) in self.fiat.items():
                counter = pair(symbol)[1]
                feasible = any(all(("BUY" if leg_buys(buy, product, counter, is_fx) else "SELL")
                                   in allowed[is_fx, product]
                                   for is_fx, product in ((False, spot), (True, fx)) if product)
                               for buy in (True, False))
                require(feasible, "D1_LEG_DIRECTION")
        if self.phase == "PREFLIGHT":
            self.in_window(self.now)

    def in_window(self, moment):
        require(self.start <= moment < self.until, "OUTSIDE_AUTHORIZATION")

    def ticket(self, local, external, checked):
        require(local["actor"] == self.executor, "EXECUTOR")
        book = fields(local["body"], "submittedAt clientOrder journal execution")
        statement = fields(external["body"], "reference execution")
        self.add("STATEMENT_LINE", text(statement["reference"]))
        self.add("JOURNAL", text(book["journal"]))
        start = stamp(book["submittedAt"])
        self.in_window(start)
        x = book["execution"]
        key = execution_key(x)
        require(key == execution_key(statement["execution"]), "EXECUTION_MISMATCH")
        site, account, symbol = x["venue"], x["account"], x["pair"]
        route = site, account, symbol
        require(route in self.routes, "UNAUTHORIZED_ROUTE")
        minimum, limit, sides, scopes = self.routes[route]
        require(x["side"] in sides and x["status"] == "FILLED", "UNCONFIRMED")
        require(external["source"] == ("LIVE_FIX" if site == self.broker else "LIVE_CEX"), "WRONG_SOURCE")
        require((x["session"] is not None) == any("SESSION" in s for s in scopes), "SESSION_SCOPE")
        if x["session"] is not None:
            text(x["session"])

        def scoped(scope, identifier):
            return (site, account, symbol if "PAIR" in scope else None,
                    x["session"] if "SESSION" in scope else None, text(identifier))

        self.add("ORDER", scoped(scopes[0], x["order"]))
        self.add("CLIENT_ORDER", (site, account, text(book["clientOrder"])))
        quantity = key[-2]
        quantity_sum, notional = Fraction(), Fraction()
        captured = min(stamp(local["at"]), stamp(external["at"]))
        require(max(stamp(local["at"]), stamp(external["at"])) <= checked, "UNCHECKED")
        for fill, observed, qty, price, gross, _, _ in key[-1]:
            self.add("FILL", scoped(scopes[1], fill))
            self.in_window(observed)
            require(start <= observed <= captured, "FILL_TIME")
            require(qty * price == gross, "GROSS")
            quantity_sum += qty
            notional += gross
        require(quantity_sum == quantity and quantity >= minimum and notional <= limit, "VOLUME_OR_LIMIT")
        if quantity == minimum:
            key = site + ":" + symbol if site == self.broker else site
            self.counts[key] = self.counts.get(key, 0) + 1
        return {"pair": symbol, "side": x["side"], "qty": quantity, "start": start,
                "minimum": quantity == minimum, "venue": site}

    def flow(self, order, payment, checked, tickets):
        x = fields(order["body"], "trade party pair side at quantity price amount rounding roundingAccount anchorVersion anchorAsset stable anchorRate usdBridge spotRatio spot fx")
        y = fields(payment["body"], "trade party mode inAsset paid receipt outAsset delivered delivery released")
        trade, party = text(x["trade"]), text(x["party"])
        self.add("CUSTOMER_TRADE", (party, trade))
        require((trade, party) == (y["trade"], y["party"]) and order["actor"] == self.executor, "FLOW_OWNER")
        executed = stamp(x["at"])
        self.in_window(executed)
        require(executed <= stamp(order["at"]) <= checked and executed <= stamp(payment["at"]) <= checked, "FLOW_TIME")
        require(x["side"] in {"BUY", "SELL"} and x["pair"] in self.targets, "FLOW_INSTRUMENT")
        buy = x["side"] == "BUY"
        base, counter = pair(x["pair"])
        q, p = amount(x["quantity"], base, positive=True), amount(x["price"], positive=True)
        total = amount(x["amount"], counter, positive=True)
        require(total == cash(counter, q, p, buy) and amount(x["rounding"], signed=True) ==
                (total - q * p if buy else q * p - total), "CASH_ROUNDING")
        text(x["roundingAccount"])
        text(x["anchorVersion"])
        require(x["anchorAsset"] == self.anchors[x["pair"]], "UNAPPROVED_ANCHOR")
        stable = amount(x["stable"], positive=True)
        anchor = amount(x["anchorRate"], positive=True)
        bridge = amount(x["usdBridge"], positive=True)
        spot, fx = self.fiat[x["pair"]]
        if spot is None:
            require(stable == q and x["spotRatio"] is None, "STABLE_QUANTITY")
        else:
            ratio = Fraction(text(x["spotRatio"], r"[1-9][0-9]{0,151}(?:/[1-9][0-9]{0,151})?"))
            if fx is not None:
                require(stable == Fraction(round(q * ratio * 10**18), 10**18), "QUOTED_SPOT_RATIO")
        if fx is not None:
            require(bridge == Fraction(round(stable * anchor * 10**18), 10**18), "USD_BRIDGE")
        else:
            require(bridge == total, "USD_AMOUNT")
            if spot is not None:
                require(stable == Fraction(round(total / anchor * 10**18), 10**18), "ANCHOR_CONVERSION")
        incoming, outgoing = ((counter, total), (base, q)) if buy else ((base, q), (counter, total))
        require((y["inAsset"], amount(y["paid"], incoming[0])) == incoming
                and (y["outAsset"], amount(y["delivered"], outgoing[0])) == outgoing
                and y["mode"] in {"CREDIT", "DEPOSIT"} and y["released"] is True, "SETTLEMENT")
        for ref in (y["receipt"], y["delivery"]):
            self.add("CASH_REFERENCE", text(ref))
        for product, leg in zip(self.fiat[x["pair"]], ("spot", "fx")):
            link = x[leg]
            if product is None:
                require(link is None, "UNEXPECTED_LEG")
                continue
            require(link in tickets, "MISSING_LEG")
            ticket = tickets[link]
            self.add("ALLOCATED_TICKET", link)
            require(ticket["pair"] == product and executed <= ticket["start"]
                    and (ticket["venue"] == self.broker) == (leg == "fx"), "LEG_SOURCE")
            opposite = leg == "fx" and product.startswith(counter + "/")
            require((ticket["side"] == "BUY") == leg_buys(buy, product, counter, leg == "fx"), "LEG_DIRECTION")
            expected = q if leg == "spot" else total if opposite else bridge
            require(ticket["qty"] == expected, "LEG_QUANTITY")
        return x["pair"]

    def trades(self):
        review = self.one("REVIEW", "orders flows unexplained")
        checked = stamp(review["at"])
        require(review["actor"] == self.reviewer and integer(review["body"]["unexplained"]) == 0, "REVIEWER")
        def matched(name, first, second):
            left = {r["id"]: r for r in self.data.pop(first, [])}
            right = {r["id"]: r for r in self.data.pop(second, [])}
            for links in rows(review["body"][name], 0):
                fields(links, "internal external")
                one, two = text(links["internal"]), text(links["external"])
                require(one in left and two in right, "BROKEN_MATCH")
                yield left.pop(one), right.pop(two)
            require(not left and not right, "UNREVIEWED_ROWS")

        tickets = {book["id"]: self.ticket(book, ext, checked) for book, ext in matched("orders", "BOOK", "STATEMENT")}
        expected = {site: 200 for site in self.sites if site != self.broker}
        if self.broker in self.sites:
            expected.update({self.broker + ":" + p: 20 for p in self.markets[self.broker]})
        require(all(self.counts.get(k, 0) >= target for k, target in expected.items()), "MINIMUM_COVERAGE")
        full = Counter(self.flow(flow, paid, checked, tickets) for flow, paid in matched("flows", "FLOW", "CASH"))
        require(all(full[k] >= v for k, v in self.targets.items()), "FIAT_COVERAGE")
        require(all(t["minimum"] or k in self.seen["ALLOCATED_TICKET"] for k, t in tickets.items()), "EXTRA_ORDER")
        self.counts.update({"FIAT:" + k: v for k, v in full.items()})

    def regression(self):
        # Fixed normalized scenario outputs are not evidence of a live order.
        # These include failures that must never be injected in production.
        expected = {
            "L01": {"costEUR": "12500", "payEUR": "12512.50", "buyBTC": "0.2", "sellEUR": "12512.50", "receivedUSD": "14014"},
            "L02": {"payJPY": "1051050", "multiply": True, "fractionRejected": True},
            "L03": {"payUSD": "7007.00", "spot": True, "fx": False, "usdVisible": True},
            "L04": {"spotOnly": "QUERY_FX", "fxOnly": "QUERY_SPOT", "held": True, "resent": False},
            "L05": {"EUR": "CLOSED", "JPY": "CLOSED", "USD": "INDEPENDENT", "USDT": "INDEPENDENT"},
            "L06": {"sellBTC": "0.2", "buyEUR": "12475.29", "unitEUR": "62376.45", "receiveEUR": "12475.29"},
            "L07": {"long": "HALT_INCREASE", "short": "HALT_INCREASE", "reduce": True, "alert": True, "recovered": True},
            "L08": {"spot": False, "fx": True, "buyUSDT": "10.03", "payEUR": "9.03",
                    "assignedTail": "0.003", "partialRelease": False},
        }
        for row in self.take("CASE"):
            x = fields(row["body"], "case trace observed")
            case = self.add("CASE", text(x["case"]))
            self.add("TRACE", text(x["trace"]))
            require(case in expected and type(x["observed"]) is dict and set(x["observed"]) == set(expected[case]),
                    "REGRESSION_CASE")
            for k, v in expected[case].items():
                actual = x["observed"][k]
                if type(v) is str and v[0].isdigit():
                    currency = k[-3:] if k[-3:] in FIAT else ""
                    require(amount(actual, currency) == Fraction(v), "REGRESSION_AMOUNT")
                else:
                    require(type(actual) is type(v) and actual == v, "REGRESSION_RESULT")
        require(self.seen["CASE"] == set(expected), "L01_L08_COVERAGE")

    def schedule(self):
        d3 = self.one("D3", "zone cut shadowStart reconStart orderMinutes buckets finance isolation banks external")
        x = d3["body"]
        text(x["isolation"])
        self.finance = text(x["finance"])
        if self.previous_release:
            require(stamp(d3["at"]) >= self.previous_release, "STALE_OBSERVATION_AUTHORITY")
        zone = ZoneInfo(text(x["zone"], r"[A-Za-z0-9_+-]+(?:/[A-Za-z0-9_+-]+)*"))
        cut = time.fromisoformat(text(x["cut"], r"[0-9]{2}:[0-9]{2}"))
        self.order_minutes = integer(x["orderMinutes"], 1)
        require(self.order_minutes <= 1440, "RECON_INTERVAL")
        self.buckets = set()
        for key in rows(x["buckets"]):
            fields(key, "party asset")
            self.buckets.add(self.add("BUCKET", (text(key["party"]), asset(key["asset"]))))
        self.windows = {}
        # Five local business dates per stream. DST days can span 23 or
        # 25 hours. A missing or ambiguous cutoff must be resolved upstream.
        for kind, key in (("SHADOW", "shadowStart"), ("CLOSE", "reconStart")):
            first = date.fromisoformat(text(x[key], r"[0-9]{4}-[0-9]{2}-[0-9]{2}"))
            days = observation_windows(first, cut, zone)
            require(min(v[0] for v in days.values()) >= max(self.day_ready, stamp(d3["at"]))
                    and max(v[1] for v in days.values()) <= self.now, "INCOMPLETE_WINDOW")
            self.windows[kind] = days

        self.balance_scope(x)

    def balance_scope(self, d3):
        self.internal_positions, self.bank_scope = {}, {}
        for bucket in rows(d3["external"]):
            fields(bucket, "venue account asset field tolerance")
            site = text(bucket["venue"])
            key = site, text(bucket["account"]), asset(bucket["asset"]), bucket["field"]
            require(site in self.enabled and key not in self.internal_positions
                    and key[3] in ({"POSITION", "MARGIN"} if site == self.broker else {"BALANCE"}), "BALANCE_SCOPE")
            require(self.accounts.setdefault(site, key[1]) == key[1], "ACCOUNT_SCOPE")
            self.internal_positions[key] = amount(bucket["tolerance"], key[2])
        required = {(s, "BALANCE") for s in self.enabled - {self.broker}}
        required |= {(self.broker, "POSITION"), (self.broker, "MARGIN")}
        require({(s, k) for s, _, _, k in self.internal_positions} == required, "BALANCE_SCOPE")
        for site in self.enabled:
            # Mirror the ledger mapping by currency. Broker margin cannot
            # substitute for either currency of an active FX position.
            field = "POSITION" if site == self.broker else "BALANCE"
            currencies = {asset for s, _, asset, k in self.internal_positions if s == site and k == field}
            require(all(set(pair(symbol)) <= currencies for symbol in self.markets[site]), "UNMAPPED_ASSET")
        for item in rows(d3["banks"], 0):
            fields(item, "account asset tolerance")
            key = text(item["account"]), asset(item["asset"])
            require(key[1] in FIAT and key not in self.bank_scope and key[0] not in self.accounts.values(),
                    "BANK_SCOPE")
            self.bank_scope[key] = amount(item["tolerance"], key[1])
        self.bank_proofs = {r["id"]: r for r in self.data.pop("BANK", [])}
        if not self.bank_scope:
            signed = self.one("NO_BANKS", "reason register")
            require(signed["body"]["reason"] == "NO_ENABLED_BANKS"
                    and stamp(signed["at"]) <= min(w[0] for w in self.windows["CLOSE"].values()), "BANK_SCOPE")
            text(signed["body"]["register"])
            if self.previous_release:
                require(stamp(signed["at"]) >= self.previous_release, "STALE_BANK_AUTHORITY")
        self.explanations = {r["id"]: r for r in self.data.pop("EXPLANATION", [])}

    def balance(self, raw, actual, tolerance, currency, check, findings):
        # A signed tolerance applies to third-party balances only. Even a
        # tolerated difference stays visible in the independent roll-up.
        delta, status = balance_result(actual, raw["ledger"], tolerance, currency)
        require(amount(raw["delta"], currency, signed=True) == delta, "BALANCE_DELTA")
        require(raw["state"] == status, "BALANCE_RESULT")
        self.balances[check + ":" + status] += 1
        if status == "DIFFERENCE":
            fid = text(raw["finding"])
            require(fid not in findings, "REUSED_FINDING")
            findings[fid] = check, raw["account"], currency, delta
        else:
            require(raw["finding"] is None, "UNEXPECTED_FINDING")

    def verify_balances(self, report, actual):
        day = report["body"]
        outstanding = {}
        for x in rows(day["external"]):
            fields(x, "venue account asset field ledger delta state finding")
            key = x["venue"], x["account"], x["asset"], x["field"]
            require(key in actual, "NO_EXTERNAL_DATA")
            value = actual.pop(key)
            self.balance(x, value, self.internal_positions[key], key[2],
                         "RECON-08" if key[0] == self.broker else "RECON-03", outstanding)
        require(not actual, "UNREVIEWED_BALANCE")
        checked = set()
        for x in rows(day["banks"], 0):
            fields(x, "account asset source ledger delta state finding")
            key = x["account"], x["asset"]
            src = x["source"]
            require(key in self.bank_scope and key not in checked and src in self.bank_proofs, "NO_BANK_DATA")
            bank = self.bank_proofs.pop(src)
            data = fields(bank["body"], "account asset cut actual reference")
            self.add("SOURCE_REFERENCE", text(data["reference"]))
            require((data["account"], data["asset"]) == key and stamp(data["cut"]) == stamp(day["end"])
                    and stamp(day["end"]) <= stamp(bank["at"]) <= stamp(report["at"]), "BANK_CUT")
            self.balance(x, amount(data["actual"], key[1], signed=True), self.bank_scope[key], key[1],
                         "RECON-09", outstanding)
            checked.add(key)
        require(checked == self.bank_scope.keys(), "MISSING_BANK")
        return outstanding

    def explanations_for(self, report, checks, external):
        for x in rows(report["body"]["findings"], 0):
            fields(x, "id check object asset delta state")
            fid, code = self.add("FINDING", text(x["id"])), x["check"]
            text(x["object"])
            require(code in checks | {"SETTLEMENT"} and x["state"] == "DIFFERENCE", "UNAVAILABLE_OR_INVALID")
            if code in {"RECON-03", "RECON-08", "RECON-09"}:
                currency = asset(x["asset"])
                require(external.pop(fid, None) == (code, x["object"], currency,
                        amount(x["delta"], currency, signed=True)), "MISATTRIBUTED_DIFFERENCE")
            else:
                amount(x["delta"], asset(x["asset"]), signed=True)
            self.unresolved[(report["id"], fid)] = stamp(report["at"])
        require(not external, "UNREPORTED_DIFFERENCE")

    def followups(self):
        for row in self.explanations.values():
            x = fields(row["body"], "report finding owner reason evidence followup state")
            key = text(x["report"]), text(x["finding"])
            require(row["actor"] == self.finance and x["state"] == "VERIFIED" and key in self.unresolved
                    and self.unresolved[key] <= stamp(row["at"]), "INVALID_EXPLANATION")
            text(x["owner"])
            text(x["reason"])
            text(x["evidence"])
            text(x["followup"])
            del self.unresolved[key]
        require(not self.unresolved, "UNEXPLAINED_DIFFERENCE")

    def day_sources(self, kind, record, sources, cursor):
        day = record["body"]["day"]
        start, end = self.windows[kind][day]
        captured = stamp(record["at"])
        x = record["body"]
        require((stamp(x["start"]), stamp(x["end"])) == (start, end) and end <= captured
                and x["loadIsolated"] is True, "DAY_BOUNDARY_OR_LOAD")
        self.add("DAY_LOG", text(x["log"]))
        coverage, observed = set(), {}
        active_feed = False
        for ref in aliases(x["sources"]):
            require(ref in sources, "MISSING_EXTERNAL_REFERENCE")
            row = sources.pop(ref)
            keys = "day venue start end products reference"
            market = kind == "SHADOW"
            entry = fields(row["body"], keys + (" samples calendar" if market else " fromCursor toCursor balances"))
            site = entry["venue"]
            require(site in self.enabled and site not in coverage and entry["day"] == day
                    and (stamp(entry["start"]), stamp(entry["end"])) == (start, end)
                    and end <= stamp(row["at"]) <= captured, "SOURCE_CUT")
            require(set(rows(entry["products"])) == self.markets[site]
                    and len(entry["products"]) == len(self.markets[site]), "SOURCE_COVERAGE")
            self.add("SOURCE_REFERENCE", text(entry["reference"]))
            coverage.add(site)
            if market:
                for product in feed_activity(self.markets[site], entry["samples"], entry["calendar"]):
                    self.active_products.add((site, product))
                    active_feed = True
            else:
                require(row["source"] == ("LIVE_FIX" if site == self.broker else "LIVE_CEX"), "STATEMENT_SOURCE")
                advance_cursor(cursor, site, entry)
                for balance in rows(entry["balances"]):
                    fields(balance, "account asset field actual" + (" available frozen" if site in CEX else ""))
                    key = site, balance["account"], balance["asset"], balance["field"]
                    require(key in self.internal_positions and key not in observed, "BALANCE_EVIDENCE")
                    observed[key] = external_balance(site, balance)
        if kind == "CLOSE":
            require(observed.keys() == self.internal_positions.keys(), "NO_EXTERNAL_DATA")
        require(coverage == self.enabled and (kind != "SHADOW" or active_feed), "MISSING_VENUE_DAY")

        return observed

    def reconcile(self, row, observed):
        x = row["body"]
        start, end = self.windows["CLOSE"][x["day"]]
        require(row["actor"] == self.finance, "OPEN_RECONCILIATION")
        reconciliation_flags(x)
        checks = reconciliation_runs(x, start, end, self.order_minutes, bool(self.bank_scope))
        differences = self.verify_balances(row, observed)
        self.explanations_for(row, checks, differences)
        settlement_totals(x["settlement"], self.buckets)

    def days(self):
        self.schedule()
        for kind, proof, output in (("SHADOW", "FEED", self.shadow), ("CLOSE", "CUT", self.recon)):
            sources = {r["id"]: r for r in self.take(proof)}
            cursor, daily = {}, {}
            for row in self.take(kind):
                keys = "day start end sources loadIsolated log"
                fields(row["body"], keys + (" simulatedOrders realOrders productionSends productionRoute gaps"
                       if kind == "SHADOW" else
                       " runs deployments external banks findings autoAdjusted brokerPositionChecked marginChecked settlement"))
                day = self.add(kind, row["body"]["day"])
                daily[day] = row
            require(daily.keys() == self.windows[kind].keys(), "FIVE_CONSECUTIVE_DAYS")
            for day, record in sorted(daily.items()):
                observed = self.day_sources(kind, record, sources, cursor)
                x = record["body"]
                if kind == "SHADOW":
                    shadow_isolated(x)
                else:
                    self.reconcile(record, observed)
                output.append(day)
            require(not sources, "UNUSED_DAILY_SOURCES")

        require(self.active_products == {(s, product) for s in self.enabled for product in self.markets[s]},
                "INACTIVE_PRODUCT")
        require(not self.bank_proofs, "UNREVIEWED_BANK")
        self.followups()

    def controls(self):
        d4 = self.one("D4", "venue responder recoveryOwner contact escalation senders")
        data = d4["body"]
        require(data["venue"] == self.third, "THIRD_SCOPE")
        if self.previous_release:
            require(stamp(d4["at"]) >= self.previous_release, "STALE_CONTROL_AUTHORITY")
        for name in ("responder", "recoveryOwner", "contact", "escalation"):
            text(data[name])
        senders = aliases(data["senders"])
        floor = max(self.day_ready, stamp(d4["at"]))
        for row in self.take("CONTROL"):
            x = fields(row["body"], "venue action trace outcome maximumMs measurements")
            require(x["venue"] == self.third and x["outcome"] == "PASS" and stamp(row["at"]) >= floor, "THIRD_DRILL")
            self.add("TRACE", text(x["trace"]))
            task = self.add("CONTROL", x["action"])
            if task in {"STOP", "PRESSURE"}:
                nodes, triggers, worst = set(), set(), 0
                for event in rows(x["measurements"]):
                    fields(event, "id start end uncertaintyUs sender observed")
                    self.add("MEASUREMENT", text(event["id"]))
                    begin, finish = stamp(event["start"]), stamp(event["end"])
                    required = "BLOCKED" if task == "STOP" else "WRITTEN"
                    require(event["observed"] == required and floor <= begin <= finish <= stamp(row["at"]),
                            "MISSING_MEASUREMENT")
                    nodes.add(text(event["sender"]))
                    triggers.add(begin)
                    # Compare the upper bound including clock error. Do not
                    # infer an individual deadline from a percentile or mean.
                    upper = (finish - begin) // timedelta(microseconds=1) + integer(event["uncertaintyUs"])
                    worst = max(worst, upper)
                require(nodes == senders and (task != "STOP" or
                        len(triggers) == 1 and len(nodes) == len(x["measurements"])), "INCOMPLETE_SENDERS")
                require(worst <= 1_000_000 and (worst + 999) // 1000 == integer(x["maximumMs"], 1), "MEASURED_DEADLINE")
            else:
                require(x["maximumMs"] is None and x["measurements"] == [], "UNEXPECTED_METRIC")
        require(self.seen["CONTROL"] == {"STOP", "PRESSURE", "RESTORE", "ROLLBACK"}, "THIRD_CONTROL_COVERAGE")

    def evaluate(self):
        if self.phase == "T47":
            self.dependencies("DAYS")
            self.days()
        else:
            self.authorization()
            if self.phase != "PREFLIGHT":
                self.trades()
                if self.phase == "T46":
                    self.regression()
                else:
                    self.days()
                    self.controls()
        require(not self.data, "UNEXPECTED_RECORDS")
        sites = self.enabled if self.phase == "T47" else self.sites
        # Compare account identity without copying raw account aliases to logs.
        accounts = {venue: sha256(json.dumps([self.entity, venue, account], separators=(",", ":")).encode()).hexdigest()
                    for venue, account in self.accounts.items()}
        day_digest = sha256("".join(sorted(self.daily_digests)).encode("ascii")).hexdigest() if self.recon else None
        return {"phase": self.phase, "candidate": self.candidate, "batch": self.batch, "entity": self.entity,
                "a2Proof": self.a2, "status": "STRUCTURE_VERIFIED", "venues": sorted(sites), "counts": self.counts,
                "shadowDays": self.shadow, "reconDays": self.recon, "proofIds": sorted(self.ids),
                "dayDigest": day_digest, "accountDigests": accounts,
                "balanceResults": dict(self.balances), "verifiedExplanations": len(getattr(self, "explanations", {})),
                "bankScope": ("INCLUDED" if self.bank_scope else "NO_ENABLED_BANKS_CONFIRMED") if self.recon else "NOT_ASSESSED",
                "canTrade": False, "canRelease": False}


def assess(pack, *, candidate, batch, phase, now, trusted):
    """Validate evidence only. The caller supplies the approved manifest independently."""
    try:
        return Package(pack, candidate, batch, phase, now, trusted).evaluate()
    except EvidenceError:
        raise
    except (TypeError, ValueError, KeyError, OverflowError, RecursionError, ZoneInfoNotFoundError):
        raise EvidenceError("MALFORMED_EVIDENCE") from None


def main(argv=None, *, clock=lambda: datetime.now(UTC)):
    parser = argparse.ArgumentParser(description="Offline structural checks only. No release or execution capability.")
    parser.add_argument("pack")
    parser.add_argument("--trusted-index", required=True)
    parser.add_argument("--candidate", required=True)
    parser.add_argument("--batch", choices=BATCHES, required=True)
    parser.add_argument("--phase", choices=PHASES, required=True)
    args = parser.parse_args(argv)
    try:
        decision = assess(load_pack(args.pack), candidate=args.candidate, batch=args.batch, phase=args.phase,
                          now=clock(), trusted=load_pack(args.trusted_index))
    except EvidenceError as exc:
        print(json.dumps({"status": "BLOCKED", "reason": str(exc), "canTrade": False, "canRelease": False}))
        return 1
    # Do not copy identifiers or externally supplied fields into the CLI log.
    print(json.dumps({k: decision[k] for k in ("status", "phase", "batch", "canTrade", "canRelease")}))
    return 0


if __name__ == "__main__":
    sys.exit(main())
