-- name: AdvanceVenueEgress :one
-- The increment is provisional. The importer must verify the exact next
-- revision and install the complete approval before committing.
INSERT INTO venue_egresses(venue,egress,revision) VALUES ($1,$2,1)
ON CONFLICT(venue,egress) DO UPDATE SET revision=venue_egresses.revision+1
RETURNING revision;

-- name: OpenVenueBatch :execrows
-- A distinct active batch on this egress violates venue_active_batch.
INSERT INTO venue_batches(venue,egress,batch) VALUES ($1,$2,$3)
ON CONFLICT(venue,batch) DO UPDATE SET batch=excluded.batch
WHERE NOT venue_batches.retired AND venue_batches.egress=excluded.egress;

-- name: InstallVenueWindow :execrows
WITH stamp AS MATERIALIZED (SELECT venue_window_now()::bigint AS at_us)
INSERT INTO venue_windows(venue,egress,revision,batch,from_us,until_us,raw_total,weight_total,
    reserve_raw,reserve_weight,raw_left,weight_left,observed_us,blocked_until_us)
SELECT h.venue,h.egress,h.revision,sqlc.arg(batch),sqlc.arg(starts)::bigint,sqlc.arg(ends)::bigint,
    sqlc.arg(raw)::bigint,sqlc.arg(weight)::bigint,sqlc.arg(reserve_raw),sqlc.arg(reserve_weight),
    sqlc.arg(raw),sqlc.arg(weight),s.at_us,coalesce(w.blocked_until_us,0)
FROM venue_egresses h CROSS JOIN stamp s
LEFT JOIN venue_windows w ON w.venue=h.venue AND w.egress=h.egress AND w.revision=h.revision-1
WHERE h.venue=sqlc.arg(venue) AND h.egress=sqlc.arg(egress) AND sqlc.arg(ends)>s.at_us
 AND (h.revision=1 OR (w.live_ticket=0 AND w.until_us<=s.at_us AND w.observed_us<=s.at_us AND w.until_us<=sqlc.arg(starts)));

-- name: BindVenueUIDs :exec
-- Acquire global keys in a stable order, including when two different
-- egresses concurrently import overlapping sets of accounts.
INSERT INTO venue_uids(venue,uid,account)
SELECT sqlc.arg(venue)::text,(a->>'UID')::bigint,a->>'Account'
FROM jsonb_array_elements(sqlc.arg(accounts)::jsonb) a
ORDER BY (a->>'UID')::bigint
ON CONFLICT(venue,uid) DO NOTHING;

-- name: InstallVenueAccounts :execrows
-- A name can receive a different UID only after its old batch was retired.
-- Each input must match both immutable UID binding and durable alias owner.
WITH settings AS MATERIALIZED (
 SELECT u.venue,u.uid,u.account,a->>'Entity' AS entity_id,
        (a->>'Orders')::bigint AS quota,(a->>'GapUS')::bigint AS gap_us
 FROM jsonb_array_elements(sqlc.arg(accounts)::jsonb) a
 JOIN venue_uids u ON u.venue=sqlc.arg(venue) AND u.uid=(a->>'UID')::bigint AND u.account=a->>'Account'
), bound AS (
 INSERT INTO venue_aliases(venue,account,egress,batch,uid,entity_id)
 SELECT venue,account,sqlc.arg(egress)::text,sqlc.arg(batch)::text,uid,entity_id
 FROM settings ORDER BY account
 ON CONFLICT(venue,account) DO UPDATE SET uid=excluded.uid,batch=excluded.batch
 WHERE venue_aliases.egress=excluded.egress AND venue_aliases.entity_id=excluded.entity_id
   AND (venue_aliases.batch<>excluded.batch OR venue_aliases.uid=excluded.uid)
 RETURNING venue,account,egress,uid
)
INSERT INTO venue_window_accounts(venue,egress,revision,account,uid,orders_total,orders_left,gap_us)
SELECT b.venue,b.egress,sqlc.arg(revision)::bigint,b.account,b.uid,s.quota,s.quota,s.gap_us
FROM bound b JOIN settings s USING(venue,account,uid);

-- name: LockVenueEgress :one
-- Take a new READ COMMITTED snapshot for the state read AFTER this wait.
SELECT revision FROM venue_egresses WHERE venue=$1 AND egress=$2 FOR UPDATE;

-- name: ReadVenueWindow :one
-- Keep the greatest observed time even on a denied dispatch. An expired
-- window cannot reopen and an in-flight permit cannot predate its claim.
WITH stamp AS MATERIALIZED (SELECT venue_window_now()::bigint AS at_us),
watched AS (
 UPDATE venue_windows x SET observed_us=greatest(x.observed_us,s.at_us)
 FROM stamp s WHERE x.venue=sqlc.arg(venue) AND x.egress=sqlc.arg(egress) AND x.revision=sqlc.arg(revision)
 RETURNING x.venue,x.egress,x.revision,x.batch,x.raw_left,x.weight_left,x.reserve_raw,x.reserve_weight,x.live_ticket,
           x.observed_us,x.from_us,x.until_us,x.blocked_until_us
)
SELECT w.raw_left,w.weight_left,w.reserve_raw,w.reserve_weight,w.live_ticket,p.orders_left,p.gap_us,s.at_us,w.observed_us,
 coalesce((SELECT greatest(c.next_us,c.claimed_us+p.gap_us) FROM venue_rest_calls c
    WHERE c.venue=p.venue AND c.uid=p.uid AND c.next_us>0 ORDER BY c.ticket DESC LIMIT 1),0)::bigint AS next_us,
 (NOT b.retired AND w.from_us<=s.at_us AND s.at_us<w.until_us AND s.at_us=w.observed_us AND s.at_us>=w.blocked_until_us)::boolean AS active,
 EXISTS(SELECT FROM venue_rest_calls t WHERE t.ticket=w.live_ticket AND t.venue=w.venue AND t.egress=w.egress
   AND t.revision=w.revision AND t.batch=w.batch AND t.account=p.account AND t.uid=p.uid) AS owns_ticket,
 coalesce((SELECT t.reference FROM venue_rest_calls t WHERE t.ticket=w.live_ticket AND t.kind='NEW'),'')::text AS new_reference,
 EXISTS(SELECT FROM venue_rest_calls t WHERE t.venue=w.venue AND t.uid=p.uid
   AND t.reference=sqlc.arg(ref)::text AND t.reference<>'') AS duplicate_ref
FROM watched w CROSS JOIN stamp s
JOIN venue_batches b USING(venue,egress,batch)
JOIN venue_window_accounts p USING(venue,egress,revision)
JOIN venue_aliases a USING(venue,egress,batch,account,uid)
WHERE a.batch=sqlc.arg(batch) AND p.account=sqlc.arg(account) AND p.uid=sqlc.arg(uid) AND a.entity_id=sqlc.arg(entity);

-- name: FinalVenueTime :one
-- The caller owns the egress and window locks. A primary order check may
-- have waited for another transaction. Sample after that wait, even for
-- a denial, so the old interval cannot reopen if the clock moves back.
WITH stamp AS MATERIALIZED (SELECT venue_window_now()::bigint AS at_us)
UPDATE venue_windows x SET observed_us=greatest(x.observed_us,s.at_us)
FROM stamp s WHERE x.venue=sqlc.arg(venue) AND x.egress=sqlc.arg(egress) AND x.revision=sqlc.arg(revision)
RETURNING (s.at_us=x.observed_us AND s.at_us<x.until_us)::boolean AS allowed;

-- name: VenueInboundAllowed :one
-- An already open stream can still report a fill while REST is on hold.
-- The durable batch and account fences still apply. No write per message.
WITH stamp AS MATERIALIZED (SELECT venue_window_now()::bigint AS at_us)
SELECT (NOT b.retired AND w.from_us<=s.at_us AND s.at_us<w.until_us AND w.observed_us<=s.at_us)::boolean AS allowed,
 CASE WHEN s.at_us>=w.until_us AND w.observed_us<w.until_us THEN s.at_us ELSE 0 END::bigint AS expired_us
 FROM venue_windows w CROSS JOIN stamp s
 JOIN venue_egresses h USING(venue,egress,revision)
 JOIN venue_batches b USING(venue,egress,batch)
 JOIN venue_window_accounts p USING(venue,egress,revision)
 JOIN venue_aliases a USING(venue,egress,batch,account,uid)
 WHERE w.venue=sqlc.arg(venue) AND w.egress=sqlc.arg(egress) AND w.revision=sqlc.arg(revision)
   AND w.batch=sqlc.arg(batch) AND p.account=sqlc.arg(account) AND p.uid=sqlc.arg(uid) AND a.entity_id=sqlc.arg(entity)
;

-- name: ObserveVenueExpiry :exec
-- Persist the exact expired observation, even if time moved backwards
-- between the read and this exceptional write. Valid inbound stays read-only.
UPDATE venue_windows SET observed_us=greatest(observed_us,sqlc.arg(expired_us)::bigint)
 WHERE venue=sqlc.arg(venue) AND egress=sqlc.arg(egress) AND revision=sqlc.arg(revision)
 AND observed_us<until_us AND until_us<=sqlc.arg(expired_us);

-- name: ClaimVenueTicket :one
WITH issued AS (
 INSERT INTO venue_rest_calls(venue,egress,revision,batch,account,uid,kind,reference,raw_cost,weight_cost,orders_cost,claimed_us,next_us)
 VALUES(sqlc.arg(venue),sqlc.arg(egress),sqlc.arg(revision),sqlc.arg(batch),sqlc.arg(account),sqlc.arg(uid),
   sqlc.arg(kind),sqlc.arg(reference),sqlc.arg(raw_cost),sqlc.arg(weight_cost),sqlc.arg(orders_cost),sqlc.arg(claimed_us),sqlc.arg(next_us))
 ON CONFLICT DO NOTHING
 RETURNING ticket,venue,egress,revision,account,uid,orders_cost,raw_cost,weight_cost
), charged AS (
 UPDATE venue_window_accounts a SET orders_left=a.orders_left-t.orders_cost FROM issued t
 WHERE a.venue=t.venue AND a.egress=t.egress AND a.revision=t.revision AND a.account=t.account AND a.uid=t.uid
   AND a.orders_left>=t.orders_cost RETURNING a.uid
)
UPDATE venue_windows w SET live_ticket=t.ticket,raw_left=w.raw_left-t.raw_cost,weight_left=w.weight_left-t.weight_cost
FROM issued t WHERE w.venue=t.venue AND w.egress=t.egress AND w.revision=t.revision AND w.live_ticket=0
 AND EXISTS(SELECT FROM charged)
RETURNING w.live_ticket;

-- name: ReleaseVenueTicket :execrows
UPDATE venue_windows SET live_ticket=0,blocked_until_us=greatest(blocked_until_us,sqlc.arg(deadline)::bigint)
WHERE venue=sqlc.arg(venue) AND egress=sqlc.arg(egress) AND revision=sqlc.arg(revision)
  AND live_ticket=sqlc.arg(ticket);

-- name: RetireVenueBatch :execrows
UPDATE venue_batches SET retired=true WHERE venue=$1 AND egress=$2 AND batch=$3;
