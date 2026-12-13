"""Synthetic isolated accounts and raw entries. No collection or external signature."""
from copy import deepcopy
from decimal import Decimal

from release_checks import canonical as sha


def found(p, key):
    return next(row for row in p["records"] if row["id"] == key)


def rebuild_closing(run, original, statement, recovered, inventories=("venue",)):
    closing = deepcopy(original["opening"])
    for journal in recovered["journals"]:
        for line in journal["lines"]:
            account, unit = line["account"], line["asset"]
            value = Decimal(line["amount"]) * (1 if line["side"] == "D" else -1)
            closing[account][unit] = str(Decimal(closing[account][unit]) + value)
    recovered["closing"] = closing
    statement["opening"] = {k: deepcopy(original["opening"][k]) for k in inventories}
    statement["closing"] = {k: deepcopy(closing[k]) for k in inventories}
    run["balances"] = {}
    for unit in closing["desk"]:
        values = [Decimal(row[unit]) for row in closing.values()]
        run["balances"][unit] = dict(debit=str(sum(v for v in values if v > 0)),
                                     credit=str(-sum(v for v in values if v < 0)))


def journal(event, fill, at, lines):
    return dict(journal="receipt-" + (event if fill is None else fill), committed=at,
                kind="CLIENT_TRADE" if fill is None else "VENUE_FILL", event=event, fill=fill,
                lines=[dict(account=k, asset=c, side=s, amount=v) for k, c, s, v in lines])


def materialize(p, zero=False):
    """Manufacture a complete new test batch when a positive case changes the workload."""
    c4 = found(p, "C4")["body"]
    timing, manifest = found(p, "TIMING"), found(p, "TRIGGERS")["body"]
    units = ["BTC", "USDT", "USD"]
    venue = found(p, "A2")["body"]["third"] if "T66" in p["venues"] else "BINANCE"
    label = timing["body"]["isolation"]
    c4.update(assets=units, recovery=dict(scope="ISOLATED_TEST", isolation=label,
        customers=[dict(account="test-customer", ledger="client", trading="desk",
                        pairs=["BTC/USDT"], sides=["BUY", "SELL"])],
        routes=[dict(venue=venue, account="test-venue", inventory="venue", trading="desk", expense="expense",
                     pairs=["BTC/USDT"], sides=["BUY", "SELL"], fees=["USDT", "BTC"], feeBasis="QUOTE",
                     orderScope="ACCOUNT", fillScope="PAIR")]))
    original, external, restored = {}, {}, {}
    sources = {"X09_REFERENCE": ("ISOLATED_OPERATIONS", original),
               "X09_STATEMENT": ("ISOLATED_STATEMENTS", external),
               "X09_RESTORED": ("RECOVERED_LEDGER", restored)}
    p["records"][:] = [rec for rec in p["records"] if rec["id"] not in sources]
    for name, (origin, profiles) in sources.items():
        p["records"].append(dict(id=name, source=origin, actor="builder", reviewer="auditor",
                                 reference="approved-"+name, sha256=sha("report-"+name), at=timing["at"],
                                 body=dict(isolation=label, profiles=profiles)))
    for mode, actual in timing["body"]["profiles"].items():
        day = actual["recovered"][:10]
        executed, confirmed, close = day+"T12:00:01Z", day+"T12:00:02Z", day+"T12:59:00Z"
        bound = sha([p["entity"], p["candidate"], p["batch"], p["scope"], label, mode, actual["window"]])
        start = {k: dict.fromkeys(units, "0") for k in ("client", "desk", "venue", "expense")}
        if not zero:
            start["venue"].update(BTC="2", USDT="100")
            start["desk"].update(BTC="-2", USDT="-100")
        ref = original[mode] = dict(run=bound, cut=close, trace=sha("reference-"+mode), opening=start,
                                    trades={}, writes={}, stops={})
        remote = external[mode] = dict(run=bound, cut=close, trace=sha("external-"+mode), orders={})
        ledger = restored[mode] = dict(run=bound, cut=close, trace=sha("recovered-"+mode), orders={},
                                       journals=[], autoAdjusted=False)
        plan = manifest["profiles"][mode]
        for ident, commit in plan["commits"].items():
            sell = zero and ident.startswith("no-send-")
            quantity, gross = ("2", "20") if sell else ("1", "10")
            ref["trades"][ident] = dict(account="test-customer", clientOrder="c-"+ident, pair="BTC/USDT",
                                        side="SELL" if sell else "BUY", quantity=quantity, gross=gross,
                                        committed=commit["committed"])
            d, c = ("client", "desk") if sell else ("desk", "client")
            ledger["journals"].append(journal(ident, None, commit["committed"], [
                (d, "BTC", "D", quantity), (c, "BTC", "C", quantity),
                (c, "USDT", "D", gross), (d, "USDT", "C", gross)]))
        ledger["trades"] = deepcopy(ref["trades"])
        for key, event in plan["events"].items():
            if event["kind"] == "STOP":
                continue
            buy, node = event["kind"] == "IMMEDIATE", event["sender"]
            common = dict(venue=venue, account="test-venue", pair="BTC/USDT", session=None, side="BUY" if buy else "SELL",
                          clientOrder="o-"+key, limit="10", quantity="1" if buy else "2")
            task = "t-"+key
            ref["writes"][key] = dict(**common, task=task, created=event["start"], reserved=event["start"],
                                      claimed=event["start"], sender=node, written=actual["events"][key][node]["end"])
            fills = []
            for i, (qty, cash) in enumerate([("0.4", "4"), ("0.6", "6")] if buy else [("1", "10")]):
                fid = key+"-f"+str(i)
                fee = "1" if buy and i == 0 and not zero else "0"
                fills.append(dict(fill=fid, at=executed, quantity=qty, price="10", gross=cash, fee=fee,
                                  feeAsset="USDT"))
                d, c = ("venue", "desk") if buy else ("desk", "venue")
                lines = [(d, "BTC", "D", qty), (c, "BTC", "C", qty),
                         (c, "USDT", "D", cash), (d, "USDT", "C", cash)]
                if fee == "1":
                    lines += [("expense", "USDT", "D", "1"), ("venue", "USDT", "C", "1")]
                ledger["journals"].append(journal(key, fid, executed, lines))
            order = dict(**common, order="remote-"+key, decline=None, status="FILLED" if buy else "CANCELED",
                         filled="1", fills=fills)
            remote["orders"][key] = dict(execution=order, confirmed=confirmed)
            ledger["orders"][key] = dict(execution=deepcopy(order), verified=confirmed, task=task,
                                         held="0", released="0" if buy else "1")
        for key, event in plan["events"].items():
            if event["kind"] == "STOP":
                revision = len(ref["stops"])+1
                control = ref["stops"][key] = dict(start=event["start"], revision=revision, senders={}, resume=None)
                for node, sample in actual["events"][key].items():
                    sent = [k for k, w in ref["writes"].items() if w["sender"] == node]
                    control["senders"][node] = dict(revision=revision, acknowledged=sample["end"],
                                                   lastWrite=sent[-1] if sent else None)
        rebuild_closing(actual, ref, remote, ledger)
