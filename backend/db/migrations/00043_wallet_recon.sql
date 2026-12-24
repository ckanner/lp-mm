-- +goose Up
-- Results of the wallet's own reconciliation, the outside balances it compares
-- with, and the state of the channels. Nothing here computes a result. The
-- twelve institutional checks and their tables stay as they are.

-- One attempt at one check for one business day. A repeated check is the next
-- version, and the earlier ones stay.
CREATE TABLE wallet_recon_runs (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,63}$'),
    business_day date NOT NULL,
    check_code text NOT NULL CHECK (check_code ~ '^RECON-W[1-7]$'),
    version bigint NOT NULL CHECK (version > 0),
    -- The books and the outside are compared as of this moment.
    cut_at timestamptz NOT NULL,
    result text NOT NULL DEFAULT 'RUNNING' CHECK (result IN ('RUNNING', 'MATCHED', 'DIFFERENT', 'MISSING_EXTERNAL', 'NO_ITEMS', 'FAILED')),
    -- How many items had both sides, how many of them differ, and how many had
    -- no outside figure. The last is never counted as equal.
    compared integer CHECK (compared >= 0),
    differences integer CHECK (differences >= 0),
    missing integer CHECK (missing >= 0),
    -- One entry for each item that differs or has no outside figure.
    findings jsonb CHECK (jsonb_typeof(findings) = 'array'),
    failure text CHECK (btrim(failure) <> '' AND length(failure) <= 500),
    started_by text NOT NULL CHECK (started_by ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    started_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    finished_at timestamptz,
    PRIMARY KEY (entity_id, business_day, check_code, version),
    -- The counts decide the result, so an incomplete comparison cannot pass as a
    -- clean one, and neither can one that compared nothing.
    CONSTRAINT wallet_recon_result CHECK (CASE result
        WHEN 'RUNNING' THEN num_nonnulls(compared, differences, missing, findings) = 0
        WHEN 'FAILED' THEN num_nonnulls(compared, differences, missing, findings) = 0
        ELSE num_nulls(compared, differences, missing, findings) = 0 AND result = CASE
            WHEN missing > 0 THEN 'MISSING_EXTERNAL' WHEN differences > 0 THEN 'DIFFERENT' WHEN compared > 0 THEN 'MATCHED' ELSE 'NO_ITEMS' END END),
    CONSTRAINT wallet_recon_findings CHECK (differences <= compared AND jsonb_array_length(findings) = differences + missing),
    CONSTRAINT wallet_recon_failure CHECK ((failure IS NOT NULL) = (result = 'FAILED')),
    CONSTRAINT wallet_recon_ended CHECK ((finished_at IS NULL) = (result = 'RUNNING'))
);
CREATE UNIQUE INDEX wallet_recon_one_running ON wallet_recon_runs (entity_id, business_day, check_code) WHERE result = 'RUNNING';
CREATE TRIGGER wallet_recon_runs_clock BEFORE INSERT OR UPDATE ON wallet_recon_runs
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('started_at', 'finished_at');
CREATE TRIGGER wallet_recon_runs_columns BEFORE UPDATE OR DELETE ON wallet_recon_runs
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('result', 'compared', 'differences', 'missing', 'findings', 'failure', 'finished_at');
CREATE TRIGGER wallet_recon_runs_once_finished BEFORE UPDATE ON wallet_recon_runs
    FOR EACH ROW WHEN (OLD.result <> 'RUNNING') EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_recon_runs_state BEFORE INSERT ON wallet_recon_runs
    FOR EACH ROW EXECUTE FUNCTION wallet_state('result', 'RUNNING');
CREATE TRIGGER wallet_recon_runs_version BEFORE INSERT ON wallet_recon_runs
    FOR EACH ROW EXECUTE FUNCTION wallet_append_version('version', 'entity_id', 'business_day', 'check_code');

-- What a bank, a custodian or the hot wallet itself reported, at its own time.
-- Held money and money on its way out are part of the posted balance. NULL says
-- that the source does not report them, which is not the same as zero.
CREATE TABLE channel_balance_snapshots (
    snapshot_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,63}$'),
    source text NOT NULL CHECK (source IN ('BANK', 'CUSTODY', 'HOT_WALLET')),
    provider text NOT NULL CHECK (provider ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    provider_account text NOT NULL CHECK (provider_account ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    network text CHECK (network IN ('ERC20', 'TRC20', 'SOL')),
    currency text NOT NULL,
    -- An overdrawn account is a fact as well.
    posted numeric NOT NULL CONSTRAINT channel_balance_snapshots_posted_amount CHECK (valid_wallet_amount(currency, abs(posted)) AND (posted >= 0 OR source = 'BANK')),
    held numeric CONSTRAINT channel_balance_snapshots_held_amount CHECK (held IS NULL OR valid_wallet_amount(currency, held)),
    in_transit numeric CONSTRAINT channel_balance_snapshots_in_transit_amount CHECK (in_transit IS NULL OR valid_wallet_amount(currency, in_transit)),
    -- The statement, response or block that says so.
    source_reference text NOT NULL CHECK (source_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    observed_at timestamptz NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT channel_snapshot_once UNIQUE NULLS NOT DISTINCT (entity_id, source, provider, provider_account, network, currency, source_reference),
    -- Dollars at the bank, and every other balance on its network.
    CONSTRAINT channel_snapshot_place CHECK (CASE source WHEN 'BANK' THEN network IS NULL AND currency = 'USD'
        ELSE network IS NOT NULL AND currency IN ('USDT', CASE network WHEN 'ERC20' THEN 'ETH' WHEN 'TRC20' THEN 'TRX' ELSE 'SOL' END) END),
    CONSTRAINT channel_snapshot_time CHECK (observed_at < recorded_at + interval '5 minutes')
);
CREATE TRIGGER channel_balance_snapshots_clock BEFORE INSERT ON channel_balance_snapshots
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('recorded_at');
CREATE TRIGGER channel_balance_snapshots_facts BEFORE UPDATE OR DELETE ON channel_balance_snapshots
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- The last look at each channel. Whoever reads it compares checked_at with the
-- clock, because a check that stopped cannot report itself.
CREATE TABLE channel_health (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,63}$'),
    provider text NOT NULL CHECK (provider ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    channel text NOT NULL CHECK (channel IN ('BANK', 'CUSTODY', 'KYC', 'KYT')),
    status text NOT NULL CHECK (status IN ('ONLINE', 'DEGRADED', 'DISCONNECTED', 'UNKNOWN')),
    error_code text CHECK (error_code ~ '^[A-Z][A-Z0-9_]{0,63}$'),
    checked_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    last_success_at timestamptz,
    PRIMARY KEY (entity_id, provider, channel),
    CONSTRAINT channel_health_reason CHECK ((status = 'ONLINE') = (error_code IS NULL))
);
-- Only a check that found the channel online is a success, and nobody but the
-- database says when that was.
-- +goose StatementBegin
CREATE FUNCTION channel_health_mark() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.checked_at := clock_timestamp();
    NEW.last_success_at := CASE WHEN NEW.status = 'ONLINE' THEN NEW.checked_at WHEN TG_OP = 'UPDATE' THEN OLD.last_success_at END;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER channel_health_columns BEFORE UPDATE OR DELETE ON channel_health
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('status', 'error_code', 'checked_at', 'last_success_at');
CREATE TRIGGER channel_health_mark BEFORE INSERT OR UPDATE ON channel_health
    FOR EACH ROW EXECUTE FUNCTION channel_health_mark();

-- The version that counts for each day and check.
CREATE VIEW wallet_recon_current AS
 SELECT DISTINCT ON (entity_id, business_day, check_code) * FROM wallet_recon_runs
 ORDER BY entity_id, business_day, check_code, version DESC;

-- The newest figure of each outside account. Of two with the same time the one
-- that came later counts.
CREATE VIEW channel_balance_latest AS
 SELECT DISTINCT ON (entity_id, source, provider, provider_account, network, currency) * FROM channel_balance_snapshots
 ORDER BY entity_id, source, provider, provider_account, network, currency, observed_at DESC, snapshot_id DESC;

-- Money on a compliance hold that nobody has returned or released yet, whether it
-- came in as a deposit or came back from a payment, with the action under way.
CREATE VIEW wallet_held_funds AS
 SELECT h.*, a.action_id, a.kind AS action_kind, a.created_at AS action_at
 FROM (
    SELECT d.entity_id, 'DEPOSIT' AS origin, d.deposit_id AS origin_id, d.wallet_account_id, d.currency, d.held, d.returned, d.released, d.remaining, d.created_at AS since
    FROM wallet_deposits d WHERE d.status IN ('COMPLIANCE_HOLD', 'RETURNING')
    UNION ALL
    SELECT b.entity_id, 'BOUNCE', b.bounce_id, b.wallet_account_id, b.currency, b.amount, b.returned, b.released, b.remaining, b.created_at
    FROM wallet_payout_bounces b
 ) h LEFT JOIN wallet_hold_actions a ON a.entity_id = h.entity_id AND a.status = 'PENDING'
    AND CASE h.origin WHEN 'DEPOSIT' THEN a.deposit_id ELSE a.bounce_id END = h.origin_id
 WHERE h.remaining > 0;

-- +goose StatementBegin
DO $$
BEGIN
    EXECUTE format('ALTER FUNCTION channel_health_mark() SET search_path = pg_catalog, %I, pg_temp', current_schema());
    REVOKE EXECUTE ON FUNCTION channel_health_mark() FROM PUBLIC;
END;
$$;
-- +goose StatementEnd

-- +goose Down
-- The older schema has no place for these facts.
LOCK TABLE wallet_recon_runs, channel_balance_snapshots, channel_health IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
DECLARE
    kept text;
    live boolean;
BEGIN
    FOREACH kept IN ARRAY ARRAY['wallet_recon_runs', 'channel_balance_snapshots', 'channel_health'] LOOP
        EXECUTE format('SELECT EXISTS (SELECT FROM %I)', kept) INTO live;
        IF live THEN
            RAISE EXCEPTION 'refusing to drop live reconciliation facts in %', kept USING ERRCODE = 'LP007';
        END IF;
    END LOOP;
END;
$$;
-- +goose StatementEnd
DROP VIEW wallet_held_funds, channel_balance_latest, wallet_recon_current;
DROP TABLE wallet_recon_runs, channel_balance_snapshots, channel_health;
DROP FUNCTION channel_health_mark();
