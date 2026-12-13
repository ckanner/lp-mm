"""Exercise the in-process inbox using only fresh PG19 integration fixtures."""
from dataclasses import dataclass
import json
import os
from pathlib import Path
import re
import subprocess
import sys

if __package__:
    from .infra_probe import Blocked, Inbox, LocalBus, RUNBOOK, policy, require
else:
    from infra_probe import Blocked, Inbox, LocalBus, RUNBOOK, policy, require

BACKEND = Path(__file__).resolve().parents[1] / "backend"
PACKAGE = "github.com/ckanner/lp-mm/backend/tests/integration"
TEST = "TestMonitorFacts"
PREFIX = "LOCAL_MONITOR "
ACTIVE = {"DOWNGRADE_GAP", "LOGIN_LOCK", "HALTED", "LATE_DELIVER", "LATE_RECEIVE", "USD_LIMIT"}
SCENES = {
    "clean": set(), "near": {"NEAR_LIMIT", "USD_LIMIT"}, "active": ACTIVE, "repeat": ACTIVE,
    "received": ACTIVE - {"LATE_RECEIVE"}, "recovered": set(), "missed": set(),
}
OFFSETS = {"near": -1, "active": 0, "repeat": 1, "received": 2, "recovered": 3, "missed": 5}


def unique(items):
    require(len(dict(items)) == len(items), "duplicate JSON key")
    return dict(items)


def frames(raw):
    # test2json can split one logical line over several output events.
    seq = [("start", None), ("run", TEST), ("pass", TEST), ("pass", None)]
    parts = []
    for line in raw.splitlines():
        event = json.loads(line, object_pairs_hook=unique)
        require(type(event) is dict and event.get("Package") == PACKAGE and seq, "unexpected Go event")
        key = event.get("Action"), event.get("Test")
        if key[0] == "output":
            text = event.get("Output")
            require(type(text) is str, "missing test output")
            if key[1] == TEST and len(seq) == 2:
                parts.append(text)
            else:
                require(key[1] is None and len(seq) == 1 and PREFIX not in text, "misplaced test output")
        else:
            require(key == seq.pop(0), "failed, skipped or unexpected test")
    require(not seq, "incomplete Go result")
    result = {}
    for line in "".join(parts).splitlines():
        if line.startswith(PREFIX):
            label, _, payload = line[len(PREFIX):].partition(" ")
            require(label in SCENES and label not in result, "unknown or repeated scene")
            result[label] = json.loads(payload, object_pairs_hook=unique)
    require(list(result) == list(SCENES), "missing or reordered scene")
    return result


def opaque(value):
    return type(value) is str and re.fullmatch(r"[0-9a-f]{64}", value) is not None


def facts(rows):
    require(type(rows) is list, "missing fact array")
    by_ref = {}
    for row in rows:
        require(type(row) is dict and set(row) == {"code", "reference", "atUs"}, "invalid fact fields")
        ref, code, stamp = row["reference"], row["code"], row["atUs"]
        require(opaque(ref) and ref not in by_ref and type(code) is str and code in RUNBOOK
                and type(stamp) is int and stamp > 0, "invalid or repeated fact")
        by_ref[ref] = row
    return by_ref


@dataclass(frozen=True)
class Notice:
    source: str
    code: str
    reference: str
    at_us: int


def verify(samples):
    """Independently derive openings and closures, retaining the opening time."""
    require(list(samples) == list(SCENES), "incomplete scenario")
    entity, last, due = None, 0, 0
    active, history, refs, notifications = {}, {}, {}, []
    for label, row in samples.items():
        require(type(row) is dict and set(row) == {"entity", "atUs", "active", "locks", "changes"},
                "invalid frame fields")
        stamp = row["atUs"]
        require(opaque(row["entity"]) and (entity is None or row["entity"] == entity)
                and type(stamp) is int and stamp > last, "foreign or stale frame")
        entity, last = row["entity"], stamp
        if label == "near":
            due = stamp + 1
        if label in OFFSETS:
            require(stamp == due + OFFSETS[label], "wrong settlement clock")
        now, locks = facts(row["active"]), facts(row["locks"])
        require(len(now) == len(SCENES[label]) and {item["code"] for item in now.values()} == SCENES[label],
                "wrong active set")
        for k, item in now.items():
            require(item["atUs"] == stamp and refs.setdefault(item["code"], k) == k, "unstable reference")
        require(len(set(refs.values())) == len(refs), "cross-code reference")
        count = 0 if label in ("clean", "near") else 2 if label == "missed" else 1
        require(len(locks) == count and all(locks.get(k) == v for k, v in history.items())
                and all(x["atUs"] <= stamp and x["code"] == "LOGIN_LOCK" for x in locks.values()),
                "changed or incomplete lock history")
        if count:
            lock = refs["LOGIN_LOCK"]
            require(lock in locks and locks[lock]["atUs"] < due and
                    not ((set(locks) - {lock}) & set(refs.values())), "wrong lock linkage")
        changes = row["changes"]
        require(type(changes) is dict and set(changes) == {"opened", "cleared", "historical"}, "invalid delta")
        opened = {k: r for k, r in now.items() if k not in active}
        closed = {k: r for k, r in active.items() if k not in now}
        missed = {k: r for k, r in locks.items() if k not in history and k not in now}
        require(facts(changes["opened"]) == opened and facts(changes["cleared"]) == closed
                and facts(changes["historical"]) == missed, "incorrectly deduplicated transition")
        active = {k: active.get(k, item) for k, item in now.items()}
        history = locks
        for source, items in (("active", opened), ("history", missed)):
            for ref, item in items.items():
                # One occurrence whether first seen as active or in login history.
                at = locks.get(ref, item)["atUs"]
                notifications.append(Notice(source, item["code"], ref, at))
    require(not active and len(notifications) == 8 and notifications[-1].source == "history"
            and notifications[-1].code == "LOGIN_LOCK",
            "incomplete alert journey")
    return notifications


def exercise(raw):
    return deliver(verify(frames(raw)))


def deliver(notifications):
    # Keep the mapping in memory. The public receipt exposes a drill-local link
    # only. A reference can become active again with a different opening time.
    wait = policy()["acknowledgeMs"]
    bus = LocalBus()
    inbox = Inbox(bus, wait)
    key = bus.issue("ALERT")
    ids, receipts = {}, {}

    def send(notice):
        identity = (notice.reference, notice.at_us)
        number = ids.setdefault(identity, len(ids) + 1)
        return number, inbox.send(key, notice.code, number)

    for notice in notifications:
        index, sent = send(notice)
        code = notice.code
        require(sent["escalatedTo"] is None and sent["acknowledgedBy"] is None, "premature response")
        require(inbox.tick(index, wait - 1) == sent, "early escalation")
        escalate = index % 2 == 0
        actor, elapsed = ("sim-oncall-B", wait) if escalate else ("sim-oncall-A", wait - 1)
        receipt = inbox.acknowledge(index, actor, elapsed)
        require(receipt["escalatedTo"] == (actor if escalate else None) and receipt["acknowledgedBy"] == actor
                and receipt["delayMs"] == elapsed and receipt["code"] == code
                and (receipt["owner"], receipt["action"]) == RUNBOOK[code]
                and inbox.tick(index, wait + 1) == receipt, "receipt mismatch")
        receipts[notice] = receipt
    for notice in reversed(notifications):
        _, replayed = send(notice)
        require(replayed == receipts[notice], "replay changed the original response")
    rows = [dict(receipt, source=n.source) for n, receipt in receipts.items()]
    require(len({x["link"] for x in rows}) == len(ids) == len(inbox.events) == len(notifications),
            "delivery count")
    return {"scope": "LOCAL_PG_INBOX", "frames": len(SCENES), "receipts": rows,
            "externalDelivery": False, "releaseApproved": False}


def run():
    require(os.environ.get("LPMM_TEST_DSN"), "requires the isolated test database")
    result = subprocess.run(["go", "test", "-count=1", "-race", "-json", "-tags=integration",
                             "-run", "^" + TEST + "$", "./tests/integration"], cwd=BACKEND, check=True,
                            env={**os.environ, "LPMM_TEST_MONITOR_FRAMES": "1"},
                            capture_output=True, text=True, timeout=180)
    return exercise(result.stdout)


if __name__ == "__main__":
    try:
        print(json.dumps(run(), sort_keys=True))
    except (Blocked, ValueError, OSError, subprocess.SubprocessError):
        sys.exit("Local monitor drill failed. Check the isolated PG19 test, frames and inbox.")
