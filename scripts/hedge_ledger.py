"""Read-only terminal proofs for the private, finite T43 hedge rehearsals."""
from dataclasses import dataclass, replace
from hashlib import sha256
import json
from pathlib import Path
import re

import local_demo as app
import material_ledger as ledger


@dataclass(frozen=True)
class _Case:
    mode: str
    customers: int
    orders: int
    queries: int
    previous: str = ""


_CASES = {
    "offset": _Case("auto", 2, 0, 0),
    "remainder": _Case("auto", 4, 1, 1, "offset"),
    "sale": _Case("auto", 5, 2, 2, "remainder"),
    "lost": _Case("lost", 1, 1, 2),
    "partial": _Case("partial", 1, 1, 3),
}

# Client-facing price and *settled* countervalue. SELL rounds towards
# zero at the approved cash scale. The risk leg uses cash / quantity.
# "held" in _CUSTOMER is that cash at the 1.0001 USDT/USD ask, up to the cent.
_ORDERS = (
    ("BUY", "0.05", "70070", "3503.5"),
    ("SELL", "0.05", "69920.01", "3496"),
    ("BUY", "0.05", "70070", "3503.5"),
    ("SELL", "0.02", "69920.01", "1398.4"),
    ("SELL", "0.02", "69920.01", "1398.4"),
)
_FIELDS = ("clientOrderId", "orderId", "fillId", "quoteId", "pair", "side", "quantity", "price", "amount",
           "usedQuantity", "remainingQuantity", "revision", "filledAt")
_READ = "自动对冲见证无效"
_TRADE = "本轮合成成交回执不符"
_CHECKS = ("事实数量", "客户原件", "履约与额度", "逐笔借贷", "逐户余额", "带内抵消与资格", "派发与占用",
           "原号查单与退避", "逐笔场所成交", "持仓和余量", "库存观察", "拒绝新询价", "停发时序")


@dataclass(frozen=True, repr=False)
class _State:
    run: ledger._Run
    digests: tuple
    wires: tuple


def _wire(note):
    app.require(type(note) is dict and type(note.get("writes")) is int and 0 <= note["writes"] <= 999
                and type(note.get("writeUs")) is int and type(note.get("writeHash")) is str, _READ)
    at, tag = note["writeUs"], note["writeHash"]
    if note["writes"]:
        app.require(0 < at < 2**63 and ledger._HASH.fullmatch(tag), _READ)
    else:
        app.require(at == 0 and tag == "", _READ)
    return (note["writes"], at, tag)


def wire_values(note):
    seq, at, tag = _wire(note)
    app.require(seq > 0, _READ)
    return f"({seq},{at},'{tag}')"


def _stats(case, note):
    missed = int(case.mode != "auto")
    unresolved = case.mode == "partial"
    expected = dict(mode=case.mode, sends=case.orders, writes=case.orders, lookups=case.queries,
                    fillQueries=case.queries-missed, empty=missed, reconnects=missed, rebuilds=missed,
                    open=unresolved, pending=unresolved)
    _wire(note)
    app.require(note.keys() == expected.keys() | {"writeUs", "writeHash"} and
                all(type(note[k]) is type(v) and note[k] == v for k, v in expected.items()), "模拟场所计数不符")


def _fingerprints(case, rows):
    app.require(type(rows) is list and len(rows) == case.customers, _TRADE)
    seen = set()
    result = []
    for number, row in enumerate(rows, 1):
        side, qty, price, cash = _ORDERS[number-1]
        app.require(type(row) is dict and row.keys() == set(_FIELDS) | {"remainingLevels"}
                    and all(type(row[k]) is str for k in _FIELDS), _TRADE)
        fixed = dict(clientOrderId=f"hedge-{number}", pair="BTC/USDT", side=side, quantity=qty, price=price,
                     amount=cash, usedQuantity=qty, remainingQuantity="0.15" if qty == "0.05" else "0.18", revision="2")
        app.require(all(row[k] == v for k, v in fixed.items()), _TRADE)
        for key, pattern in (("orderId", r"O[1-9][0-9]{0,18}"), ("fillId", r"F[1-9][0-9]{0,18}"),
                             ("quoteId", r"[A-Za-z0-9][A-Za-z0-9_-]{0,63}")):
            item = (key, row[key])
            app.require(re.fullmatch(pattern, row[key]) and item not in seen, _TRADE)
            seen.add(item)
        app.trading_time(row["filledAt"])
        levels = row["remainingLevels"]
        app.require(type(levels) is list and 1 <= len(levels) <= 3, _TRADE)
        terms = []
        for level in levels:
            app.require(type(level) is dict and level.keys() == {"quantity", "price"} and
                        all(type(x) is str and re.fullmatch(r"(?:0|[1-9][0-9]{0,18})(?:\.[0-9]{1,18})?", x)
                            and re.search("[1-9]", x) for x in level.values()), _TRADE)
            terms.append(level["quantity"] + "@" + level["price"])
        # Fixed validated fields have no separator. Only their digest is sent
        # to the private PG session. Match the API's millisecond clock there.
        result.append(sha256("|".join([row[k] for k in _FIELDS] + [",".join(terms)]).encode("ascii")).hexdigest())
    return tuple(result)


def check(root, tools, stage, receipts, stats, *, previous=None, rejection=None):
    """Fail closed. Return only opaque continuation state, never a row or order."""
    app.require(type(stage) is str and stage in _CASES and isinstance(tools, Path) and tools.is_absolute(),
                ledger._ISOLATION)
    case = _CASES[stage]
    _stats(case, stats)
    digests = _fingerprints(case, receipts)
    files = ledger._local(root)
    run = ledger._Run(root, tools / "psql", files, "", "", "")
    if case.previous:
        app.require(type(previous) is _State and previous.run.phase == case.previous
                    and (previous.run.root, previous.run.client, previous.run.files) == (root, run.client, files)
                    and digests[:_CASES[case.previous].customers] == previous.digests, ledger._ISOLATION)
        run = previous.run
    else:
        app.require(previous is None, ledger._ISOLATION)
    wires = previous.wires if previous else ()
    if case.orders:
        wires += (_wire(stats),)
    if case.mode == "auto":
        app.require(rejection is None, _READ)
        refusal = ""
    else:
        app.require(type(rejection) is str and re.fullmatch(r"[A-Za-z0-9_-]{1,64}", rejection), _READ)
        refusal = sha256(rejection.encode("ascii")).hexdigest()
    data = ledger._psql(run, _query(case, digests, wires, refusal))
    try:
        row = json.loads(data)
    except (ValueError, TypeError, RecursionError):
        raise app.LocalError(_READ) from None
    app.require(type(row) is list and len(row) == 2+len(_CHECKS), _READ)
    cluster, seed = row[:2]
    app.require(type(cluster) is str and re.fullmatch(r"[1-9][0-9]{15,19}", cluster)
                and type(seed) is str and ledger._HASH.fullmatch(seed)
                and (not run.cluster or (run.cluster, run.original) == (cluster, seed)), ledger._ISOLATION)
    for name, value in zip(_CHECKS, row[2:]):
        app.require(value is True, "自动对冲见证不符 " + name)
    return _State(replace(run, cluster=cluster, original=seed, phase=stage), digests, wires)


# Use only constants and hex digests from _fingerprints in generated SQL.
# Every expected order owns a unique receipt, immutable risk revision,
# obligation, held capacity and four journal lines. No matching by amount.
_CUSTOMER = """
plan(i,rev,side,qty,price,cash,held,net,realized) AS (VALUES
 (1,1,'BUY',0.05,70070,3503.5,3503.86,-0.05,0),
 (2,2,'SELL',0.05,69920.01,3496,3496.35,0,7.5),
 (3,3,'BUY',0.05,70070,3503.5,3503.86,-0.05,7.5),
 (4,4,'SELL',0.02,69920.01,1398.4,1398.54,-0.03,10.5),
 (5,6,'SELL',0.02,69920.01,1398.4,1398.54,0.02,12.6)
),
source AS (
 SELECT r.*,i.client_order_id AS client_id,r.receipt AS doc,t.side,t.quantity,t.price,
    row_number() OVER(ORDER BY r.filled_us,r.intent_id) AS ordinal
 FROM order_receipts r
 JOIN order_intents i ON (i.entity_id,i.id)=(r.entity_id,r.intent_id)
 JOIN customer_trades t ON (t.entity_id,t.id)=(r.entity_id,r.trade_id)
 JOIN order_quotes q ON (q.entity_id,q.quote_id)=(r.entity_id,r.quote_id)
 JOIN quote_usage u ON u.quote_id=q.quote_id
 JOIN trading_audit a ON (a.entity_id,a.reference,a.event)=(r.entity_id,q.quote_id,'QUOTE')
 JOIN trading_audit b ON (b.entity_id,b.reference,b.event)=(r.entity_id,'O'||r.trade_id,'FILLED')
 WHERE (r.entity_id,r.institution_id,r.subject_id,r.pair,r.revision)=('issuer','client','client','BTC/USDT',2)
   AND (i.institution_id,i.subject_id,i.actor,i.channel)=('client','client','buyer','CUSTOMER')
   AND (t.institution_id,t.client_order_id,t.quote_id,t.pair)=(r.institution_id,i.client_order_id,r.quote_id,r.pair)
   AND (q.institution_id,q.subject_id,q.actor,q.channel,q.auth_revision,q.side,q.pair)=
       (i.institution_id,i.subject_id,i.actor,i.channel,i.auth_revision,t.side,t.pair)
   AND (a.institution_id,a.subject_id,a.actor,a.channel,a.auth_revision)=
       (i.institution_id,i.subject_id,i.actor,i.channel,i.auth_revision)
   AND (b.institution_id,b.subject_id,b.actor,b.channel,b.auth_revision)=
       (i.institution_id,i.subject_id,i.actor,i.channel,i.auth_revision)
   AND r.filled_us>=q.created_us AND r.filled_us<q.expires_us AND q.parent_id IS NULL AND NOT q.single_use
   AND u.revision=r.revision AND u.used=t.quantity AND q.maximum=0.2 AND NOT u.closed
   AND q.snapshot#>>'{Levels,0,Price}'=trim_scale(t.price)::text
   AND r.receipt->'RemainingLevels'=(SELECT jsonb_agg(jsonb_build_object(
       'Quantity',trim_scale((v->>'Quantity')::numeric-u.used)::text,'Price',v->>'Price') ORDER BY n)
      FROM jsonb_array_elements(q.snapshot->'Levels') WITH ORDINALITY l(v,n)
      WHERE (v->>'Quantity')::numeric>u.used)
   AND r.filled_us=extract(epoch FROM (r.receipt->>'FilledAt')::timestamptz)*1000000
   AND r.receipt @> jsonb_build_object('ClientOrderID',i.client_order_id,'OrderID','O'||t.id,
      'FillID','F'||r.fill_id,'QuoteID',q.quote_id,'Pair',t.pair,'Side',t.side,'Revision',r.revision,
      'Quantity',trim_scale(t.quantity)::text,'Price',trim_scale(t.price)::text,'Replay',false,'Mismatch',false)
),
customers AS (
 SELECT p.*,s.entity_id,s.intent_id,s.trade_id,s.fill_id,s.quote_id,s.client_id,s.filled_us
 FROM plan p JOIN source s ON (s.ordinal,s.side,s.quantity,s.price)=(p.i,p.side,p.qty,p.price)
 CROSS JOIN stage st
 WHERE s.client_id='hedge-'||p.i AND s.doc->>'Amount'=trim_scale(p.cash)::text
  AND s.doc->>'UsedQuantity'=trim_scale(p.qty)::text
  AND s.doc->>'RemainingQuantity'=trim_scale(0.2-p.qty)::text
  AND encode(sha256(convert_to(concat_ws('|',s.client_id,'O'||s.trade_id,'F'||s.fill_id,s.quote_id,
    s.pair,s.side,s.doc->>'Quantity',s.doc->>'Price',s.doc->>'Amount',s.doc->>'UsedQuantity',
    s.doc->>'RemainingQuantity',s.revision,
    to_char((s.doc->>'FilledAt')::timestamptz AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'),
    (SELECT string_agg(v->>'Quantity'||'@'||(v->>'Price'),',' ORDER BY n)
      FROM jsonb_array_elements(s.doc->'RemainingLevels') WITH ORDINALITY l(v,n))),'UTF8')),'hex')=st.hashes[p.i]
),
bound AS (
 SELECT c.*,o.journal_id,o.hold_id,b.business_day
 FROM customers c
 JOIN settlement_status o ON (o.entity_id,o.trade_id,o.client_order_id)=(c.entity_id,c.trade_id,c.client_id)
 JOIN capacity_holds h ON (h.entity_id,h.id)=(o.entity_id,o.hold_id)
 JOIN budget_decisions b ON (b.entity_id,b.id,b.hold_id)=(o.entity_id,o.decision_id,h.id)
 JOIN budget_claims k ON (k.entity_id,k.id)=(b.entity_id,b.id)
 JOIN audit_events a ON (a.entity_id,a.hold_id)=(o.entity_id,h.id)
 WHERE o.institution_id='client' AND o.review='' AND NOT o.released AND o.revision=0
  AND o.received=0 AND o.delivered=0 AND o.receive_account=o.pay_account
  AND o.receive_account=(SELECT account_key FROM accounts WHERE label='settle' AND currency='BTC')
  AND (o.receive_currency,o.receivable,o.pay_currency,o.payable)=
   (CASE c.side WHEN 'BUY' THEN 'USDT' ELSE 'BTC' END,CASE c.side WHEN 'BUY' THEN c.cash ELSE c.qty END,
    CASE c.side WHEN 'BUY' THEN 'BTC' ELSE 'USDT' END,CASE c.side WHEN 'BUY' THEN c.qty ELSE c.cash END)
  AND h.institution_id='client' AND h.currency='USD' AND h.amount=c.held AND a.actor='buyer'
  AND k.client_order_id=c.client_id AND b.institution_id='client' AND b.notional=c.held
  AND extract(epoch FROM b.valued_at)*1000000=c.filled_us
),
client_legs AS (
 SELECT b.*,l.quantity AS delta,l.counter_value,x.id AS action_id,x.detail,x.reason
 FROM bound b JOIN risk_events e ON (e.entity_id,e.id,e.kind,e.reference)=(b.entity_id,b.fill_id,'CLIENT',b.trade_id::text)
 JOIN risk_legs l ON (l.entity_id,l.event_id,l.revision)=(b.entity_id,e.id,b.rev)
 JOIN position_events z ON (z.entity_id,z.customer_trade_id,z.journal_id,z.hold_id)=(b.entity_id,b.trade_id,b.journal_id,b.hold_id)
 JOIN hedge_tasks t ON (t.entity_id,t.position_id)=(z.entity_id,z.id)
 JOIN risk_actions x ON (x.entity_id,x.instrument,x.revision,x.at_us)=(b.entity_id,l.instrument,l.revision,b.filled_us)
 WHERE l.instrument='BTC/USDT' AND e.confirmed_us=b.filled_us AND z.asset='BTC' AND t.asset='BTC'
  AND l.quantity=CASE b.side WHEN 'BUY' THEN -b.qty ELSE b.qty END AND z.delta=l.quantity
  AND l.counter_value=CASE b.side WHEN 'BUY' THEN b.cash ELSE -b.cash END AND l.price*b.qty=b.cash
  AND l.fee=0 AND l.fee_currency='' AND l.long_us=8000000 AND l.short_us=8000000
  AND l.net=b.net AND l.realized=b.realized AND l.average=CASE WHEN b.net=0 THEN 0 WHEN b.net>0 THEN 69920 ELSE 70070 END
  AND l.open_cost=abs(b.net)*l.average AND x.actor='SYSTEM'
  AND x.reason=CASE WHEN b.net=0 THEN 'FLAT' ELSE 'IN_BAND' END
  AND x.detail @> '{"long_band":"0.1","short_band":"0.1","pending_buy":"0","pending_sell":"0","sendable":"0",
                    "halted":false,"alarm":false}'::jsonb AND (x.detail->>'net')::numeric=b.net
)
"""

# Separate the original lot opening from the revision after netting. An
# offset inside the band cannot restart the surviving eight-second clock.
# A venue fill advances the risk revision but has no customer order index.
_HEDGES = """
expected_hedges(seq,rev,opening_order,side,qty,fill,price,remote,miss,tries,realized,before_spend) AS (
 SELECT 1,CASE WHEN mode='auto' THEN 4 ELSE 1 END,CASE WHEN mode='auto' THEN 3 ELSE 1 END,
   'BUY',CASE WHEN mode='auto' THEN 0.03 ELSE 0.05 END,
   CASE mode WHEN 'partial' THEN 0.02 WHEN 'auto' THEN 0.03 ELSE 0.05 END,
   70000,'sim-50-1',mode<>'auto',CASE mode WHEN 'auto' THEN 1 WHEN 'lost' THEN 2 ELSE 3 END,
   CASE mode WHEN 'auto' THEN 12.6 WHEN 'lost' THEN 3.5 ELSE 1.4 END,200000
 FROM stage WHERE orders>=1
 UNION ALL
 SELECT 2,6,5,'SELL',0.02,0.02,69990,'sim-50-2',false,1,14,2.03 FROM stage WHERE orders=2
),
eligible AS (
 SELECT x.*,p.entity_id,p.id AS plan_id,p.client_order_id,p.planned_us,p.generation,p.sequence_no,d.order_id,
        d.claimed_us,d.deadline_us,d.next_us,
        CASE x.side WHEN 'BUY' THEN 'USDT' ELSE 'BTC' END AS spent_asset,
        CASE x.side WHEN 'BUY' THEN x.price ELSE 1 END AS unit_cost
 FROM expected_hedges x JOIN client_legs last_leg ON last_leg.rev=x.rev
 JOIN client_legs first_leg ON first_leg.i=x.opening_order
 JOIN hedge_plans p ON (p.entity_id,p.instrument,p.position_revision)=(last_leg.entity_id,'BTC/USDT',x.rev)
 JOIN hedge_dispatches d ON (d.entity_id,d.plan_id)=(p.entity_id,p.id)
 JOIN risk_actions a ON (a.entity_id,a.id)=(p.entity_id,p.risk_action_id)
 JOIN risk_actions b ON (b.entity_id,b.id)=(p.entity_id,d.action_id)
 WHERE p.trigger_ref='sim-'||x.rev||'-'||last_leg.action_id
  AND p.client_order_id='H-'||left(encode(sha256(convert_to(p.entity_id,'UTF8')||decode('00','hex')||
         convert_to(p.instrument,'UTF8')||decode('00','hex')||convert_to(p.trigger_ref,'UTF8')),'hex'),34)
  AND (p.venue,p.venue_account,p.side,p.quantity,p.limit_price,p.mode)=('alpha','demo',x.side,x.qty,x.price,'EXPIRED')
  AND (p.trading_account,p.inventory_account,p.expense_account)=('desk','inventory','expense')
  AND p.fee_basis='QUOTE' AND p.fee_rate=0 AND p.fee_cap=0 AND p.route_revision=1
  AND last_leg.net=CASE x.side WHEN 'BUY' THEN -x.qty ELSE x.qty END
  AND (last_leg.detail->>'due_us')::bigint=first_leg.filled_us+8000000
  AND last_leg.filled_us<first_leg.filled_us+8000000 AND p.planned_us>=first_leg.filled_us+8000000
  AND a.id<b.id AND a.at_us=p.planned_us AND b.at_us=d.claimed_us AND b.at_us>=a.at_us
  AND (a.detail->>'prior_control')::bigint=last_leg.action_id AND (b.detail->>'prior_control')::bigint=a.id
  AND (SELECT count(*)=2 FROM risk_actions k WHERE k.id IN (a.id,b.id)
    AND k.actor='SYSTEM' AND k.reason='ELIGIBLE' AND k.config_revision=p.config_revision
    AND k.revision=x.rev AND k.instrument=p.instrument AND (k.detail->>'due_us')::bigint=first_leg.filled_us+8000000
    AND (k.detail->>'sendable')::numeric=-last_leg.net AND (k.detail->>'target')::numeric=-last_leg.net
    AND (k.detail->>'net')::numeric=last_leg.net AND k.detail @> '{"mode":"EXPIRED","pending_buy":"0",
      "pending_sell":"0","long_band":"0.1","short_band":"0.1","halted":false,"available":true,"alarm":false}'::jsonb)
  AND d.generation=p.generation AND d.sequence_no>=p.sequence_no
),
sent AS (
 SELECT a.*,w.at_us AS written_us,o.sending_at,o.in_flight,h.held,h.spent,c.stock_revision,
   q.due_us,q.closed,q.manual,q.attempt
 FROM eligible a
 JOIN wire w ON w.seq=a.seq
 JOIN venue_orders o ON (o.entity_id,o.id,o.plan_id)=(a.entity_id,a.order_id,a.plan_id)
 JOIN hedge_holds h ON (h.entity_id,h.plan_id,h.asset)=(a.entity_id,a.plan_id,a.spent_asset)
 JOIN hedge_dispatch_cuts c ON (c.entity_id,c.plan_id,c.asset)=(h.entity_id,h.plan_id,h.asset)
 JOIN hedge_recovery_queue q ON (q.entity_id,q.order_id)=(o.entity_id,o.id)
 LEFT JOIN pending_hedges n ON (n.entity_id,n.plan_id)=(o.entity_id,o.plan_id)
 WHERE (o.venue,o.venue_account,o.pair,o.client_order_id,o.side,o.quantity,o.limit_price,o.inventory_account,o.trading_account)
       =('alpha','demo','BTC/USDT',a.client_order_id,a.side,a.qty,a.price,'inventory','desk')
  AND o.task_id IS NULL AND o.external_id=a.remote AND o.filled=a.fill AND o.in_flight=a.qty-a.fill
  AND o.state=CASE WHEN a.fill=a.qty THEN 'FILLED' ELSE 'PARTIAL' END
  AND extract(epoch FROM o.sending_at)*1000000 BETWEEN a.claimed_us AND a.deadline_us-1
  AND w.at_us>=extract(epoch FROM o.sending_at)*1000000 AND w.at_us<a.deadline_us
  AND w.digest=encode(sha256(convert_to(concat_ws('|',o.venue,o.venue_account,o.pair,o.client_order_id,
     o.side,trim_scale(o.quantity)::text,trim_scale(o.limit_price)::text,w.at_us),'UTF8')),'hex')
  AND (h.venue,h.venue_account)=('alpha','demo') AND c.stock_revision=h.stock_revision
  AND h.original=a.qty*a.unit_cost AND h.held=o.in_flight*a.unit_cost AND h.spent=a.fill*a.unit_cost
  AND h.held+h.spent=h.original AND q.closed=(a.fill=a.qty) AND q.manual=(a.fill<a.qty)
  AND q.attempt=a.tries
  AND ((o.in_flight=0 AND n.plan_id IS NULL) OR (o.in_flight>0 AND n.instrument=o.pair
    AND n.side=o.side AND n.pending=o.in_flight AND q.due_us>(SELECT now_us FROM stage)))
),
attempts AS (
 SELECT x.*,p.attempt AS turn,p.worker,p.started_us,z.next_us AS retry_us,z.recorded_at,
   r.id AS report_id,r.received_at,r.proof_hash,r.outcome,r.evidence_ref,
   lag(z.next_us) OVER(PARTITION BY x.order_id ORDER BY p.attempt) AS prior_retry
 FROM sent x JOIN hedge_probes p ON (p.entity_id,p.order_id)=(x.entity_id,x.order_id)
 JOIN hedge_probe_results z ON z.probe_id=p.id
 JOIN hedge_reports r ON (r.entity_id,r.order_id,r.id)=(p.entity_id,p.order_id,z.report_id)
 WHERE p.attempt<=x.tries AND p.lease_us=p.started_us+3000000
  AND p.worker=CASE WHEN p.attempt=1 THEN 'wheel-1' ELSE 'wheel-2' END
  AND p.started_us>=least(x.deadline_us,x.claimed_us+500000)
  AND extract(epoch FROM r.received_at)*1000000>=p.started_us AND r.received_at<=z.recorded_at
  AND extract(epoch FROM z.recorded_at)*1000000 BETWEEN p.started_us AND p.lease_us-1
  AND z.next_us-CASE p.attempt WHEN 1 THEN 4000000 WHEN 2 THEN 8000000 ELSE 16000000 END
      BETWEEN extract(epoch FROM r.received_at)*1000000 AND extract(epoch FROM z.recorded_at)*1000000
  AND z.manual=(p.attempt=3) AND (p.attempt<>x.tries OR x.due_us=z.next_us)
  AND r.actor=p.worker AND r.channel='QUERY' AND r.evidence_ref='probe:'||p.id
  AND r.input_seq=0 AND r.trusted_seq=0 AND NOT r.review
  AND CASE WHEN x.miss AND p.attempt=1 THEN
    z.reason='NO_EVIDENCE' AND (r.outcome,r.reason,r.remote_id,r.announced,r.booked,r.applied_state,r.terminal)
      =('VERIFY','NO_EVIDENCE','',0,0,'','')
  ELSE z.reason='RECEIVED' AND r.remote_id=x.remote AND r.announced=x.fill AND r.booked=x.fill
    AND r.applied_state=CASE WHEN x.qty=x.fill THEN 'FILLED' ELSE 'PARTIAL' END
    AND r.terminal=CASE WHEN x.qty=x.fill THEN 'FILLED' ELSE '' END
    AND CASE WHEN p.attempt=3 THEN r.outcome='DUPLICATE' AND r.reason='UNCHANGED'
             ELSE r.outcome='APPLIED' AND r.reason='CONFIRMED' END
  END
),
fills AS (
 SELECT a.*,f.id AS fill_id,f.executed_at,z.journal_id,l.quantity AS delta,l.counter_value,l.net,l.open_cost,l.average
 FROM attempts a JOIN venue_fills f ON (f.entity_id,f.order_id)=(a.entity_id,a.order_id)
 JOIN external_fill_proofs link ON (link.entity_id,link.order_id,link.trade_id,link.evidence_ref)=
    (f.entity_id,f.order_id,f.trade_id,a.evidence_ref)
 JOIN hedge_fill_costs c ON (c.entity_id,c.fill_id)=(f.entity_id,f.id)
 JOIN risk_events e ON (e.entity_id,e.id,e.kind,e.reference)=(c.entity_id,c.risk_event_id,'VENUE',f.id::text)
 JOIN risk_legs l ON (l.entity_id,l.event_id,l.revision)=(e.entity_id,e.id,a.rev+1)
 JOIN position_events z ON (z.entity_id,z.venue_fill_id)=(f.entity_id,f.id)
 JOIN hedge_tasks t ON (t.entity_id,t.position_id)=(z.entity_id,z.id)
 JOIN hedge_stock_debits b ON (b.entity_id,b.plan_id,b.asset)=(a.entity_id,a.plan_id,a.spent_asset)
 WHERE a.outcome='APPLIED' AND f.trade_id=a.remote||'-1' AND f.quantity=a.fill AND f.price=a.price
  AND extract(epoch FROM f.executed_at)*1000000>=a.written_us
  AND extract(epoch FROM f.executed_at)*1000000<=
       (SELECT started_us FROM attempts first_try WHERE first_try.order_id=a.order_id AND first_try.turn=1)
  AND c.asset='' AND c.fee=0 AND e.confirmed_us=extract(epoch FROM f.executed_at)*1000000
  AND z.asset='BTC' AND t.asset='BTC' AND z.delta=l.quantity AND l.instrument='BTC/USDT'
  AND l.quantity=CASE a.side WHEN 'BUY' THEN a.fill ELSE -a.fill END AND l.price=a.price
  AND l.counter_value=-l.quantity*l.price AND l.fee=0 AND l.fee_currency=''
  AND l.net=CASE WHEN a.fill<a.qty THEN -0.03 ELSE 0 END AND l.realized=a.realized
  AND l.average=CASE WHEN a.fill<a.qty THEN 70070 ELSE 0 END AND l.open_cost=abs(l.net)*l.average
  AND b.observed_revision=a.stock_revision AND b.before_debit=a.before_spend AND b.debit=a.spent
  AND b.spent=a.spent AND NOT b.refresh_required
)
"""

_ACCOUNTS = """
dims(label,category,owner_key,subaccount) AS (VALUES
 ('inventory','VENUE','alpha','demo'),('desk','TRADING','issuer','main'),
 ('expense','FEE','issuer','main'),('capital','EQUITY','issuer','main'),
 ('settle','CLIENT','client','SETTLEMENT'),('pending','CLIENT','client','UNALLOCATED'),
 ('internal-settle','CLIENT','internal','SETTLEMENT'),('internal-pending','CLIENT','internal','UNALLOCATED')),
accounts AS (
 SELECT d.label,a.entity_id,a.id,a.account_key,a.currency,a.balance
 FROM ledger_accounts a JOIN dims d USING(category,owner_key,subaccount)
 WHERE a.entity_id='issuer' AND a.registry_active AND a.currency IN ('BTC','USDT')
  AND CASE WHEN a.category='CLIENT' THEN a.account_key ~ '^A-[a-f0-9]{40}$' ELSE a.account_key=d.label END
),
seed AS (SELECT * FROM execution_controls WHERE revision=1),
opening AS (SELECT * FROM journals WHERE event_kind='OPENING'),
dimensions AS (SELECT label,id,entity_id,account_key,currency FROM accounts)
"""

# Preserve journal identity in both directions of the multiset comparison.
# Two opposite client trades can otherwise conceal wrong or omitted postings.
_BOOKS = """
expected_lines(kind,ref,purpose,actor,n,label,currency,side,amount) AS (
 SELECT 'OPENING','local-'||sym,'local-demo','local-importer',2,label,sym,side,amount
 FROM (VALUES ('BTC',2),('USDT',200000)) x(sym,amount)
 CROSS JOIN (VALUES ('inventory','D'),('capital','C')) y(label,side)
 UNION ALL
 SELECT 'CLIENT_TRADE',c.trade_id::text,'exchange','buyer',4,a.label,a.sym,
   CASE WHEN (c.side='BUY')=a.debit_if_buy THEN 'D' ELSE 'C' END,
   CASE a.sym WHEN 'BTC' THEN c.qty ELSE c.cash END
 FROM customers c CROSS JOIN (VALUES ('settle','BTC',false),('desk','BTC',true),
  ('settle','USDT',true),('desk','USDT',false)) a(label,sym,debit_if_buy)
 UNION ALL
 SELECT 'VENUE_FILL','venue:'||f.fill_id,'spot',f.worker,4,a.label,a.sym,
   CASE WHEN (f.side='BUY')=a.debit_if_buy THEN 'D' ELSE 'C' END,
   CASE a.sym WHEN 'BTC' THEN f.fill ELSE f.fill*f.price END
 FROM fills f CROSS JOIN (VALUES ('inventory','BTC',true),('desk','BTC',false),
  ('inventory','USDT',false),('desk','USDT',true)) a(label,sym,debit_if_buy)
),
actual_lines AS (
 SELECT j.event_kind,j.reference,j.purpose,a.actor,j.line_count,d.label,e.currency,e.side,e.amount
 FROM journals j JOIN audit_events a ON (a.entity_id,a.journal_id)=(j.entity_id,j.id)
 JOIN entries e ON (e.entity_id,e.journal_id,e.line_count)=(j.entity_id,j.id,j.line_count)
 JOIN accounts d ON (d.entity_id,d.account_key,d.currency)=(e.entity_id,e.account_key,e.currency)
 WHERE j.reverses_journal_id IS NULL AND (j.event_kind='OPENING' OR
   EXISTS(SELECT FROM client_legs t WHERE t.journal_id=j.id AND j.event_kind='CLIENT_TRADE' AND j.reference=t.trade_id::text) OR
   EXISTS(SELECT FROM fills f WHERE f.journal_id=j.id AND j.event_kind='VENUE_FILL' AND j.reference='venue:'||f.fill_id))
),
stock AS (
 SELECT i.*,a.balance,
    least(a.balance,i.available)-coalesce((SELECT sum(held) FROM sent x WHERE x.spent_asset=i.asset),0) AS ceiling
 FROM hedge_inventory i JOIN accounts a ON (a.entity_id,a.account_key,a.currency)=(i.entity_id,i.ledger_key,i.asset)
 CROSS JOIN stage s
 WHERE (i.entity_id,i.venue,i.venue_account,i.ledger_key)=('issuer','alpha','demo','inventory')
  AND i.expires_us=i.observed_us+60000000 AND i.observed_us<=s.now_us AND i.expires_us>s.now_us
  AND NOT i.refresh_required
  AND CASE WHEN s.mode='partial' THEN
     (SELECT i.revision=x.stock_revision AND i.observed_us<=x.claimed_us AND x.deadline_us<=i.expires_us FROM sent x)
  ELSE NOT EXISTS(SELECT FROM fills f WHERE i.revision<=f.stock_revision
                       OR i.observed_us<=extract(epoch FROM f.received_at)*1000000) END
)
"""

_EMPTY = """hedge_blocks hedge_withdrawals hedge_review_accounts external_proofs
ops_commands ops_receipts cash_evidence settlement_actions registry_movements ops_movements
ops_cash_proofs ops_movement_proofs ops_movement_reversals ops_correction_proofs
ops_movement_correction_proofs deposit_lots""".split()


def _counts(case):
    n, h, q = case.customers, case.orders, case.queries
    partial = int(case.mode == "partial")
    counts = dict(ledger_accounts=16, journals=2+n+h, entries=4+4*(n+h), audit_events=2+2*n+h,
                  customer_trades=n, order_quotes=n, quote_usage=n, order_receipts=n, order_intents=n,
                  trading_audit=2*n+int(case.mode != "auto"), obligations=n, capacity_holds=n, capacity_usage=2,
                  budget_claims=n, budget_decisions=n, positions=1, risk_events=n+h, risk_legs=n+h,
                  position_events=n+h, hedge_tasks=n+h, hedge_inventory=2, hedge_plans=h,
                  hedge_holds=h, hedge_dispatches=h, hedge_dispatch_cuts=h, venue_orders=h,
                  hedge_send_slots=int(h > 0), hedge_recovery_queue=h, pending_hedges=partial,
                  venue_fills=h, external_fill_proofs=h, hedge_fill_costs=h, hedge_stock_debits=h, hedge_reports=q,
                  hedge_probes=q, hedge_probe_results=q, execution_controls=1+partial, execution_acks=partial)
    return " AND ".join([f"(SELECT count(*)={v} FROM {t})" for t, v in counts.items()] +
                        [f"NOT EXISTS(SELECT FROM {t})" for t in _EMPTY])


# An unresolved partial keeps the prior observed base ceiling. The ledger
# reflects the acquired asset, but no post-disconnect wallet credit is assumed.
_RESULTS = """
 (SELECT count(*)=s.n AND count(DISTINCT client_id)=s.n FROM customers),
 (SELECT count(*)=s.n AND count(DISTINCT hold_id)=s.n AND count(DISTINCT journal_id)=s.n FROM bound)
 AND (SELECT count(*)=1 FROM capacity_usage WHERE entity_id='issuer' AND institution_id='client' AND currency='USD'
       AND used=(SELECT sum(held) FROM customers))
 AND (SELECT count(*)=1 FROM capacity_usage WHERE entity_id='issuer' AND institution_id='internal' AND used=0)
 AND NOT EXISTS(SELECT FROM daily_limits d WHERE d.entity_id<>'issuer' OR d.consumed IS DISTINCT FROM
      (SELECT sum(held) FROM bound b WHERE b.business_day=d.business_day)),
 (SELECT count(*) FROM actual_lines)=(SELECT count(*) FROM entries)
 AND NOT EXISTS(SELECT * FROM actual_lines EXCEPT ALL SELECT * FROM expected_lines)
 AND NOT EXISTS(SELECT * FROM expected_lines EXCEPT ALL SELECT * FROM actual_lines)
 AND NOT EXISTS(SELECT FROM entries GROUP BY journal_id,currency HAVING sum(CASE side WHEN 'D' THEN amount ELSE -amount END)<>0),
 (SELECT count(*)=16 AND count(DISTINCT account_key)=8 AND count(DISTINCT (label,currency))=16 FROM accounts)
 AND NOT EXISTS(SELECT FROM accounts GROUP BY label HAVING count(DISTINCT account_key)<>1)
 AND NOT EXISTS(SELECT FROM accounts a WHERE a.balance<>coalesce((SELECT sum(CASE side WHEN 'D' THEN amount ELSE -amount END)
     FROM entries e WHERE (e.entity_id,e.account_key,e.currency)=(a.entity_id,a.account_key,a.currency)),0)),
 (SELECT count(*)=s.n AND count(DISTINCT rev)=s.n FROM client_legs)
 AND (SELECT count(*)=2*s.orders FROM risk_actions WHERE reason='ELIGIBLE')
 AND (SELECT count(*)=s.orders FROM eligible)
 AND NOT EXISTS(SELECT FROM client_legs x JOIN client_legs y ON x.i=1 AND y.i=2
        WHERE y.filled_us>=x.filled_us+8000000 OR y.net<>0)
 AND NOT EXISTS(SELECT FROM client_legs c JOIN fills f ON c.i=5 AND f.seq=1
        WHERE c.filled_us<extract(epoch FROM f.recorded_at)*1000000),
 (SELECT count(*)=s.orders AND count(DISTINCT seq)=s.orders FROM sent)
 AND NOT EXISTS(SELECT FROM sent x JOIN sent y ON x.seq=1 AND y.seq=2
     WHERE y.claimed_us<x.next_us OR y.stock_revision<=x.stock_revision)
 AND NOT EXISTS(SELECT FROM hedge_send_slots t WHERE (t.entity_id,t.venue,t.venue_account)<>('issuer','alpha','demo')
       OR t.next_us IS DISTINCT FROM (SELECT max(next_us) FROM sent)),
 (SELECT count(*)=s.queries AND count(DISTINCT report_id)=s.queries FROM attempts)
 AND NOT EXISTS(SELECT FROM attempts WHERE turn>1 AND (prior_retry IS NULL OR started_us<prior_retry))
 AND NOT EXISTS(SELECT FROM attempts a JOIN attempts b ON a.order_id=b.order_id AND a.turn=2 AND b.turn=3
    WHERE a.proof_hash<>b.proof_hash),
 (SELECT count(*)=s.orders AND count(DISTINCT seq)=s.orders FROM fills),
 (SELECT count(*)=1 FROM positions x WHERE (x.entity_id,x.instrument)=('issuer','BTC/USDT')
   AND x.revision=s.n+s.orders AND x.net=(SELECT sum(delta) FROM position_events)
   AND x.net=-(SELECT balance FROM accounts WHERE label='desk' AND currency='BTC')
   AND x.net+coalesce((SELECT sum(CASE side WHEN 'BUY' THEN pending ELSE -pending END) FROM pending_hedges),0)=0
   AND (x.net,x.average,x.realized,x.open_cost)=(SELECT net,average,realized,open_cost FROM risk_legs
       WHERE entity_id=x.entity_id AND instrument=x.instrument AND revision=x.revision)
   AND CASE WHEN s.mode='partial' THEN
      x.net=-0.03 AND x.lots=(SELECT jsonb_build_array(jsonb_build_object('ID',fill_id,'Opened',filled_us,
                'Due',filled_us+8000000,'Quantity','0.03')) FROM customers)
    ELSE x.net=0 AND x.lots='[]'::jsonb END),
 (SELECT count(*)=2 AND count(DISTINCT revision)=1 AND count(DISTINCT observed_us)=1 AND bool_and(
    balance=CASE asset WHEN 'BTC' THEN 2+coalesce((SELECT sum(delta) FROM fills),0)
                ELSE 200000+coalesce((SELECT sum(counter_value) FROM fills),0) END
    AND (CASE WHEN s.mode='partial' AND asset='BTC' THEN available=2 ELSE available=balance END)
    AND (CASE WHEN s.mode='partial' AND asset='USDT' THEN ceiling=196500 ELSE ceiling=available END)
   ) FROM stock),
 (s.mode='auto' OR (SELECT count(*)=1 FROM trading_audit t
   JOIN order_quotes o ON (o.entity_id,o.institution_id,o.subject_id,o.actor,o.channel,o.auth_revision)
       =(t.entity_id,t.institution_id,t.subject_id,t.actor,t.channel,t.auth_revision)
   JOIN attempts m ON m.turn=1 JOIN attempts f ON f.turn=2
   WHERE t.event='REJECT_NO_QUOTE' AND encode(sha256(convert_to(t.reference,'UTF8')),'hex')=s.refusal
     AND t.recorded_at>=m.recorded_at
     AND extract(epoch FROM t.recorded_at)*1000000<f.started_us
     AND NOT EXISTS(SELECT FROM execution_controls c WHERE c.halted
       AND c.changed_us<extract(epoch FROM t.recorded_at)*1000000))),
 (SELECT count(*)=1 FROM seed WHERE entity_id='issuer' AND command_id='initialize' AND actor='local-importer'
    AND NOT halted AND writer<>'' AND reason='' AND required=ARRAY['simulation-1'] AND expected=0
    AND changed_us<=(SELECT min(filled_us) FROM customers))
 AND (s.mode<>'partial' OR (SELECT count(*)=1 FROM execution_controls c JOIN execution_acks a USING(entity_id,revision)
   JOIN attempts m ON m.turn=1 JOIN attempts f ON f.turn=2
   WHERE c.entity_id='issuer' AND c.revision=2 AND c.halted AND c.writer='' AND c.actor='dealer'
     AND c.command_id='hedge-stop' AND c.reason='TRADER_STOP' AND c.required=ARRAY['simulation-1']
     AND a.node_id='simulation-1' AND extract(epoch FROM m.recorded_at)*1000000<=c.changed_us
     AND c.changed_us<=a.ack_us AND a.ack_us<=f.started_us
     AND NOT EXISTS(SELECT FROM hedge_dispatches WHERE claimed_us>=c.changed_us)))
"""


def _query(case, digests, wires=(), refusal=""):
    app.require(case in _CASES.values() and len(digests) == case.customers and
                all(type(d) is str and ledger._HASH.fullmatch(d) for d in digests), _READ)
    app.require(type(wires) is tuple and len(wires) == case.orders and type(refusal) is str and
                (refusal == "" if case.mode == "auto" else ledger._HASH.fullmatch(refusal)), _READ)
    cuts = []
    for index, (seq, at, tag) in enumerate(wires, 1):
        app.require(seq == index, _READ)
        cuts.append(wire_values(dict(writes=seq, writeUs=at, writeHash=tag)))
    observed = "VALUES " + ",".join(cuts) if cuts else "SELECT 0,0::bigint,''::text WHERE false"
    values = ",".join("'" + d + "'" for d in digests)
    seed = ledger._digest("seed", "opening", "dimensions", "trading_policies")
    return f"""WITH stage AS (
 SELECT '{case.mode}'::text AS mode,{case.customers} AS n,{case.orders} AS orders,{case.queries} AS queries,
   ARRAY[{values}] AS hashes,
   '{refusal}'::text AS refusal,(extract(epoch FROM statement_timestamp())*1000000)::bigint AS now_us),
 wire(seq,at_us,digest) AS ({observed}),
 {_ACCOUNTS},{_CUSTOMER},{_HEDGES},{_BOOKS}
SELECT json_build_array((SELECT system_identifier::text FROM pg_control_system()),{seed},
   ({_counts(case)}),{_RESULTS}) FROM stage s;
"""
