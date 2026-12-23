-- name: ConfigureBroker :one
WITH h AS (
 INSERT INTO fx_trade_heads(entity_id,venue,venue_account,pair,sender,target,trading_key,position_key,collateral_key,expense_key,binding,revision,enabled)
 SELECT sqlc.arg(entity)::text,sqlc.arg(venue)::text,sqlc.arg(account)::text,sqlc.arg(pair)::text,
   sqlc.arg(sender)::text,sqlc.arg(target)::text,sqlc.arg(trading)::text,sqlc.arg(position_key)::text,
   sqlc.arg(collateral)::text,sqlc.arg(expense)::text,sqlc.arg(binding)::bytea,sqlc.arg(expected)::bigint+1,sqlc.arg(enabled)::boolean
 WHERE sqlc.arg(expected)::bigint=0 OR EXISTS(SELECT FROM fx_trade_heads x WHERE x.binding=sqlc.arg(binding)::bytea)
 ON CONFLICT(binding) DO UPDATE SET enabled=excluded.enabled,revision=excluded.revision
 WHERE fx_trade_heads.revision=sqlc.arg(expected)::bigint
 RETURNING id,revision,enabled
)
INSERT INTO fx_trade_policy(head_id,revision,enabled,actor)
 SELECT id,revision,enabled,sqlc.arg(actor) FROM h RETURNING revision;

-- name: OpenBroker :one
UPDATE fx_trade_heads SET generation=generation+1,logon_seq=0 WHERE binding=$1 RETURNING id,generation;

-- name: LockBroker :one
SELECT id,revision,enabled,review,next_in,logon_seq FROM fx_trade_heads
 WHERE binding=$1 AND generation=$2 FOR UPDATE;

-- name: BrokerOutput :one
WITH turn AS (
 UPDATE fx_trade_heads h SET next_out=h.next_out+1 WHERE h.id=sqlc.arg(head_id) AND h.generation=sqlc.arg(generation)
 RETURNING h.id,h.generation,h.next_out-1 AS seq
)
INSERT INTO fx_trade_sent(head_id,generation,seq,kind,order_id,first_no,last_no,sent_us)
 SELECT id,generation,seq,sqlc.arg(kind),NULLIF(sqlc.arg(order_id)::bigint,0),
 sqlc.arg(first_no),sqlc.arg(last_no),(extract(epoch FROM clock_timestamp())*1000000)::bigint FROM turn
 RETURNING seq,sent_us;

-- name: ObserveBroker :one
WITH h AS (
 SELECT * FROM fx_trade_heads WHERE binding=sqlc.arg(binding) FOR UPDATE
)
INSERT INTO fx_broker_checks(head_id,proof,cut_us,until_us,base,counter,deposit,used,credit,local_base,local_counter,local_margin)
 SELECT h.id,sqlc.arg(proof),sqlc.arg(cut_us)::bigint,sqlc.arg(until_us)::bigint,
 sqlc.arg(base)::text::numeric,sqlc.arg(counter)::text::numeric,sqlc.arg(deposit)::text::numeric,
 sqlc.arg(used)::text::numeric,sqlc.arg(credit)::text::numeric,b.balance,q.balance,c.balance
 FROM h JOIN ledger_accounts b ON b.entity_id=h.entity_id AND b.account_key=h.position_key AND b.owner_key=h.venue
   AND b.category='BROKER' AND b.subaccount=h.venue_account||'.position' AND b.currency=split_part(h.pair,'/',1)
 JOIN ledger_accounts q ON q.entity_id=h.entity_id AND q.account_key=h.position_key AND q.owner_key=h.venue
   AND q.category='BROKER' AND q.subaccount=h.venue_account||'.position' AND q.currency=split_part(h.pair,'/',2)
 JOIN ledger_accounts c ON c.entity_id=h.entity_id AND c.account_key=h.collateral_key AND c.owner_key=h.venue
   AND c.category='BROKER' AND c.subaccount=h.venue_account||'.margin' AND c.currency=q.currency
 WHERE sqlc.arg(cut_us)::bigint>h.changed_us AND sqlc.arg(cut_us)::bigint<=extract(epoch FROM clock_timestamp())*1000000
   AND sqlc.arg(until_us)::bigint>extract(epoch FROM clock_timestamp())*1000000
   AND NOT EXISTS(SELECT FROM fx_broker_checks x WHERE x.head_id=h.id AND x.cut_us>=sqlc.arg(cut_us)::bigint)
 RETURNING id,matched;

-- name: BrokerFunds :one
SELECT x.id,x.until_us,trim_scale(x.credit)::text AS credit,trim_scale(x.deposit-x.used)::text AS available FROM fx_trade_heads h
 JOIN fx_broker_checks x ON x.head_id=h.id AND x.id=(SELECT z.id FROM fx_broker_checks z WHERE z.head_id=h.id ORDER BY z.cut_us DESC LIMIT 1)
 JOIN ledger_accounts b ON b.entity_id=h.entity_id AND b.account_key=h.position_key AND b.currency=split_part(h.pair,'/',1)
 JOIN ledger_accounts q ON q.entity_id=h.entity_id AND q.account_key=h.position_key AND q.currency=split_part(h.pair,'/',2)
 JOIN ledger_accounts c ON c.entity_id=h.entity_id AND c.account_key=h.collateral_key AND c.currency=q.currency
 WHERE h.id=sqlc.arg(head_id) AND x.matched AND x.cut_us>h.changed_us AND x.until_us>sqlc.arg(at_us)::bigint
 AND (x.base,x.counter,x.deposit)=(b.balance,q.balance,c.balance)
 AND NOT EXISTS(SELECT FROM fx_broker_holds v WHERE v.head_id=h.id)
 AND EXISTS(SELECT FROM ledger_accounts t WHERE t.entity_id=h.entity_id AND t.category='TRADING' AND t.account_key=h.trading_key AND t.currency=b.currency
   AND coalesce(to_jsonb(t)->>'business_scope','OTC')='OTC')
 AND EXISTS(SELECT FROM ledger_accounts t WHERE t.entity_id=h.entity_id AND t.category='TRADING' AND t.account_key=h.trading_key AND t.currency=q.currency
   AND coalesce(to_jsonb(t)->>'business_scope','OTC')='OTC')
 AND EXISTS(SELECT FROM ledger_accounts t WHERE t.entity_id=h.entity_id AND t.category='FEE' AND t.account_key=h.expense_key AND t.currency=q.currency
   AND coalesce(to_jsonb(t)->>'business_scope','OTC')='OTC')
 FOR SHARE OF b,q,c;

-- name: EnqueueBroker :one
INSERT INTO venue_orders(entity_id,fx_reference,venue,venue_account,client_order_id,pair,side,quantity,limit_price,trading_account,inventory_account)
 SELECT entity_id,sqlc.arg(trigger_ref)::text,venue,venue_account,sqlc.arg(client_id),pair,sqlc.arg(side),
 sqlc.arg(qty)::text::numeric,sqlc.arg(price)::text::numeric,trading_key,position_key FROM fx_trade_heads h WHERE h.id=sqlc.arg(head_id)
 ON CONFLICT DO NOTHING RETURNING id;

-- name: DispatchBroker :one
INSERT INTO fx_dispatches(entity_id,order_id,head_id,generation,revision,check_id,action_id,market_session,market_version,claimed_us,deadline_us,margin_rate,fee_cap)
 SELECT h.entity_id,sqlc.arg(order_id),h.id,h.generation,h.revision,sqlc.arg(check_id),r.id,sqlc.arg(market_session),sqlc.arg(market_version),
 r.at_us,sqlc.arg(deadline)::bigint,sqlc.arg(margin)::text::numeric,sqlc.arg(fee)::text::numeric
 FROM fx_trade_heads h JOIN risk_actions r ON r.entity_id=h.entity_id AND r.instrument=h.pair
 WHERE h.id=sqlc.arg(head_id) AND h.enabled AND NOT h.review AND r.id=sqlc.arg(action_id) AND r.reason='ELIGIBLE'
 AND sqlc.arg(deadline)::bigint>extract(epoch FROM clock_timestamp())*1000000
 RETURNING order_id;

-- name: BrokerWriteGate :one
SELECT c.revision FROM execution_controls c
WHERE c.entity_id=sqlc.arg(entity) AND c.command_id=sqlc.arg(command) AND NOT c.halted
 AND c.revision=sqlc.arg(revision) AND c.writer=sqlc.arg(writer) AND sqlc.arg(node_id)::text=ANY(c.required)
 AND NOT EXISTS(SELECT FROM execution_controls n WHERE n.entity_id=c.entity_id AND n.revision>c.revision)
 AND (sqlc.arg(order_id)::bigint=0 OR EXISTS(
    SELECT FROM fx_dispatches d JOIN fx_trade_heads h ON h.id=d.head_id AND h.generation=d.generation AND h.revision=d.revision
    JOIN venue_orders o ON o.id=d.order_id
    JOIN fx_broker_checks x ON x.id=d.check_id
    JOIN positions p ON p.entity_id=d.entity_id AND p.instrument=h.pair AND p.control_id=d.action_id
    JOIN risk_actions a ON a.id=d.action_id AND a.revision=p.revision
    JOIN market_heads m ON m.venue=h.venue AND m.pair=h.pair AND m.active
      AND (m.generation,m.sequence_no)=(d.market_session,d.market_version)
    JOIN ledger_accounts b ON b.entity_id=h.entity_id AND b.account_key=h.position_key AND b.currency=split_part(h.pair,'/',1)
    JOIN ledger_accounts q ON q.entity_id=h.entity_id AND q.account_key=h.position_key AND q.currency=split_part(h.pair,'/',2)
    JOIN ledger_accounts g ON g.entity_id=h.entity_id AND g.account_key=h.collateral_key AND g.currency=q.currency
    WHERE d.entity_id=c.entity_id AND d.order_id=sqlc.arg(order_id) AND h.enabled AND NOT h.review
 AND EXISTS (SELECT FROM risk_books rb WHERE rb.entity_id=p.entity_id AND
     (to_jsonb(rb)->>'ops_policy' IS NULL OR (
      to_jsonb(rb)#>>'{ops_policy,Blocked}'='false'
      AND (to_jsonb(rb)#>>'{ops_policy,Revision}')::bigint=p.config_revision
      AND extract(epoch FROM clock_timestamp())*1000000>=(to_jsonb(rb)#>>'{ops_policy,FromUS}')::bigint
      AND extract(epoch FROM clock_timestamp())*1000000<(to_jsonb(rb)#>>'{ops_policy,UntilUS}')::bigint)))
      AND h.logon_seq>0 AND h.next_in>h.logon_seq AND x.matched AND x.cut_us>h.changed_us
      AND NOT EXISTS(SELECT FROM fx_broker_checks z WHERE z.head_id=h.id AND z.cut_us>x.cut_us)
      AND (x.base,x.counter,x.deposit)=(b.balance,q.balance,g.balance)
      AND d.claimed_us=sqlc.arg(claimed)::bigint AND d.claimed_us>c.changed_us AND d.deadline_us=sqlc.arg(deadline)::bigint
      AND d.deadline_us>extract(epoch FROM clock_timestamp())*1000000 AND d.action_id=sqlc.arg(action_id)
      AND d.revision=sqlc.arg(route_revision) AND o.state='SENDING' AND o.venue=sqlc.arg(venue)
      AND o.venue_account=sqlc.arg(account) AND o.client_order_id=sqlc.arg(client_id)
      AND o.fx_reference=sqlc.arg(trigger_ref)::text AND o.pair=sqlc.arg(instrument) AND o.side=sqlc.arg(side)
      AND o.quantity=sqlc.arg(qty)::text::numeric AND o.limit_price=sqlc.arg(price)::text::numeric
      AND NOT EXISTS(SELECT FROM fx_trade_received r WHERE r.order_id=o.id)
      AND NOT EXISTS(SELECT FROM fx_trade_sent s WHERE s.order_id=o.id AND s.kind='H')
 ));

-- name: BrokerOrder :one
SELECT o.id,o.side,o.quantity::text AS qty,o.limit_price::text AS price,s.sent_us AS claimed_us,
 EXISTS(SELECT FROM fx_trade_sent l WHERE l.order_id=d.order_id AND l.kind='H')::boolean AS queried,
 COALESCE(o.external_id,(SELECT r.remote_id FROM fx_trade_received r WHERE r.order_id=o.id AND r.outcome IN ('APPLIED','STATUS') ORDER BY r.id LIMIT 1),'')::text AS remote,
 o.state,o.filled::text AS filled,d.fee_cap::text AS fee,
 trim_scale(t.total)::text AS cash,trim_scale(t.charges)::text AS costs
FROM venue_orders o JOIN fx_dispatches d ON d.order_id=o.id
 JOIN fx_trade_sent s ON s.order_id=o.id AND s.kind='D'
 CROSS JOIN LATERAL(SELECT COALESCE(sum(f.quantity*f.price),0) AS total,COALESCE(sum(c.fee),0) AS charges
  FROM venue_fills f JOIN hedge_fill_costs c ON c.entity_id=f.entity_id AND c.fill_id=f.id WHERE f.order_id=o.id) t
 WHERE d.head_id=sqlc.arg(head_id) AND o.client_order_id=sqlc.arg(client_id)
 FOR UPDATE OF o;

-- name: BrokerPrevious :one
SELECT
 EXISTS(SELECT FROM fx_trade_received r WHERE r.head_id=sqlc.arg(head_id) AND r.seq=sqlc.arg(seq) AND
      r.proof=sqlc.arg(proof) AND r.outcome<>'CONFLICT' AND
      coalesce(nullif(r.original_us,0),r.sent_us)=sqlc.arg(original_us))::boolean AS seq_match,
 EXISTS(SELECT FROM fx_trade_received r WHERE r.head_id=sqlc.arg(head_id) AND r.execution_key=sqlc.arg(execution_key)
      AND r.outcome='APPLIED' AND r.proof=sqlc.arg(proof))::boolean AS same,
 EXISTS(SELECT FROM fx_trade_received r WHERE r.head_id=sqlc.arg(head_id) AND r.execution_key=sqlc.arg(execution_key)
      AND r.outcome='APPLIED' AND r.proof<>sqlc.arg(proof))::boolean AS conflict;

-- name: RecordBrokerInput :one
WITH move AS (
 UPDATE fx_trade_heads h SET next_in=sqlc.arg(next_in),logon_seq=sqlc.arg(logon_seq),review=review OR sqlc.arg(outcome)::text='CONFLICT',
 changed_us=CASE WHEN sqlc.arg(outcome)::text='APPLIED' AND sqlc.arg(event_type)::text='F'
    THEN (extract(epoch FROM clock_timestamp())*1000000)::bigint ELSE changed_us END
 WHERE h.id=sqlc.arg(head_id) AND h.generation=sqlc.arg(generation) AND sqlc.arg(sent_us)::bigint<=extract(epoch FROM clock_timestamp())*1000000
 RETURNING id,generation
)
INSERT INTO fx_trade_received(head_id,generation,seq,kind,sent_us,original_us,order_id,execution_key,proof,remote_id,event_type,reason,state,filled,outcome)
 SELECT id,generation,sqlc.arg(seq),sqlc.arg(kind),sqlc.arg(sent_us),sqlc.arg(original_us),NULLIF(sqlc.arg(order_id)::bigint,0),
 sqlc.arg(execution_key),sqlc.arg(proof),sqlc.arg(remote_id),sqlc.arg(event_type)::text,sqlc.arg(reason),sqlc.arg(state),
 sqlc.arg(filled)::text::numeric,sqlc.arg(outcome)::text FROM move
 RETURNING id;


-- name: BrokerSkipLogons :one
-- On a second disconnection during replay, skip only a Logon already
-- stored and validated locally. Unknown gaps can never be skipped.
SELECT coalesce(min(r.seq+1),sqlc.arg(next_in)::bigint)::bigint AS candidate
 FROM fx_trade_received r WHERE r.head_id=sqlc.arg(head_id) AND r.kind='A' AND r.seq>=sqlc.arg(next_in)::bigint
 AND EXISTS(SELECT FROM fx_trade_received x WHERE x.head_id=r.head_id AND x.kind='A' AND x.seq=sqlc.arg(next_in)::bigint)
 AND NOT EXISTS(SELECT FROM fx_trade_received z WHERE z.head_id=r.head_id AND z.kind='A' AND z.seq=r.seq+1);

-- name: LockBrokerMarket :one
-- Require a currently logged-on directional feed with the last W recorded.
SELECT m.generation FROM market_heads m
 JOIN fx_receive_heads f USING(venue,pair,generation)
 JOIN fx_receive_events e USING(venue,pair,generation)
 WHERE m.venue=sqlc.arg(venue) AND m.pair=sqlc.arg(pair) AND m.generation=sqlc.arg(generation)
   AND m.active AND f.logged_on AND e.sequence_no=m.sequence_no AND e.kind='W'
   AND (f.sender,f.target)<>(sqlc.arg(sender)::text,sqlc.arg(target)::text)
 FOR SHARE OF m;
