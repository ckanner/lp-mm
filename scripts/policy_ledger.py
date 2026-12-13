"""T43 read-only checks on one private rehearsal cluster. No DSN or raw evidence leaves it."""
from dataclasses import dataclass, replace
from datetime import datetime, timedelta
import json
from pathlib import Path
import re

import local_demo as app
import material_ledger as ledger


@dataclass(repr=False)
class _State:
    run: ledger._Run
    opening: str = ""
    prior: str = ""
    phase: int = 0


_EMPTY = """customer_trades order_intents order_receipts capacity_holds daily_limits budget_decisions
obligations settlement_actions cash_evidence ops_movements ops_movement_proofs ops_cash_proofs
registry_movements ops_movement_correction_proofs ops_correction_proofs deposit_lots risk_events
hedge_tasks hedge_plans hedge_dispatches hedge_holds hedge_reports venue_orders venue_fills""".split()

# Use exact numeric balances. Hash the opening rows, including every ledger
# account, separately from the changing feed, health and reconciliation jobs.
_OPENING = """
 (SELECT count(*)=2 FROM journals)
 AND (SELECT count(*)=2 FROM audit_events) AND (SELECT count(*)=4 FROM entries)
 AND (SELECT count(DISTINCT (e.currency,e.account_key))=4 FROM entries e
  JOIN journals j ON (j.entity_id,j.id)=(e.entity_id,e.journal_id)
  JOIN audit_events a ON (a.entity_id,a.journal_id)=(j.entity_id,j.id)
  WHERE e.entity_id='issuer' AND j.event_kind='OPENING' AND j.purpose='local-demo'
   AND j.reference='local-'||e.currency AND j.line_count=2 AND a.actor='local-importer'
   AND (e.account_key,e.side) IN (('inventory','D'),('capital','C'))
   AND (e.currency,e.amount) IN (('BTC',2),('USDT',200000)))
 AND (SELECT count(*)=16 AND bool_and(entity_id='issuer' AND registry_active AND balance=coalesce(
   (SELECT sum(CASE side WHEN 'D' THEN amount ELSE -amount END) FROM entries e
    WHERE (e.entity_id,e.account_key,e.currency)=(a.entity_id,a.account_key,a.currency)),0))
   FROM ledger_accounts a)
 AND (SELECT count(*)=2 AND bool_and(used=0) FROM capacity_usage)
"""

# The initial writer cannot be reused (execution_writer_once). Both proofs
# bind the same *next* writer. A halt carries the previous fleet and no writer.
_CTES = """
seed AS (SELECT * FROM execution_controls WHERE revision=1),
first_policy AS (SELECT * FROM trading_policies WHERE revision=1),
board AS (SELECT * FROM ops_policy_versions WHERE revision=1),
old_cut AS (SELECT * FROM ops_resume_proofs WHERE proof='stock-old'),
first_stop AS (SELECT * FROM execution_controls WHERE revision<=2),
first_ack AS (SELECT * FROM execution_acks WHERE revision=2),
expected(rev,who,cmd,why,stop) AS (VALUES
 (1,'local-importer','initialize','',false),(2,'dealer','policy-stop-first','TRADER_STOP',true),
 (3,'finance','resume-confirmed','AUTHORIZED_RESUME',false),(4,'dealer','policy-stop-final','TRADER_STOP',true)),
controls AS (
 SELECT c.*,a.ack_us FROM expected x JOIN execution_controls c
  ON (c.revision,c.actor,c.command_id,c.reason,c.halted)=(x.rev,x.who,x.cmd,x.why,x.stop)
 LEFT JOIN execution_acks a USING(entity_id,revision)
 WHERE c.entity_id='issuer' AND c.required=ARRAY['simulation-1']
 AND (NOT c.halted OR (a.node_id='simulation-1' AND a.ack_us>=c.changed_us))
),
commands AS (
 SELECT c.action,c.operation_id,r.receipt->'audit' AS audit,r.receipt->'_ruleHistory' AS history
 FROM ops_commands c JOIN ops_receipts r ON (r.entity_id,r.command_id)=(c.entity_id,c.id)
 WHERE c.entity_id='issuer' AND c.actor='finance' AND r.receipt->>'operationId'=c.operation_id
  AND r.receipt#>>'{audit,operationId}'=c.operation_id AND r.receipt#>>'{audit,actor}'=c.actor
  AND r.receipt#>>'{audit,kind}'=c.action
),
rules AS (SELECT * FROM commands WHERE action='RULE_MANAGE'),
proofs AS (
 SELECT p.* FROM ops_resume_proofs p JOIN controls h USING(entity_id,revision)
 WHERE p.revision=2 AND p.verifier='local-review' AND p.required=h.required
  AND p.writer<>'' AND p.writer<>(SELECT writer FROM seed) AND p.captured_us>=h.ack_us
  AND p.until_us=p.captured_us+15000000 AND p.verified_us BETWEEN p.captured_us AND p.until_us-1
)
"""

_SEEDED = """
 (SELECT count(*)=2 AND count(DISTINCT institution_id)=2 FROM first_policy
  WHERE entity_id='issuer' AND institution_id IN ('client','internal') AND subject_id=institution_id
   AND pair='BTC/USDT' AND actor='local-importer' AND definition->>'GlobalBPS'='10')
 AND (SELECT count(*)=1 FROM board WHERE entity_id='issuer' AND proof='local-demo-only'
  AND imported AND actor='local-importer')
 AND (SELECT count(*)=1 FROM risk_books b JOIN ops_policy_versions p USING(entity_id)
  WHERE p.entity_id='issuer' AND p.revision=least(stage+1,2) AND b.ops_policy=p.profile)
"""
_APPLIED = """
 (SELECT count(*)=2 FROM ops_choice_sets o JOIN trading_policies t
   USING(entity_id,institution_id,subject_id,pair,revision)
  JOIN first_policy b USING(entity_id,institution_id,subject_id,pair)
  WHERE o.institution_id='client' AND t.actor=o.actor AND o.actor='local-choices' AND t.definition=b.definition
   AND o.options->'private'='[{"Through":"0.06","ExtraBPS":"3"}]'::jsonb
   AND o.options-'private'-'small'='{}'::jsonb AND (
    (o.revision=2 AND o.proof='choice-one' AND o.options->'small'='[{"Through":"0.02","ExtraBPS":"1"}]'::jsonb)
    OR (o.revision=3 AND o.proof='choice-two' AND o.options->'small'='[{"Through":"0.03","ExtraBPS":"17"}]'::jsonb)))
 AND (SELECT count(*)=1 FROM trading_policies t JOIN first_policy b USING(entity_id,institution_id,subject_id,pair)
  JOIN ops_choice_sets o USING(entity_id,institution_id,subject_id,pair)
  JOIN ops_policy_versions p USING(entity_id) CROSS JOIN rules r
  WHERE t.institution_id='client' AND t.revision=4 AND t.actor='finance' AND o.revision=3
   AND t.definition=jsonb_set(b.definition,'{Tiers}',o.options->'small')
   AND p.revision=2 AND p.actor=t.actor AND NOT p.imported
   AND p.profile->'Choices'->(r.audit->>'resourceId')='["small"]'::jsonb
   AND p.profile->'Changes'->(r.audit->>'resourceId')=jsonb_build_object('Actor','finance','AtUS',p.changed_us,'SourceAfter',4)
   AND r.audit->>'newValue'='small' AND r.audit->>'version'='2'
   AND r.history->>'resourceId'=r.audit->>'resourceId'
   AND r.history @> '{"kind":"QUOTE_TEMPLATE","party":"client","subject":"client","pair":"BTC/USDT",
     "boardBefore":"1","boardAfter":"2","sourceBefore":"3","sourceAfter":"4",
     "selected":{"value":"small","tiers":[{"through":"0.03","extraBps":"17"}]}}'::jsonb)
 AND (SELECT count(*)=1 FROM order_quotes q JOIN quote_usage u USING(quote_id)
  JOIN trading_audit a USING(entity_id,institution_id,subject_id,actor,channel,auth_revision)
  WHERE q.entity_id='issuer' AND q.institution_id='client' AND q.subject_id='client' AND q.actor='buyer'
   AND a.event='QUOTE' AND a.reference=q.quote_id
   AND q.channel='CUSTOMER' AND q.side='BUY' AND q.pair='BTC/USDT' AND q.policy_revision=4
   AND q.parent_id IS NULL AND q.maximum=0.03 AND u.used=0 AND u.revision=1 AND NOT u.closed
   AND q.created_us BETWEEN (SELECT changed_us FROM ops_policy_versions WHERE revision=2)
                       AND (SELECT changed_us FROM controls WHERE revision=2)
   AND jsonb_array_length(q.snapshot->'Levels')=1
   AND q.snapshot @> '{"BoardRevision":2,"Levels":[{"Quantity":"0.03","Price":"70189","Amount":"2105.67",
     "BaseBPS":"10","ExtraBPS":"17"}]}'::jsonb)
"""

# At this instant every other guard for the original approval still holds.
# The two real inventory observations have moved on, invalidating its hash.
_RETIRED = """
 (SELECT count(*)=1 FROM proofs p JOIN ops_resume_state x USING(entity_id,revision)
  WHERE p.proof='stock-old' AND p.verified_us<=clock_us AND least(x.policy_until,p.until_us)>clock_us
   AND x.verified_after<=p.captured_us AND p.fingerprint<>ops_resume_hash(x.facts,p.captured_us)
   AND (SELECT count(*)=2 AND count(DISTINCT i.asset)=2 AND count(DISTINCT i.revision)=1
     FROM hedge_inventory i WHERE i.entity_id=p.entity_id AND i.venue='alpha' AND i.venue_account='demo'
      AND i.observed_us>p.captured_us AND i.observed_us<=clock_us AND i.expires_us>clock_us
      AND NOT i.refresh_required AND (i.asset,i.available) IN (('BTC',2),('USDT',200000))))
"""
_FINAL = """
 (SELECT count(*)=1 FROM proofs old JOIN proofs fresh USING(entity_id,revision,writer,required)
  JOIN controls live ON live.writer=fresh.writer AND live.revision=3
  JOIN controls last_stop ON last_stop.revision=4
  JOIN commands cmd ON cmd.operation_id=live.command_id
  WHERE old.proof='stock-old' AND fresh.proof='stock-new' AND old.fingerprint<>fresh.fingerprint
   AND old.verified_us<fresh.captured_us AND fresh.verified_us<=live.changed_us
   AND live.changed_us<fresh.until_us AND live.changed_us<=last_stop.changed_us
   AND cmd.action='RESUME_SENDING' AND cmd.audit @> '{"resourceId":"HALT","oldValue":"HALTED",
      "newValue":"RUNNING","version":"3"}'::jsonb)
"""


def _query(phase):
    opening = ledger._digest("ledger_accounts", "journals", "entries", "audit_events", "seed", "board", "first_policy")
    prior = ledger._digest("first_stop", "first_ack", "old_cut", "ops_choice_sets", "trading_policies",
                           "ops_policy_versions", "order_quotes", "rules")
    empty = " AND ".join(f"NOT EXISTS(SELECT FROM {table})" for table in _EMPTY)
    counts = dict(execution_controls=(1, 2, 4), controls=(1, 2, 4), execution_acks=(0, 1, 2),
                  ops_resume_proofs=(0, 1, 2), proofs=(0, 1, 2), ops_policy_versions=(1, 2, 2),
                  trading_policies=(2, 5, 5), ops_choice_sets=(0, 2, 2), order_quotes=(0, 1, 1),
                  quote_usage=(0, 1, 1), ops_commands=(0, 1, 2), commands=(0, 1, 2), rules=(0, 1, 1))
    shape = " AND ".join(f"(SELECT count(*)={n[phase]} FROM {table})" for table, n in counts.items())
    return f"""WITH {_CTES}
SELECT json_build_array((SELECT system_identifier::text FROM pg_control_system()),{opening},{prior},
 ({_OPENING}),({empty}),({shape}),({_SEEDED}),({(_APPLIED if phase else 'true')}),
 ({('true', _RETIRED, _FINAL)[phase]}),
 (SELECT json_build_array(changed_us, ack_us) FROM controls WHERE revision={2*phase}))
FROM (SELECT {phase} AS stage, (extract(epoch FROM clock_timestamp())*1000000)::bigint AS clock_us) timing;
"""


def _clock_pair(snapshot, instants):
    # HTTP reports millisecond UTC, PostgreSQL retains the original microseconds.
    # Compare truncated integers without float conversion, even across UTC days.
    app.require(type(instants) is list and len(instants) == 2
                and all(type(n) is int for n in instants) and 0 < instants[0] <= instants[1],
                "停发原始时刻无效")
    times = (snapshot["requestedAt"], snapshot["nodes"][0]["at"])
    wire = [(app.trading_time(t) - datetime(1970, 1, 1)) // timedelta(milliseconds=1) for t in times]
    app.require(wire == [n // 1000 for n in instants], "停发接口时间与本次请求及应答不符")


def _read(state, phase, snapshot=None):
    app.require(type(state) is _State and state.phase == phase, "审批见证阶段不符")
    raw = ledger._psql(state.run, _query(phase))
    try:
        row = json.loads(raw)
    except (ValueError, TypeError, RecursionError):
        raise app.LocalError("审批见证无效") from None
    app.require(type(row) is list and len(row) == 10, "审批见证无效")
    cluster, opening, prior = row[:3]
    app.require(isinstance(cluster, str) and re.fullmatch(r"[1-9][0-9]{15,19}", cluster)
                and (not phase or cluster == state.run.cluster), "审批临时库发生变化")
    app.require(all(isinstance(d, str) and ledger._HASH.fullmatch(d) for d in (opening, prior))
                and (not phase or opening == state.opening) and (phase != 2 or prior == state.prior), "审批原始事实发生变化")
    if phase:
        _clock_pair(snapshot, row[-1])
    else:
        app.require(row[-1] is None, "期初已有停发记录")
    for ok, check in zip(row[3:-1], ("期初资金", "无交易及资金材料", "控制和授权数量", "初始策略", "模板与询价", "停发及恢复")):
        app.require(ok is True, "审批见证不符 " + check)
    state.run = replace(state.run, cluster=cluster)
    state.opening, state.prior, state.phase = opening, prior, phase + 1
    return state


def initial(root, tools):
    app.require(isinstance(tools, Path) and tools.is_absolute(), "拒绝非本轮临时账本")
    run = ledger._Run(root, tools / "psql", ledger._local(root), "", "", "")
    return _read(_State(run), 0)


def retired(state, snapshot):
    return _read(state, 1, snapshot)


def final(state, snapshot):
    return _read(state, 2, snapshot)
