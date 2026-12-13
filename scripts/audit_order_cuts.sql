-- Candidate historical cuts only. A receipt's wall time cannot establish
-- visibility in another transaction. Review originals before relying on a cut.
-- Return internal ids only, including cuts which have not yet produced a run.
WITH orders AS (
    SELECT c.entity_id, c.id AS cut_id, c.captured_us, m->>'trace' AS trace,
           max(m->>'value') FILTER (WHERE m->>'kind'='ORDER' AND m->>'field'='STATE') AS status,
           max(m->>'value') FILTER (WHERE m->>'kind'='ORDER' AND m->>'field'='REMOTE_ID') AS remote,
           bool_or(m->>'kind'='LOCAL' AND m->>'field'='REVIEW' AND m->>'compare'='OPEN') AS review
    FROM recon_cuts c CROSS JOIN LATERAL jsonb_array_elements(c.material->'Metrics') m
    WHERE m->>'Check'='RECON-02' AND m->>'kind' IN ('ORDER','LOCAL')
    GROUP BY c.entity_id,c.id,c.captured_us,m->>'trace'
), issues AS (
    -- UNKNOWN also occurs as a genuine venue id. The old SENDING snapshot
    -- cannot use this literal to prove a venue identity.
    SELECT entity_id,cut_id,trace,'AMBIGUOUS_PENDING_ID' AS issue FROM orders
    WHERE status='SENDING' AND remote='UNKNOWN'
    UNION ALL
    SELECT c.entity_id,c.cut_id,c.trace,'CHECK_FIX_CONFLICT' FROM orders c
    JOIN fx_dispatches d ON c.entity_id=d.entity_id AND c.trace='H'||d.order_id
    WHERE c.status IS NOT NULL AND NOT c.review AND EXISTS (
       SELECT FROM fx_trade_received f WHERE f.head_id=d.head_id AND f.order_id=d.order_id
          AND f.kind='8' AND f.outcome='CONFLICT'
          AND (extract(epoch FROM f.recorded_at)*1000000)::bigint<=c.captured_us
    )
)
SELECT i.cut_id,r.id AS run_id,i.issue,count(*) AS order_count FROM issues i
LEFT JOIN recon_runs r ON (r.entity_id,r.cut_id)=(i.entity_id,i.cut_id)
GROUP BY i.cut_id,r.id,i.issue ORDER BY i.cut_id,r.id,i.issue;
