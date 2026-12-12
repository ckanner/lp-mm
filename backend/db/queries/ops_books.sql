-- name: BookJournals :one
-- Every line, relationship and reversal on a page comes from the same MVCC
-- snapshot. The source tables are append-only, including correction events.
WITH param AS (
 SELECT sqlc.arg(org)::text AS org,sqlc.arg(journal)::bigint AS journal,sqlc.arg(cash_only)::boolean AS cash_only,
  sqlc.arg(kind)::text AS kind,sqlc.arg(currency)::text AS cur,sqlc.arg(party)::text AS party,sqlc.arg(account)::text AS account,
  sqlc.arg(from_us)::bigint AS from_us,sqlc.arg(until_us)::bigint AS until_us,sqlc.arg(before_us)::bigint AS before_us,
  sqlc.arg(before_id)::bigint AS before_id,sqlc.arg(ref_type)::text AS ref_type,sqlc.arg(ref)::text AS ref,
  sqlc.arg(root)::bigint AS root
), direct AS MATERIALIZED (
 SELECT origin.root_id,origin.entity_id FROM ops_book_heads origin JOIN param k ON k.org=origin.entity_id
 WHERE k.ref_type='JOURNAL' AND origin.id=k.root AND (NOT k.cash_only OR origin.cash)
 UNION
 SELECT origin.root_id,origin.entity_id FROM ops_book_links l JOIN param k ON l.entity_id=k.org
 JOIN ops_book_heads origin ON origin.entity_id=l.entity_id AND origin.id=l.journal_id
 WHERE k.ref_type IN ('OPERATION','HEDGE') AND l.kind=k.ref_type AND l.ref=k.ref
), lineage AS MATERIALIZED (
 SELECT d.entity_id,d.root_id AS journal_id FROM direct d
 UNION
 SELECT y.entity_id,y.journal_id FROM direct d JOIN ops_book_links x
   ON x.entity_id=d.entity_id AND x.journal_id=d.root_id
 JOIN ops_book_links y ON y.entity_id=x.entity_id AND y.ref=x.ref AND
   (x.kind=y.kind OR (x.kind IN ('ORDER','TRIGGER') AND y.kind IN ('ORDER','TRIGGER')))
 WHERE x.kind IN ('ORDER','TRIGGER','HEDGE','OBLIGATION')
), candidates AS MATERIALIZED (
 SELECT h.* FROM ops_book_heads h JOIN param p ON p.org=h.entity_id
 WHERE (p.journal=0 OR h.id=p.journal) AND (p.journal=0 OR NOT p.cash_only OR h.cash)
 AND (p.kind='' OR h.kind=p.kind)
 AND (p.from_us=0 OR h.created_at>=timestamptz 'epoch'+p.from_us*interval '1 microsecond')
 AND (p.until_us=0 OR h.created_at<timestamptz 'epoch'+p.until_us*interval '1 microsecond')
 AND (p.before_us=0 OR (h.created_at,h.id)<(timestamptz 'epoch'+p.before_us*interval '1 microsecond',p.before_id))
 AND ((p.account='' AND p.cur='') OR EXISTS (
   SELECT FROM entries e WHERE e.entity_id=h.entity_id AND e.journal_id=h.id
     AND (p.cur='' OR p.cur=e.currency) AND (p.account='' OR p.account=e.account_key)))
 AND (p.party='' OR h.party=p.party OR EXISTS (
   SELECT FROM entries i JOIN ledger_accounts a USING(entity_id,account_key,currency)
    WHERE i.entity_id=h.entity_id AND i.journal_id=h.id AND a.category IN ('CLIENT','MARGIN') AND a.owner_key=p.party)
   OR EXISTS (SELECT FROM ops_book_links l WHERE l.entity_id=h.entity_id AND l.journal_id=h.root_id AND l.party=p.party))
 AND (p.ref_type='' OR EXISTS (
    SELECT FROM lineage trail WHERE trail.entity_id=h.entity_id AND trail.journal_id=h.root_id)
  OR (p.ref_type IN ('ORDER','CLIENT_ORDER') AND EXISTS (
   SELECT FROM ops_book_links l WHERE l.entity_id=h.entity_id AND l.journal_id IN (h.id,h.root_id)
    AND (l.kind=p.ref_type OR (p.ref_type='ORDER' AND l.kind='TRIGGER')) AND l.ref=p.ref
    AND (p.party='' OR l.party=p.party))))
 ORDER BY h.created_at DESC,h.id DESC LIMIT sqlc.arg(max_rows)::integer
), projection AS (
 SELECT h.created_at,h.id,jsonb_build_object(
  'ID',h.id,'AtUS',(extract(epoch FROM h.created_at)*1000000)::bigint,'Kind',h.kind,'Cash',h.cash,
  'LineCount',h.line_count,'Allocated',h.allocated,'Reserved',h.reserved,'Reverses',h.reverses,'ReversedBy',h.reversed_by,
  'Entries',(SELECT jsonb_agg(jsonb_build_object('ledgerKey',e.account_key,'currency',e.currency,'category',a.category,
       'side',e.side,'amount',trim_scale(CASE WHEN e.side='D' THEN e.amount ELSE -e.amount END)::text) ORDER BY e.line_no)
      FROM entries e JOIN ledger_accounts a USING(entity_id,account_key,currency)
      WHERE e.entity_id=h.entity_id AND e.journal_id=h.id),
  'Links',refs.items,'LinkCount',refs.total
 ) AS item FROM candidates h
 -- One receipt may pay thousands of trades. Limit links, never posting lines.
 -- Deduplicate the original and its correction before numbering the page.
 CROSS JOIN LATERAL (
   SELECT count(*) AS total,coalesce(
     jsonb_agg(jsonb_build_object('type',v.kind,'reference',v.ref,'party',v.party) ORDER BY v.pos)
       FILTER (WHERE v.pos>sqlc.arg(link_offset)::bigint AND v.pos<=sqlc.arg(link_offset)::bigint+50),'[]'::jsonb) AS items
   FROM (
     SELECT u.*,row_number() OVER (ORDER BY u.kind COLLATE "C",u.ref COLLATE "C",u.party COLLATE "C") AS pos
     FROM (SELECT DISTINCT l.kind,l.ref,l.party FROM ops_book_links l
           WHERE l.entity_id=h.entity_id AND l.journal_id IN (h.id,h.root_id)) u
   ) v
 ) refs
)
SELECT jsonb_build_object('AtUS',(extract(epoch FROM budget_now())*1000000)::bigint,'Zone',g.policy->>'Zone',
 'Watermark',(SELECT count(*) FROM journals j WHERE j.entity_id=g.entity_id)
   +(SELECT count(*) FROM settlement_actions a WHERE a.entity_id=g.entity_id)
   +(SELECT count(*) FROM deposit_freezes d WHERE d.entity_id=g.entity_id)
   +(SELECT count(*) FROM ops_movements m WHERE m.entity_id=g.entity_id)
   +(SELECT count(*) FROM ops_receipts o WHERE o.entity_id=g.entity_id),
 'Items',coalesce((SELECT jsonb_agg(x.item ORDER BY x.created_at DESC,x.id DESC) FROM projection x),'[]'::jsonb))::jsonb AS payload
FROM budget_heads g JOIN param p ON p.org=g.entity_id WHERE g.institution_id='' AND g.asset='';

-- name: BookBalances :one
-- A fresh view and its subsequent export are derived by this one query.
-- The caller compares a digest of the entire result before slicing.
WITH filter AS (
 SELECT sqlc.arg(org)::text AS org,sqlc.arg(tab)::text AS tab,sqlc.arg(category)::text AS category,
  sqlc.arg(currency)::text AS cur,sqlc.arg(party)::text AS party,sqlc.arg(venue)::text AS venue,
  sqlc.arg(from_us)::bigint AS from_us,sqlc.arg(until_us)::bigint AS until_us
), param AS MATERIALIZED (
 SELECT x.*,g.policy->>'Zone' AS zone,(extract(epoch FROM budget_now())*1000000)::bigint AS now_us
 FROM filter x JOIN budget_heads g ON g.entity_id=x.org AND g.institution_id='' AND g.asset=''
), accounts AS (
 SELECT a.account_key,a.currency,jsonb_build_object('kind','ACCOUNT','ledgerKey',a.account_key,
  'category',a.category,'party',CASE WHEN a.category IN ('CLIENT','MARGIN') THEN a.owner_key ELSE '' END,
  'venue',CASE WHEN a.category IN ('BANK','BROKER','VENUE') THEN a.owner_key ELSE '' END,
  'currency',a.currency,'amount',trim_scale(a.balance)::text) AS item
 FROM ledger_accounts a JOIN param p ON a.entity_id=p.org
 WHERE p.tab='balances' AND (p.cur='' OR p.cur=a.currency) AND (p.category='' OR p.category=a.category)
), brokers AS (
 SELECT a.account_key,a.currency,jsonb_build_object('kind','BROKER','ledgerKey',a.account_key,
  'category','BROKER','venue',a.owner_key,'currency',a.currency,'amount',trim_scale(a.balance)::text) AS item
 FROM ledger_accounts a LEFT JOIN registry_bindings b USING(entity_id,account_key,currency)
 JOIN param p ON a.entity_id=p.org
 WHERE p.tab='settlement' AND p.party='' AND a.category='BROKER' AND a.balance<>0
 -- Older FIX accounts have no registry binding. Resolve the exact stored
 -- position key and alias, retaining the earlier bare position convention.
 AND (b.role='BROKER_POSITION' OR (b.role IS NULL AND (a.subaccount='position' OR EXISTS(
   SELECT FROM fx_trade_heads h WHERE h.entity_id=a.entity_id AND h.venue=a.owner_key
     AND h.position_key=a.account_key AND a.subaccount=h.venue_account||'.position'
     AND a.currency IN (split_part(h.pair,'/',1),split_part(h.pair,'/',2))
 ))))
  AND (p.cur='' OR p.cur=a.currency) AND (p.venue='' OR p.venue=a.owner_key)
), fees AS (
 SELECT f.venue,f.currency,(f.created_at AT TIME ZONE p.zone)::date AS day,sum(f.amount) AS amount
 FROM ops_book_fees f JOIN param p ON f.entity_id=p.org
 WHERE p.tab='fees' AND (p.cur='' OR p.cur=f.currency) AND (p.venue='' OR p.venue=f.venue)
 AND (p.from_us=0 OR f.created_at>=timestamptz 'epoch'+p.from_us*interval '1 microsecond')
 AND (p.until_us=0 OR f.created_at<timestamptz 'epoch'+p.until_us*interval '1 microsecond')
 GROUP BY f.venue,f.currency,(f.created_at AT TIME ZONE p.zone)::date
), clients AS MATERIALIZED (
 SELECT c.* FROM ops_book_customers c JOIN param p ON c.entity_id=p.org
 WHERE p.tab='settlement' AND p.venue='' AND (p.party='' OR p.party=c.party) AND (p.cur='' OR p.cur=c.currency)
), rules AS (
 SELECT b.institution_id,b.policy,trim_scale(u.used)::text AS used,
  coalesce((SELECT jsonb_agg(jsonb_build_object('Reference',l.journal_id::text,'Currency',e.currency,
    'Principal',trim_scale(e.amount)::text,'Paid',trim_scale(l.paid)::text,'Frozen',trim_scale(l.frozen)::text,'Verified',true)
    ORDER BY l.journal_id)
   FROM deposit_lots l JOIN entries e USING(entity_id,journal_id,line_no)
   JOIN journals j ON j.entity_id=l.entity_id AND j.id=l.journal_id
   JOIN ledger_accounts ac ON ac.entity_id=e.entity_id AND ac.account_key=e.account_key AND ac.currency=e.currency
   WHERE l.entity_id=b.entity_id AND l.institution_id=b.institution_id AND j.event_kind='DEPOSIT' AND j.purpose='verified'
    AND e.side='C' AND ac.category='MARGIN' AND ac.owner_key=l.institution_id
    AND NOT EXISTS(SELECT FROM journals r WHERE r.entity_id=l.entity_id AND r.reverses_journal_id=l.journal_id)),'[]'::jsonb) AS lots
 FROM budget_heads b JOIN capacity_usage u USING(entity_id,institution_id)
 WHERE b.asset='' AND EXISTS (SELECT FROM clients c WHERE c.entity_id=b.entity_id AND c.party=b.institution_id)
)
SELECT jsonb_build_object('AtUS',p.now_us,'Zone',p.zone,
 'Rows',CASE p.tab WHEN 'balances' THEN (SELECT jsonb_agg(a.item ORDER BY a.account_key,a.currency) FROM accounts a)
   WHEN 'fees' THEN (SELECT jsonb_agg(jsonb_build_object('kind','FEE','category','FEE','venue',f.venue,'currency',f.currency,
     'amount',trim_scale(f.amount)::text,'day',to_char(f.day,'YYYY-MM-DD')) ORDER BY f.day DESC,f.venue,f.currency) FROM fees f)
   ELSE (SELECT jsonb_agg(b.item ORDER BY b.account_key,b.currency) FROM brokers b) END,
 'Customers',(SELECT jsonb_agg(jsonb_build_object('Party',c.party,'Currency',c.currency,'Net',c.net,'OpenIn',c.open_in,
    'OpenOut',c.open_out,'Unapplied',c.unapplied,'Oldest',c.oldest,'Disputed',c.disputed,'Claims',c.claims,
    'Pending',c.pending) ORDER BY c.party,c.currency) FROM clients c),
 'Rules',(SELECT jsonb_object_agg(r.institution_id,jsonb_build_object('Policy',r.policy,'Used',r.used,'Lots',r.lots)) FROM rules r)
 )::jsonb AS payload FROM param p;

-- name: RecordBookExport :exec
INSERT INTO ops_book_exports(entity_id,operation_id,filters,row_count,file_digest)
 VALUES(sqlc.arg(entity)::text,sqlc.arg(intent)::text,sqlc.arg(filters)::jsonb,
        sqlc.arg(row_count)::bigint,sqlc.arg(file_digest)::text);
