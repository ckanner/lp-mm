-- +goose Up
-- Existing contracts were explicitly quoted and reserved in quote units.
-- New plans must name the approved charging basis even for a zero rate.
ALTER TABLE hedge_plans ADD COLUMN fee_basis text NOT NULL DEFAULT 'QUOTE'
    CHECK(fee_basis IN ('QUOTE','RECEIVED'));
ALTER TABLE hedge_plans ALTER COLUMN fee_basis DROP DEFAULT;

-- A buy can now pay commission from the received base. The order, fill and
-- TRADING leg remain gross. Net position falls by the base fee, and the
-- opposite gross TRADING balance excludes that same expense. Apply once in
-- the original capture statement. Already persisted cuts are immutable.
-- +goose StatementBegin
CREATE FUNCTION recon_spot_net(org text, cut jsonb) RETURNS jsonb LANGUAGE sql STABLE AS $$
WITH withheld AS (
 SELECT f.pair,sum(c.fee) AS fee
 FROM hedge_fill_costs c
 JOIN venue_fills f ON (f.entity_id,f.id)=(c.entity_id,c.fill_id)
 JOIN venue_orders o ON (o.entity_id,o.id)=(f.entity_id,f.order_id)
 WHERE c.entity_id=org AND o.side='BUY' AND c.asset=split_part(f.pair,'/',1) AND c.fee>0
 GROUP BY f.pair
)
SELECT CASE WHEN EXISTS (SELECT FROM withheld) THEN
 jsonb_set(cut,'{Metrics}',(
    SELECT jsonb_agg(CASE WHEN w.fee IS NOT NULL AND
           (m->>'Check',m->>'field') IN (('RECON-01','NET'),('RECON-05','TRADING'))
      THEN jsonb_set(m,'{value}',to_jsonb(trim_scale((m->>'value')::numeric-w.fee)::text))
      ELSE m END ORDER BY seq)
    FROM jsonb_array_elements(cut->'Metrics') WITH ORDINALITY AS metrics(m,seq)
    LEFT JOIN withheld w ON w.pair=m->>'asset'
 ))
 ELSE cut END
$$;
-- +goose StatementEnd

-- A contradictory fill is a venue-account issue. Another instrument using
-- this same account must not borrow possibly overstated inventory.
-- Start from exceptions only. Looking up the last report of every closed
-- order would make the pre-write guard scale with the whole trading history.
CREATE INDEX hedge_reports_review ON hedge_reports(entity_id,order_id,id) WHERE review;
CREATE VIEW hedge_review_accounts AS
 SELECT DISTINCT o.entity_id,o.venue,o.venue_account FROM hedge_reports r
 JOIN venue_orders o ON (o.entity_id,o.id)=(r.entity_id,r.order_id)
 WHERE r.review AND o.plan_id IS NOT NULL
   AND NOT EXISTS(SELECT FROM hedge_reports n
                  WHERE n.entity_id=r.entity_id AND n.order_id=r.order_id AND n.id>r.id);

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    LOCK TABLE hedge_plans,hedge_reports IN ACCESS EXCLUSIVE MODE;
    IF EXISTS(SELECT FROM hedge_plans WHERE fee_basis<>'QUOTE') OR EXISTS(SELECT FROM hedge_review_accounts) THEN
        RAISE EXCEPTION 'refusing to erase fee basis or account restrictions' USING ERRCODE='LP007';
    END IF;
END;
$$;
-- +goose StatementEnd
DROP VIEW hedge_review_accounts;
DROP FUNCTION recon_spot_net(text,jsonb);
DROP INDEX hedge_reports_review;
ALTER TABLE hedge_plans DROP COLUMN fee_basis;
