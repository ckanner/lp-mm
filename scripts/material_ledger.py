"""Independent, single-run witnesses for rehearse_local. Never accepts a DSN.

Only fixed assertions, counts and in-memory digests leave the disposable
database. No statement, payment, user record or operator input is printed.
"""
from dataclasses import dataclass, replace
import json
import os
from pathlib import Path
import re
import stat

import local_demo as app

_ROOT = re.compile(r"(?:/private)?/tmp/lpmm-demo-[A-Za-z0-9_-]{8,32}")
_HASH = re.compile(r"[0-9a-f]{64}")
_ISOLATION = "拒绝非本轮临时账本"
_READ = "独立账本核验失败"
_FAULT = "第二份凭据的回滚见证不完整"


@dataclass(frozen=True, repr=False)
class _Run:
    root: Path
    client: Path
    files: tuple
    trade: str
    fill: str
    quote: str
    cluster: str = ""
    original: str = ""
    ledger: str = ""
    proofs: str = ""
    phase: str = "start"
    opening: str = ""


def _local(root):
    """Pin the real private directory, PGDATA and socket before every connection."""
    try:
        app.require(isinstance(root, Path) and _ROOT.fullmatch(str(root)) and
                    root.resolve(strict=True) == root and os.geteuid() != 0, _ISOLATION)
        files = []
        for file, kind in ((root, stat.S_ISDIR), (root / "data", stat.S_ISDIR),
                           (root / ".s.PGSQL.59871", stat.S_ISSOCK), (root / "data/postmaster.pid", stat.S_ISREG)):
            info = file.lstat()
            app.require(kind(info.st_mode) and info.st_uid == os.geteuid() and not info.st_mode & 0o077, _ISOLATION)
            files.append((info.st_dev, info.st_ino))
        app.require(info.st_size < 2048, _ISOLATION)
        pid = (root / "data/postmaster.pid").read_text(encoding="ascii").splitlines()
        app.require(len(pid) >= 8 and re.fullmatch(r"[1-9][0-9]{0,9}", pid[0]) and
                    pid[1] == str(root / "data") and re.fullmatch(r"[0-9]{10}", pid[2]) and
                    pid[3:6] == ["59871", str(root), ""] and pid[7].strip() == "ready", _ISOLATION)
        return tuple(files) + (pid[0], pid[2])
    except (OSError, RuntimeError, ValueError):
        raise app.LocalError(_ISOLATION) from None


# The local launcher established freshness before applying migrations. Check
# identity in the very transaction that reads evidence or installs the fault.
_GUARD = r"""
SET LOCAL search_path = pg_catalog,public;
SET LOCAL statement_timeout = '8s';
SET LOCAL lock_timeout = '2s';
SELECT coalesce(current_user='lpmm_test' AND session_user=current_user
 AND current_database()='postgres' AND current_setting('server_version_num')='190000'
 AND inet_server_addr() IS NULL AND inet_client_addr() IS NULL
 AND current_setting('listen_addresses')='' AND current_setting('port')='59871'
 AND current_setting('unix_socket_directories')=:'root'
 AND current_setting('lpmm.demo',true)=:'root' AND current_setting('data_directory')=:'root'||'/data'
 AND abs(extract(epoch FROM pg_postmaster_start_time())-:'started'::bigint)<5
 AND pg_postmaster_start_time() BETWEEN now()-interval '15 minutes' AND now()
 AND (:'cluster'='' OR (SELECT system_identifier::text FROM pg_control_system())=:'cluster')
 AND NOT EXISTS(SELECT FROM pg_database WHERE datname NOT IN ('postgres','template0','template1'))
 AND NOT EXISTS(SELECT FROM pg_roles WHERE rolname<>current_user AND (rolcanlogin OR rolname !~ '^pg_'))
 AND to_regclass('public.ops_pending_payments') IS NOT NULL
 AND (SELECT count(*)=3 FROM pg_trigger WHERE tgenabled='O' AND tgdeferrable AND tginitdeferred
       AND (tgrelid,tgname::text) IN (('public.ops_movements'::regclass,'verify_registered_payment'),
         ('public.cash_evidence'::regclass,'require_registered_payment'),
         ('public.journals'::regclass,'require_registered_correction'))),false) AS isolated
\gset
\if :isolated
\else
  SELECT 1/0;
\endif
"""


def _check_client(client):
    # Follow an explicit administrator-provided link in the PG tool directory.
    # Never search PATH or silently switch to another installation.
    try:
        app.require(client.is_file(), "LPMM_TEST_PG_BIN 缺少 psql，请提供本机客户端或指向它的有效符号链接")
        app.require(os.access(client, os.X_OK), "LPMM_TEST_PG_BIN 中的 psql 不可执行，请检查客户端执行权限")
    except OSError:
        raise app.LocalError("无法检查 LPMM_TEST_PG_BIN 中的 psql") from None


def _psql(run, sql, *, install=False):
    app.require(_local(run.root) == run.files and not app.STOP, _ISOLATION)
    _check_client(run.client)
    args = [run.client, "-X", "-w", "-qAt", "-h", run.root, "-p", "59871", "-d", "postgres", "-U", "lpmm_test"]
    for key, value in (("ON_ERROR_STOP", "1"), ("root", str(run.root)), ("started", run.files[-1]),
                       ("cluster", run.cluster), ("trade", run.trade), ("fill", run.fill), ("quote", run.quote)):
        args.extend(["-v", key + "=" + value])
    env = dict(app.environment(run.root), PGCONNECT_TIMEOUT="3", PGPASSFILE=os.devnull,
               PGSSLMODE="disable", PGGSSENCMODE="disable", PGAPPNAME="local-material-ledger")
    mode = "READ WRITE" if install else "READ ONLY"
    query = "BEGIN ISOLATION LEVEL REPEATABLE READ " + mode + ";\n" + _GUARD + sql + "\nCOMMIT;\n"
    result = app.run(args, run.root, _FAULT if install else _READ, env=env, payload=query.encode("utf-8"), timeout=15)
    app.require(_local(run.root) == run.files and len(result) < 4096, _ISOLATION)
    return result


# Only this rehearsal's second cash projection can invoke the fault. The
# originating proof and its legacy cash projection must both be visible for
# EACH side, under this backend's still-uncommitted transaction ID. nextval
# survives rollback. An unrelated failure or second attempt is not evidence.
_INSTALL = r"""
LOCK TABLE public.ops_cash_proofs,public.ops_movement_proofs IN SHARE ROW EXCLUSIVE MODE;
SELECT (NOT EXISTS(SELECT FROM public.ops_cash_proofs)
 AND NOT EXISTS(SELECT FROM public.ops_movement_proofs)
 AND (SELECT count(*)=3 FROM public.journals)
 AND (SELECT count(*)=1 FROM public.order_receipts
      WHERE trade_id=:'trade'::bigint AND fill_id=:'fill'::bigint AND quote_id=:'quote')) AS unused
\gset
\if :unused
\else
  SELECT 1/0;
\endif
CREATE SEQUENCE public.local_delivery_attempt MINVALUE 1 MAXVALUE 2 CACHE 1 NO CYCLE;
CREATE FUNCTION public.local_delivery_abort() RETURNS trigger LANGUAGE plpgsql SET search_path = pg_catalog AS $body$
BEGIN
 IF (SELECT count(*)=2 AND count(DISTINCT p.occurred_us)=1
     FROM public.ops_movement_proofs p JOIN public.ops_cash_proofs c USING(entity_id,proof,verifier)
     WHERE p.entity_id='issuer' AND p.verifier='local-statement' AND c.institution_id='client'
       AND p.xmin=pg_current_xact_id()::xid AND c.xmin=pg_current_xact_id()::xid
       AND p.occurred_us=c.observed_us AND c.statement_id='mv-'||p.physical_key
       AND (p.proof,p.body->>'Kind',c.detail_id,c.source->>'asset',c.source->>'amount') IN
           (('payment','RECEIPT','in','USDT','3503.5'),('delivery','DELIVERY','out','BTC','0.05')))
 THEN
  PERFORM nextval('public.local_delivery_attempt'::regclass);
 END IF;
 RAISE EXCEPTION 'local delivery rollback' USING ERRCODE='LP037';
END
$body$;
CREATE TRIGGER local_delivery_abort AFTER INSERT ON public.ops_cash_proofs
 FOR EACH ROW WHEN (NEW.entity_id='issuer' AND NEW.verifier='local-statement' AND NEW.institution_id='client'
                   AND NEW.proof='delivery' AND NEW.detail_id='out')
 EXECUTE FUNCTION public.local_delivery_abort();
SELECT 'INSTALLED';
"""
_SIGNAL = """(SELECT is_called AND last_value=1 FROM public.local_delivery_attempt)
 AND EXISTS (SELECT FROM pg_trigger WHERE tgrelid='public.ops_cash_proofs'::regclass
    AND tgname='local_delivery_abort' AND tgenabled='O'
    AND tgfoid='public.local_delivery_abort()'::regprocedure)"""
_CLEAN = """to_regclass('public.local_delivery_attempt') IS NULL
 AND to_regprocedure('public.local_delivery_abort()') IS NULL"""


# The isolated fixture starts with eight dimensions in two currencies. Use
# PostgreSQL numeric throughout; do not compare rounded display values. Check
# both the expected shape and independent reconstruction from *all* entries.
_SETTLEMENT_BOOKS = r"""
dims(label,category,owner_key,subaccount,start_usdt,start_btc,end_usdt,end_btc) AS (VALUES
 ('inventory','VENUE','alpha','demo',200000,2,203503.5,1.95),
 ('desk','TRADING','issuer','main',-3503.5,0.05,-3503.5,0.05),
 ('expense','FEE','issuer','main',0,0,0,0),
 ('capital','EQUITY','issuer','main',-200000,-2,-200000,-2),
 ('settle','CLIENT','client','SETTLEMENT',3503.5,-0.05,0,0),
 ('pending','CLIENT','client','UNALLOCATED',0,0,0,0),
 ('internal-settle','CLIENT','internal','SETTLEMENT',0,0,0,0),
 ('internal-pending','CLIENT','internal','UNALLOCATED',0,0,0,0)
),
expected_accounts AS (
 SELECT d.label,a.entity_id,a.id,a.account_key,a.currency,a.balance,
        CASE a.currency WHEN 'USDT' THEN start_usdt ELSE start_btc END AS start_balance,
        CASE a.currency WHEN 'USDT' THEN end_usdt ELSE end_btc END AS end_balance
 FROM ledger_accounts a JOIN dims d USING(category,owner_key,subaccount)
 WHERE a.entity_id='issuer' AND a.registry_active AND a.currency IN ('USDT','BTC')
   AND CASE WHEN a.category='CLIENT' THEN a.account_key ~ '^A-[a-f0-9]{40}$'
            ELSE a.account_key=d.label END
),
base_journals AS (
 SELECT * FROM journals WHERE event_kind IN ('OPENING','CLIENT_TRADE')
),
base_lines AS (
 SELECT e.* FROM entries e JOIN base_journals j ON j.id=e.journal_id
),
posting AS (
 SELECT j.id,j.entity_id,j.event_kind,j.purpose,j.reference,j.line_count,a.actor,
  CASE j.event_kind WHEN 'OPENING' THEN j.reference WHEN 'ALLOCATION' THEN j.purpose ELSE j.event_kind END AS label
 FROM journals j JOIN audit_events a ON a.entity_id=j.entity_id AND a.journal_id=j.id
 WHERE j.entity_id='issuer' AND j.reverses_journal_id IS NULL
),
actual_lines AS (
 SELECT j.label,j.event_kind,j.purpose,j.actor,a.label AS account,e.currency,e.side,e.amount
 FROM entries e JOIN posting j ON j.entity_id=e.entity_id AND j.id=e.journal_id AND j.line_count=e.line_count
 JOIN expected_accounts a ON (a.entity_id,a.account_key,a.currency)=(e.entity_id,e.account_key,e.currency)
),
expected_lines(label,event_kind,purpose,actor,account,currency,side,amount) AS (
 VALUES
 ('local-BTC','OPENING','local-demo','local-importer','inventory','BTC','D',2),
 ('local-BTC','OPENING','local-demo','local-importer','capital','BTC','C',2),
 ('local-USDT','OPENING','local-demo','local-importer','inventory','USDT','D',200000),
 ('local-USDT','OPENING','local-demo','local-importer','capital','USDT','C',200000),
 ('CLIENT_TRADE','CLIENT_TRADE','exchange','buyer','settle','USDT','D',3503.5),
 ('CLIENT_TRADE','CLIENT_TRADE','exchange','buyer','desk','USDT','C',3503.5),
 ('CLIENT_TRADE','CLIENT_TRADE','exchange','buyer','desk','BTC','D',0.05),
 ('CLIENT_TRADE','CLIENT_TRADE','exchange','buyer','settle','BTC','C',0.05)
 UNION ALL SELECT * FROM (VALUES
 ('RECEIPT','RECEIPT','verified','finance','inventory','USDT','D',3503.5),
 ('RECEIPT','RECEIPT','verified','finance','pending','USDT','C',3503.5),
 ('DELIVERY','DELIVERY','verified','finance','pending','BTC','D',0.05),
 ('DELIVERY','DELIVERY','verified','finance','inventory','BTC','C',0.05),
 ('RECEIVE','ALLOCATION','RECEIVE','finance','pending','USDT','D',3503.5),
 ('RECEIVE','ALLOCATION','RECEIVE','finance','settle','USDT','C',3503.5)
 ) registered_cash WHERE (SELECT collected FROM settlement_step)
 UNION ALL SELECT * FROM (VALUES
 ('DELIVER','ALLOCATION','DELIVER','finance','settle','BTC','D',0.05),
 ('DELIVER','ALLOCATION','DELIVER','finance','pending','BTC','C',0.05)
 ) final_allocation WHERE (SELECT closed FROM settlement_step)
),
book_checks AS (
 SELECT (SELECT count(*)=16 FROM ledger_accounts) AND (SELECT count(*)=16 FROM expected_accounts)
  AND (SELECT count(DISTINCT label)=8 AND count(DISTINCT account_key)=8 FROM expected_accounts)
  AND NOT EXISTS (SELECT FROM expected_accounts GROUP BY label HAVING count(DISTINCT account_key)<>1)
  AND NOT EXISTS (
    SELECT FROM expected_accounts a WHERE a.balance<>CASE
       WHEN NOT s.collected THEN a.start_balance
       -- Delivery is already registered, but the BTC remains unallocated.
       WHEN NOT s.closed AND a.currency='BTC' AND a.label='pending' THEN 0.05
       WHEN NOT s.closed AND a.currency='BTC' AND a.label='settle' THEN -0.05
       ELSE a.end_balance END
     OR a.balance<>coalesce((SELECT sum(CASE WHEN side='D' THEN amount ELSE -amount END)
             FROM entries e WHERE (e.entity_id,e.account_key,e.currency)=(a.entity_id,a.account_key,a.currency)),0)
  ) AS balances,
  (SELECT count(*) FROM posting)=(SELECT count(*) FROM journals)
  AND NOT EXISTS(SELECT FROM entries GROUP BY journal_id,currency HAVING sum(CASE side WHEN 'D' THEN amount ELSE -amount END)<>0)
  AND (SELECT count(*) FROM actual_lines)=(SELECT count(*) FROM entries)
  AND NOT EXISTS(SELECT * FROM expected_lines EXCEPT ALL SELECT * FROM actual_lines)
  AND NOT EXISTS(SELECT * FROM actual_lines EXCEPT ALL SELECT * FROM expected_lines) AS lines
 FROM settlement_step s
),
trade_check AS (
 SELECT count(*)=1 AS bound
 FROM customer_trades t JOIN order_receipts r ON (r.entity_id,r.trade_id)=(t.entity_id,t.id)
 JOIN order_intents i ON (i.entity_id,i.id)=(r.entity_id,r.intent_id)
 JOIN settlement_status o ON (o.entity_id,o.trade_id)=(t.entity_id,t.id)
 JOIN posting j ON (j.entity_id,j.id)=(o.entity_id,o.journal_id)
 JOIN capacity_holds h ON (h.entity_id,h.id)=(o.entity_id,o.hold_id)
 JOIN capacity_usage u ON (u.entity_id,u.institution_id)=(o.entity_id,o.institution_id)
 JOIN budget_decisions b ON (b.entity_id,b.id)=(o.entity_id,o.decision_id)
 JOIN budget_heads head ON (head.entity_id,head.institution_id,head.asset)=(b.entity_id,b.institution_id,b.asset)
 JOIN daily_limits d ON (d.entity_id,d.business_day)=(b.entity_id,b.business_day)
 CROSS JOIN settlement_step s
 WHERE t.entity_id='issuer' AND t.id=:'trade'::bigint AND r.fill_id=:'fill'::bigint AND t.quote_id=:'quote'
  AND t.institution_id='client' AND t.client_order_id='demo-only' AND t.pair='BTC/USDT' AND t.side='BUY'
  AND t.quantity=0.05 AND t.price=70070 AND r.quote_id=t.quote_id AND r.pair=t.pair AND r.revision=2
  AND i.institution_id=t.institution_id AND i.subject_id='client' AND i.client_order_id=t.client_order_id
  AND i.actor='buyer' AND i.channel='CUSTOMER' AND o.institution_id=t.institution_id AND o.client_order_id=t.client_order_id
  AND j.event_kind='CLIENT_TRADE' AND j.reference=t.id::text AND j.line_count=4
  AND o.receive_account=o.pay_account AND o.receive_account=(SELECT account_key FROM expected_accounts WHERE label='settle' AND currency='BTC')
  AND o.receive_currency='USDT' AND o.receivable=3503.5 AND o.pay_currency='BTC' AND o.payable=0.05
  AND o.review='' AND o.released=s.closed AND o.revision=CASE WHEN s.closed THEN 2 WHEN s.collected THEN 1 ELSE 0 END
  AND o.received=CASE WHEN s.collected THEN o.receivable ELSE 0 END
  AND o.delivered=CASE WHEN s.closed THEN o.payable ELSE 0 END
  AND h.institution_id='client' AND h.currency='USD' AND h.amount=3503.86 AND b.hold_id=h.id
  AND u.currency=h.currency AND b.institution_id=h.institution_id
  AND b.notional=h.amount AND d.consumed=h.amount AND u.used=CASE WHEN s.closed THEN 0 ELSE h.amount END
  AND b.asset='BTC' AND b.signed_quantity=0.05
  AND head.net_qty=CASE WHEN s.closed THEN 0 ELSE b.signed_quantity END
  AND NOT EXISTS(SELECT FROM budget_heads x WHERE (x.entity_id,x.institution_id,x.asset)<>('issuer','client','BTC')
                 AND x.net_qty<>0)
  AND (SELECT count(*)=2 AND bool_and(entity_id='issuer' AND currency='USD' AND
       CASE institution_id WHEN 'client' THEN used=u.used WHEN 'internal' THEN used=0 ELSE false END) FROM capacity_usage)
)
"""


# Venue and reversal rehearsals use the original open-trade snapshot.
_BOOKS = "settlement_step AS (SELECT closed,closed AS collected FROM stage)," + _SETTLEMENT_BOOKS


# Verify each document against the independently fixed rehearsal manifest,
# then tie the journal and allocation to that exact document. Comparing totals
# alone would accept two payments applied to the opposite customer or source.
_MATERIALS = r"""
manifest(proof,kind,leg,asset,amount,network,letter,recipient,allocation,step) AS (VALUES
 ('payment','RECEIPT','in','USDT','3503.5','ETHEREUM','a','','RECEIVE',1),
 ('delivery','DELIVERY','out','BTC','0.05','BITCOIN','b','wallet','DELIVER',2)
),
source_rows AS (
 SELECT m.*,p.entity_id,p.verifier,p.physical_key,p.occurred_us,c.statement_id,c.counter_key,
        p.body->'Legs'->0 AS evidence,p.body->'Legs'->0->'Leg' AS details
 FROM ops_movement_proofs p JOIN manifest m ON m.proof=p.proof
 JOIN ops_cash_proofs c ON (c.entity_id,c.proof,c.verifier)=(p.entity_id,p.proof,p.verifier)
 JOIN ops_movement_proof_roles r ON (r.entity_id,r.proof)=(p.entity_id,p.proof)
 WHERE p.entity_id='issuer' AND p.verifier='local-statement' AND p.prior_journal IS NULL
  AND r.role='PAYMENT' AND p.body->>'Kind'=m.kind AND p.body->>'Entity'=p.entity_id
  AND p.body->>'Party'='client' AND p.body->>'Verifier'=p.verifier AND p.body->'Fee'='null'::jsonb
  AND jsonb_array_length(p.body->'Legs')=1 AND p.source_hash=encode(sha256(convert_to(repeat(m.letter,64),'UTF8')),'hex')
  AND p.physical_key=p.original_key AND p.physical_key=encode(sha256(convert_to(m.network||'|'||p.source_hash,'UTF8')),'hex')
  AND p.body->'Legs'->0->'Leg'->>'reference'=p.source_hash
  AND c.statement_id='mv-'||p.physical_key AND c.event_id=m.proof AND c.detail_id=m.leg
  AND c.asset_class='VENUE' AND c.account_key='inventory' AND c.institution_id='client'
  AND c.counter_key=(SELECT account_key FROM expected_accounts WHERE label='pending' AND currency=m.asset)
  AND c.observed_us=p.occurred_us AND c.source->>'purpose'=m.kind AND c.source->>'asset'=m.asset
  AND c.source->>'amount'=m.amount AND c.source->>'direction'=upper(m.leg)
  AND c.source->>'at'=p.body->'Legs'->0->>'OccurredAt'
  AND EXISTS(SELECT FROM ops_payment_aliases x WHERE x.entity_id=p.entity_id AND x.source_hash=p.source_hash AND x.source_kind='MOVEMENT')
  AND EXISTS(SELECT FROM ops_payment_aliases x WHERE x.entity_id=p.entity_id AND x.source_hash=payment_alias(c.statement_id) AND x.source_kind='LEGACY')
),
checked_proofs AS (
 SELECT * FROM source_rows
 WHERE details->>'legId'=leg AND details->>'proof'=proof AND details->>'currency'=asset
  AND details->>'amount'=CASE WHEN leg='in' THEN amount ELSE '-'||amount END
  AND details->>'channel'=network AND details->>'network'=network AND details->>'ledgerKey'='inventory'
  AND details->>'externalId'='alpha-demo' AND details->>'externalVersion'='1'
  AND details->>'recipientId'=recipient AND details->>'recipientVersion'=CASE WHEN leg='in' THEN '' ELSE '1' END
  AND details->>'source'=CASE WHEN leg='in' THEN 'user-credit' ELSE '' END
  AND evidence->>'Counter'=counter_key AND evidence->>'TargetRef' ~ CASE WHEN leg='in' THEN '^$' ELSE '^[0-9a-f]{64}$' END
  AND extract(epoch FROM (evidence->>'OccurredAt')::timestamptz)*1000000=occurred_us
),
accepted AS (
 SELECT c.entity_id,c.actor,c.operation_id,c.action,r.receipt->'current' AS snapshot,
  'ops:'||encode(sha256(convert_to(c.actor||'|'||c.operation_id,'UTF8')),'hex') AS cash_ref,
  'ops:'||left(encode(sha256(convert_to(c.actor,'UTF8')),'hex'),32)||'-'||c.operation_id AS allocation_ref
 FROM ops_commands c JOIN ops_receipts r ON (r.entity_id,r.command_id)=(c.entity_id,c.id)
 WHERE c.entity_id='issuer' AND c.actor='finance' AND c.action IN ('CASH_REGISTER','SETTLEMENT_ALLOCATE')
   AND r.receipt->>'operationId'=c.operation_id AND r.receipt->'audit'->>'kind'=c.action
),
registered AS (
 SELECT p.entity_id,p.proof,p.step,p.allocation,j.id AS registration,c.id AS evidence_id,c.amount,c.institution_id
 FROM checked_proofs p JOIN ops_movement_legs l ON (l.entity_id,l.proof,l.leg_id)=(p.entity_id,p.proof,p.leg)
 JOIN ops_movements m ON (m.entity_id,m.operation_id)=(l.entity_id,l.operation_id)
 JOIN registry_movements g ON (g.entity_id,g.operation_id,g.leg_id)=(l.entity_id,l.operation_id,l.leg_id)
 JOIN accepted op ON (op.entity_id,op.operation_id)=(l.entity_id,l.operation_id) AND op.action='CASH_REGISTER'
 JOIN cash_evidence c ON c.entity_id=p.entity_id AND c.journal_id=m.journal_id AND c.operation_id=op.cash_ref
 JOIN ops_cash_state z ON (z.entity_id,z.proof,z.evidence)=(p.entity_id,p.proof,c.id)
 JOIN posting j ON (j.entity_id,j.id)=(m.entity_id,m.journal_id) AND j.event_kind=m.kind
 CROSS JOIN settlement_step s
 WHERE m.kind=p.kind AND m.party='client' AND m.party=g.party AND g.owner_kind='CUSTOMER'
  AND g.actor=op.actor AND g.direction=CASE WHEN p.leg='in' THEN 'INBOUND' ELSE 'OUTBOUND' END
  AND g.channel=p.network AND g.network=p.network AND g.currency=p.asset AND g.amount_text=p.amount
  AND g.ledger_key='inventory' AND g.external_id='alpha-demo' AND g.external_revision=1
  AND coalesce(g.recipient_id,'')=p.recipient AND g.target_ref=p.evidence->>'TargetRef'
  AND c.kind=p.kind AND c.institution_id='client' AND c.actor=op.actor AND c.account_key=g.ledger_key
  AND c.counter_key=p.counter_key AND c.observed_us=p.occurred_us AND c.statement_id=p.statement_id AND c.detail_id=p.leg
  AND c.amount=p.amount::numeric AND c.currency=p.asset AND z.original=j.id AND z.correction=0
  AND z.remaining=CASE WHEN s.closed OR (s.collected AND p.step=1) THEN '0' ELSE p.amount END
),
applied AS (
 SELECT p.proof,p.registration,k.id AS allocation_id
 FROM registered p JOIN settlement_actions a ON (a.entity_id,a.evidence_id)=(p.entity_id,p.evidence_id)
 JOIN obligations o ON (o.entity_id,o.id,o.institution_id)=(a.entity_id,a.obligation_id,a.institution_id)
 JOIN accepted alloc ON (alloc.entity_id,alloc.allocation_ref)=(a.entity_id,a.operation_id) AND alloc.action='SETTLEMENT_ALLOCATE'
 JOIN posting k ON (k.entity_id,k.id)=(a.entity_id,a.journal_id) AND k.event_kind='ALLOCATION' AND k.purpose=a.action
 WHERE o.trade_id=:'trade'::bigint AND a.actor=alloc.actor AND a.action=p.allocation AND a.revision=p.step AND a.delta=p.amount
  AND a.institution_id=p.institution_id AND a.corrects_id IS NULL AND a.review=''
  AND a.released=(p.step=2) AND a.effect=CASE WHEN p.step=1 THEN 'HOLD' ELSE 'RELEASE' END
  AND alloc.snapshot->>'id'='S-'||o.id AND alloc.snapshot->>'usageId'='U-'||o.hold_id
  AND alloc.snapshot->>'party'=o.institution_id AND alloc.snapshot->>'version'=(a.revision+1)::text
  AND alloc.snapshot->>'state'=CASE WHEN p.step=1 THEN 'DELIVERY' ELSE 'CLOSED' END
  AND alloc.snapshot->'allocationOnly'='true'::jsonb
  AND alloc.snapshot->'allocations'=jsonb_build_array(jsonb_build_object(
    'operationId',alloc.operation_id,'source',p.proof,'journal','J-'||k.id,'amount',trim_scale(a.delta)::text))
)
"""


# After trade, import/replay, receipt allocation, and full settlement/replay.
_COUNTS = {
    "journals": (3, 3, 6, 7), "entries": (8, 8, 14, 16), "audit_events": (4, 4, 7, 8),
    "customer_trades": (1, 1, 1, 1), "order_receipts": (1, 1, 1, 1), "order_intents": (1, 1, 1, 1),
    "obligations": (1, 1, 1, 1), "capacity_holds": (1, 1, 1, 1), "daily_limits": (1, 1, 1, 1),
    "ops_movement_proofs": (0, 2, 2, 2), "checked_proofs": (0, 2, 2, 2), "ops_cash_proofs": (0, 2, 2, 2),
    "ops_pending_payments": (0, 2, 0, 0), "ops_payment_aliases": (0, 4, 4, 4),
    "ops_movement_proof_roles": (0, 2, 2, 2), "ops_movements": (0, 0, 2, 2),
    "ops_movement_legs": (0, 0, 2, 2), "registry_movements": (0, 0, 2, 2), "cash_evidence": (0, 0, 2, 2),
    "registered": (0, 0, 2, 2), "settlement_actions": (0, 0, 1, 2), "applied": (0, 0, 1, 2),
    "accepted": (0, 0, 3, 4), "ops_commands": (0, 0, 3, 4), "ops_receipts": (0, 0, 3, 4),
    "ops_movement_reversals": (0, 0, 0, 0), "ops_movement_correction_proofs": (0, 0, 0, 0),
    "ops_correction_proofs": (0, 0, 0, 0), "cash_corrections": (0, 0, 0, 0), "deposit_lots": (0, 0, 0, 0),
}


def _digest(*tables):
    # Fixed relation names only. Hash on the server, never copy raw materials,
    # operations, receipts or account identifiers into the launcher.
    rows = ",".join(f"(SELECT jsonb_agg(to_jsonb(v) ORDER BY to_jsonb(v)::text) FROM {table} v)" for table in tables)
    return f"encode(sha256(convert_to(jsonb_build_array({rows})::text,'UTF8')),'hex')"


def financial_digests():
    """Compare the same original trade and mutable books in each rehearsal."""
    original = _digest("dimensions", "base_journals", "base_lines", "customer_trades", "order_receipts",
                       "order_intents", "obligations", "capacity_holds", "daily_limits", "budget_decisions")
    ledger = _digest("ledger_accounts", "journals", "entries", "audit_events", "capacity_usage", "budget_heads",
                     "ops_commands", "ops_receipts", "ops_movements", "ops_movement_legs", "registry_movements",
                     "cash_evidence", "settlement_actions")
    return original, ledger


def _query(step, fault):
    # Exclude scheduler, market data and availability refresh tables: the
    # financial ledger and immutable business facts are the measurement.
    counts = ",".join(f"(SELECT count(*) FROM {table})" for table in _COUNTS)
    original, ledger = financial_digests()
    proofs = _digest("ops_movement_proofs", "ops_cash_proofs", "ops_payment_aliases", "ops_movement_proof_roles")
    return f"""
WITH settlement_step AS (SELECT {'true' if step == 3 else 'false'} AS closed,
                                {'true' if step >= 2 else 'false'} AS collected),
{_SETTLEMENT_BOOKS},
{_MATERIALS},
dimensions AS (SELECT id,entity_id,label,account_key,currency FROM expected_accounts)
SELECT json_build_array(
 (SELECT system_identifier::text FROM pg_control_system()),json_build_array({counts}),
 json_build_array(balances,lines,bound,
   (SELECT count(DISTINCT occurred_us)<=1 AND count(*)=count(DISTINCT proof) FROM checked_proofs),
   (SELECT count(*)=count(DISTINCT proof) AND count(*)=count(DISTINCT registration) FROM registered) AND
   (SELECT count(*)=count(DISTINCT proof) AND count(*)=count(DISTINCT registration)
         AND count(*)=count(DISTINCT allocation_id) FROM applied),
   ({_SIGNAL if fault else _CLEAN})),
 {original},{ledger},{proofs})
FROM book_checks CROSS JOIN trade_check;
"""


def _read(run, step, *, fault=False):
    return _validate(run, step, _psql(run, _query(step, fault)), fault)


def _validate(run, step, data, fault):
    try:
        row = json.loads(data)
    except (ValueError, TypeError, RecursionError):
        raise app.LocalError(_READ) from None
    app.require(type(row) is list and len(row) == 6, _READ)
    cluster, counts, checks, original, ledger, proofs = row
    app.require(isinstance(cluster, str) and re.fullmatch(r"[1-9][0-9]{15,19}", cluster)
                and (not run.cluster or run.cluster == cluster), _ISOLATION)
    app.require(type(counts) is list and len(counts) == len(_COUNTS), _READ)
    for actual, (table, expected) in zip(counts, _COUNTS.items()):
        app.require(type(actual) is int and actual == expected[step], "临时账本笔数不符 " + table)
    app.require(type(checks) is list and len(checks) == 6, _READ)
    for actual, message in zip(checks, ("逐户余额不符", "借贷逐笔不符", "原成交或履约不符",
                                        "凭据批次不符", "资金来源关联不符", _FAULT if fault else _ISOLATION)):
        app.require(actual is True, message)
    app.require(all(isinstance(value, str) and _HASH.fullmatch(value) for value in (original, ledger, proofs)), _READ)
    if run.phase != "start":
        app.require(original == run.original, "原成交或期初事实被改写")
        new_posting = step >= 2 and run.phase != "settled"
        app.require((ledger != run.ledger) == new_posting and (ledger != run.opening) == (step >= 2),
                    "导入或核销的账本差分不符")
        app.require((proofs != run.proofs) == (step == 1), "原件被修改或未生效")
    return replace(run, cluster=cluster, original=original, ledger=ledger, proofs=proofs,
                   opening=run.opening or ledger, phase=("before", "recorded", "collected", "settled")[step])


def before(root, tools, receipt):
    """Bind the fresh cluster and the exact API trade; return opaque in-memory state."""
    app.require(isinstance(tools, Path) and tools.is_absolute() and type(receipt) is dict, _ISOLATION)
    for key, pattern in (("orderId", r"O[1-9][0-9]{0,18}"), ("fillId", r"F[1-9][0-9]{0,18}"),
                         ("quoteId", r"[A-Za-z0-9][A-Za-z0-9_-]{0,63}")):
        app.require(isinstance(receipt.get(key), str) and re.fullmatch(pattern, receipt[key]), _READ)
    expected = {"clientOrderId": "demo-only", "pair": "BTC/USDT", "side": "BUY",
                "quantity": "0.05", "price": "70070", "amount": "3503.5"}
    app.require(all(receipt.get(key) == value for key, value in expected.items()), _READ)
    files = _local(root)
    state = _Run(root, tools / "psql", files, receipt["orderId"][1:], receipt["fillId"][1:], receipt["quoteId"])
    return _read(state, 0)


def _expect(run, phase):
    app.require(type(run) is _Run and run.phase == phase, _READ)


def unchanged(run):
    """A missing proof must not reserve a command, book funds or create a proof."""
    _expect(run, "before")
    _read(run, 0)


def recorded(run):
    """Only the two verified statements may change, with no new posting."""
    _expect(run, "before")
    return _read(run, 1)


# Only these fixed sources may be projected into the otherwise unchanged
# read-only query. No rows in the disposable cluster are edited. A parser
# failure, stale SQL, or wrong assertion firing never counts as detection.
_RECEIPT_FAILURE = "临时账本笔数不符 applied"
_MISSING_HOLD = "原成交或履约不符"
_COLLECTED_CONTROLS = (
    ("capacity_usage", "t.institution_id='client'", "'used',0", _MISSING_HOLD),
    ("capacity_usage", "t.institution_id='internal'", "'used',1", _MISSING_HOLD),
    ("budget_heads", "t.institution_id='client' AND t.asset='BTC'", "'net_qty',0", _MISSING_HOLD),
    ("ledger_accounts", "t.owner_key='client' AND t.subaccount='UNALLOCATED' AND t.currency='BTC'",
     "'balance',0", "逐户余额不符"),
    ("ops_receipts", "t.receipt->'current'->>'state'='DELIVERY'",
     "'receipt',jsonb_set(t.receipt,'{current,usageId}',to_jsonb('U-999'::text))", _RECEIPT_FAILURE),
    ("ops_receipts", "t.receipt->'current'->>'state'='DELIVERY'",
     "'receipt',jsonb_set(t.receipt,'{current,state}',to_jsonb('CLOSED'::text))", _RECEIPT_FAILURE),
    ("ops_receipts", "t.receipt->'current'->>'state'='DELIVERY'",
     "'receipt',jsonb_set(t.receipt,'{current,allocations,0,journal}',to_jsonb('J-999'::text))", _RECEIPT_FAILURE),
)


def _check_collected_controls(run):
    query = _query(2, False)
    start = "WITH settlement_step AS"
    app.require(query.count(start) == 1, _READ)
    for table, predicate, change, target in _COLLECTED_CONTROLS:
        altered = f"""WITH {table} AS (
 SELECT (jsonb_populate_record(t,CASE WHEN {predicate}
                    THEN jsonb_build_object({change}) ELSE '{{}}'::jsonb END)).*
 FROM public.{table} t
), settlement_step AS"""
        data = _psql(run, query.replace(start, altered))
        try:
            _validate(run, 2, data, False)
        except app.LocalError as error:
            if str(error) == target:
                continue
            raise
        raise app.LocalError("收款核销反例未检出 " + table)


def collected(run):
    """Both movements are registered, only the receipt has been allocated."""
    _expect(run, "recorded")
    snapshot = _read(run, 2)
    _check_collected_controls(run)
    return snapshot


def settled(run):
    """Both cash movements and both allocations must be present exactly once."""
    _expect(run, "collected")
    return _read(run, 3)


def replayed(run):
    """Verify unchanged committed facts and receipts across replay of all four operations."""
    _expect(run, "settled")
    _read(run, 3)


def install_failure(run):
    """Call only in the second disposable instance, before sending SETTLE."""
    unchanged(run)
    app.require(_psql(run, _INSTALL, install=True).strip() == b"INSTALLED", _FAULT)


def rolled_back(run):
    """Require the intended fault and a clean independent post-rollback read."""
    _expect(run, "before")
    _read(run, 0, fault=True)
