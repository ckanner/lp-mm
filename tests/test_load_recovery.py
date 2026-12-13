"""Synthetic, offline tests for the signed X09 recovery inventory."""
from copy import deepcopy
from functools import lru_cache
import unittest

from test_release_gate import (NOW, DEPLOY, body, check, ev, fixture, gate, get, inspect,
                               refresh_checks, sha)


from load_witness import materialize, rebuild_closing


@lru_cache(maxsize=1)
def focused():
    # Keep mutation runs small. The end-to-end tests below separately exercise
    # the gate, checklist, A5 validation, external index and all delivery phases.
    p = fixture()
    wanted = {"A2", "C4", "TRIGGERS", "TIMING", *gate.load_recovery.INPUTS}
    p["records"] = [x for x in p["records"] if x["id"] in wanted]
    return p


def sample():
    return deepcopy(focused())


def batch(p, mode="HOT"):
    return tuple(body(p, name)["profiles"][mode] for name in
                 ("TIMING", "X09_REFERENCE", "X09_STATEMENT", "X09_RESTORED"))


def evaluate(p):
    records = {r["id"]: r for r in p["records"]}
    clocks = {k: ev.stamp(r["at"]) for k, r in records.items()}
    markets = {x["venue"]: set(x["pairs"]) for x in body(p, "A2")["markets"] if x["venue"] != "KRAKEN"}
    return gate.load_recovery.reconcile(p, records, clocks, markets, {"account-BINANCE"}, set())


def orders(p, key="HOT-IMMEDIATE"):
    _, ref, remote, book = batch(p)
    return ref["writes"][key], remote["orders"][key]["execution"], book["orders"][key]["execution"]


def journal(book, event, index=0):
    return [r for r in book["journals"] if r["event"] == event][index]


def reroute(p, site, account):
    """Change the sole authorized test route and both independently observed copies."""
    route = body(p, "C4")["recovery"]["routes"][0]
    route.update(venue=site, account=account)
    for mode in check.PROFILES:
        _, ref, statement, restored = batch(p, mode)
        for key, write in ref["writes"].items():
            for record in (write, statement["orders"][key]["execution"], restored["orders"][key]["execution"]):
                record.update(venue=site, account=account)


def reroute_one(p, mode, key):
    """Give an extra approved route its own chart and balanced before/after evidence."""
    routes = body(p, "C4")["recovery"]["routes"]
    route = dict(routes[0], venue="BINANCE", account="test-other", inventory="other")
    routes.append(route)
    for profile in check.PROFILES:
        run, ref, statement, restored = batch(p, profile)
        ref["opening"]["other"] = {"BTC": "1", "USDT": "20", "USD": "0"}
        ref["opening"]["venue"].update(BTC="1", USDT="80")
        if profile == mode:
            for row in (ref["writes"][key], statement["orders"][key]["execution"], restored["orders"][key]["execution"]):
                row.update(venue=route["venue"], account=route["account"])
            for receipt in restored["journals"]:
                if receipt["event"] == key:
                    for line in receipt["lines"]:
                        if line["account"] == "venue":
                            line["account"] = "other"
        rebuild_closing(run, ref, statement, restored, ("venue", "other"))


class LoadRecovery(unittest.TestCase):
    def denied(self, p, reason):
        with self.assertRaises(ev.EvidenceError) as blocked:
            evaluate(p)
        self.assertEqual(str(blocked.exception), reason)

    def blocked(self, pack, reason=None):
        # All hashes and the checklist are refreshed. A stale digest must not
        # accidentally hide a contradiction in the supplied business facts.
        refresh_checks(pack)
        now = ev.stamp(DEPLOY) if pack["phase"] == "PRE_RELEASE" else NOW
        with self.assertRaises(ev.EvidenceError) as blocked:
            inspect(pack, now=now)
        if reason:
            self.assertEqual(str(blocked.exception), reason)

    def test_x09_equal_totals_without_facts(self):
        for phase, batch in (("T48", "SPLIT"), ("T48", "SAME"), ("T66", "SPLIT"),
                             ("PRE_RELEASE", "SPLIT"), ("T49", "SAME")):
            with self.subTest(phase=phase, batch=batch):
                p = fixture(phase, batch)
                p["records"][:] = [x for x in p["records"] if not x["id"].startswith("X09_")]
                body(p, "C4").pop("recovery", None)
                for run in body(p, "TIMING")["profiles"].values():
                    for total in run["balances"].values():
                        total.update(debit="0", credit="0")
                self.blocked(p)

    def test_x09_zero_closing_after_real_movements(self):
        # Net zero is valid even when there were multiple writes and journals.
        p = fixture("T48", "SAME")
        materialize(p, zero=True)
        for profile in check.PROFILES:
            run, _, _, book = batch(p, profile)
            self.assertTrue(all(value == "0" for r in run["balances"].values() for value in r.values()))
            self.assertEqual(len(book["journals"]), 6)
        refresh_checks(p)
        result = inspect(p)
        expected = dict(trades=3, orders=2, fills=3, journals=6)
        self.assertEqual(result["recovery"], {k: expected for k in check.PROFILES})
        self.assertFalse(any(result[k] for k in gate.NEVER))
        self.assertNotIn("recovery", inspect(fixture("T42")))

    def test_x09_four_profiles_missing_facts(self):
        for mode, name, table, reason in (
                ("MIXED", "X09_REFERENCE", "trades", "X09_CUSTOMER_INVENTORY"),
                ("HOT", "X09_STATEMENT", "orders", "X09_STATEMENT_ORDERS"),
                ("THROTTLE", "X09_RESTORED", "orders", "X09_RESTORED_ORDERS"),
                ("RECOVERY", "X09_RESTORED", "journals", "X09_MISSING_JOURNAL")):
            with self.subTest(mode=mode, table=table):
                p = fixture()
                materialize(p, zero=True)
                body(p, name)["profiles"][mode][table].clear()
                self.blocked(p, reason)

    def test_x09_separate_live_roster(self):
        for account in ("account-BINANCE", "account-BROKER", "bank-1"):
            with self.subTest(account=account):
                p = fixture("T66")
                # Split D1 only lists the new venue. Replacing both the site
                # and account with a live initial route must also be denied.
                reroute(p, "BINANCE", account)
                self.blocked(p, "X09_LIVE_ACCOUNT")
                reroute(p, "KRAKEN", account)
                self.blocked(p, "X09_LIVE_ACCOUNT")
                p = fixture("T66")
                body(p, "C1")["testnet"] = account
                self.blocked(p, "LIVE_ACCOUNT_REUSE")
        p = fixture("T66")
        body(p, "C4")["recovery"]["customers"][0]["account"] = "bank-1"
        for mode in check.PROFILES:
            _, ref, _, restored = batch(p, mode)
            for capture in (ref, restored):
                for trade in capture["trades"].values():
                    trade["account"] = "bank-1"
        self.blocked(p, "X09_LIVE_ACCOUNT")
        p = fixture("T48")
        series = body(p, "CLOUD")["series"]
        series[2]["account"] = sha("bank-1")
        body(p, "CASE.S16")["runs"]["base"]["trace"] = sha(series)
        self.blocked(p, "LIVE_ACCOUNT_REUSE")

    def test_x09_third_venue_writes(self):
        for phase, cohort in (("T66", "SPLIT"), ("T48", "SAME"), ("PRE_RELEASE", "SAME"), ("T49", "SAME")):
            with self.subTest(phase=phase, cohort=cohort):
                p = fixture(phase, cohort)
                reroute(p, "BINANCE", "isolated-initial")
                self.blocked(p, "X09_THIRD_WRITES")
        for mode in check.PROFILES:
            with self.subTest(mode=mode):
                p = fixture("T66")
                reroute_one(p, mode, mode+"-IMMEDIATE")
                # Every item, total and timing is still valid, and the third
                # venue meets DUE. No other venue can replace IMMEDIATE.
                self.blocked(p, "X09_THIRD_WRITES")
                body(p, "C4")["targets"][mode]["coverage"].pop("IMMEDIATE")
                body(p, "D3")["coverage"][mode].pop("IMMEDIATE")
                self.assertEqual(inspect(p)["recovery"][mode]["orders"], 2)

    def test_x09_one_write_per_task_across_profiles(self):
        for duplicate in ("t-HOT-DUE", "t-MIXED-IMMEDIATE"):
            p = sample()
            _, reference, _, restored = batch(p)
            reference["writes"]["HOT-IMMEDIATE"]["task"] = duplicate
            restored["orders"]["HOT-IMMEDIATE"]["task"] = duplicate
            self.denied(p, "X09_REPEAT_TASK")

    def test_x09_third_signed_floor_and_window(self):
        for minimum, at_end in ((2, False), (1, True)):
            with self.subTest(minimum=minimum, at_end=at_end):
                p = fixture("T66")
                plan = body(p, "TRIGGERS")["profiles"]["HOT"]
                run = batch(p)[0]
                key, extra = "HOT-DUE", "HOT-second"
                for coverage in (body(p, "C4")["targets"]["HOT"]["coverage"], body(p, "D3")["coverage"]["HOT"]):
                    coverage["DUE"] = minimum
                event = plan["events"][extra] = dict(plan["events"][key])
                if at_end:
                    event["start"] = run["window"]["until"]
                decision = plan["commits"]["commit-"+key]
                decision["triggers"].append(extra)
                decision["due"][extra] = event["start"]
                run["events"][extra] = {"sender-1": dict(run["events"][key]["sender-1"], trace=sha(extra))}
                materialize(p)
                self.assertEqual(inspect(p)["recovery"]["HOT"]["orders"], 3)
                # A second venue contributes to the total but cannot fill
                # a missing signed sample. The upper window bound is open.
                reroute_one(p, "HOT", key)
                self.blocked(p, "X09_THIRD_WRITES")

    def test_x09_sources_and_authorizations(self):
        for name in gate.load_recovery.INPUTS:
            p = fixture("T66")
            get(p, name)["source"] = "LIVE_CEX"
            self.blocked(p, "WRONG_SOURCE")
            p = fixture()
            get(p, name)["at"] = "2026-10-25T00:00:00.000001Z"
            self.blocked(p, "PREREQUISITE_ORDER")
        p = fixture()
        body(p, "C4")["recovery"]["routes"][0]["account"] = "account-BINANCE"
        self.blocked(p, "X09_LIVE_ACCOUNT")
        p = fixture()
        body(p, "X09_RESTORED")["profiles"]["RECOVERY"]["trace"] = sha("different")
        with self.assertRaisesRegex(ev.EvidenceError, "LAUNCH_CHECK"):
            inspect(p)

    def test_x09_run_and_common_cut(self):
        for name in gate.load_recovery.INPUTS:
            p = sample()
            groups = body(p, name)["profiles"]
            groups["HOT"], groups["MIXED"] = groups["MIXED"], groups["HOT"]
            self.denied(p, "X09_BATCH")
            p = sample()
            body(p, name)["profiles"]["HOT"]["cut"] = "2026-10-24T12:59:00.000001Z"
            self.denied(p, "X09_CUT")
            p = sample()
            body(p, name)["isolation"] = "other-cluster"
            self.denied(p, "X09_ISOLATION")
        p = sample()
        p["candidate"] = "a" * 64
        self.denied(p, "X09_BATCH")
        p = sample()
        batch(p)[3]["trace"] = batch(p, "MIXED")[2]["trace"]
        self.denied(p, "DUPLICATE_TRACE")
        p = sample()
        body(p, "X09_REFERENCE")["profiles"].pop("THROTTLE")
        self.denied(p, "X09_PROFILES")
        p = sample()
        batch(p)[3]["autoAdjusted"] = True
        self.denied(p, "X09_ADJUSTMENT")

    def test_x09_clock_and_capture(self):
        p = sample()
        get(p, "X09_RESTORED")["at"] = "2026-10-24T12:59:59.999999Z"
        self.denied(p, "X09_RECOVERY_TIME")
        p = sample()
        get(p, "X09_STATEMENT")["at"] = "2026-10-24T12:58:59.999999Z"
        self.denied(p, "X09_CUT")
        for wrong in ("2026-10-24T12:00:00Z", "2026-10-24T13:00:00.000001Z"):
            p = sample()
            for witness in batch(p)[1:]:
                witness["cut"] = wrong
            self.denied(p, "X09_RECOVERY_TIME")
        p = sample()
        for witness in batch(p)[1:]:
            witness["cut"] = "2026-10-24T12:00:01Z"
        self.denied(p, "X09_ORDER_CLOCK")
        p = sample()
        batch(p)[3]["orders"]["HOT-DUE"]["verified"] = "2026-10-24T13:00:00.000001Z"
        self.denied(p, "X09_ORDER_CLOCK")
        p = sample()
        journal(batch(p)[3], "HOT-DUE")["committed"] = "2026-10-24T12:00:00.999999Z"
        self.denied(p, "X09_JOURNAL_TIME")
        p = sample()
        journal(batch(p)[3], "commit-HOT-IMMEDIATE")["committed"] = "2026-10-24T12:00:00.000001Z"
        self.denied(p, "X09_JOURNAL_TIME")
        for wrong in ("2026-10-24T12:00:00.999899Z", "2026-10-24T12:00:02.000001Z"):
            p = sample()
            for order in orders(p)[1:]:
                order["fills"][0]["at"] = wrong
            self.denied(p, "X09_FILL_CLOCK")

    def test_x09_c4_isolated_scope(self):
        for field, value, reason in (
                ("account", "account-BINANCE", "X09_LIVE_ACCOUNT"),
                ("venue", "KRAKEN", "X09_ROUTE_SCOPE"),
                ("pairs", ["BTC/USD"], "X09_ROUTE_SCOPE"),
                ("pairs", ["BTC/USDT", "BTC/USDT"], "X09_PRODUCTS"),
                ("fees", ["EUR"], "X09_ROUTE_SCOPE"),
                ("sides", ["LONG"], "X09_PRODUCTS"),
                ("expense", "venue", "X09_LEDGER_ALIAS"),
                ("orderScope", "SYSTEM", "X09_KEY_SCOPE"),
                ("fillScope", "SESSION", "X09_SESSION")):
            p = sample()
            body(p, "C4")["recovery"]["routes"][0][field] = value
            self.denied(p, reason)
        p = sample()
        body(p, "C4")["recovery"]["scope"] = "LIVE"
        self.denied(p, "X09_ISOLATION")
        p = sample()
        body(p, "C4")["recovery"]["customers"][0]["pairs"] = ["USDT/USD"]
        self.denied(p, "X09_CUSTOMER_SCOPE")
        for key, value in (("account", "unapproved"), ("venue", "BITSTAMP"), ("pair", "BTC/USD")):
            p = sample()
            for row in orders(p):
                row[key] = value
            self.denied(p, "X09_ROUTE")

    def test_x09_commit_and_trade_links(self):
        p = sample()
        _, _, _, book = batch(p)
        book["trades"]["no-send-HOT"].update(quantity="1.00", gross="10.0000")
        self.assertEqual(evaluate(p)["HOT"]["trades"], 3)
        book["trades"].pop("no-send-HOT")
        self.denied(p, "X09_RESTORED_CUSTOMERS")
        p = sample()
        batch(p)[3]["trades"]["no-send-HOT"]["gross"] = "12"
        self.denied(p, "X09_TRADE_CHANGED")
        for field, value, why in (("account", "user2", "X09_CUSTOMER"),
                                  ("side", "LONG", "X09_CUSTOMER"),
                                  ("clientOrder", "c-commit-HOT-DUE", "X09_DUPLICATE_INTENT"),
                                  ("committed", "2026-10-24T12:00:00.000001Z", "X09_COMMIT_TIME")):
            p = sample()
            for row in (batch(p)[1], batch(p)[3]):
                row["trades"]["no-send-HOT"][field] = value
            self.denied(p, why)

    def test_x09_send_and_task_clocks(self):
        for field, value, why in (
                ("clientOrder", "drift", "X09_WRITE_CHANGED"), ("task", "drift", "X09_WRITE_CHANGED"),
                ("sender", "sender-2", "X09_WRITE_CLOCK"), ("written", "2026-10-24T12:00:00.999901Z", "X09_WRITE_CLOCK"),
                ("created", "2026-10-24T11:59:59.999999Z", "X09_TASK_CLOCK"),
                ("reserved", "2026-10-24T12:00:00.000001Z", "X09_TASK_CLOCK"),
                ("claimed", "2026-10-24T12:00:00.999901Z", "X09_TASK_CLOCK")):
            p = sample()
            orders(p)[0][field] = value
            self.denied(p, why)
        p = sample()
        batch(p)[1]["writes"].pop("HOT-DUE")
        self.denied(p, "X09_SEND_INVENTORY")
        p = sample()
        obs = batch(p)[2]["orders"]
        obs["HOT-STOP"] = deepcopy(obs["HOT-DUE"])
        self.denied(p, "X09_STATEMENT_ORDERS")

    def test_x09_stop_receipts(self):
        p = sample()
        batch(p)[1]["stops"].clear()
        self.denied(p, "X09_STOP_INVENTORY")
        p = sample()
        batch(p)[1]["stops"]["HOT-STOP"]["start"] = "2026-10-24T12:00:00.000001Z"
        self.denied(p, "X09_STOP_START")
        p = sample()
        batch(p)[1]["stops"]["HOT-STOP"]["senders"].pop("sender-1")
        self.denied(p, "X09_STOP_SENDERS")
        for key, value, reason in (
                ("revision", 2, "X09_STOP_ACK"),
                ("acknowledged", "2026-10-24T12:00:01Z", "X09_STOP_ACK"),
                ("lastWrite", None, "X09_LAST_WRITE"),
                ("lastWrite", "MIXED-DUE", "X09_LAST_WRITE")):
            p = sample()
            batch(p)[1]["stops"]["HOT-STOP"]["senders"]["sender-1"][key] = value
            self.denied(p, reason)
        p = sample()
        run, ref, _, _ = batch(p)
        stopped = ref["stops"]["HOT-STOP"]
        for node in stopped["senders"]:
            at = "2026-10-24T12:00:00.999898Z"
            stopped["senders"][node].update(lastWrite=None, acknowledged=at)
            run["events"]["HOT-STOP"][node]["end"] = at
        self.denied(p, "X09_SEND_AFTER_STOP")
        stopped["resume"] = dict(at="2026-10-24T12:00:00.999899Z", revision=2, trace=sha("resumed"))
        self.assertEqual(evaluate(p)["HOT"]["orders"], 2)
        stopped["resume"]["at"] = "2026-10-24T12:00:00.999901Z"
        self.denied(p, "X09_SEND_AFTER_STOP")

    def test_x09_stop_version_clock(self):
        p = sample()
        plan = body(p, "TRIGGERS")["profiles"]["HOT"]["events"]
        run, reference, _, _ = batch(p)
        events, stops = run["events"], reference["stops"]
        key, late = "HOT-STOP", "HOT-LATE"
        current = stops[key]
        other = stops[late] = deepcopy(current)
        plan[late] = deepcopy(plan[key])
        events[late] = deepcopy(events[key])

        def update(version, start, end):
            plan[late]["start"] = start
            other.update(start=start, revision=version)
            for sender, report in other["senders"].items():
                report.update(revision=version, acknowledged=end)
                events[late][sender].update(end=end, trace=sha("second-"+sender))

        # Overlapping requests can commit in either order. Neither JSON
        # iteration nor packet arrival order determines the control version.
        current["revision"] = 10
        for report in current["senders"].values():
            report["revision"] = 10
        update(9, "2026-10-24T12:00:00.500000Z", "2026-10-24T12:00:01Z")
        self.assertEqual(evaluate(p)["HOT"]["orders"], 2)
        update(9, "2026-10-24T12:00:00.999900Z", "2026-10-24T12:00:01Z")
        self.assertEqual(evaluate(p)["HOT"]["orders"], 2)
        update(9, "2026-10-24T12:00:00.999901Z", "2026-10-24T12:00:01Z")
        self.denied(p, "X09_CONTROL_VERSION")
        current["resume"] = dict(at="2026-10-24T12:00:01.010000Z", revision=12, trace=sha("resume"))
        update(11, "2026-10-24T12:00:02Z", "2026-10-24T12:00:02.5Z")
        self.denied(p, "X09_CONTROL_VERSION")
        update(13, "2026-10-24T12:00:02Z", "2026-10-24T12:00:02.5Z")
        self.assertEqual(evaluate(p)["HOT"]["orders"], 2)

    def test_x09_distinct_request_order_and_fill(self):
        p = sample()
        for order in orders(p):
            order["clientOrder"] = "o-HOT-DUE"
        self.denied(p, "X09_REPEAT_SEND")
        p = sample()
        for order in orders(p)[1:]:
            order["order"] = "remote-HOT-DUE"
        self.denied(p, "X09_DUPLICATE_ORDER")
        for duplicate in ("HOT-IMMEDIATE-f1", "HOT-DUE-f0", "MIXED-DUE-f0"):
            p = sample()
            # Retain the nominal quantity, independent statement and every
            # journal. Merely reissuing an ID under the same scope is invalid.
            for order in orders(p)[1:]:
                order["fills"][0]["fill"] = duplicate
            journal(batch(p)[3], "HOT-IMMEDIATE")["fill"] = duplicate
            self.denied(p, "X09_DUPLICATE_FILL")

    def test_x09_legal_identifier_reuse_within_scope(self):
        p = sample()
        spec = body(p, "C4")["recovery"]["routes"][0]
        spec.update(orderScope="SESSION", fillScope="SESSION_PAIR")
        for mode in check.PROFILES:
            _, ref, remote, ledger = batch(p, mode)
            for key, row in ref["writes"].items():
                row["session"] = key
                for item in (remote, ledger):
                    execution = item["orders"][key]["execution"]
                    execution.update(session=key, order="order")
                    execution["fills"][0]["fill"] = "f1"
                journal(ledger, key)["fill"] = "f1"
        self.assertEqual(evaluate(p)["HOT"]["fills"], 3)
        spec["fillScope"] = "PAIR"
        self.denied(p, "X09_DUPLICATE_FILL")

    def test_x09_external_volume_and_fees(self):
        p = sample()
        _, remote, local = orders(p)
        remote["fills"].reverse()
        local["fills"][0]["price"] = "10.00"
        self.assertEqual(evaluate(p)["HOT"]["fills"], 3)
        local["fills"][0]["fee"] = "0.99"
        self.denied(p, "X09_EXECUTION_CHANGED")
        for field, value, why in (("feeAsset", "USD", "X09_FILL_AMOUNT"),
                                  ("gross", "3.999999999999999999", "X09_FILL_AMOUNT"),
                                  ("price", "10.000000000000000001", "X09_LIMIT"),
                                  ("quantity", "0.399999999999999999", "X09_FILL_INVENTORY"),
                                  ("gross", 4, "DECIMAL_TEXT"), ("gross", "4.0000000000000000000", "DECIMAL_TEXT")):
            p = sample()
            for row in orders(p)[1:]:
                row["fills"][0][field] = value
            self.denied(p, why)
        p = sample()
        for row in orders(p)[1:]:
            row["fills"].pop()
        self.denied(p, "X09_FILL_INVENTORY")

    def test_x09_roster_signed_at_or_after_cut(self):
        p = sample()
        cut = batch(p)[1]["cut"]
        get(p, "TRIGGERS")["at"] = cut
        self.assertEqual(evaluate(p)["HOT"]["orders"], 2)
        get(p, "TRIGGERS")["at"] = "2026-10-24T12:58:59.999999Z"
        self.denied(p, "X09_ROSTER_CUTOFF")

    def test_x09_resolved_and_released_only(self):
        for status in ("UNKNOWN", "PARTIALLY_FILLED", "REJECTED", "FILLED"):
            p = sample()
            for row in orders(p, "HOT-DUE")[1:]:
                row["status"] = status
            self.denied(p, "X09_UNRESOLVED_ORDER")
        for item in (dict(released="0"), dict(held="1"), dict(released="2")):
            p = sample()
            batch(p)[3]["orders"]["HOT-DUE"].update(item)
            self.denied(p, "X09_RESERVATION")
        # An authoritative rejection need not have a remote order ID. It
        # releases the whole quantity and must not create a fictitious fill.
        p = sample()
        run, ref, remote, ledger = batch(p)
        key = orders(p, "HOT-DUE")[1]["order"]
        self.assertIsNotNone(key)
        for row in orders(p, "HOT-DUE")[1:]:
            row.update(order=None, status="REJECTED", fills=[], filled="0")
        ledger["orders"]["HOT-DUE"]["released"] = "2"
        self.denied(p, "X09_REFUSAL")
        for reason, proof in (("TIMEOUT", sha("lost")), ("MIN_NOTIONAL", "0"*64)):
            for row in orders(p, "HOT-DUE")[1:]:
                row["decline"] = dict(reason=reason, trace=proof)
            self.denied(p, "X09_REFUSAL")
        for row in orders(p, "HOT-DUE")[1:]:
            row["decline"] = dict(reason="MIN_NOTIONAL", trace=sha("rejection"))
        stale = journal(ledger, "HOT-DUE")
        self.denied(p, "X09_UNEXPECTED_JOURNAL")
        ledger["journals"].remove(stale)
        rebuild_closing(run, ref, remote, ledger)
        self.assertEqual(evaluate(p)["HOT"], dict(trades=3, orders=2, fills=2, journals=5))
        # A remote ID identifies the order. It cannot prove a final refusal.
        for row in orders(p, "HOT-DUE")[1:]:
            row["order"] = key
            row["decline"]["reason"] = "INSUFFICIENT_FUNDS"
        self.assertEqual(evaluate(p)["HOT"], dict(trades=3, orders=2, fills=2, journals=5))
        for cause in ("TIMEOUT", "LOOKUP_MISS", "DUPLICATE", "UNKNOWN", "not-a-refusal"):
            for row in orders(p, "HOT-DUE")[1:]:
                row["decline"]["reason"] = cause
            self.denied(p, "X09_REFUSAL")

    def test_x09_missing_duplicate_and_balanced_wrong_journal(self):
        p = sample()
        batch(p)[3]["journals"].pop()
        self.denied(p, "X09_MISSING_JOURNAL")
        p = sample()
        book = batch(p)[3]
        duplicate = deepcopy(book["journals"][0])
        book["journals"].append(duplicate)
        self.denied(p, "X09_DUPLICATE_JOURNAL")
        duplicate["journal"] = "other"
        self.denied(p, "X09_UNEXPECTED_JOURNAL")
        p = sample()
        rows = journal(batch(p)[3], "HOT-IMMEDIATE")["lines"]
        rows[4:] = []
        self.denied(p, "X09_JOURNAL_LINES")
        for field, value in (("account", "desk"), ("asset", "USD"), ("side", "C"), ("amount", "2")):
            p = sample()
            entry = journal(batch(p)[3], "HOT-IMMEDIATE")["lines"]
            entry[4][field] = value
            if field == "amount":
                entry[5][field] = value
            self.denied(p, "X09_JOURNAL_LINES")
        p = sample()
        rows = journal(batch(p)[3], "commit-HOT-IMMEDIATE")["lines"]
        rows.extend(deepcopy(rows[:2]))
        self.denied(p, "X09_JOURNAL_LINES")

    def test_x09_endpoints_and_account_balances(self):
        for name in ("opening", "closing"):
            p = sample()
            batch(p)[2][name]["venue"]["BTC"] = "0"
            self.denied(p, "X09_STATEMENT_BALANCE")
        p = sample()
        batch(p)[3]["closing"].pop("expense")
        self.denied(p, "X09_ACCOUNTS")
        p = sample()
        batch(p)[1]["opening"]["venue"].pop("USD")
        self.denied(p, "X09_ASSETS")
        p = sample()
        ledger = batch(p)[3]["closing"]
        # Keep the total debit/credit exactly unchanged while reallocating
        # the customer's balance to the test expense account.
        ledger["client"]["USDT"], ledger["expense"]["USDT"] = "29", "2"
        self.denied(p, "X09_LEDGER_BALANCE")
        p = sample()
        batch(p)[0]["balances"]["USDT"].update(debit="0", credit="0")
        self.denied(p, "X09_TRIAL_BALANCE")

    def test_x09_managed_fee_basis(self):
        p = sample()
        run, ref, remote, ledger = batch(p)
        _, statement, recovered = orders(p)
        recovered["fills"][1]["feeAsset"] = ""
        self.assertEqual(evaluate(p)["HOT"]["fills"], 3)
        statement["fills"][0].update(feeAsset="BTC", fee="0.1")
        recovered["fills"][0].update(feeAsset="BTC", fee="0.1")
        self.denied(p, "X09_FILL_AMOUNT")
        for line in journal(ledger, "HOT-IMMEDIATE")["lines"][4:]:
            line.update(asset="BTC", amount="0.1")
        # The change applies to all profiles using this route. Reconstruct the
        # signed examples with a base-denominated fee on each purchase.
        c4 = body(p, "C4")["recovery"]
        c4["routes"][0]["feeBasis"] = "RECEIVED"
        for mode in check.PROFILES - {"HOT"}:
            other_run, other_ref, other_statement, other_ledger = batch(p, mode)
            for witness in (other_statement, other_ledger):
                witness["orders"][mode+"-IMMEDIATE"]["execution"]["fills"][0].update(feeAsset="BTC", fee="0.1")
            for line in journal(other_ledger, mode+"-IMMEDIATE")["lines"][4:]:
                line.update(asset="BTC", amount="0.1")
            rebuild_closing(other_run, other_ref, other_statement, other_ledger)
        rebuild_closing(run, ref, remote, ledger)
        self.assertEqual(evaluate(p)["HOT"]["journals"], 6)
        c4["routes"][0]["fees"] = ["USDT"]
        self.denied(p, "X09_FILL_AMOUNT")
        c4["routes"][0]["fees"].append("BTC")
        for row in (statement, recovered):
            row["fills"][0]["fee"] = "0.4"
        for line in journal(ledger, "HOT-IMMEDIATE")["lines"][4:]:
            line["amount"] = "0.4"
        rebuild_closing(run, ref, remote, ledger)
        self.denied(p, "X09_NET_RECEIPT")
        p = sample()
        for order in orders(p, "HOT-DUE"):
            order["limit"] = "10.000000000000000001"
        self.denied(p, "X09_LIMIT")

    def test_x09_legal_identifier_reuse_across_pairs(self):
        p = sample()
        catalog = next(r for r in body(p, "A2")["markets"] if r["venue"] == "BINANCE")
        catalog["pairs"].append("ETH/USDT")
        c4 = body(p, "C4")
        c4["assets"].append("ETH")
        route = c4["recovery"]["routes"][0]
        route["orderScope"] = "PAIR"
        route["pairs"].append("ETH/USDT")
        ref, remote, book = orders(p, "HOT-DUE")
        ref["pair"] = "ETH/USDT"
        for order in (remote, book):
            order.update(pair="ETH/USDT", order="remote-HOT-IMMEDIATE")
            order["fills"][0]["fill"] = "HOT-IMMEDIATE-f0"
        record = journal(batch(p)[3], "HOT-DUE")
        record["fill"] = "HOT-IMMEDIATE-f0"
        for line in record["lines"][:2]:
            line["asset"] = "ETH"
        for mode in check.PROFILES:
            run, original, statement, ledger = batch(p, mode)
            for balances in original["opening"].values():
                balances["ETH"] = "0"
            original["opening"]["venue"]["ETH"] = "2"
            original["opening"]["desk"]["ETH"] = "-2"
            rebuild_closing(run, original, statement, ledger)
        self.assertEqual(evaluate(p)["HOT"]["fills"], 3)
        route["orderScope"] = "ACCOUNT"
        self.denied(p, "X09_DUPLICATE_ORDER")
