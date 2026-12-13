"""X09 controlled replay. Check independent inventories, never collect or authorize."""
from bisect import bisect_right
from collections import Counter, defaultdict

from release_checks import PROFILES, canonical, digest, distinct, mapping
from venue_evidence import aliases, amount, asset, fields, integer, pair, require, rows, stamp, text

INPUTS = {
    "X09_REFERENCE": "ISOLATED_OPERATIONS",
    "X09_STATEMENT": "ISOLATED_STATEMENTS",
    "X09_RESTORED": "RECOVERED_LEDGER",
}
KEYS = {"ACCOUNT", "PAIR", "SESSION", "SESSION_PAIR"}
ORDER = "venue account pair session side clientOrder quantity limit"


def authority(c4, isolation, markets, fiat, live):
    """C4 names the test accounts. Neither C1 nor a production D1 is a substitute."""
    approved = fields(c4["recovery"], "scope isolation customers routes")
    require(approved["scope"] == "ISOLATED_TEST" and approved["isolation"] == isolation, "X09_ISOLATION")
    assets = aliases(c4["assets"])
    customers, routes, roles, external = {}, {}, {}, set()
    products = fiat.union(*markets.values())
    for owner, names, chart in (
            ("customers", "account ledger trading pairs sides", ("ledger", "trading")),
            ("routes", "venue account inventory trading expense pairs sides fees feeBasis orderScope fillScope",
             ("inventory", "trading", "expense"))):
        for spec in rows(approved[owner]):
            fields(spec, names)
            account = text(spec["account"])
            require(account not in live, "X09_LIVE_ACCOUNT")
            symbols = {symbol for symbol in rows(spec["pairs"]) if set(pair(symbol)) <= assets}
            require(len(symbols) == len(spec["pairs"]) and aliases(spec["sides"]) <= {"BUY", "SELL"},
                    "X09_PRODUCTS")
            for role in chart:
                key = text(spec[role])
                require((role in {"trading", "expense"} or key not in roles)
                        and roles.setdefault(key, role) == role, "X09_LEDGER_ALIAS")
            if owner == "customers":
                require(account not in customers and symbols <= products, "X09_CUSTOMER_SCOPE")
                customers[account] = spec
                continue
            venue = text(spec["venue"])
            require((venue, account) not in routes and symbols <= markets.get(venue, set())
                    and aliases(spec["fees"], 0) <= assets and spec["feeBasis"] in {"QUOTE", "RECEIVED"},
                    "X09_ROUTE_SCOPE")
            require({spec["orderScope"], spec["fillScope"]} <= KEYS, "X09_KEY_SCOPE")
            routes[venue, account] = spec
            external.add(spec["inventory"])
    return customers, routes, set(roles), external, assets


def snapshot(values, accounts, assets):
    result = {}
    for account, balances in mapping(values, accounts, "X09_ACCOUNTS").items():
        for unit, value in mapping(balances, assets, "X09_ASSETS").items():
            result[account, unit] = amount(value, unit, signed=True)
    return result


def posting(symbol, debit, credit, quantity, gross):
    base, quote = pair(symbol)
    return [(debit, base, "D", quantity), (credit, base, "C", quantity),
            (credit, quote, "D", gross), (debit, quote, "C", gross)]


def trade_key(data):
    fields(data, "account clientOrder pair side quantity gross committed")
    base, quote = pair(data["pair"])
    return (text(data["account"]), text(data["clientOrder"]), data["pair"], data["side"],
            stamp(data["committed"]), amount(data["quantity"], base, positive=True),
            amount(data["gross"], quote, positive=True))


def customer_trades(commits, before, after, customers, seen, cut):
    required = {}
    mapping(before, set(commits), "X09_CUSTOMER_INVENTORY")
    mapping(after, set(commits), "X09_RESTORED_CUSTOMERS")
    for key, data in before.items():
        trade = trade_key(data)
        account, intent, symbol, side, committed, quantity, gross = trade
        spec = customers.get(account)
        require(spec and symbol in spec["pairs"] and side in spec["sides"], "X09_CUSTOMER")
        distinct(seen, ("CUSTOMER", account, intent), "X09_DUPLICATE_INTENT")
        require(committed == stamp(commits[key]["committed"]) <= cut, "X09_COMMIT_TIME")
        require(trade == trade_key(after[key]), "X09_TRADE_CHANGED")
        desk, client = spec["trading"], spec["ledger"]
        debit, credit = (desk, client) if side == "BUY" else (client, desk)
        lines = posting(symbol, debit, credit, quantity, gross)
        # The customer journal and the accepted trade share one commit.
        required["CLIENT_TRADE", key, None] = (committed, committed, lines)
    return required


def order_key(row):
    return (text(row["venue"]), text(row["account"]), row["pair"], row["session"], row["side"],
            text(row["clientOrder"]), amount(row["quantity"], pair(row["pair"])[0], positive=True),
            amount(row["limit"], positive=True))


def execution(row):
    """Normalize observations from independent sources. Ignore page order, not multiplicity."""
    fields(row, ORDER + " order status filled fills decline")
    base, quote = pair(row["pair"])
    fills = []
    for fill in rows(row["fills"], 0):
        fields(fill, "fill at quantity price gross feeAsset fee")
        # The managed adapter erases the denomination when the charge is zero.
        currency = asset(fill["feeAsset"]) if fill["feeAsset"] != "" else ""
        fee = amount(fill["fee"], currency)
        fills.append((text(fill["fill"]), stamp(fill["at"]), amount(fill["quantity"], base, positive=True),
                      amount(fill["price"], positive=True), amount(fill["gross"], quote, positive=True),
                      currency if fee else "", fee))
    return order_key(row), row["order"], row["status"], amount(row["filled"], base), sorted(fills), row["decline"]


def match_order(key, write, statement, recovered, routes, cut, end, seen, traces, required):
    fields(statement, "execution confirmed")
    fields(recovered, "execution verified task released held")
    order = execution(statement["execution"])
    require(order == execution(recovered["execution"]), "X09_EXECUTION_CHANGED")
    identity, remote, status, filled, fills, decline = order
    venue, account, symbol, session, side, client_id, quantity, limit = identity
    route = routes.get((venue, account))
    require(route and symbol in route["pairs"] and side in route["sides"], "X09_ROUTE")
    scopes = route["orderScope"], route["fillScope"]
    require((session is not None) == any("SESSION" in scope for scope in scopes), "X09_SESSION")
    if session is not None:
        text(session)
    require(order_key(write) == identity and text(write["task"]) == recovered["task"], "X09_WRITE_CHANGED")
    distinct(seen, ("TASK", write["task"]), "X09_REPEAT_TASK")
    distinct(seen, ("REQUEST", venue, account, client_id), "X09_REPEAT_SEND")

    def register(kind, scope, value):
        scoped = (kind, venue, account, symbol if "PAIR" in scope else None,
                  session if "SESSION" in scope else None, text(value))
        distinct(seen, scoped, "X09_DUPLICATE_" + kind)

    if remote is not None or status != "REJECTED":
        register("ORDER", scopes[0], remote)
    written, confirmed, verified = stamp(write["written"]), stamp(statement["confirmed"]), stamp(recovered["verified"])
    require(written <= confirmed <= cut and written <= verified <= end, "X09_ORDER_CLOCK")
    require((status == "FILLED" and filled == quantity)
            or (status == "CANCELED" and filled < quantity)
            or (status == "REJECTED" and filled == 0), "X09_UNRESOLVED_ORDER")
    if status == "REJECTED":
        require(decline is not None, "X09_REFUSAL")
        fields(decline, "reason trace")
        code = text(decline["reason"])
        proof = distinct(traces, digest(decline["trace"]), "DUPLICATE_TRACE")
        # Match venue.Evidence.Proof's direct-refusal contract. A lookup miss,
        # timeout or repeated ID can never stand in for a rejected submission.
        require(proof != "0" * 64 and code in {"INSUFFICIENT_FUNDS", "MIN_NOTIONAL"},
                "X09_REFUSAL")
    else:
        require(decline is None, "X09_REFUSAL")
    base, quote = pair(symbol)
    fee_unit = base if route["feeBasis"] == "RECEIVED" and side == "BUY" else quote
    require(sum(f[2] for f in fills) == filled, "X09_FILL_INVENTORY")
    require(amount(recovered["released"], base) == quantity - filled
            and amount(recovered["held"], base) == 0, "X09_RESERVATION")
    inventory, desk = route["inventory"], route["trading"]
    debit, credit = (inventory, desk) if side == "BUY" else (desk, inventory)
    for fill, executed, qty, price, gross, fee_asset, fee in fills:
        register("FILL", scopes[1], fill)
        require(written <= executed <= min(confirmed, verified), "X09_FILL_CLOCK")
        require(price <= limit if side == "BUY" else price >= limit, "X09_LIMIT")
        require(qty * price == gross and (not fee or fee_asset == fee_unit and fee_asset in route["fees"]),
                "X09_FILL_AMOUNT")
        lines = posting(symbol, debit, credit, qty, gross)
        if fee:
            if route["feeBasis"] == "RECEIVED":
                require(fee < (qty if side == "BUY" else gross), "X09_NET_RECEIPT")
            lines.extend([(route["expense"], fee_asset, "D", fee), (inventory, fee_asset, "C", fee)])
        required["VENUE_FILL", key, fill] = (executed, verified, lines)
    return written


def stop_controls(plan, events, controls, sent, cut, traces):
    """Check the last actual write per sender. Only an evidenced resume ends a stop."""
    versions = set()
    windows = []
    clocks = {node: sorted(writes.values()) for node, writes in sent.items()}
    stops = {key for key, event in plan.items() if event["kind"] == "STOP"}
    for key, control in mapping(controls, stops, "X09_STOP_INVENTORY").items():
        fields(control, "start revision senders resume")
        version = distinct(versions, integer(control["revision"], 1), "X09_CONTROL_VERSION")
        start, latest = stamp(control["start"]), cut
        require(start == stamp(plan[key]["start"]), "X09_STOP_START")
        reports = mapping(control["senders"], set(events[key]), "X09_STOP_SENDERS")
        restart = None
        if control["resume"] is not None:
            release = fields(control["resume"], "at revision trace")
            restart = stamp(release["at"])
            resumed = distinct(versions, integer(release["revision"], version + 1), "X09_CONTROL_VERSION")
            windows.append((resumed, restart, restart))
            distinct(traces, digest(release["trace"]), "DUPLICATE_TRACE")
        for node, report in reports.items():
            fields(report, "revision acknowledged lastWrite")
            ack = stamp(report["acknowledged"])
            require(integer(report["revision"]) == version and ack == stamp(events[key][node]["end"])
                    and ack <= cut, "X09_STOP_ACK")
            latest = min(latest, ack)
            timeline = clocks.get(node, [])
            n = bisect_right(timeline, ack)
            last = report["lastWrite"]
            require((not n and last is None) or (n and sent[node].get(last) == timeline[n-1]), "X09_LAST_WRITE")
            require((restart is None and n == len(timeline)) or
                    (restart is not None and ack <= restart <= cut
                     and (n == len(timeline) or restart <= timeline[n])), "X09_SEND_AFTER_STOP")
        windows.append((version, start, latest))
    # The serialized change must fit between request and first acknowledgement.
    # Overlapping requests can commit in either order, including the same µs.
    earliest = None
    for _, start, latest in sorted(windows):
        earliest = start if earliest is None else max(earliest, start)
        require(earliest <= latest, "X09_CONTROL_VERSION")


def orders(manifest, run, before, statement, after, routes, cut, end, seen, traces, required):
    plan = manifest["events"]
    linked = defaultdict(list)
    for commit in manifest["commits"].values():
        for key in commit["triggers"]:
            linked[key].append(stamp(commit["committed"]))
    writes = mapping(before["writes"], set(linked), "X09_SEND_INVENTORY")
    observed = mapping(statement["orders"], set(writes), "X09_STATEMENT_ORDERS")
    restored = mapping(after["orders"], set(writes), "X09_RESTORED_ORDERS")
    sent = defaultdict(dict)
    begin, until = stamp(run["window"]["from"]), stamp(run["window"]["until"])
    counts = Counter()
    for key, write in writes.items():
        fields(write, ORDER + " task created reserved claimed sender written")
        sender = plan[key]["sender"]
        written = match_order(key, write, observed[key], restored[key], routes, cut, end, seen, traces, required)
        require(write["sender"] == sender and written == stamp(run["events"][key][sender]["end"]), "X09_WRITE_CLOCK")
        created, reserved, claimed = (stamp(write[k]) for k in ("created", "reserved", "claimed"))
        require(min(linked[key]) <= created <= reserved <= claimed <= written
                and max(linked[key]) <= claimed, "X09_TASK_CLOCK")
        sent[sender][key] = written
        if begin <= stamp(plan[key]["start"]) < until:
            counts[write["venue"], plan[key]["kind"]] += 1
    stop_controls(plan, run["events"], before["stops"], sent, cut, traces)
    return counts


def journals(actual, expected, seen):
    movements = Counter()
    for receipt in rows(actual, 0):
        fields(receipt, "journal kind event fill committed lines")
        distinct(seen, ("JOURNAL", text(receipt["journal"])), "X09_DUPLICATE_JOURNAL")
        fact = receipt["kind"], receipt["event"], receipt["fill"]
        require(fact in expected, "X09_UNEXPECTED_JOURNAL")
        earliest, latest, lines = expected.pop(fact)
        require(earliest <= stamp(receipt["committed"]) <= latest, "X09_JOURNAL_TIME")
        actual_lines = []
        for line in rows(receipt["lines"]):
            fields(line, "account asset side amount")
            unit = asset(line["asset"])
            value = amount(line["amount"], unit, positive=True)
            account, side = text(line["account"]), line["side"]
            actual_lines.append((account, unit, side, value))
            movements[account, unit] += value if side == "D" else -value
        require(Counter(actual_lines) == Counter(lines), "X09_JOURNAL_LINES")
    require(not expected, "X09_MISSING_JOURNAL")
    return movements


def balances(totals, opening, closing, statement, accounts, external, assets, movements):
    """Signed account balances are debit-positive. An unused asset may be zero."""
    initial = snapshot(opening, accounts, assets)
    final = snapshot(closing, accounts, assets)
    for key in initial:
        require(initial[key] + movements[key] == final[key], "X09_LEDGER_BALANCE")
    for name, book in (("opening", initial), ("closing", final)):
        for key, value in snapshot(statement[name], external, assets).items():
            require(value == book[key], "X09_STATEMENT_BALANCE")
    for unit, row in totals.items():
        values = [final[k, unit] for k in accounts]
        require(amount(row["debit"], unit) == sum(v for v in values if v > 0)
                and amount(row["credit"], unit) == -sum(v for v in values if v < 0), "X09_TRIAL_BALANCE")


def reconcile(pack, inventory, times, markets, live, traces):
    """Called after load() has checked all trigger, commit and endpoint inventories."""
    c4 = inventory["C4"]["body"]
    manifests = inventory["TRIGGERS"]["body"]["profiles"]
    timing = inventory["TIMING"]["body"]
    a2 = inventory["A2"]["body"]
    fiat = {item["pair"] for item in a2["fiat"]}
    third = a2["third"] if pack["phase"] == "T66" or pack["batch"] == "SAME" else None
    customers, routes, accounts, external, assets = authority(c4, timing["isolation"], markets, fiat, live)
    for name in INPUTS:
        data = inventory[name]["body"]
        require(data["isolation"] == timing["isolation"], "X09_ISOLATION")
        mapping(data["profiles"], PROFILES, "X09_PROFILES")
    result, seen = {}, set()
    for profile, run in timing["profiles"].items():
        before, statement, after = (inventory[name]["body"]["profiles"][profile] for name in INPUTS)
        fields(before, "run cut trace trades writes stops opening")
        fields(statement, "run cut trace orders opening closing")
        fields(after, "run cut trace trades orders journals closing autoAdjusted")
        batch = canonical([pack["entity"], pack["candidate"], pack["batch"], pack["scope"],
                           timing["isolation"], profile, run["window"]])
        cut, end = stamp(before["cut"]), stamp(run["recovered"])
        require(stamp(run["window"]["until"]) <= cut <= end <= times["X09_RESTORED"], "X09_RECOVERY_TIME")
        require(cut <= times["TRIGGERS"], "X09_ROSTER_CUTOFF")
        for name, witness in zip(INPUTS, (before, statement, after)):
            distinct(traces, digest(witness["trace"]), "DUPLICATE_TRACE")
            require(witness["run"] == batch, "X09_BATCH")
            require(stamp(witness["cut"]) == cut <= times[name], "X09_CUT")
        require(after["autoAdjusted"] is False, "X09_ADJUSTMENT")
        manifest = manifests[profile]
        expected = customer_trades(manifest["commits"], before["trades"], after["trades"], customers, seen, cut)
        counts = orders(manifest, run, before, statement, after, routes, cut, end, seen, traces, expected)
        if third is not None:
            # load() already binds D3 to C4 and requires IMMEDIATE and
            # DUE across the suite. A STOP-only profile needs no order.
            coverage = c4["targets"][profile]["coverage"]
            require(all(counts[third, kind] >= minimum for kind, minimum in coverage.items()
                        if kind != "STOP"), "X09_THIRD_WRITES")
        movements = journals(after["journals"], expected, seen)
        balances(run["balances"], before["opening"], after["closing"], statement,
                 accounts, external, assets, movements)
        result[profile] = dict(trades=len(after["trades"]), orders=len(after["orders"]),
                               fills=sum(len(o["execution"]["fills"]) for o in after["orders"].values()),
                               journals=len(after["journals"]))
    return result
