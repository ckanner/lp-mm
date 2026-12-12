-- +goose Up
-- Capture one MVCC statement snapshot. Rechecking tomorrow never compares
-- yesterday's statement with today's live balances. Caps and posting are
-- deliberately outside the privileges needed by the collector.
CREATE TABLE recon_cuts (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 entity_id text NOT NULL, reference text NOT NULL, actor text NOT NULL, owner_key text NOT NULL,
 zone text NOT NULL, captured_us bigint NOT NULL CHECK(captured_us>0),
 snapshot text NOT NULL, brokers jsonb NOT NULL, material jsonb NOT NULL CHECK(jsonb_typeof(material)='object'),
 UNIQUE(entity_id,id), UNIQUE(entity_id,reference)
);
CREATE TABLE recon_runs (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 entity_id text NOT NULL, reference text NOT NULL, actor text NOT NULL, owner_key text NOT NULL,
 cut_id bigint NOT NULL, evidence jsonb NOT NULL, result jsonb NOT NULL,
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(entity_id,id), UNIQUE(entity_id,reference),
 FOREIGN KEY(entity_id,cut_id) REFERENCES recon_cuts(entity_id,id),
 CHECK(jsonb_typeof(result->'Checks')='array' AND jsonb_array_length(result->'Checks')=12
   AND jsonb_typeof(result->'Findings')='array')
);
CREATE INDEX recon_cut_time ON recon_cuts(entity_id,captured_us DESC,id DESC);
CREATE INDEX recon_cut_runs ON recon_runs(entity_id,cut_id,id DESC);
CREATE TABLE recon_notes (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 entity_id text NOT NULL, operation_id text NOT NULL, actor text NOT NULL,
 run_id bigint NOT NULL, finding_id bigint NOT NULL CHECK(finding_id>0),
 revision bigint NOT NULL CHECK(revision>1), proof text NOT NULL CHECK(proof<>''), reason text NOT NULL CHECK(reason<>''),
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(entity_id,operation_id),
 UNIQUE(entity_id,run_id,finding_id,revision),
 FOREIGN KEY(entity_id,run_id) REFERENCES recon_runs(entity_id,id)
);
CREATE TRIGGER recon_cut_immutable BEFORE UPDATE OR DELETE ON recon_cuts FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER recon_run_immutable BEFORE UPDATE OR DELETE ON recon_runs FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER recon_note_immutable BEFORE UPDATE OR DELETE ON recon_notes FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- A single capture starts from the first posted event. Independent rows use
-- a local expected value and an observed comparison. External rows specify
-- an explicit venue/account key and must be paired by a separate statement.
-- +goose StatementBegin
CREATE FUNCTION recon_material(org text, mapping jsonb) RETURNS jsonb LANGUAGE sql STABLE AS $$
WITH
 accounts AS (SELECT * FROM ledger_accounts WHERE entity_id=org),
 moves AS (SELECT *,CASE side WHEN 'D' THEN amount ELSE -amount END AS signed FROM entries WHERE entity_id=org),
 pos AS (SELECT * FROM positions WHERE entity_id=org),
 trades AS (SELECT * FROM customer_trades WHERE entity_id=org),
 events AS (SELECT * FROM risk_events WHERE entity_id=org),
 -- ACK does not book a trade or release a hold. Recover only a confirmed
 -- identity from this cut. An unverified remote ID alone is insufficient.
 ex AS (
   SELECT o.*,h.review,
      CASE WHEN o.state='SENDING' AND h.applied_state='ACCEPTED'
           THEN nullif(h.remote_id,'') END AS accepted_id
   FROM venue_orders o LEFT JOIN LATERAL (
      SELECT z.applied_state,z.remote_id,z.review FROM hedge_reports z
      WHERE z.entity_id=o.entity_id AND z.order_id=o.id ORDER BY z.id DESC LIMIT 1
   ) h ON true WHERE o.entity_id=org
 ),
 fills AS (SELECT * FROM venue_fills WHERE entity_id=org),
 customer_legs AS (
  SELECT e.id AS event_id,t.id AS trade_id,v->>'Instrument' AS instrument,(v->>'Quantity')::numeric AS quantity,
    (v->>'Price')::numeric AS price,(v->>'Value')::numeric AS cash
  FROM events e JOIN trades t ON e.kind='CLIENT' AND e.reference=t.id::text
  CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(e.payload->'Legs')='array' THEN e.payload->'Legs' ELSE '[]'::jsonb END) v
 ),
 sources AS (
  SELECT instrument,quantity,'O'||trade_id::text AS ref FROM customer_legs
  UNION ALL SELECT f.pair,CASE WHEN o.side='BUY' THEN f.quantity ELSE -f.quantity END,'F'||f.id::text
    FROM fills f JOIN ex o ON f.order_id=o.id
 ),
 source_totals AS (SELECT instrument,sum(quantity) AS total FROM sources GROUP BY instrument),
 rolling AS (
   SELECT *,sum(quantity) OVER (PARTITION BY instrument ORDER BY revision) AS calculated,
       row_number() OVER (PARTITION BY instrument ORDER BY revision) AS ordinal
   FROM risk_legs WHERE entity_id=org
 ),
 trial AS (SELECT currency,sum(balance) AS total FROM accounts GROUP BY currency),
 trading AS (SELECT currency,sum(balance) AS total FROM accounts WHERE category='TRADING' GROUP BY currency),
 frozen AS (
   SELECT h.venue,h.venue_account,h.asset,sum(h.held) AS blocked
   FROM hedge_holds h JOIN hedge_dispatches d USING(entity_id,plan_id)
   JOIN ex o ON o.id=d.order_id WHERE h.entity_id=org AND o.state IN ('SENDING','PARTIAL')
   GROUP BY h.venue,h.venue_account,h.asset
 ),
 broker_map AS (
   SELECT v->>'Ledger' AS ledger,v->>'Venue' AS venue,v->>'Account' AS account,v->>'Field' AS field
   FROM jsonb_array_elements(mapping) v
 ),
 broker AS (
   SELECT a.account_key,a.currency,a.balance,b.* FROM accounts a LEFT JOIN broker_map b ON a.account_key=b.ledger
   WHERE a.category='BROKER'
 ),
 status AS (SELECT * FROM settlement_status WHERE entity_id=org),
 actions AS (SELECT * FROM settlement_actions WHERE entity_id=org),
 cleared AS (
    SELECT a.obligation_id,
      sum(-m.signed) FILTER(WHERE a.action='RECEIVE' AND m.account_key=s.receive_account AND m.currency=s.receive_currency) AS received,
      sum(m.signed) FILTER(WHERE a.action='DELIVER' AND m.account_key=s.pay_account AND m.currency=s.pay_currency) AS delivered
    FROM actions a JOIN status s ON a.obligation_id=s.id JOIN moves m ON a.journal_id=m.journal_id GROUP BY a.obligation_id
 ),
 deposits AS (
   SELECT c.institution_id,c.id,c.currency,c.amount,c.journal_id,d.paid,d.frozen,j.id AS reversal,
   coalesce((SELECT sum(a.delta) FROM actions a WHERE a.evidence_id=c.id),0) AS used,
   coalesce((SELECT sum(z.delta) FROM deposit_freezes z WHERE z.entity_id=org AND z.evidence_id=c.id),0) AS restricted,
   m.amount AS principal
   FROM cash_evidence c LEFT JOIN deposit_lots d ON d.entity_id=org AND d.journal_id=c.journal_id AND d.institution_id=c.institution_id
   LEFT JOIN moves m ON m.journal_id=d.journal_id AND m.line_no=d.line_no AND m.currency=c.currency AND m.side='C'
   LEFT JOIN journals j ON j.entity_id=org AND j.reverses_journal_id=c.journal_id
   WHERE c.entity_id=org AND c.kind='DEPOSIT'
 ),
 charges AS (SELECT b.*,s.id AS obligation,s.released FROM budget_decisions b LEFT JOIN status s ON s.decision_id=b.id WHERE b.entity_id=org),
 local(code,trace,asset,field,wanted,got) AS (
   SELECT 'RECON-01',coalesce(p.instrument,t.instrument),coalesce(p.instrument,t.instrument),'NET',
      trim_scale(coalesce(t.total,0))::text,coalesce(trim_scale(p.net)::text,'MISSING')
      FROM pos p FULL JOIN source_totals t USING(instrument)
   UNION ALL SELECT 'RECON-02','H'||o.id,o.pair,'SUM',trim_scale(o.filled)::text,
      trim_scale(coalesce(sum(f.quantity),0))::text FROM ex o LEFT JOIN fills f ON f.order_id=o.id
      GROUP BY o.id,o.pair,o.filled
   UNION ALL SELECT 'RECON-02','H'||o.id,o.pair,'REVIEW','CLEAR','OPEN' FROM ex o WHERE o.review
   UNION ALL SELECT 'RECON-04',currency,currency,'TRIAL','0',trim_scale(total)::text FROM trial
   UNION ALL SELECT 'RECON-04',a.account_key,a.currency,'ENTRIES',trim_scale(a.balance)::text,trim_scale(coalesce(sum(m.signed),0))::text
      FROM accounts a LEFT JOIN moves m ON m.account_key=a.account_key AND m.currency=a.currency GROUP BY a.account_key,a.currency,a.balance
   UNION ALL SELECT 'RECON-05',p.instrument,p.instrument,'TRADING',trim_scale(-p.net)::text,
      CASE WHEN count(*) OVER(PARTITION BY split_part(p.instrument,'/',1))>1 THEN 'UNMAPPED'
           ELSE coalesce(trim_scale(t.total)::text,'MISSING') END
      FROM pos p LEFT JOIN trading t ON t.currency=split_part(p.instrument,'/',1)
   UNION ALL SELECT 'RECON-06',p.instrument,p.instrument,'POSITION',trim_scale(coalesce(sum(r.quantity),0))::text,trim_scale(p.net)::text
      FROM pos p LEFT JOIN rolling r USING(instrument) GROUP BY p.instrument,p.net
   UNION ALL SELECT 'RECON-06',p.instrument,p.instrument,'REVISION',p.revision::text,count(r.revision)::text
      FROM pos p LEFT JOIN rolling r USING(instrument) GROUP BY p.instrument,p.revision
   UNION ALL SELECT 'RECON-06','E'||event_id,instrument,'ROLLING',trim_scale(calculated)::text,
      CASE WHEN ordinal=revision THEN trim_scale(net)::text ELSE 'REVISION_GAP' END FROM rolling
   UNION ALL SELECT 'RECON-07','O'||l.trade_id,l.instrument,'LEG','EXACT',
      CASE WHEN (r.quantity,r.price,r.counter_value) IS NOT DISTINCT FROM (l.quantity,l.price,l.cash) THEN 'EXACT' ELSE 'DIFFERENCE' END
      FROM customer_legs l LEFT JOIN rolling r USING(instrument,event_id)
   UNION ALL SELECT 'RECON-08',account_key,currency,'MAPPING','APPROVED','UNMAPPED' FROM broker WHERE ledger IS NULL
   UNION ALL SELECT 'SETTLE-01','S'||s.id,s.receive_currency,'UNPAID',trim_scale(s.receivable-s.received)::text,
      trim_scale(s.receivable-coalesce(c.received,0))::text FROM status s LEFT JOIN cleared c ON c.obligation_id=s.id
   UNION ALL SELECT 'SETTLE-02','S'||s.id,s.pay_currency,'UNDELIVERED',trim_scale(s.payable-s.delivered)::text,
      trim_scale(s.payable-coalesce(c.delivered,0))::text FROM status s LEFT JOIN cleared c ON c.obligation_id=s.id
   UNION ALL SELECT CASE WHEN a.action='RECEIVE' THEN 'SETTLE-01' ELSE 'SETTLE-02' END,
      'S'||a.obligation_id||'/A'||a.id||'/V'||c.id||'/J'||a.journal_id,c.currency,'EVIDENCE',
      'VERIFIED',CASE WHEN c.institution_id=a.institution_id AND
       (a.action='RECEIVE' AND c.kind IN ('RECEIPT','DEPOSIT') OR a.action='DELIVER' AND c.kind='DELIVERY')
       AND abs(a.delta)<=c.amount THEN 'VERIFIED' ELSE 'MISMATCH' END
      FROM actions a JOIN cash_evidence c ON c.entity_id=org AND c.id=a.evidence_id
   UNION ALL SELECT 'SETTLE-03','V'||id||'/J'||journal_id,currency,'ELIGIBLE',
      trim_scale(CASE WHEN reversal IS NULL THEN amount-used-restricted ELSE 0 END)::text,
      CASE WHEN principal IS NULL THEN 'NO_LOT' WHEN reversal IS NOT NULL AND paid=0 AND frozen=0 THEN '0'
        ELSE trim_scale(principal-paid-frozen)::text END FROM deposits
   UNION ALL SELECT 'SETTLE-03','J'||d.journal_id,t.currency,'PROOF','VERIFIED','MISSING'
      FROM deposit_lots d JOIN moves t ON d.journal_id=t.journal_id AND d.line_no=t.line_no
      WHERE d.entity_id=org AND NOT EXISTS(SELECT FROM deposits k WHERE k.journal_id=d.journal_id)
   UNION ALL SELECT 'SETTLE-04',u.institution_id,u.currency,'USED',
      trim_scale(coalesce(sum(c.notional) FILTER (WHERE NOT coalesce(c.released,false)),0))::text,trim_scale(u.used)::text
      FROM capacity_usage u LEFT JOIN charges c USING(institution_id)
      WHERE u.entity_id=org GROUP BY u.institution_id,u.currency,u.used
   UNION ALL SELECT 'SETTLE-04','B'||c.id||'/H'||c.hold_id||'/S'||coalesce(c.obligation::text,'?'),h.currency,'HOLD',
      trim_scale(c.notional)::text,CASE WHEN c.obligation IS NULL THEN 'NO_OBLIGATION' ELSE trim_scale(h.amount)::text END
      FROM charges c JOIN capacity_holds h ON h.entity_id=org AND h.id=c.hold_id
   UNION ALL SELECT 'SETTLE-04',d.business_day::text,b.currency,'DAILY',
      trim_scale(coalesce(sum(c.notional),0))::text,trim_scale(d.consumed)::text
      FROM daily_limits d JOIN budget_currencies b USING(entity_id) LEFT JOIN charges c USING(business_day)
      WHERE d.entity_id=org GROUP BY d.business_day,b.currency,d.consumed
 ),
 outside(code,trace,venue,account,kind,asset,reference,field,expected) AS (
    SELECT 'RECON-02','H'||o.id,o.venue,o.venue_account,'ORDER',o.pair,o.client_order_id,v.field,v.val
    FROM ex o CROSS JOIN LATERAL (VALUES ('STATE',CASE WHEN o.accepted_id IS NOT NULL THEN 'ACCEPTED' ELSE o.state END),
      ('SIDE',o.side),('QUANTITY',trim_scale(o.quantity)::text),('FILLED',trim_scale(o.filled)::text),
      ('REMOTE_ID',coalesce(o.external_id,o.accepted_id,'UNKNOWN'))) v(field,val)
    WHERE o.state<>'PENDING_SEND'
    UNION ALL SELECT 'RECON-02','H'||o.id||'/F'||f.id,o.venue,o.venue_account,'FILL',o.pair,f.trade_id,v.field,v.val
    FROM fills f JOIN ex o ON o.id=f.order_id LEFT JOIN hedge_fill_costs h ON h.entity_id=org AND h.fill_id=f.id
    CROSS JOIN LATERAL (VALUES ('ORDER_ID',o.client_order_id),('QUANTITY',trim_scale(f.quantity)::text),('PRICE',trim_scale(f.price)::text),
      ('FEE',coalesce(trim_scale(h.fee)::text,'MISSING')),('FEE_ASSET',coalesce(nullif(h.asset,''),'NONE')),
      ('EXECUTED_US',((extract(epoch FROM f.executed_at)*1000000)::bigint)::text)) v(field,val)
    UNION ALL SELECT 'RECON-03',a.account_key,a.owner_key,a.subaccount,'BALANCE',a.currency,a.currency,v.field,v.val
    FROM accounts a LEFT JOIN frozen h ON h.venue=a.owner_key AND h.venue_account=a.subaccount AND h.asset=a.currency
    CROSS JOIN LATERAL (VALUES ('AVAILABLE',trim_scale(a.balance-coalesce(h.blocked,0))::text), ('FROZEN',trim_scale(coalesce(h.blocked,0))::text)) v(field,val)
    WHERE a.category='VENUE'
    UNION ALL SELECT 'RECON-08',account_key,venue,account,'BROKER',currency,currency,field,trim_scale(balance)::text
    FROM broker WHERE ledger IS NOT NULL
 ),
 metrics AS (
    SELECT code AS "Check",trace,asset,field,wanted AS value,got AS compare,'' AS venue,'' AS account,
       'LOCAL' AS kind,trace AS reference FROM local
    UNION ALL SELECT code,trace,asset,field,expected,'',venue,account,kind,reference FROM outside
 ),
 prices AS (
    SELECT t.id,t.entity_id AS entity,t.institution_id AS institution,t.pair,t.side,trim_scale(t.quantity)::text AS quantity,
      trim_scale(t.price)::text AS price,t.quote_id AS quote,r.receipt,q.snapshot,q.product_revision AS productrev,q.fiat_revision AS fiatrev,
      q.created_us AS created,(q.parent_id IS NOT NULL) AS manual,v.definition AS product,e.payload AS booking
    FROM trades t LEFT JOIN order_receipts r ON r.entity_id=org AND r.trade_id=t.id
    LEFT JOIN order_quotes q ON q.quote_id=t.quote_id AND q.entity_id=org AND q.institution_id=t.institution_id
    LEFT JOIN instrument_versions v ON v.entity_id=org AND v.institution_id=t.institution_id AND v.pair=t.pair AND v.revision=q.product_revision
    LEFT JOIN events e ON e.kind='CLIENT' AND e.id=r.fill_id AND e.reference=t.id::text
 )
 SELECT jsonb_build_object(
  'LastTrade',coalesce((SELECT max(id) FROM trades),0),'LastFill',coalesce((SELECT max(id) FROM fills),0),
  'LastJournal',coalesce((SELECT max(id) FROM journals WHERE entity_id=org),0),'LastEvent',coalesce((SELECT max(id) FROM events),0),
  'LastAllocation',coalesce((SELECT max(id) FROM actions),0),
  'Metrics',coalesce((SELECT jsonb_agg(to_jsonb(m) ORDER BY "Check",trace,asset,field) FROM metrics m),'[]'::jsonb),
  'Trades',coalesce((SELECT jsonb_agg(to_jsonb(p) ORDER BY id) FROM prices p),'[]'::jsonb))
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
 LOCK TABLE recon_cuts,recon_runs,recon_notes IN ACCESS EXCLUSIVE MODE;
 IF EXISTS(SELECT FROM recon_cuts) THEN RAISE EXCEPTION 'reconciliation evidence exists' USING ERRCODE='LP007'; END IF;
END $$;
-- +goose StatementEnd
DROP FUNCTION recon_material(text,jsonb);
DROP TABLE recon_notes,recon_runs,recon_cuts;
