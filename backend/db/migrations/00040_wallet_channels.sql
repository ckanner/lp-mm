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

-- An application is not closed while the bank still holds an account for it.
-- +goose StatementBegin
CREATE FUNCTION kyc_bank_closed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT FROM wallet_accounts w JOIN wallet_virtual_accounts v USING (entity_id, wallet_account_id)
        WHERE w.entity_id = NEW.entity_id AND w.uid = NEW.uid AND v.status = 'ACTIVE') THEN
        RAISE EXCEPTION 'the bank account is still open' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER kyc_applications_bank_closed BEFORE UPDATE OF status ON kyc_applications
    FOR EACH ROW WHEN (NEW.status = 'CLOSED' AND NEW.purpose = 'OPENING') EXECUTE FUNCTION kyc_bank_closed();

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
    -- What it is about, for the people who look into a suspended event.
    subject text NOT NULL CHECK (length(subject) BETWEEN 1 AND 512 AND subject !~ '[[:cntrl:]]'),
    content_hmac bytea NOT NULL CHECK (octet_length(content_hmac) = 32),
    content_hmac_key_version integer NOT NULL CHECK (content_hmac_key_version > 0),
    raw_cipher bytea NOT NULL CHECK (octet_length(raw_cipher) BETWEEN 29 AND 69632),
    raw_key_version integer NOT NULL CHECK (raw_key_version > 0),
    -- Parsed fields without account numbers or names. Every value is text, so
    -- an amount never passes through a floating point number.
    detail jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(detail) = 'object'),
    -- The observation as it was read from the message, with every value that is
    -- compared later. A message holds up to 64 KiB, which JSON may lengthen.
    evidence_cipher bytea NOT NULL CHECK (octet_length(evidence_cipher) BETWEEN 29 AND 1048576),
    evidence_key_version integer NOT NULL CHECK (evidence_key_version > 0),
    counterparty_cipher bytea CHECK (octet_length(counterparty_cipher) BETWEEN 29 AND 69632),
    counterparty_key_version integer CHECK (counterparty_key_version > 0),
    occurred_at timestamptz,
    received_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    state text NOT NULL DEFAULT 'RECEIVED' CHECK (state IN ('RECEIVED', 'PROCESSED', 'SUSPENDED')),
    -- An attempt is counted before it starts. A lease marks the one under way.
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    lease_until timestamptz,
    due_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    -- Since the event arrived or was released, not counting a missing key.
    failures integer NOT NULL DEFAULT 0 CHECK (failures >= 0),
    last_error text NOT NULL DEFAULT '' CHECK (last_error ~ '^([A-Z][A-Z0-9_]{0,63})?$'),
    -- Failed too often. Nothing is decided, and a person has to release it.
    suspended_at timestamptz,
    released_by text CHECK (released_by ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    release_reference text CHECK (release_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    released_at timestamptz,
    disposition text CHECK (disposition IN ('TRIGGERED', 'UNKNOWN_REFERENCE', 'OVERLOADED', 'ENDED', 'UNREADABLE')),
    reference text CHECK (reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    -- The rest of the first result, or a repeat could not return the same.
    unverified boolean,
    cost_conflict text CHECK (length(cost_conflict) BETWEEN 1 AND 1024 AND cost_conflict !~ '[[:cntrl:]]'),
    processed_at timestamptz,
    PRIMARY KEY (provider, delivery_event_id),
    CONSTRAINT channel_event_text CHECK (NOT jsonb_path_exists(detail, '$.* ? (@.type() != "string")')),
    CONSTRAINT channel_event_transfer CHECK (kind <> 'TRANSFER' OR (detail ?& ARRAY[
        'env', 'provider_account', 'asset', 'network', 'external_tx_id', 'line_index', 'kind', 'status', 'amount']
        AND detail->>'line_index' ~ '^[0-9]{1,9}$' AND detail->>'amount' ~ '^[0-9]{1,38}([.][0-9]{1,18})?$')),
    CONSTRAINT channel_event_counterparty CHECK ((counterparty_cipher IS NULL) = (counterparty_key_version IS NULL)),
    CONSTRAINT channel_event_result CHECK (num_nonnulls(disposition, unverified, processed_at) = CASE state WHEN 'PROCESSED' THEN 3 ELSE 0 END
        AND (state = 'PROCESSED' OR num_nonnulls(reference, cost_conflict) = 0)),
    CONSTRAINT channel_event_suspended CHECK ((state = 'SUSPENDED') = (suspended_at IS NOT NULL) AND (state = 'RECEIVED' OR lease_until IS NULL)),
    CONSTRAINT channel_event_lease CHECK (due_at >= lease_until),
    CONSTRAINT channel_event_released CHECK (num_nonnulls(released_by, release_reference, released_at) IN (0, 3))
);
CREATE INDEX channel_webhook_pending ON channel_webhook_events (entity_id, attempts, received_at) WHERE state = 'RECEIVED';
-- A monitor counts what is left, and almost everything is processed.
CREATE INDEX channel_webhook_backlog ON channel_webhook_events (entity_id, received_at) WHERE state <> 'PROCESSED';
CREATE TRIGGER channel_webhook_events_clock BEFORE INSERT OR UPDATE ON channel_webhook_events
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('received_at', 'processed_at', 'suspended_at', 'released_at');
CREATE TRIGGER channel_webhook_events_columns BEFORE UPDATE OR DELETE ON channel_webhook_events
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('state', 'attempts', 'lease_until', 'due_at', 'failures', 'last_error',
        'suspended_at', 'released_by', 'release_reference', 'released_at', 'disposition', 'reference', 'unverified', 'cost_conflict', 'processed_at');
CREATE TRIGGER channel_webhook_events_once BEFORE UPDATE ON channel_webhook_events
    FOR EACH ROW WHEN ((OLD.state = 'PROCESSED' AND NEW.content_hmac_key_version = OLD.content_hmac_key_version) OR NEW.attempts < OLD.attempts) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER channel_webhook_events_state BEFORE INSERT OR UPDATE ON channel_webhook_events
    FOR EACH ROW EXECUTE FUNCTION wallet_state('state', 'RECEIVED',
        'RECEIVED>PROCESSED', 'RECEIVED>SUSPENDED', 'SUSPENDED>RECEIVED');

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

-- What a provider has to be asked about. A message only makes the question due,
-- and the platform also asks by itself. Whoever forges messages gets no further.
CREATE TABLE channel_lookups (
    lookup_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    provider text NOT NULL CHECK (provider ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    environment text NOT NULL CHECK (environment ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    kind text NOT NULL CHECK (kind IN ('DECISION', 'ACCOUNT', 'PAYOUT', 'TRANSFER', 'SCREENING')),
    -- The number of a request, a payout or an account, or the key of a transfer.
    reference text NOT NULL CHECK (reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    -- There is a record of ours behind it. Those are asked about first, and only
    -- the others are limited in number.
    recorded boolean NOT NULL,
    due_at timestamptz NOT NULL,
    -- How many messages have asked for it, and how many of them the last question
    -- knew of. One that arrives in between is asked about again.
    triggers integer NOT NULL CHECK (triggers >= 0),
    claimed_triggers integer CHECK (claimed_triggers >= 0),
    -- Who is asking. The attempt tells two questions of one process apart.
    claimed_by text CHECK (claimed_by ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    claimed_until timestamptz,
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    -- When it was asked last. The next one keeps its distance, however many
    -- messages arrive.
    asked_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    ended_at timestamptz,
    -- CLOSED means that nobody needs the answer any more.
    result text CHECK (result IN ('FINAL', 'NOT_FOUND', 'MISMATCH', 'DIVERGENT', 'EXHAUSTED', 'CLOSED')),
    CONSTRAINT channel_lookup_heard CHECK (claimed_triggers <= triggers),
    CONSTRAINT channel_lookup_asked CHECK ((attempts = 0) = (asked_at IS NULL)),
    CONSTRAINT channel_lookup_claim CHECK (num_nonnulls(claimed_by, claimed_until) = CASE WHEN claimed_by IS NULL THEN 0 ELSE 2 END
        AND (claimed_by IS NULL OR claimed_triggers IS NOT NULL)),
    CONSTRAINT channel_lookup_end CHECK ((ended_at IS NULL) = (result IS NULL)
        AND (ended_at IS NULL OR claimed_by IS NULL AND claimed_triggers IS NOT DISTINCT FROM triggers))
);
CREATE UNIQUE INDEX channel_lookup_open ON channel_lookups (entity_id, provider, environment, kind, reference) WHERE ended_at IS NULL;
CREATE INDEX channel_lookup_due ON channel_lookups (entity_id, provider, environment, kind, recorded DESC, due_at) WHERE ended_at IS NULL;
CREATE INDEX channel_lookup_last ON channel_lookups (entity_id, provider, environment, kind, reference, asked_at);

-- +goose StatementBegin
CREATE FUNCTION channel_lookup_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.ended_at IS NOT NULL OR NEW.triggers < OLD.triggers OR OLD.recorded AND NOT NEW.recorded THEN
        RAISE EXCEPTION 'a question cannot be taken back' USING ERRCODE = 'LP013';
    END IF;
    IF NEW.attempts <> OLD.attempts THEN
        IF NEW.attempts <> OLD.attempts + 1 OR NEW.claimed_by IS NULL OR NEW.claimed_triggers <> NEW.triggers OR OLD.claimed_until > clock_timestamp() THEN
            RAISE EXCEPTION 'somebody else is asking' USING ERRCODE = 'LP013';
        END IF;
        NEW.asked_at := clock_timestamp();
    ELSIF NEW.claimed_by IS NOT NULL AND (NEW.claimed_by, NEW.claimed_triggers) IS DISTINCT FROM (OLD.claimed_by, OLD.claimed_triggers) THEN
        RAISE EXCEPTION 'every question is an attempt' USING ERRCODE = 'LP013';
    END IF;
    IF NEW.result <> 'CLOSED' AND OLD.claimed_by IS NULL THEN
        RAISE EXCEPTION 'nobody has asked' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER channel_lookups_guard BEFORE UPDATE ON channel_lookups
    FOR EACH ROW EXECUTE FUNCTION channel_lookup_guard();
CREATE TRIGGER channel_lookups_clock BEFORE INSERT OR UPDATE ON channel_lookups
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', 'ended_at');
CREATE TRIGGER channel_lookups_columns BEFORE UPDATE OR DELETE ON channel_lookups
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('recorded', 'due_at', 'triggers', 'claimed_triggers', 'claimed_by', 'claimed_until', 'attempts', 'ended_at', 'result');

-- The latest accepted knowledge about one payment, transfer, screening, account
-- or application at one provider, whichever way it was reported. A row starts
-- empty, because only a row that exists can be locked by the first two reports.
CREATE TABLE channel_facts (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    -- Kind, provider and the provider's number, or our own for a payment.
    subject text NOT NULL CHECK (length(subject) BETWEEN 1 AND 512 AND subject !~ '[[:cntrl:]]'),
    stage text NOT NULL DEFAULT 'NONE' CHECK (stage IN ('NONE', 'PLANNED', 'OPEN', 'FINAL')),
    outcome text NOT NULL DEFAULT '' CHECK (outcome ~ '^([A-Z][A-Z0-9_]{0,63})?$'),
    -- What has been paid. It only grows.
    progress numeric NOT NULL DEFAULT 0 CHECK (valid_magnitude(progress)),
    -- The seals contain the receiver that we have asked for ourselves.
    registered boolean NOT NULL DEFAULT false,
    -- The receiver behind this state has not been compared with that one.
    unverified boolean NOT NULL DEFAULT false,
    observed_at timestamptz,
    -- What the channel charges in total. Without an asset nothing was reported,
    -- which is not the same as zero. It may come from another report than the state.
    cost_asset text CHECK (cost_asset IN ('USD', 'USDT', 'ETH', 'TRX', 'SOL')),
    cost_amount numeric CHECK (valid_magnitude(cost_amount)),
    cost_at timestamptz,
    cost_stage text CHECK (cost_stage IN ('PLANNED', 'OPEN', 'FINAL')),
    cost_progress numeric CHECK (valid_magnitude(cost_progress)),
    -- Contradicting costs that a person has been told about, oldest first.
    cost_conflicts text[] NOT NULL DEFAULT '{}' CHECK (array_position(cost_conflicts, NULL) IS NULL),
    -- A message is no source, whatever it is about. It only makes the platform
    -- ask, see channel_lookups. The number is that of the message behind a question.
    source_channel text CHECK (source_channel IN ('REQUEST', 'RESPONSE', 'QUERY', 'STATEMENT')),
    source_reference text CHECK (source_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    changed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, subject),
    CONSTRAINT channel_fact_empty CHECK ((stage = 'NONE') = (source_channel IS NULL)
        AND (stage <> 'NONE' OR outcome = '' AND progress = 0 AND NOT registered AND NOT unverified AND num_nonnulls(observed_at, cost_asset) = 0)),
    CONSTRAINT channel_fact_source CHECK (source_channel IS NOT NULL OR source_reference IS NULL),
    CONSTRAINT channel_fact_cost CHECK (num_nonnulls(cost_asset, cost_amount, cost_stage, cost_progress) = CASE WHEN cost_asset IS NULL THEN 0 ELSE 4 END
        AND (cost_asset IS NOT NULL OR cost_at IS NULL))
);

-- The provider's own answer to our question decides, and nothing that somebody
-- says about it. The fact is written in the same transaction.
-- +goose StatementBegin
CREATE FUNCTION kyc_answered() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM FROM wallet_provisioning_steps s JOIN channel_facts f ON f.entity_id = s.entity_id AND f.subject = format('kyc:%s:%s:%s', s.provider, s.application_id, s.version)
    WHERE s.entity_id = NEW.entity_id AND s.application_id = NEW.application_id AND s.version = NEW.version AND s.step = 'KYC_SUBMIT'
        AND f.stage = 'FINAL' AND f.source_channel = 'QUERY'
        AND f.outcome = CASE WHEN NEW.status = 'APPROVED_KYC_VENDOR' THEN 'APPROVED' WHEN NEW.refusal_final THEN 'REJECTED_FINAL' ELSE 'REJECTED' END;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'the provider has not answered this' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER kyc_applications_answered BEFORE UPDATE OF status ON kyc_applications
    FOR EACH ROW WHEN (OLD.status = 'PENDING_KYC_VENDOR' AND NEW.status IN ('APPROVED_KYC_VENDOR', 'REJECTED_KYC_VENDOR')) EXECUTE FUNCTION kyc_answered();

-- Keyed digests of what can never change about a subject, by name. The key is
-- used for nothing else. A seal is replaced only by one under a registered key.
CREATE TABLE channel_fact_seals (
    entity_id text NOT NULL,
    subject text NOT NULL,
    name text NOT NULL CHECK (name ~ '^[a-z][a-z_]{0,63}$'),
    seal_hmac bytea NOT NULL CHECK (octet_length(seal_hmac) = 32),
    seal_hmac_key_version integer NOT NULL CHECK (seal_hmac_key_version > 0),
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, subject, name),
    FOREIGN KEY (entity_id, subject) REFERENCES channel_facts (entity_id, subject)
);

-- +goose StatementBegin
CREATE FUNCTION channel_fact_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.progress < OLD.progress OR OLD.registered AND NOT NEW.registered
       OR OLD.stage = 'FINAL' AND (NEW.outcome, NEW.progress) <> (OLD.outcome, OLD.progress)
       OR NEW.cost_conflicts[:cardinality(OLD.cost_conflicts)] <> OLD.cost_conflicts THEN
        RAISE EXCEPTION 'a known fact cannot be taken back' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER channel_facts_clock BEFORE INSERT OR UPDATE ON channel_facts
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', '+changed_at');
CREATE TRIGGER channel_facts_columns BEFORE UPDATE OR DELETE ON channel_facts
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('stage', 'outcome', 'progress', 'registered', 'unverified', 'observed_at',
        'cost_asset', 'cost_amount', 'cost_at', 'cost_stage', 'cost_progress', 'cost_conflicts', 'source_channel', 'source_reference', 'changed_at');
CREATE TRIGGER channel_facts_known BEFORE UPDATE ON channel_facts
    FOR EACH ROW EXECUTE FUNCTION channel_fact_guard();
CREATE TRIGGER channel_facts_state BEFORE INSERT OR UPDATE ON channel_facts
    FOR EACH ROW EXECUTE FUNCTION wallet_state('stage', 'NONE',
        'NONE>PLANNED', 'NONE>OPEN', 'NONE>FINAL', 'PLANNED>OPEN', 'PLANNED>FINAL', 'OPEN>FINAL');
CREATE TRIGGER channel_fact_seals_clock BEFORE INSERT ON channel_fact_seals
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('recorded_at');
CREATE TRIGGER channel_fact_seals_columns BEFORE UPDATE OR DELETE ON channel_fact_seals
    -- No column is called ''. Nothing but the key of a seal may change.
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('');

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
    channel_webhook_events, channel_webhook_conflicts, channel_lookups, channel_facts, channel_fact_seals IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
DECLARE
    kept text;
    live boolean;
BEGIN
    FOREACH kept IN ARRAY ARRAY['wallet_virtual_accounts', 'wallet_crypto_addresses', 'wallet_beneficiaries',
        'channel_webhook_events', 'channel_webhook_conflicts', 'channel_lookups', 'channel_facts', 'channel_fact_seals'] LOOP
        EXECUTE format('SELECT EXISTS (SELECT FROM %I)', kept) INTO live;
        IF live THEN
            RAISE EXCEPTION 'refusing to drop live channel facts in %', kept USING ERRCODE = 'LP007';
        END IF;
    END LOOP;
END;
$$;
-- +goose StatementEnd
DROP TRIGGER kyc_applications_answered ON kyc_applications;
DROP TRIGGER kyc_applications_bank_closed ON kyc_applications;
DROP TABLE channel_fact_seals, channel_facts, channel_lookups, channel_webhook_conflicts, channel_webhook_events, wallet_beneficiaries, wallet_crypto_addresses, wallet_virtual_accounts;
DROP FUNCTION channel_conflict_differs(), channel_lookup_guard(), channel_fact_guard(), kyc_answered(), kyc_bank_closed();
