"""Synthetic metadata only. The fake witness below must never be used for acceptance."""
from contextlib import redirect_stdout
from copy import deepcopy
from io import StringIO
from datetime import datetime, timedelta, timezone
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from zoneinfo import ZoneInfo

SCRIPTS = Path(__file__).resolve().parents[1] / "scripts"
sys.path.insert(0, str(SCRIPTS))
import venue_evidence as ev
sys.path.pop(0)

BUILD = "a" * 40
NOW = datetime(2026, 11, 11, tzinfo=timezone.utc)
SUBMIT = "2026-11-08T09:00:00Z"
FILL = "2026-11-08T09:00:01Z"
CAPTURE = "2026-11-08T09:05:00Z"
IN_WINDOW = ev.stamp(SUBMIT)


def fake_index(pack):
    return {r["id"]: ev.proof_digest(pack, r) for r in pack["records"]}


def check(pack, **kwargs):
    scope = dict(candidate=BUILD, batch=pack["batch"], phase=pack["phase"], now=NOW,
                 trusted=fake_index(pack))
    scope.update(kwargs)
    return ev.assess(pack, **scope)


def get(pack, proof):
    return next(r for r in pack["records"] if r["id"] == proof)


def body(pack, proof):
    return get(pack, proof)["body"]


def drop(pack, *proofs):
    pack["records"] = [r for r in pack["records"] if r["id"] not in proofs]


def record(pack, name, kind, data, at="2026-10-21T00:00:00Z", actor="auditor", source=None):
    pack["records"].append(dict(id=name, kind=kind, source=source or ev.SOURCES[kind],
                                actor=actor, at=at, body=data))
    return name


def fixture(phase="T46", batch="SPLIT", third=False):
    pack = dict(candidate=BUILD, entity="demo", phase=phase, batch=batch, records=[])
    markets = [dict(venue=v, pairs=["BTC/USDT"]) for v in ("BINANCE", "BITSTAMP", "KRAKEN")]
    markets.append(dict(venue="BROKER", pairs=["EUR/USD", "USD/JPY"]))
    fiat = [
        dict(pair="BTC/EUR", spot="BTC/USDT", anchor="USDT", fx="EUR/USD"),
        dict(pair="BTC/JPY", spot="BTC/USDT", anchor="USDT", fx="USD/JPY"),
        dict(pair="BTC/USD", spot="BTC/USDT", anchor="USDT", fx=None),
        dict(pair="USDT/EUR", spot=None, anchor="USDT", fx="EUR/USD"),
    ]
    record(pack, "A2", "A2", dict(initial=["BINANCE", "BITSTAMP"], third="KRAKEN", broker="BROKER",
                                 markets=markets, fiat=fiat))
    third = third or phase == "T66"
    tasks = ["T20", "T44", "T45"]
    if phase == "T47":
        tasks = ["T20", "T43", "T45"] + (["T65"] if batch == "SAME" else [])
    if third:
        tasks = ["T65", "T44", "T45", "T46", "T47" if batch == "SAME" else "T49"]
    for task in tasks:
        old = third and batch == "SPLIT" and task in ("T46", "T49")
        at = {"T47": "2026-11-06", "T49": "2026-10-28"}.get(task, "2026-10-24")
        record(pack, task, "TASK", dict(task=task, candidate="b" * 40 if old else BUILD,
                                         result="PASS", reference="approved-" + task), at + "T00:00:00Z")
    if phase != "T47":
        routes = []
        for site in markets:
            venue = site["venue"]
            if (venue == "KRAKEN") != third:
                continue
            for symbol in site["pairs"]:
                routes.append(dict(venue=venue, account="account-" + venue, pair=symbol,
                                   minimum="1" if venue == "BROKER" else "0.001", sides=["BUY", "SELL"],
                                   minimumSource="spec-1", maxNotional="2000000", orderScope="ACCOUNT", fillScope="PAIR"))
        window = dict(target="THIRD" if third else "INITIAL", start="2026-11-08T09:00:00Z", until="2026-11-10T00:00:00Z")
        record(pack, "third-D1" if third else "D1", "D1", dict(**window, stoppedAt=None, executor="executor", compliance="compliance",
                                       funding="finance", inventory="finance", margin="margin", fees="firm",
                                       losses="firm", stopRule="approved-limits", routes=routes))
        targets = {} if third else {"BTC/EUR": 2, "BTC/JPY": 1, "BTC/USD": 1, "USDT/EUR": 1}
        record(pack, "third-D2" if third else "D2", "D2", dict(**window, reviewer="checker", fiatTargets=targets))
        if phase != "PREFLIGHT":
            trades(pack, third)
    if phase in ("T47", "T66"):
        days(pack)
    if phase == "T66":
        record(pack, "D4", "D4", dict(venue="KRAKEN", responder="tech", recoveryOwner="owner",
                                       contact="channel", escalation="backup", senders=["out-1", "out-2"]))
        for task in ("STOP", "PRESSURE", "ROLLBACK", "RESTORE"):
            events = []
            if task in ("STOP", "PRESSURE"):
                for sender in ("out-1", "out-2"):
                    events.append(dict(id=task+"-"+sender, sender=sender, start=SUBMIT, uncertaintyUs=100,
                                       end="2026-11-08T09:00:00.999900Z",
                                       observed="BLOCKED" if task == "STOP" else "WRITTEN"))
            record(pack, task, "CONTROL", dict(venue="KRAKEN", action=task, outcome="PASS", trace=task+"-run",
                                               measurements=events, maximumMs=1000 if events else None), CAPTURE)
    # A separate third-venue authorization follows the initial release.
    # In SAME mode the independent T46 review precedes all T66 executions.
    if third and batch == "SPLIT":
        for row in pack["records"]:
            if row["kind"] in {"D1", "D2", "D3", "D4"}:
                row["at"] = "2026-10-29T00:00:00Z"
    if third and batch == "SAME":
        get(pack, "T46")["at"] = "2026-11-09T00:00:00Z"
        if phase == "T66":
            for row in pack["records"]:
                if row["kind"] in {"BOOK", "STATEMENT", "CONTROL"}:
                    row["at"] = "2026-11-09T09:05:00Z"
                if row["kind"] in {"BOOK", "STATEMENT"}:
                    row["body"]["execution"]["fills"][0]["at"] = "2026-11-09T09:00:01Z"
                if row["kind"] == "BOOK":
                    row["body"]["submittedAt"] = "2026-11-09T09:00:00Z"
            get(pack, "third-REVIEW")["at"] = "2026-11-10T00:00:00Z"
    return pack


def trades(pack, third):
    orders, flows = [], []

    def ticket(site, pair, qty, price, gross, side="BUY"):
        seq = ("third-" if third else "") + str(len(orders))
        fill = dict(fill="fill-" + seq, at=FILL, quantity=qty, price=price, gross=gross, fee="0", feeAsset="USD")
        x = dict(venue=site, account="account-" + site, pair=pair, side=side, session=None, order="ref-" + seq,
                 status="FILLED", quantity=qty, fills=[fill])
        left = record(pack, "B" + seq, "BOOK", dict(submittedAt=SUBMIT, journal="j-" + seq,
                      clientOrder="co-" + seq, execution=x), CAPTURE, actor="executor")
        right = record(pack, "E" + seq, "STATEMENT", dict(reference="row-" + seq, execution=deepcopy(x)),
                       CAPTURE, actor="source", source="LIVE_FIX" if site == "BROKER" else "LIVE_CEX")
        orders.append(dict(internal=left, external=right))
        return left

    for venue in (["KRAKEN"] if third else ["BINANCE", "BITSTAMP"]):
        for _ in range(200):
            ticket(venue, "BTC/USDT", "0.001", "70000", "70")
    if not third:
        for _ in range(20):
            ticket("BROKER", "EUR/USD", "1", "1.12", "1.12")
            ticket("BROKER", "USD/JPY", "1", "150", "150")
        for i, (pair, side, qty, price, total, stable, usd, tail) in enumerate([
            ("BTC/EUR", "BUY", "0.2", "62562.50", "12512.50", "14000", "14000", "0"),
            ("BTC/JPY", "BUY", "0.1", "10510500", "1051050", "7000", "7000", "0"),
            ("BTC/USD", "BUY", "0.1", "70070", "7007.00", "7007", "7007", "0"),
            ("BTC/EUR", "SELL", "0.2", "62376.45", "12475.29", "13998.8", "13998.8", "0"),
            ("USDT/EUR", "BUY", "10.03", "0.9", "9.03", "10.03", "10.03", "0.003"),
        ]):
            base, counter = pair.split("/")
            spot = fx = None
            if base == "BTC":
                spot = ticket("BINANCE", "BTC/USDT", qty, "70000", "14000" if qty == "0.2" else "7000", side)
            if counter == "EUR":
                fx = ticket("BROKER", "EUR/USD", total, "1", total, "SELL" if side == "BUY" else "BUY")
            if counter == "JPY":
                fx = ticket("BROKER", "USD/JPY", usd, "150", "1050000", side)
            common = dict(trade=f"trade{i}", party="client")
            flow = dict(**common, pair=pair, side=side, at=SUBMIT, quantity=qty, price=price, amount=total, rounding=tail,
                        roundingAccount="residual", anchorVersion="anchor-v1", anchorAsset="USDT",
                        stable=stable, anchorRate="1",
                        usdBridge=usd, spot=spot, fx=fx,
                        spotRatio=("69994" if side == "SELL" else "70000") if spot else None)
            incoming, paid, outgoing, delivered = (counter, total, base, qty) if side == "BUY" else (base, qty, counter, total)
            payment = dict(**common, mode="CREDIT" if i else "DEPOSIT", inAsset=incoming, paid=paid, outAsset=outgoing,
                           delivered=delivered, released=True, receipt=f"receipt{i}", delivery=f"delivery{i}")
            left = record(pack, f"F{i}", "FLOW", flow, CAPTURE, "executor")
            right = record(pack, f"C{i}", "CASH", payment, CAPTURE, "finance")
            flows.append(dict(internal=left, external=right))
        controls = [
            dict(costEUR="12500", payEUR="12512.50", buyBTC="0.20", sellEUR="12512.50", receivedUSD="14014"),
            dict(payJPY="1051050", multiply=True, fractionRejected=True),
            dict(payUSD="7007.00", spot=True, fx=False, usdVisible=True),
            dict(spotOnly="QUERY_FX", fxOnly="QUERY_SPOT", held=True, resent=False),
            dict(EUR="CLOSED", JPY="CLOSED", USD="INDEPENDENT", USDT="INDEPENDENT"),
            dict(sellBTC="0.2", buyEUR="12475.29", unitEUR="62376.45", receiveEUR="12475.29"),
            dict(long="HALT_INCREASE", short="HALT_INCREASE", reduce=True, alert=True, recovered=True),
            dict(spot=False, fx=True, buyUSDT="10.03", payEUR="9.03", assignedTail="0.003", partialRelease=False),
        ]
        for i, observed in enumerate(controls, 1):
            key = f"L0{i}"
            record(pack, key, "CASE", dict(case=key, trace="case-" + key, observed=observed))
    record(pack, "third-REVIEW" if third else "REVIEW", "REVIEW", dict(orders=orders, flows=flows, unexplained=0), "2026-11-09T00:00:00Z", "checker")


def days(pack, hour=0):
    zone = ZoneInfo("America/New_York")
    at = datetime(2026, 10, 30, hour, 0, tzinfo=zone)
    bucket = dict(party="retail", asset="USD")
    external = []
    for site in body(pack,"A2")["markets"]:
        venue = site["venue"]
        if venue == "KRAKEN" and pack["batch"] == "SPLIT" and pack["phase"] == "T47":
            continue
        currencies = sorted({currency for symbol in site["pairs"] for currency in ev.pair(symbol)})
        for symbol in currencies:
            external.append(dict(venue=venue, account="account-" + venue, asset=symbol,
                                 field="POSITION" if venue == "BROKER" else "BALANCE", tolerance="0"))
        if venue == "BROKER":
            external.append(dict(venue=venue, account="account-" + venue, asset="USD", field="MARGIN", tolerance="0"))
    bank = dict(account="bank-1", asset="USD")
    record(pack, "D3", "D3", dict(zone=zone.key, cut=f"{hour:02d}:00", shadowStart="2026-10-30", reconStart="2026-10-30",
                                   orderMinutes=60, finance="finance", isolation="cluster-A", buckets=[bucket],
                                   banks=[dict(**bank,tolerance="0")], external=external))

    def z(value):
        return value.astimezone(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    for i in range(5):
        start = at + timedelta(days=i)
        end = start + timedelta(days=1)
        span = dict(day=start.date().isoformat(), start=z(start), end=z(end))
        feeds, cuts = [], []
        for item in body(pack, "A2")["markets"]:
            venue = item["venue"]
            if venue == "KRAKEN" and pack["batch"] == "SPLIT" and pack["phase"] == "T47":
                continue
            ident = f"{venue}-{i}"
            shared = dict(**span, venue=venue, products=item["pairs"])
            closed = venue == "BROKER" and start.weekday() == 5
            feeds.append(record(pack, "feed-" + ident, "FEED", dict(**shared, reference="market-" + ident,
                                samples={k: 0 if closed else 1 for k in item["pairs"]},
                                calendar="market-closed" if closed else None), z(end)))
            balances = []
            for scope in external:
                if scope["venue"] != venue:
                    continue
                balance = dict(account=scope["account"], asset=scope["asset"], field=scope["field"], actual="100")
                if venue != "BROKER":
                    balance.update(available="95", frozen="5")
                balances.append(balance)
            cuts.append(record(pack, "cut-" + ident, "CUT", dict(**shared, reference="closing-" + ident,
                               fromCursor=f"c-{i}", toCursor=f"c-{i+1}", balances=balances), z(end), actor="venue",
                               source="LIVE_FIX" if venue == "BROKER" else "LIVE_CEX"))
        record(pack, f"shadow-{i}", "SHADOW", dict(**span, loadIsolated=True, log=f"s-{i}", sources=feeds,
               simulatedOrders=5, realOrders=0, productionSends=0, productionRoute="BLOCKED", gaps=0), z(end), actor="shadow-operator")
        runs = {}
        duration = int((ev.stamp(z(end)) - ev.stamp(z(start))) // timedelta(hours=1))
        hourly = [z(ev.stamp(z(start)) + timedelta(hours=h)) for h in range(1, duration + 1)]
        for n in range(1, 10):
            runs[f"RECON-{n:02d}"] = list(hourly) if n in (1, 2, 5, 6, 7) else [z(end)]
        settlements = [dict(**bucket, owed="10", applied="9", openIn="1", payable="3", delivered="2", openOut="1",
                            principal="12", paid="4", frozen="1", eligible="7", reserved="20", corrections="-1",
                            used="19", debit="5000", credit="5000")]
        source = record(pack, f"bank-{i}", "BANK", dict(**bank, cut=z(end), actual="100", reference=f"bank-row-{i}"),
                        z(end), "operator")
        banks = [dict(**bank,source=source,ledger="100",state="MATCH",finding=None,delta="0")]
        checks = [dict(venue=s["venue"], account=s["account"], asset=s["asset"], field=s["field"],
                       ledger="100", state="MATCH", finding=None, delta="0") for s in external]
        record(pack, f"close-{i}", "CLOSE", dict(**span, loadIsolated=True, log=f"r-{i}", sources=cuts, runs=runs,
               deployments=[], external=checks, banks=banks, findings=[], autoAdjusted=False, brokerPositionChecked=True,
               marginChecked=True, settlement=settlements), z(end), "finance")


def amend(pack, proof, path, value):
    target = get(pack, proof)
    *keys, field = path.split(".")
    for key in keys:
        target = target[int(key)] if isinstance(target, list) else target[key]
    target[int(field) if isinstance(target, list) else field] = value


class Checks(unittest.TestCase):
    def reject(self, pack, changes, **kwargs):
        for name, path, value in changes:
            with self.subTest(name=name, path=path, value=value):
                p = deepcopy(pack)
                amend(p, name, path, value)
                with self.assertRaises(ev.EvidenceError):
                    check(p, **kwargs)


class AuthorityChecks(Checks):
    def test_strict_input(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "test.json"
            for raw in ("", "[]", "invalid", '{"key":"a","key":"b"}', '{"key":1.0}', '{"x":NaN}'):
                path.write_text(raw)
                self.assertRaises(ev.EvidenceError, ev.load_pack, path)
            path.write_text('{"zero":-0}')
            self.assertRaises(ev.EvidenceError, ev.load_pack, path)
            path.write_text('{"ok":"1"}')
            self.assertEqual(ev.load_pack(path), {"ok": "1"})
        self.assertRaises(ev.EvidenceError, ev.load_pack, path)
        for value in (0.1, 1, True, "+1", "01", "1e3", "-1", "-0", "1.0 ", "NaN", "1" * 39, "0." + "1" * 19):
            self.assertRaises(ev.EvidenceError, ev.amount, value)
        self.assertRaises(ev.EvidenceError, ev.amount, "-0.00", signed=True)
        self.assertRaises(ev.EvidenceError, ev.amount, "1.0", "JPY")
        self.assertEqual(ev.amount("0." + "0" * 17 + "1") * 10**18, 1)
        self.assertEqual(ev.amount("9" * 38), 10**38 - 1)
        self.assertEqual(ev.cash("USD", ev.amount("0.1"), ev.amount("100.03"), False), 10)

    def test_preflight_is_never_authorization(self):
        for batch in ev.BATCHES:
            for third in (False, True):
                pack = fixture("PREFLIGHT", batch, third)
                allowed = IN_WINDOW + (timedelta(days=1) if third and batch == "SAME" else timedelta())
                result = check(pack, now=allowed)
                self.assertEqual(result["counts"], {})
                self.assertFalse(result["canRelease"] or result["canTrade"])
                self.assertEqual(result["venues"], ["KRAKEN"] if third else ["BINANCE", "BITSTAMP", "BROKER"])
                self.assertRaises(ev.EvidenceError, check, pack, now=IN_WINDOW - timedelta(microseconds=1))
                self.assertRaises(ev.EvidenceError, check, pack, now=ev.stamp("2026-11-10T00:00:00Z"))
        p = fixture("PREFLIGHT")
        self.reject(p, [
            ("D1", "body.stoppedAt", SUBMIT), ("D2", "body.until", SUBMIT),
            ("D1", "body.target", "THIRD"), ("D1", "body.stopRule", ""),
            ("D1", "body.routes.0.minimum", "0"), ("D1", "body.routes.0.sides", []),
            ("D1", "body.routes.0.venue", "KRAKEN"), ("D1", "body.routes.0.fillScope", "per-message"),
            ("D2", "body.fiatTargets.BTC/EUR", 0), ("D2", "body.fiatTargets", {}),
            ("D2", "body.reviewer", ""), ("D2", "source", "SELF"), ("T45", "body.result", "WAITING"),
            ("T44", "body.candidate", "b" * 40), ("A2", "body.initial", ["KRAKEN", "BITSTAMP"]),
            ("A2", "body.fiat.2.fx", "EUR/USD"), ("A2", "body.fiat.0.spot", None),
            ("A2", "body.markets.3.pairs", ["EUR/USD"]), ("A2", "body.fiat.0.fx", "USD/EUR"),
            ("A2", "body.fiat.1.anchor", "USDC"), ("A2", "body.fiat.3.anchor", "USD"),
        ], now=IN_WINDOW)
        for proof in ("D1", "D2", "A2", "T20", "T44", "T45"):
            bad = deepcopy(p)
            drop(bad, proof)
            self.assertRaises(ev.EvidenceError, check, bad, now=IN_WINDOW)

    def test_preflight_direction_covers_entire_chain(self):
        p = fixture("PREFLIGHT")
        for rule in body(p, "D1")["routes"]:
            rule["sides"] = ["BUY"]
        self.assertRaisesRegex(ev.EvidenceError, "D1_LEG_DIRECTION", check, p, now=IN_WINDOW)
        for rule in body(p, "D1")["routes"]:
            if rule["pair"] == "EUR/USD":
                rule["sides"] = ["SELL"]
        self.assertEqual(check(p, now=IN_WINDOW)["status"], "STRUCTURE_VERIFIED")
        for rule in body(p, "D1")["routes"]:
            if rule["pair"] == "USD/JPY":
                rule["sides"] = ["SELL"]
        self.assertRaisesRegex(ev.EvidenceError, "D1_LEG_DIRECTION", check, p, now=IN_WINDOW)
        for rule in body(p, "D1")["routes"]:
            if rule["venue"] == "BITSTAMP":
                rule["sides"] = ["SELL"]
        self.assertEqual(check(p, now=IN_WINDOW)["status"], "STRUCTURE_VERIFIED")

    def test_preflight_requires_distinct_executor_and_reviewer(self):
        for batch in ("SPLIT", "SAME"):
            for third in (False, True):
                with self.subTest(batch=batch, third=third):
                    p = fixture("PREFLIGHT", batch, third=third)
                    records = {r["kind"]: r for r in p["records"]}
                    records["D2"]["body"]["reviewer"] = records["D1"]["body"]["executor"]
                    at = IN_WINDOW + (timedelta(days=1) if third and batch == "SAME" else timedelta())
                    self.assertRaisesRegex(ev.EvidenceError, "^SELF_APPROVAL$", check, p, now=at)

    def test_trust_and_build_binding(self):
        p = fixture("PREFLIGHT")
        trusted = fake_index(p)
        for options in (dict(trusted={}), dict(phase="T46"), dict(batch="SAME"), dict(candidate="f" * 40),
                        dict(trusted={"D2": trusted["D2"]})):
            self.assertRaises(ev.EvidenceError, check, p, now=IN_WINDOW, **options)
        self.assertRaises(ev.EvidenceError, check, p, now=IN_WINDOW.replace(tzinfo=None))
        self.assertRaises(ev.EvidenceError, check, {**p, "trusted": trusted}, trusted=trusted, now=IN_WINDOW)
        self.assertRaises(ev.EvidenceError, check, {**p, "entity": "other"}, trusted=trusted, now=IN_WINDOW)
        self.assertRaises(ev.EvidenceError, check, p, phase="PREFLIGHT", now=IN_WINDOW, trusted=p)
        body(p, "D1")["executor"] = "replacement"
        self.assertRaisesRegex(ev.EvidenceError, "UNTRUSTED", check, p, now=IN_WINDOW, trusted=trusted)
        p["records"].append(p["records"][0])
        self.assertRaisesRegex(ev.EvidenceError, "DUPLICATE_PROOF", check, p, now=IN_WINDOW)

    def test_missing_external_source_cli(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "demo"
            path.write_text(json.dumps(fixture("T47")))
            cmd = [sys.executable, "-B", str(SCRIPTS / "venue_evidence.py"), str(path), "--candidate", BUILD,
                   "--trusted-index", str(path), "--batch", "SPLIT", "--phase", "T47"]
            result = subprocess.run(cmd, capture_output=True, text=True, check=False)
            self.assertEqual(result.returncode, 1)
            self.assertEqual(json.loads(result.stdout)["status"], "BLOCKED")
            self.assertNotIn("account-BINANCE", result.stdout + result.stderr)
            index = Path(tmp) / "fake-index"
            index.write_text(json.dumps(fake_index(ev.load_pack(path))))
            cmd[cmd.index("--trusted-index")+1] = str(index)
            output = StringIO()
            with redirect_stdout(output):
                self.assertEqual(ev.main(cmd[3:], clock=lambda: NOW), 0)
            self.assertEqual(json.loads(output.getvalue()), dict(status="STRUCTURE_VERIFIED", phase="T47",
                             batch="SPLIT", canRelease=False, canTrade=False))
            self.assertNotIn("account-BINANCE", output.getvalue())


class Trades(Checks):
    def test_minimum_per_venue_and_rate(self):
        for batch in ("SPLIT", "SAME"):
            with self.subTest(batch=batch):
                self.check_minimum(fixture("T46", batch))

    def check_minimum(self, p):
        report = check(p)
        self.assertEqual(report["counts"], {"BINANCE": 200, "BITSTAMP": 200, "BROKER:EUR/USD": 20,
                         "BROKER:USD/JPY": 20, "FIAT:BTC/EUR": 2, "FIAT:BTC/USD": 1,
                         "FIAT:BTC/JPY": 1, "FIAT:USDT/EUR": 1})
        self.assertNotIn("KRAKEN", report["venues"])
        self.assertFalse(report["canRelease"] or report["canTrade"])
        for name in ("B0", "E0"):
            fills = body(p, name)["execution"]["fills"]
            fills[0].update(quantity="0.0005", gross="35")
            fills.append({**fills[0], "fill": "partial"})
        body(p, "E0")["execution"]["fills"].reverse()
        body(p, "E0")["execution"]["fills"][0]["price"] = "70000.00"
        self.assertEqual(check(p)["counts"]["BINANCE"], 200)
        for seq in (199, 399, 438, 439):
            bad = deepcopy(p)
            drop(bad, f"B{seq}", f"E{seq}")
            body(bad, "REVIEW")["orders"].pop(seq)
            self.assertRaisesRegex(ev.EvidenceError, "MINIMUM_COVERAGE", check, bad)

    def test_order_and_fill_identity(self):
        p = fixture()
        for key, value in [("order", "ref-0"), ("fills.0.fill", "fill-0"), ("status", "PARTIAL"),
                           ("fills.0.gross", "70.000000000000000001"), ("fills.0.quantity", "0.0009"),
                           ("fills.0.at", "2026-11-08T08:59:59Z"), ("account", "another")]:
            bad = deepcopy(p)
            for name in ("B1", "E1"):
                amend(bad, name, "body.execution." + key, value)
            self.assertRaises(ev.EvidenceError, check, bad)
        # Under the approved PAIR fill ID scope, EUR/USD and USD/JPY may both
        # use the same external identifier. An account-wide source may not.
        for name in ("B401", "E401"):
            amend(p, name, "body.execution.fills.0.fill", "fill-400")
        self.assertEqual(check(p)["counts"]["BROKER:USD/JPY"], 20)
        for rule in body(p, "D1")["routes"]:
            rule["fillScope"] = "ACCOUNT"
        self.assertRaisesRegex(ev.EvidenceError, "DUPLICATE_FILL", check, p)

    def test_live_source_execution_and_reviewer(self):
        self.reject(fixture(), [
            ("B0", "actor", "unknown"), ("B0", "body.submittedAt", "2026-11-08T08:59:59.999999Z"),
            ("B0", "body.clientOrder", "co-1"), ("B0", "body.journal", "j-1"),
            ("B0", "source", "SHADOW"), ("E0", "source", "SANDBOX"), ("E0", "source", "LIVE_FIX"),
            ("E0", "body.execution.fills.0.fee", "0.01"), ("E0", "body.execution.fills.0.feeAsset", "BTC"),
            ("E0", "body.reference", "row-1"), ("E0", "at", SUBMIT), ("E0", "at", "2026-11-15T00:00:00Z"),
            ("D1", "body.stoppedAt", FILL), ("D2", "body.until", FILL),
            ("D1", "body.routes.0.maxNotional", "69.99"), ("D1", "body.routes.0.sides", ["SELL"]),
            ("D1", "body.routes.0.minimum", "0.01"), ("REVIEW", "actor", "other"),
            ("REVIEW", "body.unexplained", 1), ("REVIEW", "at", SUBMIT),
            ("REVIEW", "body.orders.0.external", "E1"), ("REVIEW", "body.orders", []),
        ])

    def test_fiat_cash_anchor_and_linear_coverage(self):
        self.reject(fixture(), [
            ("F0", "body.rounding", "0.01"), ("F0", "body.roundingAccount", ""),
            ("F0", "body.spotRatio", "69999"), ("F3", "body.spotRatio", "1/0"),
            ("F4", "body.spotRatio", "100"), ("F3", "body.anchorAsset", "USDC"),
            ("F0", "body.side", "SELL"), ("F0", "body.amount", "12512.51"),
            ("F1", "body.amount", "1051050.0"), ("F1", "body.usdBridge", "7001"),
            ("F1", "body.stable", "7001"), ("F1", "body.anchorRate", "1.001"),
            ("F2", "body.fx", "B441"), ("F2", "body.stable", "7000"),
            ("F3", "body.fx", "B441"), ("F4", "body.spot", "B0"), ("F4", "body.rounding", "0"),
            ("F4", "body.stable", "1"), ("F4", "body.fx", None), ("F4", "body.anchorVersion", ""),
            ("C0", "body.delivery", "delivery1"), ("C0", "body.paid", "12512.49"),
            ("C1", "body.released", False), ("C1", "body.mode", "UNCONFIRMED"),
            ("C2", "body.outAsset", "USD"), ("C3", "body.trade", "trade0"),
            ("D2", "body.fiatTargets.BTC/EUR", 3),
        ])

    def test_regression_does_not_count_as_production(self):
        p = fixture()
        self.reject(p, [
            ("L01", "body.observed.receivedUSD", "14000"), ("L02", "body.observed.payJPY", "1051050.00"),
            ("L03", "body.observed.fx", True), ("L03", "body.observed.payUSD", "7007.000"),
            ("L04", "body.observed.resent", True),
            ("L05", "body.observed.USD", "CLOSED"), ("L06", "body.observed.unitEUR", "62376.46"),
            ("L07", "body.observed.short", "ALLOW"), ("L08", "body.observed.partialRelease", True),
            ("L08", "source", "LIVE_LEDGER"),
        ])
        drop(p, "L06")
        self.assertRaisesRegex(ev.EvidenceError, "L01_L08", check, p)


class Observations(Checks):
    def test_independent_windows_and_dst(self):
        p = fixture("T47")
        result = check(p)
        self.assertEqual(len(result["shadowDays"]), 5)
        self.assertEqual(result["shadowDays"], result["reconDays"])
        # The fallback day in America/New_York contains 25 elapsed hours.
        self.assertEqual(len(body(p, "close-2")["runs"]["RECON-01"]), 25)
        # Equally valid: five different days, ending before the second stream.
        body(p, "D3")["shadowStart"] = "2026-10-25"
        for i in range(5):
            start = datetime(2026, 10, 25, 4, tzinfo=timezone.utc) + timedelta(days=i)
            end = start + timedelta(days=1)
            keys = [f"shadow-{i}"] + body(p, f"shadow-{i}")["sources"]
            for name in keys:
                get(p, name)["at"] = end.strftime("%Y-%m-%dT%H:%M:%SZ")
                body(p, name).update(day=start.date().isoformat(), start=start.strftime("%Y-%m-%dT%H:%M:%SZ"),
                                     end=get(p, name)["at"])
        result = check(p)
        self.assertFalse(set(result["shadowDays"]) & set(result["reconDays"]))
        self.assertFalse(result["canRelease"])
        for name in ("shadow-3", "close-3", "feed-BROKER-1", "cut-BITSTAMP-2", "D3", "T43"):
            bad = deepcopy(p)
            drop(bad, name)
            self.assertRaises(ev.EvidenceError, check, bad)

    def test_both_sides_of_dst_require_unique_five_day_cutoffs(self):
        for first, cut in (("2026-10-30", "01:30"), ("2026-03-06", "02:30")):
            p = fixture("T47")
            body(p, "D3").update(shadowStart=first, cut=cut)
            self.assertRaisesRegex(ev.EvidenceError, "AMBIGUOUS_CUT", check, p)

    def test_shadow_and_recon_provenance(self):
        self.reject(fixture("T47"), [
            ("shadow-0", "body.productionSends", 1), ("shadow-0", "body.productionRoute", "ACTIVE"),
            ("shadow-0", "body.simulatedOrders", 0), ("shadow-0", "body.realOrders", 1),
            ("shadow-0", "body.gaps", 1), ("shadow-0", "body.loadIsolated", False),
            ("shadow-0", "body.log", "r-0"), ("shadow-1", "body.day", "2026-10-30"),
            ("shadow-0", "body.end", "2026-10-31T04:00:01Z"),
            ("feed-BROKER-1", "body.calendar", None), ("feed-BROKER-1", "source", "SIMULATOR"),
            ("feed-BITSTAMP-0", "body.reference", "closing-BITSTAMP-0"),
            ("feed-BITSTAMP-1", "body.venue", "BINANCE"), ("feed-BINANCE-2", "body.products", ["BTC/USD"]),
            ("feed-BINANCE-2", "body.samples", 0), ("cut-BROKER-3", "source", "LIVE_CEX"),
            ("cut-BITSTAMP-3", "body.fromCursor", "other-cursor"), ("close-1", "body.loadIsolated", False),
            ("close-1", "body.findings", [{"state":"MISSING"}]), ("close-1", "body.brokerPositionChecked", False),
            ("close-1", "body.marginChecked", False), ("close-1", "body.autoAdjusted", True),
            ("close-1", "actor", "operator"), ("close-2", "body.runs.RECON-02", []),
            ("D3", "body.zone", "invalid/zone"), ("D3", "body.cut", "01:30"),
            ("D3", "body.orderMinutes", 0), ("D3", "body.shadowStart", "2026-11-09"),
        ])

    def test_reconciliation_frequency_balance_and_accountability(self):
        p = fixture("T47")
        x = body(p, "close-2")
        deployment = "2026-11-01T06:30:00Z"
        x["deployments"] = [deployment]
        self.assertRaisesRegex(ev.EvidenceError, "RECON_FREQUENCY", check, p)
        x["runs"]["RECON-04"].append(deployment)
        x["findings"].append(dict(id="late",check="RECON-02",object="trade",asset="BTC",delta="1",state="DIFFERENCE"))
        record(p,"note","EXPLANATION",dict(report="close-2",finding="late",owner="desk",reason="late-fill",
               evidence="proof-1",followup="followup-1",state="VERIFIED"),"2026-11-05T00:00:00Z",actor="finance")
        self.assertEqual(check(p)["status"], "STRUCTURE_VERIFIED")
        self.reject(p, [
            ("note", "body.owner", ""), ("note", "body.reason", ""),
            ("note", "body.followup", ""), ("close-2", "body.settlement", []),
            ("close-2", "body.settlement.0.asset", "EUR"), ("close-2", "body.settlement.0.owed", "10.01"),
            ("close-2", "body.settlement.0.delivered", "1.99"), ("close-2", "body.settlement.0.frozen", "2"),
            ("close-2", "body.settlement.0.used", "20"), ("close-2", "body.settlement.0.credit", "5000.01"),
            ("close-2", "body.settlement.0.debit", 5000),
        ])
        for code in x["runs"]:
            bad = deepcopy(p)
            body(bad, "close-2")["runs"][code].pop()
            self.assertRaises(ev.EvidenceError, check, bad)
        del x["runs"]["RECON-08"]
        self.assertRaisesRegex(ev.EvidenceError, "RECON_COVERAGE", check, p)


    def test_bank_and_external_sources_are_not_interchangeable(self):
        p = fixture("T47")
        report = check(p)
        self.assertEqual(report["bankScope"], "INCLUDED")
        self.assertEqual(report["balanceResults"], {"RECON-03:MATCH": 20, "RECON-08:MATCH": 20, "RECON-09:MATCH": 5})
        self.reject(p, [
            ("close-2", "body.banks.0.source", "cut-BINANCE-2"), ("close-1", "body.banks", []),
            ("bank-0", "source", "LIVE_CEX"), ("bank-0", "body.asset","JPY"),
            ("bank-0", "body.reference","closing-BINANCE-0"), ("bank-0","body.actual","99.99"),
            ("bank-0", "body.cut", "2026-10-31T04:00:01Z"), ("close-3","body.banks.0.state","NO_DATA"),
            ("close-3", "body.external.0.state","NO_DATA"), ("close-3","body.external", []),
            ("cut-BINANCE-0", "body.balances.0.frozen", "4.99"),
            ("cut-BROKER-0", "body.balances.1.actual", "99.99"),
            ("cut-BROKER-0", "body.balances", []), ("D3","body.external.0.tolerance","-0.01"),
        ])
        drop(p,"bank-2")
        self.assertRaisesRegex(ev.EvidenceError, "NO_BANK_DATA", check, p)

    def test_no_aggregate_can_hide_a_missing_leg(self):
        p = fixture("T47")
        self.reject(p, [
            ("feed-BROKER-0", "body.samples", {"EUR/USD": 10}),
            ("feed-BROKER-0", "body.samples.USD/JPY", 0),
            ("cut-BROKER-0", "body.balances.3.actual", "-10"),
        ])
        for i in range(5):
            feed = body(p, f"feed-BROKER-{i}")
            feed["calendar"] = "calendar"
            feed["samples"]["USD/JPY"] = 0
        self.assertRaisesRegex(ev.EvidenceError, "INACTIVE_PRODUCT", check, p)
        for skip in ("EUR", "BTC"):
            bad = fixture("T47")
            entries = body(bad, "D3")["external"]
            entries.remove(next(r for r in entries if r["asset"] == skip))
            self.assertRaisesRegex(ev.EvidenceError, "UNMAPPED_ASSET", check, bad)
        p = fixture("T47")
        body(p, "cut-BROKER-0")["balances"][0]["actual"] = "-10"
        close = body(p, "close-0")
        next(r for r in close["external"] if r["asset"] == "EUR")["ledger"] = "-10"
        self.assertEqual(check(p)["balanceResults"]["RECON-08:MATCH"], 20)

    def test_bank_tolerance_and_append_only_explanation(self):
        p = fixture("T47")
        body(p, "D3")["banks"][0]["tolerance"] = "0.01"
        ref = body(p,"close-2")["banks"][0]
        body(p,"bank-2")["actual"] = "99.99"
        ref.update(delta="-0.01",state="TOLERATED")
        self.assertEqual(check(p)["balanceResults"]["RECON-09:TOLERATED"],1)
        body(p,"bank-2")["actual"] = "99.98"
        ref.update(delta="-0.02")
        self.assertRaisesRegex(ev.EvidenceError, "BALANCE_RESULT", check,p)
        ref.update(state="DIFFERENCE",finding="bank-diff")
        self.assertRaisesRegex(ev.EvidenceError, "UNREPORTED_DIFFERENCE",check,p)
        body(p,"close-2")["findings"] = [dict(id="bank-diff",check="RECON-09",object="bank-1",
                                           asset="USD",delta="-0.02",state="DIFFERENCE")]
        self.assertRaisesRegex(ev.EvidenceError,"UNEXPLAINED",check,p)
        record(p,"note","EXPLANATION",dict(report="close-2",finding="bank-diff",owner="desk",reason="late",
                evidence="proof-1",followup="entry-1",state="VERIFIED"),"2026-11-05T00:00:00Z",actor="finance")
        result=check(p)
        self.assertEqual(result["balanceResults"]["RECON-09:DIFFERENCE"],1)
        self.assertEqual(result["verifiedExplanations"],1)
        self.reject(p, [
            ("note","actor","operator"),("note","actor","auditor"),
            ("note","body.state","OPEN"),("note","body.report","close-1"),("note","body.finding","missing"),
            ("note","body.evidence",""),
            ("note","at","2026-10-01T00:00:00Z"),("close-2","body.findings.0.state","NO_DATA"),
            ("close-2","body.findings.0.delta","0.02"),("close-2","body.findings.0.object","other"),
        ])

    def test_empty_bank_scope_needs_signed_evidence(self):
        p=fixture("T47")
        body(p,"D3")["banks"]=[]
        for i in range(5):
            drop(p,f"bank-{i}")
            close=body(p,f"close-{i}")
            close["banks"]=[]
            del close["runs"]["RECON-09"]
        self.assertRaises(ev.EvidenceError,check,p)
        record(p,"empty","NO_BANKS",dict(reason="NO_ENABLED_BANKS",register="signed-register"))
        self.assertEqual(check(p)["bankScope"],"NO_ENABLED_BANKS_CONFIRMED")
        self.reject(p,[("empty","body.reason","MISSING"),("empty","body.register",""),
                       ("empty","at","2026-11-07T00:00:00Z"),("empty","source","FINANCE")])

class ThirdVenue(Checks):
    def check_kraken_minimum(self, pack):
        short = deepcopy(pack)
        drop(short, "Bthird-0", "Ethird-0")
        body(short, "third-REVIEW")["orders"].pop(0)
        self.assertRaisesRegex(ev.EvidenceError, "^MINIMUM_COVERAGE$", check, short)

    def test_same_release_cross_check(self):
        packs = [fixture(phase, "SAME") for phase in ("T46", "T47", "T66")]
        trusted = {}
        for p in packs:
            for key, digest in fake_index(p).items():
                self.assertEqual(trusted.setdefault(key, digest), digest)
        first, observations, third = [check(p, trusted=trusted) for p in packs]
        self.assertEqual(first["a2Proof"], third["a2Proof"])
        self.assertEqual(first["counts"]["BINANCE"], 200)
        self.assertNotIn("KRAKEN", first["counts"])
        self.assertIn("KRAKEN", observations["venues"])
        self.assertEqual(third["counts"], {"KRAKEN": 200})
        self.check_kraken_minimum(packs[2])
        self.assertEqual(observations["shadowDays"], third["shadowDays"])
        self.assertEqual(observations["dayDigest"], third["dayDigest"])
        self.assertEqual(len(third["dayDigest"]), 64)
        self.assertIsNone(first["dayDigest"])
        self.assertEqual(observations["accountDigests"], third["accountDigests"])
        self.assertLess(first["accountDigests"].items(), observations["accountDigests"].items())
        signed = deepcopy(packs[2])
        body(signed, "bank-0")["reference"] = "replacement"
        self.assertNotEqual(observations["dayDigest"], check(signed)["dayDigest"])
        get(signed, "T47")["at"] = "2026-11-03T00:00:00Z"
        self.assertRaisesRegex(ev.EvidenceError, "OBSERVATIONS_AFTER_SIGNOFF", check, signed)
        for pack, proof in ((packs[1], "T65"), (packs[1], "cut-KRAKEN-3"), (packs[2], "T47")):
            bad = deepcopy(pack)
            drop(bad, proof)
            self.assertRaises(ev.EvidenceError, check, bad)

    def test_all_senders_and_absolute_upper_bound(self):
        p = fixture("T66")
        self.reject(p, [
            ("STOP", "body.measurements.0.uncertaintyUs", 101),
            ("STOP", "body.measurements.0.sender", "out-2"),
            ("STOP", "body.measurements.0.start", "2026-11-08T09:00:00.100000Z"),
            ("STOP", "body.measurements.0.observed", "WRITTEN"),
            ("STOP", "body.measurements.0.end", "2026-11-08T08:59:59Z"),
            ("STOP", "body.maximumMs", 999), ("PRESSURE", "body.measurements", []),
            ("PRESSURE", "body.measurements.0.id", "STOP-out-1"),
            ("PRESSURE", "body.measurements.0.observed", "SKIPPED"),
            ("PRESSURE", "body.measurements.1.end", "2026-11-08T09:00:01Z"),
            ("D4", "body.senders", ["out-1", "out-2", "out-3"]),
        ])

        for action in ("STOP", "PRESSURE"):
            over = deepcopy(p)
            row = body(over, action)
            row["measurements"][0]["uncertaintyUs"] = 101
            row["maximumMs"] = 1001
            self.assertRaisesRegex(ev.EvidenceError, "MEASURED_DEADLINE", check, over)

    def test_split_needs_initial_release(self):
        p = fixture("T66", "SPLIT")
        self.assertEqual(check(p)["counts"], {"KRAKEN": 200})
        for proof in ("T49", "T65", "T46", "D4", "STOP", "RESTORE", "ROLLBACK", "PRESSURE",
                      "shadow-0", "close-4", "third-D1", "third-D2"):
            bad = deepcopy(p)
            drop(bad, proof)
            self.assertRaises(ev.EvidenceError, check, bad)
        self.reject(p, [
            ("T49", "body.candidate", "c" * 40), ("T49", "at", "2026-10-23T00:00:00Z"),
            ("third-D1", "at", "2026-10-27T00:00:00Z"), ("third-D2", "at", "2026-10-27T00:00:00Z"),
            ("D3", "at", "2026-10-27T00:00:00Z"), ("D4", "at", "2026-10-27T00:00:00Z"),
            ("STOP", "body.maximumMs", 0),
            ("D4", "body.venue", "BINANCE"), ("STOP", "body.maximumMs", 1001),
            ("PRESSURE", "body.maximumMs", 1001), ("RESTORE", "body.outcome", "OPEN"),
            ("ROLLBACK", "body.venue", "BITSTAMP"), ("third-D1", "body.target", "INITIAL"),
            ("Bthird-0", "body.execution.venue", "BINANCE"),
        ])
        self.check_kraken_minimum(p)


if __name__ == "__main__":
    unittest.main()
