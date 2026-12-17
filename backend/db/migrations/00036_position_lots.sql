-- +goose Up
-- Keep the existing row locks, references, due index and resume fence. Save
-- the whole-row consumer before changing its source inside this transaction.
LOCK TABLE positions,risk_legs,risk_events IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    PERFORM set_config('lpmm.resume_36',pg_get_viewdef('ops_resume_state'::regclass),true);
END $$;
-- +goose StatementEnd
ALTER TABLE positions RENAME TO position_heads;

CREATE TABLE position_lots (
    entity_id text NOT NULL,
    instrument text NOT NULL,
    revision bigint NOT NULL,
    event_id bigint NOT NULL CHECK (event_id>0),
    quantity numeric NOT NULL CHECK (quantity>0 AND valid_magnitude(quantity)),
    opened_us bigint NOT NULL CHECK (opened_us>0),
    due_us bigint NOT NULL CHECK (due_us BETWEEN opened_us AND 253402300799999999),
    PRIMARY KEY (entity_id,instrument,revision),
    UNIQUE (entity_id,instrument,event_id),
    FOREIGN KEY (entity_id,instrument,revision) REFERENCES risk_legs(entity_id,instrument,revision),
    FOREIGN KEY (entity_id,event_id,instrument) REFERENCES risk_legs(entity_id,event_id,instrument)
);
-- A late report ages from confirmation, with booking order breaking ties.
CREATE INDEX position_lots_fifo ON position_lots(entity_id,instrument,opened_us,revision);
CREATE INDEX position_lots_deferred ON position_lots(entity_id,instrument,due_us,revision)
    WHERE due_us<>opened_us;
CREATE INDEX position_lots_immediate ON position_lots(entity_id,instrument,opened_us,revision)
    WHERE due_us=opened_us;
REVOKE ALL ON position_lots FROM PUBLIC;

-- Non-lot columns remain automatically writable. Aggregate by booking order
-- only for explicit full reads, including the historical resume hash.
CREATE VIEW positions AS
 SELECT p.entity_id,p.instrument,p.revision,p.net,p.average,p.open_cost,p.realized,
    coalesce((SELECT jsonb_agg(jsonb_build_object(
        'ID',l.event_id,'Opened',l.opened_us,'Due',l.due_us,'Quantity',trim_scale(l.quantity)::text)
        ORDER BY l.revision)
      FROM position_lots l WHERE l.entity_id=p.entity_id AND l.instrument=p.instrument),'[]'::jsonb) AS lots,
    p.stopped,p.route_blocked,p.config_revision,p.control_id,p.excess_us,p.wake_us,p.reason
 FROM position_heads p;
-- +goose StatementBegin
DO $$
BEGIN
    EXECUTE 'CREATE OR REPLACE VIEW ops_resume_state AS ' || current_setting('lpmm.resume_36');
END $$;
-- +goose StatementEnd

-- Replay and future writes share the same rule. The caller holds the head
-- lock throughout projection, including the FIFO read and range deletion.
-- +goose StatementBegin
CREATE FUNCTION advance_position_lots(
    leg risk_legs, confirmed bigint, prior_net numeric,
    INOUT n bigint, INOUT total numeric
) LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
DECLARE
    closing numeric := 0;
    opening numeric := abs(leg.quantity);
    moved numeric;
    removed_count bigint;
    boundary record;
    lot position_lots%ROWTYPE;
    written position_lots%ROWTYPE;
BEGIN
    IF prior_net+leg.quantity<>leg.net OR total<>abs(prior_net)
       OR confirmed NOT BETWEEN 1 AND 253402300799999999
       OR greatest(leg.long_us,leg.short_us)>9223372036854775
       OR (leg.window_revision=0 AND (leg.long_us<>0 OR leg.short_us<>0)) THEN
        RAISE EXCEPTION 'invalid position movement' USING ERRCODE='LP005';
    END IF;
    IF sign(prior_net)*sign(leg.quantity)<0 THEN
        closing := least(opening,total);
        opening := opening-closing;
    END IF;
    -- Flattening or reversing consumes the entire previous side. Its known
    -- count and exact total let one keyed DELETE verify every removal,
    -- without one index descent and round trip through PL/pgSQL per lot.
    IF closing>0 AND closing=total THEN
        WITH removed AS (
            DELETE FROM position_lots WHERE entity_id=leg.entity_id AND instrument=leg.instrument
            RETURNING quantity
        )
        SELECT n-count(*),total-coalesce(sum(quantity),0) INTO n,total FROM removed;
        IF n<>0 OR total<>0 THEN
            RAISE EXCEPTION 'incomplete position close' USING ERRCODE='LP005';
        END IF;
        closing := 0;
    END IF;
    IF closing>0 THEN
        -- A small fill usually touches only the first lot. Keep it to a
        -- single indexed read and a point write, without a window query.
        SELECT * INTO STRICT lot FROM position_lots
         WHERE entity_id=leg.entity_id AND instrument=leg.instrument
         ORDER BY opened_us,revision LIMIT 1;
        IF closing=lot.quantity THEN
            DELETE FROM position_lots
             WHERE entity_id=leg.entity_id AND instrument=leg.instrument AND revision=lot.revision
             RETURNING * INTO STRICT written;
            IF written IS DISTINCT FROM lot THEN
                RAISE EXCEPTION 'incorrect position removal' USING ERRCODE='LP005';
            END IF;
            n := n-1;
            total := total-closing;
            closing := 0;
        ELSIF closing>lot.quantity THEN
            -- Stream the ordered prefix through its first survivor. Under
            -- the head lock one range DELETE consumes all preceding rows.
            -- At an exact boundary the first survivor stays untouched.
            SELECT * INTO STRICT boundary FROM (
                SELECT l AS survivor,opened_us,revision,
                       count(*) OVER fifo AS ordinal,sum(quantity) OVER fifo AS running
                  FROM position_lots l WHERE entity_id=leg.entity_id AND instrument=leg.instrument
                WINDOW fifo AS (ORDER BY opened_us,revision ROWS UNBOUNDED PRECEDING)
            ) ranked WHERE running>closing ORDER BY opened_us,revision LIMIT 1;
            lot := boundary.survivor;
            WITH removed AS (
                DELETE FROM position_lots
                 WHERE entity_id=leg.entity_id AND instrument=leg.instrument
                   AND (opened_us,revision)<(lot.opened_us,lot.revision)
                RETURNING quantity
            )
            SELECT count(*),coalesce(sum(quantity),0) INTO removed_count,moved FROM removed;
            IF removed_count<>boundary.ordinal-1 OR moved<>boundary.running-lot.quantity THEN
                RAISE EXCEPTION 'incomplete position prefix' USING ERRCODE='LP005';
            END IF;
            n := n-removed_count;
            total := total-moved;
            closing := closing-moved;
        END IF;
    END IF;
    IF closing>0 THEN
        lot.quantity := trim_scale(lot.quantity-closing);
        UPDATE position_lots SET quantity=lot.quantity
         WHERE entity_id=leg.entity_id AND instrument=leg.instrument AND revision=lot.revision
         RETURNING * INTO STRICT written;
        IF written IS DISTINCT FROM lot THEN
            RAISE EXCEPTION 'incorrect position close' USING ERRCODE='LP005';
        END IF;
        total := total-closing;
    END IF;
    IF opening>0 THEN
        lot := ROW(leg.entity_id,leg.instrument,leg.revision,leg.event_id,trim_scale(opening),
            confirmed,confirmed+CASE WHEN leg.net>0 THEN leg.long_us ELSE leg.short_us END);
        INSERT INTO position_lots SELECT lot.* RETURNING * INTO STRICT written;
        IF written IS DISTINCT FROM lot THEN
            RAISE EXCEPTION 'incorrect position open' USING ERRCODE='LP005';
        END IF;
        n := n+1;
        total := total+opening;
    END IF;
    total := trim_scale(total);
    IF total<>abs(leg.net) OR n<0 OR (n=0)<>(total=0) THEN
        RAISE EXCEPTION 'unbalanced position lots' USING ERRCODE='LP005';
    END IF;
END $$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION advance_position_lots(risk_legs,bigint,numeric,bigint,numeric) FROM PUBLIC;

-- During Up and Down the original JSON is available in position_heads.
-- Rebuild from the immutable legs and check each event, not just the sum.
-- +goose StatementBegin
CREATE FUNCTION replay_position_lots() RETURNS void
LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
DECLARE
    h record;
    step record;
    rev bigint;
    prior_net numeric;
    n bigint;
    total numeric;
BEGIN
    FOR h IN SELECT * FROM position_heads LOOP
        rev := 0;
        prior_net := 0;
        n := 0;
        total := 0;
        FOR step IN
            SELECT l AS leg,e.confirmed_us FROM risk_legs l
            JOIN risk_events e ON e.entity_id=l.entity_id AND e.id=l.event_id
            WHERE l.entity_id=h.entity_id AND l.instrument=h.instrument ORDER BY l.revision
        LOOP
            rev := rev+1;
            IF (step.leg).revision<>rev OR (rev=h.revision AND
                ((step.leg).average,(step.leg).open_cost,(step.leg).realized)
                IS DISTINCT FROM (h.average,h.open_cost,h.realized)) THEN
                RAISE EXCEPTION 'inconsistent position history' USING ERRCODE='LP005';
            END IF;
            SELECT * INTO STRICT n,total FROM advance_position_lots(step.leg,step.confirmed_us,prior_net,n,total);
            prior_net := (step.leg).net;
        END LOOP;
        IF rev<>h.revision OR prior_net<>h.net OR (rev=0 AND h.realized<>0)
           OR n<>jsonb_array_length(h.lots) OR h.lots::text IS DISTINCT FROM
              (SELECT p.lots::text FROM positions p WHERE p.entity_id=h.entity_id AND p.instrument=h.instrument) THEN
            RAISE EXCEPTION 'position lots disagree with risk history' USING ERRCODE='LP005';
        END IF;
    END LOOP;
END $$;
-- +goose StatementEnd

REVOKE EXECUTE ON FUNCTION replay_position_lots() FROM PUBLIC;
-- +goose StatementBegin
DO $$
BEGIN
    EXECUTE format('ALTER FUNCTION %I.advance_position_lots(%I.risk_legs,bigint,numeric,bigint,numeric)
        SET search_path TO pg_catalog,%I,pg_temp',current_schema(),current_schema(),current_schema());
    EXECUTE format('ALTER FUNCTION %I.replay_position_lots()
        SET search_path TO pg_catalog,%I,pg_temp',current_schema(),current_schema());
    PERFORM replay_position_lots();
END $$;
-- +goose StatementEnd

-- Reuse the original slot so Down restores SELECT * column order too.
ALTER TABLE position_heads
    DROP CONSTRAINT positions_check,
    DROP CONSTRAINT positions_lots_check,
    ALTER COLUMN lots DROP DEFAULT;
ALTER TABLE position_heads RENAME COLUMN lots TO lot_count;
ALTER TABLE position_heads ALTER COLUMN lot_count TYPE bigint USING jsonb_array_length(lot_count)::bigint;
ALTER TABLE position_heads
    ALTER COLUMN lot_count SET DEFAULT 0,
    ADD COLUMN lot_total numeric NOT NULL DEFAULT 0;
UPDATE position_heads SET lot_total=abs(net) WHERE net<>0;
ALTER TABLE position_heads ADD CONSTRAINT position_lots_balance CHECK (
    lot_total=abs(net) AND lot_count<=revision AND
    ((net=0 AND open_cost=0 AND average=0 AND lot_count=0 AND excess_us=0)
     OR (net<>0 AND open_cost>0 AND average>0 AND lot_count>0 AND revision>0))
);

-- Only the owner can change lots. Resolve relation names against the
-- migration schema ahead of pg_temp. A volatile trigger sees the leg from
-- the writer's data-modifying CTE before moving the locked position head.
-- +goose StatementBegin
CREATE FUNCTION project_position_lots() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path FROM CURRENT AS $$
DECLARE
    step record;
BEGIN
    IF TG_OP='INSERT' THEN
        IF NEW.revision<>0 OR NEW.realized<>0 THEN
            RAISE EXCEPTION 'nonempty initial position' USING ERRCODE='LP005';
        END IF;
        RETURN NEW;
    END IF;
    IF (NEW.entity_id,NEW.instrument,NEW.lot_count,NEW.lot_total)
       IS DISTINCT FROM (OLD.entity_id,OLD.instrument,OLD.lot_count,OLD.lot_total)
       OR NEW.revision<>OLD.revision+1 THEN
        RAISE EXCEPTION 'invalid position advance' USING ERRCODE='LP005';
    END IF;
    SELECT l AS leg,e.confirmed_us INTO STRICT step FROM risk_legs l
      JOIN risk_events e ON e.entity_id=l.entity_id AND e.id=l.event_id
     WHERE l.entity_id=NEW.entity_id AND l.instrument=NEW.instrument AND l.revision=NEW.revision
       AND (l.net,l.average,l.open_cost,l.realized)=(NEW.net,NEW.average,NEW.open_cost,NEW.realized);
    SELECT * INTO STRICT NEW.lot_count,NEW.lot_total
      FROM advance_position_lots(step.leg,step.confirmed_us,OLD.net,OLD.lot_count,OLD.lot_total);
    RETURN NEW;
END $$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION project_position_lots() FROM PUBLIC;
-- +goose StatementBegin
DO $$
BEGIN
    EXECUTE format('ALTER FUNCTION %I.project_position_lots() SET search_path TO pg_catalog,%I,pg_temp',
                   current_schema(),current_schema());
END $$;
-- +goose StatementEnd
CREATE TRIGGER position_lots_guard BEFORE INSERT OR UPDATE OF
    entity_id,instrument,revision,net,average,open_cost,realized,lot_count,lot_total ON position_heads
    FOR EACH ROW EXECUTE FUNCTION project_position_lots();

-- +goose Down
LOCK TABLE position_heads,position_lots,risk_legs,risk_events IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (
        SELECT FROM position_heads h CROSS JOIN LATERAL (
            SELECT count(*) AS n,coalesce(sum(l.quantity),0) AS total FROM position_lots l
             WHERE l.entity_id=h.entity_id AND l.instrument=h.instrument
        ) s WHERE h.lot_count<>s.n OR h.lot_total<>s.total
    ) OR EXISTS (
        SELECT FROM position_lots p JOIN risk_legs l USING(entity_id,instrument,revision)
        JOIN risk_events e ON e.entity_id=l.entity_id AND e.id=l.event_id
        WHERE p.event_id<>l.event_id OR p.quantity>abs(l.quantity) OR p.opened_us<>e.confirmed_us
           OR p.due_us<>e.confirmed_us+CASE WHEN l.net>0 THEN l.long_us ELSE l.short_us END
    ) THEN
        RAISE EXCEPTION 'refusing to restore inconsistent lots' USING ERRCODE='LP005';
    END IF;
END $$;
-- +goose StatementEnd
DROP TRIGGER position_lots_guard ON position_heads;
DROP FUNCTION project_position_lots();
ALTER TABLE position_heads
    DROP CONSTRAINT position_lots_balance,
    DROP COLUMN lot_total,
    ALTER COLUMN lot_count DROP DEFAULT;
ALTER TABLE position_heads RENAME COLUMN lot_count TO lots;
ALTER TABLE position_heads ALTER COLUMN lots TYPE jsonb USING '[]'::jsonb;
UPDATE position_heads h SET lots=p.lots FROM positions p
 WHERE h.entity_id=p.entity_id AND h.instrument=p.instrument AND h.net<>0;
-- The original rows are now captured in lots under the same exclusive lock.
-- Any mismatch rolls the whole Down transaction back, including this reset.
TRUNCATE position_lots;
SELECT replay_position_lots();
DROP FUNCTION replay_position_lots(),advance_position_lots(risk_legs,bigint,numeric,bigint,numeric);
ALTER TABLE position_heads
    ALTER COLUMN lots SET DEFAULT '[]',
    ADD CONSTRAINT positions_lots_check CHECK (jsonb_typeof(lots)='array'),
    ADD CONSTRAINT positions_check CHECK (
        (net=0 AND open_cost=0 AND average=0 AND lots='[]' AND excess_us=0)
        OR (net<>0 AND open_cost>0 AND average>0 AND jsonb_array_length(lots)>0 AND revision>0));
-- +goose StatementBegin
DO $$
DECLARE
    resume_sql text := pg_get_viewdef('ops_resume_state'::regclass);
BEGIN
    ALTER VIEW positions RENAME TO retired_positions;
    ALTER TABLE position_heads RENAME TO positions;
    EXECUTE 'CREATE OR REPLACE VIEW ops_resume_state AS ' || resume_sql;
END $$;
-- +goose StatementEnd
DROP VIEW retired_positions;
DROP TABLE position_lots;
