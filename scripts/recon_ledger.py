"""Compare the T43 venue cut with the original customer and spot books.

All reads reuse the private PG19 witness. No application projection computes the
expected discrepancy, and no browser payload supplies a source amount or SQL.
"""
from dataclasses import dataclass
from datetime import date, timedelta
from hashlib import sha256
import json
import re

import local_demo as app
import material_ledger as ledger
import venue_ledger as venue


@dataclass(repr=False)
class _State:
    run: ledger._Run
    dispatch: str
    proof: str
    booked: str
    balances: str = ""
    stage: int = 0
    cut_id: int = 0
    cut_us: int = 0
    day: str = ""
    batch: str = ""
    finding: str = ""
    digests: tuple = ()


_REASON = "核对本批场所可用余额及独立更正，保留原差额"
_INVALID = "对账见证格式无效"


def _binding(finding):
    # reconboard.Line.Binding() seals the *unexplained*, normalized line.
    # The raw sheet uses Reference=BTC. The operator sees the local trace.
    line = dict(id=finding, version="1", layer="EXTERNAL", code="RECON-03", asset="BTC",
                venue="alpha", account="demo", reference="inventory", field="AVAILABLE",
                expected="2.02", observed="2.03", difference="0.01", tolerance="0",
                state="DIFFERENCE", severity="RED", reason="DIFFERENCE", proof="",
                recordedBy="", recordedAt="", verification=None)
    return sha256(json.dumps(line, separators=(",", ":")).encode()).hexdigest()


# The one scheduler runs throughout the rehearsal. Its demo-* cuts need
# neither a fixed count nor a fixed relationship between cut and run IDs.
_TARGET = """
authority AS (
 SELECT u.entity_id,u.principal,u.revision
 FROM access_users u JOIN access_revisions h USING(entity_id,principal,revision)
 WHERE u.entity_id='issuer' AND u.principal='finance' AND u.revision=1
   AND u.enabled AND NOT u.locked AND h.enabled AND h.actor='local-importer' AND h.profile=u.profile
   AND h.profile @> '{"Organization":"issuer","Principal":"finance","Role":"operator","TradingLead":false,
     "Account":"","Accounts":[{"ID":"client","Internal":false},{"ID":"internal","Internal":true}],
     "Grants":["OPS_CONTEXT",
     "OPS_ALL_PARTIES","OPS_ALL_ACCOUNTS","EXTERNAL_READ","EXTERNAL_REVIEW",
     "AUDIT_READ","RECON_READ","RECON_VERIFY"]}'::jsonb
   AND jsonb_array_length(h.profile->'Grants')=8 AND jsonb_array_length(h.profile->'Accounts')=2
   AND NOT EXISTS(SELECT FROM access_users a WHERE a.profile->'Grants' ? 'RECON_VERIFY'
                  AND (a.entity_id,a.principal)<>(u.entity_id,u.principal))
),
cut AS (SELECT c.*,c.xmin AS tx FROM recon_cuts c WHERE c.reference='venue-close'),
batch AS (SELECT r.*,r.xmin AS tx,'B-'||r.id AS label,'D-'||r.id||'-1' AS finding
          FROM recon_runs r WHERE r.reference='venue-close'),
venue_trade AS (
 SELECT o.id AS order_id,o.client_order_id AS client,f.id AS fill_id,
        ((extract(epoch FROM f.executed_at)*1000000)::bigint)::text AS executed
 FROM venue_orders o JOIN venue_fills f ON (f.entity_id,f.order_id)=(o.entity_id,o.id)
 WHERE o.entity_id='issuer' AND f.trade_id='sim-39-1-1'
),
scope_ok AS (
 SELECT s.id FROM ops_recon_scopes s JOIN cut c USING(entity_id,zone)
 JOIN ops_receipts a ON a.entity_id=c.entity_id AND a.receipt#>>'{audit,kind}'='EXTERNAL_REVIEW'
 WHERE s.entity_id='issuer' AND s.zone='Asia/Hong_Kong' AND s.proof='recon-scope'
   AND s.verifier='local-recon' AND s.no_banks AND c.actor=s.verifier AND c.owner_key='finance'
   AND c.brokers='[]'::jsonb AND s.xmin=c.tx
   AND a.recorded_at<=s.recorded_at AND pg_visible_in_snapshot(a.recon_xid,c.snapshot::pg_snapshot)
   AND c.captured_us BETWEEN extract(epoch FROM s.recorded_at)*1000000
                         AND extract(epoch FROM statement_timestamp())*1000000
   AND s.business_day=(to_timestamp(c.captured_us/1000000) AT TIME ZONE s.zone)::date
   AND s.limits='[{"Code":"RECON-03","Venue":"alpha","Account":"demo","Asset":"BTC","Amount":"0"},
                  {"Code":"RECON-03","Venue":"alpha","Account":"demo","Asset":"USDT","Amount":"0"}]'::jsonb
   AND c.material->'BankSnapshot'=jsonb_build_object('Accounts','[]'::jsonb,'Scope',
       jsonb_build_object('NoBanks',true,'Proof',s.proof,'Limits',s.limits))
)
"""

# Independent manifest. Only the BTC AVAILABLE observation differs. Do not use
# recon_material(), the board view, or the imported statement as an oracle.
_FIELDS = """
external_fields AS (
 SELECT v.* FROM venue_trade f CROSS JOIN LATERAL (VALUES
  (1,'ORDER','BTC/USDT',f.client,'STATE','PARTIAL'),
  (2,'ORDER','BTC/USDT',f.client,'SIDE','BUY'),
  (3,'ORDER','BTC/USDT',f.client,'QUANTITY','0.05'),
  (4,'ORDER','BTC/USDT',f.client,'FILLED','0.02'),
  (5,'ORDER','BTC/USDT',f.client,'REMOTE_ID','sim-39-1'),
  (6,'FILL','BTC/USDT','sim-39-1-1','ORDER_ID',f.client),
  (7,'FILL','BTC/USDT','sim-39-1-1','QUANTITY','0.02'),
  (8,'FILL','BTC/USDT','sim-39-1-1','PRICE','70000'),
  (9,'FILL','BTC/USDT','sim-39-1-1','FEE','0'),
  (10,'FILL','BTC/USDT','sim-39-1-1','FEE_ASSET','NONE'),
  (11,'FILL','BTC/USDT','sim-39-1-1','EXECUTED_US',f.executed),
  (12,'BALANCE','BTC','BTC','AVAILABLE','2.02'),
  (13,'BALANCE','BTC','BTC','FROZEN','0'),
  (14,'BALANCE','USDT','USDT','AVAILABLE','196500'),
  (15,'BALANCE','USDT','USDT','FROZEN','2100')
 ) v(ord,kind,asset,ref,field,expected)
),
local_fields(code,trace,asset,field,expected) AS (
 VALUES ('RECON-01','BTC/USDT','BTC/USDT','NET','-0.03'),
        ('RECON-04','BTC','BTC','TRIAL','0'),('RECON-04','USDT','USDT','TRIAL','0'),
        ('RECON-05','BTC/USDT','BTC/USDT','TRADING','0.03'),
        ('RECON-06','BTC/USDT','BTC/USDT','POSITION','-0.03'),
        ('RECON-06','BTC/USDT','BTC/USDT','REVISION','2'),
        ('RECON-07','O'||:'trade','BTC/USDT','LEG','EXACT'),
        ('SETTLE-04','client','USD','USED','3503.86'),('SETTLE-04','internal','USD','USED','0')
 UNION ALL SELECT 'RECON-02','H'||order_id,'BTC/USDT','SUM','0.02' FROM venue_trade
 UNION ALL SELECT 'RECON-04',account_key,currency,'ENTRIES',trim_scale(balance)::text FROM ledger_accounts
 UNION ALL SELECT 'RECON-06','E'||event_id,'BTC/USDT','ROLLING',trim_scale(net)::text FROM risk_legs
 UNION ALL SELECT 'SETTLE-01','S'||id,'USDT','UNPAID','3503.5' FROM obligations
 UNION ALL SELECT 'SETTLE-02','S'||id,'BTC','UNDELIVERED','0.05' FROM obligations
 UNION ALL SELECT 'SETTLE-04','B'||decision_id||'/H'||hold_id||'/S'||id,'USD','HOLD','3503.86' FROM obligations
 UNION ALL SELECT 'SETTLE-04',business_day::text,'USD','DAILY','3503.86' FROM daily_limits
),
metrics AS (
 SELECT code AS "Check",trace,asset,field,expected AS value,expected AS compare,
        '' AS venue,'' AS account,'LOCAL' AS kind,trace AS reference FROM local_fields
 UNION ALL
 SELECT CASE WHEN ord<=11 THEN 'RECON-02' ELSE 'RECON-03' END,
    CASE kind WHEN 'ORDER' THEN 'H'||f.order_id WHEN 'FILL' THEN 'H'||f.order_id||'/F'||f.fill_id ELSE 'inventory' END,
    asset,field,expected,'','alpha','demo',kind,ref FROM external_fields CROSS JOIN venue_trade f
),
price_source AS (
 SELECT t.id,t.entity_id AS entity,t.institution_id AS institution,t.pair,t.side,'0.05'::text AS quantity,
    '70070'::text AS price,t.quote_id AS quote,r.receipt,q.snapshot,q.product_revision AS productrev,
    q.fiat_revision AS fiatrev,q.created_us AS created,false AS manual,i.definition AS product,e.payload AS booking,
    -- 3503.5 USDT at the ask that this order stored, rounded up to the cent.
    jsonb_build_object('Notional','3503.86','Held','3503.86','Currency','USD','AtUS',r.filled_us,'FX',x.fx) AS charge
 FROM customer_trades t JOIN order_receipts r ON (r.entity_id,r.trade_id)=(t.entity_id,t.id)
 JOIN order_quotes q ON (q.entity_id,q.quote_id)=(t.entity_id,t.quote_id)
 JOIN instrument_versions i ON (i.entity_id,i.institution_id,i.pair,i.revision)=
    (q.entity_id,q.institution_id,q.pair,q.product_revision)
 JOIN obligations o ON (o.entity_id,o.trade_id)=(t.entity_id,t.id)
 JOIN budget_decisions b ON (b.entity_id,b.id)=(o.entity_id,o.decision_id)
 CROSS JOIN LATERAL (SELECT b.evidence->'FX' AS fx) x
 JOIN risk_events e ON e.entity_id=t.entity_id AND e.id=r.fill_id AND e.kind='CLIENT'
 WHERE t.id=:'trade'::bigint AND r.fill_id=:'fill'::bigint AND q.quote_id=:'quote' AND q.parent_id IS NULL
   AND x.fx @> '{"From":"USDT","Into":"USD","Rate":"1.0001","Source":"@ORIGIN@"}'::jsonb
   AND r.filled_us>=(x.fx->>'FromUS')::bigint AND r.filled_us<(x.fx->>'UntilUS')::bigint
),
material_ok AS (
 SELECT c.id FROM cut c CROSS JOIN venue_trade f CROSS JOIN price_source t
 WHERE c.material-'BankSnapshot'=jsonb_build_object(
   'LastTrade',t.id,'LastFill',f.fill_id,'LastJournal',(SELECT max(id) FROM journals),
   'LastEvent',(SELECT max(id) FROM risk_events),'LastAllocation',0,
   'Trades',jsonb_build_array(to_jsonb(t)),
   -- Independent 00034 amounts. Customer risk -0.05, principal +0.05,
   -- venue fill -0.02. The desk has 0.03 BTC left.
   'Metrics',(SELECT jsonb_agg(to_jsonb(m) ||
       CASE WHEN "Check"='RECON-05' AND field='TRADING' THEN
            jsonb_build_object('clientRisk','-0.05','otherPrincipal','0.05')
       ELSE '{}'::jsonb END ORDER BY "Check",trace,asset,field) FROM metrics m))
)
""".replace("@ORIGIN@", app.FIXTURE_ORIGIN)


# Check the stored Go report, including the pre-insert zero ID. The generated
# database ID (not this zero) determines the board and finding identifiers.
_REPORT = """
sheet_ok AS (
 SELECT b.id FROM batch b JOIN cut c ON b.entity_id=c.entity_id AND b.cut_id=c.id
 WHERE b.actor=c.actor AND b.owner_key=c.owner_key AND b.tx<>c.tx
   AND extract(epoch FROM b.recorded_at)*1000000>=c.captured_us AND b.recorded_at<=statement_timestamp()
   AND b.evidence=jsonb_build_array(jsonb_build_object(
    'Entity','issuer','Venue','alpha','Account','demo','Cursor','venue-statement','CutUS',c.captured_us,
    'Rows',(SELECT jsonb_agg(jsonb_build_object(
       'Kind',kind,'Asset',asset,'Reference',ref,'Field',field,
       'Value',CASE WHEN ord=12 THEN '2.03' ELSE expected END) ORDER BY ord) FROM external_fields)))
),
report_ok AS (
 SELECT b.id FROM batch b JOIN cut c ON b.entity_id=c.entity_id AND b.cut_id=c.id
 WHERE b.result=jsonb_build_object(
   'ID',0,'Reference','venue-close','Actor','local-recon','Owner','finance',
   'Cut',(c.material-'Trades'-'Metrics'-'BankSnapshot') || jsonb_build_object(
      'ID',c.id,'Entity',c.entity_id,'Zone',c.zone,'Snapshot',c.snapshot,
      'At',rtrim(rtrim(to_char(timestamp 'epoch'+c.captured_us*interval '1 microsecond',
                     'YYYY-MM-DD"T"HH24:MI:SS.US'),'0'),'.')||'Z'),
   'Cursors','[{"Venue":"alpha","Account":"demo","Cursor":"venue-statement"}]'::jsonb,
   'Checks','[
    {"Code":"RECON-01","State":"MATCH","Count":1},{"Code":"RECON-02","State":"MATCH","Count":12},
    {"Code":"RECON-03","State":"ALERT","Count":4},{"Code":"RECON-04","State":"MATCH","Count":18},
    {"Code":"RECON-05","State":"MATCH","Count":1},{"Code":"RECON-06","State":"MATCH","Count":4},
    {"Code":"RECON-07","State":"MATCH","Count":2},{"Code":"RECON-08","State":"EMPTY","Count":0},
    {"Code":"SETTLE-01","State":"MATCH","Count":1},{"Code":"SETTLE-02","State":"MATCH","Count":1},
    {"Code":"SETTLE-03","State":"EMPTY","Count":0},{"Code":"SETTLE-04","State":"MATCH","Count":4}
   ]'::jsonb,
   'Findings','[{"ID":1,"Version":1,"Check":"RECON-03","Trace":"inventory","Venue":"alpha",
       "Account":"demo","Kind":"BALANCE","Asset":"BTC","Reference":"BTC","Field":"AVAILABLE",
       "Expected":"2.02","Observed":"2.03","Difference":"0.01","Reason":"DIFFERENCE","Notes":[]}]'::jsonb)
),
differences AS (
 SELECT e.id AS resolved FROM batch b CROSS JOIN LATERAL jsonb_array_elements(b.result->'Findings') f
 LEFT JOIN ops_live_recon_explanations e ON e.entity_id=b.entity_id AND e.run_id=b.id
   AND e.finding_key='D-'||b.id||'-'||(f->>'ID') AND e.revision=(f->>'Version')::bigint
),
unexplained AS (SELECT FROM differences WHERE resolved IS NULL),
scheduler_ok AS (
 SELECT count(*)>0 AND bool_and(coalesce(
    c.reference ~ '^demo-[0-9]{8}T[0-9]{4}Z$' AND c.entity_id='issuer' AND c.zone='Asia/Hong_Kong'
    AND c.actor='scheduler' AND c.owner_key='finance' AND b.actor=c.actor AND b.owner_key=c.owner_key
    AND b.cut_id=c.id AND b.evidence='null'::jsonb AND b.result->'Cursors'='[]'::jsonb,false)) AS ok
 FROM (SELECT * FROM recon_cuts WHERE reference<>'venue-close') c
 FULL JOIN (SELECT * FROM recon_runs WHERE reference<>'venue-close') b USING(entity_id,reference)
)
"""


# A rejected admission has no ops_command. Pair the two immutable access
# events per HTTP request, then bind only the first OK to the committed
# command. Replay gets its own pair, never a second explanation or receipt.
_ACTIONS = """
events AS (
 SELECT e.*,e.xmin AS tx,row_number() OVER w AS pos,lag(e.occurred_at) OVER w AS previous
 FROM access_events e WHERE resource='RECON_VERIFY' WINDOW w AS (ORDER BY id)
),
first_refusal AS (SELECT * FROM events WHERE pos<=2),
attempts AS (
 SELECT a.pos, a.request_id,a.peer,a.occurred_at AS admitted,z.occurred_at AS finished,z.tx
 FROM events a JOIN events z ON z.pos=a.pos+1 CROSS JOIN authority h CROSS JOIN batch b
 WHERE a.pos IN (1,3,5,7) AND a.outcome='ADMITTED'
   AND z.outcome=CASE WHEN a.pos IN (1,3) THEN 'REJECTED' ELSE 'OK' END
   AND a.request_id<>'' AND z.request_id=a.request_id AND a.peer='127.0.0.1' AND z.peer=a.peer
   AND (a.entity_id,a.principal,a.revision,a.site,a.action,a.target)=
       (h.entity_id,h.principal,h.revision,'ops','CONFIGURE','')
   AND (z.entity_id,z.principal,z.revision,z.site,z.action,z.target)=
       (a.entity_id,a.principal,a.revision,a.site,a.action,a.target)
   AND a.tx<>z.tx AND a.tx<>b.tx AND z.tx<>b.tx
   AND a.occurred_at>=coalesce(a.previous,b.recorded_at) AND z.occurred_at>=a.occurred_at
   AND z.occurred_at<=statement_timestamp()
   AND (a.pos=1 OR a.occurred_at>=(SELECT recorded_at FROM ops_recon_corrections))
),
requests AS (SELECT DISTINCT request_id FROM attempts),
correction_ok AS (
 SELECT p.id FROM ops_recon_corrections p JOIN batch b ON p.entity_id=b.entity_id AND p.run_id=b.id
 JOIN attempts a ON a.pos=1
 WHERE p.finding_key=b.finding AND p.revision=1 AND p.verifier='local-recon' AND p.proof='recon-corrected'
   AND p.recorded_at BETWEEN a.finished AND statement_timestamp() AND p.xmin<>a.tx AND p.xmin<>b.tx
),
applied AS (
 SELECT c.id FROM ops_commands c JOIN ops_receipts r ON r.entity_id=c.entity_id AND r.command_id=c.id
 JOIN attempts a ON a.pos=5 AND a.request_id=c.request_id AND a.peer=c.peer
 JOIN ops_recon_explanations x ON x.entity_id=c.entity_id AND x.operation_id=c.operation_id
 JOIN ops_recon_corrections p ON (p.entity_id,p.run_id,p.finding_key,p.revision,p.proof)=
                                 (x.entity_id,x.run_id,x.finding_key,x.revision,x.proof)
 JOIN batch b ON b.entity_id=p.entity_id AND b.id=p.run_id JOIN cut k ON b.cut_id=k.id
 WHERE c.actor='finance' AND c.action='RECON_VERIFY' AND c.auth_revision=1
   AND c.operation_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'
   AND x.actor=c.actor AND x.actor<>p.verifier AND x.journal_id IS NULL AND x.reason='@REASON@'
   AND c.xmin=x.xmin AND x.xmin=r.xmin AND r.xmin=a.tx AND r.xmin<>p.xmin
   AND r.recon_xid::text=r.xmin::text AND NOT pg_visible_in_snapshot(r.recon_xid,k.snapshot::pg_snapshot)
   AND c.started_at BETWEEN a.admitted AND x.recorded_at AND r.recorded_at BETWEEN x.recorded_at AND a.finished
   AND r.party='' AND r.subject_id='' AND r.account_key='' AND r.global_access
   AND c.fingerprint=encode(sha256(convert_to(format('["issuer","finance","RECON_VERIFY","%s",{}]',
     encode(sha256(convert_to(format(
       '["issuer","RECON_VERIFY",{"operationId":"%s","batch":"%s","findingId":"%s","expectedVersion":"1","proof":"recon-corrected","reason":"%s"}]',
       c.operation_id,b.label,b.finding,x.reason),'UTF8')),'hex')),'UTF8')),'hex')
   AND r.receipt=jsonb_build_object('operationId',c.operation_id,'revision',c.id::text,'status','APPLIED',
     'audit',jsonb_build_object('section','reconciliations','operationId',c.operation_id,'resourceId',b.finding,
       'kind','RECON_VERIFY','oldValue','OPEN','newValue','VERIFIED','currency','BTC','version','1',
       'actor',c.actor,'reason',x.reason,
       'effectiveAt',to_char(c.started_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.MS"Z"')))
)
""".replace("@REASON@", _REASON)


def _counts(step):
    cut, sheet, proof, verified = (int(step >= index) for index in (1, 2, 4, 5))
    attempts = int(step >= 3) + 3*verified
    return dict(authority=1, venue_trade=1, ops_recon_scopes=cut, cut=cut, scope_ok=cut, material_ok=cut,
                batch=sheet, sheet_ok=sheet, report_ok=sheet, differences=sheet, unexplained=sheet-verified,
                recon_notes=0, ops_recon_banks=0, events=2*attempts, attempts=attempts, requests=attempts,
                ops_recon_corrections=proof, correction_ok=proof,
                ops_recon_explanations=verified, ops_live_recon_explanations=verified, applied=verified,
                ops_commands=1+verified, ops_receipts=1+verified)


def _query():
    # Re-run the same stage-four venue witness in this very snapshot. Restrict
    # just its command/receipt namespace; count *all* commands and receipts
    # separately, so a second financial action cannot hide in that filter.
    prior = venue._query(4).strip().removesuffix(";")
    counts = ",".join(f"(SELECT count(*) FROM {table})" for table in _counts(0))
    source = ledger._digest("external_fill_proofs", "order_quotes", "budget_decisions", "risk_events",
                            "risk_legs", "position_events", "hedge_tasks", "hedge_fill_costs",
                            "hedge_recovery_queue", "pending_hedges", "access_revisions")
    return f"""
WITH previous_books AS (
 WITH ops_commands AS (SELECT * FROM public.ops_commands WHERE action='EXTERNAL_REVIEW'),
      ops_receipts AS (SELECT r.* FROM public.ops_receipts r JOIN ops_commands c
                       ON (c.entity_id,c.id)=(r.entity_id,r.command_id))
 SELECT doc FROM ({prior}) AS prior(doc)
),
{_TARGET},{_FIELDS},{_REPORT},{_ACTIONS}
SELECT json_build_array(
 (SELECT doc FROM previous_books),
 json_build_array(coalesce((SELECT id FROM cut),0),coalesce((SELECT captured_us FROM cut),0),
    coalesce((SELECT business_day::text FROM ops_recon_scopes),''),coalesce((SELECT id FROM batch),0),
    coalesce((SELECT binding FROM ops_recon_corrections),'')),
 json_build_array({counts}),(SELECT ok FROM scheduler_ok),
 json_build_array({source},{ledger._digest("cut", "ops_recon_scopes")},{ledger._digest("batch")},
    {ledger._digest("first_refusal")},{ledger._digest("ops_recon_corrections")},
    {ledger._digest("ops_recon_explanations", "applied")}));
"""


def _books(s, doc):
    app.require(type(doc) is list and len(doc) == 15 and
                all(type(x) is str and ledger._HASH.fullmatch(x) for x in doc[1:7]), _INVALID)
    cluster, original, balances, dispatch, _, proof, booked, *checks = doc
    app.require(cluster == s.run.cluster and original == s.run.original and balances != s.run.ledger
                and (not s.stage or balances == s.balances)
                and (dispatch, proof, booked) == (s.dispatch, s.proof, s.booked)
                and all(x is True for x in checks), "对账期间原账、外单、占用或库存不符")


def _identity(s, step, row):
    app.require(type(row) is list and len(row) == 5, _INVALID)
    cut_id, cut_us, day, run_id, binding = row
    app.require(all(type(x) is int and 0 <= x < 2**63 - 1 for x in (cut_id, cut_us, run_id))
                and type(day) is str and type(binding) is str, _INVALID)
    if step:
        app.require(cut_id > 0 and 10**15 <= cut_us < 10**16, "缺少对账切片")
        hong_kong = date(1970, 1, 1) + timedelta(days=(cut_us + 28_800_000_000) // 86_400_000_000)
        app.require(day == hong_kong.isoformat(), "对账日不符")
    if step != 1:
        app.require((cut_id, cut_us, day) == (s.cut_id, s.cut_us, s.day), "对账切片变更")
    app.require((run_id > 0) == (step >= 2), "对账批次时序不符")
    batch, finding = (f"B-{run_id}", f"D-{run_id}-1") if run_id else ("", "")
    if step != 2:
        app.require((batch, finding) == (s.batch, s.finding), "对账批次变更")
    app.require(binding == (_binding(finding) if step >= 4 else ""), "更正与原差异绑定不符")
    return cut_id, cut_us, day, batch, finding


def _read(s, step):
    app.require(type(s) is _State and type(s.stage) is int and s.stage == step, "对账见证阶段不符")
    data = ledger._psql(s.run, _query())
    try:
        row = json.loads(data)
    except (ValueError, TypeError, RecursionError):
        raise app.LocalError(_INVALID) from None
    app.require(type(row) is list and len(row) == 5, _INVALID)
    books, identity, counts, scheduler, digests = row
    _books(s, books)
    app.require(scheduler is True, "定时对账与场所对账混用")
    expected = _counts(step)
    app.require(type(counts) is list and len(counts) == len(expected), _INVALID)
    for actual, (name, wanted) in zip(counts, expected.items()):
        app.require(type(actual) is int and actual == wanted, "对账见证不符 " + name)
    fields = _identity(s, step, identity)
    app.require(type(digests) is list and len(digests) == 6 and
                all(type(x) is str and ledger._HASH.fullmatch(x) for x in digests), _INVALID)
    if step:
        app.require(len(s.digests) == len(digests) and all(
            (digest != s.digests[i]) == (i == step) for i, digest in enumerate(digests)), "原件变更或阶段无新增")
    s.cut_id, s.cut_us, s.day, s.batch, s.finding = fields
    s.balances, s.digests, s.stage = books[2], tuple(digests), step+1
    return s


def before(v):
    """Continue only from a completed spot run with fresh post-booking stock."""
    app.require(type(v) is venue._State and type(v.stage) is int and v.stage == 5 and v.stock_fresh is True
                and type(v.run) is ledger._Run and v.run.phase == "before"
                and type(v.run.cluster) is str and re.fullmatch(r"[1-9][0-9]{15,19}", v.run.cluster)
                and all(type(x) is str and ledger._HASH.fullmatch(x) for x in
                        (v.run.original, v.run.ledger, v.dispatch, v.observation, v.proof, v.booked)),
                "对账前须完成外单核实和库存观察")
    return _read(_State(v.run, v.dispatch, v.proof, v.booked), 0)


def cut(s):
    return _read(s, 1)


# The rate stored with the order and its copy in the cut take the same value, so
# they always agree. Only the fixed expectation can tell a wrong one. The first
# value is the real one and must pass. No row in the cluster is edited.
_RATES = (("Source", app.FIXTURE_ORIGIN), ("Source", "another-source"), ("Rate", "1.0002"), ("UntilUS", 1))


def check_rate(s):
    """Call right after cut. Each wrong rate must fail material_ok and nothing else."""
    app.require(type(s) is _State and type(s.stage) is int and s.stage == 2, "对账见证阶段不符")
    for i, (field, value) in enumerate(_RATES):
        query, wrong = _query(), f"'{{{field}}}','{json.dumps(value)}'::jsonb)"
        for old, new in (("(SELECT b.evidence->'FX' AS fx)", f"(SELECT jsonb_set(b.evidence->'FX',{wrong} AS fx)"),
                         ("WHERE c.material-'BankSnapshot'=",
                          f"WHERE jsonb_set(c.material,'{{Trades,0,charge,FX,{field}}}',{wrong.split(',', 1)[1]}-'BankSnapshot'=")):
            app.require(query.count(old) == 1, _INVALID)
            query = query.replace(old, new)
        try:
            counts = json.loads(ledger._psql(s.run, query))[2]
        except (ValueError, TypeError, RecursionError, IndexError, KeyError):
            raise app.LocalError(_INVALID) from None
        app.require(counts == list(dict(_counts(1), material_ok=int(i == 0)).values()), "汇率反例未检出 " + field)


def captured(s):
    return _read(s, 2)


def unproven(s):
    return _read(s, 3)


def corrected(s):
    return _read(s, 4)


def final(s):
    return _read(s, 5)
