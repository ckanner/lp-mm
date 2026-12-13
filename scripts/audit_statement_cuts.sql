-- Read-only review of saved local reports. This can disprove a cursor
-- binding, never establish provider authenticity or prior transaction visibility.
WITH sources AS (
    SELECT r.id AS run_id, r.entity_id, r.cut_id, r.recorded_at, c.captured_us,
           ref, r.evidence->(ord::int-1) AS saved
    FROM recon_runs r
    JOIN recon_cuts c ON (c.entity_id,c.id)=(r.entity_id,r.cut_id)
    CROSS JOIN LATERAL jsonb_array_elements(r.result->'Cursors') WITH ORDINALITY a(ref,ord)
), issues AS (
    SELECT s.run_id, CASE
        WHEN t.id IS NULL THEN 'UNBOUND_SOURCE'
        WHEN t.cut_us<>s.captured_us OR pages.stale THEN 'SNAPSHOT_CUT_MISMATCH'
        WHEN s.saved-'Rows' IS DISTINCT FROM
             (s.ref||jsonb_build_object('Entity',s.entity_id,'CutUS',s.captured_us))
          OR pages.cells IS DISTINCT FROM
             (SELECT jsonb_agg(x ORDER BY x) FROM jsonb_array_elements(s.saved->'Rows') x)
          THEN 'SOURCE_CONTENT_MISMATCH'
        END AS issue
    FROM sources s
    LEFT JOIN statement_pages t ON t.entity_id=s.entity_id AND t.cut_id=s.cut_id
       AND t.venue=s.ref->>'Venue' AND t.venue_account=s.ref->>'Account'
       AND t.page_cursor=s.ref->>'Cursor' AND t.complete AND t.recorded_at<=s.recorded_at
    LEFT JOIN LATERAL (
        SELECT jsonb_agg(cell-'EffectiveUS' ORDER BY cell-'EffectiveUS') AS cells,
               bool_or(cell->>'Kind' IN ('BALANCE','BROKER')
                  AND cell->'EffectiveUS' IS DISTINCT FROM to_jsonb(s.captured_us)) AS stale
        FROM (
            SELECT DISTINCT ON (cell-'Value'-'EffectiveUS') cell
            FROM statement_pages p
            CROSS JOIN LATERAL jsonb_array_elements(p.items) cell
            WHERE p.entity_id=t.entity_id AND p.cut_id=t.cut_id AND p.venue=t.venue
              AND p.venue_account=t.venue_account AND p.seq<=t.seq
            ORDER BY cell-'Value'-'EffectiveUS', p.seq DESC
        ) surviving
    ) pages ON true
)
SELECT run_id,issue,count(*) AS affected_sources FROM issues
WHERE issue IS NOT NULL GROUP BY run_id,issue ORDER BY run_id,issue;
