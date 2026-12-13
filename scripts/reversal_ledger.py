"""T43 read-only witnesses for one unallocated receipt and its correction.

Reuse the isolated customer snapshot and its exact posted trade. No service
response supplies the expected amount, counterparty, source, or PG query.
"""
from dataclasses import dataclass
import json
import re

import local_demo as app
import material_ledger as ledger


@dataclass(repr=False)
class _State:
    run: ledger._Run
    stage: int = 0
    at_ms: int = 0
    operation_id: str = ""
    journal_id: str = ""
    posted_ms: int = 0
    reversal_id: str = ""
    digests: tuple = ()
    books: str = ""
    opening: str = ""
    balances: str = ""

    @property
    def version(self):
        return "1" if self.journal_id else ""

    @property
    def target(self):
        if not self.journal_id:
            return {}
        return dict(OperationID=self.operation_id, JournalID=self.journal_id,
                    Version=self.version, PostedMS=self.posted_ms)


_INVALID = "冲正见证格式无效"
_UUID = re.compile(r"[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}")

# The material witness supplies the dimensions and the eight opening and
# customer lines. Keep its settlement stage open, even *after* correction.
_BOOKS = """
dimensions AS (SELECT id,entity_id,label,account_key,currency FROM expected_accounts),
initial_audits AS (
 SELECT * FROM audit_events WHERE hold_id IS NOT NULL OR journal_id IN (SELECT id FROM base_journals)
),
original_lines AS (SELECT * FROM actual_lines WHERE event_kind IN ('OPENING','CLIENT_TRADE')),
book_ok AS (
 SELECT (SELECT count(*)=16 AND count(DISTINCT label)=8 AND count(DISTINCT account_key)=8 FROM expected_accounts)
 AND NOT EXISTS(SELECT FROM expected_accounts GROUP BY label HAVING count(DISTINCT account_key)<>1)
 AND NOT EXISTS(SELECT FROM expected_accounts a WHERE a.balance<>a.start_balance+
      CASE WHEN a.currency='USDT' AND s.posted AND NOT s.reversed THEN
        CASE a.label WHEN 'inventory' THEN 3503.5 WHEN 'pending' THEN -3503.5 ELSE 0 END ELSE 0 END
    OR a.balance<>coalesce((SELECT sum(CASE side WHEN 'D' THEN amount ELSE -amount END) FROM entries e
          WHERE (a.entity_id,a.account_key,a.currency)=(e.entity_id,e.account_key,e.currency)),0))
 AND NOT EXISTS(SELECT FROM entries GROUP BY journal_id,currency
                HAVING sum(CASE side WHEN 'D' THEN amount ELSE -amount END)<>0)
 AND NOT EXISTS(SELECT * FROM expected_lines EXCEPT ALL SELECT * FROM original_lines)
 AND NOT EXISTS(SELECT * FROM original_lines EXCEPT ALL SELECT * FROM expected_lines) AS ok
 FROM stage s
),
risk_ok AS (
 SELECT t.trade_id FROM order_receipts t JOIN risk_events e ON e.entity_id=t.entity_id AND e.id=t.fill_id
 JOIN risk_legs l ON l.entity_id=e.entity_id AND l.event_id=e.id
 JOIN positions p ON p.entity_id=l.entity_id AND p.instrument=l.instrument
 JOIN position_events z ON z.entity_id=t.entity_id AND z.customer_trade_id=t.trade_id
 JOIN hedge_tasks h ON h.entity_id=z.entity_id AND h.position_id=z.id
 JOIN obligations o ON o.entity_id=t.entity_id AND o.trade_id=t.trade_id
 JOIN budget_decisions b ON b.entity_id=o.entity_id AND b.id=o.decision_id
 WHERE e.kind='CLIENT' AND e.reference=:'trade' AND e.confirmed_us=t.filled_us
   AND l.instrument='BTC/USDT' AND l.quantity=-0.05 AND l.price=70070 AND l.counter_value=3503.5
   AND l.revision=1 AND l.net=-0.05 AND p.net=l.net AND p.revision=l.revision
   AND p.open_cost=3503.5 AND p.average=70070 AND p.realized=0
   AND z.hold_id=o.hold_id AND z.journal_id=o.journal_id AND z.asset='BTC' AND h.asset=z.asset AND z.delta=l.quantity
   AND (SELECT count(*)=2 AND bool_and(entity_id='issuer' AND currency='USD' AND
        CASE institution_id WHEN 'client' THEN used=3503.5 WHEN 'internal' THEN used=0 ELSE false END) FROM capacity_usage)
   AND b.business_day=(to_timestamp(t.filled_us/1000000) AT TIME ZONE 'Asia/Hong_Kong')::date
   AND b.business_day=(statement_timestamp() AT TIME ZONE 'Asia/Hong_Kong')::date
),
authority AS (
 SELECT u.entity_id,u.principal,u.revision FROM access_users u JOIN access_revisions h
 USING(entity_id,principal,revision)
 WHERE u.entity_id='issuer' AND u.principal='finance' AND u.revision=1
   AND h.enabled AND h.actor='local-importer' AND u.enabled AND NOT u.locked AND u.profile=h.profile
   AND h.profile @> '{"Organization":"issuer","Principal":"finance","Role":"operator","Account":"",
      "Accounts":[{"ID":"client","Internal":false},{"ID":"internal","Internal":true}],"TradingLead":false,
      "Grants":["OPS_CONTEXT","OPS_ALL_PARTIES","OPS_ALL_ACCOUNTS","CASH_READ","CASH_REGISTER","CASH_REVERSE",
                "REGISTRY_READ","JOURNAL_READ","AUDIT_READ","RISK_READ","SETTLEMENT_READ"]}'::jsonb
   AND jsonb_array_length(h.profile->'Grants')=11 AND jsonb_array_length(h.profile->'Accounts')=2
   AND NOT EXISTS(SELECT FROM access_users v WHERE v.profile->'Grants' ?| ARRAY['CASH_REGISTER','CASH_REVERSE']
                  AND (v.entity_id,v.principal)<>(u.entity_id,u.principal))
),
directory_ok AS (
 SELECT x.id FROM registry_externals x
 WHERE x.entity_id='issuer' AND x.id='alpha-demo' AND x.kind='CEX' AND x.provider='alpha'
   AND x.account_alias='demo' AND x.active AND x.revision=1
   AND (SELECT count(*)=2 FROM registry_bindings b WHERE b.entity_id=x.entity_id AND b.external_id=x.id
        AND b.role='VENUE' AND b.account_key='inventory' AND b.currency IN ('BTC','USDT'))
   AND (SELECT count(*)=1 AND bool_and(entity_id='issuer' AND code='ETHEREUM' AND active AND revision=1
        AND channel_type='CHAIN') FROM registry_codes WHERE kind='CHANNEL')
)
"""


_PAYMENT = """
payment_role AS (SELECT * FROM ops_movement_proof_roles WHERE role='PAYMENT'),
correction_role AS (SELECT * FROM ops_movement_proof_roles WHERE role='CORRECTION'),
payment AS (
 SELECT p.entity_id,p.proof,p.verifier,p.occurred_us,p.recorded_at,p.xmin AS tx,c.statement_id,c.counter_key
 FROM ops_movement_proofs p JOIN ops_cash_proofs c USING(entity_id,proof,verifier)
 JOIN ops_movement_proof_roles k USING(entity_id,proof)
 JOIN ops_payment_aliases m ON m.entity_id=p.entity_id AND m.source_hash=p.source_hash
 JOIN ops_payment_aliases a ON a.entity_id=p.entity_id AND a.source_hash=encode(sha256(convert_to(c.statement_id,'UTF8')),'hex')
 CROSS JOIN LATERAL (SELECT to_char(timestamp 'epoch'+p.occurred_us*interval '1 microsecond',
                                  'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"') AS stamp) d
 WHERE p.entity_id='issuer' AND p.proof='payment' AND p.verifier='local-payment' AND p.prior_journal IS NULL
   AND p.xmin=c.xmin AND p.xmin=k.xmin AND p.xmin=m.xmin AND p.xmin=a.xmin AND k.role='PAYMENT'
   AND m.source_kind='MOVEMENT' AND a.source_kind='LEGACY'
   AND p.source_hash=encode(sha256(convert_to(repeat('a',64),'UTF8')),'hex')
   AND p.physical_key=p.original_key AND p.physical_key=encode(sha256(convert_to('ETHEREUM|'||p.source_hash,'UTF8')),'hex')
   AND p.occurred_us%1000=0 AND p.occurred_us>=(SELECT filled_us FROM order_receipts)
   AND p.occurred_us<=extract(epoch FROM p.recorded_at)*1000000 AND p.recorded_at<=statement_timestamp()
   AND c.observed_us=p.occurred_us AND c.event_id=p.proof AND c.statement_id='mv-'||p.physical_key
   AND c.detail_id='in' AND c.asset_class='VENUE' AND c.account_key='inventory' AND c.institution_id='client'
   AND c.counter_key=(SELECT account_key FROM expected_accounts WHERE label='pending' AND currency='USDT')
   AND c.source=jsonb_build_object('operationId','','eventId',p.proof,'account','inventory','party','client',
       'statement',c.statement_id,'line','in','asset','USDT','amount','3503.5','direction','IN',
       'purpose','RECEIPT','at',d.stamp,'proof',p.proof,'reason','')
   AND p.body=jsonb_build_object('Entity','issuer','Verifier',p.verifier,'Kind','RECEIPT','Party','client',
       'Fee',NULL,'Expense','','MarketRate','','ThresholdBPS','','From','','Until','','Replaces','',
       'Legs',jsonb_build_array(jsonb_build_object('Counter',c.counter_key,'TargetRef','','OccurredAt',d.stamp,
        'Leg',jsonb_build_object('legId','in','externalId','alpha-demo','externalVersion','1','ledgerKey','inventory',
          'channel','ETHEREUM','network','ETHEREUM','currency','USDT','amount','3503.5','reference',p.source_hash,
          'proof',p.proof,'source','user-credit','recipientId','','recipientVersion','','revealId',''))))
)
"""


# Pair admissions with the same HTTP request's terminal result. The first
# register pair is a preview. Only the second pair can own the posting. The
# successful reversal has its own later replay, with no second command.
_ACTIONS = """
signins AS (
 SELECT * FROM access_events WHERE site='ops' AND action='LOGIN'
),
signouts AS (
 SELECT * FROM access_events WHERE site='ops' AND action='LOGOUT'
),
events AS (
 SELECT e.*,e.xmin AS tx,row_number() OVER w AS pos,lag(e.occurred_at) OVER w AS previous
 FROM access_events e WHERE resource IN ('CASH_REGISTER','CASH_REVERSE') WINDOW w AS (ORDER BY id)
),
initial_events AS (SELECT * FROM events WHERE pos<=6),
attempts AS (
 SELECT a.pos,a.resource,a.request_id,a.peer,a.occurred_at AS admitted,z.occurred_at AS finished,z.tx
 FROM events a JOIN events z ON z.pos=a.pos+1 CROSS JOIN authority h CROSS JOIN payment p CROSS JOIN signins i
 WHERE a.pos IN (1,3,5,7,9,11) AND a.outcome='ADMITTED' AND a.tx<>z.tx
   AND z.outcome=CASE WHEN a.pos IN (5,7) THEN 'REJECTED' ELSE 'OK' END
   AND a.resource=CASE WHEN a.pos<=3 THEN 'CASH_REGISTER' ELSE 'CASH_REVERSE' END AND z.resource=a.resource
   AND a.request_id<>'' AND z.request_id=a.request_id AND a.peer='127.0.0.1' AND z.peer=a.peer
   AND (a.entity_id,a.principal,a.revision,a.site,a.action,a.target)=
       (h.entity_id,h.principal,h.revision,'ops','CONFIGURE','')
   AND (z.entity_id,z.principal,z.revision,z.site,z.action,z.target)=
       (a.entity_id,a.principal,a.revision,a.site,a.action,a.target)
   AND (i.entity_id,i.principal,i.revision,i.peer,i.outcome)=(h.entity_id,h.principal,h.revision,a.peer,'OK')
   AND i.occurred_at>=p.recorded_at AND i.id<a.id
   AND a.occurred_at>=coalesce(a.previous,i.occurred_at) AND z.occurred_at>=a.occurred_at
   AND z.occurred_at<=statement_timestamp()
   AND (a.pos<=5 OR a.occurred_at>=(SELECT recorded_at FROM ops_movement_correction_proofs))
),
requests AS (SELECT DISTINCT request_id FROM attempts),
logout_ok AS (
 SELECT o.id FROM signouts o JOIN attempts a ON a.pos=11 CROSS JOIN authority h
 WHERE (o.entity_id,o.principal,o.revision,o.peer,o.outcome)=(h.entity_id,h.principal,h.revision,a.peer,'OK')
   AND o.id>(SELECT max(id) FROM events) AND o.occurred_at BETWEEN a.finished AND statement_timestamp()
),
commands AS (
 SELECT c.entity_id,c.id,c.operation_id,c.actor,c.action,c.started_at,c.fingerprint,c.xmin AS tx,
     'ops:'||encode(sha256(convert_to(c.actor||'|'||c.operation_id,'UTF8')),'hex') AS cash_ref,
     r.receipt,r.recorded_at,
     CASE c.action WHEN 'CASH_REGISTER' THEN '联调核对已发生的收付' ELSE '按独立更正核实未核销收款，追加反向凭证' END AS reason
 FROM ops_commands c JOIN ops_receipts r ON r.entity_id=c.entity_id AND r.command_id=c.id
 JOIN attempts a ON a.request_id=c.request_id AND a.peer=c.peer AND a.resource=c.action
 WHERE c.entity_id='issuer' AND c.actor='finance' AND c.auth_revision=1 AND a.pos IN (3,9)
   AND c.operation_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'
   AND c.fingerprint ~ '^[0-9a-f]{64}$' AND c.xmin=r.xmin AND r.xmin=a.tx AND r.recon_xid::text=r.xmin::text
   AND c.started_at BETWEEN a.admitted AND r.recorded_at AND r.recorded_at<=a.finished
   AND r.party='client' AND r.subject_id='' AND r.global_access=(a.pos=9)
   AND r.account_key=CASE WHEN a.pos=3 THEN 'inventory' ELSE '' END
)
"""


_REGISTRATION = """
registration AS (
 SELECT c.entity_id,c.operation_id,c.tx,e.id AS evidence,e.counter_key,j.id AS journal_id,e.recorded_at
 FROM payment p JOIN ops_movement_legs l ON l.entity_id=p.entity_id AND l.proof=p.proof
 JOIN ops_movements m ON m.entity_id=l.entity_id AND m.operation_id=l.operation_id
 JOIN registry_movements g ON (g.entity_id,g.operation_id,g.leg_id)=(l.entity_id,l.operation_id,l.leg_id)
 JOIN commands c ON c.entity_id=m.entity_id AND c.operation_id=m.operation_id AND c.action='CASH_REGISTER'
 JOIN cash_evidence e ON e.entity_id=m.entity_id AND e.journal_id=m.journal_id AND e.operation_id=c.cash_ref
 JOIN journals j ON j.entity_id=m.entity_id AND j.id=m.journal_id
 JOIN audit_events a ON a.entity_id=j.entity_id AND a.journal_id=j.id
 JOIN entries d ON d.entity_id=j.entity_id AND d.journal_id=j.id AND d.line_no=1
 JOIN entries k ON k.entity_id=j.entity_id AND k.journal_id=j.id AND k.line_no=2
 WHERE p.tx<>c.tx AND m.xmin=c.tx AND l.xmin=c.tx AND g.xmin=c.tx AND e.xmin=c.tx
   AND j.xmin=c.tx AND a.xmin=c.tx AND d.xmin=c.tx AND k.xmin=c.tx
   AND p.verifier<>c.actor AND m.kind='RECEIPT' AND m.party='client' AND m.memo=''
   AND g.actor=c.actor AND g.owner_kind='CUSTOMER' AND g.direction='INBOUND' AND g.party=m.party
   AND g.channel='ETHEREUM' AND g.network=g.channel AND g.ledger_key='inventory'
   AND g.external_id='alpha-demo' AND g.external_revision=1 AND g.currency='USDT' AND g.amount_text='3503.5'
   AND g.recipient_id IS NULL AND g.recipient_revision=0 AND g.target_ref='' AND g.reveal_id IS NULL
   AND extract(epoch FROM g.occurred_at)*1000000=p.occurred_us AND g.recorded_at BETWEEN c.started_at AND j.created_at
   AND e.actor=c.actor AND e.institution_id=m.party AND e.kind=m.kind AND e.statement_id=p.statement_id
   AND e.detail_id='in' AND l.leg_id=e.detail_id AND e.observed_us=p.occurred_us AND e.account_key=g.ledger_key
   AND e.counter_key=p.counter_key AND e.currency=g.currency AND e.amount=3503.5
   AND j.event_kind=m.kind AND j.purpose='verified' AND j.line_count=2 AND j.reverses_journal_id IS NULL
   AND j.reference='cash:'||encode(sha256(convert_to('inventory|'||p.statement_id||'|in','UTF8')),'hex')
   AND j.content_hash=sha256(convert_to('inventory|USDT|D|3503.5'||chr(10)||e.counter_key||'|USDT|C|3503.5'||chr(10),'UTF8'))
   AND (d.account_key,d.currency,d.side,d.amount)=('inventory','USDT','D',3503.5)
   AND (k.account_key,k.currency,k.side,k.amount)=(e.counter_key,'USDT','C',3503.5)
   AND a.actor=c.actor AND a.recorded_at BETWEEN j.created_at AND e.recorded_at AND e.recorded_at<=c.recorded_at
),
original_entries AS (SELECT e.* FROM entries e JOIN registration o ON e.journal_id=o.journal_id),
original_commands AS (SELECT * FROM commands WHERE action='CASH_REGISTER'),
original_journals AS (SELECT * FROM journals WHERE event_kind='RECEIPT'),
original_audits AS (SELECT * FROM audit_events WHERE journal_id IN (SELECT id FROM original_journals))
"""


_REVERSAL = """
approval_ok AS (
 SELECT p.entity_id,p.original_id,p.proof,p.verifier,p.xmin AS tx
 FROM ops_movement_correction_proofs p JOIN ops_correction_proofs o USING(entity_id,original_id,proof,verifier)
 JOIN ops_movement_proof_roles k USING(entity_id,proof)
 JOIN registration g ON g.entity_id=p.entity_id AND g.journal_id=p.original_id
 JOIN attempts a ON a.pos=5
 WHERE p.proof='payment-correction' AND p.verifier='local-correction' AND k.role='CORRECTION'
   AND p.xmin=o.xmin AND k.xmin=p.xmin AND p.xmin<>g.tx AND p.xmin<>a.tx
   AND p.recorded_at BETWEEN a.finished AND statement_timestamp()
),
reversal AS (
 SELECT c.entity_id,c.operation_id,j.id AS journal_id,e.recorded_at
 FROM approval_ok p JOIN ops_movement_reversals r USING(entity_id,original_id)
 JOIN commands c ON c.entity_id=r.entity_id AND c.operation_id=r.operation_id AND c.action='CASH_REVERSE'
 JOIN registration g ON g.entity_id=r.entity_id AND g.journal_id=r.original_id
 JOIN cash_corrections e ON e.entity_id=r.entity_id AND e.journal_id=r.journal_id AND e.evidence_id=g.evidence
 JOIN journals j ON j.entity_id=r.entity_id AND j.id=r.journal_id AND j.reverses_journal_id=g.journal_id
 JOIN audit_events a ON a.entity_id=j.entity_id AND a.journal_id=j.id
 WHERE c.tx<>p.tx AND r.xmin=c.tx AND e.xmin=c.tx AND j.xmin=c.tx AND a.xmin=c.tx
   AND c.actor<>p.verifier AND e.actor=c.actor AND e.reason=p.proof AND e.institution_id='client'
   AND e.operation_id=c.cash_ref AND j.line_count=2 AND j.event_kind='REVERSAL' AND j.purpose='reverse'
   AND j.reference='correct:'||encode(sha256(convert_to(c.cash_ref,'UTF8')),'hex')
   AND j.content_hash=sha256(convert_to(g.journal_id::text,'UTF8'))
   AND c.started_at<=j.created_at AND a.actor=c.actor AND a.recorded_at BETWEEN j.created_at AND e.recorded_at
   AND e.recorded_at<=c.recorded_at
   AND (SELECT count(*)=2 FROM entries n JOIN original_entries o USING(entity_id,line_no,line_count,account_key,currency,amount)
        WHERE n.entity_id=j.entity_id AND n.journal_id=j.id AND n.xmin=c.tx AND n.side<>o.side)
   AND c.fingerprint=encode(sha256(convert_to(format(
      '["issuer","finance","CASH_REVERSE","",{"operationId":"%s","journalId":"J-CASH-%s",' ||
      '"expectedVersion":"1","proof":"payment-correction","reason":"%s"}]',
      c.operation_id,g.journal_id,c.reason),'UTF8')),'hex')
),
cash_ok AS (
 SELECT z.id FROM ops_cash_state z CROSS JOIN payment p
 LEFT JOIN registration g ON g.entity_id=p.entity_id
 LEFT JOIN approval_ok k ON k.original_id=g.journal_id
 LEFT JOIN reversal v ON v.entity_id=g.entity_id
 WHERE z.entity_id=p.entity_id AND z.proof=p.proof AND z.evidence=coalesce(g.evidence,0)
   AND z.original=coalesce(g.journal_id,0) AND z.correction=coalesce(v.journal_id,0)
   AND z.reviewer=coalesce(k.verifier,'') AND z.reversal=coalesce(k.proof,'')
   AND z.remaining IS NOT DISTINCT FROM
       CASE WHEN v.journal_id IS NOT NULL THEN '0' WHEN g.journal_id IS NOT NULL THEN '3503.5' END
),
posted_facts AS (
 SELECT operation_id,journal_id,recorded_at,'inventory' AS debit,counter_key AS credit,
        'payment' AS proof,'' AS reverses,'UNPOSTED' AS prior,'POSTED' AS status,'1' AS version
 FROM registration
 UNION ALL
 SELECT v.operation_id,v.journal_id,v.recorded_at,g.counter_key,'inventory',
        'payment-correction','J-CASH-'||g.journal_id,'POSTED','REVERSED','2'
 FROM reversal v CROSS JOIN registration g
),
receipt_ok AS (
 SELECT c.id FROM commands c JOIN posted_facts f USING(operation_id)
 WHERE c.receipt=jsonb_build_object('operationId',c.operation_id,'revision',c.id::text,'status','APPLIED',
     'audit',jsonb_build_object('section','cash','operationId',c.operation_id,'kind',c.action,
       'resourceId',coalesce(nullif(f.reverses,''),c.operation_id),'oldValue',f.prior,'newValue',f.status,
       'currency','USDT','version',f.version,'actor',c.actor,'reason',c.reason,
       'effectiveAt',to_char(c.started_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.MS"Z"')),
     'current',jsonb_build_object('journalId','J-CASH-'||f.journal_id,'reverses',f.reverses,
       'kind','RECEIPT','status',f.status),
     'journal',jsonb_build_object('id','J-CASH-'||f.journal_id,'source','payment','operationId',c.operation_id,
       'actor',c.actor,'reason',c.reason,'at',to_char(f.recorded_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'),
       'proof',f.proof,'version','1','reverses',f.reverses,'amount','3503.5','asset','USDT',
       'debit',f.debit,'credit',f.credit))
)
"""


_EMPTY = """settlement_actions deposit_lots deposit_freezes registry_recipients registry_reveals
venue_orders venue_fills pending_hedges hedge_plans hedge_dispatches hedge_holds hedge_reports
external_proofs external_fill_proofs hedge_fill_costs hedge_stock_debits hedge_recovery_queue
hedge_withdrawals hedge_probes hedge_probe_results ops_book_exports
ops_recon_corrections ops_recon_explanations ops_recon_banks ops_recon_scopes recon_notes""".split()
_ONE = """customer_trades order_receipts order_intents order_quotes obligations capacity_holds budget_decisions
daily_limits risk_events risk_legs positions position_events hedge_tasks
risk_ok authority directory_ok registry_externals""".split()


def _counts(step):
    paid, posted, approved, undone = (int(step >= i) for i in range(1, 5))
    commands = posted + undone
    attempts = 3*commands  # preview, submit, missing proof, wrong proof, reverse, replay
    return dict(journals=3+commands, entries=8+2*commands, audit_events=4+commands,
                ops_movement_proofs=paid, ops_cash_proofs=paid, ops_payment_aliases=2*paid,
                ops_movement_proof_roles=paid+approved, ops_pending_payments=paid-posted, payment=paid,
                signins=posted, events=2*attempts, attempts=attempts, requests=attempts,
                ops_commands=commands, ops_receipts=commands, commands=commands, receipt_ok=commands,
                ops_movements=posted, ops_movement_legs=posted, registry_movements=posted, cash_evidence=posted,
                registration=posted, original_entries=2*posted, cash_ok=paid,
                ops_movement_correction_proofs=approved, ops_correction_proofs=approved, approval_ok=approved,
                ops_movement_reversals=undone, cash_corrections=undone, reversal=undone,
                signouts=undone, logout_ok=undone)


def _query():
    original = ledger._digest("dimensions", "base_journals", "base_lines", "customer_trades", "order_receipts",
                              "order_intents", "obligations", "capacity_holds", "daily_limits")
    books = ledger._digest("ledger_accounts", "journals", "entries", "audit_events", "capacity_usage")
    stable = ledger._digest("access_revisions", "registry_bindings", "registry_codes", "initial_audits",
                            "capacity_usage", "budget_decisions", "order_quotes", "risk_events", "risk_legs",
                            "positions", "position_events", "hedge_tasks")
    payment = ledger._digest("ops_movement_proofs", "ops_cash_proofs", "payment_role", "ops_payment_aliases")
    registration = ledger._digest("original_entries", "original_journals", "original_commands", "original_audits",
                                  "ops_movements", "ops_movement_legs", "registry_movements", "cash_evidence",
                                  "initial_events", "signins")
    correction = ledger._digest("ops_movement_correction_proofs", "ops_correction_proofs", "correction_role")
    reversal = ledger._digest("ops_movement_reversals", "cash_corrections", "signouts")
    counts = ",".join(f"(SELECT count(*) FROM {table})" for table in _counts(0))
    single = " AND ".join(f"(SELECT count(*)=1 FROM {table})" for table in _ONE)
    empty = " AND ".join(f"NOT EXISTS(SELECT FROM {table})" for table in _EMPTY)
    return f"""
WITH stage AS (SELECT false AS closed, EXISTS(SELECT FROM ops_movements) AS posted,
                      EXISTS(SELECT FROM ops_movement_reversals) AS reversed),
{ledger._BOOKS},{_BOOKS},{_PAYMENT},{_ACTIONS},{_REGISTRATION},{_REVERSAL}
SELECT json_build_array((SELECT system_identifier::text FROM pg_control_system()),
    json_build_array({counts}),
    json_build_array((SELECT bound FROM trade_check),(SELECT ok FROM book_ok),
        (SELECT count(*)=16 FROM ledger_accounts) AND (SELECT count(*)=3 FROM base_journals)
        AND (SELECT count(*)=8 FROM base_lines) AND (SELECT count(*)=4 FROM initial_audits)
        AND (SELECT count(*)=2 FROM registry_bindings),({single}),({empty}),({ledger._CLEAN})),
    json_build_array(coalesce((SELECT occurred_us/1000 FROM payment),0),
        coalesce((SELECT operation_id FROM registration),''),coalesce((SELECT journal_id FROM registration),0),
        coalesce((SELECT (extract(epoch FROM recorded_at)*1000000)::bigint/1000 FROM registration),0),
        coalesce((SELECT journal_id FROM reversal),0)),
    {original},{books},{ledger._digest("expected_accounts")},
    json_build_array({stable},{payment},{registration},{correction},{reversal}));
"""


def _target(s, step, row):
    app.require(type(row) is list and len(row) == 5, _INVALID)
    at_ms, operation, original, posted_ms, reversal = row
    numbers = at_ms, original, posted_ms, reversal
    app.require(type(operation) is str and all(type(x) is int and 0 <= x < 2**63 - 1 for x in numbers), _INVALID)
    if step:
        app.require(10**12 <= at_ms < 10**13, "收款发生时间无效")
    if step != 1:
        app.require(at_ms == s.at_ms, "收款发生时间变更")
    if step >= 2:
        app.require(_UUID.fullmatch(operation) and original > 0 and at_ms <= posted_ms < 10**13
                    and (at_ms+28_800_000)//86_400_000 == (posted_ms+28_800_000)//86_400_000,
                    "登记目标或香港业务日不符")
    journal = f"J-CASH-{original}" if original else ""
    if step != 2:
        app.require((operation, journal, posted_ms) == (s.operation_id, s.journal_id, s.posted_ms), "登记原件变更")
    app.require((reversal > 0) == (step == 4) and (not reversal or reversal != original), "冲正分录时序不符")
    return at_ms, operation, journal, posted_ms, f"J-CASH-{reversal}" if reversal else ""


def _read(s, step):
    app.require(type(s) is _State and type(s.stage) is int and s.stage == step, "冲正见证阶段不符")
    data = ledger._psql(s.run, _query())
    try:
        row = json.loads(data)
    except (ValueError, TypeError, RecursionError):
        raise app.LocalError(_INVALID) from None
    app.require(type(row) is list and len(row) == 8, _INVALID)
    cluster, counts, checks, target, original, books, balances, digests = row
    app.require(cluster == s.run.cluster and original == s.run.original, "临时库或客户原件变更")
    expected = _counts(step)
    app.require(type(counts) is list and len(counts) == len(expected), _INVALID)
    for actual, (name, wanted) in zip(counts, expected.items()):
        app.require(type(actual) is int and actual == wanted, "冲正见证不符 " + name)
    app.require(type(checks) is list and len(checks) == 6, _INVALID)
    for ok, name in zip(checks, ("成交与占用", "余额与借贷", "原始账目", "身份、风险与渠道", "额外交易或核销", "隔离")):
        app.require(ok is True, "冲正见证不符 " + name)
    fields = _target(s, step, target)
    app.require(type(digests) is list and len(digests) == 5 and all(
        type(x) is str and ledger._HASH.fullmatch(x) for x in (original, books, balances, *digests)), _INVALID)
    app.require((books == s.run.ledger) == (step < 2), "收款入账时序不符")
    if step:
        # Reversal restores all 16 balances but must append journal history.
        changed = step in (2, 4)
        app.require((balances == s.opening) == (step in (1, 4)) and
                    (balances != s.balances) == changed and (books != s.books) == changed,
                    "冲正前后余额或账本差分不符")
        app.require(len(s.digests) == len(digests) and all(
            (digest != s.digests[i]) == (i == step) for i, digest in enumerate(digests)), "原件变更或阶段无新增")
    s.at_ms, s.operation_id, s.journal_id, s.posted_ms, s.reversal_id = fields
    s.opening, s.balances, s.books = s.opening or balances, balances, books
    s.digests, s.stage = tuple(digests), step+1
    return s


def before(root, tools, receipt):
    return _read(_State(ledger.before(root, tools, receipt)), 0)


def recorded(s):
    return _read(s, 1)


def registered(s):
    return _read(s, 2)


def authorized(s):
    return _read(s, 3)


def final(s):
    return _read(s, 4)
