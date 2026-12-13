-- +goose Up
-- Work after 00018 adjusts the position for base fees. Sealed cuts keep
-- their original totals, and the caller still takes one statement snapshot.
ALTER FUNCTION recon_spot_net(text,jsonb) RENAME TO recon_spot_net_v33;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION recon_spot_net(org text, cut jsonb) RETURNS jsonb LANGUAGE sql STABLE AS $$
WITH frame AS MATERIALIZED (
 SELECT recon_spot_net_v33(org,cut) AS snapshot
), exchange AS MATERIALIZED (
 -- Each proof stores BOTH legs. Take exactly its own leg's Counter and
 -- the corresponding immutable movement. Never infer a desk from entries.
 -- A reversed payment contributes no principal. Approval alone cannot
 -- exclude a payment.
 SELECT r.currency,p.leg->>'Counter' AS account_key,
   sum(CASE r.direction WHEN 'INBOUND' THEN -r.amount_text::numeric
                        ELSE r.amount_text::numeric END) FILTER (WHERE x.original_id IS NULL) AS delta
 FROM ops_movements m JOIN ops_movement_legs l USING(entity_id,operation_id)
 JOIN registry_movements r USING(entity_id,operation_id,leg_id)
 JOIN ops_movement_proofs v USING(entity_id,proof)
 CROSS JOIN LATERAL jsonb_array_elements(v.body->'Legs') p(leg)
 LEFT JOIN ops_movement_reversals x ON x.entity_id=m.entity_id AND x.original_id=m.journal_id
 WHERE m.entity_id=org AND m.kind='EXCHANGE'
   AND p.leg->'Leg'->>'proof'=l.proof AND p.leg->'Leg'->>'currency'=r.currency
 GROUP BY r.currency,p.leg->>'Counter'
), targets AS MATERIALIZED (
 -- A currency shared by several instruments remains UNMAPPED.
 -- A monitored instrument can have genuine quote cash or a virtual
 -- customer leg even before the first conversion.
 SELECT item->>'asset' AS instrument,split_part(item->>'asset','/',1) AS currency,
   (item->>'value')::numeric AS risk_total,(item->>'compare')::numeric AS actual
 FROM frame CROSS JOIN LATERAL jsonb_array_elements(snapshot->'Metrics') lines(item)
 WHERE item->>'Check'='RECON-05' AND item->>'field'='TRADING'
   AND item->>'compare' NOT IN ('UNMAPPED','MISSING')
), client_risk AS (
 -- A risk leg can be virtual. For example, USDT/JPY can create a USD/JPY
 -- leg without a single USD payable. Back out ONLY independently linked
 -- client risk, then add the two real currency amounts in cash below.
 SELECT l.instrument,sum(l.quantity) FILTER (WHERE b.id IS NOT NULL) AS quantity,
        bool_and(b.id IS NOT NULL) AS linked
 FROM targets t JOIN risk_legs l ON l.entity_id=org AND l.instrument=t.instrument
 JOIN risk_events e ON e.entity_id=l.entity_id AND e.id=l.event_id AND e.kind='CLIENT'
 LEFT JOIN order_receipts r ON r.entity_id=e.entity_id AND r.fill_id=e.id AND e.reference=r.trade_id::text
 LEFT JOIN obligations b ON b.entity_id=r.entity_id AND b.trade_id=r.trade_id
 GROUP BY l.instrument
), cash AS (
 -- The original obligation records the exact amounts after rounding.
 -- The quote fixes the trading desk, including for orders with no risk leg.
 SELECT t.instrument,p.definition->>'TradingAccount' AS account_key,
        CASE WHEN b.pay_currency=t.currency THEN b.payable ELSE -b.receivable END AS principal
 FROM targets t JOIN obligations b ON b.entity_id=org AND t.currency IN (b.pay_currency,b.receive_currency)
 JOIN order_receipts r ON r.entity_id=b.entity_id AND r.trade_id=b.trade_id
 LEFT JOIN order_quotes q ON (q.entity_id,q.institution_id,q.subject_id,q.quote_id,q.pair)=
                              (r.entity_id,r.institution_id,r.subject_id,r.quote_id,r.pair)
 LEFT JOIN trading_policies p ON (p.entity_id,p.institution_id,p.subject_id,p.pair,p.revision)=
                                  (q.entity_id,q.institution_id,q.subject_id,q.pair,q.policy_revision)
 UNION ALL
 -- This currency can also be the quote of another filled instrument.
 -- A venue buy credits the base and debits the exact quote notional.
 SELECT t.instrument,o.trading_account,
        CASE WHEN o.side='BUY' THEN f.quantity*f.price ELSE -f.quantity*f.price END
 FROM targets t JOIN venue_fills f ON f.entity_id=org AND split_part(f.pair,'/',2)=t.currency
 JOIN hedge_fill_costs c ON c.entity_id=f.entity_id AND c.fill_id=f.id
 JOIN venue_orders o ON o.entity_id=f.entity_id AND o.id=f.order_id AND o.pair=f.pair
), parts AS (
 SELECT t.instrument,x.account_key,x.delta,0::numeric AS gross,0::numeric AS principal,NULL::numeric AS balance
 FROM targets t JOIN exchange x ON x.currency=t.currency
 UNION ALL
 SELECT instrument,account_key,NULL,0,principal,NULL FROM cash
 UNION ALL
 -- A venue books gross base to TRADING and fees separately to expense.
 SELECT l.instrument,o.trading_account,NULL,CASE WHEN o.side='BUY' THEN -f.quantity ELSE f.quantity END,0,NULL
 FROM targets t JOIN risk_legs l ON l.entity_id=org AND l.instrument=t.instrument
 JOIN risk_events e ON e.entity_id=l.entity_id AND e.id=l.event_id AND e.kind='VENUE'
 LEFT JOIN hedge_fill_costs c ON c.entity_id=e.entity_id AND c.risk_event_id=e.id AND e.reference=c.fill_id::text
 LEFT JOIN venue_fills f ON f.entity_id=c.entity_id AND f.id=c.fill_id AND f.pair=l.instrument
 LEFT JOIN venue_orders o ON o.entity_id=f.entity_id AND o.id=f.order_id AND o.pair=f.pair
 UNION ALL
 -- Count every desk, including ones without authorized activity. Two
 -- opposite unsupported postings must not disappear in a currency sum.
 SELECT t.instrument,a.account_key,NULL,0,0,a.balance
 FROM targets t JOIN ledger_accounts a ON a.entity_id=org AND a.category='TRADING' AND a.currency=t.currency
), desks AS (
 SELECT instrument,account_key,sum(delta) AS delta,sum(gross) AS gross,sum(principal) AS principal,
   coalesce(sum(delta),0)+sum(gross)+sum(principal) AS expected,sum(balance) AS balance
 FROM parts GROUP BY instrument,account_key
), comparison AS (
 SELECT instrument,sum(delta) AS delta,sum(gross) AS gross,sum(principal) AS principal,
   bool_and(account_key IS NOT NULL AND balance IS NOT NULL) AS mapped,
   jsonb_agg(jsonb_build_object('account',account_key,'value',trim_scale(expected)::text,
                               'compare',trim_scale(balance)::text) ORDER BY account_key COLLATE "C")
     FILTER (WHERE expected<>balance) AS mismatches
 FROM desks GROUP BY instrument
), legacy AS MATERIALIZED (
 -- Derive incomplete coverage for both currencies in one pass, independent
 -- of the number of target instruments. A quote currency can itself be a
 -- monitored base. A missing old link still matters at zero net.
 SELECT DISTINCT unnest(ARRAY[h.asset,split_part(coalesce(a.pair,f.pair),'/',2)]) AS currency
 FROM position_events h
 LEFT JOIN customer_trades a ON a.entity_id=h.entity_id AND a.id=h.customer_trade_id
 LEFT JOIN order_receipts r ON r.entity_id=h.entity_id AND r.trade_id=h.customer_trade_id
 LEFT JOIN obligations b ON b.entity_id=r.entity_id AND b.trade_id=r.trade_id
 LEFT JOIN venue_fills f ON f.entity_id=h.entity_id AND f.id=h.venue_fill_id
 LEFT JOIN hedge_fill_costs c ON c.entity_id=h.entity_id AND c.fill_id=h.venue_fill_id
 WHERE h.entity_id=org AND ((h.customer_trade_id IS NOT NULL AND b.id IS NULL)
                         OR (h.venue_fill_id IS NOT NULL AND c.fill_id IS NULL))
), results AS (
 SELECT t.instrument,t.actual,t.risk_total+coalesce(r.quantity,0)+d.principal+coalesce(d.delta,0) AS wanted,d.delta,
   coalesce(r.quantity,0) AS client_risk,d.principal,
   d.mapped AND coalesce(r.linked,true) AND d.gross=t.risk_total+coalesce(r.quantity,0)
            AND h.currency IS NULL AS mapped,d.mismatches
 FROM targets t JOIN comparison d USING(instrument) LEFT JOIN client_risk r USING(instrument)
 LEFT JOIN legacy h ON h.currency=t.currency
)
SELECT CASE WHEN EXISTS(SELECT FROM targets) THEN
 jsonb_set(snapshot,'{Metrics}',(
   SELECT jsonb_agg(CASE WHEN x.instrument IS NULL THEN item
     ELSE item || jsonb_build_object('value',trim_scale(x.wanted)::text)
       || CASE WHEN x.delta IS NULL THEN '{}'::jsonb
               ELSE jsonb_build_object('exchangeTrading',trim_scale(x.delta)::text) END
       || CASE WHEN x.client_risk=0 AND x.principal=0 THEN '{}'::jsonb
               ELSE jsonb_build_object('clientRisk',trim_scale(x.client_risk)::text,
                                       'otherPrincipal',trim_scale(x.principal)::text) END
       -- A finding has one independent correction and one immutable ID.
       -- Emit each wrong desk in key order, without counting its currency
       -- total a second time. Sealed totals remain available for review.
       || CASE WHEN detail IS NOT NULL THEN detail || jsonb_build_object(
                 'trace',detail->>'account','reference',detail->>'account',
                 'tradingExpected',trim_scale(x.wanted)::text,'tradingObserved',item->>'compare')
               WHEN x.actual<>x.wanted THEN '{}'::jsonb
               WHEN NOT x.mapped THEN jsonb_build_object('compare','UNMAPPED','tradingObserved',item->>'compare')
               ELSE '{}'::jsonb END
     END ORDER BY n,ordinal)
   FROM jsonb_array_elements(snapshot->'Metrics') WITH ORDINALITY AS lines(item,n)
   LEFT JOIN results x ON x.instrument=item->>'asset' AND item->>'Check'='RECON-05' AND item->>'field'='TRADING'
   LEFT JOIN LATERAL jsonb_array_elements(x.mismatches) WITH ORDINALITY AS bad(detail,ordinal) ON x.mapped
 ))
 ELSE snapshot END
FROM frame
$$;
-- +goose StatementEnd

-- +goose Down
-- Keep original and new cuts, books and payment evidence intact.
DROP FUNCTION recon_spot_net(text,jsonb);
ALTER FUNCTION recon_spot_net_v33(text,jsonb) RENAME TO recon_spot_net;
