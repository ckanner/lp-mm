-- +goose Up
-- A stock observation is scoped to one environment/batch/account. Frozen
-- funds are not available. Confirmed debits lower the spendable ceiling.
CREATE TABLE hedge_inventory (
    entity_id text NOT NULL,
    venue text NOT NULL,
    venue_account text NOT NULL,
    asset text NOT NULL,
    ledger_key text NOT NULL,
    revision bigint NOT NULL CHECK(revision>0),
    available numeric NOT NULL CHECK(valid_magnitude(available)),
    observed_us bigint NOT NULL CHECK(observed_us>0),
    expires_us bigint NOT NULL CHECK(expires_us>observed_us),
    changed_us bigint NOT NULL CHECK(changed_us>=observed_us),
    PRIMARY KEY (entity_id,venue,venue_account,asset),
    UNIQUE(venue,venue_account,asset),
    UNIQUE(entity_id,ledger_key,asset),
    FOREIGN KEY(entity_id,ledger_key,asset) REFERENCES ledger_accounts(entity_id,account_key,currency)
);

-- A risk target can be eligible while no actual routed order passes the
-- fee, protection, amount, grid or shared-inventory checks. Keep this reason.
CREATE TABLE hedge_blocks (
    action_id bigint PRIMARY KEY REFERENCES risk_actions,
    entity_id text NOT NULL,
    instrument text NOT NULL,
    trigger_ref text NOT NULL CHECK(trigger_ref<>''),
    reason text NOT NULL CHECK(reason='NO_EXECUTABLE_ROUTE'),
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY(entity_id,instrument) REFERENCES positions
);
CREATE TRIGGER hedge_block_immutable BEFORE UPDATE OR DELETE ON hedge_blocks
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TABLE hedge_plans (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    instrument text NOT NULL,
    trigger_ref text NOT NULL CHECK(trigger_ref<>''),
    position_revision bigint NOT NULL,
    risk_action_id bigint NOT NULL REFERENCES risk_actions,
    config_revision bigint NOT NULL CHECK(config_revision>0),
    route_revision bigint NOT NULL CHECK(route_revision>0),
    venue text NOT NULL,
    venue_account text NOT NULL,
    client_order_id text NOT NULL,
    side text NOT NULL CHECK(side IN ('BUY','SELL')),
    quantity numeric NOT NULL CHECK(valid_magnitude(quantity) AND quantity>0),
    limit_price numeric NOT NULL CHECK(valid_magnitude(limit_price) AND limit_price>0),
    fee_rate numeric NOT NULL CHECK(valid_magnitude(fee_rate) AND fee_rate<1),
    fee_cap numeric NOT NULL CHECK(valid_magnitude(fee_cap)),
    trading_account text NOT NULL,
    inventory_account text NOT NULL,
    expense_account text NOT NULL,
    mode text NOT NULL CHECK(mode IN ('NORMAL','EXPIRED','FORCED','STOP')),
    generation bigint NOT NULL CHECK(generation>0),
    sequence_no bigint NOT NULL CHECK(sequence_no>0),
    policy_revision bigint NOT NULL CHECK(policy_revision>0),
    planned_us bigint NOT NULL CHECK(planned_us>0),
    CHECK (trading_account<>inventory_account AND inventory_account<>expense_account AND trading_account<>expense_account),
    UNIQUE (entity_id,id),
    UNIQUE (entity_id,id,venue,venue_account),
    UNIQUE (entity_id,instrument,trigger_ref),
    UNIQUE (entity_id,venue,venue_account,client_order_id),
    FOREIGN KEY(entity_id,instrument,position_revision) REFERENCES risk_legs(entity_id,instrument,revision)
);
CREATE TRIGGER hedge_plan_immutable BEFORE UPDATE OR DELETE ON hedge_plans
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- Each amount binds an actual currency on the shared account. A purchase
-- holds limit × quantity plus fee. A sale holds base and a separate fee.
CREATE TABLE hedge_holds (
    entity_id text NOT NULL,
    plan_id bigint NOT NULL,
    venue text NOT NULL,
    venue_account text NOT NULL,
    asset text NOT NULL,
    stock_revision bigint NOT NULL CHECK(stock_revision>0),
    original numeric NOT NULL CHECK(valid_magnitude(original) AND original>0),
    held numeric NOT NULL CHECK(valid_magnitude(held)),
    spent numeric NOT NULL DEFAULT 0 CHECK(valid_magnitude(spent)),
    CHECK(held+spent<=original),
    PRIMARY KEY(entity_id,plan_id,asset),
    FOREIGN KEY(entity_id,plan_id,venue,venue_account) REFERENCES hedge_plans(entity_id,id,venue,venue_account),
    FOREIGN KEY(entity_id,venue,venue_account,asset) REFERENCES hedge_inventory
);
CREATE INDEX hedge_holds_open ON hedge_holds(entity_id,venue,venue_account,asset) WHERE held>0;
CREATE TRIGGER hedge_hold_identity BEFORE UPDATE OF entity_id,plan_id,venue,venue_account,asset,original,stock_revision
    OR DELETE ON hedge_holds FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- Only a locked, demonstrably unsent plan can be withdrawn. Submitted orders
-- retain the original G0 order and fill constraints. Legacy tests stay isolated.
CREATE TABLE hedge_withdrawals (
    entity_id text NOT NULL,
    plan_id bigint NOT NULL,
    reason text NOT NULL CHECK(reason<>''),
    actor text NOT NULL CHECK(actor<>''),
    withdrawn_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY(entity_id,plan_id),
    FOREIGN KEY(entity_id,plan_id) REFERENCES hedge_plans(entity_id,id)
);
CREATE TRIGGER hedge_withdrawal_immutable BEFORE UPDATE OR DELETE ON hedge_withdrawals
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
ALTER TABLE venue_orders ALTER COLUMN task_id DROP NOT NULL,
    ADD COLUMN plan_id bigint,
    ADD CONSTRAINT venue_order_source CHECK(num_nonnulls(task_id,plan_id)=1),
    ADD UNIQUE(entity_id,plan_id),
    ADD FOREIGN KEY(entity_id,plan_id) REFERENCES hedge_plans(entity_id,id);
CREATE TRIGGER venue_order_source_immutable BEFORE UPDATE OF plan_id ON venue_orders
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
DROP INDEX venue_orders_single_leg;
CREATE UNIQUE INDEX venue_orders_single_leg ON venue_orders (entity_id, split_part(pair, '/', 1))
    WHERE plan_id IS NULL AND state IN ('PENDING_SEND','SENDING','PARTIAL');

-- A plan counts before sending. Its order later replaces it in this view
-- instead of adding a second pending quantity.
CREATE VIEW pending_hedges AS
SELECT p.entity_id,p.instrument,p.side,p.id AS plan_id,p.quantity AS pending
FROM hedge_plans p
WHERE NOT EXISTS (SELECT FROM venue_orders o WHERE o.entity_id=p.entity_id AND o.plan_id=p.id)
 AND NOT EXISTS (SELECT FROM hedge_withdrawals w WHERE w.entity_id=p.entity_id AND w.plan_id=p.id)
UNION ALL
SELECT entity_id,pair,side,COALESCE(plan_id,0),in_flight FROM venue_orders WHERE in_flight>0;

-- +goose Down
-- +goose StatementBegin
DO $$
BEGIN
    LOCK TABLE hedge_blocks,hedge_inventory,hedge_plans,hedge_holds,hedge_withdrawals,venue_orders IN ACCESS EXCLUSIVE MODE;
    IF EXISTS(SELECT FROM hedge_blocks) OR EXISTS(SELECT FROM hedge_plans) OR EXISTS(SELECT FROM hedge_inventory) THEN
        RAISE EXCEPTION 'refusing to discard inventory or reservations' USING ERRCODE='LP007';
    END IF;
END;
$$;
-- +goose StatementEnd
DROP VIEW pending_hedges;
DROP TRIGGER venue_order_source_immutable ON venue_orders;
DROP INDEX venue_orders_single_leg;
ALTER TABLE venue_orders DROP COLUMN plan_id, ALTER COLUMN task_id SET NOT NULL;
CREATE UNIQUE INDEX venue_orders_single_leg ON venue_orders (entity_id, split_part(pair, '/', 1))
    WHERE state IN ('PENDING_SEND','SENDING','PARTIAL');
DROP TABLE hedge_blocks,hedge_holds,hedge_withdrawals,hedge_plans,hedge_inventory;
