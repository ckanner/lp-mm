-- +goose Up
-- Where money arrives, where it may be sent and what the providers reported.
-- Bank details are sealed. A chain address is public, so it stays readable.
CREATE TABLE wallet_virtual_accounts (
    entity_id text NOT NULL,
    virtual_account_id text NOT NULL CHECK (virtual_account_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    wallet_account_id text NOT NULL,
    currency text NOT NULL CHECK (currency = 'USD'),
    provider text NOT NULL CHECK (provider ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    -- The provider's own number for this account.
    provider_reference text NOT NULL CHECK (provider_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    details_cipher bytea NOT NULL CHECK (octet_length(details_cipher) BETWEEN 29 AND 16384),
    details_key_version integer NOT NULL CHECK (details_key_version > 0),
    -- Keyed digest of account number and payment memo. Some providers share a
    -- number and tell customers apart by the memo.
    account_hmac bytea NOT NULL CHECK (octet_length(account_hmac) = 32),
    account_hmac_key_version integer NOT NULL CHECK (account_hmac_key_version > 0),
    account_last4 text NOT NULL CHECK (account_last4 ~ '^[0-9A-Z]{4}$'),
    status text NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE', 'CLOSED')),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    status_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, virtual_account_id),
    CONSTRAINT wallet_va_reference UNIQUE (provider, provider_reference),
    CONSTRAINT wallet_va_number UNIQUE (provider, account_hmac),
    FOREIGN KEY (entity_id, wallet_account_id) REFERENCES wallet_accounts (entity_id, wallet_account_id)
);
CREATE UNIQUE INDEX wallet_va_one_active ON wallet_virtual_accounts (entity_id, wallet_account_id, currency) WHERE status = 'ACTIVE';
CREATE TRIGGER wallet_virtual_accounts_clock BEFORE INSERT OR UPDATE ON wallet_virtual_accounts
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', '+status_at');
CREATE TRIGGER wallet_virtual_accounts_columns BEFORE UPDATE OR DELETE ON wallet_virtual_accounts
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('status', 'status_at');
CREATE TRIGGER wallet_virtual_accounts_state BEFORE INSERT OR UPDATE ON wallet_virtual_accounts
    FOR EACH ROW EXECUTE FUNCTION wallet_state('status', 'ACTIVE',
        'ACTIVE>CLOSED');

-- An address belongs to one account for good. A closed account keeps it, because
-- money can still arrive.
CREATE TABLE wallet_crypto_addresses (
    entity_id text NOT NULL,
    wallet_account_id text NOT NULL,
    network text NOT NULL CHECK (network IN ('ERC20', 'TRC20', 'SOL')),
    address text NOT NULL CHECK (address ~ '^[A-Za-z0-9]{26,64}$'),
    provider text NOT NULL CHECK (provider ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    provider_reference text NOT NULL CHECK (provider_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, wallet_account_id, network),
    FOREIGN KEY (entity_id, wallet_account_id) REFERENCES wallet_accounts (entity_id, wallet_account_id),
    -- SIM addresses come from the local simulator. No real chain accepts them.
    CONSTRAINT wallet_address_shape CHECK (
        (left(address, 3 + length(network)) = 'SIM' || network AND substr(address, 4 + length(network)) ~ '^[0-9a-f]{40}$') OR address ~ CASE network
        WHEN 'ERC20' THEN '^0x[0-9a-fA-F]{40}$' WHEN 'TRC20' THEN '^T[1-9A-HJ-NP-Za-km-z]{33}$'
        ELSE '^[1-9A-HJ-NP-Za-km-z]{32,44}$' END)
);

-- Letter case in an ERC20 address is only a checksum.
CREATE UNIQUE INDEX wallet_address_once ON wallet_crypto_addresses
    (network, (CASE WHEN network = 'ERC20' THEN lower(address) ELSE address END));
CREATE TRIGGER wallet_crypto_addresses_clock BEFORE INSERT ON wallet_crypto_addresses
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER wallet_crypto_addresses_facts BEFORE UPDATE OR DELETE ON wallet_crypto_addresses
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- A target cannot be edited. Deleting it keeps the row for past withdrawals.
-- Adding the same target again starts without the earlier verification.
CREATE TABLE wallet_beneficiaries (
    entity_id text NOT NULL,
    beneficiary_id text NOT NULL CHECK (beneficiary_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    wallet_account_id text NOT NULL,
    client_beneficiary_id text NOT NULL CHECK (client_beneficiary_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    -- Keyed digest of the whole request, to tell a repeat from a conflict.
    intent_hmac bytea NOT NULL CHECK (octet_length(intent_hmac) = 32),
    intent_hmac_key_version integer NOT NULL CHECK (intent_hmac_key_version > 0),
    currency text NOT NULL CHECK (currency IN ('USD', 'USDT')),
    rail text NOT NULL CHECK (rail IN ('USD_ABA', 'USD_SWIFT', 'ERC20', 'TRC20', 'SOL')),
    target_cipher bytea NOT NULL CHECK (octet_length(target_cipher) BETWEEN 29 AND 16384),
    target_key_version integer NOT NULL CHECK (target_key_version > 0),
    -- Keyed digest of rail and normalized destination.
    target_hmac bytea NOT NULL CHECK (octet_length(target_hmac) = 32),
    target_hmac_key_version integer NOT NULL CHECK (target_hmac_key_version > 0),
    -- Bank accounts show their last four characters only.
    display_target text NOT NULL CHECK (length(display_target) BETWEEN 1 AND 64 AND display_target !~ '[[:cntrl:]]'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    verified_at timestamptz,
    verified_by text CHECK (verified_by ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    deleted_at timestamptz,
    PRIMARY KEY (entity_id, beneficiary_id),
    CONSTRAINT wallet_beneficiary_request UNIQUE (entity_id, wallet_account_id, client_beneficiary_id),
    UNIQUE (entity_id, wallet_account_id, beneficiary_id, rail, currency),
    FOREIGN KEY (entity_id, wallet_account_id) REFERENCES wallet_accounts (entity_id, wallet_account_id),
    CONSTRAINT wallet_beneficiary_rail CHECK ((rail IN ('USD_ABA', 'USD_SWIFT')) = (currency = 'USD')),
    CONSTRAINT wallet_beneficiary_masked CHECK (currency <> 'USD' OR display_target !~ '[0-9]{5}'),
    CONSTRAINT wallet_beneficiary_reviewer CHECK ((verified_at IS NULL) = (verified_by IS NULL))
);
CREATE UNIQUE INDEX wallet_beneficiary_target ON wallet_beneficiaries (entity_id, wallet_account_id, target_hmac) WHERE deleted_at IS NULL;
CREATE TRIGGER wallet_beneficiaries_clock BEFORE INSERT OR UPDATE ON wallet_beneficiaries
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', 'verified_at', 'deleted_at');
CREATE TRIGGER wallet_beneficiaries_columns BEFORE UPDATE OR DELETE ON wallet_beneficiaries
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('verified_at', 'verified_by', 'deleted_at');
CREATE TRIGGER wallet_beneficiaries_once_added BEFORE INSERT ON wallet_beneficiaries
    FOR EACH ROW WHEN (num_nonnulls(NEW.verified_at, NEW.deleted_at) > 0) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_beneficiaries_once_deleted BEFORE UPDATE ON wallet_beneficiaries
    FOR EACH ROW WHEN (OLD.deleted_at IS NOT NULL AND (NEW.intent_hmac_key_version, NEW.target_hmac_key_version) = (OLD.intent_hmac_key_version, OLD.target_hmac_key_version)) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_beneficiaries_once_verified BEFORE UPDATE OF verified_at, verified_by ON wallet_beneficiaries
    FOR EACH ROW WHEN (OLD.verified_at IS NOT NULL) EXECUTE FUNCTION wallet_once();

-- The provider's message is stored before anybody acts on it. The digest is
-- keyed: a plain one would let a reader guess the account number inside.
CREATE TABLE channel_webhook_events (
    provider text NOT NULL CHECK (provider ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    -- A message without a readable number is stored under the number that its
    -- envelope claimed and the digest of its bytes.
    delivery_event_id text NOT NULL CHECK (delivery_event_id ~ '^(unreadable:[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}:[0-9a-f]{64}|[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127})$'),
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    kind text NOT NULL CHECK (kind IN ('DECISION', 'ACCOUNT', 'PAYOUT', 'TRANSFER', 'SCREENING', 'UNREADABLE')),
    content_hmac bytea NOT NULL CHECK (octet_length(content_hmac) = 32),
    content_hmac_key_version integer NOT NULL CHECK (content_hmac_key_version > 0),
    raw_cipher bytea NOT NULL CHECK (octet_length(raw_cipher) BETWEEN 29 AND 69632),
    raw_key_version integer NOT NULL CHECK (raw_key_version > 0),
    -- Parsed fields without account numbers or names. Every value is text, so
    -- an amount never passes through a floating point number.
    detail jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(detail) = 'object'),
    counterparty_cipher bytea CHECK (octet_length(counterparty_cipher) BETWEEN 29 AND 4096),
    counterparty_key_version integer CHECK (counterparty_key_version > 0),
    occurred_at timestamptz,
    received_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    state text NOT NULL DEFAULT 'RECEIVED' CHECK (state IN ('RECEIVED', 'PROCESSED')),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    last_error text NOT NULL DEFAULT '' CHECK (last_error ~ '^([A-Z][A-Z0-9_]{0,63})?$'),
    disposition text CHECK (disposition IN ('APPLIED', 'UNCHANGED', 'STALE', 'COST_ADJUSTED', 'COST_DIVERGENT', 'COMPLETED', 'DIVERGENT', 'UNREADABLE')),
    reference text CHECK (reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    processed_at timestamptz,
    PRIMARY KEY (provider, delivery_event_id),
    CONSTRAINT channel_event_text CHECK (NOT jsonb_path_exists(detail, '$.* ? (@.type() != "string")')),
    CONSTRAINT channel_event_transfer CHECK (kind <> 'TRANSFER' OR (detail ?& ARRAY[
        'env', 'provider_account', 'asset', 'network', 'external_tx_id', 'line_index', 'kind', 'status', 'amount']
        AND detail->>'line_index' ~ '^[0-9]{1,9}$' AND detail->>'amount' ~ '^[0-9]{1,38}([.][0-9]{1,18})?$')),
    CONSTRAINT channel_event_counterparty CHECK ((counterparty_cipher IS NULL) = (counterparty_key_version IS NULL)),
    CONSTRAINT channel_event_result CHECK (num_nonnulls(disposition, processed_at) = CASE state WHEN 'PROCESSED' THEN 2 ELSE 0 END)
);
CREATE INDEX channel_webhook_pending ON channel_webhook_events (attempts, received_at) WHERE state = 'RECEIVED';
CREATE TRIGGER channel_webhook_events_clock BEFORE INSERT OR UPDATE ON channel_webhook_events
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('received_at', 'processed_at');
CREATE TRIGGER channel_webhook_events_columns BEFORE UPDATE OR DELETE ON channel_webhook_events
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('state', 'attempts', 'last_error', 'disposition', 'reference', 'processed_at');
CREATE TRIGGER channel_webhook_events_once BEFORE UPDATE ON channel_webhook_events
    FOR EACH ROW WHEN ((OLD.state = 'PROCESSED' AND NEW.content_hmac_key_version = OLD.content_hmac_key_version) OR NEW.attempts < OLD.attempts) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER channel_webhook_events_state BEFORE INSERT OR UPDATE ON channel_webhook_events
    FOR EACH ROW EXECUTE FUNCTION wallet_state('state', 'RECEIVED',
        'RECEIVED>PROCESSED');

-- The same number with other content. The first message stays as it was.
CREATE TABLE channel_webhook_conflicts (
    conflict_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    provider text NOT NULL,
    delivery_event_id text NOT NULL,
    content_hmac bytea NOT NULL CHECK (octet_length(content_hmac) = 32),
    content_hmac_key_version integer NOT NULL CHECK (content_hmac_key_version > 0),
    raw_cipher bytea NOT NULL CHECK (octet_length(raw_cipher) BETWEEN 29 AND 69632),
    raw_key_version integer NOT NULL CHECK (raw_key_version > 0),
    received_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT channel_conflict_once UNIQUE (provider, delivery_event_id, content_hmac),
    FOREIGN KEY (provider, delivery_event_id) REFERENCES channel_webhook_events (provider, delivery_event_id)
);

-- +goose StatementBegin
CREATE FUNCTION channel_conflict_differs() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    -- With another key the same content would look different.
    IF EXISTS (
        SELECT FROM channel_webhook_events e WHERE e.provider = NEW.provider AND e.delivery_event_id = NEW.delivery_event_id
          AND (e.content_hmac = NEW.content_hmac OR e.content_hmac_key_version <> NEW.content_hmac_key_version)
    ) THEN
        RAISE EXCEPTION 'the same content is a repeat, not a conflict' USING ERRCODE = 'LP014';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER channel_webhook_conflicts_clock BEFORE INSERT ON channel_webhook_conflicts
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('received_at');
CREATE TRIGGER channel_webhook_conflicts_differs BEFORE INSERT ON channel_webhook_conflicts
    FOR EACH ROW EXECUTE FUNCTION channel_conflict_differs();
CREATE TRIGGER channel_webhook_conflicts_facts BEFORE UPDATE OR DELETE ON channel_webhook_conflicts
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- Names in these functions mean the tables here, never a temporary one of the
-- caller. Trigger functions are not for direct use.
-- +goose StatementBegin
DO $$
DECLARE
    f record;
BEGIN
    FOR f IN SELECT p.oid::regprocedure AS name, p.prorettype = 'trigger'::regtype AS fires FROM pg_proc p
        WHERE p.pronamespace = current_schema()::regnamespace AND p.proname ~ '^(wallet|kyc|channel|withdraw)_' AND p.proconfig IS NULL LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path = pg_catalog, %I, pg_temp', f.name, current_schema());
        IF f.fires THEN
            EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM PUBLIC', f.name);
        END IF;
    END LOOP;
END;
$$;
-- +goose StatementEnd

-- +goose Down
-- The older schema has no place for these facts.
LOCK TABLE wallet_virtual_accounts, wallet_crypto_addresses, wallet_beneficiaries,
    channel_webhook_events, channel_webhook_conflicts IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
DECLARE
    kept text;
    live boolean;
BEGIN
    FOREACH kept IN ARRAY ARRAY['wallet_virtual_accounts', 'wallet_crypto_addresses', 'wallet_beneficiaries',
        'channel_webhook_events', 'channel_webhook_conflicts'] LOOP
        EXECUTE format('SELECT EXISTS (SELECT FROM %I)', kept) INTO live;
        IF live THEN
            RAISE EXCEPTION 'refusing to drop live channel facts in %', kept USING ERRCODE = 'LP007';
        END IF;
    END LOOP;
END;
$$;
-- +goose StatementEnd
DROP TABLE channel_webhook_conflicts, channel_webhook_events, wallet_beneficiaries, wallet_crypto_addresses, wallet_virtual_accounts;
DROP FUNCTION channel_conflict_differs();
