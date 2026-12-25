from copy import deepcopy
import contextlib
import io
import base64
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "scripts"))
import local_demo as demo


class DemoSafety(unittest.TestCase):
    def test_migration_series(self):
        with tempfile.TemporaryDirectory() as name:
            source = Path(name)
            body = "-- +goose Up\nSELECT 1;\n-- +goose Down\nDROP TABLE fixture;"
            for i in range(1, 31):
                (source / f"{i:05d}_demo.sql").write_text(body)
            required = ("00031_ops_recon.sql", "00032_ops_ledger.sql", "00033_ops_payments.sql",
                        "00034_recon_exchange.sql", "00035_venue_windows.sql", "00036_position_lots.sql",
                        "00037_wallet_ledger.sql", "00038_wallet_auth.sql",
                        "00039_wallet_kyc.sql", "00040_wallet_channels.sql", "00041_wallet_cashflows.sql", "00042_wallet_convert.sql", "00043_wallet_recon.sql",
                        "00044_hedge_endings.sql")
            for name in required:
                with self.assertRaises(demo.LocalError):
                    demo.migrations(source)
                (source / name).write_text(body)
            sql = demo.migrations(source)
            self.assertEqual(sql.count(b"SELECT 1;"), 44)
            self.assertNotIn(b"DROP", sql)
            for name in required:
                expected = source / name
                wrong = source / (name[:5] + "_other.sql")
                expected.rename(wrong)
                with self.assertRaises(demo.LocalError):
                    demo.migrations(source)
                wrong.rename(expected)
            tail = source / "00044_hedge_endings.sql"
            tail.write_text(body.replace("SELECT 1;", ""))
            with self.assertRaises(demo.LocalError):
                demo.migrations(source)
            tail.write_text(body.replace("SELECT 1;", "SELECT 44;"))
            duplicate = source / "00044_other.sql"
            duplicate.write_text(body)
            with self.assertRaises(demo.LocalError):
                demo.migrations(source)
            duplicate.unlink()
            # A subsequent ordered migration is also applied by the demo.
            (source / "00045_future.sql").write_text(body.replace("SELECT 1;", "SELECT 45;"))
            sql = demo.migrations(source)
            self.assertEqual(sql.count(b"SELECT "), 45)
            self.assertLess(sql.rindex(b"SELECT 1;"), sql.index(b"SELECT 44;"))
            self.assertLess(sql.index(b"SELECT 44;"), sql.index(b"SELECT 45;"))
            path = source / "00002_demo.sql"
            for text in ("", body + body, body.replace("Down", "Other")):
                path.write_text(text)
                with self.assertRaises(demo.LocalError):
                    demo.migrations(source)
            path.unlink()
            with self.assertRaises(demo.LocalError):
                demo.migrations(source)
            path.symlink_to(source / "00001_demo.sql")
            with self.assertRaises(demo.LocalError):
                demo.migrations(source)

    def test_opened_clients(self):
        items = [dict(role="CLIENT", category="CLIENT", owner=owner, subaccount=sub, currency=currency,
                      ledgerKey="A-" + str(2 * i + j) * 40, balance="0", status="ACTIVE")
                 for i, owner in enumerate(("client", "internal")) for j, sub in enumerate(("SETTLEMENT", "UNALLOCATED"))
                 for currency in ("BTC", "USDT")]

        def run(items, status=200, cursor=""):
            result = status, {}, json.dumps({"items": items, "nextCursor": cursor}).encode()
            with patch.object(demo, "request", return_value=result) as send:
                demo.client_accounts(Path("/tmp"), 8081, "ops", {})
                self.assertEqual(send.call_args.args[3], "/ops/v1/accounts?kind=CLIENT&limit=10")

        run(items)
        for case in [(items, 403), (items[:-1],), (items + items[:1],), (items, 200, "more"),
                     (items[:1] + items[:1] + items[2:],)]:
            with self.assertRaises(demo.LocalError):
                run(*case)
        for field, value in (("status", "DISABLED"), ("ledgerKey", "settle"), ("ledgerKey", "A-" + "f" * 40),
                             ("subaccount", "trade"), ("owner", "other"), ("balance", "1"), ("category", "BANK")):
            with patch.dict(items[0], {field: value}), self.assertRaises(demo.LocalError):
                run(items)
        with patch.dict(items[0], ledgerKey=items[2]["ledgerKey"]), patch.dict(items[1], ledgerKey=items[2]["ledgerKey"]):
            with self.assertRaises(demo.LocalError):
                run(items)

    def board(self, batch, traded=False, *, ladder=False):
        idx = batch["id"][2:]
        names = ["TRADING", "ORDER", "EXTERNAL", "TRIAL", "TRADING", "TRADING", "TRADING", "EXTERNAL", "EXTERNAL"]
        checks = [("RECON-0"+str(i), layer) for i, layer in enumerate(names, 1)]
        checks += [("SETTLE-0"+str(i), "SETTLEMENT") for i in range(1, 5)]
        counts = {"RECON-03": 4, "RECON-04": 18, "RECON-09": 1, "SETTLE-04": 2}
        facts = {}
        if traded:
            facts = {
                "RECON-01": [("NET", "BTC/USDT", "-0.05")],
                "RECON-05": [("TRADING", "BTC/USDT", "0.05")],
                "RECON-06": [("POSITION", "BTC/USDT", "-0.05"), ("REVISION", "BTC/USDT", "1"), ("ROLLING", "E1", "-0.05")],
                "RECON-07": [("LEG", "O3", "EXACT"), ("PRICE", "O3", "EXACT")],
                "SETTLE-01": [("UNPAID", "S2", "3503.5")],
                "SETTLE-02": [("UNDELIVERED", "S2", "0.05")],
                "SETTLE-04": [("USED", "client", "3503.86"), ("USED", "internal", "0"),
                              ("HOLD", "B2/H2/S2", "3503.86"), ("DAILY", "2026-12-01", "3503.86")],
            }
            counts.update({code: len(rows) for code, rows in facts.items()})
        elif ladder:
            counts.update({"RECON-01": 1, "RECON-05": 1, "RECON-06": 2})
            facts = {"RECON-01": [("NET", "BTC/USDT", "0")],
                     "RECON-05": [("TRADING", "BTC/USDT", "0")],
                     "RECON-06": [("POSITION", "BTC/USDT", "0"), ("REVISION", "BTC/USDT", "0")]}
        items = []
        for code, layer in checks:
            for i in range(counts.get(code, 0)):
                missing = layer == "EXTERNAL"
                reason = "UNCONFIRMED" if code == "RECON-09" else "MISSING_EXTERNAL" if missing else ""
                prefix = "K" if code == "RECON-09" else "D" if missing else "M"
                items.append(dict(id=f"{prefix}-{idx}-{len(items)+1}", code=code, layer=layer, reason=reason,
                                  severity="YELLOW" if missing else "NONE", state="UNKNOWN" if missing else "MATCH",
                                  expected="0", observed="" if missing else "0", verification=None))
                if code in facts:
                    field, ref, value = facts[code][i]
                    asset = {"SETTLE-01": "USDT", "SETTLE-02": "BTC", "SETTLE-04": "USD"}.get(code, "BTC/USDT")
                    items[-1].update(asset=asset, field=field, reference=ref, observed=value, expected=value)

        def summary(layer, code, count):
            missing = count if layer == "EXTERNAL" else 0
            state = "UNKNOWN" if missing else "MATCH" if count else "EMPTY"
            return dict(layer=layer, code=code, count=str(count), missing=str(missing),
                        differences="0", unexplained="0", state=state)

        layers = [("TRIAL", 18), ("TRADING", 4 if ladder else 0), ("EXTERNAL", 5), ("ORDER", 0), ("SETTLEMENT", 2)]
        if traded:
            layers = [("TRIAL", 18), ("TRADING", 7), ("EXTERNAL", 5), ("ORDER", 0), ("SETTLEMENT", 6)]
        return dict(batch=batch["id"], entity="issuer", owner="finance", state="UNKNOWN", bankScope="UNCONFIRMED",
                    day="2026-12-01", zone="Asia/Hong_Kong", asOf=batch["asOf"][:-1]+"456Z", nextCursor="",
                    items=items, layers=[summary(k, "", n) for k, n in layers],
                    checks=[summary(layer, code, counts.get(code, 0)) for code, layer in checks])

    def test_board_cannot_hide_missing_evidence(self):
        row = {"id": "B-1", "owner": "finance", "asOf": "2026-12-01T00:00:00.123Z"}
        valid = self.board(row)
        demo.check_board(valid, row)
        for changes in (dict(entity="other"), dict(owner="wrong"), dict(bankScope="NO_ENABLED_BANKS"),
                        dict(state="MATCH"), dict(layers=[{}]*5), dict(checks=[{}]*13),
                        dict(items=[]), dict(items=valid["items"][:-1]), dict(day="2026-12-02"),
                        dict(nextCursor="not-finished")):
            with self.subTest(field=next(iter(changes))), self.assertRaises(demo.LocalError):
                demo.check_board(dict(valid, **changes), row)
        # Keep the layer and overall counts unchanged while moving one
        # missing venue observation to the unrelated bank check.
        shifted = deepcopy(valid)
        shifted["items"][0].update(code="RECON-09", reason="UNCONFIRMED", id="K-1-42")
        with self.assertRaises(demo.LocalError):
            demo.check_board(shifted, row)
        for key, change in (("checks", dict(code="RECON-02")), ("layers", dict(count="0")),
                            ("items", dict(severity="NONE")), ("items", dict(state="MATCH")),
                            ("items", dict(id=valid["items"][1]["id"])), ("items", dict(id="D-3-42"))):
            board = deepcopy(valid)
            board[key][0].update(change)
            with self.subTest(key=key, change=change), self.assertRaises(demo.LocalError):
                demo.check_board(board, row)

    def test_board_pages_match_and_finish(self):
        first = {"id": "B-1", "owner": "finance", "asOf": "2026-12-01T00:00:00.123Z"}
        board = self.board(first)
        url = "reconciliations/B-1/board?limit=100"
        prefix = dict(board, nextCursor="page-2", items=board["items"][:3])
        rest = dict(board, items=board["items"][3:])

        def read(second):
            replies = {url: prefix, url+"&cursor=page-2": second}
            return demo.read_board(replies.__getitem__, first)
        self.assertEqual(read(rest), board)
        with patch.dict(prefix, state="MATCH"), self.assertRaises(demo.LocalError):
            read(rest)
        repeated = iter([prefix, dict(board, items=board["items"][3:6], nextCursor="page-2"),
                         dict(board, items=board["items"][6:])])
        with self.assertRaises(demo.LocalError):
            demo.read_board(lambda _: next(repeated), first)
        for changes in (dict(batch="B-2"), dict(nextCursor="page-2"), dict(asOf="2026-12-01T00:00:00.123457Z"),
                        dict(items=[]), dict(items=rest["items"][:-1]), dict(checks=board["checks"][:-1]),
                        dict(items=rest["items"]+board["items"][:1])):
            with self.subTest(field=next(iter(changes))), self.assertRaises(demo.LocalError):
                read(dict(rest, **changes))

    def test_trade_amount_identity_and_replay(self):
        levels = [dict(quantity=qty, price=price) for qty, price in
                  (("0.05", "70070"), ("0.1", "70090"), ("0.2", "70120.02"))]
        quote = dict(quoteId="q-1", pair="BTC/USDT", side="BUY", levels=levels, usedQuantity="0", revision="1",
                     remainingQuantity="0.2", maxQuantity="0.2", serverTime="2026-12-01T00:00:00.100Z",
                     expiresAt="2026-12-01T00:00:30.100Z")
        receipt = dict(clientOrderId="demo-only", orderId="O1", fillId="F1", quoteId="q-1", pair="BTC/USDT", side="BUY",
                       quantity="0.05", price="70070", amount="3503.5", filledAt="2026-12-01T00:00:00.123Z",
                       usedQuantity="0.05", remainingQuantity="0.15", revision="2",
                       remainingLevels=[dict(quantity="0.05", price="70090"), dict(quantity="0.15", price="70120.02")])

        def submit(actual, lookup=None):
            replies = [(200, {}, json.dumps(item).encode()) for item in (quote, actual, actual if lookup is None else lookup)]
            with patch.object(demo, "request", side_effect=replies) as call:
                demo.synthetic_trade(Path("."), 8080, "platform", {})
                self.assertEqual(call.call_args_list[1].args[4],
                                 dict(clientOrderId="demo-only", quoteId="q-1", quantity="0.05", seenPrice="70070"))
                self.assertEqual(call.call_args.args[3], "/v1/orders/by-client-id/demo-only")

        submit(receipt)
        with self.assertRaises(demo.LocalError):
            submit({})
        for changes in (dict(clientOrderId="other"), dict(quoteId="q-2"), dict(orderId=""), dict(fillId="O1"),
                        dict(pair="ETH/USDT"), dict(side="SELL"), dict(quantity="0.5"), dict(price="70071"),
                        dict(amount="3503.51"), dict(amount=3503.5), dict(remainingQuantity="0.14"), dict(revision="1"),
                        dict(filledAt="2026-12-01T00:00:30.101Z"), dict(filledAt="2026-12-01T00:00:01Z"),
                        dict(filledAt="2026-12-01T00:00:72.100Z"), dict(remainingLevels=[]), dict(unexpected=True)):
            # Even if lookup repeats the same wrong result, it must fail.
            with self.subTest(field=next(iter(changes))), self.assertRaises(demo.LocalError):
                submit(dict(receipt, **changes))
        with self.assertRaises(demo.LocalError):
            submit(receipt, dict(receipt, orderId="O2"))
        for changes in (dict(quoteId=""), dict(levels=[]), dict(maxQuantity="1"), dict(side="SELL")):
            with patch.dict(quote, **changes), self.assertRaises(demo.LocalError):
                submit(receipt)

    def test_reporting_smoke(self):
        def response(item):
            return 200, {}, json.dumps(item).encode()

        data = b"head\r\n'USDT,'inventory,'200000\r\n"
        digest = hashlib.sha256(data).hexdigest()
        result = {"receipt": {"operationId": "demo-export", "status": "APPLIED",
                              "audit": {"kind": "BALANCE_EXPORT", "newValue": digest}},
                  "download": {"data": base64.b64encode(data).decode(), "rows": 1, "sha256": digest}}
        batch = {"id": "B-1", "owner": "finance", "asOf": "2026-12-01T00:00:00.123Z"}
        board = self.board(batch)
        pages = [response({"items": []}), response({"items": [batch]}), response(board),
                 response({"items": [{"kind": "OPENING"}]}),
                 response({"snapshot": "scope-bound", "items": [{"currency": "USDT"}]})]
        with patch.object(demo, "request", side_effect=pages + [response(result)]) as send:
            demo.reporting(Path("/tmp"), 8081, "ops", {})
            self.assertEqual([call.args[3] for call in send.call_args_list],
                             ["/ops/v1/movements?limit=1", "/ops/v1/reconciliations?limit=1",
                              "/ops/v1/reconciliations/B-1/board?limit=100",
                              "/ops/v1/journals?limit=1", "/ops/v1/balances?tab=balances&currency=USDT&limit=1",
                              "/ops/v1/balances/export"])
            self.assertEqual(send.call_args.args[4], dict(operationId="demo-export", tab="balances",
                                                         currency="USDT", snapshot="scope-bound"))
        for i in range(len(pages) + 1):
            failed = pages + [response(result)]
            failed[i] = 403, {}, failed[i][2]
            with patch.object(demo, "request", side_effect=failed), self.assertRaises(demo.LocalError):
                demo.reporting(Path("/tmp"), 8081, "ops", {})
        wrong = "0" * 64
        for audit, file in [({"newValue": wrong}, {}), ({}, {"sha256": wrong}),
                            ({"newValue": wrong}, {"sha256": wrong}), ({}, {"rows": 2})]:
            with patch.dict(result["receipt"]["audit"], audit), patch.dict(result["download"], file):
                with patch.object(demo, "request", side_effect=pages + [response(result)]), self.assertRaises(demo.LocalError):
                    demo.reporting(Path("/tmp"), 8081, "ops", {})

        for i, row in enumerate([{"items": [{}]}, {"items": [{}]}, dict(board, asOf="other"),
                                 {"items": [{"kind": "OTHER"}]},
                                 {"snapshot": "scope-bound", "items": [{"currency": "BTC"}]}]):
            bad_pages = pages.copy()
            bad_pages[i] = response(row)
            with patch.object(demo, "request", side_effect=bad_pages + [response(result)]), self.assertRaises(demo.LocalError):
                demo.reporting(Path("/tmp"), 8081, "ops", {})

    def samples(self, at):
        items = []
        for key in ("system", "database", "sweep", "reconciliation"):
            raw = [{"label": "code", "value": "ONLINE"}, {"label": "ageMs", "value": "999"}]
            items.append(dict(id=key, state="ONLINE", lastHealthyAt=at, diagnostics=raw))
        names = ["binance-market", "bitstamp-market", "kraken-market", "binance-trade",
                 "bitstamp-trade", "kraken-trade", "broker", "alert", "kyc-vendor"]
        items.extend(dict(id=key, state="UNKNOWN", lastHealthyAt="") for key in names)
        return {"items": items}

    def test_signal_scope(self):
        at = "2026-12-01T00:00:00.123Z"
        samples = self.samples(at)
        self.assertEqual(demo.signal_check(samples), at)
        for i, change in [(11, {"id": "broker"}), (0, {"state": "UNKNOWN"}), (11, {"state": "ONLINE"}),
                          (10, {"lastHealthyAt": at}), (12, {"id": "alert"}), (12, {"state": "ONLINE"}),
                          (12, {"lastHealthyAt": at}), (2, {"diagnostics": []}), (3, {"lastHealthyAt": "bad"})]:
            with patch.dict(samples["items"][i], change), self.assertRaises(demo.LocalError):
                demo.signal_check(samples)
        with self.assertRaises(demo.LocalError):
            demo.signal_check({"items": samples["items"][:12]})
        with self.assertRaises(demo.LocalError):
            demo.signal_check({"items": samples["items"] + samples["items"][-1:]})
        for i, value in [(2, "15000"), (3, "90000"), (3, "-1")]:
            data = samples["items"][i]["diagnostics"][1]
            with patch.dict(data, {"value": value}), self.assertRaises(demo.LocalError):
                demo.signal_check(samples)
        samples["items"][3]["diagnostics"].append({"label": "unspecified", "value": "unexpected"})
        with self.assertRaises(demo.LocalError):
            demo.signal_check(samples)

    def test_dollars_held_at_the_observed_ask(self):
        self.assertIn('"SyntheticPeg":"0.9999:1.0001"', demo.FIXTURE_BOOK)
        for amount, expected in (("3503.5", "3503.86"), ("3496", "3496.35"), ("700.7", "700.78"), ("10000", "10001"), ("0.01", "0.02")):
            self.assertEqual(demo.held(amount), expected)

    def test_cycle_after_trade(self):
        original = {"id": "B-2", "owner": "finance", "asOf": "2026-12-01T00:01:00.123Z"}
        head = dict(original, id="B-3", asOf="2026-12-01T00:02:00.123Z")
        receipt = dict(orderId="O3", filledAt="2026-12-01T00:01:12.000Z", pair="BTC/USDT", quantity="0.05", amount="3503.5")
        board, latest = self.board(original), self.board(head, True)
        health = self.samples(head["asOf"])
        sweep = next(s for s in health["items"] if s["id"] == "sweep")
        sweep.update(state="UNKNOWN", lastHealthyAt=original["asOf"], summary="发现待处理事项，需人工核查")
        sweep["diagnostics"][0]["value"] = "UNKNOWN"
        replies = {"reconciliations?limit=2": {"items": [head, original]},
                   "reconciliations/B-3/board?limit=100": latest, "reconciliations/B-2/board?limit=100": board,
                   "health": health}
        def verify():
            demo.observe_cycle(replies.__getitem__, original, board, original["asOf"], receipt)
        verify()
        for code, field, edits in [
                ("RECON-07", "PRICE", {"reference": "O9"}),
                ("RECON-06", "POSITION", {"expected": "0.05", "observed": "0.05"}),
                ("SETTLE-01", "UNPAID", {"reference": "S5"}),
                ("SETTLE-02", "UNDELIVERED", {"asset": "USDT"}),
                ("SETTLE-04", "HOLD", {"reference": "B2/H2/S5"}),
                ("SETTLE-04", "DAILY", {"expected": "3503", "observed": "3503"}),
                # The dollars held are not the USDT amount.
                *(("SETTLE-04", name, {"expected": "3503.5", "observed": "3503.5"}) for name in ("DAILY", "HOLD", "USED")),
                ("SETTLE-04", "USED", {"reference": "internal"}),
                ("SETTLE-04", "USED", {"expected": "0", "observed": "0"})]:
            item = next(row for row in latest["items"] if row["code"] == code and row["field"] == field)
            with patch.dict(item, edits), self.assertRaises(demo.LocalError):
                verify()
        for at in ("2026-12-01T00:02:01.000Z", original["asOf"], "2026-12-01T00:00:59.999Z"):
            with self.subTest(filled=at), patch.dict(receipt, filledAt=at), self.assertRaises(demo.LocalError):
                verify()
        for changes in (dict(state="ONLINE"), dict(summary="已响应"), dict(lastHealthyAt="")):
            with patch.dict(sweep, changes), self.assertRaises(demo.LocalError):
                verify()

    def test_dealer_ladder_before_trade(self):
        first = {"id": "B-1", "owner": "finance", "asOf": "2026-12-01T00:00:00.123Z"}
        second = dict(first, id="B-2", asOf="2026-12-01T00:01:00.123Z")
        third = dict(first, id="B-3", asOf="2026-12-01T00:02:00.123Z")
        stamp = "2026-12-01T00:00:02.123Z"
        opening, flat, traded = self.board(first), self.board(second, ladder=True), self.board(third, True)
        self.assertEqual([len(b["items"]) for b in (opening, flat, traded)], [25, 29, 36])
        first_url = "reconciliations/B-1/board?limit=100"
        middle_url = "reconciliations/B-2/board?limit=100"
        recent = "reconciliations?limit=2"
        replies = {recent: {"items": [second, first]}, first_url: opening,
                   middle_url: flat, "health": self.samples(second["asOf"])}

        def warm(at=stamp):
            return demo.observe_cycle(replies.__getitem__, first, opening, first["asOf"], ladder_at=at)

        self.assertEqual(warm(), (second, flat, second["asOf"]))
        for at in (None, first["asOf"], "2026-12-01T00:01:00.124Z"):
            with self.subTest(ladder=at), self.assertRaises(demo.LocalError):
                warm(at)
        # Do not infer the mode from whatever rows the server returned.
        for other in (self.board(second), dict(flat, items=flat["items"][:-1]), dict(flat, items=flat["items"]*2)):
            with patch.dict(replies, {middle_url: other}), self.assertRaises(demo.LocalError):
                warm()
        for item in flat["items"]:
            if item["layer"] != "TRADING":
                continue
            for edit in (dict(field="ROLLING"), dict(reference="E1"), dict(asset="ETH/USDT"),
                         dict(expected="1", observed="1"), dict(expected="0", observed=""), dict(state="UNKNOWN")):
                with self.subTest(code=item["code"], field=item["field"], edit=edit), \
                        patch.dict(item, edit), self.assertRaises(demo.LocalError):
                    warm()
        revision = next(r for r in flat["items"] if r.get("field") == "REVISION")
        with patch.dict(revision, field="POSITION"), self.assertRaises(demo.LocalError):
            warm()
        ordinary = next(r for r in flat["items"] if r["code"] == "RECON-04")
        with patch.dict(ordinary, expected="1", observed="1"), self.assertRaises(demo.LocalError):
            warm()

        receipt = dict(orderId="O3", filledAt="2026-12-01T00:01:12.000Z", pair="BTC/USDT", quantity="0.05", amount="3503.5")
        health = self.samples(third["asOf"])
        sweep = next(s for s in health["items"] if s["id"] == "sweep")
        sweep.update(state="UNKNOWN", lastHealthyAt=second["asOf"], summary="发现待处理事项，需人工核查")
        sweep["diagnostics"][0]["value"] = "UNKNOWN"
        replies.update({recent: {"items": [third, second]}, "health": health,
                        "reconciliations/B-3/board?limit=100": traded})

        def check():
            return demo.observe_cycle(replies.__getitem__, second, flat, second["asOf"], receipt, ladder_at=stamp)

        self.assertEqual(check(), (third, traded, third["asOf"]))
        changed = deepcopy(flat)
        changed["items"][-1]["reference"] = "changed"
        for other in (changed, self.board(second)):
            with patch.dict(replies, {middle_url: other}), self.assertRaises(demo.LocalError):
                check()

    def test_observe_cycle(self):
        original = {"id": "B-1", "owner": "finance", "asOf": "2026-12-01T00:00:00.123Z"}
        head = dict(original, id="B-2", asOf="2026-12-01T00:01:00.123Z")
        board, latest = self.board(original), self.board(head)
        old, new = self.samples(original["asOf"]), self.samples(head["asOf"])
        replies = {"reconciliations?limit=2": {"items": [head, original]},
                   "reconciliations/B-2/board?limit=100": latest, "reconciliations/B-1/board?limit=100": board, "health": new}

        def run(page):
            with patch.object(demo.time, "monotonic", side_effect=[0, 0, 1, 2, 81]), patch.object(demo.time, "sleep"):
                demo.observe_cycle(page, original, board, original["asOf"])

        run(replies.__getitem__)
        # A change even outside the original first row is significant.
        changed = deepcopy(board)
        changed["items"][-1]["reference"] = "changed"
        with patch.dict(replies, {"reconciliations/B-1/board?limit=100": changed}), \
                self.assertRaisesRegex(demo.LocalError, "原截点被改写"):
            run(replies.__getitem__)
        # Commit is visible before the scheduler's heartbeat is published.
        lagging = iter([old, new])
        run(lambda path: next(lagging) if path == "health" else replies[path])
        for query, invalid in [
            ("reconciliations?limit=2", {"items": [original]}),
            ("reconciliations?limit=2", {"items": [head]}),
            ("reconciliations?limit=2", {"items": [head, dict(original, owner="other")]}),
            ("reconciliations?limit=2", {"items": [dict(head, asOf=original["asOf"]), original]}),
            ("reconciliations/B-2/board?limit=100", dict(latest, zone="UTC")),
            ("reconciliations/B-2/board?limit=100", dict(latest, checks=[{}] * 12)),
            ("reconciliations/B-2/board?limit=100", board),
            ("reconciliations/B-1/board?limit=100", dict(board, items=[])),
            ("health", self.samples("2026-12-01T00:01:00.124Z")),
            ("health", old)
        ]:
            with patch.dict(replies, {query: invalid}), self.assertRaises(demo.LocalError):
                run(replies.__getitem__)

    def test_rfc6238_sha256(self):
        sample = base64.b32encode(b"12345678901234567890123456789012").decode().rstrip("=")
        self.assertEqual(demo.otp(sample, 59), "119246")
        self.assertEqual(demo.otp(sample, 1111111109), "084774")

    def test_no_inherited_credentials_or_proxy(self):
        with patch.dict(os.environ, {"HTTPS_PROXY": "disallowed", "LPMM_TEST_DSN": "disallowed",
                                     "PGPASSWORD": "disallowed", "PGHOST": "disallowed", "NODE_OPTIONS": "disallowed"}):
            self.assertEqual(set(demo.environment(Path("/tmp"))), {"PATH", "HOME", "TMPDIR", "LANG"})
            with self.assertRaises(demo.LocalError):
                with demo.database(Path("/tmp"), Path("relative")):
                    self.fail("relative executable")
        with patch.object(demo, "run", return_value=b"PostgreSQL) 18.0") as run:
            with self.assertRaises(demo.LocalError):
                with demo.database(Path("/tmp"), Path("/bin")):
                    self.fail("wrong postgres")
            self.assertEqual(run.call_count, 1)

    def test_restricted_flags(self):
        with patch.object(sys, "argv", ["demo", "--observe-cycle"]):
            with self.assertRaises(demo.LocalError):
                demo.main()
        with patch.object(sys, "argv", ["demo", "--seconds", "3301"]):
            with self.assertRaises(demo.LocalError):
                demo.main()
        with patch.object(sys, "argv", ["demo", "--api-only", "--browser"]), contextlib.redirect_stderr(io.StringIO()):
            with self.assertRaises(SystemExit):
                demo.main()

    def test_private_failure_and_child_teardown(self):
        with tempfile.TemporaryDirectory() as name:
            root = Path(name)
            with self.assertRaises(demo.LocalError) as caught:
                demo.run([sys.executable, "-I", "-c", "import sys; sys.exit('private')"], root, "failed")
            self.assertEqual(str(caught.exception), "failed")
            with demo.child([sys.executable, "-I", "-c", "import time; time.sleep(10)"], root, demo.environment(root)) as p:
                demo.healthy([p])
            self.assertIsNotNone(p.poll())
            with self.assertRaises(demo.LocalError):
                demo.healthy([p])

    def test_manual_hedge_window_has_independent_mode(self):
        with tempfile.TemporaryDirectory() as folder, contextlib.ExitStack() as stack:
            root = Path(folder)
            for mode in [None, *demo.HEDGE_MODES]:
                with self.subTest(mode=mode), patch.object(demo, "child", return_value=contextlib.nullcontext("test")) as child:
                    self.assertEqual(demo.browser(root, stack, "node", False, hedge=mode), "test")
                    command, directory, env = child.call_args.args
                    self.assertEqual(command, ["node", demo.PROJECT / "scripts" / "local_demo_browser.mjs",
                                               "open-hedge" if mode else "open"])
                    self.assertEqual(directory, root)
                    self.assertEqual(env["LPMM_LOCAL_CERT"], str(root / "crt"))
                    self.assertFalse(child.call_args.kwargs)
            for site in ("platform", "ops"):
                with patch.object(demo, "child", return_value=contextlib.nullcontext("test")) as child:
                    self.assertEqual(demo.browser(root, stack, "node", False, site=site), "test")
                    self.assertEqual(child.call_args.args[0][-1], "open-" + site)
            with self.assertRaises(demo.LocalError):
                demo.browser(root, stack, "node", False, site="unknown")
            # No account file exists. The manual launcher must not load one.
            for check, mode in [(False, "unrecognised"), (True, "partial"), (True, "auto")]:
                with self.subTest(check=check, mode=mode), self.assertRaises(demo.LocalError):
                    demo.browser(root, stack, "node", check, hedge=mode)

    def test_browser_reports_only_known_stages_on_failure(self):
        with tempfile.TemporaryDirectory() as folder:
            for code, stage in [(25, "验证失败（持仓快照）"), (29, "验证失败（账本账户）"), (1, "验证失败")]:
                error = subprocess.CalledProcessError(code, ["private"], b"body", b"stderr")
                with patch.object(subprocess, "run", side_effect=error), self.assertRaises(demo.LocalError) as caught:
                    demo.run(["node"], Path(folder), "验证失败", failure_stages=demo.SMOKE_STAGES)
                self.assertEqual(str(caught.exception), stage)
            for failure in [OSError("private"), subprocess.TimeoutExpired(["private"], 1),
                            subprocess.CalledProcessError(25, ["private"])]:
                with patch.object(subprocess, "run", side_effect=failure), self.assertRaises(demo.LocalError) as caught:
                    demo.run(["node"], Path(folder), "验证失败")
                self.assertEqual(str(caught.exception), "验证失败")

    def test_browser_smoke_receives_only_required_synthetic_roles(self):
        roles = ("platform-reader", "dealer", "ops-reader")
        with tempfile.TemporaryDirectory() as folder, contextlib.ExitStack() as stack:
            root = Path(folder)
            accounts = {name: {"id": name} for name in [*roles, "operator", "customer"]}
            (root / "users.json").write_text(json.dumps(accounts), encoding="utf-8")
            with patch.object(demo, "login_body", side_effect=lambda account: account), patch.object(demo, "run") as call:
                call.return_value = b"2026-12-01T00:00:02.123Z"
                self.assertEqual(demo.browser(root, stack, "node", True), "2026-12-01T00:00:02.123Z")
            call.assert_called_once()
            self.assertEqual(call.call_args.args[0][-2:], ["open-hedge", "smoke"])
            self.assertIs(call.call_args.kwargs["failure_stages"], demo.SMOKE_STAGES)
            self.assertEqual(json.loads(call.call_args.kwargs["payload"]), {name: accounts[name] for name in roles})
            self.assertNotIn("users.json", str(call.call_args.args[0]))
            for bad in (b"", b"not-a-time", b"2026-12-01T00:00:02.123Z extra"):
                with patch.object(demo, "login_body", side_effect=lambda account: account), \
                        patch.object(demo, "run", return_value=bad), self.assertRaises(demo.LocalError):
                    demo.browser(root, stack, "node", True)

    def test_smoke_scope(self):
        for switches, scope in ((["--api-only"], "双 API（未验网页）"),
                                ([], "双站代理（未验浏览器交互）"),
                                (["--browser"], "双站代理及浏览器只读登录")):
            stdout = io.StringIO()
            with patch.object(demo.os, "umask"), patch.object(demo.signal, "signal"), patch.object(demo, "launch"), \
                    patch.object(sys, "argv", ["demo", "--smoke", *switches]), contextlib.redirect_stdout(stdout):
                demo.main()
            self.assertIn(scope, stdout.getvalue())

    def test_interrupted_smoke_is_incomplete(self):
        for args in (["--smoke"], ["--smoke", "--observe-cycle"], []):
            stdout = io.StringIO()
            with patch.object(demo, "STOP", False), patch.object(demo.os, "umask"), \
                    patch.object(demo.signal, "signal"), patch.object(demo, "launch", side_effect=demo.stop), \
                    patch.object(sys, "argv", ["demo", *args]), contextlib.redirect_stdout(stdout):
                if args:
                    with self.assertRaises(demo.LocalError):
                        demo.main()
                else:
                    demo.main()
                self.assertNotIn("验证通过", stdout.getvalue())

    def test_wrong_factor_cannot_pass(self):
        with tempfile.TemporaryDirectory() as name:
            root = Path(name)
            dummy = {"operator": {"username": "test", "password": "x", "totpSha256Base32": "AAAA"}}
            (root / "users.json").write_text(json.dumps(dummy))
            with patch.object(demo, "request", side_effect=[(403, {}, b""), (200, {}, b"")]):
                with self.assertRaisesRegex(demo.LocalError, "2FA"):
                    demo.smoke(root, True)


if __name__ == "__main__":
    unittest.main()
