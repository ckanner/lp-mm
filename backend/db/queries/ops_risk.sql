-- name: RiskFrame :one
WITH
 moment AS (SELECT (extract(epoch FROM statement_timestamp())*1000000)::bigint AS now_us),
 active AS (SELECT coalesce((SELECT c.halted FROM execution_controls c WHERE c.entity_id=sqlc.arg(entity)::text
    ORDER BY c.revision DESC LIMIT 1),true) AS halted),
 -- The pending view represents all orders without a spot plan with plan_id=0.
 -- Preserve the primary key on that branch instead of matching an order
 -- by symbol or adding its in-flight amount a second time.
 reservations AS (
   SELECT h.instrument,h.pending,h.side,
     coalesce((extract(epoch FROM o.sending_at)*1000000)::bigint,p.planned_us) AS since_us,
     o.id AS order_id,coalesce(o.state='SENDING',false) OR coalesce(last_report.review,false) AS unknown,
     NULL::bigint AS fx_alert_us
   FROM pending_hedges h
   LEFT JOIN hedge_plans p ON p.entity_id=h.entity_id AND p.id=h.plan_id
   LEFT JOIN venue_orders o ON o.entity_id=h.entity_id AND o.plan_id=h.plan_id
   LEFT JOIN LATERAL (SELECT r.review FROM hedge_reports r WHERE r.entity_id=h.entity_id AND r.order_id=o.id ORDER BY r.id DESC LIMIT 1) last_report ON true
   WHERE h.entity_id=sqlc.arg(entity) AND h.plan_id<>0
   UNION ALL
   SELECT o.pair,o.in_flight,o.side,(extract(epoch FROM o.sending_at)*1000000)::bigint,
     d.order_id,false,
     -- The current cause has its own clock. A sequence gap can open
     -- after an acknowledged order has already traded for some time.
     CASE WHEN o.fx_reference IS NULL THEN NULL
       WHEN f.review THEN (SELECT (extract(epoch FROM r.recorded_at)*1000000)::bigint
         FROM fx_trade_received r WHERE r.head_id=f.id AND r.outcome='CONFLICT' ORDER BY r.id LIMIT 1)
       WHEN f.logon_seq=0 THEN (SELECT s.sent_us FROM fx_trade_sent s
         WHERE s.head_id=f.id AND s.generation=f.generation AND s.kind='A' ORDER BY s.seq DESC LIMIT 1)
       WHEN f.next_in<=f.logon_seq THEN (SELECT (extract(epoch FROM r.recorded_at)*1000000)::bigint
         FROM fx_trade_received r WHERE r.head_id=f.id AND r.generation=f.generation AND r.outcome='LOGON' AND r.seq=f.logon_seq)
       WHEN NOT EXISTS (SELECT FROM fx_trade_received r WHERE r.head_id=d.head_id AND r.order_id=o.id AND r.outcome IN ('APPLIED','STATUS'))
         THEN (extract(epoch FROM o.sending_at)*1000000)::bigint
     END
   FROM venue_orders o
   LEFT JOIN fx_dispatches d ON d.entity_id=o.entity_id AND d.order_id=o.id
   LEFT JOIN fx_trade_heads f ON f.entity_id=d.entity_id AND f.id=d.head_id
   WHERE o.entity_id=sqlc.arg(entity) AND o.plan_id IS NULL AND o.in_flight>0
 ), open_orders AS (
   SELECT instrument,sum(pending) AS held,min(side) AS direction,count(DISTINCT side) AS sides,
     min(since_us) AS since_us,CASE WHEN count(*)=1 THEN min(order_id) END AS order_id,
     bool_or(unknown) AS unknown,min(fx_alert_us) AS fx_alert_us
   FROM reservations GROUP BY instrument
 ), current_risk AS (
  SELECT p.instrument,p.revision,p.net,p.average,p.open_cost,p.realized,p.stopped,p.route_blocked,p.control_id,
    p.reason,a.at_us,a.detail,a.revision AS evaluated,
    coalesce(o.held,0) AS held,o.direction,o.order_id,o.fx_alert_us,coalesce(o.unknown OR o.sides>1,false) AS unknown,
    coalesce(o.since_us,lot_clock.first_opened,a.at_us) AS since_us,
    lot_clock.lot_due,
    CASE WHEN p.net<0 THEN a.detail->>'short_band' ELSE a.detail->>'long_band' END AS band,
    CASE WHEN p.net<0 THEN a.detail->>'short_max' ELSE a.detail->>'long_max' END AS side_limit,
    (a.detail->>'max_gross')::numeric AS gross_limit,
    m.now_us,c.halted
  FROM positions p CROSS JOIN moment m CROSS JOIN active c
  LEFT JOIN risk_actions a ON a.entity_id=p.entity_id AND a.id=p.control_id
  LEFT JOIN open_orders o ON o.instrument=p.instrument
  -- Late fills are appended in booking order. Keep both clocks independent of FIFO order.
  CROSS JOIN LATERAL (
    SELECT min((l->>'Opened')::bigint) AS first_opened,min((l->>'Due')::bigint) AS lot_due
    FROM jsonb_array_elements(p.lots) l
  ) lot_clock
  WHERE p.entity_id=sqlc.arg(entity) AND (p.revision>0 OR o.held>0)
 ), projection AS (
   SELECT instrument AS pair,trim_scale(net)::text AS net,trim_scale(average)::text AS "averagePrice",
     trim_scale(realized)::text AS realized,band,side_limit AS "limit",
     coalesce(direction,CASE WHEN net<0 THEN 'BUY' ELSE 'SELL' END) AS side,
     trim_scale(held)::text AS pending,coalesce('H-'||order_id,'') AS "externalOrderId",
     trim_scale(open_cost)::text AS "OpenCost",
     CASE WHEN halted OR unknown OR held>0 OR stopped OR route_blocked OR (net<>0 AND lot_due IS NULL) THEN '0'
          WHEN evaluated=revision AND at_us BETWEEN now_us-3000000 AND now_us AND detail ? 'target' THEN
             trim_scale(least(abs((detail->>'sendable')::numeric),greatest(abs((detail->>'target')::numeric)-held,0)))::text END AS sendable,
     CASE WHEN unknown OR held>0 OR halted OR stopped OR route_blocked OR (net<>0 AND lot_due IS NULL) OR evaluated IS DISTINCT FROM revision THEN 'UNVERIFIED'
          WHEN net=0 THEN 'SETTLED' WHEN lot_due<=now_us OR detail->>'mode' IN ('EXPIRED','FORCED','STOP') THEN 'DUE'
          WHEN abs(net)>band::numeric THEN 'OVER_BAND' ELSE 'WAITING' END AS reason,
     since_us AS "SinceUS",lot_due AS "DueUS",at_us AS "MarkUS",
     fx_alert_us AS "FXAlertUS",
     CASE WHEN unknown OR stopped OR route_blocked OR (detail->>'alarm')::boolean THEN reason||CASE WHEN (detail->>'band_tightened')::boolean THEN '，持仓带已按美元上限收紧' ELSE '' END END AS "Warning",
     control_id AS "ControlID",evaluated IS DISTINCT FROM revision AS "Stale"
   FROM current_risk
 ), latest_policies AS (
   -- Only the operations view needs alarm thresholds. Fetch the keys of
   -- current revisions in reverse primary-key order, without sorting past
   -- policy payloads or loading clients' rules for a dealer's snapshot.
   SELECT DISTINCT ON (institution_id,subject_id,pair)
     institution_id,subject_id,pair,revision
   FROM trading_policies
   WHERE sqlc.arg(include_warnings)::boolean AND entity_id=sqlc.arg(entity)
   ORDER BY institution_id DESC,subject_id DESC,pair DESC,revision DESC
 ), dollar_limits AS (
   -- Same policy scope and enablement as a fiat quote. Look up the latest
   -- version before testing its flag, so a disabled product cannot reappear.
   -- Only the distinct limit pairs are needed, never the customer identity.
   SELECT DISTINCT p.definition->>'LongUSD' AS "LongUSD",p.definition->>'ShortUSD' AS "ShortUSD"
   FROM latest_policies k
   JOIN trading_policies p ON p.entity_id=sqlc.arg(entity)
     AND (p.institution_id,p.subject_id,p.pair,p.revision)=(k.institution_id,k.subject_id,k.pair,k.revision)
   JOIN LATERAL (
     SELECT v.enabled FROM fiat_versions v
     WHERE v.entity_id=sqlc.arg(entity) AND v.currency=split_part(p.pair,'/',2)
     ORDER BY v.revision DESC LIMIT 1
   ) f ON f.enabled
   JOIN LATERAL (
     SELECT i.definition FROM instrument_versions i
     WHERE i.entity_id=sqlc.arg(entity) AND i.institution_id=p.institution_id AND i.pair=p.pair
     ORDER BY i.revision DESC LIMIT 1
   ) i ON i.definition->>'Enabled'='true'
 ), ended_hedges AS (
   -- The same rows that keep quotes closed. Once an order has ended it holds
   -- nothing, so no position names it any more.
   -- A conversion stops the institutions only from an account that they use too.
   SELECT o.id AS "ID",o.pair AS "Pair",(o.pair<>'USDT/USD' OR EXISTS(
      SELECT FROM latest_policies k JOIN trading_policies t
        ON (t.entity_id,t.institution_id,t.subject_id,t.pair,t.revision)=(sqlc.arg(entity),k.institution_id,k.subject_id,k.pair,k.revision)
      CROSS JOIN LATERAL jsonb_array_elements(nullif(t.definition->'Routes','null')) r
      WHERE (r->>'Venue',r->>'Account')=(o.venue,o.venue_account))) AS "Shared",o.state AS "State",trim_scale(o.filled)::text AS "Filled",trim_scale(o.quantity)::text AS "Quantity",
     (SELECT (extract(epoch FROM max(r.received_at))*1000000)::bigint FROM hedge_reports r WHERE r.entity_id=o.entity_id AND r.order_id=o.id) AS "SinceUS"
   FROM hedge_endings e JOIN venue_orders o ON (o.entity_id,o.id)=(e.entity_id,e.order_id)
   WHERE sqlc.arg(include_warnings) AND e.entity_id=sqlc.arg(entity) AND e.command_id IS NULL
   ORDER BY o.id LIMIT 20
 ), stalled_hedges AS (
   SELECT s.instrument AS "Pair",s.withdrawn AS "Withdrawn",s.since_us AS "SinceUS"
   FROM hedge_stalled s WHERE sqlc.arg(include_warnings) AND s.entity_id=sqlc.arg(entity)
 ), posted AS (
   -- Same signed scope as currency_exposures.net. Group once so an absent
   -- source stays NULL and the display-only margin sign cannot affect net.
   -- own leaves the wallet out, as CurrentUSD does for the limits.
   SELECT currency AS asset,trim_scale(sum(balance)) AS net,
     trim_scale(sum(balance) FILTER(WHERE left(account_key,7)<>'wallet:')) AS own,
     trim_scale(sum(balance) FILTER(WHERE category='BANK')) AS bank,
     trim_scale(sum(balance) FILTER(WHERE category='VENUE')) AS venue,
     trim_scale(sum(balance) FILTER(WHERE category='BROKER')) AS broker,
     trim_scale(-sum(balance) FILTER(WHERE category='MARGIN')) AS margin,
     trim_scale(sum(balance) FILTER(WHERE category='CUSTODY')) AS custody,
     trim_scale(sum(balance) FILTER(WHERE category='CLIENT')) AS client
   FROM ledger_accounts WHERE entity_id=sqlc.arg(entity) AND category IN ('BANK','BROKER','VENUE','CLIENT','MARGIN','CUSTODY')
   GROUP BY currency
 ), balances AS (
   -- Aggregates can exceed the decimal contract even with valid account rows.
   SELECT asset,
     CASE WHEN valid_magnitude(abs(net)) THEN net::text END AS net,
     CASE WHEN valid_magnitude(abs(bank)) THEN bank::text END AS bank,
     CASE WHEN valid_magnitude(abs(venue)) THEN venue::text END AS venue,
     CASE WHEN valid_magnitude(abs(broker)) THEN broker::text END AS broker,
     CASE WHEN valid_magnitude(abs(margin)) THEN margin::text END AS margin,
     CASE WHEN valid_magnitude(abs(custody)) THEN custody::text END AS custody,
     CASE WHEN valid_magnitude(abs(client)) THEN client::text END AS client
   FROM posted
 ), prices AS (
   -- The last evaluation can be hours old. Only the current books may price
   -- a position, and their reader decides whether they are still valid.
   SELECT jsonb_build_object('Route',jsonb_build_object('Venue',h.venue,'Pair',h.pair),
     'Revision',h.revision,'Generation',h.generation,'SequenceNo',h.sequence_no,
     'OpenedUS',h.opened_us,'CapturedUS',h.captured_us,'Definition',v.definition,
     'Levels',b.levels||jsonb_build_object('Bids',jsonb_path_query_array(b.levels,'$.Bids[0]'),'Asks',jsonb_path_query_array(b.levels,'$.Asks[0]'))) AS book
   FROM market_heads h
   JOIN market_books b USING(venue,pair,generation,sequence_no)
   JOIN market_source_versions v USING(venue,pair,revision)
   WHERE h.active AND pair IN (SELECT CASE WHEN r.instrument='USDT/USD' THEN h.pair ELSE r.instrument END FROM current_risk r WHERE r.net<>0)
 )
SELECT m.now_us AS captured_us,(extract(epoch FROM clock_timestamp())*1000000)::bigint AS server_us,c.halted::boolean AS halted,
 jsonb_build_object('Asset','USD',
   -- Without a position of the institutions there is nothing to set against the limit.
   'Exposure',CASE WHEN EXISTS(SELECT FROM current_risk r WHERE r.instrument<>'USDT/USD') THEN e.own::text END,'Combined',e.total::text,
   'OwnUSD',(SELECT CASE WHEN valid_magnitude(abs(coalesce(sum(own),0))) THEN coalesce(sum(own),0)::text END FROM posted WHERE asset='USD'),
   'USDLimits',coalesce((SELECT jsonb_agg(to_jsonb(l)) FROM dollar_limits l),'[]'::jsonb),
   'Ended',(SELECT jsonb_agg(to_jsonb(e) ORDER BY e."ID") FROM ended_hedges e),
   'Stalled',(SELECT jsonb_agg(to_jsonb(s) ORDER BY s."Pair") FROM stalled_hedges s),
   -- Conversions have a limit of their own, in the coin and not in dollars.
   'Limit',(SELECT CASE WHEN count(gross_limit)=count(*) THEN trim_scale(min(gross_limit))::text END FROM current_risk WHERE instrument<>'USDT/USD'))::jsonb AS summary,
 coalesce((SELECT jsonb_agg(to_jsonb(p) ORDER BY pair) FROM projection p),'[]'::jsonb)::jsonb AS instruments,
 coalesce((SELECT jsonb_agg(to_jsonb(b) ORDER BY asset) FROM balances b),'[]'::jsonb)::jsonb AS balances,
 coalesce((SELECT jsonb_agg(book) FROM prices),'[]'::jsonb)::jsonb AS books
FROM moment m CROSS JOIN active c CROSS JOIN total_exposure(sqlc.arg(entity)::text,sqlc.arg(synthetic)::text) e;

-- name: ConvertUsage :one
SELECT coalesce(trim_scale(u.inventory_limit)::text,'')::text AS inventory_limit,coalesce(u.state,-1)::integer AS state FROM wallet_convert_usage(sqlc.arg(entity)) u;
