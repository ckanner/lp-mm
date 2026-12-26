-- +goose Up
-- Results of the wallet's own reconciliation, the outside balances it compares
-- with, and the state of the channels. Nothing here computes a result. The
-- twelve institutional checks and their tables stay as they are.

-- The midnight that ends a business day in the zone of the accounts. Where the
-- clocks change it is not 24 hours after the one before.
-- +goose StatementBegin
CREATE FUNCTION wallet_day_end(day date, zone text) RETURNS timestamptz LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT (day + 1)::timestamp AT TIME ZONE zone;
$$;
-- +goose StatementEnd

-- The numbers that a round is judged by, as published. One that is not set allows
-- nothing: no balance is fresh enough, no line may wait, and no day can be closed.
CREATE TABLE wallet_recon_policies (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    -- There is one series. Its name is the key under which it is published.
    scope text NOT NULL DEFAULT 'WALLET' CHECK (scope = 'WALLET'),
    version bigint NOT NULL CHECK (version > 0),
    zone text NOT NULL CHECK (zone ~ '^(UTC|[A-Z][A-Za-z_]{1,31}(/[A-Z][A-Za-z0-9_+-]{1,31}){1,2})$'),
    -- How long after the end of a day its result may still change. The shortest day
    -- has 23 hours, and two days are never open at once.
    window_seconds integer CHECK (window_seconds BETWEEN 1 AND 82800),
    -- The oldest outside balance, and the oldest look at a channel, that count.
    statement_seconds integer CHECK (statement_seconds > 0),
    health_seconds integer CHECK (health_seconds > 0),
    -- How long the books may take to follow, for each reason that time can cure.
    kyt_pending_seconds integer CHECK (kyt_pending_seconds > 0),
    confirming_lag_seconds integer CHECK (confirming_lag_seconds > 0),
    payout_listed_seconds integer CHECK (payout_listed_seconds > 0),
    cost_listed_seconds integer CHECK (cost_listed_seconds > 0),
    return_listed_seconds integer CHECK (return_listed_seconds > 0),
    booked_ahead_seconds integer CHECK (booked_ahead_seconds > 0),
    platform_unclaimed_seconds integer CHECK (platform_unclaimed_seconds > 0),
    proposal_id text NOT NULL,
    requested_by text NOT NULL CHECK (requested_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    approved_by text NOT NULL CHECK (approved_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, version),
    UNIQUE (entity_id, version, zone),
    FOREIGN KEY (entity_id, proposal_id) REFERENCES wallet_policy_proposals (entity_id, proposal_id),
    CONSTRAINT wallet_recon_policy_two_people CHECK (requested_by <> approved_by)
);
-- PostgreSQL takes many a word for a zone with an offset of its own invention.
-- +goose StatementBegin
CREATE FUNCTION wallet_recon_zone() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_timezone_names z WHERE z.name = NEW.zone) THEN
        RAISE EXCEPTION 'nobody knows this time zone' USING ERRCODE = 'LP014';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER wallet_recon_policies_clock BEFORE INSERT ON wallet_recon_policies
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER wallet_recon_policies_lock BEFORE INSERT ON wallet_recon_policies
    FOR EACH ROW EXECUTE FUNCTION wallet_policy_alone('RECON_LIMITS', 'scope');
CREATE TRIGGER wallet_recon_policies_version BEFORE INSERT ON wallet_recon_policies
    FOR EACH ROW EXECUTE FUNCTION wallet_append_version('version', 'entity_id');
CREATE TRIGGER wallet_recon_policies_zone BEFORE INSERT ON wallet_recon_policies
    FOR EACH ROW EXECUTE FUNCTION wallet_recon_zone();
CREATE TRIGGER wallet_recon_policies_publish AFTER INSERT ON wallet_recon_policies
    FOR EACH ROW EXECUTE FUNCTION wallet_policy_publish('RECON_LIMITS', 'version', '', 'scope');
CREATE TRIGGER wallet_recon_policies_facts BEFORE UPDATE OR DELETE ON wallet_recon_policies
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- When the result of a day becomes final, and how old its last confirmation may be by
-- then. That was settled when the day ended. What is published later is for later days,
-- and a day that ended before, or in another zone, has no window.
-- +goose StatementBegin
CREATE FUNCTION wallet_recon_window(org text, day date, place text) RETURNS TABLE (closes_at timestamptz, statement interval) LANGUAGE sql STABLE AS $$
    SELECT wallet_day_end(day, place) + p.window_seconds * interval '1 second', p.statement_seconds * interval '1 second'
    FROM (SELECT * FROM wallet_recon_policies l WHERE l.entity_id = org AND l.created_at <= wallet_day_end(day, place) ORDER BY l.version DESC LIMIT 1) p
    WHERE p.zone = place;
$$;
-- +goose StatementEnd

-- What a bank or a custodian reported for one pool, whenever that changed. A vault
-- has its own row, whatever the custodian calls it: only HOT and COLD are mapped to
-- the books. Held money and money on its way out are part of the posted balance.
-- NULL says that the source does not report them, which is not the same as zero.
CREATE TABLE channel_balance_snapshots (
    snapshot_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    source text NOT NULL CHECK (source IN ('BANK', 'CUSTODY')),
    environment text NOT NULL,
    provider text NOT NULL,
    provider_account text NOT NULL,
    network text CHECK (network IN ('ERC20', 'TRC20', 'SOL')),
    currency text NOT NULL CHECK (currency IN ('USD', 'USDT', 'ETH', 'TRX', 'SOL')),
    vault text CHECK (vault ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    -- An overdrawn account is a fact as well.
    posted numeric NOT NULL CONSTRAINT channel_balance_snapshots_posted_amount CHECK (valid_wallet_amount(currency, abs(posted)) AND (posted >= 0 OR source = 'BANK')),
    held numeric CONSTRAINT channel_balance_snapshots_held_amount CHECK (held IS NULL OR valid_wallet_amount(currency, held)),
    in_transit numeric CONSTRAINT channel_balance_snapshots_in_transit_amount CHECK (in_transit IS NULL OR valid_wallet_amount(currency, in_transit)),
    -- The first cut that found this balance, and the response that says so.
    cut_no bigint NOT NULL CHECK (cut_no > 0),
    source_reference text NOT NULL CHECK (source_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    observed_at timestamptz NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT channel_snapshot_account FOREIGN KEY (entity_id, provider, environment, provider_account)
        REFERENCES channel_accounts (entity_id, provider, environment, provider_account),
    -- Dollars at the bank, and every other balance on its network in its vault.
    CONSTRAINT channel_snapshot_place CHECK (CASE source WHEN 'BANK' THEN num_nonnulls(network, vault) = 0 AND currency = 'USD'
        ELSE num_nulls(network, vault) = 0 AND currency IN ('USDT', CASE network WHEN 'ERC20' THEN 'ETH' WHEN 'TRC20' THEN 'TRX' ELSE 'SOL' END) END),
    CONSTRAINT channel_snapshot_time CHECK (observed_at < recorded_at + interval '5 minutes')
);

-- The current balance of each pool, and the last completely read cut that confirmed
-- it. A pool that the provider leaves out keeps its old time and grows stale; nobody
-- writes a zero for it. The cut before is kept by the database, because the step
-- between two cuts has to equal the lines that the later one has listed.
CREATE TABLE channel_balance_heads (
    entity_id text NOT NULL,
    environment text NOT NULL,
    provider text NOT NULL,
    provider_account text NOT NULL,
    network text CHECK (network IN ('ERC20', 'TRC20', 'SOL')),
    currency text NOT NULL CHECK (currency IN ('USD', 'USDT', 'ETH', 'TRX', 'SOL')),
    vault text CHECK (vault ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    snapshot_id bigint NOT NULL REFERENCES channel_balance_snapshots (snapshot_id),
    cut_no bigint NOT NULL CHECK (cut_no > 0),
    as_of timestamptz NOT NULL,
    prior_snapshot_id bigint REFERENCES channel_balance_snapshots (snapshot_id),
    prior_cut_no bigint CHECK (prior_cut_no > 0),
    prior_as_of timestamptz,
    confirmed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT channel_balance_head_pool UNIQUE NULLS NOT DISTINCT (entity_id, environment, provider, provider_account, network, currency, vault),
    FOREIGN KEY (entity_id, provider, environment, provider_account)
        REFERENCES channel_accounts (entity_id, provider, environment, provider_account),
    CONSTRAINT channel_balance_head_time CHECK (as_of < confirmed_at + interval '5 minutes')
);

-- A balance that did not change is no new fact, however often it is read. One that
-- comes back is.
-- +goose StatementBegin
CREATE FUNCTION channel_snapshot_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT FROM channel_balance_heads h JOIN channel_balance_snapshots s USING (snapshot_id)
        WHERE (h.entity_id, h.environment, h.provider, h.provider_account) = (NEW.entity_id, NEW.environment, NEW.provider, NEW.provider_account)
          AND (h.network, h.currency, h.vault) IS NOT DISTINCT FROM (NEW.network, NEW.currency, NEW.vault)
          AND (s.posted, s.held, s.in_transit) IS NOT DISTINCT FROM (NEW.posted, NEW.held, NEW.in_transit)) THEN
        RAISE EXCEPTION 'the balance has not changed' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
-- A balance that was read is the current one, or was not read at all.
-- +goose StatementBegin
CREATE FUNCTION channel_snapshot_current() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT FROM channel_balance_heads h WHERE h.snapshot_id = NEW.snapshot_id) THEN
        RAISE EXCEPTION 'a balance needs its head' USING ERRCODE = 'LP016';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER channel_balance_snapshots_changed BEFORE INSERT ON channel_balance_snapshots
    FOR EACH ROW EXECUTE FUNCTION channel_snapshot_changed();
CREATE TRIGGER channel_balance_snapshots_clock BEFORE INSERT ON channel_balance_snapshots
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('recorded_at');
CREATE CONSTRAINT TRIGGER channel_balance_snapshots_current AFTER INSERT ON channel_balance_snapshots
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION channel_snapshot_current();
CREATE TRIGGER channel_balance_snapshots_facts BEFORE UPDATE OR DELETE ON channel_balance_snapshots
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- +goose StatementBegin
CREATE FUNCTION channel_balance_moved() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    seen channel_balance_snapshots%ROWTYPE;
BEGIN
    IF TG_OP = 'INSERT' THEN
        NEW.prior_snapshot_id := NULL;
        NEW.prior_cut_no := NULL;
        NEW.prior_as_of := NULL;
    ELSIF NEW.cut_no <= OLD.cut_no OR NEW.as_of < OLD.as_of THEN
        RAISE EXCEPTION 'a later cut has been read' USING ERRCODE = 'LP013';
    ELSE
        NEW.prior_snapshot_id := OLD.snapshot_id;
        NEW.prior_cut_no := OLD.cut_no;
        NEW.prior_as_of := OLD.as_of;
    END IF;
    SELECT * INTO seen FROM channel_balance_snapshots s WHERE s.snapshot_id = NEW.snapshot_id;
    IF (seen.entity_id, seen.environment, seen.provider, seen.provider_account, seen.network, seen.currency, seen.vault)
        IS DISTINCT FROM (NEW.entity_id, NEW.environment, NEW.provider, NEW.provider_account, NEW.network, NEW.currency, NEW.vault) THEN
        RAISE EXCEPTION 'the balance is that of another pool' USING ERRCODE = 'LP014';
    END IF;
    -- An older balance does not become the current one again. It is read again.
    IF NEW.snapshot_id IS DISTINCT FROM NEW.prior_snapshot_id AND (seen.cut_no, seen.observed_at) <> (NEW.cut_no, NEW.as_of) THEN
        RAISE EXCEPTION 'the balance is that of another cut' USING ERRCODE = 'LP014';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER channel_balance_heads_clock BEFORE INSERT OR UPDATE ON channel_balance_heads
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('+confirmed_at');
CREATE TRIGGER channel_balance_heads_columns BEFORE UPDATE OR DELETE ON channel_balance_heads
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('snapshot_id', 'cut_no', 'as_of', 'prior_snapshot_id', 'prior_cut_no', 'prior_as_of', 'confirmed_at');
CREATE TRIGGER channel_balance_heads_moved BEFORE INSERT OR UPDATE ON channel_balance_heads
    FOR EACH ROW EXECUTE FUNCTION channel_balance_moved();

-- The first complete cut of an account after the end of a business day. Heads move on,
-- so without this row nobody could tell later which cut that was. Whoever completes a
-- cut writes it after the heads, and the database adds the pools.
CREATE TABLE channel_day_cuts (
    entity_id text NOT NULL,
    environment text NOT NULL,
    provider text NOT NULL,
    provider_account text NOT NULL,
    business_day date NOT NULL,
    zone text NOT NULL CHECK (zone ~ '^(UTC|[A-Z][A-Za-z_]{1,31}(/[A-Z][A-Za-z0-9_+-]{1,31}){1,2})$'),
    cut_no bigint NOT NULL CHECK (cut_no > 0),
    as_of timestamptz NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, environment, provider, provider_account, business_day),
    FOREIGN KEY (entity_id, provider, environment, provider_account)
        REFERENCES channel_accounts (entity_id, provider, environment, provider_account),
    CONSTRAINT channel_day_cut_after CHECK (as_of >= wallet_day_end(business_day, zone))
);
CREATE TABLE channel_day_cut_pools (
    entity_id text NOT NULL,
    environment text NOT NULL,
    provider text NOT NULL,
    provider_account text NOT NULL,
    business_day date NOT NULL,
    network text CHECK (network IN ('ERC20', 'TRC20', 'SOL')),
    currency text NOT NULL CHECK (currency IN ('USD', 'USDT', 'ETH', 'TRX', 'SOL')),
    vault text CHECK (vault ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    snapshot_id bigint NOT NULL REFERENCES channel_balance_snapshots (snapshot_id),
    prior_snapshot_id bigint REFERENCES channel_balance_snapshots (snapshot_id),
    prior_cut_no bigint CHECK (prior_cut_no > 0),
    CONSTRAINT channel_day_pool_once UNIQUE NULLS NOT DISTINCT (entity_id, environment, provider, provider_account, business_day, network, currency, vault),
    FOREIGN KEY (entity_id, environment, provider, provider_account, business_day)
        REFERENCES channel_day_cuts (entity_id, environment, provider, provider_account, business_day)
);
-- +goose StatementBegin
CREATE FUNCTION channel_day_cut_first() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    -- Before the first limits are published nobody knows when a day ends.
    IF NEW.zone IS DISTINCT FROM (SELECT p.zone FROM wallet_recon_policies p WHERE p.entity_id = NEW.entity_id ORDER BY p.version DESC LIMIT 1) THEN
        RAISE EXCEPTION 'this is not the time zone in force' USING ERRCODE = 'LP014';
    END IF;
    IF (SELECT count(*) FILTER (WHERE h.cut_no = NEW.cut_no) = 0 OR bool_or(h.cut_no > NEW.cut_no OR h.cut_no = NEW.cut_no AND h.as_of <> NEW.as_of) FROM channel_balance_heads h
        WHERE (h.entity_id, h.environment, h.provider, h.provider_account) = (NEW.entity_id, NEW.environment, NEW.provider, NEW.provider_account)) THEN
        RAISE EXCEPTION 'this is not the current cut' USING ERRCODE = 'LP014';
    END IF;
    IF EXISTS (SELECT FROM channel_balance_heads h
        WHERE (h.entity_id, h.environment, h.provider, h.provider_account) = (NEW.entity_id, NEW.environment, NEW.provider, NEW.provider_account)
          AND CASE WHEN h.cut_no = NEW.cut_no THEN h.prior_as_of ELSE h.as_of END >= wallet_day_end(NEW.business_day, NEW.zone)) THEN
        RAISE EXCEPTION 'an earlier cut has ended this day' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION channel_day_cut_filled() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO channel_day_cut_pools (entity_id, environment, provider, provider_account, business_day, network, currency, vault, snapshot_id, prior_snapshot_id, prior_cut_no)
    SELECT h.entity_id, h.environment, h.provider, h.provider_account, NEW.business_day, h.network, h.currency, h.vault, h.snapshot_id, h.prior_snapshot_id, h.prior_cut_no
    FROM channel_balance_heads h
    WHERE (h.entity_id, h.environment, h.provider, h.provider_account, h.cut_no) = (NEW.entity_id, NEW.environment, NEW.provider, NEW.provider_account, NEW.cut_no);
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER channel_day_cuts_clock BEFORE INSERT ON channel_day_cuts
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('recorded_at');
CREATE TRIGGER channel_day_cuts_first BEFORE INSERT ON channel_day_cuts
    FOR EACH ROW EXECUTE FUNCTION channel_day_cut_first();
CREATE TRIGGER channel_day_cuts_filled AFTER INSERT ON channel_day_cuts
    FOR EACH ROW EXECUTE FUNCTION channel_day_cut_filled();
CREATE TRIGGER channel_day_cuts_facts BEFORE UPDATE OR DELETE ON channel_day_cuts
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER channel_day_cut_pools_direct BEFORE INSERT ON channel_day_cut_pools
    FOR EACH ROW EXECUTE FUNCTION wallet_direct();
CREATE TRIGGER channel_day_cut_pools_facts BEFORE UPDATE OR DELETE ON channel_day_cut_pools
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- What a round may use: now, and for the end of a day.
CREATE VIEW channel_balance_current AS
 SELECT h.entity_id, h.environment, h.provider, h.provider_account, h.network, h.currency, h.vault,
  h.snapshot_id, s.posted, s.held, s.in_transit, h.cut_no, h.as_of, h.prior_cut_no, p.posted AS prior_posted, h.confirmed_at
 FROM channel_balance_heads h JOIN channel_balance_snapshots s USING (snapshot_id)
 LEFT JOIN channel_balance_snapshots p ON p.snapshot_id = h.prior_snapshot_id;
CREATE VIEW channel_balance_closing AS
 SELECT c.entity_id, c.business_day, c.zone, c.environment, c.provider, c.provider_account, h.network, h.currency, h.vault,
  h.snapshot_id, s.posted, s.held, s.in_transit, c.cut_no, c.as_of, h.prior_cut_no, p.posted AS prior_posted
 FROM channel_day_cuts c JOIN channel_day_cut_pools h USING (entity_id, environment, provider, provider_account, business_day)
 JOIN channel_balance_snapshots s USING (snapshot_id)
 LEFT JOIN channel_balance_snapshots p ON p.snapshot_id = h.prior_snapshot_id;

-- Numbers of transactions are those of one cluster. In another one, where a dump was
-- loaded, they mean nothing.
-- +goose StatementBegin
CREATE FUNCTION wallet_recon_cluster() RETURNS bigint LANGUAGE sql STABLE AS $$
    SELECT s.system_identifier FROM pg_control_system() s;
$$;
-- +goose StatementEnd

-- The transaction of each wallet journal. Numbers and times are given before the
-- commit, so neither tells what an earlier round could see. This does, together with
-- the snapshot of that round. The journals of the desks are not concerned.
CREATE TABLE wallet_recon_journals (
    entity_id text NOT NULL,
    journal_id bigint NOT NULL,
    xact xid8 NOT NULL DEFAULT pg_current_xact_id(),
    cluster bigint NOT NULL DEFAULT wallet_recon_cluster() CHECK (cluster > 0),
    PRIMARY KEY (entity_id, journal_id),
    FOREIGN KEY (entity_id, journal_id) REFERENCES journals (entity_id, id)
);
CREATE INDEX wallet_recon_journal_order ON wallet_recon_journals (entity_id, xact);
INSERT INTO wallet_recon_journals (entity_id, journal_id) SELECT entity_id, id FROM journals WHERE left(event_kind, 7) = 'WALLET_';
-- +goose StatementBegin
CREATE FUNCTION wallet_recon_posted() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO wallet_recon_journals (entity_id, journal_id) VALUES (NEW.entity_id, NEW.id);
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER wallet_recon_journal AFTER INSERT ON journals
    FOR EACH ROW WHEN (left(NEW.event_kind, 7) = 'WALLET_') EXECUTE FUNCTION wallet_recon_posted();
CREATE TRIGGER wallet_recon_journals_direct BEFORE INSERT ON wallet_recon_journals
    FOR EACH ROW EXECUTE FUNCTION wallet_direct();
CREATE TRIGGER wallet_recon_journals_facts BEFORE UPDATE OR DELETE ON wallet_recon_journals
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- The wallet journals that an earlier round of this cluster could not see. What came
-- with a dump was there before the first of these rounds.
-- +goose StatementBegin
CREATE FUNCTION wallet_recon_since(entity text, seen pg_snapshot) RETURNS TABLE (journal_id bigint) LANGUAGE sql STABLE AS $$
    SELECT j.journal_id FROM wallet_recon_journals j
    WHERE j.entity_id = entity AND j.cluster = (SELECT wallet_recon_cluster()) AND j.xact >= pg_snapshot_xmin(seen) AND NOT pg_visible_in_snapshot(j.xact, seen);
$$;
-- +goose StatementEnd

-- One result of one round for one business day. The next one with other content is the
-- next version, and the earlier ones stay. A round writes its result and everything
-- under it in one transaction, so there is no unfinished one.
CREATE TABLE wallet_recon_runs (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    business_day date NOT NULL,
    check_code text NOT NULL CHECK (check_code ~ '^RECON-W[1-3]$'),
    version bigint NOT NULL CHECK (version > 0),
    phase text NOT NULL CHECK (phase IN ('INTRADAY', 'CLOSING')),
    environment text NOT NULL CHECK (environment ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    zone text NOT NULL CHECK (zone ~ '^(UTC|[A-Z][A-Za-z_]{1,31}(/[A-Z][A-Za-z0-9_+-]{1,31}){1,2})$'),
    -- The time of the transaction, which all results of the round share.
    cut_at timestamptz NOT NULL,
    -- What it could see, and in which cluster.
    snapshot pg_snapshot NOT NULL,
    cluster bigint NOT NULL CHECK (cluster > 0),
    -- Without a policy every limit is missing.
    policy_version bigint,
    result text NOT NULL CHECK (result IN ('MATCHED', 'UNBOOKED', 'DIFFERENT', 'MISSING_EXTERNAL', 'NO_ITEMS', 'NOT_CONFIGURED', 'FAILED')),
    -- How many figures had both sides, and how many findings of each kind there are. An
    -- account that differs only because of its lines is not counted for that again.
    compared integer CHECK (compared >= 0),
    differences integer CHECK (differences >= 0),
    missing integer CHECK (missing >= 0),
    unbooked integer CHECK (unbooked >= 0),
    -- All rows below, also those that are no finding.
    items integer CHECK (items >= 0),
    debts integer CHECK (debts >= 0),
    digest text NOT NULL CHECK (digest ~ '^[0-9a-f]{64}$'),
    failure text CHECK (btrim(failure) <> '' AND length(failure) <= 500),
    started_by text NOT NULL CHECK (started_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    finished_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, business_day, check_code, version),
    UNIQUE (entity_id, business_day, check_code, version, environment),
    UNIQUE (entity_id, business_day, check_code, version, phase, digest),
    CONSTRAINT wallet_recon_policy FOREIGN KEY (entity_id, policy_version, zone) REFERENCES wallet_recon_policies (entity_id, version, zone),
    -- The day of the cut, or one that had ended by then.
    CONSTRAINT wallet_recon_day CHECK (CASE phase WHEN 'INTRADAY' THEN business_day = (cut_at AT TIME ZONE zone)::date
        ELSE cut_at >= wallet_day_end(business_day, zone) END),
    -- The counts decide the result, so an incomplete comparison cannot pass as a
    -- clean one, and neither can one that compared nothing.
    CONSTRAINT wallet_recon_result CHECK (CASE result
        WHEN 'FAILED' THEN num_nonnulls(compared, differences, missing, unbooked, items, debts) = 0
        ELSE num_nulls(compared, differences, missing, unbooked, items, debts) = 0 AND CASE
            WHEN missing > 0 THEN result = 'MISSING_EXTERNAL'
            WHEN differences > 0 THEN result = 'DIFFERENT'
            WHEN unbooked > 0 THEN result = 'UNBOOKED'
            WHEN compared > 0 THEN result = 'MATCHED'
            ELSE result = 'NO_ITEMS' OR result = 'NOT_CONFIGURED' AND items + debts = 0 END END),
    CONSTRAINT wallet_recon_failure CHECK ((failure IS NOT NULL) = (result = 'FAILED'))
);

-- Everything that was compared. Difference is outside less book, without a tolerance,
-- and there is none while one side is unknown. A pool also carries the worst state of
-- its lines. It has no reason of its own then.
CREATE TABLE wallet_recon_items (
    entity_id text NOT NULL,
    business_day date NOT NULL,
    check_code text NOT NULL,
    version bigint NOT NULL,
    item_no integer NOT NULL CHECK (item_no > 0),
    -- One pool, one document or external line in a pool, or one figure of the coverage.
    level text NOT NULL CHECK (level IN ('ACCOUNT', 'LINE', 'INDICATOR')),
    environment text,
    provider text CHECK (provider ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    provider_account text CHECK (provider_account ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    network text CHECK (network IN ('ERC20', 'TRC20', 'SOL')),
    currency text,
    vault text CHECK (vault ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    kind text CHECK (kind IN ('DEPOSIT', 'PAYOUT', 'PAYOUT_RETURN', 'CHANNEL_COST', 'TRIAL', 'ENTRIES', 'EXISTENCE', 'COVERAGE')),
    -- The document, the ledger account, or the check that had no pool to name.
    subject text CHECK (subject ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    transfer_id text,
    book numeric CONSTRAINT wallet_recon_items_book_amount CHECK (book IS NULL OR valid_wallet_amount(currency, abs(book))),
    outside numeric CONSTRAINT wallet_recon_items_outside_amount CHECK (outside IS NULL OR valid_wallet_amount(currency, abs(outside))),
    difference numeric,
    -- Shown only. NULL was not reported.
    held numeric CONSTRAINT wallet_recon_items_held_amount CHECK (held IS NULL OR valid_wallet_amount(currency, held)),
    in_transit numeric CONSTRAINT wallet_recon_items_in_transit_amount CHECK (in_transit IS NULL OR valid_wallet_amount(currency, in_transit)),
    state text NOT NULL CHECK (state IN ('MATCHED', 'UNBOOKED', 'DIFFERENT', 'MISSING')),
    reason text CHECK (reason IN ('KYT_PENDING', 'CONFIRMING_LAG', 'PAYOUT_LISTED', 'COST_LISTED', 'RETURN_LISTED', 'BOOKED_AHEAD', 'PLATFORM_UNCLAIMED',
        'DIVERGENT', 'UNKNOWN_PAYOUT', 'UNATTRIBUTED', 'OVERPAID', 'GAS_UNATTRIBUTED', 'VAULT_MOVE', 'OPENING', 'BALANCE_GAP',
        'COVERAGE_SHORT', 'TRIAL_BROKEN', 'ENTRIES_BROKEN', 'STALE', 'LATE_CUT', 'NOT_LISTED', 'UNMAPPED', 'NEXT_DAY', 'POOL_RESULT')),
    -- The outside balance that was used.
    snapshot_id bigint REFERENCES channel_balance_snapshots (snapshot_id),
    cut_no bigint CHECK (cut_no > 0),
    as_of timestamptz,
    PRIMARY KEY (entity_id, business_day, check_code, version, item_no),
    FOREIGN KEY (entity_id, business_day, check_code, version) REFERENCES wallet_recon_runs (entity_id, business_day, check_code, version),
    CONSTRAINT wallet_recon_item_environment FOREIGN KEY (entity_id, business_day, check_code, version, environment)
        REFERENCES wallet_recon_runs (entity_id, business_day, check_code, version, environment),
    FOREIGN KEY (entity_id, transfer_id) REFERENCES channel_transfers (entity_id, transfer_id),
    -- Banks, custodians, and what follows from both.
    CONSTRAINT wallet_recon_item_check CHECK (CASE check_code WHEN 'RECON-W1' THEN level <> 'INDICATOR' AND network IS NULL
        WHEN 'RECON-W2' THEN level <> 'INDICATOR' AND network IS NOT NULL ELSE level = 'INDICATOR' END),
    CONSTRAINT wallet_recon_item_kind CHECK (CASE level WHEN 'ACCOUNT' THEN num_nonnulls(kind, subject, transfer_id) = 0
        WHEN 'LINE' THEN coalesce(kind IN ('DEPOSIT', 'PAYOUT', 'PAYOUT_RETURN', 'CHANNEL_COST'), false) AND num_nonnulls(subject, transfer_id) > 0
        ELSE coalesce(kind IN ('TRIAL', 'ENTRIES', 'EXISTENCE', 'COVERAGE'), false) AND transfer_id IS NULL
            AND (subject IS NOT NULL) = (kind = 'ENTRIES' OR kind = 'EXISTENCE' AND currency IS NULL) END),
    -- A pool with all of its dimensions, a currency alone, or a check without any pool.
    CONSTRAINT wallet_recon_item_place CHECK (CASE
        WHEN currency IS NULL THEN num_nonnulls(environment, provider, provider_account, network, vault) = 0 AND coalesce(kind = 'EXISTENCE' AND subject ~ '^RECON-W[12]$' AND state = 'MISSING', false)
        WHEN kind IN ('TRIAL', 'ENTRIES', 'COVERAGE') THEN num_nonnulls(environment, provider, provider_account, network, vault) = 0
        ELSE num_nulls(environment, provider, provider_account) = 0 AND CASE WHEN network IS NULL THEN vault IS NULL AND currency = 'USD'
            ELSE vault IS NOT NULL AND currency IN ('USDT', CASE network WHEN 'ERC20' THEN 'ETH' WHEN 'TRC20' THEN 'TRX' ELSE 'SOL' END) END END),
    CONSTRAINT wallet_recon_item_difference CHECK (CASE WHEN num_nulls(book, outside) > 0 THEN difference IS NULL ELSE coalesce(difference = outside - book, false) END),
    CONSTRAINT wallet_recon_item_state CHECK ((outside IS NULL) = (state = 'MISSING') AND (book IS NULL) = (currency IS NULL) AND CASE
        WHEN state = 'MISSING' THEN true
        WHEN kind = 'COVERAGE' THEN (difference < 0) = (state = 'DIFFERENT')
        WHEN level = 'ACCOUNT' OR kind = 'EXISTENCE' THEN difference = 0 OR state <> 'MATCHED'
        ELSE (difference = 0) = (state = 'MATCHED') END),
    CONSTRAINT wallet_recon_item_reason CHECK (coalesce(CASE
        WHEN reason IS NULL THEN state = 'MATCHED' AND level <> 'LINE' OR state IN ('UNBOOKED', 'DIFFERENT') AND level = 'ACCOUNT'
        WHEN reason = 'NEXT_DAY' THEN state = 'MATCHED' AND level = 'LINE'
        WHEN reason IN ('KYT_PENDING', 'CONFIRMING_LAG', 'PAYOUT_LISTED', 'COST_LISTED', 'RETURN_LISTED', 'BOOKED_AHEAD', 'PLATFORM_UNCLAIMED') THEN state IN ('UNBOOKED', 'DIFFERENT') AND level = 'LINE'
        WHEN reason IN ('DIVERGENT', 'UNKNOWN_PAYOUT', 'UNATTRIBUTED', 'OVERPAID', 'GAS_UNATTRIBUTED', 'VAULT_MOVE') THEN state = 'DIFFERENT' AND level = 'LINE'
        WHEN reason IN ('OPENING', 'BALANCE_GAP') THEN state = 'DIFFERENT' AND (level = 'ACCOUNT' OR kind = 'EXISTENCE')
        WHEN reason IN ('STALE', 'LATE_CUT', 'NOT_LISTED', 'UNMAPPED') THEN state = 'MISSING' AND (level = 'ACCOUNT' OR kind = 'EXISTENCE')
        WHEN reason = 'POOL_RESULT' THEN state <> 'MATCHED' AND (kind = 'EXISTENCE' OR kind = 'COVERAGE' AND state = 'MISSING')
        ELSE state = 'DIFFERENT' AND kind = CASE reason WHEN 'COVERAGE_SHORT' THEN 'COVERAGE' WHEN 'TRIAL_BROKEN' THEN 'TRIAL' ELSE 'ENTRIES' END END, false)),
    CONSTRAINT wallet_recon_item_evidence CHECK (CASE num_nonnulls(snapshot_id, cut_no, as_of)
        WHEN 3 THEN provider IS NOT NULL AND reason IS DISTINCT FROM 'NOT_LISTED'
        WHEN 0 THEN num_nonnulls(held, in_transit) = 0 AND (provider IS NULL OR coalesce(reason IN ('NOT_LISTED', 'UNMAPPED'), false)) ELSE false END
        AND (level <> 'LINE' OR num_nonnulls(held, in_transit) = 0))
);
-- One pool has one result.
CREATE UNIQUE INDEX wallet_recon_item_once ON wallet_recon_items (entity_id, business_day, check_code, version, provider, provider_account, network, currency, vault) NULLS NOT DISTINCT
    WHERE level = 'ACCOUNT';
-- Where a later round may go on from.
CREATE INDEX wallet_recon_item_bases ON wallet_recon_items (entity_id, environment, provider, provider_account, network, currency, vault, cut_no DESC)
    WHERE level = 'ACCOUNT' AND state = 'MATCHED';

-- Money that customers owe. It is no asset and no finding. It explains a shortage.
CREATE TABLE wallet_recon_debts (
    entity_id text NOT NULL,
    business_day date NOT NULL,
    check_code text NOT NULL,
    version bigint NOT NULL,
    kind text NOT NULL CHECK (kind IN ('WALLET_RECOVERY', 'OVERPAID')),
    currency text NOT NULL CHECK (currency IN ('USD', 'USDT', 'ETH', 'TRX', 'SOL')),
    amount numeric NOT NULL CONSTRAINT wallet_recon_debts_amount_amount CHECK (valid_wallet_amount(currency, amount) AND amount > 0),
    customers integer NOT NULL CHECK (customers > 0),
    -- Whether the ledger has it already.
    booked boolean NOT NULL,
    PRIMARY KEY (entity_id, business_day, check_code, version, kind, currency, booked),
    FOREIGN KEY (entity_id, business_day, check_code, version) REFERENCES wallet_recon_runs (entity_id, business_day, check_code, version),
    CONSTRAINT wallet_recon_debt_check CHECK (check_code = 'RECON-W3')
);

-- The result that counts for each day, check and phase, and when it was last found to
-- be unchanged. The end of one day and the course of the next overlap.
CREATE TABLE wallet_recon_heads (
    entity_id text NOT NULL,
    business_day date NOT NULL,
    check_code text NOT NULL,
    phase text NOT NULL,
    version bigint NOT NULL,
    digest text NOT NULL,
    confirmed_at timestamptz NOT NULL DEFAULT transaction_timestamp(),
    -- The oldest outside balance that the last round has used, as the database finds it.
    as_of timestamptz,
    PRIMARY KEY (entity_id, business_day, check_code, phase),
    FOREIGN KEY (entity_id, business_day, check_code, version, phase, digest)
        REFERENCES wallet_recon_runs (entity_id, business_day, check_code, version, phase, digest),
    CONSTRAINT wallet_recon_head_time CHECK (as_of < confirmed_at + interval '5 minutes')
);

-- The balances that count for a result: the current ones, or those of the first cut
-- after the end of the day.
-- +goose StatementBegin
CREATE FUNCTION wallet_recon_pools(r wallet_recon_runs) RETURNS TABLE (provider text, provider_account text, network text, currency text, vault text,
    snapshot_id bigint, cut_no bigint, as_of timestamptz, posted numeric, held numeric, in_transit numeric) LANGUAGE sql STABLE AS $$
    SELECT b.provider, b.provider_account, b.network, b.currency, b.vault, b.snapshot_id, b.cut_no, b.as_of, b.posted, b.held, b.in_transit
    FROM channel_balance_current b WHERE r.phase = 'INTRADAY' AND (b.entity_id, b.environment) = (r.entity_id, r.environment)
    UNION ALL SELECT b.provider, b.provider_account, b.network, b.currency, b.vault, b.snapshot_id, b.cut_no, b.as_of, b.posted, b.held, b.in_transit
    FROM channel_balance_closing b WHERE r.phase = 'CLOSING' AND (b.entity_id, b.environment, b.business_day, b.zone) = (r.entity_id, r.environment, r.business_day, r.zone);
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION wallet_recon_cut() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.cut_at <> transaction_timestamp() THEN
        RAISE EXCEPTION 'the cut is the time of the transaction' USING ERRCODE = 'LP013';
    END IF;
    NEW.snapshot := pg_current_snapshot();
    NEW.cluster := wallet_recon_cluster();
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- Once a head names it, a result is complete.
-- +goose StatementBegin
CREATE FUNCTION wallet_recon_late() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT FROM wallet_recon_heads h JOIN wallet_recon_runs r USING (entity_id, business_day, check_code, phase)
        WHERE (r.entity_id, r.business_day, r.check_code, r.version) = (NEW.entity_id, NEW.business_day, NEW.check_code, NEW.version) AND h.version >= r.version) THEN
        RAISE EXCEPTION 'the result is complete' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- At commit the result, its head and all rows below it fit together.
-- +goose StatementBegin
CREATE FUNCTION wallet_recon_complete() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT FROM wallet_recon_heads h WHERE (h.entity_id, h.business_day, h.check_code, h.phase, h.version) = (NEW.entity_id, NEW.business_day, NEW.check_code, NEW.phase, NEW.version)) THEN
        RAISE EXCEPTION 'a result needs its head' USING ERRCODE = 'LP016';
    END IF;
    IF (SELECT ARRAY[count(*) FILTER (WHERE i.state <> 'MISSING' AND i.level <> 'LINE'), count(*) FILTER (WHERE i.state = 'DIFFERENT' AND i.reason IS NOT NULL),
            count(*) FILTER (WHERE i.state = 'MISSING'), count(*) FILTER (WHERE i.state = 'UNBOOKED' AND i.reason IS NOT NULL), count(*)]
        FROM wallet_recon_items i WHERE (i.entity_id, i.business_day, i.check_code, i.version) = (NEW.entity_id, NEW.business_day, NEW.check_code, NEW.version))
        <> ARRAY[coalesce(NEW.compared, 0), coalesce(NEW.differences, 0), coalesce(NEW.missing, 0), coalesce(NEW.unbooked, 0), coalesce(NEW.items, 0)]::bigint[]
       OR (SELECT count(*) FROM wallet_recon_debts d WHERE (d.entity_id, d.business_day, d.check_code, d.version) = (NEW.entity_id, NEW.business_day, NEW.check_code, NEW.version))
        <> coalesce(NEW.debts, 0) THEN
        RAISE EXCEPTION 'the counts are not those of the rows' USING ERRCODE = 'LP014';
    END IF;
    IF EXISTS (SELECT FROM wallet_recon_items a
        WHERE (a.entity_id, a.business_day, a.check_code, a.version) = (NEW.entity_id, NEW.business_day, NEW.check_code, NEW.version)
          AND a.level = 'ACCOUNT' AND a.state <> 'MISSING' AND a.reason IS NULL AND a.state <> (
            SELECT CASE WHEN bool_or(l.state = 'DIFFERENT') THEN 'DIFFERENT' WHEN bool_or(l.state = 'UNBOOKED') THEN 'UNBOOKED' ELSE 'MATCHED' END FROM wallet_recon_items l
            WHERE (l.entity_id, l.business_day, l.check_code, l.version, l.level) = (a.entity_id, a.business_day, a.check_code, a.version, 'LINE')
              AND (l.provider, l.provider_account, l.network, l.currency, l.vault) IS NOT DISTINCT FROM (a.provider, a.provider_account, a.network, a.currency, a.vault))) THEN
        RAISE EXCEPTION 'the state of an account is not that of its lines' USING ERRCODE = 'LP014';
    END IF;
    -- A round names the cut that it has used, and has used the one that counts.
    IF EXISTS (SELECT FROM wallet_recon_items i
        WHERE (i.entity_id, i.business_day, i.check_code, i.version) = (NEW.entity_id, NEW.business_day, NEW.check_code, NEW.version) AND i.snapshot_id IS NOT NULL
          AND NOT EXISTS (SELECT FROM wallet_recon_pools(NEW) b WHERE (b.snapshot_id, b.cut_no, b.as_of) = (i.snapshot_id, i.cut_no, i.as_of)
            AND (b.provider, b.provider_account, b.network, b.currency, b.vault) IS NOT DISTINCT FROM (i.provider, i.provider_account, i.network, i.currency, i.vault))) THEN
        RAISE EXCEPTION 'this is not the cut that counts' USING ERRCODE = 'LP014';
    END IF;
    -- Only the end of a day has a next one, and only a published limit lets a line wait.
    IF EXISTS (SELECT FROM wallet_recon_items i
        WHERE (i.entity_id, i.business_day, i.check_code, i.version) = (NEW.entity_id, NEW.business_day, NEW.check_code, NEW.version) AND i.level = 'LINE'
          AND (NEW.phase = 'INTRADAY' AND i.reason = 'NEXT_DAY' OR i.state = 'UNBOOKED' AND NOT EXISTS (SELECT FROM wallet_recon_policies p
            WHERE p.entity_id = NEW.entity_id AND p.version = NEW.policy_version AND to_jsonb(p)->>(lower(i.reason) || '_seconds') IS NOT NULL))) THEN
        RAISE EXCEPTION 'nothing lets this line wait' USING ERRCODE = 'LP014';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

-- A round that finds nothing new moves only the time of the head.
-- +goose StatementBegin
CREATE FUNCTION wallet_recon_confirm() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    run wallet_recon_runs%ROWTYPE;
BEGIN
    IF current_setting('transaction_isolation') NOT IN ('repeatable read', 'serializable') THEN
        RAISE EXCEPTION 'a round reads one snapshot' USING ERRCODE = 'LP013';
    END IF;
    NEW.confirmed_at := transaction_timestamp();
    IF TG_OP = 'UPDATE' THEN
        IF NEW.confirmed_at <= OLD.confirmed_at OR NEW.version < OLD.version THEN
            RAISE EXCEPTION 'a later round has been here' USING ERRCODE = 'LP013';
        END IF;
        IF NEW.version > OLD.version AND NEW.digest = OLD.digest THEN
            RAISE EXCEPTION 'the result has not changed' USING ERRCODE = 'LP013';
        END IF;
        IF NEW.phase = 'CLOSING' AND EXISTS (SELECT FROM wallet_recon_runs r CROSS JOIN LATERAL wallet_recon_window(r.entity_id, r.business_day, r.zone) w
            WHERE (r.entity_id, r.business_day, r.check_code, r.version) = (OLD.entity_id, OLD.business_day, OLD.check_code, OLD.version) AND w.closes_at < NEW.confirmed_at) THEN
            RAISE EXCEPTION 'the day is closed' USING ERRCODE = 'LP013';
        END IF;
    END IF;
    SELECT * INTO run FROM wallet_recon_runs r WHERE (r.entity_id, r.business_day, r.check_code, r.version) = (NEW.entity_id, NEW.business_day, NEW.check_code, NEW.version);
    -- Only where nothing has been published there are no limits to name.
    IF FOUND AND run.policy_version IS DISTINCT FROM (SELECT max(p.version) FROM wallet_recon_policies p WHERE p.entity_id = NEW.entity_id) THEN
        RAISE EXCEPTION 'these are not the limits in force' USING ERRCODE = 'LP013';
    END IF;
    IF run.phase = 'INTRADAY' AND run.business_day <> (NEW.confirmed_at AT TIME ZONE run.zone)::date THEN
        RAISE EXCEPTION 'this day has gone by' USING ERRCODE = 'LP013';
    END IF;
    NEW.as_of := (SELECT min(b.as_of) FROM wallet_recon_items i JOIN wallet_recon_pools(run) b
        ON (b.provider, b.provider_account, b.network, b.currency, b.vault) IS NOT DISTINCT FROM (i.provider, i.provider_account, i.network, i.currency, i.vault)
        WHERE (i.entity_id, i.business_day, i.check_code, i.version) = (NEW.entity_id, NEW.business_day, NEW.check_code, NEW.version) AND i.state <> 'MISSING');
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- Whether a result is new or found once more, it speaks of the balances of now, or of
-- the end of the day. A later cut may stand behind them.
-- +goose StatementBegin
CREATE FUNCTION wallet_recon_holds() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    run wallet_recon_runs%ROWTYPE;
BEGIN
    SELECT * INTO STRICT run FROM wallet_recon_runs r WHERE (r.entity_id, r.business_day, r.check_code, r.version) = (NEW.entity_id, NEW.business_day, NEW.check_code, NEW.version);
    IF run.result = 'FAILED' THEN
        RETURN NULL;
    END IF;
    IF EXISTS (SELECT FROM wallet_recon_pools(run) b WHERE run.check_code = CASE WHEN b.network IS NULL THEN 'RECON-W1' ELSE 'RECON-W2' END
        AND NOT EXISTS (SELECT FROM wallet_recon_items i
            WHERE (i.entity_id, i.business_day, i.check_code, i.version, i.level) = (run.entity_id, run.business_day, run.check_code, run.version, 'ACCOUNT')
              AND (b.provider, b.provider_account, b.network, b.currency, b.vault) IS NOT DISTINCT FROM (i.provider, i.provider_account, i.network, i.currency, i.vault))) THEN
        RAISE EXCEPTION 'a reported pool has been left out' USING ERRCODE = 'LP014';
    END IF;
    IF EXISTS (SELECT FROM wallet_recon_items i
        WHERE (i.entity_id, i.business_day, i.check_code, i.version) = (run.entity_id, run.business_day, run.check_code, run.version) AND i.level <> 'LINE' AND i.snapshot_id IS NOT NULL
          AND NOT EXISTS (SELECT FROM wallet_recon_pools(run) b
            WHERE (b.provider, b.provider_account, b.network, b.currency, b.vault) IS NOT DISTINCT FROM (i.provider, i.provider_account, i.network, i.currency, i.vault)
              AND coalesce(i.outside, b.posted) = b.posted AND (b.held, b.in_transit) IS NOT DISTINCT FROM (i.held, i.in_transit))) THEN
        RAISE EXCEPTION 'this is not the balance that counts' USING ERRCODE = 'LP014';
    END IF;
    -- What was read after the window, on either side, does not settle the day, and in
    -- the course of a day an old balance shows nothing.
    IF EXISTS (SELECT FROM wallet_recon_items i JOIN wallet_recon_pools(run) b
            ON (b.provider, b.provider_account, b.network, b.currency, b.vault) IS NOT DISTINCT FROM (i.provider, i.provider_account, i.network, i.currency, i.vault)
        WHERE (i.entity_id, i.business_day, i.check_code, i.version) = (run.entity_id, run.business_day, run.check_code, run.version) AND i.state <> 'MISSING'
          AND coalesce(CASE run.phase
            WHEN 'INTRADAY' THEN NEW.confirmed_at - b.as_of > (SELECT p.statement_seconds * interval '1 second' FROM wallet_recon_policies p WHERE p.entity_id = run.entity_id AND p.version = run.policy_version)
            ELSE greatest(NEW.confirmed_at, b.as_of) > (SELECT w.closes_at FROM wallet_recon_window(run.entity_id, run.business_day, run.zone) w) END, true)) THEN
        RAISE EXCEPTION 'the balance is too old or too late to count' USING ERRCODE = 'LP014';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

-- Bank, custody and coverage are found together or not at all, by the same rules, and
-- the coverage says of each pool what its own check says. It has one line for every
-- currency with a pool, and counts there what the books say of these pools, with what
-- was booked for the next day. Without a proper balance of each pool it counts nothing.
-- +goose StatementBegin
CREATE FUNCTION wallet_recon_round() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    apart boolean;
BEGIN
    IF (SELECT count(*) <> 3 OR count(DISTINCT (r.environment, r.zone)) <> 1
        FROM wallet_recon_heads h JOIN wallet_recon_runs r USING (entity_id, business_day, check_code, version)
        WHERE (h.entity_id, h.business_day, h.phase, h.confirmed_at) = (NEW.entity_id, NEW.business_day, NEW.phase, NEW.confirmed_at)) THEN
        RAISE EXCEPTION 'a round has three results' USING ERRCODE = 'LP016';
    END IF;
    WITH results AS (
        SELECT r.* FROM wallet_recon_heads h JOIN wallet_recon_runs r USING (entity_id, business_day, check_code, version)
        WHERE (h.entity_id, h.business_day, h.phase) = (NEW.entity_id, NEW.business_day, NEW.phase)
    ), below AS (SELECT i.* FROM results JOIN wallet_recon_items i USING (entity_id, business_day, check_code, version)),
    -- A check without pools leaves its currencies open.
    absent AS (SELECT r.check_code, r.result FROM results r WHERE r.check_code <> 'RECON-W3' AND r.result IN ('FAILED', 'NOT_CONFIGURED'))
    SELECT NEW.check_code = 'RECON-W3' AND (SELECT r.result <> 'FAILED' FROM results r WHERE r.check_code = 'RECON-W3') AND (
        EXISTS (SELECT FROM below i WHERE i.provider IS NOT NULL AND i.level <> 'LINE' GROUP BY i.provider, i.provider_account, i.network, i.currency, i.vault
            HAVING count(*) FILTER (WHERE i.level = 'ACCOUNT') <> 1 OR count(*) <> 2 OR count(DISTINCT (i.state, i.book, i.outside)) <> 1)
        OR EXISTS (SELECT FROM absent w WHERE w.result = 'FAILED' AND NOT EXISTS (SELECT FROM below i WHERE i.kind = 'EXISTENCE' AND i.subject = w.check_code))
        OR EXISTS (SELECT FROM below i WHERE i.level = 'ACCOUNT' OR i.kind = 'COVERAGE' GROUP BY i.currency HAVING count(*) FILTER (WHERE i.kind = 'COVERAGE') <> 1)
        OR EXISTS (SELECT FROM below c WHERE c.kind = 'COVERAGE' AND c.outside IS DISTINCT FROM CASE WHEN NOT (
            EXISTS (SELECT FROM below i WHERE i.level = 'ACCOUNT' AND i.currency = c.currency AND i.state IN ('MISSING', 'DIFFERENT'))
            OR EXISTS (SELECT FROM absent w WHERE w.check_code = CASE c.currency WHEN 'USD' THEN 'RECON-W1' ELSE 'RECON-W2' END))
            THEN (SELECT coalesce(sum(i.book), 0) FROM below i WHERE i.currency = c.currency AND (i.level = 'ACCOUNT' OR i.reason = 'NEXT_DAY')) END)) INTO apart;
    IF apart THEN
        RAISE EXCEPTION 'the coverage is not that of the pools' USING ERRCODE = 'LP014';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER wallet_recon_runs_clock BEFORE INSERT ON wallet_recon_runs
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('finished_at');
CREATE TRIGGER wallet_recon_runs_cut BEFORE INSERT ON wallet_recon_runs
    FOR EACH ROW EXECUTE FUNCTION wallet_recon_cut();
CREATE TRIGGER wallet_recon_runs_version BEFORE INSERT ON wallet_recon_runs
    FOR EACH ROW EXECUTE FUNCTION wallet_append_version('version', 'entity_id', 'business_day', 'check_code');
CREATE CONSTRAINT TRIGGER wallet_recon_runs_complete AFTER INSERT ON wallet_recon_runs
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION wallet_recon_complete();
CREATE TRIGGER wallet_recon_runs_facts BEFORE UPDATE OR DELETE ON wallet_recon_runs
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER wallet_recon_items_late BEFORE INSERT ON wallet_recon_items
    FOR EACH ROW EXECUTE FUNCTION wallet_recon_late();
CREATE TRIGGER wallet_recon_items_facts BEFORE UPDATE OR DELETE ON wallet_recon_items
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER wallet_recon_debts_late BEFORE INSERT ON wallet_recon_debts
    FOR EACH ROW EXECUTE FUNCTION wallet_recon_late();
CREATE TRIGGER wallet_recon_debts_facts BEFORE UPDATE OR DELETE ON wallet_recon_debts
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE TRIGGER wallet_recon_heads_columns BEFORE UPDATE OR DELETE ON wallet_recon_heads
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('version', 'digest', 'confirmed_at');
CREATE TRIGGER wallet_recon_heads_confirm BEFORE INSERT OR UPDATE ON wallet_recon_heads
    FOR EACH ROW EXECUTE FUNCTION wallet_recon_confirm();
CREATE CONSTRAINT TRIGGER wallet_recon_heads_holds AFTER INSERT OR UPDATE ON wallet_recon_heads
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION wallet_recon_holds();
CREATE CONSTRAINT TRIGGER wallet_recon_heads_round AFTER INSERT OR UPDATE ON wallet_recon_heads
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION wallet_recon_round();

-- The same finding with the same amount, in whichever version.
-- +goose StatementBegin
CREATE FUNCTION wallet_recon_same(a wallet_recon_items, b wallet_recon_items) RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
    SELECT (a.level, a.environment, a.provider, a.provider_account, a.network, a.currency, a.vault, a.kind, a.subject, a.transfer_id, a.difference, a.state, a.reason)
        IS NOT DISTINCT FROM (b.level, b.environment, b.provider, b.provider_account, b.network, b.currency, b.vault, b.kind, b.subject, b.transfer_id, b.difference, b.state, b.reason);
$$;
-- +goose StatementEnd

-- Why something differs. One person writes it and another one verifies it, each in a
-- row of his own. It changes no result, and says nothing about another amount.
CREATE TABLE wallet_recon_notes (
    entity_id text NOT NULL,
    business_day date NOT NULL,
    check_code text NOT NULL,
    version bigint NOT NULL,
    item_no integer NOT NULL,
    note_no integer NOT NULL CHECK (note_no > 0),
    -- The note that this row verifies.
    verifies integer,
    body text NOT NULL CHECK (btrim(body) <> '' AND length(body) <= 1000),
    actor text NOT NULL CHECK (actor ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    request text NOT NULL CHECK (request ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, business_day, check_code, version, item_no, note_no),
    -- A note verifies an earlier one, and never itself.
    CONSTRAINT wallet_recon_note_order CHECK (verifies < note_no),
    CONSTRAINT wallet_recon_note_request UNIQUE (entity_id, request),
    CONSTRAINT wallet_recon_note_once UNIQUE (entity_id, business_day, check_code, version, item_no, verifies),
    FOREIGN KEY (entity_id, business_day, check_code, version, item_no) REFERENCES wallet_recon_items (entity_id, business_day, check_code, version, item_no),
    CONSTRAINT wallet_recon_note_verified FOREIGN KEY (entity_id, business_day, check_code, version, item_no, verifies)
        REFERENCES wallet_recon_notes (entity_id, business_day, check_code, version, item_no, note_no)
);
-- +goose StatementBegin
CREATE FUNCTION wallet_recon_note_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT FROM wallet_recon_items i
        JOIN wallet_recon_heads h ON (h.entity_id, h.business_day, h.check_code) = (i.entity_id, i.business_day, i.check_code)
        JOIN wallet_recon_items now ON (now.entity_id, now.business_day, now.check_code, now.version) = (h.entity_id, h.business_day, h.check_code, h.version)
        WHERE (i.entity_id, i.business_day, i.check_code, i.version, i.item_no) = (NEW.entity_id, NEW.business_day, NEW.check_code, NEW.version, NEW.item_no)
          AND i.state = 'DIFFERENT' AND i.reason IS NOT NULL AND wallet_recon_same(i, now)) THEN
        RAISE EXCEPTION 'there is no such difference now' USING ERRCODE = 'LP013';
    END IF;
    IF EXISTS (SELECT FROM wallet_recon_notes n
        WHERE (n.entity_id, n.business_day, n.check_code, n.version, n.item_no, n.note_no) = (NEW.entity_id, NEW.business_day, NEW.check_code, NEW.version, NEW.item_no, NEW.verifies)
          AND (n.actor = NEW.actor OR n.verifies IS NOT NULL)) THEN
        RAISE EXCEPTION 'another person verifies a note' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER wallet_recon_notes_clock BEFORE INSERT ON wallet_recon_notes
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER wallet_recon_notes_guard BEFORE INSERT ON wallet_recon_notes
    FOR EACH ROW EXECUTE FUNCTION wallet_recon_note_guard();
CREATE TRIGGER wallet_recon_notes_version BEFORE INSERT ON wallet_recon_notes
    FOR EACH ROW EXECUTE FUNCTION wallet_append_version('note_no', 'entity_id', 'business_day', 'check_code', 'version', 'item_no');
CREATE TRIGGER wallet_recon_notes_facts BEFORE UPDATE OR DELETE ON wallet_recon_notes
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- The last look at each channel. Whoever reads it compares checked_at with the
-- clock, because a check that stopped cannot report itself.
CREATE TABLE channel_health (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    provider text NOT NULL CHECK (provider ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    -- UNCONFIGURED while there is no account to ask.
    environment text NOT NULL CHECK (environment ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    channel text NOT NULL CHECK (channel IN ('BANK', 'CUSTODY', 'KYC', 'KYT')),
    status text NOT NULL CHECK (status IN ('ONLINE', 'DEGRADED', 'DISCONNECTED', 'UNKNOWN')),
    error_code text CHECK (error_code ~ '^[A-Z][A-Z0-9_]{0,63}$'),
    checked_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    last_success_at timestamptz,
    PRIMARY KEY (entity_id, provider, environment, channel),
    CONSTRAINT channel_health_reason CHECK ((status = 'ONLINE') = (error_code IS NULL)),
    CONSTRAINT channel_health_configured CHECK (environment <> 'UNCONFIGURED' OR status = 'UNKNOWN')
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

-- The result that counts for each day and check. That of the closed day comes first.
CREATE VIEW wallet_recon_current AS
 SELECT DISTINCT ON (h.entity_id, h.business_day, h.check_code) r.*, h.confirmed_at, h.as_of
 FROM wallet_recon_heads h JOIN wallet_recon_runs r USING (entity_id, business_day, check_code, version)
 ORDER BY h.entity_id, h.business_day, h.check_code, h.phase;

-- What became of each business day that has a result for its end. OPEN is not decided
-- yet. MATCHED takes all three, in the last round of the window. A day without a row
-- was missed, which is no better than BROKEN.
CREATE VIEW wallet_recon_days AS
 SELECT d.entity_id, d.business_day, d.closes_at, CASE WHEN statement_timestamp() <= d.closes_at THEN 'OPEN' WHEN d.settled THEN 'MATCHED' ELSE 'BROKEN' END AS state
 FROM (
    SELECT h.entity_id, h.business_day, min(c.closes_at) AS closes_at,
     count(*) = 3 AND coalesce(bool_and(r.result = 'MATCHED' AND h.confirmed_at BETWEEN c.closes_at - c.statement AND c.closes_at), false) AS settled
    FROM wallet_recon_heads h JOIN wallet_recon_runs r USING (entity_id, business_day, check_code, version)
    LEFT JOIN LATERAL wallet_recon_window(r.entity_id, r.business_day, r.zone) c ON true
    WHERE h.phase = 'CLOSING' GROUP BY h.entity_id, h.business_day
 ) d;

-- Pools that a round has found equal, with the cut, the balance and what it could see.
-- A later one goes on from there. After a dump was loaded into another cluster no
-- earlier round is one of these, and the whole history is compared again.
CREATE VIEW wallet_recon_bases AS
 SELECT i.entity_id, i.environment, i.provider, i.provider_account, i.network, i.currency, i.vault, i.cut_no, i.outside AS posted,
  r.snapshot, r.business_day, r.phase, r.check_code, r.version
 FROM wallet_recon_items i JOIN wallet_recon_runs r USING (entity_id, business_day, check_code, version)
 WHERE i.level = 'ACCOUNT' AND i.state = 'MATCHED' AND r.cluster = (SELECT wallet_recon_cluster());

-- Differences that nobody has explained. A verified note holds for the same finding
-- in later versions of the same day. The coverage check repeats the state of each pool,
-- which is explained where it was found.
CREATE VIEW wallet_recon_unexplained AS
 SELECT h.phase, i.* FROM wallet_recon_heads h JOIN wallet_recon_items i USING (entity_id, business_day, check_code, version)
 WHERE i.state = 'DIFFERENT' AND i.reason IS NOT NULL AND i.kind IS DISTINCT FROM 'EXISTENCE' AND NOT EXISTS (
    SELECT FROM wallet_recon_notes n JOIN wallet_recon_items w USING (entity_id, business_day, check_code, version, item_no)
    WHERE (n.entity_id, n.business_day, n.check_code) = (i.entity_id, i.business_day, i.check_code) AND n.verifies IS NOT NULL AND wallet_recon_same(w, i));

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

-- Names in these functions mean the tables here, never a temporary one of the
-- caller. Trigger functions are not for direct use.
-- +goose StatementBegin
DO $$
DECLARE
    f record;
BEGIN
    FOR f IN SELECT p.oid::regprocedure AS name, p.prorettype = 'trigger'::regtype AS fires FROM pg_proc p
        WHERE p.pronamespace = current_schema()::regnamespace AND p.proname ~ '^(wallet|channel)_' AND p.proconfig IS NULL LOOP
        EXECUTE format('ALTER FUNCTION %s SET search_path = pg_catalog, %I, pg_temp', f.name, current_schema());
        IF f.fires THEN
            EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM PUBLIC', f.name);
        END IF;
    END LOOP;
END;
$$;
-- +goose StatementEnd

-- +goose Down
-- The older schema has no place for these facts. The transactions of the journals can
-- be left behind: a later upgrade takes all of them for new, which hides nothing.
LOCK TABLE wallet_recon_policies, wallet_recon_runs, wallet_recon_items, wallet_recon_debts, wallet_recon_heads, wallet_recon_notes, wallet_recon_journals,
    channel_balance_snapshots, channel_balance_heads, channel_day_cuts, channel_day_cut_pools, channel_health, journals IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
DECLARE
    kept text;
    live boolean;
BEGIN
    FOREACH kept IN ARRAY ARRAY['wallet_recon_policies', 'wallet_recon_runs', 'wallet_recon_items', 'wallet_recon_debts', 'wallet_recon_heads', 'wallet_recon_notes',
        'channel_balance_snapshots', 'channel_balance_heads', 'channel_day_cuts', 'channel_day_cut_pools', 'channel_health'] LOOP
        EXECUTE format('SELECT EXISTS (SELECT FROM %I)', kept) INTO live;
        IF live THEN
            RAISE EXCEPTION 'refusing to drop live reconciliation facts in %', kept USING ERRCODE = 'LP007';
        END IF;
    END LOOP;
END;
$$;
-- +goose StatementEnd
DROP VIEW wallet_held_funds, wallet_recon_unexplained, wallet_recon_bases, wallet_recon_days, wallet_recon_current, channel_balance_closing, channel_balance_current;
DROP TRIGGER wallet_recon_journal ON journals;
DROP FUNCTION wallet_recon_same(wallet_recon_items, wallet_recon_items);
DROP FUNCTION wallet_recon_pools(wallet_recon_runs);
DROP FUNCTION wallet_recon_since(text, pg_snapshot);
DROP FUNCTION wallet_recon_window(text, date, text);
DROP TABLE wallet_recon_notes, wallet_recon_heads, wallet_recon_debts, wallet_recon_items, wallet_recon_runs, wallet_recon_policies, wallet_recon_journals,
    channel_day_cut_pools, channel_day_cuts, channel_balance_heads, channel_balance_snapshots, channel_health;
DROP FUNCTION wallet_recon_zone(), wallet_recon_cluster(), wallet_recon_posted(), wallet_recon_cut(), wallet_recon_late(), wallet_recon_complete(), wallet_recon_confirm(),
    wallet_recon_holds(), wallet_recon_round(), wallet_recon_note_guard(), channel_snapshot_changed(), channel_snapshot_current(), channel_balance_moved(), channel_day_cut_first(), channel_day_cut_filled(),
    channel_health_mark(), wallet_day_end(date, text);
