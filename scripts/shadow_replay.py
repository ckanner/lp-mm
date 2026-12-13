"""T47, simulated time only. No venue transport, authentication or approval.

A deterministic source writes observations, not signed evidence. A later
process verifies the entire committed prefix before appending the next tick.
No input accepts a feed, a trading target, a customer or a trust index.
"""
import argparse
from collections import Counter, defaultdict
from contextlib import closing, contextmanager
from dataclasses import dataclass
from datetime import date, time, timedelta
from hashlib import sha256
import json
import os
from pathlib import Path
import sqlite3
import stat
import sys
from zoneinfo import ZoneInfo, ZoneInfoNotFoundError

import release_checks
import venue_evidence as gate
from venue_evidence import EvidenceError, require


ORIGIN = {"origin": "SYNTHETIC_ONLY", "clock": "SIMULATED", "actualObservationDays": 0,
          "formalT47": "BLOCKED", "canRelease": False, "canTrade": False, "canScale": False}
FAULTS = ("none", "missing-feed", "isolation-unknown", "missing-run", "cursor-gap", "unexplained")
FILE = "t47-synthetic.sqlite3"
APP_ID = int.from_bytes(b"LP47", "big")
QUOTES = {"BTC/USDT": "70000", "BTC/USD": "70020", "EUR/USD": "1.07", "USD/JPY": "150"}
HOURLY = ("RECON-01", "RECON-02", "RECON-05", "RECON-06", "RECON-07")
DAILY = ("RECON-03", "RECON-04", "RECON-08", "RECON-09")


@dataclass(frozen=True, order=True)
class Tick:
    end: str
    stream: str
    day: str
    ordinal: int
    number: int
    last: bool


def utc(value):
    return value.isoformat().replace("+00:00", "Z")


def plan(batch, shadow, close, zone_name, cutoff, fault):
    require(batch in gate.BATCHES and fault in FAULTS, "SCENARIO")
    zone = ZoneInfo(gate.text(zone_name, r"[A-Za-z0-9_+-]+(?:/[A-Za-z0-9_+-]+)*"))
    cut = time.fromisoformat(gate.text(cutoff, r"[0-9]{2}:[0-9]{2}"))
    needs = release_checks.policy(batch)[0]["T47"]["needs"]
    require(set(needs) == {"T20", "T43", "T45"} | ({"T65"} if batch == "SAME" else set()), "TASK_GRAPH")
    markets = {"BINANCE": ["BTC/USDT"], "BITSTAMP": ["BTC/USD"], "BROKER": ["EUR/USD", "USD/JPY"]}
    if batch == "SAME":
        markets["KRAKEN"] = ["BTC/USD"]
    ticks, windows = [], {}
    for stream, first in (("SHADOW", shadow), ("CLOSE", close)):
        day = date.fromisoformat(gate.text(first, r"[0-9]{4}-[0-9]{2}-[0-9]{2}"))
        spans = gate.observation_windows(day, cut, zone)
        windows[stream] = {}
        for i, (key, (start, end)) in enumerate(spans.items()):
            require(start < end, "INVALID_WINDOW")
            current, n = start, 0
            while current < end:
                current = min(end, current + timedelta(hours=1))
                n += 1
                ticks.append(Tick(utc(current), stream, key, i, n, current == end))
            windows[stream][key] = dict(start=utc(start), end=utc(end), expectedTicks=n)
    # Different code or different UTC windows must never extend an old run.
    revision = [sha256(Path(p).read_bytes()).hexdigest() for p in
                (__file__, gate.__file__, release_checks.__file__)]
    return dict(batch=batch, markets=markets, windows=windows, fault=fault, zone=zone_name, cut=cutoff,
                orderMinutes=60, prerequisites=needs, localVersion=release_checks.canonical(revision)), sorted(ticks)


def buckets(site, products):
    field = "POSITION" if site == "BROKER" else "BALANCE"
    keys = [(a, field) for a in sorted({a for p in products for a in gate.pair(p)})]
    if site == "BROKER":
        keys.append(("USD", "MARGIN"))
    return keys


def simulated_close(tick, markets, fault):
    balances = []
    for site, products in markets.items():
        before = tick.ordinal + int(fault == "cursor-gap" and site == "BITSTAMP")
        values = []
        for asset, field in buckets(site, products):
            actual = 105 + tick.ordinal if field != "POSITION" else -25
            item = dict(asset=asset, field=field, actual=str(actual), ledger=str(actual))
            if site in gate.CEX:
                item.update(available=str(actual - 5), frozen="5")
            values.append(item)
        balances.append(dict(site=site, fromCursor=f"sim-{site}-{before}",
                             toCursor=f"sim-{site}-{tick.ordinal + 1}", values=values))
    bank = dict(asset="USD", actual="150", ledger="149.99" if fault == "unexplained" else "150")
    terms = dict(party="simulated", asset="USD", owed="10", applied="9", openIn="1",
                 payable="3", delivered="2", openOut="1", principal="12", paid="4", frozen="1",
                 eligible="7", reserved="20", corrections="-1", used="19", debit="5000", credit="5000")
    return dict(balances=balances, bank=bank, settlement=[terms], autoAdjusted=False,
                brokerPositionChecked=True, marginChecked=True)


def observe(tick, scope):
    """Generate one independent local slice. A gap is persisted, never backfilled."""
    fault = scope["fault"] if tick.ordinal == 2 else "none"
    markets = scope["markets"]
    x = dict(end=tick.end, stream=tick.stream, day=tick.day, loadIsolated=True)
    if tick.stream == "SHADOW":
        weekend = date.fromisoformat(tick.day).weekday() >= 5
        quotes = {s: {p: QUOTES[p] for p in products} for s, products in markets.items()}
        if weekend:
            quotes["BROKER"] = {}
        if fault == "missing-feed" and tick.number == 2:
            quotes["BITSTAMP"] = {}
        x.update(quotes=quotes, calendar="sim-weekend" if weekend else None,
                 loadIsolated=fault != "isolation-unknown", productionRoute="BLOCKED", productionSends=0,
                 realOrders=0, simulation=f"sim-{tick.day}-{tick.number}", quantity="0.01", notional="700")
    else:
        x["checks"] = list(HOURLY)
        if fault == "missing-run" and tick.number == 2:
            x["checks"].remove("RECON-05")
        if tick.last:
            x["checks"].extend(DAILY)
            x.update(simulated_close(tick, markets, fault))
    return x


@contextmanager
def local_store(directory, scope):
    """Only initialize our private file. Never attach to an existing user DB."""
    root = Path(directory)
    root.mkdir(mode=0o700, exist_ok=True)
    info = root.lstat()
    require(stat.S_ISDIR(info.st_mode) and info.st_uid == os.getuid() and not info.st_mode & 0o077, "PRIVATE_DIRECTORY")
    path = root / FILE
    for item in root.iterdir():
        info = item.lstat()
        require(item.name in {FILE, FILE + "-journal"} and stat.S_ISREG(info.st_mode) and info.st_uid == os.getuid()
                and info.st_nlink == 1 and not info.st_mode & 0o077, "FOREIGN_STATE")
    new = not path.exists()
    if new:
        require(not (root / (FILE + "-journal")).exists(), "FOREIGN_STATE")
        os.close(os.open(path, os.O_CREAT | os.O_EXCL | os.O_RDWR, 0o600))
    else:
        with path.open("rb") as f:
            header = f.read(72)
        require(header.startswith(b"SQLite format 3\x00") and header[68:] == b"LP47", "FOREIGN_STATE")
    with closing(sqlite3.connect(path)) as db:
        db.execute("PRAGMA trusted_schema=OFF")
        db.execute("PRAGMA synchronous=FULL")
        if new:
            with db:
                db.execute("BEGIN IMMEDIATE")
                db.execute(f"PRAGMA application_id={APP_ID}")
                db.execute("CREATE TABLE checkpoint (id INTEGER PRIMARY KEY CHECK(id=1), scope TEXT, n INTEGER, chain TEXT)")
                db.execute("CREATE TABLE ticks (seq INTEGER PRIMARY KEY, payload TEXT, chain TEXT)")
                db.execute("INSERT INTO checkpoint VALUES(1, ?, 0, ?)", (scope, scope))
        yield db


def collect(directory, scope, ticks, steps):
    if steps is not None:
        gate.integer(steps)
    identity = release_checks.canonical([ORIGIN, scope])
    samples = []
    with local_store(directory, identity) as db:
        with db:
            db.execute("BEGIN IMMEDIATE")
            saved, start, head = db.execute("SELECT scope,n,chain FROM checkpoint WHERE id=1").fetchone()
            require(saved == identity, "SCENARIO_CHANGED")
            require(type(start) is int and 0 <= start <= len(ticks), "INVALID_CHECKPOINT")
            chain = identity
            for seq, payload, tag in db.execute("SELECT seq,payload,chain FROM ticks ORDER BY seq"):
                require(seq == len(samples) and seq < start, "MISSING_TICK")
                chain = release_checks.canonical([chain, seq, payload])
                require(chain == tag and payload == encode(observe(ticks[seq], scope)), "TICK_CHANGED")
                samples.append(json.loads(payload))
            require(len(samples) == start and chain == head, "INVALID_CHECKPOINT")
        stop = len(ticks) if steps is None else min(len(ticks), start + steps)
        for seq in range(start, stop):
            sample = observe(ticks[seq], scope)
            payload = encode(sample)
            tag = release_checks.canonical([chain, seq, payload])
            with db:
                changed = db.execute("UPDATE checkpoint SET n=?,chain=? WHERE id=1 AND n=? AND chain=?",
                                     (seq + 1, tag, seq, chain))
                require(changed.rowcount == 1, "CONCURRENT_REPLAY")
                db.execute("INSERT INTO ticks VALUES(?,?,?)", (seq, payload, tag))
            chain = tag
            samples.append(sample)
    return samples, chain


def encode(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"), allow_nan=False)


def check_shadow(samples, markets, day, active):
    products = {s: Counter({p: 0 for p in pairs}) for s, pairs in markets.items()}
    simulated, calendars = set(), set()
    for row in samples:
        require(set(row["quotes"]) == set(markets), "MISSING_VENUE_DAY")
        calendars.add(row["calendar"])
        for site, quotes in row["quotes"].items():
            for symbol, price in quotes.items():
                gate.amount(price, positive=True)
                products[site][symbol] += 1
        qty = gate.amount(row["quantity"], "BTC", positive=True)
        quote = gate.amount(row["quotes"]["BINANCE"]["BTC/USDT"], positive=True)
        require(gate.cash("USDT", qty, quote, True) == gate.amount(row["notional"], "USDT"), "SIMULATED_NOTIONAL")
        simulated.add(gate.text(row["simulation"]))
    day.update(simulatedOrders=len(simulated), samples={s: dict(counts) for s, counts in products.items()})
    require(len(simulated) == len(samples) and len(calendars) == 1, "DUPLICATE_OR_MISSING_SAMPLE")
    calendar = calendars.pop()
    day["closedCalendar"] = calendar
    observed = set()
    for site, counts in products.items():
        closed = site == "BROKER" and calendar is not None
        present = gate.feed_activity(set(markets[site]), dict(counts), calendar if closed else None)
        require(all(n == (0 if closed else len(samples)) for n in counts.values()), "MISSING_PRODUCT_FEED")
        observed.update((site, symbol) for symbol in present)
    require(observed, "MISSING_VENUE_DAY")
    gate.shadow_isolated(day)
    active.update(observed)


def check_close(samples, scope, day, cursors):
    start, end = gate.stamp(day["start"]), gate.stamp(day["end"])
    runs = defaultdict(list)
    for sample in samples:
        for code in sample["checks"]:
            runs[code].append(sample["end"])
    day["checks"] = {k: len(v) for k, v in runs.items()}
    close = samples[-1]
    gate.reconciliation_flags(close)
    day["autoAdjusted"] = close["autoAdjusted"]
    markets = scope["markets"]
    expected = {(site, *key) for site, products in markets.items() for key in buckets(site, products)}
    day["expectedBalances"] = len(expected) + 1
    day["observedBalances"] = 0
    differences = 0
    for group in close["balances"]:
        site = group["site"]
        gate.advance_cursor(cursors, site, group)
        for row in group["values"]:
            key = site, row["asset"], row["field"]
            require(key in expected, "BALANCE_EVIDENCE")
            expected.remove(key)
            day["observedBalances"] += 1
            actual = gate.external_balance(site, row)
            _, outcome = gate.balance_result(actual, row["ledger"], 0, row["asset"])
            differences += int(outcome == "DIFFERENCE")
    require(not expected, "NO_EXTERNAL_DATA")
    bank = close["bank"]
    require(bank["asset"] == "USD", "BANK_SCOPE")
    actual = gate.amount(bank["actual"], "USD")
    day["observedBalances"] += 1
    _, outcome = gate.balance_result(actual, bank["ledger"], 0, "USD")
    day["unexplained"] = differences + int(outcome == "DIFFERENCE")
    require(day["unexplained"] == 0, "UNEXPLAINED_DIFFERENCE")
    gate.reconciliation_runs(dict(runs=dict(runs), deployments=[]), start, end, scope["orderMinutes"], True)
    gate.settlement_totals(close["settlement"], {("simulated", "USD")})


def report(scope, ticks, samples, chain):
    require(len(samples) <= len(ticks), "UNEXPECTED_TICK")
    grouped = defaultdict(list)
    real_orders = sends = 0
    for tick, event in zip(ticks, samples):
        require((event["stream"], event["day"], event["end"]) == (tick.stream, tick.day, tick.end), "SOURCE_CUT")
        if tick.stream == "SHADOW":
            sends += gate.integer(event["productionSends"])
            real_orders += gate.integer(event["realOrders"])
        grouped[tick.stream, tick.day].append(event)
    days, active, cursors, blockers = [], set(), {}, set()
    for stream, windows in scope["windows"].items():
        for key, span in windows.items():
            collected = grouped[stream, key]
            day = dict(stream=stream, day=key, **span, observedTicks=len(collected),
                       gaps=span["expectedTicks"] - len(collected))
            if collected:
                day["loadIsolated"] = all(x["loadIsolated"] is True for x in collected)
            if stream == "SHADOW" and collected:
                blocked = all(x["productionRoute"] == "BLOCKED" for x in collected)
                day.update(productionRoute="BLOCKED" if blocked else "UNKNOWN",
                           productionSends=sum(x["productionSends"] for x in collected),
                           realOrders=sum(x["realOrders"] for x in collected))
            try:
                require(len(collected) == span["expectedTicks"], "INCOMPLETE_WINDOW")
                require(day["loadIsolated"], "DAY_BOUNDARY_OR_LOAD")
                if stream == "SHADOW":
                    check_shadow(collected, scope["markets"], day, active)
                else:
                    check_close(collected, scope, day, cursors)
                day["status"] = "LOCAL_COMPLETE"
            except EvidenceError as e:
                day.update(status="NOT_READY", reason=str(e))
                blockers.add(str(e))
            days.append(day)
    if len(samples) == len(ticks) and active != {(s, p) for s, products in scope["markets"].items() for p in products}:
        blockers.add("INACTIVE_PRODUCT")
    require(len(days) == 10, "FIVE_CONSECUTIVE_DAYS")
    return dict(ORIGIN, status="NOT_READY" if blockers else "LOCAL_COMPLETE", blockers=sorted(blockers),
                batch=scope["batch"], fault=scope["fault"], localVersion=scope["localVersion"],
                prerequisitesNotAttested=scope["prerequisites"], zone=scope["zone"], cut=scope["cut"],
                orderMinutes=scope["orderMinutes"],
                observedTicks=len(samples), expectedTicks=len(ticks), replayDigest=chain,
                realOrders=real_orders, productionSends=sends, days=days)


def main(argv=None):
    parser = argparse.ArgumentParser(allow_abbrev=False, description="Local T47 rehearsal only. Never supplies formal or live evidence.")
    parser.add_argument("--state", required=True, type=Path, help="empty private local directory or previous checkpoint")
    parser.add_argument("--batch", choices=gate.BATCHES, default="SPLIT")
    parser.add_argument("--shadow-start", default="2026-10-30")
    parser.add_argument("--recon-start")
    parser.add_argument("--zone", default="America/New_York")
    parser.add_argument("--cut", default="00:00")
    parser.add_argument("--fault", choices=FAULTS, default="none")
    parser.add_argument("--steps", type=int, help="advance by at most N hourly ticks; 0 inspects the checkpoint")
    args = parser.parse_args(argv)
    try:
        close = args.shadow_start if args.recon_start is None else args.recon_start
        scope, ticks = plan(args.batch, args.shadow_start, close, args.zone, args.cut, args.fault)
        result = report(scope, ticks, *collect(args.state, scope, ticks, args.steps))
    except EvidenceError as error:
        result = dict(ORIGIN, status="NOT_READY", blockers=[str(error)])
    except (ValueError, TypeError, KeyError, OSError, OverflowError, sqlite3.Error, ZoneInfoNotFoundError):
        result = dict(ORIGIN, status="NOT_READY", blockers=["INVALID_SCENARIO_OR_STATE"])
    print(encode(result))
    return int(result["status"] != "LOCAL_COMPLETE")


if __name__ == "__main__":
    sys.exit(main())
