"""T43 offline probes. No socket client, external credentials or release action."""
from dataclasses import dataclass, replace
from decimal import Decimal, localcontext
from hmac import compare_digest
import json
from pathlib import Path
import re
from secrets import token_bytes

CONFIG = Path(__file__).resolve().parents[1] / "deploy" / "local-drill.json"
ROUTES = {"READ_BOOK": "mock-feed", "LOOKUP": "mock-status", "ALERT": "mock-inbox"}
ALIASES = {"READ_BOOK": "local-market-reader", "LOOKUP": "local-order-reader",
           "ALERT": "local-alert-sender"}
PENDING = ("T42", "S16_TESTNET", "S16_CLOUD", "C3", "D4", "X12_EXTERNAL")
# On-call and escalation targets below are simulated roles. No real contact.
RUNBOOK = {
    "NO_PRICE": ("desk", "check pair and source validity"),
    "FEED_LOST": ("venue", "disable source and refresh the complete book"),
    "API_DOWN": ("venue", "pause new sends and check original order IDs"),
    "VERIFY_ORDER": ("desk", "keep reservations and query the original ID"),
    "RECON_BREAK": ("finance", "preserve the cut and investigate the difference"),
    "FORCED_HEDGE": ("desk", "check capped price and remaining exposure"),
    "POSITION_LIMIT": ("desk", "suspend increases in this instrument"),
    "USD_LIMIT": ("desk", "suspend increases in this USD direction"),
    "LOW_BALANCE": ("finance", "reconcile balances and pending reservations"),
    "LOGIN_LOCK": ("access", "verify identity before unlocking"),
    "HALTED": ("desk", "confirm every writer has acknowledged the halt"),
    "NEAR_LIMIT": ("finance", "review remaining settlement capacity"),
    "DOWNGRADE_GAP": ("finance", "retain usage and pause new risk"),
    "LATE_RECEIVE": ("finance", "verify the uncollected obligation"),
    "LATE_DELIVER": ("finance", "verify delivery proof without releasing early"),
    "DUE_SOON": ("desk", "check the oldest lot and venue readiness"),
    "OVERDUE": ("desk", "freeze new risk and review the overdue lot"),
    "PRIMARY_DOWN": ("infra", "stop quotes, trades and sends until reconciliation"),
}


class Blocked(ValueError):
    """Only non-sensitive, predefined error messages may cross this boundary."""


def require(condition, reason):
    if not condition:
        raise Blocked(reason)


def _unique(pairs):
    require(len(dict(pairs)) == len(pairs), "duplicate setting")
    return dict(pairs)


def policy(raw=None):
    data = json.loads(CONFIG.read_text() if raw is None else raw, object_pairs_hook=_unique)
    fixed = {"stage": "LOCAL", "transport": "in-process", "productionEgress": False,
             "submit": False, "writers": 1, "coldWriters": 0, "routes": ROUTES, "aliases": ALIASES}
    require(type(data) is dict and set(data) == set(fixed) | {"demoThresholds"}, "invalid profile")
    for key, value in fixed.items():
        require(type(data[key]) is type(value) and data[key] == value, "unsafe local profile")
    t = data["demoThresholds"]
    require(type(t) is dict and set(t) == {"noPriceMs", "earlyWarningMs", "acknowledgeMs"}
            and all(type(x) is int and 1 <= x <= 3_600_000 for x in t.values()), "invalid demo timing")
    return t


class LocalBus:
    """Ephemeral per-purpose capabilities. There is deliberately no network fallback."""

    def __init__(self):
        self._keys = {op: token_bytes(32) for op in ROUTES}
        require(len(set(self._keys.values())) == len(ROUTES), "capability collision")

    def issue(self, op):
        return self._keys[op]

    def rotate(self, op):
        key = token_bytes(32)
        require(key not in self._keys.values(), "capability reuse")
        self._keys[op] = key

    def accepts(self, op, route, alias, key):
        return op in ROUTES and ROUTES[op] == route and ALIASES[op] == alias and (
            isinstance(key, bytes) and compare_digest(self._keys[op], key))


@dataclass(frozen=True)
class Venue:
    revision: int = 1
    generation: int = 1
    enabled: bool = True
    active: bool = True

    def disconnect(self):
        return replace(self, generation=self.generation + 1, active=False)

    def configure(self, enabled):
        require(type(enabled) is bool, "invalid manual switch")
        return Venue(self.revision + 1, self.generation + 1, enabled, False)

    def resync(self, revision, generation, *, book, api, balance, reconciled):
        ok = self.enabled and type(revision) is int and type(generation) is int and (
            revision, generation) == (self.revision, self.generation)
        return replace(self, active=ok and all(x is True for x in (book, api, balance, reconciled)))


def rate(n, total):
    require(type(n) is int and type(total) is int and 0 <= n <= total <= 10**12, "invalid counter")
    if total == 0:
        return None
    with localcontext() as context:
        context.prec = 36
        return format(Decimal(n) / Decimal(total), ".8f")


def number(raw, signed=False):
    require(type(raw) is str and re.fullmatch(r"-?(?:0|[1-9][0-9]*)(?:\.[0-9]{1,18})?", raw)
            and len(raw.replace(".", "").removeprefix("-")) <= 38
            and (signed or not raw.startswith("-")), "invalid decimal metric")
    return Decimal(raw)


@dataclass(frozen=True)
class Sample:
    requests: int = 1000
    errors: int = 5
    quotes: int = 80
    quote_failures: int = 2
    login_failures: int = 3
    no_price_ms: int = 0
    feed_up: bool = True
    api_up: bool = True
    venue_balance: str = "1500"
    required_balance: str = "100"
    net: str = "-0.01"
    average: str = "70000"
    floating_pnl: str = "-1.25"
    position_limit: str = "1"
    usd: str = "700"
    usd_limit: str = "50000"
    over_band_ms: int = 0
    pending: str = "0"
    pending_age_ms: int = 0
    until_due_ms: int | None = None
    verify_order: bool = False
    recon_break: bool = False
    forced: bool = False
    locked: bool = False
    halted: bool = False
    near_limit: bool = False
    deficit: str = "0"
    late_receive: bool = False
    late_deliver: bool = False
    primary_up: bool = True

    def observe(self, limits):
        flags = (self.feed_up, self.api_up, self.primary_up, self.halted, self.locked, self.near_limit,
                 self.verify_order, self.recon_break, self.forced, self.late_receive, self.late_deliver)
        require(all(type(x) is bool for x in flags), "invalid status")
        require(all(type(x) is int and x >= 0 for x in (self.login_failures, self.no_price_ms,
                    self.over_band_ms, self.pending_age_ms)), "invalid count or duration")
        due = self.until_due_ms
        require(due is None or type(due) is int, "invalid deadline")
        net, cap = number(self.net, True), number(self.position_limit)
        usd, usd_cap = number(self.usd, True), number(self.usd_limit)
        number(self.average)
        number(self.floating_pnl, True)
        number(self.pending)
        require(cap > 0 and usd_cap > 0, "missing risk policy")
        active = {
            "NO_PRICE": self.no_price_ms >= limits["noPriceMs"],
            "FEED_LOST": not self.feed_up, "API_DOWN": not self.api_up,
            "VERIFY_ORDER": self.verify_order, "RECON_BREAK": self.recon_break,
            "FORCED_HEDGE": self.forced, "POSITION_LIMIT": net.copy_abs() >= cap,
            "USD_LIMIT": usd.copy_abs() >= usd_cap,
            "LOW_BALANCE": number(self.venue_balance) < number(self.required_balance),
            "LOGIN_LOCK": self.locked, "HALTED": self.halted, "NEAR_LIMIT": self.near_limit,
            "DOWNGRADE_GAP": number(self.deficit) > 0, "LATE_RECEIVE": self.late_receive,
            "LATE_DELIVER": self.late_deliver, "DUE_SOON": due is not None and 0 < due <= limits["earlyWarningMs"],
            "OVERDUE": due is not None and due <= 0, "PRIMARY_DOWN": not self.primary_up,
        }
        with localcontext() as context:
            context.prec = 80
            utilization = format(net.copy_abs() / cap, ".8f")
        public = {
            "platform": {"requests": self.requests, "errorRate": rate(self.errors, self.requests),
                         "loginFailures": self.login_failures, "quoteFailureRate": rate(self.quote_failures, self.quotes)},
            "venue": {"alias": "sim-A", "feedUp": self.feed_up, "apiUp": self.api_up,
                      "asset": "USDT", "balance": self.venue_balance},
            "instrument": {"pair": "BTC/USDT", "net": self.net, "average": self.average,
                           "floatingPnl": self.floating_pnl, "utilization": utilization,
                           "overBandMs": self.over_band_ms, "pending": self.pending,
                           "pendingAgeMs": self.pending_age_ms, "nextDueMs": due},
        }
        return public, {name for name, triggered in active.items() if triggered}


class Inbox:
    """Exercise delivery, timeout and acknowledgement without a real recipient."""

    def __init__(self, bus, timeout):
        self.bus, self.timeout = bus, timeout
        self.events = {}
        self.times = {}

    def send(self, key, kind, seq):
        require(self.bus.accepts("ALERT", "mock-inbox", "local-alert-sender", key), "alarm route blocked")
        require(kind in RUNBOOK and type(seq) is int and seq > 0, "invalid alarm")
        owner, action = RUNBOOK[kind]
        entry = self.events.setdefault(seq, {
            "code": kind, "link": f"LOCAL-{seq:03d}", "owner": owner, "action": action,
            "channel": "mock-inbox", "receiver": "sim-oncall-A", "escalatedTo": None,
            "acknowledgedBy": None, "delayMs": None,
        })
        require(entry["code"] == kind, "alarm reference conflict")
        return entry.copy()

    def tick(self, seq, elapsed):
        require(seq in self.events and type(elapsed) is int and elapsed >= self.times.get(seq, 0), "invalid alarm clock")
        self.times[seq] = elapsed
        event = self.events[seq]
        if event["acknowledgedBy"] is None and elapsed >= self.timeout:
            event["escalatedTo"] = "sim-oncall-B"
        return event.copy()

    def acknowledge(self, seq, actor, elapsed):
        current = self.tick(seq, elapsed)
        recipient = current["escalatedTo"] or current["receiver"]
        require(actor == recipient, "invalid acknowledgement")
        if current["acknowledgedBy"] is None:
            self.events[seq].update(acknowledgedBy=actor, delayMs=elapsed)
        return self.events[seq].copy()


def exercise_alerts(t, bus):
    inbox = Inbox(bus, t["acknowledgeMs"])
    key = bus.issue("ALERT")
    cases = {
        "NO_PRICE": {"no_price_ms": t["noPriceMs"]}, "FEED_LOST": {"feed_up": False},
        "API_DOWN": {"api_up": False}, "VERIFY_ORDER": {"verify_order": True},
        "RECON_BREAK": {"recon_break": True}, "FORCED_HEDGE": {"forced": True},
        "POSITION_LIMIT": {"net": "-1"}, "USD_LIMIT": {"usd": "50000"},
        "LOW_BALANCE": {"venue_balance": "99.99"}, "LOGIN_LOCK": {"locked": True},
        "HALTED": {"halted": True}, "NEAR_LIMIT": {"near_limit": True},
        "DOWNGRADE_GAP": {"deficit": "0.01"}, "LATE_RECEIVE": {"late_receive": True},
        "LATE_DELIVER": {"late_deliver": True}, "DUE_SOON": {"until_due_ms": t["earlyWarningMs"]},
        "OVERDUE": {"until_due_ms": 0}, "PRIMARY_DOWN": {"primary_up": False},
    }
    require(cases.keys() == RUNBOOK.keys(), "missing alarm drill")
    receipts = []
    for code, sample in cases.items():
        _, alerts = Sample(**sample).observe(t)
        require(alerts == {code}, "alarm mismatch")
        wait = t["acknowledgeMs"]
        for at, role in ((wait - 1, "sim-oncall-A"), (wait, "sim-oncall-B")):
            seq = len(receipts) + 1
            inbox.send(key, code, seq)
            inbox.tick(seq, at)
            receipts.append(inbox.acknowledge(seq, role, at))
    require(sum(x["escalatedTo"] is not None for x in receipts) == len(cases), "escalation mismatch")
    return receipts


def batch_gaps(rows):
    """Structural S16 check, never proof of a real session, authorization or signature."""
    required = ("LOCAL", "TESTNET", "CLOUD")
    if not isinstance(rows, list) or len(rows) > len(required):
        return ["INVALID_SERIES"]
    gaps = []
    identifiers = set()
    previous = 0
    for stage, row in zip(required, rows):
        fields = {"stage", "source", "account", "key", "egress", "at", "candidate", "production", "thirdVenue", "purpose", "result"}
        token = re.compile(r"[A-Za-z0-9_-]{1,64}").fullmatch
        if not isinstance(row, dict) or set(row) != fields or row["stage"] != stage:
            return ["OUT_OF_ORDER"]
        if row["source"] != {"LOCAL": "SIM", "TESTNET": "VENUE", "CLOUD": "ISOLATED"}[stage]:
            gaps.append("UNVERIFIED_SOURCE")
        if type(row["at"]) is not int or row["at"] <= previous:
            return ["INVALID_TIME"]
        previous = row["at"]
        if row["purpose"] != "ISOLATION" or row["result"] != "PASS":
            gaps.append("NO_ISOLATION_RESULT")
        if row["production"] is not False or row["thirdVenue"] is not False:
            gaps.append("UNAUTHORIZED_ROUTE")
        if row["candidate"] != rows[0]["candidate"] or not isinstance(row["candidate"], str) or not token(row["candidate"]):
            gaps.append("MIXED_BUILD")
        for key in ("account", "key", "egress"):
            alias = row[key]
            if not isinstance(alias, str) or not token(alias) or alias in identifiers:
                return ["REUSED_OR_INVALID_ALIAS"]
            identifiers.add(alias)
    return gaps + ["MISSING_" + x for x in required[len(rows):]]


def local_report():
    t = policy()
    bus = LocalBus()
    for operation, route in ROUTES.items():
        key = bus.issue(operation)
        alias = ALIASES[operation]
        require(bus.accepts(operation, route, alias, key), "mock route failed")
        require(not bus.accepts(operation, "external", alias, key), "unlisted target accepted")
        require(not bus.accepts("SUBMIT", route, alias, key), "write enabled")
        require(not bus.accepts(operation, route, "other", key), "cross-environment alias")
        bus.rotate(operation)
        require(not bus.accepts(operation, route, alias, key), "old key accepted")
    down = Venue().disconnect()
    good = dict(book=True, api=True, balance=True, reconciled=True)
    require(not down.active and not down.resync(1, 1, **good).active, "old feed accepted")
    for item in good:
        require(not down.resync(1, 2, **{**good, item: False}).active, "incomplete resync allowed")
    ready = down.resync(1, 2, **good)
    disabled = ready.configure(False)
    require(ready.active and not disabled.resync(2, 3, **good).active, "manual disable overridden")
    metrics, alarms = Sample().observe(t)
    require(not alarms, "normal exposure raised an alert")
    local = dict(stage="LOCAL", source="SIM", account="local-account", key="local-key",
                 egress="local-bus", at=1, candidate="drill", production=False, thirdVenue=False,
                 purpose="ISOLATION", result="PASS")
    return {"scope": "LOCAL_SIMULATION_ONLY", "cloudApproved": False, "pending": list(PENDING),
            "localBatch": local, "S16": batch_gaps([local]), "productionEgress": False, "externalMessages": 0,
            "allowlist": sorted(ROUTES), "oldKeysRejected": True, "manualDisablePreserved": True,
            "metrics": metrics, "simulatedAlarms": exercise_alerts(t, bus), "postgres": "NOT_RUN"}
