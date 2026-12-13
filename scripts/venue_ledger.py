"""Read-only T43 spot witnesses on the exact private cluster of the customer receipt."""
from dataclasses import dataclass
import json

import local_demo as app
import material_ledger as ledger


@dataclass(repr=False)
class _State:
    run: ledger._Run
    stage: int = 0
    stock_fresh: bool = False
    dispatch: str = ""
    observation: str = ""
    proof: str = ""
    booked: str = ""


# Settlement remains open throughout. Reuse the complete customer account,
# journal and obligation definitions, then extend only the four venue legs.
_BOOKS = """
dimensions AS (SELECT id,entity_id,label,account_key,currency FROM expected_accounts),
wanted AS (
 SELECT * FROM expected_lines
 UNION ALL SELECT 'VENUE_FILL','VENUE_FILL','spot','finance',x.*
 FROM (VALUES ('inventory','BTC','D',0.02),('desk','BTC','C',0.02),
              ('desk','USDT','D',1400),('inventory','USDT','C',1400)) x
 WHERE (SELECT booked FROM stage)
),
books AS (
 SELECT (SELECT count(*)=16 AND count(DISTINCT label)=8 AND count(DISTINCT account_key)=8
         FROM expected_accounts)
 AND NOT EXISTS(SELECT FROM expected_accounts GROUP BY label HAVING count(DISTINCT account_key)<>1)
 AND NOT EXISTS(SELECT FROM expected_accounts a WHERE a.balance<>
   (SELECT coalesce(sum(CASE e.side WHEN 'D' THEN e.amount ELSE -e.amount END),0) FROM entries e
    WHERE (e.entity_id,e.account_key,e.currency)=(a.entity_id,a.account_key,a.currency)))
 AND (SELECT count(*) FROM actual_lines)=(SELECT count(*) FROM entries)
 AND NOT EXISTS(SELECT * FROM actual_lines EXCEPT ALL SELECT * FROM wanted)
 AND NOT EXISTS(SELECT * FROM wanted EXCEPT ALL SELECT * FROM actual_lines)
 AND NOT EXISTS(SELECT FROM entries GROUP BY journal_id,currency
                HAVING sum(CASE WHEN side='D' THEN amount ELSE -amount END)<>0)
 AND (SELECT bound FROM trade_check) AS ok
),
customer_leg AS (
 SELECT l.* FROM risk_events e JOIN risk_legs l ON (l.entity_id,l.event_id)=(e.entity_id,e.id)
 JOIN order_receipts r ON (r.entity_id,r.fill_id)=(e.entity_id,e.id)
 JOIN position_events z ON (z.entity_id,z.customer_trade_id)=(r.entity_id,r.trade_id)
 JOIN hedge_tasks t ON (t.entity_id,t.position_id)=(z.entity_id,z.id)
 JOIN obligations b ON (b.entity_id,b.trade_id)=(r.entity_id,r.trade_id)
 WHERE e.entity_id='issuer' AND e.kind='CLIENT' AND e.reference=:'trade' AND e.id=:'fill'::bigint
   AND r.trade_id=:'trade'::bigint AND r.filled_us=e.confirmed_us AND l.instrument='BTC/USDT'
   AND l.revision=1 AND l.quantity=-0.05 AND l.price=70070 AND l.counter_value=3503.5
   AND l.net=-0.05 AND l.average=70070 AND l.open_cost=3503.5 AND l.realized=0 AND l.fee=0
   AND t.asset='BTC' AND z.asset='BTC' AND z.delta=l.quantity AND z.journal_id=b.journal_id
   AND z.hold_id=b.hold_id
)
"""

# A committed claim is not proof of a network attempt. The private simulator
# separately witnesses exactly one write and the empty first lookup.
_DISPATCH = """
orders AS (
 SELECT o.entity_id,o.id,o.plan_id,o.client_order_id,o.quantity,o.limit_price,o.created_at,o.sending_at
 FROM venue_orders o
),
observations AS (
 SELECT i.entity_id,i.venue,i.venue_account,i.asset,i.ledger_key,i.revision,i.observed_us,i.expires_us
 FROM hedge_inventory i
),
dispatched AS (
 SELECT o.entity_id,o.id AS order_id,p.id AS plan_id,d.claimed_us,d.deadline_us,c.stock_revision,
        h.held,h.spent,o.sending_at
 FROM customer_leg l JOIN hedge_plans p
   ON (p.entity_id,p.instrument,p.position_revision)=(l.entity_id,l.instrument,l.revision)
 JOIN hedge_dispatches d ON (d.entity_id,d.plan_id)=(p.entity_id,p.id)
 JOIN hedge_dispatch_cuts c ON (c.entity_id,c.plan_id)=(p.entity_id,p.id)
 JOIN hedge_holds h ON (h.entity_id,h.plan_id,h.asset)=(p.entity_id,p.id,c.asset)
 JOIN venue_orders o ON (o.entity_id,o.plan_id,o.id)=(p.entity_id,p.id,d.order_id)
 JOIN pending_hedges n ON (n.entity_id,n.plan_id)=(p.entity_id,p.id)
 JOIN hedge_recovery_queue q ON (q.entity_id,q.order_id)=(o.entity_id,o.id)
 JOIN risk_actions a ON a.id=d.action_id AND a.entity_id=p.entity_id
 CROSS JOIN stage s
 WHERE p.trigger_ref='demo-only' AND p.venue='alpha' AND p.venue_account='demo'
   AND p.client_order_id='H-'||left(encode(sha256(convert_to(p.entity_id,'UTF8')||decode('00','hex')||
         convert_to(p.instrument,'UTF8')||decode('00','hex')||convert_to(p.trigger_ref,'UTF8')),'hex'),34)
   AND p.fee_rate=0 AND p.fee_cap=0 AND p.fee_basis='QUOTE' AND p.quantity=0.05 AND p.limit_price=70000
   AND p.side='BUY' AND p.trading_account='desk' AND p.inventory_account='inventory' AND p.expense_account='expense'
   AND a.reason='ELIGIBLE' AND a.revision=l.revision AND a.instrument=l.instrument
   AND a.config_revision=p.config_revision AND d.claimed_us=a.at_us AND d.claimed_us>=p.planned_us
   AND extract(epoch FROM o.sending_at)*1000000 BETWEEN d.claimed_us AND d.deadline_us-1
   AND (o.venue,o.venue_account,o.pair,o.client_order_id,o.side,o.quantity,o.limit_price,o.inventory_account,o.trading_account)
       =(p.venue,p.venue_account,p.instrument,p.client_order_id,p.side,p.quantity,p.limit_price,p.inventory_account,p.trading_account)
   AND o.state=CASE WHEN s.booked THEN 'PARTIAL' ELSE 'SENDING' END
   AND o.external_id IS NOT DISTINCT FROM CASE WHEN s.booked THEN 'sim-39-1' END
   AND o.filled=s.fill_qty AND o.in_flight=0.05-s.fill_qty
   AND n.pending=o.in_flight AND n.instrument=o.pair AND n.side=o.side
   AND h.asset='USDT' AND h.original=p.quantity*p.limit_price AND h.stock_revision=c.stock_revision
   AND h.held=n.pending*p.limit_price AND h.spent=s.fill_qty*70000 AND h.held+h.spent=3500
   AND NOT q.closed AND NOT q.manual AND q.attempt=0 AND q.due_us=least(d.deadline_us,d.claimed_us+500000)
),
stock AS (
 SELECT i.*,a.balance,least(a.balance,i.available)-CASE WHEN i.asset='USDT' THEN coalesce(d.held,0) ELSE 0 END AS ceiling
 FROM hedge_inventory i JOIN ledger_accounts a
   ON (a.entity_id,a.account_key,a.currency)=(i.entity_id,i.ledger_key,i.asset)
 LEFT JOIN dispatched d ON d.entity_id=i.entity_id
 CROSS JOIN stage s
 WHERE i.entity_id='issuer' AND i.venue='alpha' AND i.venue_account='demo' AND i.ledger_key='inventory'
  AND i.asset IN ('USDT','BTC') AND i.expires_us=i.observed_us+60000000 AND NOT i.refresh_required
  AND i.observed_us<=s.now_us AND (s.step=0 OR
    (s.step<4 AND i.revision=d.stock_revision AND i.observed_us<=d.claimed_us AND d.deadline_us<=i.expires_us) OR
    (s.step=4 AND i.revision>d.stock_revision AND i.observed_us>
       (SELECT extract(epoch FROM received_at)*1000000 FROM hedge_reports)))
),
verified AS (
 SELECT p.*,d.plan_id,d.claimed_us FROM external_proofs p JOIN dispatched d USING(entity_id,order_id)
 WHERE p.verifier='local-venue' AND p.proof_ref='verified-partial' AND p.observed_version=0
  AND p.evidence @> '{"Remote":"sim-39-1","Status":"PARTIAL","Filled":"0.02","Reason":"",
       "Trades":[{"ID":"sim-39-1-1","Qty":"0.02","Price":"70000","Fee":"0","Asset":""}]}'::jsonb
  AND jsonb_array_length(p.evidence->'Trades')=1
  AND p.evidence->'AtUS'=p.evidence#>'{Trades,0,AtUS}'
  AND jsonb_typeof(p.evidence->'AtUS')='number'
  AND (p.evidence->>'AtUS')::bigint BETWEEN d.claimed_us AND extract(epoch FROM p.verified_at)*1000000
)
"""

_RESULT = """
 (SELECT count(*)=1 FROM verified v
  JOIN hedge_reports r USING(entity_id,order_id)
  JOIN venue_fills f USING(entity_id,order_id)
  JOIN external_fill_proofs link USING(entity_id,order_id,trade_id)
  JOIN hedge_fill_costs c ON c.entity_id=f.entity_id AND c.fill_id=f.id
  JOIN risk_events e ON e.entity_id=c.entity_id AND e.id=c.risk_event_id
  JOIN risk_legs l ON l.entity_id=e.entity_id AND l.event_id=e.id
  JOIN position_events z ON z.entity_id=f.entity_id AND z.venue_fill_id=f.id
  JOIN hedge_tasks t ON t.entity_id=z.entity_id AND t.position_id=z.id
  JOIN posting j ON j.entity_id=z.entity_id AND j.id=z.journal_id
  JOIN hedge_stock_debits b ON b.entity_id=v.entity_id AND b.plan_id=v.plan_id
  JOIN hedge_dispatch_cuts cut ON (cut.entity_id,cut.plan_id,cut.asset)=(b.entity_id,b.plan_id,b.asset)
  WHERE r.actor='finance' AND r.actor<>v.verifier AND r.evidence_ref=v.proof_ref AND link.evidence_ref=v.proof_ref
    AND r.channel='MANUAL' AND r.outcome='APPLIED' AND r.reason='CONFIRMED' AND NOT r.review
    AND r.input_seq=0 AND r.trusted_seq=0 AND r.announced=0.02 AND r.booked=0.02 AND r.applied_state='PARTIAL' AND r.terminal=''
    AND r.remote_id=v.evidence->>'Remote' AND f.trade_id=v.evidence#>>'{Trades,0,ID}'
    AND f.quantity=0.02 AND f.price=70000 AND f.executed_at<=v.verified_at AND v.verified_at<=r.received_at
    AND extract(epoch FROM f.executed_at)*1000000=(v.evidence->>'AtUS')::bigint
    AND c.asset='' AND c.fee=0 AND e.kind='VENUE' AND e.reference=f.id::text
    AND e.confirmed_us=(v.evidence->>'AtUS')::bigint AND l.instrument=f.pair AND l.revision=2
    AND l.quantity=0.02 AND l.price=70000 AND l.counter_value=-1400 AND l.fee=0 AND l.fee_currency=''
    AND l.net=-0.03 AND l.open_cost=2102.1 AND l.average=70070 AND l.realized=1.4
    AND z.delta=l.quantity AND z.asset='BTC' AND t.asset='BTC' AND j.event_kind='VENUE_FILL'
    AND j.reference='venue:'||f.id::text AND j.actor=r.actor AND j.line_count=4
    AND b.asset='USDT' AND b.observed_revision=cut.stock_revision AND b.before_debit=200000
    AND b.debit=1400 AND b.spent=1400 AND NOT b.refresh_required)
 AND (SELECT count(*)=1 FROM ops_commands c JOIN ops_receipts a
    ON (c.entity_id,c.id)=(a.entity_id,a.command_id)
  JOIN hedge_reports r ON r.entity_id=c.entity_id AND r.actor=c.actor
  WHERE c.action='EXTERNAL_REVIEW' AND c.actor='finance' AND a.global_access
    AND a.receipt->>'operationId'=c.operation_id AND a.receipt#>>'{audit,operationId}'=c.operation_id
    AND a.receipt#>>'{audit,resourceId}'='H-'||r.order_id AND a.receipt#>>'{audit,version}'=(r.id+1)::text
    AND a.receipt#>>'{current,externalId}'='H-'||r.order_id AND a.receipt#>>'{current,revision}'=(r.id+1)::text
    AND a.receipt @> '{"status":"APPLIED","audit":{"kind":"EXTERNAL_REVIEW","actor":"finance",
          "oldValue":"UNVERIFIED","newValue":"OPEN"},"current":{"venue":"alpha","account":"demo",
          "pair":"BTC/USDT","side":"BUY","state":"OPEN","requested":"0.05","confirmed":"0.02",
          "held":"0.03","released":"0","proof":"","sendable":null,"reason":"CONFIRMED",
          "fills":[{"fillId":"sim-39-1-1","quantity":"0.02","price":"70000","proof":"verified-partial"}]}}'::jsonb
    AND jsonb_array_length(a.receipt#>'{current,fills}')=1)
"""

_POSITION = """
 (SELECT count(*)=1 FROM customer_leg)
 AND (SELECT count(*)=1 FROM positions x WHERE x.entity_id='issuer' AND x.instrument='BTC/USDT'
  AND x.revision=CASE WHEN s.booked THEN 2 ELSE 1 END AND x.net=-0.05+s.fill_qty
  AND x.average=70070 AND x.open_cost=-x.net*x.average AND x.realized=70*s.fill_qty
  AND jsonb_array_length(x.lots)=1 AND x.lots#>>'{0,ID}'=:'fill'
  AND x.lots#>>'{0,Quantity}'=trim_scale(-x.net)::text
  AND x.net=(SELECT sum(delta) FROM position_events)
  AND x.net=-(SELECT balance FROM expected_accounts WHERE label='desk' AND currency='BTC')
  AND (s.step=0 OR x.net+(SELECT sum(pending) FROM pending_hedges)=0))
"""

# Local ceiling only. Stale stock is not usable, even if the numbers match.
# Before the first independent post-booking sample, acquired BTC has not
# yet raised the pre-trade ceiling of two. USDT holds are deducted once.
_STOCK = """
 (SELECT count(*)=2 AND count(DISTINCT revision)=1 AND count(DISTINCT observed_us)=1
    AND bool_and(CASE asset WHEN 'USDT' THEN available=200000-s.fill_qty*70000 AND balance=available
        AND ceiling=CASE WHEN s.step=0 THEN 200000 ELSE 196500 END
       ELSE balance=2+s.fill_qty AND available=CASE WHEN s.step=4 THEN 2.02 ELSE 2 END
        AND ceiling=available END) FROM stock)
"""

_EMPTY = """hedge_withdrawals hedge_review_accounts hedge_probes hedge_probe_results cash_evidence settlement_actions
registry_movements ops_movements ops_cash_proofs ops_movement_proofs ops_movement_reversals
ops_correction_proofs ops_movement_correction_proofs deposit_lots""".split()


def _counts(step):
    sent, proven, booked = int(step >= 1), int(step >= 2), int(step >= 3)
    counts = dict(ledger_accounts=16, journals=3+booked, entries=8+4*booked, audit_events=4+booked,
                  customer_trades=1, order_quotes=1, order_receipts=1, order_intents=1,
                  obligations=1, capacity_holds=1, daily_limits=1, budget_decisions=1, positions=1,
                  risk_events=1+booked, risk_legs=1+booked, position_events=1+booked, hedge_tasks=1+booked,
                  hedge_inventory=2, hedge_plans=sent, hedge_holds=sent, hedge_dispatches=sent,
                  hedge_dispatch_cuts=sent, venue_orders=sent, pending_hedges=sent, hedge_recovery_queue=sent,
                  external_proofs=proven, venue_fills=booked, hedge_fill_costs=booked, hedge_reports=booked,
                  hedge_stock_debits=booked, ops_commands=booked, ops_receipts=booked)
    return " AND ".join(f"(SELECT count(*)={n} FROM {table})" for table, n in counts.items()) + " AND " + \
        " AND ".join(f"NOT EXISTS(SELECT FROM {table})" for table in _EMPTY)


def _query(step):
    # Recompute the first-stage fingerprints over the same dimensions.
    original = ledger._digest("dimensions", "base_journals", "base_lines", "customer_trades", "order_receipts",
                              "order_intents", "obligations", "capacity_holds", "daily_limits")
    books = ledger._digest("ledger_accounts", "journals", "entries", "audit_events", "capacity_usage")
    dispatch = ledger._digest("hedge_plans", "hedge_dispatches", "hedge_dispatch_cuts", "orders")
    booked = ledger._digest("positions", "venue_orders", "venue_fills", "hedge_holds", "hedge_reports",
                            "hedge_stock_debits", "ledger_accounts", "journals", "entries", "audit_events",
                            "capacity_usage", "ops_commands", "ops_receipts")
    return f"""WITH stage AS (
 SELECT false AS closed,{step} AS step,{step}>=3 AS booked,
        CASE WHEN {step}>=3 THEN 0.02 ELSE 0 END AS fill_qty,
        (extract(epoch FROM statement_timestamp())*1000000)::bigint AS now_us),
 {ledger._BOOKS},{_BOOKS},{_DISPATCH}
SELECT json_build_array((SELECT system_identifier::text FROM pg_control_system()),
 {original},{books},{dispatch},{ledger._digest("observations")},{ledger._digest("external_proofs")},{booked},
 (SELECT bool_and(expires_us>s.now_us) FROM stock),
 ({_counts(step)}),(SELECT ok FROM books),({_POSITION}),({_STOCK}),
 (SELECT count(*)={int(step >= 1)} FROM dispatched),(SELECT count(*)={int(step >= 2)} FROM verified),
 ({_RESULT if step >= 3 else 'true'})) FROM stage s;
"""


def _read(state, step):
    app.require(type(state) is _State and state.stage == step, "外单见证阶段不符")
    run = state.run
    data = ledger._psql(run, _query(step))
    try:
        row = json.loads(data)
    except (ValueError, TypeError, RecursionError):
        raise app.LocalError("外单见证无效") from None
    app.require(type(row) is list and len(row) == 15, "外单见证无效")
    cluster, original, books, dispatch, observation, proof, booked, fresh = row[:8]
    app.require(cluster == run.cluster and original == run.original, "外单临时库或客户原件不符")
    app.require(all(type(x) is str and ledger._HASH.fullmatch(x) for x in row[1:7]), "外单摘要无效")
    for value, name in zip(row[8:], ("全库数量", "余额和借贷", "持仓", "库存", "派发和在途", "核查原件", "外单成交和回执")):
        app.require(value is True, "外单见证不符 " + name)
    app.require(type(fresh) is bool and (step != 4 or fresh), "缺少有效库存观察")
    app.require((books == run.ledger) == (step < 3), "外单入账时序不符")
    if step >= 2:
        app.require(dispatch == state.dispatch, "外单派发事实变更")
        app.require((observation == state.observation) == (step != 4), "库存观察代次不符")
        app.require((proof == state.proof) == (step != 2), "核查原件变更")
    if step == 4:
        app.require(booked == state.booked, "余额刷新重复记账")
    state.dispatch, state.observation, state.proof, state.booked = dispatch, observation, proof, booked
    state.stock_fresh, state.stage = fresh, step+1
    return state


def before(root, tools, receipt):
    return _read(_State(ledger.before(root, tools, receipt)), 0)


def pending(state):
    return _read(state, 1)


def verified(state):
    return _read(state, 2)


def final(state):
    return _read(state, 3)


def observed(state):
    return _read(state, 4)
