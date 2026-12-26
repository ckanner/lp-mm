-- +goose Up
-- Wallet identity. Customers of the wallet are not users of the trading desk,
-- so nothing here refers to access_sessions or the institutional accounts.
-- Contact details, seeds and mail bodies are stored sealed with the version of
-- their key. A *_hmac column is a keyed digest, and *_hmac_key_version names its
-- key. Digests made with different keys cannot be compared. The keys and the
-- clear text never reach the database. Passwords are Argon2id outputs. Tokens
-- and sessions are SHA-256 digests of random values.
--
-- New error codes, shared by 00038 to 00041:
--   LP013  a state, version or one-time value may not change this way
--   LP014  a reference to another subject or to the wrong kind of record
--   LP015  the token has expired

-- A change of the key: every changed digest and sealed value comes with a higher
-- version of its key, and nothing else changes. Where a row has digests, at least
-- one of them changes as well. A sealed value alone may only change where no digest
-- has an older key than the new one: in a row without any, like the seed of an
-- authenticator, or if a process that knew only the older key has written it since.
-- The new value cannot be compared with the old one here. What was empty before
-- stays empty: a value that appears is no change of a key.
-- +goose StatementBegin
CREATE FUNCTION wallet_rotates(was jsonb, now jsonb) RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
    SELECT coalesce((bool_or(k LIKE '%\_hmac') OR NOT EXISTS (SELECT FROM jsonb_each_text(now) d WHERE d.key LIKE '%\_hmac\_key\_version'
            AND d.value::int < (SELECT max(n.value::int) FROM jsonb_each_text(now) n WHERE n.key LIKE '%\_key\_version' AND now -> n.key IS DISTINCT FROM was -> n.key))) AND bool_and(coalesce(was ->> k IS NOT NULL AND now ->> k IS NOT NULL AND CASE
        WHEN k LIKE '%\_hmac' THEN (now ->> (k || '_key_version'))::int > (was ->> (k || '_key_version'))::int
        WHEN k LIKE '%\_cipher' THEN (now ->> (left(k, -7) || '_key_version'))::int > (was ->> (left(k, -7) || '_key_version'))::int
        WHEN k LIKE '%\_hmac\_key\_version' THEN now -> left(k, -12) <> was -> left(k, -12)
        WHEN k LIKE '%\_key\_version' THEN now -> (left(k, -12) || '_cipher') <> was -> (left(k, -12) || '_cipher')
        ELSE false END, false)), false)
    FROM jsonb_object_keys(now) k WHERE now -> k IS DISTINCT FROM was -> k;
$$;
-- +goose StatementEnd

-- One entry for every row that changed its digest key.
CREATE TABLE wallet_rekeys (
    rekey_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    table_name text NOT NULL CHECK (table_name ~ '^[a-z][a-z_]{0,62}$'),
    row_key jsonb NOT NULL CHECK (jsonb_typeof(row_key) = 'object'),
    old_versions jsonb NOT NULL,
    new_versions jsonb NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

-- Which key may be taken next, for which column of which table. The service
-- reads this and cannot write it, or it could give any sealed value and digest
-- another content and call that a new key. Only while an entry is open are rows
-- moved to it, and each row at most once.
CREATE TABLE wallet_key_versions (
    table_name text NOT NULL CHECK (table_name ~ '^[a-z][a-z_]{0,62}$'),
    key_column text NOT NULL CHECK (key_column ~ '^[a-z][a-z_]{0,50}_key_version$'),
    key_version integer NOT NULL CHECK (key_version > 1),
    registered_by text NOT NULL CHECK (registered_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    reference text NOT NULL CHECK (reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    registered_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    closed_at timestamptz,
    PRIMARY KEY (table_name, key_column, key_version)
);

-- Before-row triggers fire in name order: clock, columns, once, revision, state.
-- The database clock writes the named columns. A caller can say that something
-- happened, never when.
-- +goose StatementBegin
CREATE FUNCTION wallet_clock() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    stamp jsonb := '{}';
    col text;
    was jsonb := CASE WHEN TG_OP = 'UPDATE' THEN to_jsonb(OLD) ELSE '{}' END;
BEGIN
    -- Another key is no event in the life of the row.
    IF TG_OP = 'UPDATE' AND wallet_rotates(was, to_jsonb(NEW)) THEN
        RETURN NEW;
    END IF;
    FOREACH col IN ARRAY TG_ARGV LOOP
        -- A leading + stamps every change of the row.
        IF left(col, 1) = '+' THEN
            stamp := stamp || jsonb_build_object(substr(col, 2), clock_timestamp());
        ELSIF to_jsonb(NEW)->>col IS DISTINCT FROM was->>col AND to_jsonb(NEW)->>col IS NOT NULL THEN
            stamp := stamp || jsonb_build_object(col, clock_timestamp());
        END IF;
    END LOOP;
    RETURN jsonb_populate_record(NEW, stamp);
END;
$$;
-- +goose StatementEnd

-- Only the named columns may change and no row is ever deleted. Besides that a
-- digest key may be replaced by a registered one, which leaves its own entry.
-- +goose StatementBegin
CREATE FUNCTION wallet_columns() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' AND wallet_rotates(to_jsonb(OLD), to_jsonb(NEW)) THEN
        IF EXISTS (SELECT FROM jsonb_object_keys(to_jsonb(NEW)) k WHERE k LIKE '%\_key\_version' AND to_jsonb(NEW) -> k <> to_jsonb(OLD) -> k
            AND NOT EXISTS (SELECT FROM wallet_key_versions v WHERE v.table_name = TG_TABLE_NAME AND v.key_column = k
                AND v.key_version = (to_jsonb(NEW) ->> k)::int AND v.closed_at IS NULL)) THEN
            RAISE EXCEPTION 'this key is not registered for %', TG_TABLE_NAME USING ERRCODE = 'LP013';
        END IF;
        INSERT INTO wallet_rekeys (table_name, row_key, old_versions, new_versions)
        SELECT TG_TABLE_NAME, (SELECT jsonb_object_agg(a.attname, to_jsonb(NEW) -> a.attname) FROM pg_index i JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY (i.indkey)
            WHERE i.indrelid = TG_RELID AND i.indisprimary), jsonb_object_agg(k, to_jsonb(OLD) -> k), jsonb_object_agg(k, to_jsonb(NEW) -> k)
        FROM jsonb_object_keys(to_jsonb(NEW)) k WHERE k LIKE '%\_key\_version' AND to_jsonb(NEW) -> k <> to_jsonb(OLD) -> k;
        RETURN NEW;
    END IF;
    -- Without arguments TG_ARGV is NULL, and nothing would be compared.
    IF TG_OP = 'DELETE' OR (to_jsonb(NEW) - coalesce(TG_ARGV::text[], '{}')) IS DISTINCT FROM (to_jsonb(OLD) - coalesce(TG_ARGV::text[], '{}')) THEN
        RAISE EXCEPTION 'recorded % facts cannot change', TG_TABLE_NAME USING ERRCODE = 'LP003';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- A history that only another trigger writes.
-- +goose StatementBegin
CREATE FUNCTION wallet_direct() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF pg_trigger_depth() = 1 THEN
        RAISE EXCEPTION 'only the change itself may write its history' USING ERRCODE = 'LP003';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER wallet_rekeys_clock BEFORE INSERT ON wallet_rekeys
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('recorded_at');
CREATE TRIGGER wallet_rekeys_direct BEFORE INSERT ON wallet_rekeys
    FOR EACH ROW EXECUTE FUNCTION wallet_direct();
CREATE TRIGGER wallet_rekeys_facts BEFORE UPDATE OR DELETE ON wallet_rekeys
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TRIGGER wallet_key_versions_clock BEFORE INSERT OR UPDATE ON wallet_key_versions
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('registered_at', 'closed_at');
CREATE TRIGGER wallet_key_versions_columns BEFORE UPDATE OR DELETE ON wallet_key_versions
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('closed_at');

-- Attached with a condition. Repeating the same value is refused as well, so
-- the caller learns that it was not the first.
-- +goose StatementBegin
CREATE FUNCTION wallet_once() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% was already decided', TG_NAME USING ERRCODE = 'LP013';
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER wallet_key_versions_once_closed_at BEFORE UPDATE OF closed_at ON wallet_key_versions
    FOR EACH ROW WHEN (OLD.closed_at IS NOT NULL) EXECUTE FUNCTION wallet_once();

-- Arguments: column, initial states, then every permitted move as FROM>TO.
-- +goose StatementBegin
CREATE FUNCTION wallet_state() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    want text := to_jsonb(NEW)->>TG_ARGV[0];
    had text;
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF want <> ALL (string_to_array(TG_ARGV[1], ',')) THEN
            RAISE EXCEPTION '% cannot start as %', TG_TABLE_NAME, want USING ERRCODE = 'LP013';
        END IF;
        RETURN NEW;
    END IF;
    had := to_jsonb(OLD)->>TG_ARGV[0];
    IF had <> want AND had || '>' || want <> ALL (TG_ARGV[2:]) THEN
        RAISE EXCEPTION '% cannot move from % to %', TG_TABLE_NAME, had, want USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- Arguments: version column, then the columns that name the series.
-- +goose StatementBegin
CREATE FUNCTION wallet_append_version() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    want bigint;
    same text := (SELECT string_agg(format('s.%1$I = ($1).%1$I', k), ' AND ') FROM unnest(TG_ARGV[1:]) k);
BEGIN
    EXECUTE format('SELECT coalesce(max(s.%I), 0) + 1 FROM %s s WHERE %s', TG_ARGV[0], TG_RELID::regclass, same)
        INTO STRICT want USING NEW;
    IF (to_jsonb(NEW)->>TG_ARGV[0])::bigint <> want THEN
        RAISE EXCEPTION '% must continue at version %', TG_TABLE_NAME, want USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- Compare and swap: a writer holding an older revision cannot save.
-- +goose StatementBegin
CREATE FUNCTION wallet_next_revision() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF (to_jsonb(NEW)->>TG_ARGV[0])::bigint <> (to_jsonb(OLD)->>TG_ARGV[0])::bigint + 1 AND NOT wallet_rotates(to_jsonb(OLD), to_jsonb(NEW)) THEN
        RAISE EXCEPTION '% was changed by someone else', TG_TABLE_NAME USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- One worker at a time holds a SENDING row. With 'once' an expired lease does
-- not pass to another worker, because the request may already have been sent.
-- +goose StatementBegin
CREATE FUNCTION wallet_lease() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.status <> 'SENDING' THEN
        IF NEW.attempts <> OLD.attempts THEN
            RAISE EXCEPTION 'only a claim counts as an attempt' USING ERRCODE = 'LP013';
        END IF;
        RETURN NEW;
    END IF;
    IF OLD.status = 'SENDING' AND NEW.lease_owner = OLD.lease_owner AND NEW.attempts = OLD.attempts THEN
        RETURN NEW;
    END IF;
    IF (OLD.status = 'SENDING' AND (OLD.lease_until > clock_timestamp() OR TG_ARGV[0] = 'once'))
       OR NEW.attempts <> OLD.attempts + 1 OR NEW.lease_until <= clock_timestamp() THEN
        RAISE EXCEPTION '% is claimed by another worker', TG_TABLE_NAME USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- A changed password or address makes every older link and login stale, and a
-- disabled user gets no new one. Lock the user so that the change and the use of
-- a link cannot both succeed.
-- +goose StatementBegin
CREATE FUNCTION wallet_current_identity() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    live bigint;
    state text;
BEGIN
    SELECT identity_revision, status INTO live, state FROM wallet_users
    WHERE entity_id = NEW.entity_id AND uid = NEW.uid FOR NO KEY UPDATE;
    IF live <> NEW.identity_revision THEN
        RAISE EXCEPTION 'the identity has changed since' USING ERRCODE = 'LP013';
    END IF;
    IF state <> 'ACTIVE' THEN
        RAISE EXCEPTION 'the user is disabled' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION wallet_unexpired() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.expires_at <= clock_timestamp() AND NOT wallet_rotates(to_jsonb(OLD), to_jsonb(NEW)) THEN
        RAISE EXCEPTION '% has expired', TG_TABLE_NAME USING ERRCODE = 'LP015';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TABLE wallet_users (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    uid text NOT NULL CHECK (uid ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    email_cipher bytea NOT NULL CHECK (octet_length(email_cipher) BETWEEN 29 AND 1024),
    email_key_version integer NOT NULL CHECK (email_key_version > 0),
    -- Digest of the normalized address, so letter case cannot register twice.
    email_hmac bytea NOT NULL CHECK (octet_length(email_hmac) = 32),
    email_hmac_key_version integer NOT NULL CHECK (email_hmac_key_version > 0),
    -- What the staff may see of it: one character at most, three stars and the
    -- domain. The operator console has no key for the address itself.
    email_masked text NOT NULL CHECK (email_masked ~ '^[!-?A-~]?[*]{3}@[a-z0-9.-]{1,253}$'),
    email_verified_at timestamptz,
    locale text NOT NULL CHECK (locale IN ('zh-CN', 'en-US')),
    status text NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE', 'DISABLED')),
    identity_revision bigint NOT NULL DEFAULT 1 CHECK (identity_revision > 0),
    login_revision bigint NOT NULL,
    fund_revision bigint,
    registered_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, uid),
    CONSTRAINT wallet_users_email UNIQUE (entity_id, email_hmac)
);
-- Finds an address under a key that the asking process does not have.
CREATE INDEX wallet_users_email_key ON wallet_users (entity_id, email_hmac_key_version);

CREATE TABLE wallet_login_credentials (
    entity_id text NOT NULL,
    uid text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    algorithm text NOT NULL CHECK (algorithm = 'ARGON2ID'),
    memory_kib integer NOT NULL CHECK (memory_kib BETWEEN 19456 AND 1048576),
    iterations integer NOT NULL CHECK (iterations BETWEEN 1 AND 16),
    parallelism integer NOT NULL CHECK (parallelism BETWEEN 1 AND 16),
    salt bytea NOT NULL CHECK (octet_length(salt) BETWEEN 16 AND 64),
    password_hash bytea NOT NULL CHECK (octet_length(password_hash) = 32),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, uid, revision),
    FOREIGN KEY (entity_id, uid) REFERENCES wallet_users (entity_id, uid)
);
CREATE TRIGGER wallet_login_credentials_clock BEFORE INSERT ON wallet_login_credentials
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER wallet_login_credentials_version BEFORE INSERT ON wallet_login_credentials
    FOR EACH ROW EXECUTE FUNCTION wallet_append_version('revision', 'entity_id', 'uid');
CREATE TRIGGER wallet_login_credentials_facts BEFORE UPDATE OR DELETE ON wallet_login_credentials
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TABLE wallet_fund_passwords (
    entity_id text NOT NULL,
    uid text NOT NULL,
    revision bigint NOT NULL CHECK (revision > 0),
    algorithm text NOT NULL CHECK (algorithm = 'ARGON2ID'),
    memory_kib integer NOT NULL CHECK (memory_kib BETWEEN 19456 AND 1048576),
    iterations integer NOT NULL CHECK (iterations BETWEEN 1 AND 16),
    parallelism integer NOT NULL CHECK (parallelism BETWEEN 1 AND 16),
    salt bytea NOT NULL CHECK (octet_length(salt) BETWEEN 16 AND 64),
    password_hash bytea NOT NULL CHECK (octet_length(password_hash) = 32),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, uid, revision),
    FOREIGN KEY (entity_id, uid) REFERENCES wallet_users (entity_id, uid)
);
CREATE TRIGGER wallet_fund_passwords_clock BEFORE INSERT ON wallet_fund_passwords
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER wallet_fund_passwords_version BEFORE INSERT ON wallet_fund_passwords
    FOR EACH ROW EXECUTE FUNCTION wallet_append_version('revision', 'entity_id', 'uid');
CREATE TRIGGER wallet_fund_passwords_facts BEFORE UPDATE OR DELETE ON wallet_fund_passwords
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- Registration writes the user and its first credential in one transaction.
ALTER TABLE wallet_users
    ADD CONSTRAINT wallet_users_login FOREIGN KEY (entity_id, uid, login_revision)
        REFERENCES wallet_login_credentials (entity_id, uid, revision) DEFERRABLE INITIALLY DEFERRED,
    ADD CONSTRAINT wallet_users_fund FOREIGN KEY (entity_id, uid, fund_revision)
        REFERENCES wallet_fund_passwords (entity_id, uid, revision);

CREATE TABLE wallet_totp_factors (
    entity_id text NOT NULL,
    factor_id text NOT NULL CHECK (factor_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    uid text NOT NULL,
    secret_cipher bytea NOT NULL CHECK (octet_length(secret_cipher) BETWEEN 29 AND 1024),
    secret_key_version integer NOT NULL CHECK (secret_key_version > 0),
    status text NOT NULL DEFAULT 'ENROLLING' CHECK (status IN ('ENROLLING', 'ACTIVE', 'RETIRED')),
    -- The last 30 second window that was accepted.
    last_step bigint NOT NULL DEFAULT 0 CHECK (last_step >= 0),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    status_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, factor_id),
    FOREIGN KEY (entity_id, uid) REFERENCES wallet_users (entity_id, uid),
    -- An active factor has proved itself with one accepted code.
    CONSTRAINT wallet_totp_proved CHECK (status <> 'ACTIVE' OR last_step > 0)
);

CREATE UNIQUE INDEX wallet_totp_one_active ON wallet_totp_factors (entity_id, uid) WHERE status = 'ACTIVE';
CREATE UNIQUE INDEX wallet_totp_one_enrolling ON wallet_totp_factors (entity_id, uid) WHERE status = 'ENROLLING';
CREATE TRIGGER wallet_totp_factors_clock BEFORE INSERT OR UPDATE ON wallet_totp_factors
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', '+status_at');
CREATE TRIGGER wallet_totp_factors_columns BEFORE UPDATE OR DELETE ON wallet_totp_factors
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('status', 'last_step', 'status_at');
CREATE TRIGGER wallet_totp_factors_state BEFORE INSERT OR UPDATE ON wallet_totp_factors
    FOR EACH ROW EXECUTE FUNCTION wallet_state('status', 'ENROLLING',
        'ENROLLING>ACTIVE', 'ENROLLING>RETIRED', 'ACTIVE>RETIRED');

-- One window, one use. Two requests with the same code: the second one waits for
-- the row and then finds the window already taken.
-- +goose StatementBegin
CREATE FUNCTION wallet_totp_step() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.last_step <= OLD.last_step OR OLD.status = 'RETIRED' THEN
        RAISE EXCEPTION 'this code was already used' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER wallet_totp_factors_step BEFORE UPDATE OF last_step ON wallet_totp_factors
    FOR EACH ROW EXECUTE FUNCTION wallet_totp_step();

CREATE TABLE wallet_email_tokens (
    token_hash bytea PRIMARY KEY CHECK (octet_length(token_hash) = 32),
    entity_id text NOT NULL,
    uid text NOT NULL,
    purpose text NOT NULL CHECK (purpose IN ('VERIFY_EMAIL', 'RESET_PASSWORD', 'CHANGE_EMAIL', 'VERIFY_BENEFICIARY', 'RECOVERY')),
    -- The change or beneficiary request this link confirms.
    subject_id text CHECK (subject_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    target_email_hmac bytea NOT NULL CHECK (octet_length(target_email_hmac) = 32),
    target_email_hmac_key_version integer NOT NULL CHECK (target_email_hmac_key_version > 0),
    identity_revision bigint NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL,
    consumed_at timestamptz,
    voided_at timestamptz,
    FOREIGN KEY (entity_id, uid) REFERENCES wallet_users (entity_id, uid),
    CONSTRAINT wallet_token_life CHECK (expires_at > created_at AND expires_at <= created_at + interval '24 hours'),
    CONSTRAINT wallet_token_end CHECK (num_nonnulls(consumed_at, voided_at) <= 1),
    CONSTRAINT wallet_token_subject CHECK ((purpose IN ('CHANGE_EMAIL', 'VERIFY_BENEFICIARY')) = (subject_id IS NOT NULL))
);

CREATE INDEX wallet_email_tokens_open ON wallet_email_tokens (entity_id, uid, purpose, created_at DESC)
    WHERE consumed_at IS NULL AND voided_at IS NULL;
CREATE TRIGGER wallet_email_tokens_clock BEFORE INSERT OR UPDATE ON wallet_email_tokens
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', 'consumed_at', 'voided_at');
CREATE TRIGGER wallet_email_tokens_columns BEFORE UPDATE OR DELETE ON wallet_email_tokens
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('consumed_at', 'voided_at');
CREATE TRIGGER wallet_email_tokens_once_consumed_at BEFORE UPDATE OF consumed_at ON wallet_email_tokens
    FOR EACH ROW WHEN (OLD.consumed_at IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_email_tokens_once_voided_at BEFORE UPDATE OF voided_at ON wallet_email_tokens
    FOR EACH ROW WHEN (OLD.voided_at IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_email_tokens_issue BEFORE INSERT ON wallet_email_tokens
    FOR EACH ROW EXECUTE FUNCTION wallet_current_identity();
CREATE TRIGGER wallet_email_tokens_use BEFORE UPDATE OF consumed_at ON wallet_email_tokens
    FOR EACH ROW WHEN (NEW.consumed_at IS NOT NULL) EXECUTE FUNCTION wallet_current_identity();
CREATE TRIGGER wallet_email_tokens_expiry BEFORE UPDATE OF consumed_at ON wallet_email_tokens
    FOR EACH ROW WHEN (NEW.consumed_at IS NOT NULL) EXECUTE FUNCTION wallet_unexpired();

CREATE TABLE wallet_email_changes (
    entity_id text NOT NULL,
    change_id text NOT NULL CHECK (change_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    uid text NOT NULL,
    old_email_hmac bytea NOT NULL CHECK (octet_length(old_email_hmac) = 32),
    old_email_hmac_key_version integer NOT NULL CHECK (old_email_hmac_key_version > 0),
    new_email_cipher bytea NOT NULL CHECK (octet_length(new_email_cipher) BETWEEN 29 AND 1024),
    new_email_key_version integer NOT NULL CHECK (new_email_key_version > 0),
    new_email_hmac bytea NOT NULL CHECK (octet_length(new_email_hmac) = 32),
    new_email_hmac_key_version integer NOT NULL CHECK (new_email_hmac_key_version > 0),
    -- Written while the address is still at hand. The user gets it with the address.
    new_email_masked text NOT NULL CHECK (new_email_masked ~ '^[!-?A-~]?[*]{3}@[a-z0-9.-]{1,253}$'),
    -- False when the old address was never verified.
    old_required boolean NOT NULL,
    -- Each one needs the used link that went to that address.
    old_confirmed_at timestamptz,
    new_confirmed_at timestamptz,
    status text NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'COMPLETED', 'EXPIRED', 'CANCELLED')),
    identity_revision bigint NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    status_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (entity_id, change_id),
    FOREIGN KEY (entity_id, uid) REFERENCES wallet_users (entity_id, uid),
    -- Digests made with two keys always differ, also for one address.
    CONSTRAINT wallet_email_change_differs CHECK (old_email_hmac <> new_email_hmac AND old_email_hmac_key_version = new_email_hmac_key_version),
    CONSTRAINT wallet_email_change_life CHECK (expires_at > created_at),
    CONSTRAINT wallet_email_change_confirmed CHECK (status <> 'COMPLETED' OR
        (new_confirmed_at IS NOT NULL AND (old_confirmed_at IS NOT NULL OR NOT old_required)))
);

CREATE UNIQUE INDEX wallet_email_change_pending ON wallet_email_changes (entity_id, uid) WHERE status = 'PENDING';
-- The finished change that a new address needs.
CREATE INDEX wallet_email_changes_user ON wallet_email_changes (entity_id, uid);
-- Whether the old address must agree is a fact of the account, not a choice.
-- +goose StatementBegin
CREATE FUNCTION wallet_email_change_source() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (
        SELECT FROM wallet_users u WHERE u.entity_id = NEW.entity_id AND u.uid = NEW.uid
          AND u.email_hmac = NEW.old_email_hmac AND u.email_hmac_key_version = NEW.old_email_hmac_key_version AND NEW.old_required = (u.email_verified_at IS NOT NULL)
    ) THEN
        RAISE EXCEPTION 'the old address does not belong to this user' USING ERRCODE = 'LP014';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION wallet_email_change_proof() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    old_side boolean := NEW.old_confirmed_at IS NOT NULL AND (TG_OP = 'INSERT' OR OLD.old_confirmed_at IS NULL);
    new_side boolean := NEW.new_confirmed_at IS NOT NULL AND (TG_OP = 'INSERT' OR OLD.new_confirmed_at IS NULL);
    used bytea[] := ARRAY(SELECT k.target_email_hmac FROM wallet_email_tokens k WHERE k.entity_id = NEW.entity_id AND k.uid = NEW.uid
        AND k.purpose = 'CHANGE_EMAIL' AND k.subject_id = NEW.change_id AND k.identity_revision = NEW.identity_revision AND k.consumed_at IS NOT NULL);
BEGIN
    IF old_side AND NEW.old_email_hmac <> ALL (used) OR new_side AND NEW.new_email_hmac <> ALL (used) THEN
        RAISE EXCEPTION 'no used link confirms this address' USING ERRCODE = 'LP014';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- A link goes to the address of its user, or to one of the two addresses of the
-- change that is still open.
-- +goose StatementBegin
CREATE FUNCTION wallet_token_target() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.purpose = 'CHANGE_EMAIL' AND NOT EXISTS (
        SELECT FROM wallet_email_changes c WHERE c.entity_id = NEW.entity_id AND c.uid = NEW.uid AND c.change_id = NEW.subject_id AND c.status = 'PENDING'
          AND (NEW.target_email_hmac, NEW.target_email_hmac_key_version) IN ((c.old_email_hmac, c.old_email_hmac_key_version), (c.new_email_hmac, c.new_email_hmac_key_version))
    ) OR NEW.purpose <> 'CHANGE_EMAIL' AND NOT EXISTS (
        SELECT FROM wallet_users u WHERE u.entity_id = NEW.entity_id AND u.uid = NEW.uid
          AND (NEW.target_email_hmac, NEW.target_email_hmac_key_version) = (u.email_hmac, u.email_hmac_key_version)
    ) THEN
        RAISE EXCEPTION 'the link would go to another address' USING ERRCODE = 'LP014';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER wallet_email_tokens_target BEFORE INSERT ON wallet_email_tokens
    FOR EACH ROW EXECUTE FUNCTION wallet_token_target();

CREATE TRIGGER wallet_email_changes_proof BEFORE INSERT OR UPDATE OF old_confirmed_at, new_confirmed_at ON wallet_email_changes
    FOR EACH ROW EXECUTE FUNCTION wallet_email_change_proof();
CREATE TRIGGER wallet_email_changes_clock BEFORE INSERT OR UPDATE ON wallet_email_changes
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', 'old_confirmed_at', 'new_confirmed_at', '+status_at');
CREATE TRIGGER wallet_email_changes_columns BEFORE UPDATE OR DELETE ON wallet_email_changes
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('old_confirmed_at', 'new_confirmed_at', 'status', 'status_at');
CREATE TRIGGER wallet_email_changes_once_old_confirmed_at BEFORE UPDATE OF old_confirmed_at ON wallet_email_changes
    FOR EACH ROW WHEN (OLD.old_confirmed_at IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_email_changes_once_new_confirmed_at BEFORE UPDATE OF new_confirmed_at ON wallet_email_changes
    FOR EACH ROW WHEN (OLD.new_confirmed_at IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_email_changes_state BEFORE INSERT OR UPDATE ON wallet_email_changes
    FOR EACH ROW EXECUTE FUNCTION wallet_state('status', 'PENDING',
        'PENDING>COMPLETED', 'PENDING>EXPIRED', 'PENDING>CANCELLED');
CREATE TRIGGER wallet_email_changes_open BEFORE INSERT ON wallet_email_changes
    FOR EACH ROW EXECUTE FUNCTION wallet_current_identity();
CREATE TRIGGER wallet_email_changes_source BEFORE INSERT ON wallet_email_changes
    FOR EACH ROW EXECUTE FUNCTION wallet_email_change_source();
CREATE TRIGGER wallet_email_changes_use BEFORE UPDATE OF status ON wallet_email_changes
    FOR EACH ROW WHEN (OLD.status = 'PENDING' AND NEW.status = 'COMPLETED') EXECUTE FUNCTION wallet_current_identity();
CREATE TRIGGER wallet_email_changes_expiry BEFORE UPDATE ON wallet_email_changes
    FOR EACH ROW WHEN (NEW.status IN ('PENDING', 'COMPLETED')) EXECUTE FUNCTION wallet_unexpired();

-- Revisions only grow. Whatever proves who the customer is, and whether the
-- account may be used, also ends every session and link issued before. A new
-- address needs its finished change, a verified one the used link that went there.
-- +goose StatementBegin
CREATE FUNCTION wallet_user_security() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.email_verified_at IS NOT NULL THEN
            RAISE EXCEPTION 'nobody has verified this address' USING ERRCODE = 'LP013';
        END IF;
        RETURN NEW;
    END IF;
    IF wallet_rotates(to_jsonb(OLD), to_jsonb(NEW)) THEN
        RETURN NEW;
    END IF;
    IF NEW.identity_revision < OLD.identity_revision OR NEW.login_revision < OLD.login_revision
       OR coalesce(NEW.fund_revision, 0) < coalesce(OLD.fund_revision, 0) THEN
        RAISE EXCEPTION 'a credential cannot return to an older revision' USING ERRCODE = 'LP013';
    END IF;
    IF (NEW.login_revision <> OLD.login_revision OR (NEW.email_hmac, NEW.email_hmac_key_version) <> (OLD.email_hmac, OLD.email_hmac_key_version)
        OR NEW.fund_revision <> OLD.fund_revision OR NEW.status <> OLD.status) AND NEW.identity_revision = OLD.identity_revision THEN
        RAISE EXCEPTION 'a credential change must end older sessions' USING ERRCODE = 'LP013';
    END IF;
    -- The sealed address counts as well: the mails go there. So does what the staff see.
    IF (NEW.email_hmac, NEW.email_hmac_key_version, NEW.email_cipher, NEW.email_key_version, NEW.email_masked)
        <> (OLD.email_hmac, OLD.email_hmac_key_version, OLD.email_cipher, OLD.email_key_version, OLD.email_masked) AND NOT EXISTS (
        SELECT FROM wallet_email_changes c WHERE c.entity_id = NEW.entity_id AND c.uid = NEW.uid
          AND c.status = 'COMPLETED' AND c.identity_revision = OLD.identity_revision
          AND c.old_email_hmac = OLD.email_hmac AND c.new_email_hmac = NEW.email_hmac
          AND c.new_email_hmac_key_version = NEW.email_hmac_key_version
          AND c.new_email_cipher = NEW.email_cipher AND c.new_email_key_version = NEW.email_key_version
          AND c.new_email_masked = NEW.email_masked
    ) THEN
        RAISE EXCEPTION 'the new address is not confirmed' USING ERRCODE = 'LP013';
    END IF;
    -- The confirmed new address above is verified by its own link.
    IF OLD.email_verified_at IS NULL AND NEW.email_verified_at IS NOT NULL AND NEW.email_hmac = OLD.email_hmac AND NOT EXISTS (
        SELECT FROM wallet_email_tokens k WHERE k.entity_id = NEW.entity_id AND k.uid = NEW.uid AND k.purpose IN ('VERIFY_EMAIL', 'RESET_PASSWORD')
          AND k.consumed_at IS NOT NULL AND k.identity_revision = OLD.identity_revision AND k.target_email_hmac = OLD.email_hmac
    ) THEN
        RAISE EXCEPTION 'nobody has verified this address' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER wallet_users_clock BEFORE INSERT OR UPDATE ON wallet_users
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('registered_at', 'email_verified_at');
CREATE TRIGGER wallet_users_columns BEFORE UPDATE OR DELETE ON wallet_users
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('email_cipher', 'email_key_version', 'email_hmac', 'email_hmac_key_version', 'email_masked', 'email_verified_at', 'locale', 'status', 'identity_revision', 'login_revision', 'fund_revision');
CREATE TRIGGER wallet_users_once_email_verified_at BEFORE UPDATE OF email_verified_at ON wallet_users
    FOR EACH ROW WHEN (OLD.email_verified_at IS NOT NULL AND NEW.email_hmac = OLD.email_hmac) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_users_security BEFORE INSERT OR UPDATE ON wallet_users
    FOR EACH ROW EXECUTE FUNCTION wallet_user_security();

CREATE TABLE wallet_sessions (
    session_hash bytea PRIMARY KEY CHECK (octet_length(session_hash) = 32),
    entity_id text NOT NULL,
    uid text NOT NULL,
    csrf_hash bytea NOT NULL CHECK (octet_length(csrf_hash) = 32),
    scope text NOT NULL CHECK (scope IN ('FULL', 'RECOVERY')),
    identity_revision bigint NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    seen_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    FOREIGN KEY (entity_id, uid) REFERENCES wallet_users (entity_id, uid),
    CONSTRAINT wallet_session_secrets CHECK (session_hash <> csrf_hash),
    CONSTRAINT wallet_session_life CHECK (expires_at > created_at AND expires_at <= created_at + interval '30 days')
);

CREATE INDEX wallet_sessions_live ON wallet_sessions (entity_id, uid) WHERE revoked_at IS NULL;
CREATE TRIGGER wallet_sessions_clock BEFORE INSERT OR UPDATE ON wallet_sessions
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', '+seen_at', 'revoked_at');
CREATE TRIGGER wallet_sessions_columns BEFORE UPDATE OR DELETE ON wallet_sessions
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('seen_at', 'revoked_at');
CREATE TRIGGER wallet_sessions_once_revoked_at BEFORE UPDATE OF revoked_at ON wallet_sessions
    FOR EACH ROW WHEN (OLD.revoked_at IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_sessions_open BEFORE INSERT ON wallet_sessions
    FOR EACH ROW EXECUTE FUNCTION wallet_current_identity();

-- A browser in which this customer has signed in. Others can use up the guesses
-- of an address everywhere else, but not in here.
CREATE TABLE wallet_devices (
    device_hash bytea PRIMARY KEY CHECK (octet_length(device_hash) = 32),
    entity_id text NOT NULL,
    uid text NOT NULL,
    identity_revision bigint NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL,
    FOREIGN KEY (entity_id, uid) REFERENCES wallet_users (entity_id, uid),
    CONSTRAINT wallet_device_life CHECK (expires_at > created_at AND expires_at <= created_at + interval '180 days')
);

CREATE INDEX wallet_devices_user ON wallet_devices (entity_id, uid);
CREATE TRIGGER wallet_devices_clock BEFORE INSERT ON wallet_devices
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER wallet_devices_facts BEFORE UPDATE OR DELETE ON wallet_devices
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER wallet_devices_open BEFORE INSERT ON wallet_devices
    FOR EACH ROW EXECUTE FUNCTION wallet_current_identity();

CREATE TABLE wallet_security_cooldowns (
    entity_id text NOT NULL,
    cooldown_id text NOT NULL CHECK (cooldown_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    uid text NOT NULL,
    reason text NOT NULL CHECK (reason IN (
        'LOGIN_PASSWORD_RESET', 'LOGIN_PASSWORD_CHANGED', 'FUND_PASSWORD_CHANGED', 'EMAIL_CHANGED', 'TOTP_CHANGED', 'RECOVERY')),
    -- Withdrawals are blocked until created_at plus this many hours.
    hours integer NOT NULL CHECK (hours BETWEEN 24 AND 720),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, cooldown_id),
    FOREIGN KEY (entity_id, uid) REFERENCES wallet_users (entity_id, uid)
);

CREATE INDEX wallet_cooldowns_recent ON wallet_security_cooldowns (entity_id, uid, created_at DESC);
CREATE TRIGGER wallet_security_cooldowns_clock BEFORE INSERT ON wallet_security_cooldowns
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER wallet_security_cooldowns_facts BEFORE UPDATE OR DELETE ON wallet_security_cooldowns
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TABLE wallet_security_events (
    event_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    -- Absent for an address that is not registered.
    uid text,
    kind text NOT NULL CHECK (kind ~ '^[A-Z][A-Z0-9_]{0,63}$'),
    succeeded boolean NOT NULL,
    reason_code text NOT NULL DEFAULT '' CHECK (reason_code ~ '^([A-Z][A-Z0-9_]{0,63})?$'),
    email_hmac bytea CHECK (octet_length(email_hmac) = 32),
    email_hmac_key_version integer CHECK (email_hmac_key_version > 0),
    ip_hmac bytea CHECK (octet_length(ip_hmac) = 32),
    ip_hmac_key_version integer CHECK (ip_hmac_key_version > 0),
    request_id text NOT NULL CHECK (request_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (entity_id, uid) REFERENCES wallet_users (entity_id, uid),
    CONSTRAINT wallet_event_digest_keys CHECK ((email_hmac IS NULL) = (email_hmac_key_version IS NULL) AND (ip_hmac IS NULL) = (ip_hmac_key_version IS NULL))
);

CREATE INDEX wallet_security_events_user ON wallet_security_events (entity_id, uid, event_id DESC);
CREATE TRIGGER wallet_security_events_clock BEFORE INSERT ON wallet_security_events
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER wallet_security_events_facts BEFORE UPDATE OR DELETE ON wallet_security_events
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TABLE wallet_login_guards (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    -- PAIR is one address from one source. PROOF counts the guesses of whoever
    -- already has the password or a session. CODE and FUND count the looks at a
    -- second secret, whatever becomes of the identity. NUMBER counts requests under a
    -- number that has other content, WITHDRAWAL_NUMBER those of withdrawals, and TARGET_TOKEN
    -- links for another payout target.
    -- The rest counts mails.
    kind text NOT NULL CHECK (kind IN ('EMAIL', 'PAIR', 'IP', 'PROOF', 'CODE', 'CODE_DAY', 'FUND', 'FUND_DAY', 'SIGNUP', 'MAIL', 'FORGOT', 'FORGOT_DAY', 'FORGOT_PAIR', 'NOTICE_DAY',
        'NUMBER', 'NUMBER_DAY', 'WITHDRAWAL_NUMBER', 'WITHDRAWAL_NUMBER_DAY', 'TARGET_TOKEN', 'TARGET_TOKEN_DAY', 'TARGET_MAIL', 'TARGET_MAIL_DAY')),
    subject_hmac bytea NOT NULL CHECK (octet_length(subject_hmac) = 32),
    subject_hmac_key_version integer NOT NULL CHECK (subject_hmac_key_version > 0),
    failures integer NOT NULL DEFAULT 0 CHECK (failures >= 0),
    window_from timestamptz NOT NULL DEFAULT clock_timestamp(),
    locked_until timestamptz,
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, kind, subject_hmac)
);

-- A correct password does not shorten a lock that is still running.
-- +goose StatementBegin
CREATE FUNCTION wallet_lock_held() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.locked_until > clock_timestamp() AND (NEW.locked_until IS NULL OR NEW.locked_until < OLD.locked_until) THEN
        RAISE EXCEPTION 'the login lock is still running' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER wallet_login_guards_clock BEFORE INSERT OR UPDATE ON wallet_login_guards
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('window_from', '+updated_at');
CREATE TRIGGER wallet_login_guards_columns BEFORE UPDATE OR DELETE ON wallet_login_guards
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('failures', 'window_from', 'locked_until', 'updated_at');
CREATE TRIGGER wallet_login_guards_held BEFORE UPDATE ON wallet_login_guards
    FOR EACH ROW EXECUTE FUNCTION wallet_lock_held();

CREATE TABLE wallet_recoveries (
    entity_id text NOT NULL,
    recovery_id text NOT NULL CHECK (recovery_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    uid text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('LOST_TOTP', 'LOST_FUND_PASSWORD')),
    status text NOT NULL DEFAULT 'PENDING_REVIEW' CHECK (status IN ('PENDING_REVIEW', 'APPROVED', 'REJECTED')),
    -- The identity document. 00039 adds the reference to its attachment.
    attachment_id text,
    -- The replacement password. It takes effect only with the approval.
    fund_revision bigint,
    identity_revision bigint NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    -- Permanent numbers of the staff, in one spelling only. A request that ends
    -- by itself was decided by the system.
    reviewed_by text CHECK (reviewed_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    reviewed_at timestamptz,
    review_reason text NOT NULL DEFAULT '' CHECK (length(review_reason) <= 500),
    -- The request of the first person, and the version that he compared the
    -- document with. 00039 adds the reference to it. How many versions of the
    -- customer had passed the internal review by then says later whether another one has.
    review_request text CHECK (review_request ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    review_application text CHECK (review_application ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    review_version bigint CHECK (review_version > 0),
    review_approvals bigint CHECK (review_approvals > 0),
    decided_by text CHECK (decided_by ~ '^(system:)?[a-z0-9][a-z0-9_.-]{0,119}$'),
    decided_at timestamptz,
    reason text NOT NULL DEFAULT '' CHECK (length(reason) <= 500),
    PRIMARY KEY (entity_id, recovery_id),
    FOREIGN KEY (entity_id, uid) REFERENCES wallet_users (entity_id, uid),
    FOREIGN KEY (entity_id, uid, fund_revision) REFERENCES wallet_fund_passwords (entity_id, uid, revision),
    CONSTRAINT wallet_recovery_evidence CHECK (
        (kind = 'LOST_TOTP') = (attachment_id IS NOT NULL) AND (kind = 'LOST_FUND_PASSWORD') = (fund_revision IS NOT NULL)),
    CONSTRAINT wallet_recovery_review CHECK (num_nonnulls(reviewed_by, reviewed_at, review_request) IN (0, 3) AND (reviewed_by IS NULL) = (btrim(review_reason) = '')),
    CONSTRAINT wallet_recovery_compared CHECK (num_nonnulls(review_application, review_version, review_approvals) = CASE WHEN reviewed_by IS NOT NULL AND kind = 'LOST_TOTP' THEN 3 ELSE 0 END),
    CONSTRAINT wallet_recovery_decision CHECK (
        CASE status WHEN 'PENDING_REVIEW' THEN num_nonnulls(decided_by, decided_at) = 0 ELSE num_nonnulls(decided_by, decided_at) = 2 END),
    -- Two people release an account. One is enough to refuse. Each has a reason.
    CONSTRAINT wallet_recovery_two_people CHECK (status <> 'APPROVED' OR coalesce(reviewed_by <> decided_by, false)),
    CONSTRAINT wallet_recovery_reason CHECK (status = 'PENDING_REVIEW' OR btrim(reason) <> ''),
    -- Whoever lost something long ago may be somebody else by now.
    CONSTRAINT wallet_recovery_in_time CHECK (status <> 'APPROVED' OR decided_at < created_at + interval '168 hours')
);

CREATE UNIQUE INDEX wallet_recovery_pending ON wallet_recoveries (entity_id, uid) WHERE status = 'PENDING_REVIEW';
CREATE INDEX wallet_recoveries_attachment ON wallet_recoveries (entity_id, attachment_id) WHERE attachment_id IS NOT NULL;
CREATE TRIGGER wallet_recoveries_clock BEFORE INSERT OR UPDATE ON wallet_recoveries
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', 'reviewed_at', 'decided_at');
CREATE TRIGGER wallet_recoveries_columns BEFORE UPDATE OR DELETE ON wallet_recoveries
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('status', 'reviewed_by', 'reviewed_at', 'review_reason', 'review_request', 'review_application', 'review_version', 'review_approvals', 'decided_by', 'decided_at', 'reason');
-- Another agreement replaces one that does not hold any more. It has a request of
-- its own, and leaves the decision to somebody else.
CREATE TRIGGER wallet_recoveries_once_reviewed_by BEFORE UPDATE OF reviewed_by, reviewed_at, review_reason, review_request, review_application, review_version, review_approvals ON wallet_recoveries
    FOR EACH ROW WHEN (OLD.reviewed_by IS NOT NULL AND (NEW.status <> 'PENDING_REVIEW' OR NEW.review_request IS NOT DISTINCT FROM OLD.review_request)) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_recoveries_once_decided_by BEFORE UPDATE OF decided_by ON wallet_recoveries
    FOR EACH ROW WHEN (OLD.decided_by IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_recoveries_state BEFORE INSERT OR UPDATE ON wallet_recoveries
    FOR EACH ROW EXECUTE FUNCTION wallet_state('status', 'PENDING_REVIEW',
        'PENDING_REVIEW>APPROVED', 'PENDING_REVIEW>REJECTED');
CREATE TRIGGER wallet_recoveries_open BEFORE INSERT ON wallet_recoveries
    FOR EACH ROW EXECUTE FUNCTION wallet_current_identity();
CREATE TRIGGER wallet_recoveries_use BEFORE UPDATE OF status ON wallet_recoveries
    FOR EACH ROW WHEN (OLD.status = 'PENDING_REVIEW' AND NEW.status = 'APPROVED') EXECUTE FUNCTION wallet_current_identity();

-- Agreements that no second person has carried out. Each request still gets the
-- answer that it got at first.
CREATE TABLE wallet_recovery_lapses (
    entity_id text NOT NULL,
    review_request text NOT NULL CHECK (review_request ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    recovery_id text NOT NULL,
    reviewed_by text NOT NULL CHECK (reviewed_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    reviewed_at timestamptz NOT NULL,
    review_reason text NOT NULL CHECK (length(review_reason) <= 500),
    review_application text CHECK (review_application ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    review_version bigint CHECK (review_version > 0),
    lapsed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, review_request),
    FOREIGN KEY (entity_id, recovery_id) REFERENCES wallet_recoveries (entity_id, recovery_id)
);
CREATE TRIGGER wallet_recovery_lapses_clock BEFORE INSERT ON wallet_recovery_lapses
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('lapsed_at');
CREATE TRIGGER wallet_recovery_lapses_direct BEFORE INSERT ON wallet_recovery_lapses
    FOR EACH ROW EXECUTE FUNCTION wallet_direct();
CREATE TRIGGER wallet_recovery_lapses_facts BEFORE UPDATE OR DELETE ON wallet_recovery_lapses
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
-- +goose StatementBegin
CREATE FUNCTION wallet_recovery_lapse() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO wallet_recovery_lapses (entity_id, review_request, recovery_id, reviewed_by, reviewed_at, review_reason, review_application, review_version)
    VALUES (OLD.entity_id, OLD.review_request, OLD.recovery_id, OLD.reviewed_by, OLD.reviewed_at, OLD.review_reason, OLD.review_application, OLD.review_version);
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER wallet_recoveries_lapse AFTER UPDATE ON wallet_recoveries
    FOR EACH ROW WHEN (OLD.review_request IS DISTINCT FROM NEW.review_request AND OLD.review_request IS NOT NULL) EXECUTE FUNCTION wallet_recovery_lapse();

CREATE TABLE wallet_mail_outbox (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    mail_id text NOT NULL CHECK (mail_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    uid text,
    idempotency_key text NOT NULL CHECK (idempotency_key ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    template text NOT NULL CHECK (template ~ '^[a-z][A-Za-z0-9.]{0,63}$'),
    -- Keyed digest of recipient, template and body. The same key with other
    -- content is a conflict, not a repeat.
    payload_hmac bytea NOT NULL CHECK (octet_length(payload_hmac) = 32),
    payload_hmac_key_version integer NOT NULL CHECK (payload_hmac_key_version > 0),
    payload_cipher bytea NOT NULL CHECK (octet_length(payload_cipher) BETWEEN 29 AND 65536),
    payload_key_version integer NOT NULL CHECK (payload_key_version > 0),
    status text NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'SENDING', 'SENT', 'FAILED')),
    attempts integer NOT NULL DEFAULT 0,
    max_attempts integer NOT NULL CHECK (max_attempts BETWEEN 1 AND 20),
    due_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    lease_owner text CHECK (lease_owner ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    lease_until timestamptz,
    last_error text NOT NULL DEFAULT '' CHECK (last_error ~ '^([A-Z][A-Z0-9_]{0,63})?$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    status_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, mail_id),
    CONSTRAINT wallet_mail_once UNIQUE (entity_id, idempotency_key),
    FOREIGN KEY (entity_id, uid) REFERENCES wallet_users (entity_id, uid),
    CONSTRAINT wallet_mail_attempts CHECK (attempts BETWEEN 0 AND max_attempts),
    CONSTRAINT wallet_mail_lease CHECK (num_nonnulls(lease_owner, lease_until) = CASE status WHEN 'SENDING' THEN 2 ELSE 0 END)
);

CREATE INDEX wallet_mail_due ON wallet_mail_outbox (due_at) WHERE status IN ('PENDING', 'SENDING');
CREATE TRIGGER wallet_mail_outbox_clock BEFORE INSERT OR UPDATE ON wallet_mail_outbox
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', '+status_at');
CREATE TRIGGER wallet_mail_outbox_columns BEFORE UPDATE OR DELETE ON wallet_mail_outbox
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('status', 'attempts', 'due_at', 'lease_owner', 'lease_until', 'last_error', 'status_at');
CREATE TRIGGER wallet_mail_outbox_state BEFORE INSERT OR UPDATE ON wallet_mail_outbox
    FOR EACH ROW EXECUTE FUNCTION wallet_state('status', 'PENDING',
        'PENDING>SENDING', 'PENDING>FAILED', 'SENDING>PENDING', 'SENDING>SENT', 'SENDING>FAILED');
CREATE TRIGGER wallet_mail_outbox_lease BEFORE UPDATE ON wallet_mail_outbox
    FOR EACH ROW EXECUTE FUNCTION wallet_lease();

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
LOCK TABLE wallet_key_versions, wallet_rekeys, wallet_users, wallet_login_credentials, wallet_fund_passwords, wallet_totp_factors, wallet_email_tokens, wallet_email_changes, wallet_sessions, wallet_devices, wallet_security_cooldowns, wallet_security_events, wallet_login_guards, wallet_recoveries, wallet_recovery_lapses, wallet_mail_outbox IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
DECLARE
    kept text;
    live boolean;
BEGIN
    FOREACH kept IN ARRAY ARRAY['wallet_key_versions', 'wallet_rekeys', 'wallet_users', 'wallet_login_credentials', 'wallet_fund_passwords', 'wallet_totp_factors', 'wallet_email_tokens', 'wallet_email_changes', 'wallet_sessions', 'wallet_devices', 'wallet_security_cooldowns', 'wallet_security_events', 'wallet_login_guards', 'wallet_recoveries', 'wallet_recovery_lapses', 'wallet_mail_outbox'] LOOP
        EXECUTE format('SELECT EXISTS (SELECT FROM %I)', kept) INTO live;
        IF live THEN
            RAISE EXCEPTION 'refusing to drop live wallet identities in %', kept USING ERRCODE = 'LP007';
        END IF;
    END LOOP;
END;
$$;
-- +goose StatementEnd
ALTER TABLE wallet_users DROP CONSTRAINT wallet_users_login, DROP CONSTRAINT wallet_users_fund;
DROP TABLE wallet_mail_outbox, wallet_recovery_lapses, wallet_recoveries, wallet_login_guards, wallet_security_events, wallet_security_cooldowns,
    wallet_devices, wallet_sessions, wallet_email_changes, wallet_email_tokens, wallet_totp_factors, wallet_fund_passwords,
    wallet_login_credentials, wallet_users, wallet_rekeys, wallet_key_versions;
DROP FUNCTION wallet_rotates(jsonb, jsonb), wallet_direct(), wallet_clock(), wallet_columns(), wallet_once(), wallet_state(), wallet_append_version(), wallet_next_revision(), wallet_lease(), wallet_current_identity(), wallet_unexpired(), wallet_totp_step(), wallet_email_change_source(), wallet_email_change_proof(), wallet_token_target(), wallet_user_security(), wallet_lock_held(), wallet_recovery_lapse();
