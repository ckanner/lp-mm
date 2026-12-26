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

-- Every number that somebody of ours gives a request about the channels, whatever it
-- was for. It never means anything else again, also after a proposal was sent back.
CREATE TABLE channel_requests (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    request text NOT NULL CHECK (request ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    used_for text NOT NULL CHECK (used_for ~ '^[a-z_]+[.][a-z_]+$'),
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, request)
);
CREATE TRIGGER channel_requests_clock BEFORE INSERT ON channel_requests
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('recorded_at');
CREATE TRIGGER channel_requests_facts BEFORE UPDATE OR DELETE ON channel_requests
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- Arguments: the columns with the numbers of requests.
-- +goose StatementBegin
CREATE FUNCTION channel_request() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO channel_requests (entity_id, request, used_for)
    SELECT NEW.entity_id, to_jsonb(NEW) ->> k, TG_TABLE_NAME || '.' || k FROM unnest(TG_ARGV::text[]) k
    WHERE to_jsonb(NEW) ->> k <> coalesce(to_jsonb(OLD) ->> k, '');
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

-- What two people register: an account with a provider, a place of our own, or when a
-- deposit is final. The first one writes it down and a second one approves exactly
-- that, each in a request of his own. The row itself is written with the approval.
CREATE TABLE channel_registrations (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    request text NOT NULL CHECK (request ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    kind text NOT NULL CHECK (kind IN ('channel_accounts', 'channel_own_receivers', 'wallet_deposit_policies')),
    -- The columns of that row, without those that follow from the registration.
    content jsonb NOT NULL CHECK (jsonb_typeof(content) = 'object'),
    status text NOT NULL DEFAULT 'PROPOSED' CHECK (status IN ('PROPOSED', 'APPROVED', 'RETURNED')),
    requested_by text NOT NULL CHECK (requested_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    requested_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    decided_by text CHECK (decided_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    decision_request text CHECK (decision_request ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    decided_at timestamptz,
    return_reason text CHECK (btrim(return_reason) <> '' AND length(return_reason) <= 500),
    PRIMARY KEY (entity_id, request),
    CONSTRAINT channel_registration_decision CHECK (num_nonnulls(decided_by, decision_request, decided_at) = CASE status WHEN 'PROPOSED' THEN 0 ELSE 3 END
        AND (return_reason IS NOT NULL) = (status = 'RETURNED')),
    CONSTRAINT channel_registration_two_people CHECK (status <> 'APPROVED' OR requested_by <> decided_by)
);
CREATE TRIGGER channel_registrations_clock BEFORE INSERT OR UPDATE ON channel_registrations
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('requested_at', 'decided_at');
CREATE TRIGGER channel_registrations_columns BEFORE UPDATE OR DELETE ON channel_registrations
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('status', 'decided_by', 'decision_request', 'decided_at', 'return_reason');
CREATE TRIGGER channel_registrations_once BEFORE UPDATE ON channel_registrations
    FOR EACH ROW WHEN (OLD.status <> 'PROPOSED') EXECUTE FUNCTION wallet_once();
CREATE TRIGGER channel_registrations_state BEFORE INSERT OR UPDATE ON channel_registrations
    FOR EACH ROW EXECUTE FUNCTION wallet_state('status', 'PROPOSED', 'PROPOSED>APPROVED', 'PROPOSED>RETURNED');
CREATE TRIGGER channel_registrations_request AFTER INSERT OR UPDATE ON channel_registrations
    FOR EACH ROW EXECUTE FUNCTION channel_request('request', 'decision_request');

-- The row says what was approved and nothing else, and names both people.
-- +goose StatementBegin
CREATE FUNCTION channel_registered() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM FROM channel_registrations r WHERE r.entity_id = NEW.entity_id AND r.request = NEW.registration AND r.kind = TG_TABLE_NAME AND r.status = 'APPROVED'
        AND (r.requested_by, r.decided_by) = (NEW.requested_by, NEW.approved_by)
        AND r.content = jsonb_strip_nulls(to_jsonb(NEW) - '{entity_id,registration,requested_by,approved_by,created_at}'::text[]);
    IF NOT FOUND THEN
        RAISE EXCEPTION 'nobody has approved this registration' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- Our account with a provider. The four columns name it wherever a fact of that
-- provider is recorded. One database holds the money of one environment only.
CREATE TABLE channel_accounts (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    provider text NOT NULL CHECK (provider ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    environment text NOT NULL CHECK (environment ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    provider_account text NOT NULL CHECK (provider_account ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    registration text NOT NULL,
    requested_by text NOT NULL CHECK (requested_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    approved_by text NOT NULL CHECK (approved_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    reference text NOT NULL CHECK (reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (environment, provider_account),
    CONSTRAINT channel_account_whole UNIQUE (entity_id, provider, environment, provider_account),
    CONSTRAINT channel_account_registration UNIQUE (entity_id, registration),
    FOREIGN KEY (entity_id, registration) REFERENCES channel_registrations (entity_id, request)
);
-- +goose StatementBegin
CREATE FUNCTION channel_environment() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(hashtextextended('channel-environment', 0));
    IF EXISTS (SELECT FROM channel_accounts a WHERE a.environment <> NEW.environment) THEN
        RAISE EXCEPTION 'this database belongs to another environment' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER channel_accounts_clock BEFORE INSERT ON channel_accounts
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER channel_accounts_environment BEFORE INSERT ON channel_accounts
    FOR EACH ROW EXECUTE FUNCTION channel_environment();
CREATE TRIGGER channel_accounts_registered BEFORE INSERT ON channel_accounts
    FOR EACH ROW EXECUTE FUNCTION channel_registered();
CREATE TRIGGER channel_accounts_facts BEFORE UPDATE OR DELETE ON channel_accounts
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- Where money can arrive: an address on a network, or an account number of a bank.
-- Letter case in an ERC20 address is only a checksum.
-- +goose StatementBegin
CREATE FUNCTION channel_place(network text, provider text, location text) RETURNS text LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT coalesce(network, 'bank/' || provider) || '/' || CASE WHEN network = 'ERC20' THEN lower(location) ELSE location END;
$$;
-- +goose StatementEnd

-- Places of our own, one row for each asset. What arrives there is never owed to
-- a customer. The vault and the pool say where it is in the books. The number of a
-- bank account has no network, however the wire came. A place that is no longer
-- used gets a second row that ends the first, and still never becomes a customer's.
CREATE TABLE channel_own_receivers (
    entity_id text NOT NULL,
    receiver_id text NOT NULL CHECK (receiver_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    provider text NOT NULL,
    environment text NOT NULL,
    provider_account text NOT NULL,
    network text CHECK (network IN ('ERC20', 'TRC20', 'SOL')),
    location text NOT NULL CHECK (location ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    asset text NOT NULL,
    vault text NOT NULL CHECK (vault IN ('HOT', 'COLD', 'GAS', 'BANK')),
    pool_key text NOT NULL,
    ended_receiver_id text,
    registration text NOT NULL,
    requested_by text NOT NULL CHECK (requested_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    approved_by text NOT NULL CHECK (approved_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    reference text NOT NULL CHECK (reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, receiver_id),
    CONSTRAINT channel_own_account FOREIGN KEY (entity_id, provider, environment, provider_account)
        REFERENCES channel_accounts (entity_id, provider, environment, provider_account),
    CONSTRAINT channel_own_pool FOREIGN KEY (entity_id, pool_key, asset) REFERENCES ledger_accounts (entity_id, account_key, currency),
    CONSTRAINT channel_own_once_ended UNIQUE (entity_id, ended_receiver_id),
    FOREIGN KEY (entity_id, ended_receiver_id) REFERENCES channel_own_receivers (entity_id, receiver_id),
    CONSTRAINT channel_own_bank CHECK ((vault = 'BANK') = (network IS NULL)),
    CONSTRAINT channel_own_asset CHECK (asset IN ('USD', 'USDT') AND (asset = 'USD') = (network IS NULL)
        OR asset || '/' || network IN ('ETH/ERC20', 'TRX/TRC20', 'SOL/SOL')),
    CONSTRAINT channel_own_registration UNIQUE (entity_id, registration),
    FOREIGN KEY (entity_id, registration) REFERENCES channel_registrations (entity_id, request)
);
CREATE INDEX channel_own_places ON channel_own_receivers (channel_place(network, provider, location));

-- A place is ours or a customer's. Both sides take the same lock before they look
-- at the other one, or neither would see what the other is about to write.
-- +goose StatementBegin
CREATE FUNCTION channel_own_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    place text := channel_place(NEW.network, NEW.provider, NEW.location);
BEGIN
    PERFORM pg_advisory_xact_lock(hashtextextended('channel-place/' || place, 0));
    IF EXISTS (SELECT FROM wallet_crypto_addresses a WHERE a.network = NEW.network AND channel_place(a.network, NULL, a.address) = place)
       OR EXISTS (SELECT FROM wallet_virtual_accounts v WHERE v.provider = NEW.provider AND channel_place(NULL, v.provider, v.provider_reference) = place) THEN
        RAISE EXCEPTION 'a customer receives money there' USING ERRCODE = 'LP014';
    END IF;
    IF NEW.ended_receiver_id IS NOT NULL THEN
        IF NOT EXISTS (SELECT FROM channel_own_receivers r WHERE r.entity_id = NEW.entity_id AND r.receiver_id = NEW.ended_receiver_id AND r.ended_receiver_id IS NULL
            AND (r.provider, r.environment, r.provider_account, r.location, r.asset, r.vault, r.pool_key)
              = (NEW.provider, NEW.environment, NEW.provider_account, NEW.location, NEW.asset, NEW.vault, NEW.pool_key) AND r.network IS NOT DISTINCT FROM NEW.network) THEN
            RAISE EXCEPTION 'the end names another place' USING ERRCODE = 'LP014';
        END IF;
        RETURN NEW;
    END IF;
    IF EXISTS (SELECT FROM channel_own_receivers r WHERE channel_place(r.network, r.provider, r.location) = place AND r.ended_receiver_id IS NULL
        AND ((r.entity_id, r.provider, r.environment, r.provider_account) <> (NEW.entity_id, NEW.provider, NEW.environment, NEW.provider_account)
            OR r.asset = NEW.asset AND NOT EXISTS (SELECT FROM channel_own_receivers e WHERE e.entity_id = r.entity_id AND e.ended_receiver_id = r.receiver_id))) THEN
        RAISE EXCEPTION 'the place is registered already' USING ERRCODE = 'LP013';
    END IF;
    -- Each vault has a pool of its own. Gas is paid from the hot one.
    PERFORM FROM ledger_accounts l WHERE l.entity_id = NEW.entity_id AND l.account_key = NEW.pool_key AND l.currency = NEW.asset AND l.owner_key = NEW.provider_account
        AND l.category || ':' || l.subaccount = CASE NEW.vault WHEN 'BANK' THEN 'BANK:va_pool' WHEN 'COLD' THEN 'CUSTODY:cold_vault:' || NEW.network ELSE 'CUSTODY:hot_vault:' || NEW.network END;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'the place and its pool do not fit together' USING ERRCODE = 'LP014';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER channel_own_receivers_clock BEFORE INSERT ON channel_own_receivers
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER channel_own_receivers_facts BEFORE UPDATE OR DELETE ON channel_own_receivers
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER channel_own_receivers_guard BEFORE INSERT ON channel_own_receivers
    FOR EACH ROW EXECUTE FUNCTION channel_own_guard();
CREATE TRIGGER channel_own_receivers_registered BEFORE INSERT ON channel_own_receivers
    FOR EACH ROW EXECUTE FUNCTION channel_registered();

-- Arguments: the column of the network, or '' for a bank, and that of the place.
-- +goose StatementBegin
CREATE FUNCTION channel_customer_place() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    place text := channel_place(to_jsonb(NEW) ->> TG_ARGV[0], NEW.provider, to_jsonb(NEW) ->> TG_ARGV[1]);
BEGIN
    PERFORM pg_advisory_xact_lock(hashtextextended('channel-place/' || place, 0));
    IF EXISTS (SELECT FROM channel_own_receivers r WHERE channel_place(r.network, r.provider, r.location) = place) THEN
        RAISE EXCEPTION 'the place is one of ours' USING ERRCODE = 'LP014';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER wallet_virtual_accounts_place BEFORE INSERT ON wallet_virtual_accounts
    FOR EACH ROW EXECUTE FUNCTION channel_customer_place('', 'provider_reference');
CREATE TRIGGER wallet_crypto_addresses_place BEFORE INSERT ON wallet_crypto_addresses
    FOR EACH ROW EXECUTE FUNCTION channel_customer_place('network', 'address');

-- A target cannot be edited. Deleting it keeps the row for past withdrawals.
-- Adding the same target again starts without the earlier verification. One that is
-- not saved was typed for a single withdrawal: no list shows it, nobody deletes it,
-- and it may name the place of a saved one.
CREATE TABLE wallet_beneficiaries (
    entity_id text NOT NULL,
    beneficiary_id text NOT NULL CHECK (beneficiary_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    wallet_account_id text NOT NULL,
    saved boolean NOT NULL,
    -- Absent when a withdrawal has written the target.
    client_beneficiary_id text CHECK (client_beneficiary_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$'),
    -- Keyed digest of the label and the whole target, to tell a repeat from a conflict.
    intent_hmac bytea CHECK (octet_length(intent_hmac) = 32),
    intent_hmac_key_version integer CHECK (intent_hmac_key_version > 0),
    currency text NOT NULL CHECK (currency IN ('USD', 'USDT')),
    rail text NOT NULL CHECK (rail IN ('USD_ABA', 'USD_SWIFT', 'ERC20', 'TRC20', 'SOL')),
    -- The label too: a customer may write a name or a number into it.
    target_cipher bytea NOT NULL CHECK (octet_length(target_cipher) BETWEEN 29 AND 16384),
    target_key_version integer NOT NULL CHECK (target_key_version > 0),
    -- Keyed digest of rail and normalized destination. It is the same for every customer.
    target_hmac bytea NOT NULL CHECK (octet_length(target_hmac) = 32),
    target_hmac_key_version integer NOT NULL CHECK (target_hmac_key_version > 0),
    -- Of a bank account no more than the end of its number.
    display_target text NOT NULL CHECK (length(display_target) BETWEEN 1 AND 64 AND display_target !~ '[[:cntrl:]]'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    verified_at timestamptz,
    verified_by text CHECK (verified_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    deleted_at timestamptz,
    -- The compliance staff has closed the target for good. Nothing may be paid to it.
    revoked_at timestamptz,
    revoked_by text CHECK (revoked_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    revoke_reference text CHECK (revoke_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    PRIMARY KEY (entity_id, beneficiary_id),
    CONSTRAINT wallet_beneficiary_request UNIQUE (entity_id, wallet_account_id, client_beneficiary_id),
    UNIQUE (entity_id, wallet_account_id, beneficiary_id, rail, currency),
    FOREIGN KEY (entity_id, wallet_account_id) REFERENCES wallet_accounts (entity_id, wallet_account_id),
    CONSTRAINT wallet_beneficiary_rail CHECK ((rail IN ('USD_ABA', 'USD_SWIFT')) = (currency = 'USD')),
    CONSTRAINT wallet_beneficiary_masked CHECK (currency <> 'USD' OR display_target !~ '[0-9]{5}'),
    CONSTRAINT wallet_beneficiary_reviewer CHECK ((verified_at IS NULL) = (verified_by IS NULL)),
    CONSTRAINT wallet_beneficiary_revoker CHECK (num_nulls(revoked_at, revoked_by, revoke_reference) IN (0, 3)),
    CONSTRAINT wallet_beneficiary_intent CHECK (num_nulls(client_beneficiary_id, intent_hmac, intent_hmac_key_version) IN (0, 3)),
    CONSTRAINT wallet_beneficiary_saved CHECK (saved OR num_nonnulls(client_beneficiary_id, deleted_at) = 0)
);
-- It cannot see a target that is still under an older key. Whoever saves one looks
-- under every key first, while the customer is locked.
CREATE UNIQUE INDEX wallet_beneficiary_target ON wallet_beneficiaries (entity_id, wallet_account_id, target_hmac) WHERE saved AND deleted_at IS NULL;
-- Whoever is about to pay looks for the same destination of every customer.
CREATE INDEX wallet_beneficiary_destination ON wallet_beneficiaries (entity_id, target_hmac);
CREATE TRIGGER wallet_beneficiaries_clock BEFORE INSERT OR UPDATE ON wallet_beneficiaries
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', 'verified_at', 'deleted_at', 'revoked_at');
CREATE TRIGGER wallet_beneficiaries_columns BEFORE UPDATE OR DELETE ON wallet_beneficiaries
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('verified_at', 'verified_by', 'deleted_at', 'revoked_at', 'revoked_by', 'revoke_reference');
CREATE TRIGGER wallet_beneficiaries_once_added BEFORE INSERT ON wallet_beneficiaries
    FOR EACH ROW WHEN (num_nonnulls(NEW.verified_at, NEW.deleted_at, NEW.revoked_at) > 0) EXECUTE FUNCTION wallet_once();
-- After it was deleted a target can still be revoked: a payment to it may be waiting.
CREATE TRIGGER wallet_beneficiaries_once_deleted BEFORE UPDATE ON wallet_beneficiaries
    FOR EACH ROW WHEN (OLD.deleted_at IS NOT NULL AND (NEW.intent_hmac_key_version, NEW.target_hmac_key_version) IS NOT DISTINCT FROM (OLD.intent_hmac_key_version, OLD.target_hmac_key_version)
        AND (NEW.revoked_at IS NULL OR (NEW.verified_at, NEW.verified_by, NEW.deleted_at) IS DISTINCT FROM (OLD.verified_at, OLD.verified_by, OLD.deleted_at))) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_beneficiaries_once_revoked BEFORE UPDATE OF revoked_at, revoked_by, revoke_reference ON wallet_beneficiaries
    FOR EACH ROW WHEN (OLD.revoked_at IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_beneficiaries_once_verified BEFORE UPDATE OF verified_at, verified_by ON wallet_beneficiaries
    FOR EACH ROW WHEN (OLD.verified_at IS NOT NULL OR OLD.revoked_at IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE INDEX wallet_beneficiary_closed ON wallet_beneficiaries (entity_id) WHERE revoked_at IS NOT NULL;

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
    released_by text CHECK (released_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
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
    -- The answer about a transfer says also how it was screened, so there is no
    -- question about the screening alone.
    kind text NOT NULL CHECK (kind IN ('DECISION', 'ACCOUNT', 'PAYOUT', 'TRANSFER', 'REVERSAL')),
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
    -- After how many of the answers we knew no more than before. Patience counts these:
    -- a provider that does not answer says nothing about the movement.
    misses integer NOT NULL DEFAULT 0 CHECK (misses >= 0),
    -- The cases whose decision was to ask. They open again if nothing comes of it.
    case_ids bigint[] NOT NULL DEFAULT '{}' CHECK (array_position(case_ids, NULL) IS NULL),
    -- When it was asked last. The next one keeps its distance, however many
    -- messages arrive.
    asked_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    ended_at timestamptz,
    -- CLOSED means that nobody needs the answer any more, and LOST that the provider
    -- has forgotten a movement which had not come to its end, and is not on the books.
    result text CHECK (result IN ('FINAL', 'NOT_FOUND', 'MISMATCH', 'DIVERGENT', 'EXHAUSTED', 'LOST', 'CLOSED')),
    -- Which movement it is about. The reference is a digest and cannot be asked for.
    provider_account text CHECK (provider_account ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    asset text CHECK (asset ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    network text CHECK (network ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    external_tx_id text CHECK (external_tx_id ~ '^[!-~]([ -~]{0,254}[!-~])?$'),
    line_index integer CHECK (line_index >= 0),
    CONSTRAINT channel_lookup_movement CHECK (num_nonnulls(provider_account, asset, network, external_tx_id, line_index)
        = CASE WHEN kind IN ('TRANSFER', 'REVERSAL') THEN 5 ELSE 0 END),
    -- Nobody gives up on money that is on our books. A review that the provider does
    -- not show, or shows at another level, goes to a person instead.
    CONSTRAINT channel_lookup_patience CHECK (NOT recorded OR kind = 'DECISION' OR result NOT IN ('NOT_FOUND', 'MISMATCH', 'EXHAUSTED')),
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
    IF OLD.ended_at IS NOT NULL OR NEW.triggers < OLD.triggers OR NEW.misses NOT IN (OLD.misses, OLD.misses + 1) OR OLD.recorded AND NOT NEW.recorded THEN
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
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('recorded', 'due_at', 'triggers', 'claimed_triggers', 'claimed_by', 'claimed_until', 'attempts', 'misses', 'case_ids', 'ended_at', 'result');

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

-- What contradicts a known fact, or what nobody can tell without looking. Two
-- people decide. APPROVED means decided and not done yet: the process that holds the
-- keys carries it out and closes the case in the same transaction, once. If the facts
-- have changed since the proposal, the case opens again. The report is sealed for the
-- compliance staff, and its keyed digest tells a repeated report from a new one.
CREATE TABLE channel_cases (
    entity_id text NOT NULL,
    case_id bigint GENERATED ALWAYS AS IDENTITY,
    provider text NOT NULL,
    environment text NOT NULL,
    provider_account text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('TRANSFER_DIVERGENT', 'SCREENING_DIVERGENT', 'FAKE_TOKEN', 'BAD_LINE', 'MISMATCHED_ANSWER', 'SECOND_SPELLING', 'NATIVE_TO_CUSTOMER', 'UNREGISTERED_ASSET', 'REBOOKED', 'OWN_PLACE_UNMATCHED',
        'PAYOUT_DISPUTE', 'PAYOUT_RESOLUTION', 'COST_CONFLICT', 'RETURN_CLAIM')),
    subject text NOT NULL CHECK (length(subject) BETWEEN 1 AND 512 AND subject !~ '[[:cntrl:]]'),
    -- The transfer may not be recorded yet, so nothing is referenced.
    transfer_id text CHECK (transfer_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    source_channel text NOT NULL CHECK (source_channel IN ('RESPONSE', 'QUERY', 'STATEMENT', 'OPERATOR')),
    source_reference text NOT NULL CHECK (source_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    content_hmac bytea NOT NULL CHECK (octet_length(content_hmac) = 32),
    content_hmac_key_version integer NOT NULL CHECK (content_hmac_key_version > 0),
    evidence_cipher bytea NOT NULL CHECK (octet_length(evidence_cipher) BETWEEN 29 AND 65536),
    evidence_key_version integer NOT NULL CHECK (evidence_key_version > 0),
    first_seen_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    last_seen_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    seen integer NOT NULL DEFAULT 1 CHECK (seen > 0),
    status text NOT NULL DEFAULT 'OPEN' CHECK (status IN ('OPEN', 'PROPOSED', 'APPROVED', 'CLOSED')),
    -- Why the report counts as final, as in wallet_deposits, by the last time that it
    -- came. It is no evidence of the case.
    confirmations integer CHECK (confirmations >= 0),
    required_confirmations integer,
    policy_version bigint CHECK (policy_version > 0),
    decision text CHECK (decision ~ '^[A-Z][A-Z0-9_]{0,63}$'),
    grounds text CHECK (btrim(grounds) <> '' AND length(grounds) <= 500),
    -- What to ask the provider about, if the line itself could not be read.
    asked_movement text CHECK (length(asked_movement) BETWEEN 1 AND 4096 AND asked_movement !~ '[[:cntrl:]]'),
    -- Digest of everything that the proposal was made on.
    decided_digest bytea CHECK (octet_length(decided_digest) = 32),
    proposed_by text CHECK (proposed_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    propose_request text CHECK (propose_request ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    proposed_at timestamptz,
    approved_by text CHECK (approved_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    approve_request text CHECK (approve_request ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    approved_at timestamptz,
    -- When to try next, and since when somebody has to be told that it is not done.
    due_at timestamptz,
    execute_by timestamptz,
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    -- Who wants to take the approved decision back, because it cannot be carried out.
    -- A second person has to agree.
    recall_by text CHECK (recall_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    recall_request text CHECK (recall_request ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    recall_reason text CHECK (btrim(recall_reason) <> '' AND length(recall_reason) <= 500),
    recalled_at timestamptz,
    executed_at timestamptz,
    closed_at timestamptz,
    -- Who sent the last proposal back and why. Earlier ones are kept in rounds,
    -- which only this table itself writes.
    returned_by text CHECK (returned_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    return_reason text CHECK (btrim(return_reason) <> '' AND length(return_reason) <= 500),
    rounds jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(rounds) = 'array'),
    -- What the decision has replaced in the transfer.
    replaced_cipher bytea CHECK (octet_length(replaced_cipher) BETWEEN 29 AND 65536),
    replaced_key_version integer CHECK (replaced_key_version > 0),
    -- About a payment: what the provider wrote, what somebody declares, and until
    -- where the reports had been read.
    payout_id text CHECK (payout_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    chosen_fact_no integer CHECK (chosen_fact_no > 0),
    seen_fact_no integer CHECK (seen_fact_no > 0),
    letter_number text CHECK (letter_number ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    letter_at timestamptz,
    letter_zone text CHECK (letter_zone ~ '^[A-Za-z][A-Za-z0-9_+/-]{0,63}$'),
    declaration text CHECK (btrim(declaration) <> '' AND length(declaration) <= 2000),
    sender_job text CHECK (sender_job ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    sender_boot text CHECK (sender_boot ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    sender_ended_at timestamptz,
    seen_cost_asset text CHECK (seen_cost_asset IN ('USD', 'USDT', 'ETH', 'TRX', 'SOL')),
    seen_cost_amount numeric CHECK (valid_magnitude(seen_cost_amount)),
    revised_cost_asset text CHECK (revised_cost_asset IN ('USD', 'USDT', 'ETH', 'TRX', 'SOL')),
    revised_cost_amount numeric CHECK (valid_magnitude(revised_cost_amount)),
    PRIMARY KEY (entity_id, case_id),
    FOREIGN KEY (entity_id, provider, environment, provider_account) REFERENCES channel_accounts (entity_id, provider, environment, provider_account),
    CONSTRAINT channel_case_two_people CHECK (proposed_by <> approved_by),
    -- What can be decided about a deposit. The kinds of a payment get theirs with
    -- the commands that handle them.
    CONSTRAINT channel_case_decision CHECK (decision IS NULL OR CASE
        WHEN kind = 'TRANSFER_DIVERGENT' THEN decision IN ('KEEP', 'ADOPT')
        WHEN kind = 'SCREENING_DIVERGENT' THEN decision IN ('KEEP', 'CONFIRM_RISK')
        WHEN kind IN ('PAYOUT_DISPUTE', 'PAYOUT_RESOLUTION', 'COST_CONFLICT', 'RETURN_CLAIM') THEN true
        ELSE decision IN ('RECHECK', 'DISMISS') END),
    CONSTRAINT channel_case_final CHECK (num_nonnulls(confirmations, required_confirmations) IN (0, 2) AND (confirmations IS NOT NULL OR policy_version IS NULL)
        AND (confirmations IS NULL OR kind = 'TRANSFER_DIVERGENT' AND required_confirmations BETWEEN 0 AND confirmations)),
    CONSTRAINT channel_case_movement CHECK ((asked_movement IS NOT NULL) = (kind = 'BAD_LINE' AND transfer_id IS NULL AND decision IS NOT DISTINCT FROM 'RECHECK')),
    CONSTRAINT channel_case_proposal CHECK (num_nonnulls(decision, grounds, decided_digest, proposed_by, propose_request, proposed_at) = CASE status WHEN 'OPEN' THEN 0 ELSE 6 END),
    CONSTRAINT channel_case_approval CHECK (num_nonnulls(approved_by, approve_request, approved_at, due_at, execute_by)
        = CASE WHEN status = 'APPROVED' OR executed_at IS NOT NULL THEN 5 ELSE 0 END AND (attempts = 0 OR approved_by IS NOT NULL)),
    CONSTRAINT channel_case_recall CHECK (num_nonnulls(recall_by, recall_request, recall_reason, recalled_at) = CASE WHEN recall_by IS NULL THEN 0 ELSE 4 END AND (recall_by IS NULL OR approved_by IS NOT NULL)),
    CONSTRAINT channel_case_end CHECK ((status = 'CLOSED') = (closed_at IS NOT NULL) AND (executed_at IS NULL OR closed_at IS NOT NULL)),
    CONSTRAINT channel_case_return CHECK (num_nonnulls(returned_by, return_reason)
        = CASE WHEN status = 'OPEN' AND rounds <> '[]' OR status = 'CLOSED' AND executed_at IS NULL THEN 2 ELSE 0 END),
    CONSTRAINT channel_case_replaced CHECK ((replaced_cipher IS NULL) = (replaced_key_version IS NULL)
        AND (replaced_cipher IS NOT NULL) = (executed_at IS NOT NULL AND kind = 'TRANSFER_DIVERGENT' AND decision = 'ADOPT')),
    -- A person raises a case about a payment, with a proposal. If it is refused, the
    -- case is over. Any other one goes on until something has been carried out.
    CONSTRAINT channel_case_payment CHECK (CASE WHEN kind IN ('PAYOUT_DISPUTE', 'PAYOUT_RESOLUTION', 'COST_CONFLICT', 'RETURN_CLAIM')
        THEN status <> 'OPEN' AND num_nonnulls(letter_number, declaration) = 2
        ELSE (status <> 'CLOSED' OR executed_at IS NOT NULL) AND num_nonnulls(payout_id, chosen_fact_no, seen_fact_no, letter_number, letter_at, letter_zone, declaration,
            sender_job, sender_boot, sender_ended_at, seen_cost_asset, seen_cost_amount, revised_cost_asset, revised_cost_amount) = 0 END),
    CONSTRAINT channel_case_costs CHECK ((seen_cost_asset IS NULL) = (seen_cost_amount IS NULL) AND (revised_cost_asset IS NULL) = (revised_cost_amount IS NULL))
);
-- One open case for one content, however often it is reported.
CREATE UNIQUE INDEX channel_case_open ON channel_cases (entity_id, kind, subject, content_hmac) WHERE status <> 'CLOSED';
CREATE INDEX channel_case_transfer ON channel_cases (entity_id, transfer_id) WHERE status <> 'CLOSED';
CREATE INDEX channel_case_due ON channel_cases (entity_id, due_at) WHERE status = 'APPROVED';
-- A repeated report is found by its digest, and the second index says whether there is
-- one under a key that is not at hand.
CREATE INDEX channel_case_report ON channel_cases (entity_id, content_hmac);
CREATE INDEX channel_case_keys ON channel_cases (entity_id, kind, subject, content_hmac_key_version);

-- +goose StatementBegin
CREATE FUNCTION channel_case_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF (NEW.status = 'OPEN') <> (NEW.kind NOT IN ('PAYOUT_DISPUTE', 'PAYOUT_RESOLUTION', 'COST_CONFLICT', 'RETURN_CLAIM')) OR NEW.rounds <> '[]' OR NEW.seen <> 1 THEN
            RAISE EXCEPTION 'the case cannot start like this' USING ERRCODE = 'LP013';
        END IF;
        RETURN NEW;
    END IF;
    IF wallet_rotates(to_jsonb(OLD), to_jsonb(NEW)) THEN
        RETURN NEW;
    END IF;
    IF OLD.status = 'CLOSED' OR NEW.seen NOT IN (OLD.seen, OLD.seen + 1) OR (NEW.status IN (OLD.status, 'CLOSED') AND NEW.attempts NOT IN (OLD.attempts, OLD.attempts + 1)) THEN
        RAISE EXCEPTION 'the case is over or was counted wrongly' USING ERRCODE = 'LP013';
    END IF;
    -- Nobody approves or carries out anything else than what was proposed.
    IF OLD.status <> 'OPEN' AND NEW.status <> 'OPEN' AND ((NEW.decision, NEW.asked_movement, NEW.grounds, NEW.decided_digest, NEW.proposed_by, NEW.propose_request, NEW.proposed_at)
            IS DISTINCT FROM (OLD.decision, OLD.asked_movement, OLD.grounds, OLD.decided_digest, OLD.proposed_by, OLD.propose_request, OLD.proposed_at)
        OR OLD.status = 'APPROVED' AND (NEW.approved_by, NEW.approve_request, NEW.approved_at, NEW.execute_by) IS DISTINCT FROM (OLD.approved_by, OLD.approve_request, OLD.approved_at, OLD.execute_by)) THEN
        RAISE EXCEPTION 'the decision was already made' USING ERRCODE = 'LP013';
    END IF;
    -- Only after it has failed. The process sends a decision back by itself if the facts
    -- have changed, and otherwise it takes two people.
    IF NEW.recall_by IS NOT NULL AND (NEW.recall_by, NEW.recall_request, NEW.recall_reason, NEW.recalled_at) IS DISTINCT FROM (OLD.recall_by, OLD.recall_request, OLD.recall_reason, OLD.recalled_at)
            AND (OLD.recall_by IS NOT NULL OR OLD.status <> 'APPROVED' OR OLD.attempts = 0)
       OR OLD.status = 'APPROVED' AND NEW.status = 'OPEN' AND NEW.returned_by <> 'wallet-funds' AND coalesce(OLD.recall_by = NEW.returned_by, true) THEN
        RAISE EXCEPTION 'two people take back a decision that has failed' USING ERRCODE = 'LP013';
    END IF;
    IF OLD.status <> 'OPEN' AND NEW.status = 'OPEN' THEN
        NEW.rounds := OLD.rounds || jsonb_build_object('decision', OLD.decision, 'asked_movement', OLD.asked_movement, 'grounds', OLD.grounds, 'proposed_by', OLD.proposed_by, 'propose_request', OLD.propose_request, 'proposed_at', OLD.proposed_at,
            'approved_by', OLD.approved_by, 'approve_request', OLD.approve_request, 'approved_at', OLD.approved_at, 'attempts', OLD.attempts,
            'recall_by', OLD.recall_by, 'recall_request', OLD.recall_request, 'recall_reason', OLD.recall_reason, 'recalled_at', OLD.recalled_at,
            'returned_by', NEW.returned_by, 'return_reason', NEW.return_reason, 'returned_at', clock_timestamp());
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER channel_cases_clock BEFORE INSERT OR UPDATE ON channel_cases
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('first_seen_at', 'last_seen_at', 'proposed_at', 'approved_at', 'recalled_at', 'executed_at', 'closed_at');
CREATE TRIGGER channel_cases_columns BEFORE UPDATE OR DELETE ON channel_cases
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('last_seen_at', 'seen', 'confirmations', 'required_confirmations', 'policy_version', 'status', 'decision', 'asked_movement', 'grounds', 'decided_digest', 'proposed_by', 'propose_request', 'proposed_at',
        'approved_by', 'approve_request', 'approved_at', 'due_at', 'execute_by', 'attempts', 'recall_by', 'recall_request', 'recall_reason', 'recalled_at', 'executed_at', 'closed_at', 'returned_by', 'return_reason', 'replaced_cipher', 'replaced_key_version');
CREATE TRIGGER channel_cases_request AFTER INSERT OR UPDATE ON channel_cases
    FOR EACH ROW EXECUTE FUNCTION channel_request('propose_request', 'approve_request', 'recall_request');
CREATE TRIGGER channel_cases_guard BEFORE INSERT OR UPDATE ON channel_cases
    FOR EACH ROW EXECUTE FUNCTION channel_case_guard();
CREATE TRIGGER channel_cases_state BEFORE INSERT OR UPDATE ON channel_cases
    FOR EACH ROW EXECUTE FUNCTION wallet_state('status', 'OPEN,PROPOSED',
        'OPEN>PROPOSED', 'PROPOSED>APPROVED', 'PROPOSED>OPEN', 'PROPOSED>CLOSED', 'APPROVED>OPEN', 'APPROVED>CLOSED');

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
LOCK TABLE wallet_virtual_accounts, wallet_crypto_addresses, wallet_beneficiaries, channel_requests, channel_registrations, channel_accounts, channel_own_receivers,
    channel_webhook_events, channel_webhook_conflicts, channel_lookups, channel_facts, channel_fact_seals, channel_cases IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
DECLARE
    kept text;
    live boolean;
BEGIN
    FOREACH kept IN ARRAY ARRAY['wallet_virtual_accounts', 'wallet_crypto_addresses', 'wallet_beneficiaries', 'channel_requests', 'channel_registrations', 'channel_accounts', 'channel_own_receivers',
        'channel_webhook_events', 'channel_webhook_conflicts', 'channel_lookups', 'channel_facts', 'channel_fact_seals', 'channel_cases'] LOOP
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
DROP TABLE channel_cases, channel_fact_seals, channel_facts, channel_lookups, channel_webhook_conflicts, channel_webhook_events, wallet_beneficiaries, channel_own_receivers, channel_accounts, channel_registrations, channel_requests, wallet_crypto_addresses, wallet_virtual_accounts;
DROP FUNCTION channel_request(), channel_registered(), channel_environment(), channel_own_guard(), channel_customer_place(), channel_place(text, text, text), channel_case_guard(), channel_conflict_differs(), channel_lookup_guard(), channel_fact_guard(), kyc_answered(), kyc_bank_closed();
