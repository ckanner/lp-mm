"""One fresh auto-mode run: excess, expiry across two asks, then a sale."""
from dataclasses import replace
from datetime import datetime, timedelta
from hashlib import sha256
import json
from pathlib import Path
import re

import hedge_ledger as hedge
import material_ledger as ledger
import rehearse_policy as policy
from local_demo import LocalError, require, trading_time

_BUY, _SELL = ("BUY", "0.15", "70110.02"), ("SELL", "0.05", "69920.01")
_PRICES = (("70000",), ("70039.96", "70079.96"), ("69990",))
_CHECKS = ("数量", "客户原件与额度", "原号、时限与派发", "跨档成交", "持仓", "逐笔分录", "钱包与盘口")
_BAD = "超带演练核验失败"


def _hash(*fields):
    return sha256("|".join(fields).encode("ascii")).hexdigest()


def _receipt(n, row):
    side, qty, price = _BUY if n == 1 else _SELL
    levels = [("0.05", "70120.02")] if n == 1 else [("0.05", price), ("0.15", price)]
    fixed = dict(clientOrderId=f"hedge-{n}", pair="BTC/USDT", side=side, quantity=qty, price=price,
                 amount="10516.51" if n == 1 else "3496", usedQuantity=qty, remainingQuantity=levels[-1][0],
                 remainingLevels=[dict(quantity=q, price=p) for q, p in levels], revision="2")
    require(type(row) is dict and row.keys() == fixed.keys() | {"orderId", "fillId", "quoteId", "filledAt"}
            and all(row[k] == v for k, v in fixed.items()), _BAD)
    for field, pattern in (("orderId", r"O[1-9][0-9]{0,18}"), ("fillId", r"F[1-9][0-9]{0,18}"),
                           ("quoteId", r"[A-Za-z0-9][A-Za-z0-9_-]{0,63}")):
        require(type(row[field]) is str and re.fullmatch(pattern, row[field]), _BAD)
    trading_time(row["filledAt"])
    return _hash(row["orderId"], row["fillId"], row["quoteId"], row["filledAt"])


def _review(reader, n):
    row = reader(f"/external-orders/H-{n}/review")
    qty = "0.1" if n == 2 else "0.05"
    want = dict(externalId=f"H-{n}", venue="alpha", account="demo", pair="BTC/USDT", state="FILLED",
                side="SELL" if n == 3 else "BUY", requested=qty, confirmed=qty, held="0", released="0")
    require(type(row) is dict and all(row.get(k) == v for k, v in want.items()) and "page" not in row
            and type(row.get("clientId")) is str and re.fullmatch("H-[0-9a-f]{34}", row["clientId"])
            and type(row.get("fills")) is list and len(row["fills"]) == len(_PRICES[n-1]), _BAD)
    stamps = []
    for j, (fill, price) in enumerate(zip(row["fills"], _PRICES[n-1]), 1):
        require(type(fill) is dict and fill.get("fillId") == f"sim-50-{n}-{j}" and fill.get("price") == price
                and fill.get("quantity") == "0.05" and type(fill.get("proof")) is str
                and re.fullmatch("probe:[1-9][0-9]{0,18}", fill["proof"]), _BAD)
        trading_time(fill.get("at"))
        stamps.append(fill["at"] + "@" + fill["proof"])
    return _hash(row["clientId"], *stamps)


def exercise(root, tools, service, mode, buyer, dealer, reader, *, place, wait_cut, position):
    require(mode == "auto" and isinstance(tools, Path) and tools.is_absolute(), ledger._ISOLATION)
    run = ledger._Run(root, tools / "psql", ledger._local(root), "", "", "")
    policy.control(dealer("/trader/control"), 1)
    originals, reviews, wires = [], [], []
    for n in (1, 2, 3):
        if n != 2:
            number = len(originals)+1
            trade = place(buyer, number, *(_BUY if n == 1 else _SELL))
            originals.append(_receipt(number, trade))
            opened = trade["filledAt"]
        note = wait_cut(root, service, mode, n, n, False)
        hedge._stats(hedge._Case(mode, len(originals), n, n), note)
        # TLS timestamps drop the sub-millisecond part. Reject impossible
        # windows here and check the exact microsecond edges again in PG.
        origin = (trading_time(opened)-datetime(1970, 1, 1)) // timedelta(microseconds=1)
        due = origin + (0 if n == 1 else 8_000_000)
        require(due <= note["writeUs"] < due + 1_001_000, _BAD)
        wires.append(hedge.wire_values(note))
        row = position(dealer, "-0.1" if n == 1 else "0")
        require(row.get("band") == "0.1" and row.get("sendable") == "0"
                and row["reason"] == ("WAITING" if n == 1 else "SETTLED"), _BAD)
        if n == 1:
            require(row["since"] == opened
                    and trading_time(row["dueAt"]) == trading_time(opened)+timedelta(seconds=8), _BAD)
        current = [_review(reader, seq) for seq in range(1, n+1)]
        require(current[:-1] == reviews, _BAD)
        reviews = current
        for k, expected in enumerate(originals, 1):
            require(_receipt(k, buyer(f"/orders/by-client-id/hedge-{k}", account="client")) == expected, _BAD)
        run = _check(run, originals, reviews, wires)
    print("超带先买回 0.05 BTC，原期限到达后跨两档买回 0.10 BTC，再卖出 0.05 BTC，净仓归零。", flush=True)


def _check(run, receipts, reviews, wires):
    require(ledger._local(run.root) == run.files, ledger._ISOLATION)
    raw = ledger._psql(run, _query(receipts, reviews, wires))
    try:
        row = json.loads(raw)
    except (ValueError, TypeError, RecursionError):
        raise LocalError(_BAD) from None
    require(type(row) is list and len(row) == 2+len(_CHECKS), _BAD)
    cluster, seed = row[:2]
    require(type(cluster) is str and re.fullmatch("[1-9][0-9]{15,19}", cluster)
            and type(seed) is str and ledger._HASH.fullmatch(seed)
            and (not run.cluster or (cluster, seed) == (run.cluster, run.original)), ledger._ISOLATION)
    for field, value in zip(_CHECKS, row[2:]):
        require(value is True, _BAD + " " + field)
    return replace(run, cluster=cluster, original=seed)


def _query(receipts, reviews, wires):
    n = len(wires)
    m, f = (2 if n == 3 else 1), n + int(n >= 2)
    require(n in (1, 2, 3) and len(receipts) == m and len(reviews) == n
            and all(type(h) is str and ledger._HASH.fullmatch(h) for h in receipts + reviews)
            and all(type(w) is str and re.fullmatch(r"\( *" + str(i) + r", *[1-9][0-9]{0,18}, *'[0-9a-f]{64}' *\)", w)
                    for i, w in enumerate(wires, 1)), _BAD)
    counts = dict(customer_trades=m, order_intents=m, order_quotes=m, quote_usage=m, order_receipts=m,
                  obligations=m, capacity_holds=m, budget_claims=m, budget_decisions=m, trading_audit=m*2,
                  hedge_plans=n, hedge_dispatches=n, hedge_holds=n, hedge_dispatch_cuts=n, venue_orders=n,
                  hedge_stock_debits=n, hedge_probes=n, hedge_probe_results=n, hedge_recovery_queue=n,
                  hedge_reports=n, venue_fills=f, external_fill_proofs=f, hedge_fill_costs=f,
                  positions=1, position_events=m+f, risk_events=m+f, risk_legs=m+f, hedge_tasks=m+f,
                  ledger_accounts=16, journals=2+m+f, entries=4+4*(m+f), audit_events=2+2*m+f,
                  execution_controls=1, execution_acks=0, hedge_inventory=2, pending_hedges=0)
    exact = " AND ".join([f"(SELECT count(*)={v} FROM {k})" for k, v in counts.items()] +
                         [f"NOT EXISTS(SELECT FROM {k})" for k in hedge._EMPTY])
    seed = ledger._digest("seed", "opening", "dimensions", "trading_policies")
    clients = ",".join("'" + h + "'" for h in receipts)
    orders = ",".join("'" + h + "'" for h in reviews)
    return f"""WITH stage AS (
 SELECT 'auto'::text AS mode,{n} AS n,{m} AS m,{f} AS f,ARRAY[{clients}] AS clients,ARRAY[{orders}] AS orders,
   (extract(epoch FROM statement_timestamp())*1000000)::bigint AS now_us),
 wire(seq,at_us,digest) AS (VALUES {','.join(wires)}),
 {hedge._ACCOUNTS},{_CLIENTS},{_SENT},{_FILLS},{hedge._BOOKS}
SELECT json_build_array((SELECT system_identifier::text FROM pg_control_system()),{seed},
   ({exact}),{_RESULTS}) FROM stage s;
"""

# The requested tier is not necessarily the first quote level. The customer
# cash leg uses rounded gross (10516.51), not the sum of our venue fills.
# "held" is that cash at the 1.0001 USDT/USD ask, rounded up to the cent.
_CLIENTS = """
target(i,rev,side,qty,price,cash,held,net) AS (VALUES
 (1,1,'BUY',0.15,70110.02,10516.51,10517.57,-0.15),(2,5,'SELL',0.05,69920.01,3496,3496.35,0.05)),
customers AS (
 SELECT c.*,r.entity_id,r.trade_id,r.fill_id,r.filled_us,o.journal_id,o.hold_id,b.business_day
 FROM stage s CROSS JOIN target c JOIN order_receipts r ON r.entity_id='issuer'
 JOIN order_intents i ON (i.entity_id,i.id)=(r.entity_id,r.intent_id)
 JOIN customer_trades t ON (t.entity_id,t.id,t.quote_id)=(r.entity_id,r.trade_id,r.quote_id)
 JOIN order_quotes q ON (q.entity_id,q.quote_id)=(r.entity_id,r.quote_id)
 JOIN quote_usage u ON u.quote_id=q.quote_id
 JOIN settlement_status o ON (o.entity_id,o.trade_id,o.client_order_id)=(r.entity_id,t.id,i.client_order_id)
 JOIN capacity_holds h ON (h.entity_id,h.id)=(o.entity_id,o.hold_id)
 JOIN budget_decisions b ON (b.entity_id,b.id,b.hold_id)=(o.entity_id,o.decision_id,h.id)
 JOIN budget_claims k ON (k.entity_id,k.institution_id,k.id)=(b.entity_id,b.institution_id,b.id)
 JOIN audit_events a ON (a.entity_id,a.hold_id)=(o.entity_id,h.id)
 WHERE c.i<=s.m AND i.client_order_id='hedge-'||c.i
  AND (i.institution_id,i.subject_id,i.channel,i.actor)=('client','client','CUSTOMER','buyer')
  AND (t.institution_id,t.client_order_id,t.pair,t.side,t.quantity,t.price)=('client',i.client_order_id,'BTC/USDT',c.side,c.qty,c.price)
  AND (q.institution_id,q.subject_id,q.actor,q.channel,q.side,q.maximum)=('client','client','buyer','CUSTOMER',c.side,0.2)
  AND r.filled_us>=q.created_us AND r.filled_us<q.expires_us AND u.revision=2 AND u.used=c.qty AND NOT u.closed
  AND q.snapshot->'Levels' @> jsonb_build_array(jsonb_build_object('Quantity',trim_scale(c.qty)::text,'Price',trim_scale(c.price)::text))
  AND r.receipt @> jsonb_build_object('OrderID','O'||t.id,'FillID','F'||r.fill_id,'QuoteID',r.quote_id,'ClientOrderID',i.client_order_id,
      'Pair',t.pair,'Side',t.side,'Replay',false,'Mismatch',false,'Amount',trim_scale(c.cash)::text,'Price',trim_scale(c.price)::text,
      'Quantity',trim_scale(c.qty)::text,'UsedQuantity',trim_scale(c.qty)::text,'RemainingQuantity',trim_scale(0.2-c.qty)::text,'Revision',2)
  AND r.receipt->'RemainingLevels'=(SELECT jsonb_agg(jsonb_build_object(
      'Quantity',trim_scale((v->>'Quantity')::numeric-u.used)::text,'Price',v->>'Price') ORDER BY n)
      FROM jsonb_array_elements(q.snapshot->'Levels') WITH ORDINALITY l(v,n) WHERE (v->>'Quantity')::numeric>u.used)
  AND r.filled_us=extract(epoch FROM (r.receipt->>'FilledAt')::timestamptz)*1000000
  AND s.clients[c.i]=encode(sha256(convert_to(concat_ws('|','O'||t.id,'F'||r.fill_id,r.quote_id,
      to_char((r.receipt->>'FilledAt')::timestamptz AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.MS"Z"')),'UTF8')),'hex')
  AND (o.institution_id,o.review,o.released,o.received,o.delivered,o.revision)=('client','',false,0,0,0)
  AND (h.institution_id,h.currency,h.amount)=('client','USD',c.held)
  AND k.client_order_id=i.client_order_id AND b.institution_id='client' AND b.notional=c.held AND a.actor='buyer'
  AND extract(epoch FROM b.valued_at)*1000000=r.filled_us
  AND b.business_day=(b.valued_at AT TIME ZONE 'Asia/Hong_Kong')::date
  AND (o.receive_currency,o.receivable,o.pay_currency,o.payable)=
      (CASE c.i WHEN 1 THEN 'USDT' ELSE 'BTC' END,CASE c.i WHEN 1 THEN c.cash ELSE c.qty END,
       CASE c.i WHEN 1 THEN 'BTC' ELSE 'USDT' END,CASE c.i WHEN 1 THEN c.qty ELSE c.cash END)
),
client_legs AS (
 SELECT c.* FROM customers c
 JOIN risk_events e ON (e.entity_id,e.id,e.kind,e.reference)=(c.entity_id,c.fill_id,'CLIENT',c.trade_id::text)
 JOIN risk_legs l ON (l.entity_id,l.event_id,l.revision)=(e.entity_id,e.id,c.rev)
 JOIN position_events z ON (z.entity_id,z.customer_trade_id,z.journal_id,z.hold_id)=(c.entity_id,c.trade_id,c.journal_id,c.hold_id)
 JOIN hedge_tasks t ON (t.entity_id,t.position_id)=(z.entity_id,z.id)
 WHERE z.asset='BTC' AND t.asset='BTC' AND z.delta=l.quantity AND e.confirmed_us=c.filled_us AND l.instrument='BTC/USDT' AND l.net=c.net AND l.quantity=c.net
  AND l.counter_value=CASE c.i WHEN 1 THEN c.cash ELSE -c.cash END AND l.open_cost=c.cash
  AND l.long_us=8000000 AND l.short_us=8000000
)
"""

# write_us is the simulator's actual WRITE, never the dispatch claim. The
# immediate check starts conservatively at the customer's recorded fill.
_SENT = """
schedule(seq,source,rev,side,qty,lim,net,asset,spent,before_spend) AS (VALUES
 (1,1,1,'BUY',0.05,70000,-0.15,'USDT',3500,200000),
 (2,1,2,'BUY',0.10,70079.96,-0.10,'USDT',7005.996,196500),
 (3,2,5,'SELL',0.05,69990,0.05,'BTC',0.05,2.15)),
sent AS (
 SELECT x.*,o.entity_id,o.id AS order_id,o.client_order_id,o.external_id,w.at_us,d.next_us,d.claimed_us,d.deadline_us,
   d.sequence_no,x.asset AS spent_asset,h.held,h.stock_revision,pb.worker,pb.started_us,r.received_at,r.evidence_ref
 FROM schedule x JOIN wire w USING(seq) JOIN client_legs c ON c.i=x.source
 JOIN hedge_plans p ON (p.entity_id,p.instrument,p.position_revision)=(c.entity_id,'BTC/USDT',x.rev)
 JOIN hedge_dispatches d ON (d.entity_id,d.plan_id)=(p.entity_id,p.id)
 JOIN venue_orders o ON (o.entity_id,o.plan_id,o.id)=(d.entity_id,d.plan_id,d.order_id)
 JOIN hedge_holds h ON (h.entity_id,h.plan_id,h.asset)=(p.entity_id,p.id,x.asset)
 JOIN hedge_dispatch_cuts cut ON (cut.entity_id,cut.plan_id,cut.asset)=(p.entity_id,p.id,h.asset)
 JOIN hedge_stock_debits b ON (b.entity_id,b.plan_id,b.asset)=(p.entity_id,p.id,h.asset)
 JOIN hedge_recovery_queue q ON (q.entity_id,q.order_id)=(o.entity_id,o.id)
 JOIN hedge_probes pb ON (pb.entity_id,pb.order_id)=(o.entity_id,o.id)
 JOIN hedge_probe_results z ON z.probe_id=pb.id
 JOIN hedge_reports r ON (r.entity_id,r.order_id,r.id)=(o.entity_id,o.id,z.report_id)
 JOIN risk_actions a ON (a.entity_id,a.id)=(p.entity_id,p.risk_action_id)
 WHERE (p.venue,p.venue_account,p.side,p.quantity,p.limit_price,p.fee_rate,p.fee_cap)=('alpha','demo',x.side,x.qty,x.lim,0,0)
  AND p.mode=CASE x.seq WHEN 1 THEN 'NORMAL' ELSE 'EXPIRED' END
  AND p.trigger_ref='sim-'||x.rev||'-'||(a.detail->>'prior_control')
  AND p.client_order_id='H-'||left(encode(sha256(convert_to(p.entity_id,'UTF8')||decode('00','hex')||
    convert_to(p.instrument,'UTF8')||decode('00','hex')||convert_to(p.trigger_ref,'UTF8')),'hex'),34)
  AND (o.id,o.venue,o.venue_account,o.pair,o.client_order_id,o.side,o.quantity,o.limit_price)=
      (x.seq,'alpha','demo','BTC/USDT',p.client_order_id,x.side,x.qty,x.lim)
  AND (o.state,o.external_id,o.filled,o.in_flight)=('FILLED','sim-50-'||x.seq,x.qty,0)
  AND (SELECT count(*)=2 FROM risk_actions k WHERE k.entity_id=p.entity_id AND k.id IN (a.id,d.action_id)
    AND k.instrument=p.instrument AND k.revision=x.rev AND k.actor='SYSTEM' AND k.reason='ELIGIBLE'
    AND k.at_us=CASE k.id WHEN a.id THEN p.planned_us ELSE d.claimed_us END
    AND k.detail->>'mode'=p.mode AND (k.detail->>'due_us')::bigint=c.filled_us+8000000
    AND (k.detail->>'net')::numeric=x.net AND (k.detail->>'sendable')::numeric=CASE x.seq WHEN 3 THEN -x.qty ELSE x.qty END
    AND k.detail @> '{"long_band":"0.1","short_band":"0.1","halted":false,"alarm":false,"pending_buy":"0","pending_sell":"0"}')
  AND p.planned_us>=c.filled_us+CASE x.seq WHEN 1 THEN 0 ELSE 8000000 END
  AND w.at_us<=c.filled_us+CASE x.seq WHEN 1 THEN 1000000 ELSE 9000000 END
  AND d.claimed_us>=p.planned_us AND d.generation=p.generation AND d.sequence_no>=p.sequence_no
  AND w.at_us>=d.claimed_us AND w.at_us<d.deadline_us
  AND w.digest=encode(sha256(convert_to(concat_ws('|',o.venue,o.venue_account,o.pair,o.client_order_id,o.side,
      trim_scale(o.quantity)::text,trim_scale(o.limit_price)::text,w.at_us),'UTF8')),'hex')
  AND extract(epoch FROM o.sending_at)*1000000 BETWEEN d.claimed_us AND w.at_us
  AND h.original=CASE x.seq WHEN 3 THEN x.qty ELSE x.qty*x.lim END AND h.held=0 AND h.spent=x.spent
  AND h.stock_revision=cut.stock_revision AND (b.observed_revision,b.before_debit,b.debit,b.spent,b.refresh_required)=
     (h.stock_revision,x.before_spend,x.spent,x.spent,false)
  AND q.closed AND NOT q.manual AND q.attempt=1 AND pb.attempt=1 AND pb.worker='wheel-1' AND z.reason='RECEIVED'
  AND pb.started_us>=least(d.deadline_us,d.claimed_us+500000) AND extract(epoch FROM r.received_at)*1000000>=pb.started_us
  AND (r.actor,r.channel,r.evidence_ref,r.outcome,r.remote_id,r.booked,r.applied_state,r.review)=
    (pb.worker,'QUERY','probe:'||pb.id,'APPLIED',o.external_id,x.qty,'FILLED',false)
)
"""

_FILLS = """
ladder(seq,idx,rev,price,net) AS (VALUES
 (1,1,2,70000,-0.1),(2,1,3,70039.96,-0.05),(2,2,4,70079.96,0),(3,1,6,69990,0)),
fills AS (
 SELECT x.seq,x.worker,x.side,x.stock_revision,x.received_at,f.id AS fill_id,f.quantity AS fill,f.price,
  z.journal_id,l.quantity AS delta,l.counter_value,l.net,l.realized,l.average,l.open_cost,
  to_char(f.executed_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.MS"Z"')||'@'||x.evidence_ref AS stamp
 FROM sent x JOIN ladder a USING(seq)
 JOIN venue_fills f ON (f.entity_id,f.order_id,f.trade_id)=(x.entity_id,x.order_id,x.external_id||'-'||a.idx)
 JOIN external_fill_proofs pf ON (pf.entity_id,pf.order_id,pf.trade_id,pf.evidence_ref)=
   (f.entity_id,f.order_id,f.trade_id,x.evidence_ref)
 JOIN hedge_fill_costs c ON (c.entity_id,c.fill_id)=(f.entity_id,f.id)
 JOIN risk_events e ON (e.entity_id,e.id,e.kind,e.reference)=(c.entity_id,c.risk_event_id,'VENUE',f.id::text)
 JOIN risk_legs l ON (l.entity_id,l.event_id,l.revision)=(e.entity_id,e.id,a.rev)
 JOIN position_events z ON (z.entity_id,z.venue_fill_id)=(f.entity_id,f.id)
 WHERE f.quantity=0.05 AND f.price=a.price AND c.fee=0 AND c.asset=''
  AND e.confirmed_us=extract(epoch FROM f.executed_at)*1000000 AND e.confirmed_us BETWEEN x.at_us AND x.started_us
  AND z.asset='BTC' AND l.instrument='BTC/USDT' AND l.net=a.net AND z.delta=l.quantity AND l.price=f.price
  AND l.quantity=CASE WHEN x.side='BUY' THEN 0.05 ELSE -0.05 END AND l.counter_value=-l.quantity*f.price
)
"""

_RESULTS = """
 (SELECT count(*)=s.m AND count(DISTINCT trade_id)=s.m FROM client_legs)
 AND (SELECT count(*)=1 FROM capacity_usage WHERE institution_id='client' AND entity_id='issuer'
      AND currency='USD' AND used=(SELECT sum(held) FROM customers))
 AND (SELECT count(*)=1 FROM daily_limits)
 AND (SELECT count(*)=1 FROM daily_limits d WHERE d.entity_id='issuer'
      AND d.consumed=(SELECT sum(held) FROM customers WHERE business_day=d.business_day))
 AND (SELECT count(*)=1 FROM seed WHERE entity_id='issuer' AND NOT halted AND writer<>''
      AND command_id='initialize' AND actor='local-importer' AND required=ARRAY['simulation-1']),
 (SELECT count(*)=s.n AND count(DISTINCT client_order_id)=s.n FROM sent)
 AND NOT EXISTS(SELECT FROM sent x JOIN sent y ON y.seq=x.seq+1 WHERE y.claimed_us<x.next_us
       OR y.stock_revision<=x.stock_revision OR y.sequence_no<=x.sequence_no OR y.at_us<=x.at_us)
 AND NOT EXISTS(SELECT FROM customers c JOIN sent x ON c.i=2 AND x.seq=2
       WHERE c.filled_us<=extract(epoch FROM x.received_at)*1000000),
 (SELECT count(*)=s.f AND count(DISTINCT fill_id)=s.f FROM fills)
 AND (SELECT count(*)=s.n FROM sent x WHERE s.orders[x.seq]=
      (SELECT encode(sha256(convert_to(x.client_order_id||'|'||string_agg(f.stamp,'|' ORDER BY f.fill_id),'UTF8')),'hex')
       FROM fills f WHERE f.seq=x.seq)),
 (SELECT count(*)=1 FROM positions x WHERE x.entity_id='issuer' AND x.instrument='BTC/USDT' AND x.revision=s.m+s.f
  AND x.net=(SELECT sum(delta) FROM position_events)
  AND x.net=-(SELECT balance FROM accounts WHERE label='desk' AND currency='BTC')
  AND (x.net,x.average,x.realized,x.open_cost)=(SELECT net,average,realized,open_cost FROM fills ORDER BY fill_id DESC LIMIT 1)
  AND CASE WHEN s.n=1 THEN x.net=-0.1 AND x.realized=5.503333333333333333
       AND x.lots=(SELECT jsonb_build_array(jsonb_build_object('ID',fill_id,'Opened',filled_us,
                   'Due',filled_us+8000000,'Quantity','0.1')) FROM customers WHERE i=1)
       ELSE x.net=0 AND x.lots='[]'::jsonb AND x.realized=CASE s.n WHEN 2 THEN 10.514 ELSE 14.014 END END),
 (SELECT count(*) FROM actual_lines)=(SELECT count(*) FROM entries)
 AND NOT EXISTS(SELECT * FROM actual_lines EXCEPT ALL SELECT * FROM expected_lines)
 AND NOT EXISTS(SELECT * FROM expected_lines EXCEPT ALL SELECT * FROM actual_lines)
 AND (SELECT count(*)=16 AND count(DISTINCT account_key)=8 AND count(DISTINCT (label,currency))=16 FROM accounts)
 AND NOT EXISTS(SELECT FROM accounts a WHERE a.balance<>coalesce((SELECT sum(CASE side WHEN 'D' THEN amount ELSE -amount END)
   FROM entries e WHERE (e.entity_id,e.account_key,e.currency)=(a.entity_id,a.account_key,a.currency)),0)),
 (SELECT count(*)=2 AND count(DISTINCT revision)=1 AND count(DISTINCT observed_us)=1 AND bool_and(
    balance=available AND ceiling=balance AND balance=CASE asset WHEN 'BTC' THEN 2+(SELECT sum(delta) FROM fills)
     ELSE 200000+(SELECT sum(counter_value) FROM fills) END) FROM stock)
 AND (SELECT count(*)=1 FROM market_heads h JOIN market_books b USING(venue,pair,generation,sequence_no)
  WHERE h.venue='alpha' AND h.pair='BTC/USDT' AND h.active AND h.generation=1
   AND h.sequence_no>(SELECT max(sequence_no) FROM sent)
   AND b.levels->'Bids'=jsonb_build_array(jsonb_build_object('Price','69990','Quantity',CASE s.n WHEN 3 THEN '0.95' ELSE '1' END))
   AND b.levels->'Asks'=CASE s.n WHEN 1 THEN '[{"Price":"70039.96","Quantity":"0.05"},{"Price":"70079.96","Quantity":"1"}]'::jsonb
     ELSE '[{"Price":"70079.96","Quantity":"0.95"}]'::jsonb END)
"""
