-- name: BookJournals :one
-- Every line, relationship and reversal on a page comes from the same MVCC
-- snapshot. The source tables are append-only, including correction events.
WITH RECURSIVE param AS (
 SELECT sqlc.arg(org)::text AS org,sqlc.arg(journal)::bigint AS journal,sqlc.arg(cash_only)::boolean AS cash_only,
  sqlc.arg(kind)::text AS kind,sqlc.arg(currency)::text AS cur,sqlc.arg(party)::text AS party,sqlc.arg(account)::text AS account,
  sqlc.arg(from_us)::bigint AS from_us,sqlc.arg(until_us)::bigint AS until_us,sqlc.arg(before_us)::bigint AS before_us,
  sqlc.arg(before_id)::bigint AS before_id,sqlc.arg(ref_type)::text AS ref_type,sqlc.arg(ref)::text AS ref,
  sqlc.arg(root)::bigint AS root
), requested_review AS MATERIALIZED (
 -- Operation ids are unique per entity. A review never goes through the
 -- legacy cash graph, even if an old receipt contains an unrelated alias.
 SELECT c.entity_id,c.id,c.operation_id FROM param p JOIN ops_commands c ON c.entity_id=p.org AND c.operation_id=p.ref
 WHERE p.ref_type='OPERATION' AND c.action='EXTERNAL_REVIEW'
), direct AS MATERIALIZED (
 SELECT origin.root_id,origin.entity_id FROM ops_book_heads origin JOIN param k ON k.org=origin.entity_id
 WHERE k.ref_type='JOURNAL' AND origin.id=k.root AND (NOT k.cash_only OR origin.cash)
 UNION
 SELECT origin.root_id,origin.entity_id FROM ops_book_links l JOIN param k ON l.entity_id=k.org
 JOIN ops_book_heads origin ON origin.entity_id=l.entity_id AND origin.id=l.journal_id
 WHERE k.ref_type IN ('OPERATION','HEDGE') AND l.kind=k.ref_type AND l.ref=k.ref
 -- The compatibility view recognizes cash aliases even in unrelated legacy
 -- receipts. An alias alone can never explain a venue booking.
 AND (l.kind<>'OPERATION' OR origin.kind<>'VENUE_FILL')
), payment_legs AS NOT MATERIALIZED (
 -- A posting is a node only after its actual leg and proof are committed.
 -- 00032 lacks prior_journal and original_key. Never infer them from body.
 SELECT m.entity_id,m.journal_id,(to_jsonb(v)->>'prior_journal')::bigint AS prior_id,
   to_jsonb(v)->>'original_key' AS original_key
 FROM ops_movements m JOIN ops_movement_legs l USING(entity_id,operation_id)
 JOIN ops_movement_proofs v USING(entity_id,proof)
 WHERE m.entity_id=sqlc.arg(org)::text
), payment_steps AS NOT MATERIALIZED (
 -- Walk from the current journal both to its parent and to a replacement.
 -- The indexed physical key is the seek key used by Verification.Key. The
 -- authoritative binding is still the exact predecessor on a booked leg.
 SELECT a.entity_id,a.journal_id,a.prior_id AS adjacent FROM payment_legs a WHERE a.prior_id IS NOT NULL
 UNION ALL
 SELECT a.entity_id,a.journal_id,b.journal_id FROM payment_legs a JOIN ops_movement_proofs n
   ON n.entity_id=a.entity_id AND n.physical_key=encode(sha256(convert_to(
       a.original_key||'|J-CASH-'||a.journal_id,'UTF8')),'hex')
   AND (to_jsonb(n)->>'prior_journal')::bigint=a.journal_id
 JOIN ops_movement_legs c ON c.entity_id=n.entity_id AND c.proof=n.proof
 JOIN ops_movements b ON b.entity_id=c.entity_id AND b.operation_id=c.operation_id
), origins AS (
 -- UNION visits each journal once, including both legs of a transfer.
 SELECT d.entity_id,d.root_id FROM direct d
 UNION
 -- Keep each recursive step parameterized on the journal being visited.
 -- Otherwise a hash join can decode every other payment at every depth.
 SELECT k.entity_id,k.adjacent FROM origins o CROSS JOIN LATERAL (
   SELECT e.entity_id,e.adjacent FROM payment_steps e
   WHERE e.entity_id=o.entity_id AND e.journal_id=o.root_id OFFSET 0
 ) k
), journal_links AS NOT MATERIALIZED (
 -- The old view covers tasks and plans. FIX orders use neither. Follow
 -- the same immutable customer leg and routed execution as OpsTrace.
 -- Keep this inlinable so page and journal restrictions reach the joins.
 SELECT entity_id,journal_id,kind,ref,party FROM ops_book_links
 UNION ALL
 SELECT p.entity_id,p.journal_id,ids.kind,ids.ref,t.institution_id AS party
 FROM position_events p
 JOIN venue_fills f ON f.entity_id=p.entity_id AND f.id=p.venue_fill_id
 JOIN venue_orders o ON o.entity_id=f.entity_id AND o.id=f.order_id AND o.fx_reference IS NOT NULL
 JOIN fx_dispatches d ON d.entity_id=o.entity_id AND d.order_id=o.id
 JOIN fx_trade_heads h ON h.entity_id=d.entity_id AND h.id=d.head_id
  AND h.venue=o.venue AND h.venue_account=o.venue_account AND h.pair=o.pair
 JOIN fx_trade_received m ON m.head_id=d.head_id AND m.order_id=d.order_id AND m.execution_key=f.trade_id
  AND m.outcome='APPLIED' AND m.event_type='F'
 JOIN risk_actions a ON a.entity_id=d.entity_id AND a.id=d.action_id AND a.instrument=h.pair
 JOIN risk_legs l ON l.entity_id=a.entity_id AND l.instrument=a.instrument AND l.revision=a.revision
 JOIN order_receipts r ON r.entity_id=l.entity_id AND r.fill_id=l.event_id
 JOIN customer_trades t ON t.entity_id=r.entity_id AND t.id=r.trade_id
  AND t.institution_id=r.institution_id AND t.quote_id=r.quote_id
 CROSS JOIN LATERAL (
   SELECT 'TRIGGER'::text AS kind,'O'||t.id AS ref
   UNION ALL SELECT 'CLIENT_ORDER',t.client_order_id
   UNION ALL SELECT 'QUOTE',t.quote_id
 ) ids
 WHERE p.entity_id=sqlc.arg(org)::text AND split_part(l.instrument,'/',1)<>split_part(r.receipt->>'Pair','/',1)
), related AS (
 -- Expand exactly one normal relationship hop, as before. A payment which
 -- also funds a second order does not make that order part of this query.
 SELECT y.entity_id,y.journal_id FROM origins d JOIN journal_links x
   ON x.entity_id=d.entity_id AND x.journal_id=d.root_id
 JOIN journal_links y ON y.entity_id=x.entity_id AND y.ref=x.ref AND
   (x.kind=y.kind OR (x.kind IN ('ORDER','TRIGGER') AND y.kind IN ('ORDER','TRIGGER')))
 -- Only the three direct filters supply origins. Keep ref_type as a
 -- parameter so PostgreSQL can skip this join entirely for order searches.
 WHERE sqlc.arg(ref_type)::text IN ('JOURNAL','OPERATION','HEDGE')
   AND x.kind IN ('ORDER','TRIGGER','HEDGE','OBLIGATION')
 UNION
 -- Both the original and its reversal map to the same root. Seek each linked ID only once.
 SELECT h.entity_id,h.root_id FROM param p JOIN journal_links l ON l.entity_id=p.org
 JOIN ops_book_heads h ON h.entity_id=l.entity_id AND h.id=l.journal_id
 WHERE p.ref_type IN ('ORDER','CLIENT_ORDER')
   AND (l.kind=p.ref_type OR (p.ref_type='ORDER' AND l.kind='TRIGGER')) AND l.ref=p.ref
   AND (p.party='' OR l.party=p.party)
), lineage AS (
 -- A trade or allocation can itself identify a corrected receipt.
 SELECT r.entity_id,r.journal_id FROM related r
 UNION
 SELECT k.entity_id,k.adjacent FROM lineage o CROSS JOIN LATERAL (
   SELECT e.entity_id,e.adjacent FROM payment_steps e
   WHERE e.entity_id=o.entity_id AND e.journal_id=o.journal_id OFFSET 0
 ) k
), classified AS NOT MATERIALIZED (
 -- G0 fills predate order receipts. The unique position posting binds the
 -- customer trade, not the journal label. An explicit legacy filter keeps
 -- the original kind/source pair for callers requesting raw event history.
 SELECT h.*,CASE WHEN h.kind='CUSTOMER_FILL' AND sqlc.arg(kind)::text<>'CUSTOMER_FILL'
   AND (SELECT e.customer_trade_id FROM position_events e
        WHERE e.entity_id=h.entity_id AND e.journal_id=h.id) IS NOT NULL
   THEN 'CLIENT_TRADE' ELSE h.kind END AS book_kind
 FROM ops_book_heads h
), eligible AS NOT MATERIALIZED (
 SELECT h.* FROM classified h JOIN param p ON p.org=h.entity_id
 WHERE (p.journal=0 OR h.id=p.journal) AND (p.journal=0 OR NOT p.cash_only OR h.cash)
 AND (p.kind='' OR h.book_kind=p.kind)
 AND (p.from_us=0 OR h.created_at>=timestamptz 'epoch'+p.from_us*interval '1 microsecond')
 AND (p.until_us=0 OR h.created_at<timestamptz 'epoch'+p.until_us*interval '1 microsecond')
 AND (p.before_us=0 OR (h.created_at,h.id)<(timestamptz 'epoch'+p.before_us*interval '1 microsecond',p.before_id))
 AND ((p.account='' AND p.cur='') OR EXISTS (
   SELECT FROM entries e WHERE e.entity_id=h.entity_id AND e.journal_id=h.id
     AND (p.cur='' OR p.cur=e.currency) AND (p.account='' OR p.account=e.account_key)))
 AND (p.party='' OR h.party=p.party OR EXISTS (
   SELECT FROM entries i JOIN ledger_accounts a USING(entity_id,account_key,currency)
    WHERE i.entity_id=h.entity_id AND i.journal_id=h.id AND a.category IN ('CLIENT','MARGIN') AND a.owner_key=p.party)
   OR EXISTS (SELECT FROM journal_links l WHERE l.entity_id=h.entity_id AND l.journal_id=h.root_id AND l.party=p.party
     AND (l.kind<>'OPERATION' OR (h.kind<>'VENUE_FILL' AND
       (SELECT c.action FROM ops_commands c WHERE c.entity_id=l.entity_id AND c.operation_id=l.ref)<>'EXTERNAL_REVIEW'))))
), ordinary AS MATERIALIZED (
 SELECT h.* FROM eligible h JOIN param p ON p.org=h.entity_id
 WHERE NOT EXISTS (SELECT FROM requested_review) AND (p.ref_type='' OR EXISTS (
    SELECT FROM lineage trail WHERE trail.entity_id=h.entity_id AND trail.journal_id=h.root_id)
  OR EXISTS (SELECT FROM origins d WHERE d.entity_id=h.entity_id AND d.root_id=h.root_id))
 ORDER BY h.created_at DESC,h.id DESC LIMIT sqlc.arg(max_rows)::integer
), review_orders AS MATERIALIZED (
 -- Only inspect the orders on this page, or the one named by the requested
 -- review. A malformed historical receipt must not break unrelated pages.
 SELECT f.entity_id,f.order_id FROM ordinary h
 JOIN position_events e ON e.entity_id=h.entity_id AND e.journal_id=h.id
 JOIN venue_fills f ON f.entity_id=e.entity_id AND f.id=e.venue_fill_id
 WHERE h.kind='VENUE_FILL'
 UNION
 SELECT c.entity_id,CASE WHEN pg_input_is_valid(substr(a.receipt#>>'{audit,resourceId}',3),'bigint')
     THEN substr(a.receipt#>>'{audit,resourceId}',3)::bigint END
 FROM requested_review c JOIN ops_receipts a ON a.entity_id=c.entity_id AND a.command_id=c.id
), booked_ranges AS MATERIALIZED (
 -- Same first-cover rule as external_fill_proofs (00019). Include ALL
 -- channels before selecting MANUAL: a PUSH may use the very same alias.
 SELECT o.entity_id,o.order_id,r.id,r.actor,r.channel,r.evidence_ref,r.before_qty,r.booked
 FROM review_orders o CROSS JOIN LATERAL (
   SELECT z.id,z.actor,z.channel,z.evidence_ref,z.booked,coalesce(max(z.booked) OVER (
     ORDER BY z.id ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING),0) AS before_qty
   FROM hedge_reports z WHERE z.entity_id=o.entity_id AND z.order_id=o.order_id AND z.outcome='APPLIED'
 ) r WHERE r.booked>r.before_qty
), review_claims AS MATERIALIZED (
 -- The public review version is hedge_reports.id + 1. Reject ambiguous
 -- headers before expanding their archives. No matching on alias or time.
 SELECT r.entity_id,r.order_id,r.id,r.booked,c.operation_id,a.receipt#>'{current,fills}' AS fills,
   count(*) OVER (PARTITION BY r.entity_id,r.id) AS claims
 FROM booked_ranges r
 JOIN ops_commands c ON c.entity_id=r.entity_id AND c.actor=r.actor AND c.action='EXTERNAL_REVIEW'
 JOIN ops_receipts a ON a.entity_id=c.entity_id AND a.command_id=c.id
 WHERE r.channel='MANUAL' AND a.global_access AND a.party='' AND a.subject_id='' AND a.account_key=''
   AND a.receipt#>'{audit,version}'=to_jsonb((r.id::numeric+1)::text)
   AND jsonb_typeof(a.receipt#>'{current,fills}')='array'
   AND a.receipt @> jsonb_build_object(
   'operationId',c.operation_id,'revision',c.id::text,'status','APPLIED',
   'audit',jsonb_build_object('section','external','kind',c.action,'actor',c.actor,'operationId',c.operation_id,
      'resourceId','H-'||r.order_id),
   'current',jsonb_build_object('externalId','H-'||r.order_id,'revision',(r.id::numeric+1)::text,
      'confirmed',trim_scale(r.booked)::text))
), selected_reviews AS MATERIALIZED (
 SELECT r.* FROM review_claims r
 WHERE r.claims=1
 -- Keep other claimants in the uniqueness check, but an operation search
 -- does not need to decode unrelated historical batches of this order.
 AND NOT EXISTS (SELECT FROM requested_review q WHERE q.operation_id<>r.operation_id)
), review_prefix AS MATERIALIZED (
 -- Keep the ordered window outside the interval join. Multiple report
 -- ranges on one order must not rescan its indexed fill history.
 SELECT o.entity_id,o.order_id,f.*
 FROM (SELECT DISTINCT entity_id,order_id FROM selected_reviews) o CROSS JOIN LATERAL (
   SELECT x.id,x.trade_id,x.quantity,x.price,x.executed_at,row_number() OVER (ORDER BY x.id) AS ordinal,
     sum(x.quantity) OVER (ORDER BY x.id) AS cumulative
   FROM venue_fills x WHERE x.entity_id=o.entity_id AND x.order_id=o.order_id
 ) f
), review_fills AS MATERIALIZED (
 -- BookedTrades orders the cumulative receipt by fill id, including prior
 -- PUSH/QUERY trades. Preserve that order and each original posting proof.
 SELECT f.entity_id,f.order_id,f.id,r.id AS report_id,f.ordinal,f.cumulative,
   jsonb_build_object('fillId',f.trade_id,'proof',r.evidence_ref,
     'quantity',trim_scale(f.quantity)::text,'price',trim_scale(f.price)::text,
     'at',to_char(f.executed_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.MS"Z"')) AS item
 FROM review_prefix f JOIN booked_ranges r ON r.entity_id=f.entity_id AND r.order_id=f.order_id
    AND f.cumulative>r.before_qty AND f.cumulative<=r.booked
), review_receipts AS MATERIALIZED (
 -- Expand each selected archive once, never once per posting. The complete
 -- positive prefix must end exactly at the reported cumulative quantity.
 SELECT r.entity_id,r.order_id,r.id,r.operation_id FROM selected_reviews r
 CROSS JOIN LATERAL jsonb_array_elements(r.fills) WITH ORDINALITY AS v(item,ordinal)
 LEFT JOIN review_fills f ON f.entity_id=r.entity_id AND f.order_id=r.order_id AND f.ordinal=v.ordinal
 GROUP BY r.entity_id,r.order_id,r.id,r.operation_id,r.booked
 HAVING max(f.cumulative)=r.booked AND bool_and(f.id IS NOT NULL AND v.item @> f.item)
), review_links AS MATERIALIZED (
 SELECT e.entity_id,e.journal_id,r.operation_id FROM review_receipts r
 JOIN review_fills f ON f.entity_id=r.entity_id AND f.order_id=r.order_id AND f.report_id=r.id
 JOIN position_events e ON e.entity_id=f.entity_id AND e.venue_fill_id=f.id
), candidates AS MATERIALIZED (
 -- A review request returns its own newly booked fills only. Propagating
 -- through HEDGE here would also attribute earlier and later batches to it.
 SELECT * FROM ordinary
 UNION ALL
 SELECT h.* FROM review_links r
 JOIN eligible h ON h.entity_id=r.entity_id AND h.id=r.journal_id
 WHERE EXISTS (SELECT FROM requested_review) AND h.kind='VENUE_FILL'
 ORDER BY created_at DESC,id DESC LIMIT sqlc.arg(max_rows)::integer
), page_links AS MATERIALIZED (
 -- Read the normal relationship graph for this page once. A batch of
 -- confirmed fills must not rescan the cash receipts for every row.
 SELECT l.* FROM journal_links l JOIN (
   SELECT entity_id,id AS journal_id FROM candidates
   UNION SELECT entity_id,root_id FROM candidates
 ) j ON j.entity_id=l.entity_id AND j.journal_id=l.journal_id
 UNION ALL
 -- Add only the direct predecessor, not its customer as a filter on the
 -- corrected posting. The correction may have changed that very attribution.
 SELECT p.entity_id,p.journal_id,'JOURNAL','J-CASH-'||p.prior_id,''
 FROM (SELECT DISTINCT entity_id,root_id FROM candidates WHERE cash) h
 CROSS JOIN LATERAL (
   SELECT a.entity_id,a.journal_id,a.prior_id FROM payment_legs a
   WHERE a.entity_id=h.entity_id AND a.journal_id=h.root_id OFFSET 0
 ) p WHERE p.prior_id IS NOT NULL
), projection AS (
 SELECT h.created_at,h.id,jsonb_build_object(
  'ID',h.id,'AtUS',(extract(epoch FROM h.created_at)*1000000)::bigint,'Kind',h.book_kind,'Cash',h.cash,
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
     FROM (SELECT DISTINCT l.kind,l.ref,l.party FROM page_links l
           WHERE l.entity_id=h.entity_id AND l.journal_id IN (h.id,h.root_id)
             AND (l.kind<>'OPERATION' OR (h.kind<>'VENUE_FILL' AND
               (SELECT c.action FROM ops_commands c WHERE c.entity_id=l.entity_id AND c.operation_id=l.ref)<>'EXTERNAL_REVIEW'))
           UNION ALL
           SELECT 'OPERATION',r.operation_id,'' FROM review_links r
           WHERE r.entity_id=h.entity_id AND r.journal_id=h.id) u
   ) v
 ) refs
)
SELECT jsonb_build_object('AtUS',(extract(epoch FROM budget_now())*1000000)::bigint,'Zone',g.policy->>'Zone',
 -- Wallet postings are absent from this list and must not expire its cursor.
 'Watermark',(SELECT count(*) FROM journals j WHERE j.entity_id=g.entity_id AND left(j.event_kind,7)<>'WALLET_'
     AND (j.reverses_journal_id IS NULL OR NOT EXISTS(SELECT FROM journals r
       WHERE r.entity_id=j.entity_id AND r.id=j.reverses_journal_id AND left(r.event_kind,7)='WALLET_')))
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
 WHERE p.tab='balances' AND coalesce(to_jsonb(a)->>'business_scope','OTC')='OTC'
 AND (p.cur='' OR p.cur=a.currency) AND (p.category='' OR p.category=a.category)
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
), overdue AS MATERIALIZED (
 -- The clock can advance without a settlement write. Build both affected
 -- currency keys once at the same instant as the preview and its export.
 SELECT s.entity_id,s.institution_id,s.receive_currency,s.pay_currency
 FROM param p JOIN settlement_status s ON s.entity_id=p.org
 WHERE p.tab='settlement' AND p.venue='' AND (p.party='' OR p.party=s.institution_id)
 AND NOT s.released AND s.due_us<=p.now_us AND (p.cur='' OR p.cur IN (s.receive_currency,s.pay_currency))
), late_legs AS (
 SELECT entity_id,institution_id,receive_currency AS asset FROM overdue
 UNION
 SELECT entity_id,institution_id,pay_currency AS asset FROM overdue
), clients AS MATERIALIZED (
 SELECT c.*, (c.disputed OR o.asset IS NOT NULL) AS in_review
 FROM ops_book_customers c JOIN param p ON c.entity_id=p.org
 LEFT JOIN late_legs o ON o.entity_id=c.entity_id AND o.institution_id=c.party AND o.asset=c.currency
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
    'OpenOut',c.open_out,'Unapplied',c.unapplied,'Oldest',c.oldest,'Disputed',c.in_review,'Claims',c.claims,
    'Pending',c.pending) ORDER BY c.party,c.currency) FROM clients c),
 'Rules',(SELECT jsonb_object_agg(r.institution_id,jsonb_build_object('Policy',r.policy,'Used',r.used,'Lots',r.lots)) FROM rules r)
 )::jsonb AS payload FROM param p;

-- name: RecordBookExport :exec
INSERT INTO ops_book_exports(entity_id,operation_id,filters,row_count,file_digest)
 VALUES(sqlc.arg(entity)::text,sqlc.arg(intent)::text,sqlc.arg(filters)::jsonb,
        sqlc.arg(row_count)::bigint,sqlc.arg(file_digest)::text);
