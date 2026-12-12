-- +goose Up
-- A negative response to the sole submit may precede allocation of an
-- order ID. Its local digest is evidence, never an exchange identifier.
-- The original unnamed CHECK is located by its referenced column.
-- +goose StatementBegin
DO $$
DECLARE old_constraint name;
BEGIN
    SELECT c.conname INTO STRICT old_constraint FROM pg_constraint c
      JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=ANY(c.conkey)
      WHERE c.conrelid='venue_orders'::regclass AND c.contype='c' AND a.attname='external_id';
    EXECUTE format('ALTER TABLE venue_orders DROP CONSTRAINT %I',old_constraint);
END;
$$;
-- +goose StatementEnd
ALTER TABLE venue_orders ADD CONSTRAINT venue_remote_identifier CHECK (
    ((state IN ('PENDING_SEND','SENDING')) = (external_id IS NULL))
    OR (state='REJECTED' AND plan_id IS NOT NULL AND external_id IS NULL)
);
ALTER TABLE hedge_reports DROP CONSTRAINT hedge_reports_channel_check;
ALTER TABLE hedge_reports ADD CONSTRAINT hedge_reports_channel_check CHECK(
    channel IN ('PUSH','QUERY','MANUAL') OR (
        channel='DIRECT' AND outcome='APPLIED' AND reason IN ('INSUFFICIENT_FUNDS','MIN_NOTIONAL')
        AND actor='venue-sender' AND evidence_ref~'^declined-[0-9a-f]{64}$'
        AND evidence_ref<>'declined-'||repeat('0',64) AND remote_id='' AND booked=0 AND announced=0
        AND input_seq=0 AND trusted_seq=0 AND terminal='REJECTED' AND applied_state='REJECTED' AND NOT review
    ));
CREATE UNIQUE INDEX hedge_direct_single ON hedge_reports(entity_id,order_id) WHERE channel='DIRECT';
CREATE UNIQUE INDEX hedge_direct_unique_proof ON hedge_reports(entity_id,evidence_ref) WHERE channel='DIRECT';

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION require_hedge_booking() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.plan_id IS NOT NULL AND NEW.state<>'SENDING' AND (
       NOT EXISTS (SELECT FROM hedge_reports r WHERE r.order_id=NEW.id AND r.entity_id=NEW.entity_id
          AND r.outcome='APPLIED' AND r.applied_state=NEW.state AND r.booked=NEW.filled AND
          ((r.channel<>'DIRECT' AND r.remote_id=NEW.external_id)
           OR (r.channel='DIRECT' AND NEW.external_id IS NULL AND NEW.state='REJECTED' AND OLD.state='SENDING'
            AND NOT EXISTS(SELECT FROM hedge_reports earlier WHERE earlier.entity_id=NEW.entity_id
                          AND earlier.order_id=NEW.id AND earlier.id<r.id)
            AND NOT EXISTS(SELECT FROM hedge_probes q WHERE q.entity_id=NEW.entity_id AND q.order_id=NEW.id))))
       OR EXISTS (SELECT FROM venue_fills f WHERE f.entity_id=NEW.entity_id AND f.order_id=NEW.id
          AND NOT EXISTS (SELECT FROM hedge_fill_costs c WHERE c.entity_id=f.entity_id AND c.fill_id=f.id))
       OR (NEW.in_flight=0 AND EXISTS (SELECT FROM hedge_holds h WHERE h.entity_id=NEW.entity_id
              AND h.plan_id=NEW.plan_id AND h.held<>0))
    ) THEN
        RAISE EXCEPTION 'unverified managed execution' USING ERRCODE='LP022';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    LOCK TABLE venue_orders,hedge_reports IN ACCESS EXCLUSIVE MODE;
    IF EXISTS(SELECT FROM hedge_reports WHERE channel='DIRECT')
       OR EXISTS(SELECT FROM venue_orders WHERE state='REJECTED' AND external_id IS NULL) THEN
        RAISE EXCEPTION 'refusing to erase authenticated refusal evidence' USING ERRCODE='LP007';
    END IF;
END;
$$;
-- +goose StatementEnd
DROP INDEX hedge_direct_single,hedge_direct_unique_proof;
ALTER TABLE hedge_reports DROP CONSTRAINT hedge_reports_channel_check;
ALTER TABLE hedge_reports ADD CONSTRAINT hedge_reports_channel_check CHECK(channel IN ('PUSH','QUERY','MANUAL'));
ALTER TABLE venue_orders DROP CONSTRAINT venue_remote_identifier;
ALTER TABLE venue_orders ADD CHECK ((state IN ('PENDING_SEND','SENDING')) = (external_id IS NULL));
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION require_hedge_booking() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.plan_id IS NOT NULL AND NEW.state<>'SENDING' AND (
       NOT EXISTS (SELECT FROM hedge_reports r WHERE r.order_id=NEW.id AND r.entity_id=NEW.entity_id
          AND r.outcome='APPLIED' AND r.applied_state=NEW.state AND r.booked=NEW.filled AND r.remote_id=NEW.external_id)
       OR EXISTS (SELECT FROM venue_fills f WHERE f.entity_id=NEW.entity_id AND f.order_id=NEW.id
          AND NOT EXISTS (SELECT FROM hedge_fill_costs c WHERE c.entity_id=f.entity_id AND c.fill_id=f.id))
       OR (NEW.in_flight=0 AND EXISTS (SELECT FROM hedge_holds h WHERE h.entity_id=NEW.entity_id
              AND h.plan_id=NEW.plan_id AND h.held<>0))
    ) THEN
        RAISE EXCEPTION 'unverified managed execution' USING ERRCODE='LP022';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
