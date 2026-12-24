"""T44 manual staircase. No user installation or external exchange connections."""
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
from decimal import Decimal
from http.client import HTTPException
import argparse
import json
import math
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
from threading import Barrier, Event
import time

from local_demo import LocalError, require
from stream_probe import PORTS, local, login, svc


def levels(raw):
    result = tuple(int(v) for v in raw.split(","))
    if not result or sorted(set(result)) != list(result) or min(result) < 2 or max(result) > 60 or sum(result) > 120:
        raise argparse.ArgumentTypeError("梯度须严格递增，单档 2～60、累计不超过 120")
    return result


def report(label, size, samples):
    values = sorted((end - begin + 999) // 1000 for begin, end, _, _ in samples)
    peak = current = 0
    for _, change in sorted(moment for start, end, _, _ in samples for moment in ((start, 1), (end, -1))):
        current += change
        peak = max(peak, current)
    elapsed = max(s[1] for s in samples) - min(s[0] for s in samples)
    status = Counter(s[2] for s in samples)
    require(len(values) == size and current == 0 and min(values) > 0 and (peak >= 2 or size == 1), "未形成同步负载")
    if label == "order" or (size == 50 and label in {"quote", "lookup", "replay"}):
        require(peak == size, "成交峰值未达到指定并发数" if label == "order" else f"{label} 峰值未达到指定并发数")
    data = dict(group=label, size=size, peak=peak, duration_us=(elapsed+999)//1000,
                requests_per_sec_x1000=size*10**12//elapsed, status=dict(status))
    for q in (50, 95, 99, 100):
        data[f"p{q}_us"] = values[math.ceil(size*q/100)-1]
    print(json.dumps(data, sort_keys=True), flush=True)
    return status


def burst(pool, root, group, accounts, path, bodies=None, *, ports=PORTS, latency=None):
    host = f"platform.localhost:{ports[0]}"
    count = len(accounts)
    barrier = Barrier(count, timeout=30)

    def send(i):
        barrier.wait()
        start = time.monotonic_ns()
        try:
            status, _, payload = local.request(root, ports[1], host, "/v1/" + path,
                                              bodies[i] if bodies else None, accounts[i])
            end = time.monotonic_ns()
            return start, end, status, json.loads(payload)
        except (HTTPException, OSError, ValueError):
            return start, time.monotonic_ns(), 0, {}

    samples = list(pool.map(send, range(count)))
    allowed = {200, 201} if path == "orders" else {200}
    # Preserve original-key recovery even if the failed requests never
    # overlapped. A second disconnect cannot suppress other lookups.
    if group == "order":
        unknown = [i for i, (_, _, code, _) in enumerate(samples) if code not in allowed]
        if unknown:
            found = 0
            for i in unknown:
                try:
                    reply, _, _ = local.request(root, ports[1], host,
                                                 "/v1/orders/by-client-id/" + bodies[i]["clientOrderId"],
                                                 headers=accounts[i])
                except (HTTPException, OSError, ValueError):
                    continue
                found += reply == 200
            print(json.dumps({"unknown_orders": len(unknown), "unknown_orders_found": found}), flush=True)
    status = report(group, count, samples)
    if group == "overload":
        require(status[429] > 0 and status[200] > 0 and set(status) == {200, 429}
                and all(r["code"] == "RATE_LIMITED" for _, _, s, r in samples if s == 429),
                "未确认交易员只读行情限流")
    elif set(status) - allowed:
        raise LocalError(f"{group} 出现异常响应，保留本轮失败")
    if latency is not None:
        latency[group].extend((end-start+999)//1000 for start, end, _, _ in samples)
    return [r for _, _, _, r in samples]


def lock_samples(root, stop):
    # Only aggregate counts leave PostgreSQL. No statements, users or IDs.
    sql = b"""SELECT count(*), count(*) FILTER (WHERE wait_event_type='Lock'),
        count(*) FILTER (WHERE wait_event_type='Lock' AND query LIKE '-- name: LockRiskBook %'),
        count(*) FILTER (WHERE wait_event_type='Lock' AND query LIKE '-- name: LockRiskPosition %'),
        count(*) FILTER (WHERE wait_event_type='Lock' AND query LIKE '-- name: LockTradingStock %'),
        count(*) FILTER (WHERE wait_event_type='Lock' AND query LIKE '-- name: LockBudget %')
      FROM pg_stat_activity WHERE usename='lpmm_app' AND state='active';"""
    command = svc.sql_command(root, "lpmm_test")
    samples = []
    while True:
        line = local.run(command, root, "主库并发采样失败", payload=sql)
        samples.append(tuple(int(v) for v in line.strip().split(b"|")))
        if stop.wait(.025):
            return samples


def sample_orders(root, pool, auth, orders, ports, latency=None):
    stop = Event()
    with ThreadPoolExecutor(max_workers=1) as observer:
        watch = observer.submit(lock_samples, root, stop)
        try:
            result = burst(pool, root, "order", auth, "orders", orders, ports=ports, latency=latency)
        finally:
            stop.set()
            snapshots = watch.result()
            meta = dict(size=len(auth), samples=len(snapshots))
            for key, values in zip(("active", "waiting", "risk_book", "position", "stock", "budget"),
                                   zip(*snapshots), strict=True):
                meta[key] = max(values)
            print(json.dumps({"pg_peak": meta}, sort_keys=True), flush=True)
    return result


# Fixed synthetic sizes and exact counter amounts. Do not accept caller SQL.
NOTIONAL = {"0.01": "700.7", "0.001": "70.07"}


def trade(root, pool, auth, wave, ports, *, quantity="0.01", latency=None):
    amount = NOTIONAL[quantity]
    n = len(auth)
    query = {"pair": "BTC/USDT", "side": "BUY", "quantity": quantity}
    quotes = burst(pool, root, "quote", auth, "quotes", [query]*n, ports=ports, latency=latency)
    require(len({q["quoteId"] for q in quotes}) == n and all(q["levels"][0]["price"] == "70070"
            and q["pair"] == query["pair"] and q["side"] == "BUY" for q in quotes), "报价不符")
    reference = f"stairs-{wave}"
    orders = [dict(clientOrderId=reference, quoteId=q["quoteId"], quantity=quantity, seenPrice="70070") for q in quotes]
    receipts = sample_orders(root, pool, auth, orders, ports, latency)
    for q, item in zip(quotes, receipts):
        require(item["clientOrderId"] == reference and item["quoteId"] == q["quoteId"]
                and item["amount"] == amount and item["price"] == "70070"
                and all(item[k] == v for k, v in query.items())
                and local.trading_time(q["serverTime"]) <= local.trading_time(item["filledAt"])
                <= local.trading_time(q["expiresAt"]), "跨商户回执或时效不符")
    replay = burst(pool, root, "replay", auth, "orders", orders, ports=ports, latency=latency)
    original = burst(pool, root, "lookup", auth, "orders/by-client-id/" + reference, ports=ports, latency=latency)
    require(receipts == replay == original, "重放或原号回执变化")
    return receipts


# One primary snapshot after the timed bursts. The database is freshly seeded
# with two opening journals. No settlement or external order is expected.
_BOOKS = b"""
WITH booked AS MATERIALIZED (
    SELECT t.institution_id, t.client_order_id, t.quote_id, t.id, r.fill_id, o.journal_id,
           o.receive_account AS client, b.business_day
    FROM customer_trades t
    JOIN order_intents i USING (entity_id, institution_id, client_order_id)
    JOIN order_receipts r ON r.intent_id=i.id AND r.trade_id=t.id AND r.quote_id=t.quote_id
    JOIN quote_usage q ON q.quote_id=t.quote_id AND q.used=t.quantity AND q.revision=r.revision
    JOIN obligations o ON o.trade_id=t.id AND o.institution_id=t.institution_id AND o.client_order_id=t.client_order_id
    JOIN budget_claims c ON c.id=o.decision_id AND c.institution_id=t.institution_id AND c.client_order_id=t.client_order_id
    JOIN budget_decisions b ON b.id=c.id AND b.hold_id=o.hold_id
    JOIN capacity_holds h ON h.id=b.hold_id AND h.institution_id=t.institution_id
    JOIN position_events p ON p.customer_trade_id=t.id AND p.hold_id=h.id AND p.journal_id=o.journal_id
    JOIN journals j ON j.id=o.journal_id AND j.reference=t.id::text
    JOIN risk_events f ON f.id=r.fill_id AND f.reference=t.id::text AND f.confirmed_us=r.filled_us
    JOIN risk_legs l ON l.event_id=f.id
    WHERE t.entity_id='issuer' AND t.pair='BTC/USDT' AND t.side='BUY' AND t.quantity=%(quantity)s AND t.price=70070
      AND i.subject_id=t.institution_id AND i.channel='CUSTOMER' AND r.pair=t.pair AND q.revision=2
      AND o.receive_account=o.pay_account AND o.receive_currency='USDT' AND o.receivable=%(amount)s
      AND o.pay_currency='BTC' AND o.payable=%(quantity)s AND p.asset='BTC' AND p.delta=-%(quantity)s
      AND b.asset='BTC' AND b.signed_quantity=%(quantity)s AND b.notional=%(held)s
      AND b.business_day=(b.valued_at AT TIME ZONE 'Asia/Hong_Kong')::date
      AND h.currency='USD' AND h.amount=%(held)s AND h.reference='admission:'||c.id::text
      AND j.event_kind='CLIENT_TRADE' AND j.purpose='exchange' AND j.line_count=4
      AND f.kind='CLIENT' AND l.instrument=t.pair AND l.quantity=-%(quantity)s AND l.price=t.price AND l.counter_value=%(amount)s
)
SELECT json_build_object(
    'orders', (SELECT json_agg(json_build_array(institution_id,client_order_id,quote_id,'O'||id,'F'||fill_id)) FROM booked),
    'counts', json_build_array((SELECT count(*) FROM customer_trades), (SELECT count(*) FROM order_receipts),
        (SELECT count(*) FROM obligations), (SELECT count(*) FROM budget_decisions), (SELECT count(*) FROM capacity_holds),
        (SELECT count(*) FROM risk_events), (SELECT count(*) FROM risk_legs)),
    'journals', (SELECT count(*) FROM journals), 'entries', (SELECT count(*) FROM entries),
    'settled', (SELECT count(*) FROM settlement_actions), 'sent', (SELECT count(*) FROM venue_orders),
    'lines', (SELECT count(*) FROM booked b JOIN entries e USING(journal_id)
        JOIN ledger_accounts a USING(entity_id,account_key,currency)
        WHERE (e.account_key=b.client AND a.category='CLIENT' AND a.owner_key=b.institution_id AND a.subaccount='SETTLEMENT'
            AND (e.line_no,e.side,e.currency,e.amount) IN ((1,'D','USDT',%(amount)s),(4,'C','BTC',%(quantity)s)))
           OR (e.account_key='desk' AND a.category='TRADING' AND a.owner_key='issuer'
            AND (e.line_no,e.side,e.currency,e.amount) IN ((2,'C','USDT',%(amount)s),(3,'D','BTC',%(quantity)s)))),
    'balances', (SELECT count(*) FROM ledger_accounts a LEFT JOIN (
        SELECT entity_id,account_key,currency,sum(CASE side WHEN 'D' THEN amount ELSE -amount END) AS expected
        FROM entries GROUP BY entity_id,account_key,currency
    ) e USING(entity_id,account_key,currency) WHERE a.balance<>coalesce(e.expected,0)),
    'usage', (SELECT json_agg(json_build_array(u.institution_id,u.currency,u.used,d.net_qty))
        FROM capacity_usage u JOIN budget_heads d USING(entity_id,institution_id)
        WHERE d.asset='BTC' AND (u.used<>0 OR d.net_qty<>0)),
    'days', (SELECT count(*) FROM daily_limits d FULL JOIN
        (SELECT business_day, count(*)*%(held)s AS expected FROM booked GROUP BY business_day) b USING(business_day)
        WHERE d.entity_id IS DISTINCT FROM 'issuer' OR d.consumed IS DISTINCT FROM b.expected),
    'net', (SELECT trim_scale(net)::text FROM positions WHERE instrument='BTC/USDT'));
"""


def book_query(quantity):
    amount = NOTIONAL[quantity]
    return _BOOKS % {b"quantity": quantity.encode("ascii"), b"amount": amount.encode("ascii"),
                     b"held": local.held(amount).encode("ascii")}


BOOKS = book_query("0.01")


def verify_books(names, steps, receipts, books):
    require(all(0 < size <= len(names) for size in steps), "梯度超过商户数")
    verify_batches([names[:size] for size in steps], receipts, books, "0.01")


def verify_batches(batches, receipts, books, quantity):
    keys = [(name, f"stairs-{wave}") for wave, group in enumerate(batches) for name in group]
    count = len(keys)
    require(count > 0 and len(receipts) == count and len(set(keys)) == count, "波次或回执数量错误")
    expected = [[name, ref, r["quoteId"], r["orderId"], r["fillId"]]
                for (name, ref), r in zip(keys, receipts, strict=True)]
    require(sorted(books["orders"] or []) == sorted(expected), "商户、原号、回执或关联事实不符")
    require(books["counts"] == [count]*7 and books["journals"] == count+2 and books["entries"] == count*4+4,
            "主库缺失、重复或额外记账")
    require(books["settled"] == books["sent"] == 0, "出现意外交收或外部委托")
    require(books["lines"] == count*4 and books["balances"] == 0, "逐笔借贷账户、币种、金额或余额不符")
    trades = Counter(name for name, _ in keys)
    usage = [[name, "USD", Decimal(local.held(NOTIONAL[quantity]))*n, Decimal(quantity)*n] for name, n in trades.items()]
    require(sorted(books["usage"] or []) == sorted(usage) and books["days"] == 0, "商户占用、方向或全局日限不符")
    require(books["net"] is not None and Decimal(books["net"]) == -Decimal(quantity)*count, "主库头寸错误")


def sign_in(sites, names):
    # Per-installation limits still apply. No measured request runs during
    # provisioning, and the two arms never run a timed burst simultaneously.
    sessions = [(login(root, "dealer", ports=ports), []) for root, ports in sites]
    for i, name in enumerate(names):
        if i and i % 18 == 0:
            time.sleep(60 - time.time() % 60 + 0.25)
        for (root, ports), (_, accounts) in zip(sites, sessions, strict=True):
            accounts.append(login(root, "customer", name, ports=ports))
    return sessions


def exercise(site, session, names, steps, readers):
    root, ports = site
    dealer, accounts = session
    receipts = []
    with ThreadPoolExecutor(max_workers=max(readers, max(steps))) as pool:
        for wave, n in enumerate(steps):
            receipts.extend(trade(root, pool, accounts[:n], wave, ports))
        # Only a read-only request is sent beyond the per-user budget.
        burst(pool, root, "overload", [dealer]*readers, "trader/depth", ports=ports)
        time.sleep(1.1)
        book, = burst(pool, root, "recovered", [dealer], "trader/depth", ports=ports)
        require(book.get("source") == local.FIXTURE_ORIGIN and book["observedAt"] <= book["serverTime"] < book["expiresAt"]
                and 0 < Decimal(book["bids"][0]["price"]) < Decimal(book["asks"][0]["price"]), "行情未恢复")
    count = sum(steps)
    for key in ("quoteId", "fillId", "orderId"):
        require(len({item[key] for item in receipts}) == count, "订单标识不唯一")
    actual = local.run(svc.sql_command(root, "lpmm_test"), root, "主库检查失败", payload=BOOKS)
    books = json.loads(actual, parse_float=Decimal)
    verify_books(names, steps, receipts, books)
    print(json.dumps({"orders": count, "replays": count, "unhedgedBTC": books["net"],
                      "checkedLines": books["lines"], "canScale": False}), flush=True)


@contextmanager
def installation(names, ports=PORTS, binary=None):
    with tempfile.TemporaryDirectory(prefix="lpmm-stairs-", dir="/tmp") as work:
        root = svc.home(Path(work).resolve() / "isolated", True)
        if binary is None:
            svc.backend(root, fixture=True)
        else:
            shutil.copy(binary, root / "lpmm")
        with svc.database(root, create=True):
            svc.tls(root)
            svc.maintenance(root, "migrate")
            svc.maintenance(root, "seed")
            for account in names[1:]:
                svc.maintenance(root, "onboard", account)
            with svc.service(root, "worker") as worker, svc.service(root, "platform", ports=ports) as api:
                yield root, ports
                local.healthy([worker, api])


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--customers", type=levels, default=(10, 30, 50))
    parser.add_argument("--readers", type=int, default=96)
    args = parser.parse_args()
    if not 64 <= args.readers <= 120:
        parser.error("--readers 限 64～120")
    os.umask(0o077)
    names = ["client"] + [f"test-acc{i}" for i in range(1, max(args.customers))]
    with installation(names) as site:
        session, = sign_in([site], names)
        exercise(site, session, names, args.customers, args.readers)


if __name__ == "__main__":
    try:
        main()
    except (LocalError, OSError, subprocess.SubprocessError, ValueError, KeyError) as exc:
        print(str(exc) if isinstance(exc, LocalError) else "梯度负载验证失败", file=sys.stderr)
        sys.exit(1)
