-- +goose Up
-- Deposits, withdrawals and the payments that carry them. Every change of an
-- order writes its event in the same transaction, and every amount that moves
-- names the journal that moved it.
-- +goose StatementBegin
CREATE FUNCTION valid_wallet_amount(asset text, n numeric) RETURNS boolean LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT coalesce(valid_magnitude(n) AND scale(n) <= CASE asset
        WHEN 'USD' THEN 2 WHEN 'USDT' THEN 6 WHEN 'TRX' THEN 6 WHEN 'SOL' THEN 9 WHEN 'ETH' THEN 18 END, false);
$$;
-- +goose StatementEnd
-- A record may only name the journal that was written for it: right event, right
-- record, right customer, right sub-account. Each side of the customer's
-- accounts moves exactly the total or nothing. The part of it that is our fee
-- is credited to its own revenue account, so what is left was really paid.
-- Outside money moves on one side only, in the pool and on the network of the
-- payment, and not at all without a network. What the channel charged is a line of
-- its own and never more than was reported. The posting trigger already
-- guarantees that the lines balance, so another currency can only be a charge.
-- +goose StatementBegin
CREATE FUNCTION wallet_check_journal(stage text, org text, journal bigint, kind text, record text, payer text, payee text, asset text, total numeric,
    fee numeric DEFAULT 0, rail text DEFAULT NULL, pools text[] DEFAULT NULL, costs jsonb DEFAULT '{}')
RETURNS void LANGUAGE plpgsql AS $$
DECLARE
    rule record;
BEGIN
    SELECT * INTO STRICT rule FROM (VALUES
        ('WALLET_DEPOSIT', NULL, 'wallet_available', NULL),
        ('WALLET_DEPOSIT_HOLD', NULL, 'wallet_compliance_hold', NULL),
        ('WALLET_DEPOSIT_REVERSAL', 'wallet_available', NULL, NULL),
        ('WALLET_HOLD_REVERSAL', 'wallet_compliance_hold', NULL, NULL),
        ('WALLET_HOLD_RETURN', 'wallet_compliance_hold', NULL, 'return_fee_recovery'),
        ('WALLET_HOLD_RELEASE', 'wallet_compliance_hold', 'wallet_available', NULL),
        ('WALLET_WITHDRAW_FREEZE', 'wallet_available', 'wallet_withdraw_frozen', NULL),
        ('WALLET_WITHDRAW_PARTIAL', 'wallet_withdraw_frozen', NULL, 'withdraw_fee_revenue'),
        ('WALLET_WITHDRAW_SETTLE', 'wallet_withdraw_frozen', NULL, 'withdraw_fee_revenue'),
        ('WALLET_WITHDRAW_RELEASE', 'wallet_withdraw_frozen', 'wallet_available', NULL),
        ('WALLET_PAYOUT_BOUNCE', NULL, 'wallet_compliance_hold', NULL)
    ) AS r(event, debit, credit, revenue) WHERE r.event = kind;
    PERFORM FROM journals j WHERE j.entity_id = org AND j.id = journal AND j.event_kind = kind AND j.reference = record;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'the journal belongs to another event or record' USING ERRCODE = 'LP014';
    END IF;
    -- At commit the journal is complete, and a complete one takes no more lines.
    -- Asking for the last check early does not let a later line escape it.
    IF stage = 'AFTER' AND (SELECT j.line_count <> (SELECT count(*) FROM entries e WHERE e.entity_id = org AND e.journal_id = journal)
        FROM journals j WHERE j.entity_id = org AND j.id = journal) THEN
        RAISE EXCEPTION 'the journal is still being written' USING ERRCODE = 'LP014';
    END IF;
    IF (SELECT coalesce(sum(e.amount) FILTER (WHERE a.category = 'CLIENT' AND e.side = 'D'), 0) <> CASE WHEN rule.debit IS NULL THEN 0 ELSE total END
            OR coalesce(sum(e.amount) FILTER (WHERE a.category = 'CLIENT' AND e.side = 'C'), 0) <> CASE WHEN rule.credit IS NULL THEN 0 ELSE total END
            OR coalesce(sum(e.amount) FILTER (WHERE a.category = 'FEE' AND e.side = 'C'), 0) <> fee
            OR NOT bool_and(coalesce(CASE
                WHEN a.category = 'CLIENT' THEN a.owner_key = CASE e.side WHEN 'D' THEN payer ELSE payee END AND e.currency = asset
                    AND a.subaccount = CASE e.side WHEN 'D' THEN rule.debit ELSE rule.credit END
                WHEN a.category = 'FEE' AND e.side = 'C' THEN a.subaccount = rule.revenue AND e.currency = asset
                WHEN a.category = 'FEE' THEN a.subaccount = CASE WHEN rail LIKE 'USD%' THEN 'channel_cost_wire' ELSE 'channel_cost_gas' END
                ELSE e.side = CASE WHEN rule.debit IS NULL THEN 'D' ELSE 'C' END
                    AND a.category || ':' || a.subaccount = CASE WHEN rail LIKE 'USD%' THEN 'BANK:va_pool' ELSE 'CUSTODY:hot_vault:' || rail END
                    AND a.owner_key = ANY (pools) END, false))
        FROM entries e JOIN ledger_accounts a USING (entity_id, account_key, currency)
        WHERE e.entity_id = org AND e.journal_id = journal) THEN
        RAISE EXCEPTION 'the journal moved another amount, another customer or another pool' USING ERRCODE = 'LP014';
    END IF;
    -- The steps of one withdrawal share what was reported.
    IF EXISTS (SELECT FROM journals j JOIN entries e ON e.entity_id = j.entity_id AND e.journal_id = j.id
        JOIN ledger_accounts a ON a.entity_id = e.entity_id AND a.account_key = e.account_key AND a.currency = e.currency
        WHERE j.entity_id = org AND j.reference = record AND a.category = 'FEE' AND e.side = 'D'
          AND j.event_kind = ANY (CASE WHEN kind = 'WALLET_WITHDRAW_SETTLE' THEN ARRAY[kind, 'WALLET_WITHDRAW_PARTIAL'] ELSE ARRAY[kind] END)
        GROUP BY e.currency HAVING sum(e.amount) > coalesce((costs ->> e.currency)::numeric, 0)) THEN
        RAISE EXCEPTION 'the journal books a cost that nobody reported' USING ERRCODE = 'LP014';
    END IF;
END;
$$;
-- +goose StatementEnd
-- Whose sub-account the money was put on hold in. A later claim does not move it.
-- +goose StatementBegin
CREATE FUNCTION wallet_held_by(org text, journal bigint) RETURNS text LANGUAGE sql STABLE AS $$
    SELECT a.owner_key FROM entries e JOIN ledger_accounts a USING (entity_id, account_key, currency)
    WHERE e.entity_id = org AND e.journal_id = journal AND a.category = 'CLIENT';
$$;
-- +goose StatementEnd

-- One real movement of money, however often and by whichever way it is reported.
CREATE TABLE channel_transfers (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    transfer_id text NOT NULL CHECK (transfer_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    provider text NOT NULL,
    environment text NOT NULL,
    provider_account text NOT NULL,
    asset text NOT NULL,
    network text NOT NULL,
    -- As the provider wrote it. A bank may put spaces and other signs into it.
    external_tx_id text NOT NULL CHECK (external_tx_id ~ '^[!-~]([ -~]{0,254}[!-~])?$'),
    line_index integer NOT NULL CHECK (line_index >= 0),
    kind text NOT NULL CHECK (kind IN ('DEPOSIT', 'PAYOUT', 'PAYOUT_RETURN', 'CHANNEL_COST')),
    amount numeric NOT NULL CONSTRAINT channel_transfers_amount_amount CHECK (valid_wallet_amount(asset, amount)),
    -- Withheld on the way, in the same asset.
    deducted numeric NOT NULL DEFAULT 0 CONSTRAINT channel_transfers_deducted_amount CHECK (valid_wallet_amount(asset, deducted)),
    contract text CHECK (contract ~ '^[A-Za-z0-9]{1,64}$'),
    -- Where a deposit arrived: the deposit address, or the provider's number of
    -- the virtual account. Without it the reason is kept.
    destination text CHECK (destination ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    destination_missing text CHECK (destination_missing ~ '^[A-Z][A-Z0-9_]{0,63}$'),
    -- Our payment, as named by the provider. It may name one we do not know.
    payout_reference text CHECK (payout_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    counterparty_cipher bytea CHECK (octet_length(counterparty_cipher) BETWEEN 29 AND 4096),
    counterparty_key_version integer CHECK (counterparty_key_version > 0),
    -- The place of our own that it reached or left, as registered at that time.
    own_receiver_id text,
    own_source_id text,
    -- The approved case that has replaced the amounts or the payer, once.
    adopted_case_id bigint,
    -- Our question with the number of the attempt, or the page of the statement
    -- that lists it. What a message says is no evidence of money.
    source_channel text NOT NULL CHECK (source_channel IN ('QUERY', 'STATEMENT')),
    source_reference text NOT NULL CHECK (source_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    occurred_at timestamptz NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, transfer_id),
    CONSTRAINT channel_transfer_once UNIQUE (environment, provider_account, asset, network, external_tx_id, line_index),
    UNIQUE (entity_id, transfer_id, kind, asset, network, amount),
    CONSTRAINT channel_transfer_account FOREIGN KEY (entity_id, provider, environment, provider_account)
        REFERENCES channel_accounts (entity_id, provider, environment, provider_account),
    FOREIGN KEY (entity_id, own_receiver_id) REFERENCES channel_own_receivers (entity_id, receiver_id),
    FOREIGN KEY (entity_id, own_source_id) REFERENCES channel_own_receivers (entity_id, receiver_id),
    FOREIGN KEY (entity_id, adopted_case_id) REFERENCES channel_cases (entity_id, case_id),
    CONSTRAINT channel_transfer_network CHECK (asset || '/' || network IN (
        'USD/USD_ABA', 'USD/USD_SWIFT', 'USDT/ERC20', 'USDT/TRC20', 'USDT/SOL', 'ETH/ERC20', 'TRX/TRC20', 'SOL/SOL')),
    CONSTRAINT channel_transfer_moves CHECK (amount > 0),
    -- One spelling for one transaction. Base58 on SOL depends on letter case. The
    -- simulator numbers its own transactions.
    CONSTRAINT channel_transfer_hash CHECK (network NOT IN ('ERC20', 'TRC20') OR CASE
        WHEN environment = 'SIMULATED' THEN external_tx_id !~ '[A-Z]'
        WHEN network = 'ERC20' THEN external_tx_id ~ '^0x[0-9a-f]{64}$' ELSE external_tx_id ~ '^[0-9a-f]{64}$' END),
    CONSTRAINT channel_transfer_receiver CHECK (num_nonnulls(destination, destination_missing) = CASE kind WHEN 'DEPOSIT' THEN 1 ELSE 0 END),
    CONSTRAINT channel_transfer_own CHECK ((own_receiver_id IS NULL OR destination IS NOT NULL) AND (own_source_id IS NULL OR kind = 'PAYOUT' AND payout_reference IS NULL)),
    CONSTRAINT channel_transfer_counterparty CHECK ((counterparty_cipher IS NULL) = (counterparty_key_version IS NULL))
);
-- One wire is one row, whichever of the two networks the bank names.
CREATE UNIQUE INDEX channel_transfer_once_usd ON channel_transfers (environment, provider_account, external_tx_id, line_index) WHERE asset = 'USD';

-- The place that is named has to be the one of this transfer. Everything that may
-- change later is in the one list below: what was missing is filled in once, and an
-- approved case replaces the amounts or the payer once, before the money is booked.
-- +goose StatementBegin
CREATE FUNCTION channel_transfer_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.adopted_case_id IS NOT NULL OR EXISTS (SELECT FROM channel_own_receivers r WHERE r.entity_id = NEW.entity_id AND r.receiver_id IN (NEW.own_receiver_id, NEW.own_source_id)
            AND ((r.provider, r.environment, r.provider_account, r.asset) <> (NEW.provider, NEW.environment, NEW.provider_account, NEW.asset)
                OR r.network <> NEW.network OR r.ended_receiver_id IS NOT NULL
                OR channel_place(r.network, r.provider, r.location) <> channel_place(r.network, NEW.provider, NEW.destination))) THEN
            RAISE EXCEPTION 'the transfer was at another place' USING ERRCODE = 'LP014';
        END IF;
        RETURN NEW;
    END IF;
    IF wallet_rotates(to_jsonb(OLD), to_jsonb(NEW)) THEN
        RETURN NEW;
    END IF;
    IF OLD.destination IS NOT NULL AND NEW.destination IS DISTINCT FROM OLD.destination THEN
        RAISE EXCEPTION 'the receiver was already reported' USING ERRCODE = 'LP013';
    END IF;
    IF NEW.adopted_case_id IS NOT DISTINCT FROM OLD.adopted_case_id THEN
        IF (NEW.amount, NEW.deducted) <> (OLD.amount, OLD.deducted) OR OLD.counterparty_cipher IS NOT NULL AND (NEW.counterparty_cipher, NEW.counterparty_key_version) IS DISTINCT FROM (OLD.counterparty_cipher, OLD.counterparty_key_version) THEN
            RAISE EXCEPTION 'only an approved case replaces what was reported' USING ERRCODE = 'LP013';
        END IF;
        RETURN NEW;
    END IF;
    IF OLD.adopted_case_id IS NOT NULL OR NOT EXISTS (SELECT FROM channel_cases c WHERE c.entity_id = NEW.entity_id AND c.case_id = NEW.adopted_case_id
        AND c.transfer_id = NEW.transfer_id AND c.kind = 'TRANSFER_DIVERGENT' AND c.decision = 'ADOPT' AND c.status = 'APPROVED') THEN
        RAISE EXCEPTION 'nobody has approved this for the transfer' USING ERRCODE = 'LP013';
    END IF;
    -- What is booked is corrected by a reversal. On hold only the payer may change.
    IF EXISTS (SELECT FROM wallet_deposits d WHERE d.entity_id = NEW.entity_id AND d.transfer_id = NEW.transfer_id
        AND (d.status NOT IN ('OBSERVED', 'CONFIRMING', 'KYT_PENDING', 'COMPLIANCE_HOLD') OR d.journal_id IS NOT NULL AND NEW.amount <> OLD.amount))
       OR EXISTS (SELECT FROM wallet_payout_bounces b WHERE b.entity_id = NEW.entity_id AND b.transfer_id = NEW.transfer_id)
       OR EXISTS (SELECT FROM wallet_overpayments o WHERE o.entity_id = NEW.entity_id AND o.transfer_id = NEW.transfer_id) THEN
        RAISE EXCEPTION 'the money is booked already' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER channel_transfers_clock BEFORE INSERT ON channel_transfers
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('recorded_at');
CREATE TRIGGER channel_transfers_columns BEFORE UPDATE OR DELETE ON channel_transfers
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('counterparty_cipher', 'counterparty_key_version', 'destination', 'destination_missing', 'amount', 'deducted', 'adopted_case_id');
CREATE TRIGGER channel_transfers_guard BEFORE INSERT OR UPDATE ON channel_transfers
    FOR EACH ROW EXECUTE FUNCTION channel_transfer_guard();

-- What a case has replaced and the end of that case are one transaction.
-- +goose StatementBegin
CREATE FUNCTION channel_transfer_adopted() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT FROM channel_cases c WHERE c.entity_id = NEW.entity_id AND c.case_id = NEW.adopted_case_id AND c.status = 'CLOSED') THEN
        RAISE EXCEPTION 'the adopted case is still open' USING ERRCODE = 'LP014';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER channel_transfers_adopted AFTER UPDATE ON channel_transfers
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.adopted_case_id IS DISTINCT FROM OLD.adopted_case_id) EXECUTE FUNCTION channel_transfer_adopted();

-- What is on our books is never given up.
-- +goose StatementBegin
CREATE FUNCTION channel_lookup_lost() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT FROM channel_transfers t WHERE t.entity_id = NEW.entity_id AND t.transfer_id = NEW.reference) THEN
        RAISE EXCEPTION 'the movement is on our books' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER channel_lookups_lost BEFORE UPDATE ON channel_lookups
    FOR EACH ROW WHEN (NEW.result = 'LOST') EXECUTE FUNCTION channel_lookup_lost();

-- Whether any report about the money has called it risky, also one that was not
-- adopted. Two screenings that differ are always a clear one and a risky one.
-- +goose StatementBegin
CREATE FUNCTION wallet_high_risk(org text, transfer text) RETURNS boolean LANGUAGE sql STABLE AS $$
    SELECT EXISTS (SELECT FROM channel_transfers t JOIN channel_facts f ON f.entity_id = t.entity_id AND f.subject = 'screening:' || t.provider || ':' || t.transfer_id
            WHERE t.entity_id = org AND t.transfer_id = transfer AND f.outcome = 'HIGH')
        OR EXISTS (SELECT FROM channel_cases c LEFT JOIN channel_facts f ON f.entity_id = c.entity_id AND f.subject = 'case-' || c.case_id || '-screening:' || c.provider || ':' || c.transfer_id
            WHERE c.entity_id = org AND c.transfer_id = transfer AND (c.kind = 'SCREENING_DIVERGENT' OR c.kind IN ('TRANSFER_DIVERGENT', 'SECOND_SPELLING') AND f.outcome = 'HIGH'));
$$;
-- +goose StatementEnd

-- When a deposit on a chain is final, what is the least one worth sending, and how
-- long a credited one is looked at again. Without a policy the network stays shut.
-- A wire needs none: it is final once it is booked.
CREATE TABLE wallet_deposit_policies (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    network text NOT NULL CHECK (network IN ('ERC20', 'TRC20', 'SOL')),
    version bigint NOT NULL CHECK (version > 0),
    -- What the provider calls final, or that and so many confirmations.
    finality text NOT NULL CHECK (finality IN ('PROVIDER', 'PROVIDER_AND_COUNT')),
    confirmations integer NOT NULL CHECK (confirmations >= 0),
    minimum numeric NOT NULL CONSTRAINT wallet_deposit_policies_minimum_amount CHECK (valid_wallet_amount('USDT', minimum)),
    recheck_hours integer NOT NULL CHECK (recheck_hours BETWEEN 1 AND 8760),
    registration text NOT NULL,
    requested_by text NOT NULL CHECK (requested_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    approved_by text NOT NULL CHECK (approved_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, network, version),
    CONSTRAINT wallet_deposit_policy_registration UNIQUE (entity_id, registration),
    FOREIGN KEY (entity_id, registration) REFERENCES channel_registrations (entity_id, request),
    CONSTRAINT wallet_deposit_policy_count CHECK ((finality = 'PROVIDER_AND_COUNT') = (confirmations > 0))
);
CREATE TRIGGER wallet_deposit_policies_clock BEFORE INSERT ON wallet_deposit_policies
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER wallet_deposit_policies_registered BEFORE INSERT ON wallet_deposit_policies
    FOR EACH ROW EXECUTE FUNCTION channel_registered();
CREATE TRIGGER wallet_deposit_policies_version BEFORE INSERT ON wallet_deposit_policies
    FOR EACH ROW EXECUTE FUNCTION wallet_append_version('version', 'entity_id', 'network');
CREATE TRIGGER wallet_deposit_policies_facts BEFORE UPDATE OR DELETE ON wallet_deposit_policies
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

CREATE TABLE wallet_deposits (
    entity_id text NOT NULL,
    deposit_id text NOT NULL CHECK (deposit_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    transfer_id text NOT NULL,
    transfer_kind text NOT NULL DEFAULT 'DEPOSIT' CHECK (transfer_kind = 'DEPOSIT'),
    -- Empty while nobody has claimed the money.
    wallet_account_id text,
    currency text NOT NULL CHECK (currency IN ('USD', 'USDT')),
    network text NOT NULL,
    amount numeric NOT NULL,
    status text NOT NULL DEFAULT 'OBSERVED' CHECK (status IN (
        'OBSERVED', 'CONFIRMING', 'KYT_PENDING', 'COMPLIANCE_HOLD', 'RETURNING', 'AVAILABLE', 'RETURNED', 'REVERSED')),
    -- Written once, when the money is final. Before that a chain may take back
    -- blocks, so there is no number to rely on.
    confirmations integer CHECK (confirmations >= 0),
    required_confirmations integer CHECK (required_confirmations >= 0),
    policy_version bigint,
    kyt_result text CHECK (kyt_result IN ('PASSED', 'HIGH_RISK')),
    name_result text CHECK (name_result IN ('MATCHED', 'MISMATCHED')),
    -- Every reason that applied, and any that came later. None is forgotten.
    hold_reasons text[] NOT NULL DEFAULT '{}' CHECK (hold_reasons <@ ARRAY['UNMATCHED', 'ACCOUNT_NOT_ACTIVE', 'MISMATCHED', 'HIGH_RISK', 'KYT_CONFLICT', 'TRANSFER_CONFLICT']),
    journal_id bigint,
    held numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_deposits_held_amount CHECK (valid_wallet_amount(currency, held)),
    returned numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_deposits_returned_amount CHECK (valid_wallet_amount(currency, returned)),
    released numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_deposits_released_amount CHECK (valid_wallet_amount(currency, released)),
    remaining numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_deposits_remaining_amount CHECK (valid_wallet_amount(currency, remaining)),
    -- Taken back by the bank or the chain. The original journal stays, and
    -- another one takes the money from where it was.
    reversal_journal_id bigint,
    reversed numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_deposits_reversed_amount CHECK (valid_wallet_amount(currency, reversed)),
    -- The customer no longer has enough. The deposit stays as it is and the
    -- account pays nothing out until the reversal can be posted.
    recovery_due numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_deposits_recovery_due_amount CHECK (valid_wallet_amount(currency, recovery_due)),
    recovery_reference text CHECK (recovery_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    recovery_at timestamptz,
    claimed_by text CHECK (claimed_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    claim_reference text CHECK (claim_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    claimed_at timestamptz,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    status_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, deposit_id),
    CONSTRAINT wallet_deposit_transfer UNIQUE (entity_id, transfer_id),
    UNIQUE (entity_id, deposit_id, currency),
    FOREIGN KEY (entity_id, network, policy_version) REFERENCES wallet_deposit_policies (entity_id, network, version),
    -- Same asset, network and amount as the money that arrived. Only an adopted
    -- report changes both, one after the other.
    CONSTRAINT wallet_deposit_source FOREIGN KEY (entity_id, transfer_id, transfer_kind, currency, network, amount)
        REFERENCES channel_transfers (entity_id, transfer_id, kind, asset, network, amount) DEFERRABLE INITIALLY DEFERRED,
    FOREIGN KEY (entity_id, wallet_account_id) REFERENCES wallet_accounts (entity_id, wallet_account_id),
    FOREIGN KEY (entity_id, journal_id) REFERENCES journals (entity_id, id),
    FOREIGN KEY (entity_id, reversal_journal_id) REFERENCES journals (entity_id, id),
    CONSTRAINT wallet_deposit_confirmed CHECK (CASE WHEN confirmations IS NULL THEN status IN ('OBSERVED', 'CONFIRMING', 'REVERSED') ELSE confirmations >= required_confirmations END),
    CONSTRAINT wallet_deposit_final CHECK ((confirmations IS NULL) = (required_confirmations IS NULL) AND (policy_version IS NOT NULL) = (confirmations IS NOT NULL AND currency <> 'USD')),
    CONSTRAINT wallet_deposit_reasons CHECK ((held > 0) = (cardinality(hold_reasons) > 0)),
    CONSTRAINT wallet_deposit_posted CHECK (CASE status WHEN 'REVERSED' THEN held = 0 OR journal_id IS NOT NULL
        ELSE (status IN ('OBSERVED', 'CONFIRMING', 'KYT_PENDING')) = (journal_id IS NULL) END),
    -- What was posted needs its reversal, for all that did not go back before.
    CONSTRAINT wallet_deposit_reversal CHECK ((reversal_journal_id IS NOT NULL) = (status = 'REVERSED' AND journal_id IS NOT NULL)
        AND reversed = CASE WHEN reversal_journal_id IS NULL THEN 0 ELSE amount - returned END),
    CONSTRAINT wallet_deposit_recovery CHECK (recovery_due IN (0, amount - returned) AND (recovery_due = 0 OR status IN ('AVAILABLE', 'REVERSED'))
        AND num_nonnulls(recovery_reference, recovery_at) = CASE WHEN recovery_due = 0 THEN 0 ELSE 2 END),
    -- Money that never was on hold became available through its screening, and a
    -- wire also through the name of its sender.
    CONSTRAINT wallet_deposit_cleared CHECK (status <> 'AVAILABLE' OR held > 0 OR
        coalesce(kyt_result = 'PASSED' AND (currency <> 'USD' OR name_result = 'MATCHED'), false)),
    -- Claimed money goes through the hold, never straight to the customer.
    CONSTRAINT wallet_deposit_owner CHECK (status <> 'AVAILABLE' OR (wallet_account_id IS NOT NULL AND (claimed_by IS NULL OR held > 0))),
    CONSTRAINT wallet_deposit_split CHECK (held IN (0, amount) AND held = returned + released + remaining
        + CASE WHEN held > 0 AND released = 0 THEN reversed ELSE 0 END),
    CONSTRAINT wallet_deposit_hold CHECK (CASE status
        WHEN 'COMPLIANCE_HOLD' THEN remaining > 0 WHEN 'RETURNING' THEN remaining > 0
        WHEN 'RETURNED' THEN remaining = 0 AND released = 0 AND returned > 0
        WHEN 'AVAILABLE' THEN remaining = 0 AND (held = 0 OR released > 0)
        WHEN 'REVERSED' THEN remaining = 0 ELSE held = 0 END),
    CONSTRAINT wallet_deposit_claim CHECK (num_nonnulls(claimed_by, claim_reference, claimed_at) IN (0, 3))
);

-- The deposit is one row for one transfer. This stops a second credit even if a
-- caller posts without it.
CREATE UNIQUE INDEX journals_one_wallet_deposit ON journals (entity_id, reference)
    WHERE event_kind IN ('WALLET_DEPOSIT', 'WALLET_DEPOSIT_HOLD');
-- Nor is there a credit without its deposit.
-- +goose StatementBegin
CREATE FUNCTION wallet_deposit_known() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT FROM wallet_deposits d WHERE d.entity_id = NEW.entity_id AND d.deposit_id = NEW.reference AND d.journal_id = NEW.id) THEN
        RAISE EXCEPTION 'no deposit names this journal' USING ERRCODE = 'LP014';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER journals_wallet_deposit AFTER INSERT ON journals
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.event_kind IN ('WALLET_DEPOSIT', 'WALLET_DEPOSIT_HOLD')) EXECUTE FUNCTION wallet_deposit_known();
CREATE INDEX wallet_deposits_account ON wallet_deposits (entity_id, wallet_account_id, created_at DESC);
CREATE INDEX wallet_deposits_recovery ON wallet_deposits (entity_id, wallet_account_id) WHERE recovery_due > 0 AND status <> 'REVERSED';
-- The customer whose address or virtual account received the money. The address
-- is compared as in the index wallet_address_once.
-- +goose StatementBegin
CREATE FUNCTION wallet_transfer_owner(org text, transfer text) RETURNS text LANGUAGE sql STABLE AS $$
    SELECT coalesce(
        (SELECT a.wallet_account_id FROM wallet_crypto_addresses a WHERE a.entity_id = t.entity_id AND a.network = t.network
            AND (CASE WHEN a.network = 'ERC20' THEN lower(a.address) ELSE a.address END) = CASE WHEN t.network = 'ERC20' THEN lower(t.destination) ELSE t.destination END),
        (SELECT v.wallet_account_id FROM wallet_virtual_accounts v WHERE v.entity_id = t.entity_id AND v.provider = t.provider
            AND v.currency = t.asset AND v.provider_reference = t.destination))
    FROM channel_transfers t WHERE t.entity_id = org AND t.transfer_id = transfer;
$$;
-- +goose StatementEnd

-- While a reversed deposit has not been recovered, or money left twice, the
-- customer pays nothing out.
-- +goose StatementBegin
CREATE FUNCTION wallet_owes(org text, account text) RETURNS boolean LANGUAGE plpgsql STABLE AS $$
BEGIN
    RETURN EXISTS (SELECT FROM wallet_deposits d WHERE d.entity_id = org AND d.wallet_account_id = account
        AND d.recovery_due > 0 AND d.status <> 'REVERSED')
       OR EXISTS (SELECT FROM wallet_overpayments o WHERE o.entity_id = org AND o.wallet_account_id = account
        GROUP BY o.currency HAVING sum(CASE o.kind WHEN 'OWED' THEN o.amount ELSE -o.amount END) > 0);
END;
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION wallet_no_recovery(org text, account text) RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    -- Whoever goes on to post to the account needs this lock, so nobody shares it first.
    PERFORM FROM wallet_accounts a WHERE a.entity_id = org AND a.wallet_account_id = account FOR NO KEY UPDATE;
    IF wallet_owes(org, account) THEN
        RAISE EXCEPTION 'what the customer owes has to be recovered first' USING ERRCODE = 'LP013';
    END IF;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION wallet_deposit_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    receiver text;
    payments record;
BEGIN
    IF TG_OP = 'INSERT' OR NEW.wallet_account_id IS DISTINCT FROM OLD.wallet_account_id THEN
        receiver := wallet_transfer_owner(NEW.entity_id, NEW.transfer_id);
        IF receiver <> NEW.wallet_account_id OR (TG_OP = 'INSERT' AND receiver IS DISTINCT FROM NEW.wallet_account_id) THEN
            -- The caller starts again with the receiver of now.
            RAISE EXCEPTION 'the money arrived for somebody else' USING ERRCODE = 'LP014', CONSTRAINT = 'wallet_deposit_receiver';
        END IF;
    END IF;
    IF TG_OP = 'INSERT' AND EXISTS (SELECT FROM channel_transfers t JOIN channel_own_receivers r
        ON channel_place(r.network, r.provider, r.location) = channel_place(CASE WHEN t.asset <> 'USD' THEN t.network END, t.provider, t.destination)
        WHERE t.entity_id = NEW.entity_id AND t.transfer_id = NEW.transfer_id) THEN
        RAISE EXCEPTION 'the money arrived at a place of ours' USING ERRCODE = 'LP014', CONSTRAINT = 'wallet_deposit_receiver';
    END IF;
    -- A contradiction can be older than the deposit. It is settled first.
    IF TG_OP = 'UPDATE' AND NEW.status = 'AVAILABLE' AND OLD.status <> 'AVAILABLE' AND EXISTS (SELECT FROM channel_cases c WHERE c.entity_id = NEW.entity_id
        AND c.transfer_id = NEW.transfer_id AND c.kind IN ('TRANSFER_DIVERGENT', 'SCREENING_DIVERGENT') AND c.status <> 'CLOSED') THEN
        RAISE EXCEPTION 'the reports about this money contradict each other' USING ERRCODE = 'LP013';
    END IF;
    -- Risky money is released by people, from the hold.
    IF TG_OP = 'UPDATE' AND NEW.status = 'AVAILABLE' AND OLD.status = 'KYT_PENDING' AND wallet_high_risk(NEW.entity_id, NEW.transfer_id) THEN
        RAISE EXCEPTION 'a report has called this money risky' USING ERRCODE = 'LP013';
    END IF;
    IF TG_OP = 'UPDATE' THEN
        IF NOT NEW.hold_reasons @> OLD.hold_reasons OR (OLD.journal_id IS NOT NULL AND NEW.amount <> OLD.amount) OR NEW.returned < OLD.returned OR NEW.released < OLD.released
           OR (OLD.held > 0 AND NEW.held <> OLD.held) THEN
            RAISE EXCEPTION 'a recorded amount or reason cannot be taken back' USING ERRCODE = 'LP013';
        END IF;
        -- Until it is booked, the receiver may still become known by itself.
        IF OLD.wallet_account_id IS NULL AND NEW.wallet_account_id IS NOT NULL AND NEW.claimed_by IS NULL AND (OLD.journal_id IS NOT NULL OR receiver IS NULL) THEN
            RAISE EXCEPTION 'unmatched money needs an approved claim' USING ERRCODE = 'LP013';
        END IF;
    END IF;
    -- What was sent back cannot be taken back as well.
    IF TG_OP = 'UPDATE' AND NEW.status = 'REVERSED' THEN
        SELECT * INTO STRICT payments FROM wallet_payments(NEW.entity_id, NULL, NULL, NEW.deposit_id, NULL);
        IF payments.disputed OR payments.unbooked <> 0 THEN
            RAISE EXCEPTION 'an earlier payment of this money is under review or not booked' USING ERRCODE = 'LP013';
        END IF;
    END IF;
    -- Meet every payment of this account that is on its way out.
    IF TG_OP = 'UPDATE' AND NEW.recovery_due <> OLD.recovery_due THEN
        PERFORM FROM wallet_accounts a WHERE a.entity_id = NEW.entity_id AND a.wallet_account_id = NEW.wallet_account_id FOR NO KEY UPDATE;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- Every named journal is checked when it is named and once more at commit.
-- +goose StatementBegin
CREATE FUNCTION wallet_deposit_journal() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    pools text[] := (SELECT ARRAY[t.provider_account] FROM channel_transfers t WHERE t.entity_id = NEW.entity_id AND t.transfer_id = NEW.transfer_id);
BEGIN
    IF NEW.journal_id IS NOT NULL AND OLD.journal_id IS NULL THEN
        PERFORM wallet_check_journal(TG_WHEN, NEW.entity_id, NEW.journal_id, CASE WHEN NEW.held > 0 THEN 'WALLET_DEPOSIT_HOLD' ELSE 'WALLET_DEPOSIT' END,
            NEW.deposit_id, NULL, coalesce(NEW.wallet_account_id, 'unmatched'), NEW.currency, NEW.amount, 0, NEW.network, pools);
    END IF;
    IF NEW.reversal_journal_id IS NOT NULL THEN
        PERFORM wallet_check_journal(TG_WHEN, NEW.entity_id, NEW.reversal_journal_id,
            CASE OLD.status WHEN 'COMPLIANCE_HOLD' THEN 'WALLET_HOLD_REVERSAL' ELSE 'WALLET_DEPOSIT_REVERSAL' END, NEW.deposit_id,
            CASE OLD.status WHEN 'COMPLIANCE_HOLD' THEN wallet_held_by(NEW.entity_id, NEW.journal_id) ELSE NEW.wallet_account_id END,
            NULL, NEW.currency, NEW.reversed, 0, NEW.network, pools);
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER wallet_deposits_clock BEFORE INSERT OR UPDATE ON wallet_deposits
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', 'claimed_at', 'recovery_at', '+status_at');
CREATE TRIGGER wallet_deposits_columns BEFORE UPDATE OR DELETE ON wallet_deposits
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('wallet_account_id', 'amount', 'status', 'confirmations', 'required_confirmations', 'policy_version', 'kyt_result', 'name_result', 'hold_reasons', 'journal_id',
        'held', 'returned', 'released', 'remaining', 'reversal_journal_id', 'reversed', 'recovery_due', 'recovery_reference',
        'recovery_at', 'claimed_by', 'claim_reference', 'claimed_at', 'revision', 'status_at');
CREATE TRIGGER wallet_deposits_once_wallet_account_id BEFORE UPDATE OF wallet_account_id ON wallet_deposits
    FOR EACH ROW WHEN (OLD.wallet_account_id IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_deposits_once_journal_id BEFORE UPDATE OF journal_id ON wallet_deposits
    FOR EACH ROW WHEN (OLD.journal_id IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_deposits_once_confirmations BEFORE UPDATE OF confirmations, required_confirmations, policy_version ON wallet_deposits
    FOR EACH ROW WHEN (OLD.confirmations IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_deposits_once_kyt_result BEFORE UPDATE OF kyt_result ON wallet_deposits
    FOR EACH ROW WHEN (OLD.kyt_result IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_deposits_once_name_result BEFORE UPDATE OF name_result ON wallet_deposits
    FOR EACH ROW WHEN (OLD.name_result IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_deposits_once_claimed_by BEFORE UPDATE OF claimed_by ON wallet_deposits
    FOR EACH ROW WHEN (OLD.claimed_by IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_deposits_once_recovery BEFORE UPDATE OF recovery_due, recovery_reference, recovery_at ON wallet_deposits
    FOR EACH ROW WHEN (OLD.recovery_due > 0) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_deposits_revision BEFORE UPDATE ON wallet_deposits
    FOR EACH ROW EXECUTE FUNCTION wallet_next_revision('revision');
CREATE TRIGGER wallet_deposits_state BEFORE INSERT OR UPDATE ON wallet_deposits
    FOR EACH ROW EXECUTE FUNCTION wallet_state('status', 'OBSERVED',
        'OBSERVED>CONFIRMING', 'OBSERVED>KYT_PENDING', 'CONFIRMING>KYT_PENDING',
        'KYT_PENDING>AVAILABLE', 'KYT_PENDING>COMPLIANCE_HOLD', 'COMPLIANCE_HOLD>RETURNING',
        'RETURNING>RETURNED', 'RETURNING>COMPLIANCE_HOLD', 'COMPLIANCE_HOLD>AVAILABLE',
        'OBSERVED>REVERSED', 'CONFIRMING>REVERSED', 'KYT_PENDING>REVERSED', 'COMPLIANCE_HOLD>REVERSED',
        'AVAILABLE>REVERSED');
CREATE TRIGGER wallet_deposits_guard BEFORE INSERT OR UPDATE ON wallet_deposits
    FOR EACH ROW EXECUTE FUNCTION wallet_deposit_guard();
CREATE TRIGGER wallet_deposits_guard_journal BEFORE UPDATE ON wallet_deposits
    FOR EACH ROW EXECUTE FUNCTION wallet_deposit_journal();
CREATE CONSTRAINT TRIGGER wallet_deposits_commit_journal AFTER UPDATE ON wallet_deposits
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION wallet_deposit_journal();

-- What an operator did with money on hold. One at a time, so a return and a
-- release can never both take the same money.
CREATE TABLE wallet_hold_actions (
    entity_id text NOT NULL,
    action_id text NOT NULL CHECK (action_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    -- The deposit, or the payment that came back.
    deposit_id text,
    bounce_id text,
    -- A payment of an earlier action that turned out to be paid. This action only
    -- books it and sends nothing.
    late_payout_id text,
    currency text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('RETURN', 'RELEASE')),
    amount numeric NOT NULL CONSTRAINT wallet_hold_actions_amount_amount CHECK (valid_wallet_amount(currency, amount)),
    status text NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'COMPLETED', 'CANCELLED')),
    -- What left the hold: paid to the sender or released, and the fee kept from it.
    settled numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_hold_actions_settled_amount CHECK (valid_wallet_amount(currency, settled)),
    charged_fee numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_hold_actions_charged_fee_amount CHECK (valid_wallet_amount(currency, charged_fee)),
    requested_by text NOT NULL CHECK (requested_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    approved_by text NOT NULL CHECK (approved_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    evidence_reference text NOT NULL CHECK (evidence_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    journal_id bigint,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    status_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, action_id),
    FOREIGN KEY (entity_id, deposit_id, currency) REFERENCES wallet_deposits (entity_id, deposit_id, currency),
    FOREIGN KEY (entity_id, journal_id) REFERENCES journals (entity_id, id),
    CONSTRAINT wallet_hold_source CHECK (num_nonnulls(deposit_id, bounce_id) = 1),
    CONSTRAINT wallet_hold_moves CHECK (amount > 0),
    CONSTRAINT wallet_hold_late CHECK (late_payout_id IS NULL OR (kind = 'RETURN' AND charged_fee = 0)),
    CONSTRAINT wallet_hold_two_people CHECK (requested_by <> approved_by),
    CONSTRAINT wallet_hold_result CHECK (CASE status
        WHEN 'COMPLETED' THEN journal_id IS NOT NULL AND settled > 0 AND settled + charged_fee <= amount AND (kind = 'RETURN' OR settled = amount)
        ELSE journal_id IS NULL AND settled = 0 AND charged_fee = 0 END)
);
CREATE UNIQUE INDEX wallet_hold_one_action ON wallet_hold_actions (entity_id, deposit_id) WHERE status = 'PENDING';
CREATE UNIQUE INDEX wallet_hold_one_bounce_action ON wallet_hold_actions (entity_id, bounce_id) WHERE status = 'PENDING';
-- The checks by source read ended actions as well, under the lock of the source.
CREATE INDEX wallet_hold_actions_deposit ON wallet_hold_actions (entity_id, deposit_id) WHERE deposit_id IS NOT NULL;
CREATE INDEX wallet_hold_actions_bounce ON wallet_hold_actions (entity_id, bounce_id) WHERE bounce_id IS NOT NULL;
CREATE TABLE wallet_deposit_events (
    entity_id text NOT NULL,
    deposit_id text NOT NULL,
    revision bigint NOT NULL,
    from_status text,
    to_status text NOT NULL,
    actor text NOT NULL CHECK (actor ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    reason_code text NOT NULL DEFAULT '' CHECK (reason_code ~ '^([A-Z][A-Z0-9_]{0,63})?$'),
    source_reference text CHECK (source_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, deposit_id, revision),
    FOREIGN KEY (entity_id, deposit_id) REFERENCES wallet_deposits (entity_id, deposit_id)
);

-- What two people publish: the automatic limits, the fees and the switches. The first
-- one proposes a version with all its columns, and somebody else approves exactly that.
-- Only the narrowest step is taken by one person at once: a stop. The numbers are those
-- of the commands, and every published version comes from exactly one proposal.
-- Whether a proposal is too late or was overtaken follows from the clock and from the
-- current version, so neither is recorded.
CREATE TABLE wallet_policy_proposals (
    entity_id text NOT NULL,
    proposal_id text NOT NULL,
    kind text NOT NULL CHECK (kind ~ '^[A-Z][A-Z_]{0,39}$'),
    -- Which series of this kind: a currency, a rail, a switch.
    key text NOT NULL CHECK (key ~ '^[A-Z][A-Z0-9_]{0,31}(/[A-Z][A-Z0-9_]{0,31}){0,2}$'),
    -- The version that was current when it was written. Zero means none.
    expected_version bigint NOT NULL CHECK (expected_version >= 0),
    -- Every column of the published row that the proposal decides, as text or null.
    content jsonb NOT NULL CONSTRAINT wallet_policy_proposals_content_text
        CHECK (jsonb_typeof(content) = 'object' AND content <> '{}' AND NOT jsonb_path_exists(content, '$.* ? (@.type() <> "string" && @.type() <> "null")')),
    stop boolean NOT NULL DEFAULT false,
    reason text NOT NULL CHECK (btrim(reason) <> '' AND length(reason) <= 120),
    status text NOT NULL DEFAULT 'PROPOSED' CHECK (status IN ('PROPOSED', 'PUBLISHED', 'REJECTED', 'STALE')),
    requested_by text NOT NULL CHECK (requested_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    requested_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL,
    decided_by text CHECK (decided_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    decided_at timestamptz,
    decision_id text,
    decision_reason text CHECK (btrim(decision_reason) <> '' AND length(decision_reason) <= 120),
    published_version bigint CHECK (published_version > 0),
    PRIMARY KEY (entity_id, proposal_id),
    FOREIGN KEY (entity_id, proposal_id) REFERENCES ops_commands (entity_id, operation_id),
    FOREIGN KEY (entity_id, decision_id) REFERENCES ops_commands (entity_id, operation_id),
    CONSTRAINT wallet_policy_proposal_life CHECK (expires_at > requested_at AND expires_at <= requested_at + interval '7 days'),
    CONSTRAINT wallet_policy_proposal_decision CHECK (num_nulls(decided_by, decided_at, decision_id, decision_reason) IN (0, 4) AND (status = 'PROPOSED' OR decided_by IS NOT NULL)),
    CONSTRAINT wallet_policy_proposal_result CHECK ((status = 'PUBLISHED') = (published_version IS NOT NULL) AND published_version > expected_version),
    -- A stop is its own decision. Everything else needs a second command, and to take
    -- effect a second person. Whoever proposed it may withdraw it. A stop also ends what
    -- was proposed before it, whoever proposed that.
    CONSTRAINT wallet_policy_proposal_stop CHECK (NOT stop OR decided_by IS NOT NULL AND status NOT IN ('REJECTED', 'STALE')),
    CONSTRAINT wallet_policy_proposal_people CHECK (stop = (decision_id = proposal_id) AND (stop = (decided_by = requested_by) OR status IN ('REJECTED', 'STALE')))
);
CREATE UNIQUE INDEX wallet_policy_published ON wallet_policy_proposals (entity_id, kind, key, published_version) WHERE status = 'PUBLISHED';
CREATE INDEX wallet_policy_newest ON wallet_policy_proposals (entity_id, requested_at DESC, proposal_id DESC);
CREATE TRIGGER wallet_policy_proposals_clock BEFORE INSERT OR UPDATE ON wallet_policy_proposals
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('requested_at', 'decided_at');
CREATE TRIGGER wallet_policy_proposals_columns BEFORE UPDATE OR DELETE ON wallet_policy_proposals
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('status', 'decided_by', 'decided_at', 'decision_id', 'decision_reason', 'published_version');
CREATE TRIGGER wallet_policy_proposals_direct BEFORE UPDATE ON wallet_policy_proposals
    FOR EACH ROW WHEN (NEW.status = 'PUBLISHED') EXECUTE FUNCTION wallet_direct();
CREATE TRIGGER wallet_policy_proposals_once BEFORE UPDATE ON wallet_policy_proposals
    FOR EACH ROW WHEN (OLD.status <> 'PROPOSED') EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_policy_proposals_once_decided BEFORE UPDATE OF decided_by, decided_at, decision_id, decision_reason ON wallet_policy_proposals
    FOR EACH ROW WHEN (OLD.decided_by IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_policy_proposals_state BEFORE INSERT OR UPDATE ON wallet_policy_proposals
    FOR EACH ROW EXECUTE FUNCTION wallet_state('status', 'PROPOSED', 'PROPOSED>PUBLISHED', 'PROPOSED>REJECTED', 'PROPOSED>STALE');

-- Whoever is named as the author, or as the one who decides, has sent the command. Only
-- a stop ends the proposals of others without a decision about them.
-- +goose StatementBegin
CREATE FUNCTION wallet_policy_people() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT FROM ops_commands c WHERE c.entity_id = NEW.entity_id
        AND (c.operation_id = NEW.proposal_id AND c.actor <> NEW.requested_by OR c.operation_id = NEW.decision_id AND c.actor <> NEW.decided_by)) THEN
        RAISE EXCEPTION 'somebody else has sent this command' USING ERRCODE = 'LP013';
    END IF;
    IF NEW.status = 'STALE' AND NOT EXISTS (SELECT FROM ops_commands c WHERE c.entity_id = NEW.entity_id AND c.operation_id = NEW.decision_id AND c.action = 'WALLET_POLICY_STOP') THEN
        RAISE EXCEPTION 'nobody has stopped this' USING ERRCODE = 'LP013';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER wallet_policy_proposals_people AFTER INSERT OR UPDATE OF status, decided_by, decision_id ON wallet_policy_proposals
    FOR EACH ROW EXECUTE FUNCTION wallet_policy_people();

-- Whoever has decided also carries it out, in the same transaction.
-- +goose StatementBegin
CREATE FUNCTION wallet_policy_carried() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT FROM wallet_policy_proposals p WHERE p.entity_id = NEW.entity_id AND p.proposal_id = NEW.proposal_id AND p.status = 'PROPOSED') THEN
        RAISE EXCEPTION 'this decision was not carried out' USING ERRCODE = 'LP013';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER wallet_policy_proposals_carried AFTER INSERT OR UPDATE ON wallet_policy_proposals
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.status = 'PROPOSED' AND NEW.decided_by IS NOT NULL) EXECUTE FUNCTION wallet_policy_carried();

-- The only place with the names of these locks. Whoever acts under a version holds its
-- lock shared until the end of the transaction, and the next version takes it alone. A
-- request to have it alone is served before every shared one that comes later, so an
-- unbroken stream of customers does not delay it. Locks on rows give no such promise.
-- Read the version with a statement of its own, after the lock: a statement sees what
-- was committed before it began, not before it got the lock.
-- +goose StatementBegin
CREATE FUNCTION wallet_policy_name(kind text, org text, item text) RETURNS bigint LANGUAGE plpgsql IMMUTABLE AS $$
DECLARE
    name bigint := hashtextextended(CASE kind
        WHEN 'WITHDRAW_LIMITS' THEN 'withdraw/quota/' || org || '/' || item
        WHEN 'WITHDRAW_CLIENT' THEN 'withdraw/client/' || org || '/' || item
        WHEN 'WITHDRAW_FEES' THEN 'withdraw/fees/' || org
        WHEN 'RECON_LIMITS' THEN 'recon/limits/' || org
        WHEN 'WALLET_CONTROL' THEN 'wallet/halt/' || org || '/' || item END, 0);
BEGIN
    IF name IS NULL THEN
        RAISE EXCEPTION 'nothing to lock for %', kind USING ERRCODE = 'LP014';
    END IF;
    RETURN name;
END;
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION wallet_policy_lock(kind text, org text, item text, alone boolean) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
    name bigint := wallet_policy_name(kind, org, item);
BEGIN
    IF alone THEN
        PERFORM pg_advisory_xact_lock(name);
    ELSE
        PERFORM pg_advisory_xact_lock_shared(name);
    END IF;
END;
$$;
-- +goose StatementEnd
-- Whether this session has the lock alone already.
-- +goose StatementBegin
CREATE FUNCTION wallet_policy_held(kind text, org text, item text) RETURNS boolean LANGUAGE plpgsql AS $$
BEGIN
    RETURN EXISTS (SELECT FROM pg_locks l WHERE l.pid = pg_backend_pid() AND l.locktype = 'advisory' AND l.objsubid = 1 AND l.mode = 'ExclusiveLock'
        AND (l.classid::bigint << 32 | l.objid::bigint) = wallet_policy_name(kind, org, item));
END;
$$;
-- +goose StatementEnd
-- A transaction that still sees everything as it was when it began would go by an old
-- version, and miss what others have taken since, although it waited for the lock.
-- +goose StatementBegin
CREATE FUNCTION wallet_policy_fresh() RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    IF current_setting('transaction_isolation') <> 'read committed' THEN
        RAISE EXCEPTION 'this is judged by what is committed now' USING ERRCODE = 'LP014';
    END IF;
END;
$$;
-- +goose StatementEnd

-- The name of a series, and the content of a published row: every column that the
-- record itself does not explain, in the shortest writing. A column that is added later
-- belongs to it at once, so no proposal without it can be published.
-- +goose StatementBegin
CREATE FUNCTION wallet_policy_key(fact jsonb, series text[]) RETURNS text LANGUAGE sql IMMUTABLE AS $$
    SELECT string_agg(fact ->> s.name, '/' ORDER BY s.n) FROM unnest(series) WITH ORDINALITY s(name, n);
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION wallet_policy_content(fact jsonb, version text, series text[]) RETURNS jsonb LANGUAGE sql IMMUTABLE AS $$
    SELECT jsonb_object_agg(c.key, CASE jsonb_typeof(c.value) WHEN 'number' THEN trim_scale((c.value #>> '{}')::numeric)::text ELSE c.value #>> '{}' END)
    FROM jsonb_each(fact - version - series - '{entity_id,proposal_id,requested_by,approved_by,reason,created_at,changed_at}'::text[]) c;
$$;
-- +goose StatementEnd

-- Arguments: kind, then the columns that name the series.
-- +goose StatementBegin
CREATE FUNCTION wallet_policy_alone() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM wallet_policy_lock(TG_ARGV[0], NEW.entity_id, wallet_policy_key(to_jsonb(NEW), TG_ARGV[1:]), true);
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- Publishes the proposal together with the row, or refuses the row. Arguments: kind,
-- version column, what a stop writes ('' where one person cannot stop anything), then
-- the columns that name the series.
-- +goose StatementBegin
CREATE FUNCTION wallet_policy_publish() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    fact jsonb := to_jsonb(NEW);
    series text[] := TG_ARGV[3:];
    previous jsonb;
    plan wallet_policy_proposals%ROWTYPE;
BEGIN
    SELECT * INTO plan FROM wallet_policy_proposals p WHERE p.entity_id = NEW.entity_id AND p.proposal_id = NEW.proposal_id FOR UPDATE;
    IF plan.status IS DISTINCT FROM 'PROPOSED' OR (plan.kind, plan.key, plan.requested_by, plan.decided_by) IS DISTINCT FROM
       (TG_ARGV[0], wallet_policy_key(fact, series), NEW.requested_by, coalesce(NEW.approved_by, NEW.requested_by)) THEN
        RAISE EXCEPTION 'nobody has approved this version of %', TG_TABLE_NAME USING ERRCODE = 'LP013';
    END IF;
    -- The time of the decision is the database's own, and it was carried out at once.
    IF plan.expires_at <= plan.decided_at THEN
        RAISE EXCEPTION 'the proposal has expired' USING ERRCODE = 'LP013';
    END IF;
    -- The numbers of a series need not follow each other: fees share one count.
    IF TG_OP = 'UPDATE' THEN
        previous := to_jsonb(OLD);
    ELSE
        EXECUTE format('SELECT to_jsonb(s) FROM %s s WHERE s.entity_id = ($1).entity_id AND s.%2$I < ($1).%2$I AND %3$s ORDER BY s.%2$I DESC LIMIT 1',
            TG_RELID::regclass, TG_ARGV[1], (SELECT string_agg(format('s.%1$I IS NOT DISTINCT FROM ($1).%1$I', k), ' AND ') FROM unnest(series) k))
            INTO previous USING NEW;
    END IF;
    IF plan.expected_version <> coalesce((previous ->> TG_ARGV[1])::bigint, 0) THEN
        RAISE EXCEPTION 'another version was published since the proposal' USING ERRCODE = 'LP013';
    END IF;
    IF plan.content IS DISTINCT FROM wallet_policy_content(fact, TG_ARGV[1], series) OR fact ? 'reason' AND fact ->> 'reason' <> plan.reason THEN
        RAISE EXCEPTION 'this is not what was proposed' USING ERRCODE = 'LP013';
    END IF;
    IF plan.stop <> (NEW.approved_by IS NULL)
       OR plan.stop AND plan.content IS DISTINCT FROM wallet_policy_content(previous, TG_ARGV[1], series) || nullif(TG_ARGV[2], '')::jsonb THEN
        RAISE EXCEPTION 'one person may stop, and change nothing else' USING ERRCODE = 'LP013';
    END IF;
    UPDATE wallet_policy_proposals p SET status = 'PUBLISHED', published_version = (fact ->> TG_ARGV[1])::bigint
    WHERE p.entity_id = plan.entity_id AND p.proposal_id = plan.proposal_id;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

-- The customer's four automatic limits, as published. A withdrawal keeps the
-- version it was judged by. All four at zero send everything to a person.
CREATE TABLE withdraw_auto_policies (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    currency text NOT NULL CHECK (currency IN ('USD', 'USDT')),
    version bigint NOT NULL CHECK (version > 0),
    single_limit numeric NOT NULL CONSTRAINT withdraw_auto_policies_single_limit_amount CHECK (valid_wallet_amount(currency, single_limit)),
    client_day_limit numeric NOT NULL CONSTRAINT withdraw_auto_policies_client_day_limit_amount CHECK (valid_wallet_amount(currency, client_day_limit)),
    global_hour_limit numeric NOT NULL CONSTRAINT withdraw_auto_policies_global_hour_limit_amount CHECK (valid_wallet_amount(currency, global_hour_limit)),
    global_day_limit numeric NOT NULL CONSTRAINT withdraw_auto_policies_global_day_limit_amount CHECK (valid_wallet_amount(currency, global_day_limit)),
    target_cooldown_hours integer NOT NULL CHECK (target_cooldown_hours BETWEEN 0 AND 720),
    -- Up to here one person approves what was sent to a person. Without a value it takes two.
    review_single_limit numeric CONSTRAINT withdraw_auto_policies_review_single_limit_amount CHECK (review_single_limit IS NULL OR valid_wallet_amount(currency, review_single_limit)),
    proposal_id text NOT NULL,
    requested_by text NOT NULL CHECK (requested_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    -- Nobody has approved a stop.
    approved_by text CHECK (approved_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, currency, version),
    FOREIGN KEY (entity_id, proposal_id) REFERENCES wallet_policy_proposals (entity_id, proposal_id),
    CONSTRAINT withdraw_policy_two_people CHECK (approved_by IS NULL OR requested_by <> approved_by),
    CONSTRAINT withdraw_policy_order CHECK (single_limit <= client_day_limit AND client_day_limit <= global_day_limit
        AND single_limit <= global_hour_limit AND global_hour_limit <= global_day_limit)
);
CREATE TRIGGER withdraw_auto_policies_clock BEFORE INSERT ON withdraw_auto_policies
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER withdraw_auto_policies_lock BEFORE INSERT ON withdraw_auto_policies
    FOR EACH ROW EXECUTE FUNCTION wallet_policy_alone('WITHDRAW_LIMITS', 'currency');
CREATE TRIGGER withdraw_auto_policies_version BEFORE INSERT ON withdraw_auto_policies
    FOR EACH ROW EXECUTE FUNCTION wallet_append_version('version', 'entity_id', 'currency');
CREATE TRIGGER withdraw_auto_policies_publish AFTER INSERT ON withdraw_auto_policies
    FOR EACH ROW EXECUTE FUNCTION wallet_policy_publish('WITHDRAW_LIMITS', 'version', '{"single_limit":"0","client_day_limit":"0","global_hour_limit":"0","global_day_limit":"0"}', 'currency');
CREATE TRIGGER withdraw_auto_policies_facts BEFORE UPDATE OR DELETE ON withdraw_auto_policies
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
-- The limits that a request is judged by. They stay the newest ones, and nobody else
-- takes a share of them, until the end of the transaction. The lock is taken alone at
-- once: two that had it shared could not both go on to have it alone.
-- +goose StatementBegin
CREATE FUNCTION withdraw_limits_now(org text, asset text) RETURNS withdraw_auto_policies LANGUAGE plpgsql AS $$
DECLARE
    found withdraw_auto_policies;
BEGIN
    PERFORM wallet_policy_fresh();
    PERFORM wallet_policy_lock('WITHDRAW_LIMITS', org, asset, true);
    SELECT * INTO found FROM withdraw_auto_policies l WHERE l.entity_id = org AND l.currency = asset ORDER BY l.version DESC LIMIT 1;
    RETURN found;
END;
$$;
-- +goose StatementEnd

-- What the customer pays for a withdrawal: a fixed part and a share of the amount,
-- rounded up to the smallest unit.
-- +goose StatementBegin
CREATE FUNCTION withdraw_fee(asset text, requested numeric, fixed numeric, rate numeric) RETURNS numeric LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT CASE asset WHEN 'USD' THEN ceil((fixed + requested * rate) * 100) * 0.01 WHEN 'USDT' THEN ceil((fixed + requested * rate) * 1000000) * 0.000001 END;
$$;
-- +goose StatementEnd

-- The fee of a rail as published, for a wire abroad also of who bears its charges. One
-- count for the whole organization, so that a number alone names a fee. The smallest
-- amount leaves something after the fee, and so does every larger one. Both bounds are
-- of the amount asked for, which includes the fee.
CREATE TABLE withdraw_fee_policies (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    revision bigint NOT NULL CHECK (revision > 0),
    rail text NOT NULL CHECK (rail IN ('USD_ABA', 'USD_SWIFT', 'ERC20', 'TRC20', 'SOL')),
    charge_bearer text CHECK (charge_bearer IN ('SHA', 'OUR')),
    fixed_fee numeric NOT NULL CONSTRAINT withdraw_fee_policies_fixed_fee_amount CHECK (valid_wallet_amount(CASE WHEN rail IN ('USD_ABA', 'USD_SWIFT') THEN 'USD' ELSE 'USDT' END, fixed_fee)),
    fee_rate numeric NOT NULL CHECK (valid_magnitude(fee_rate) AND scale(fee_rate) <= 8 AND fee_rate < 1),
    min_amount numeric NOT NULL CONSTRAINT withdraw_fee_policies_min_amount_amount CHECK (valid_wallet_amount(CASE WHEN rail IN ('USD_ABA', 'USD_SWIFT') THEN 'USD' ELSE 'USDT' END, min_amount)),
    max_amount numeric NOT NULL CONSTRAINT withdraw_fee_policies_max_amount_amount CHECK (valid_wallet_amount(CASE WHEN rail IN ('USD_ABA', 'USD_SWIFT') THEN 'USD' ELSE 'USDT' END, max_amount)),
    proposal_id text NOT NULL,
    requested_by text NOT NULL CHECK (requested_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    approved_by text NOT NULL CHECK (approved_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, revision),
    -- For the withdrawals that will name their fee.
    UNIQUE (entity_id, rail, revision),
    FOREIGN KEY (entity_id, proposal_id) REFERENCES wallet_policy_proposals (entity_id, proposal_id),
    CONSTRAINT withdraw_fee_two_people CHECK (requested_by <> approved_by),
    CONSTRAINT withdraw_fee_bearer CHECK ((charge_bearer IS NOT NULL) = (rail = 'USD_SWIFT')),
    CONSTRAINT withdraw_fee_range CHECK (min_amount <= max_amount),
    CONSTRAINT withdraw_fee_net CHECK (min_amount > withdraw_fee(CASE WHEN rail IN ('USD_ABA', 'USD_SWIFT') THEN 'USD' ELSE 'USDT' END, min_amount, fixed_fee, fee_rate))
);
CREATE TRIGGER withdraw_fee_policies_clock BEFORE INSERT ON withdraw_fee_policies
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER withdraw_fee_policies_lock BEFORE INSERT ON withdraw_fee_policies
    FOR EACH ROW EXECUTE FUNCTION wallet_policy_alone('WITHDRAW_FEES', 'rail', 'charge_bearer');
CREATE TRIGGER withdraw_fee_policies_version BEFORE INSERT ON withdraw_fee_policies
    FOR EACH ROW EXECUTE FUNCTION wallet_append_version('revision', 'entity_id');
CREATE TRIGGER withdraw_fee_policies_publish AFTER INSERT ON withdraw_fee_policies
    FOR EACH ROW EXECUTE FUNCTION wallet_policy_publish('WITHDRAW_FEES', 'revision', '', 'rail', 'charge_bearer');
CREATE TRIGGER withdraw_fee_policies_facts BEFORE UPDATE OR DELETE ON withdraw_fee_policies
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- settled is what the recipient was paid, without the fee.
CREATE TABLE wallet_withdrawals (
    entity_id text NOT NULL,
    -- The prefix keeps the numbers of all kinds of movements apart.
    withdrawal_id text NOT NULL CHECK (withdrawal_id ~ '^W-[a-zA-Z0-9]{1,62}$'),
    wallet_account_id text NOT NULL,
    client_withdrawal_id text NOT NULL CHECK (client_withdrawal_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$'),
    -- Keyed digest of the whole request. The same number with other content is a
    -- conflict and never a second withdrawal.
    intent_hmac bytea NOT NULL CHECK (octet_length(intent_hmac) = 32),
    intent_hmac_key_version integer NOT NULL CHECK (intent_hmac_key_version > 0),
    -- What was asked for, with the whole target and the address for questions, under a key
    -- that the staff who review payments have as well. No password, code or token.
    request_cipher bytea NOT NULL CHECK (octet_length(request_cipher) BETWEEN 29 AND 16384),
    request_key_version integer NOT NULL CHECK (request_key_version > 0),
    -- For the lists of the staff.
    contact_email_masked text NOT NULL CHECK (contact_email_masked ~ '^[!-?A-~]?[*]{3}@[a-z0-9.-]{1,253}$'),
    beneficiary_id text NOT NULL,
    rail text NOT NULL,
    currency text NOT NULL,
    charge_bearer text CHECK (charge_bearer IN ('SHA', 'OUR')),
    fee_revision bigint NOT NULL,
    requested numeric NOT NULL CONSTRAINT wallet_withdrawals_requested_amount CHECK (valid_wallet_amount(currency, requested)),
    fee numeric NOT NULL CONSTRAINT wallet_withdrawals_fee_amount CHECK (valid_wallet_amount(currency, fee)),
    settled numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_withdrawals_settled_amount CHECK (valid_wallet_amount(currency, settled)),
    charged_fee numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_withdrawals_charged_fee_amount CHECK (valid_wallet_amount(currency, charged_fee)),
    released numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_withdrawals_released_amount CHECK (valid_wallet_amount(currency, released)),
    remaining_frozen numeric NOT NULL CONSTRAINT wallet_withdrawals_remaining_frozen_amount CHECK (valid_wallet_amount(currency, remaining_frozen)),
    -- Sent back by the bank after it was paid. The final state stays.
    returned numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_withdrawals_returned_amount CHECK (valid_wallet_amount(currency, returned)),
    status text NOT NULL DEFAULT 'FROZEN_EVALUATING' CHECK (status IN (
        'FROZEN_EVALUATING', 'PENDING_REVIEW', 'PENDING_PAYOUT', 'DISPATCHING', 'SENT_PROCESSING', 'PARTIAL_SETTLED',
        'UNKNOWN_RECONCILING', 'COMPLETED', 'REJECTED_REFUNDED', 'FAILED_REFUNDED', 'PARTIAL_REFUNDED')),
    failure_reason text CHECK (failure_reason IN (
        'REVIEW_REJECTED', 'COMPLIANCE_REJECTED', 'BANK_REJECTED', 'NETWORK_REJECTED', 'RETURNED_TO_SENDER')),
    freeze_journal_id bigint NOT NULL,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    status_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    completed_at timestamptz,
    PRIMARY KEY (entity_id, withdrawal_id),
    CONSTRAINT wallet_withdrawal_request UNIQUE (entity_id, wallet_account_id, client_withdrawal_id),
    UNIQUE (entity_id, withdrawal_id, wallet_account_id, currency, requested),
    -- The target belongs to the same customer and account.
    CONSTRAINT wallet_withdrawal_target FOREIGN KEY (entity_id, wallet_account_id, beneficiary_id, rail, currency)
        REFERENCES wallet_beneficiaries (entity_id, wallet_account_id, beneficiary_id, rail, currency),
    CONSTRAINT wallet_withdrawal_terms FOREIGN KEY (entity_id, rail, fee_revision) REFERENCES withdraw_fee_policies (entity_id, rail, revision),
    FOREIGN KEY (entity_id, freeze_journal_id) REFERENCES journals (entity_id, id),
    CONSTRAINT wallet_withdrawal_bearer CHECK ((rail = 'USD_SWIFT') = (charge_bearer IS NOT NULL)),
    CONSTRAINT wallet_withdrawal_net CHECK (fee < requested AND settled <= requested - fee AND charged_fee <= fee),
    CONSTRAINT wallet_withdrawal_split CHECK (requested = settled + charged_fee + released + remaining_frozen),
    CONSTRAINT wallet_withdrawal_stage CHECK (CASE status
        WHEN 'UNKNOWN_RECONCILING' THEN released = 0 AND remaining_frozen > 0 AND (charged_fee = 0 OR settled > 0)
        WHEN 'PARTIAL_SETTLED' THEN released = 0 AND remaining_frozen > 0 AND settled > 0
        WHEN 'COMPLETED' THEN settled = requested - fee AND charged_fee = fee
        WHEN 'PARTIAL_REFUNDED' THEN settled > 0 AND released > 0 AND remaining_frozen = 0
        WHEN 'REJECTED_REFUNDED' THEN released = requested
        WHEN 'FAILED_REFUNDED' THEN released = requested
        ELSE remaining_frozen = requested END),
    CONSTRAINT wallet_withdrawal_returned CHECK (returned <= settled AND (returned = 0 OR status IN ('COMPLETED', 'PARTIAL_REFUNDED'))),
    CONSTRAINT wallet_withdrawal_ended CHECK ((completed_at IS NOT NULL) =
        (status IN ('COMPLETED', 'REJECTED_REFUNDED', 'FAILED_REFUNDED', 'PARTIAL_REFUNDED'))),
    CONSTRAINT wallet_withdrawal_reason CHECK (CASE WHEN status IN ('REJECTED_REFUNDED', 'FAILED_REFUNDED', 'PARTIAL_REFUNDED')
        THEN failure_reason IS NOT NULL ELSE failure_reason IS NULL OR returned > 0 END)
);
CREATE INDEX wallet_withdrawals_account ON wallet_withdrawals (entity_id, wallet_account_id, created_at DESC);
-- What counts towards the limits of a day: what ended in it, and whatever has not ended,
-- however old it is.
CREATE INDEX wallet_withdrawals_ended ON wallet_withdrawals (entity_id, currency, completed_at) INCLUDE (wallet_account_id, requested, status) WHERE completed_at IS NOT NULL;
CREATE INDEX wallet_withdrawals_unended ON wallet_withdrawals (entity_id, currency, wallet_account_id) INCLUDE (requested) WHERE completed_at IS NULL;
CREATE INDEX wallet_withdrawals_open ON wallet_withdrawals (status, status_at)
    WHERE status NOT IN ('COMPLETED', 'REJECTED_REFUNDED', 'FAILED_REFUNDED', 'PARTIAL_REFUNDED');
-- One external instruction for one source. dispatched_at is the only permission
-- to call the provider. It is written once, before the call.
CREATE TABLE wallet_payouts (
    entity_id text NOT NULL,
    payout_id text NOT NULL CHECK (payout_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    source text NOT NULL CHECK (source IN ('WITHDRAWAL', 'HOLD_RETURN')),
    withdrawal_id text,
    hold_action_id text,
    currency text NOT NULL,
    rail text NOT NULL CHECK (rail IN ('USD_ABA', 'USD_SWIFT', 'ERC20', 'TRC20', 'SOL')),
    -- The pool that pays, as the ledger names its owner.
    provider_account text NOT NULL CHECK (provider_account ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    amount numeric NOT NULL CONSTRAINT wallet_payouts_amount_amount CHECK (valid_wallet_amount(currency, amount)),
    -- Where a return goes. A withdrawal uses its beneficiary.
    target_cipher bytea CHECK (octet_length(target_cipher) BETWEEN 29 AND 16384),
    target_key_version integer CHECK (target_key_version > 0),
    status text NOT NULL DEFAULT 'PENDING' CHECK (status IN (
        'PENDING', 'DISPATCHED', 'SUCCEEDED', 'PARTIAL_PAID', 'FAILED_UNPAID', 'MANUAL_REVIEW', 'CANCELLED')),
    dispatched_by text CHECK (dispatched_by ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    dispatched_at timestamptz,
    -- Who settled the last contradiction between the reports, and in which case.
    resolved_by text CHECK (resolved_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    resolution_reference text CHECK (resolution_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    -- The later report from a query or a statement that shows it was not paid.
    unpaid_fact_no bigint,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    status_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, payout_id),
    UNIQUE (entity_id, payout_id, currency, amount),
    FOREIGN KEY (entity_id, withdrawal_id) REFERENCES wallet_withdrawals (entity_id, withdrawal_id),
    FOREIGN KEY (entity_id, hold_action_id) REFERENCES wallet_hold_actions (entity_id, action_id),
    CONSTRAINT wallet_payout_source CHECK (num_nonnulls(withdrawal_id, hold_action_id) = 1 AND (source = 'WITHDRAWAL') = (withdrawal_id IS NOT NULL)),
    CONSTRAINT wallet_payout_moves CHECK (amount > 0),
    CONSTRAINT wallet_payout_target CHECK (num_nonnulls(target_cipher, target_key_version) = CASE source WHEN 'WITHDRAWAL' THEN 0 ELSE 2 END),
    CONSTRAINT wallet_payout_resolution CHECK ((resolved_by IS NULL) = (resolution_reference IS NULL)),
    CONSTRAINT wallet_payout_sent CHECK (num_nonnulls(dispatched_at, dispatched_by) = CASE WHEN status IN ('PENDING', 'CANCELLED') THEN 0 ELSE 2 END)
);
-- A disputed payment and one decided by a person are left out, or a late report
-- about a failed payment could not be stored or settled once its successor
-- exists. The guard below stops the successor.
CREATE UNIQUE INDEX wallet_payout_withdrawal ON wallet_payouts (entity_id, withdrawal_id)
    WHERE status NOT IN ('FAILED_UNPAID', 'MANUAL_REVIEW', 'CANCELLED') AND resolved_by IS NULL;
CREATE UNIQUE INDEX wallet_payout_return ON wallet_payouts (entity_id, hold_action_id)
    WHERE status NOT IN ('FAILED_UNPAID', 'MANUAL_REVIEW', 'CANCELLED') AND resolved_by IS NULL;
-- The checks by source read every payment, also those left out above.
CREATE INDEX wallet_payouts_withdrawal ON wallet_payouts (entity_id, withdrawal_id) WHERE withdrawal_id IS NOT NULL;
CREATE INDEX wallet_payouts_action ON wallet_payouts (entity_id, hold_action_id) WHERE hold_action_id IS NOT NULL;
CREATE INDEX wallet_hold_actions_late ON wallet_hold_actions (entity_id, late_payout_id) WHERE late_payout_id IS NOT NULL;
ALTER TABLE wallet_hold_actions ADD CONSTRAINT wallet_hold_late_payout
    FOREIGN KEY (entity_id, late_payout_id) REFERENCES wallet_payouts (entity_id, payout_id);
-- Every observation of a payment, from whichever channel. Never overwritten. A
-- message is none, see channel_lookups.
CREATE TABLE wallet_payout_facts (
    entity_id text NOT NULL,
    payout_id text NOT NULL,
    fact_no bigint NOT NULL,
    currency text NOT NULL,
    requested numeric NOT NULL,
    outcome text NOT NULL CHECK (outcome IN ('UNKNOWN', 'ACCEPTED', 'PARTIAL', 'SUCCEEDED', 'FAILED_UNPAID')),
    settled numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_payout_facts_settled_amount CHECK (valid_wallet_amount(currency, settled)),
    failed numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_payout_facts_failed_amount CHECK (valid_wallet_amount(currency, failed)),
    cost_asset text,
    cost_amount numeric CONSTRAINT wallet_payout_facts_cost_amount_amount CHECK (valid_wallet_amount(cost_asset, cost_amount) OR cost_amount IS NULL),
    external_reference text CHECK (external_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    channel text NOT NULL CHECK (channel IN ('RESPONSE', 'QUERY', 'STATEMENT')),
    source_reference text CHECK (source_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    observed_at timestamptz NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, payout_id, fact_no),
    CONSTRAINT wallet_payout_fact_once UNIQUE (entity_id, payout_id, channel, source_reference),
    CONSTRAINT wallet_payout_fact_amount FOREIGN KEY (entity_id, payout_id, currency, requested)
        REFERENCES wallet_payouts (entity_id, payout_id, currency, amount),
    CONSTRAINT wallet_payout_fact_cost CHECK ((cost_asset IS NULL) = (cost_amount IS NULL)),
    CONSTRAINT wallet_payout_fact_split CHECK (settled + failed <= requested AND CASE outcome
        WHEN 'SUCCEEDED' THEN settled = requested WHEN 'FAILED_UNPAID' THEN failed = requested
        WHEN 'PARTIAL' THEN settled > 0 AND settled < requested ELSE settled = 0 AND failed = 0 END)
);

ALTER TABLE wallet_payouts ADD CONSTRAINT wallet_payout_unpaid_fact
    FOREIGN KEY (entity_id, payout_id, unpaid_fact_no) REFERENCES wallet_payout_facts (entity_id, payout_id, fact_no);

-- Money that a bank or a chain sent back after it was paid. The payment keeps
-- its end, and the money waits here for a person, like a deposit on hold.
CREATE TABLE wallet_payout_bounces (
    entity_id text NOT NULL,
    bounce_id text NOT NULL CHECK (bounce_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    payout_id text NOT NULL,
    transfer_id text NOT NULL,
    -- The customer of the payment. Empty when the money was never claimed.
    wallet_account_id text,
    currency text NOT NULL,
    -- What the customer is owed again. We may bear what was withheld on the way.
    amount numeric NOT NULL CONSTRAINT wallet_payout_bounces_amount_amount CHECK (valid_wallet_amount(currency, amount)),
    journal_id bigint NOT NULL,
    returned numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_payout_bounces_returned_amount CHECK (valid_wallet_amount(currency, returned)),
    released numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_payout_bounces_released_amount CHECK (valid_wallet_amount(currency, released)),
    remaining numeric NOT NULL CONSTRAINT wallet_payout_bounces_remaining_amount CHECK (valid_wallet_amount(currency, remaining)),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    changed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, bounce_id),
    UNIQUE (entity_id, bounce_id, currency),
    CONSTRAINT wallet_payout_bounce_transfer UNIQUE (entity_id, transfer_id),
    CONSTRAINT wallet_payout_bounce_journal UNIQUE (entity_id, journal_id),
    FOREIGN KEY (entity_id, payout_id) REFERENCES wallet_payouts (entity_id, payout_id),
    FOREIGN KEY (entity_id, transfer_id) REFERENCES channel_transfers (entity_id, transfer_id),
    FOREIGN KEY (entity_id, wallet_account_id) REFERENCES wallet_accounts (entity_id, wallet_account_id),
    FOREIGN KEY (entity_id, journal_id) REFERENCES journals (entity_id, id),
    CONSTRAINT wallet_payout_bounce_split CHECK (amount > 0 AND amount = returned + released + remaining)
);
CREATE INDEX wallet_payout_bounces_payout ON wallet_payout_bounces (entity_id, payout_id);
ALTER TABLE wallet_hold_actions ADD CONSTRAINT wallet_hold_bounce
    FOREIGN KEY (entity_id, bounce_id, currency) REFERENCES wallet_payout_bounces (entity_id, bounce_id, currency);

-- What left for one order beyond what the order could book, because two payments
-- of it were paid or a refund came first. The database writes OWED and WITHDRAWN.
-- RETURNED is money that came back and covers the debt.
CREATE TABLE wallet_overpayments (
    overpayment_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entity_id text NOT NULL,
    payout_id text NOT NULL,
    -- Empty when nobody has claimed the money that was sent back.
    wallet_account_id text,
    currency text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('OWED', 'WITHDRAWN', 'RETURNED')),
    amount numeric NOT NULL CONSTRAINT wallet_overpayments_amount_amount CHECK (valid_wallet_amount(currency, amount)),
    transfer_id text,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (entity_id, payout_id) REFERENCES wallet_payouts (entity_id, payout_id),
    FOREIGN KEY (entity_id, wallet_account_id) REFERENCES wallet_accounts (entity_id, wallet_account_id),
    FOREIGN KEY (entity_id, transfer_id) REFERENCES channel_transfers (entity_id, transfer_id),
    CONSTRAINT wallet_overpayment_transfer UNIQUE (entity_id, transfer_id),
    CONSTRAINT wallet_overpayment_evidence CHECK ((kind = 'RETURNED') = (transfer_id IS NOT NULL)),
    CONSTRAINT wallet_overpayment_moves CHECK (amount > 0)
);
CREATE INDEX wallet_overpayments_account ON wallet_overpayments (entity_id, wallet_account_id);
CREATE INDEX wallet_overpayments_payout ON wallet_overpayments (entity_id, payout_id);

-- One person stops and two people open. Without a row it is stopped.
CREATE TABLE wallet_controls (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    control text NOT NULL CHECK (control IN ('WITHDRAWAL', 'PAYOUT')),
    version bigint NOT NULL DEFAULT 1,
    halted boolean NOT NULL,
    proposal_id text NOT NULL,
    requested_by text NOT NULL CHECK (requested_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    approved_by text CHECK (approved_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    reason text NOT NULL CHECK (btrim(reason) <> '' AND length(reason) <= 120),
    changed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, control),
    FOREIGN KEY (entity_id, proposal_id) REFERENCES wallet_policy_proposals (entity_id, proposal_id),
    CONSTRAINT wallet_control_two_people CHECK (approved_by IS NULL OR requested_by <> approved_by)
);

CREATE TABLE wallet_control_events (
    entity_id text NOT NULL,
    control text NOT NULL,
    version bigint NOT NULL,
    halted boolean NOT NULL,
    proposal_id text NOT NULL,
    requested_by text NOT NULL CHECK (requested_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    approved_by text CHECK (approved_by ~ '^[a-z0-9][a-z0-9_.-]{0,119}$'),
    reason text NOT NULL,
    changed_at timestamptz NOT NULL,
    PRIMARY KEY (entity_id, control, version),
    FOREIGN KEY (entity_id, control) REFERENCES wallet_controls (entity_id, control),
    FOREIGN KEY (entity_id, proposal_id) REFERENCES wallet_policy_proposals (entity_id, proposal_id)
);

-- The history is written by the switch itself, never by a caller.
-- +goose StatementBegin
CREATE FUNCTION wallet_control_log() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO wallet_control_events (entity_id, control, version, halted, proposal_id, requested_by, approved_by, reason, changed_at)
    VALUES (NEW.entity_id, NEW.control, NEW.version, NEW.halted, NEW.proposal_id, NEW.requested_by, NEW.approved_by, NEW.reason, NEW.changed_at);
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER wallet_controls_clock BEFORE INSERT OR UPDATE ON wallet_controls
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('+changed_at');
CREATE TRIGGER wallet_controls_columns BEFORE UPDATE OR DELETE ON wallet_controls
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('version', 'halted', 'proposal_id', 'requested_by', 'approved_by', 'reason', 'changed_at');
CREATE TRIGGER wallet_controls_lock BEFORE INSERT OR UPDATE ON wallet_controls
    FOR EACH ROW EXECUTE FUNCTION wallet_policy_alone('WALLET_CONTROL', 'control');
CREATE TRIGGER wallet_controls_once_first BEFORE INSERT ON wallet_controls
    FOR EACH ROW WHEN (NEW.version <> 1) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_controls_revision BEFORE UPDATE ON wallet_controls
    FOR EACH ROW EXECUTE FUNCTION wallet_next_revision('version');
CREATE TRIGGER wallet_controls_log AFTER INSERT OR UPDATE ON wallet_controls
    FOR EACH ROW EXECUTE FUNCTION wallet_control_log();
CREATE TRIGGER wallet_controls_publish AFTER INSERT OR UPDATE ON wallet_controls
    FOR EACH ROW EXECUTE FUNCTION wallet_policy_publish('WALLET_CONTROL', 'version', '{"halted":"true"}', 'control');
CREATE TRIGGER wallet_control_events_direct BEFORE INSERT ON wallet_control_events
    FOR EACH ROW EXECUTE FUNCTION wallet_direct();
CREATE TRIGGER wallet_control_events_facts BEFORE UPDATE OR DELETE ON wallet_control_events
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- All payments of the same money: of one withdrawal, or of every action on one
-- deposit or on one returned payment. Whoever adds a report, ends a payment, an
-- action or an order, or sends, takes the lock on that source first.
-- +goose StatementBegin
CREATE FUNCTION wallet_payouts_of(org text, withdrawal text, deposit text, bounce text) RETURNS SETOF wallet_payouts LANGUAGE sql STABLE AS $$
    SELECT p.* FROM wallet_payouts p WHERE p.entity_id = org AND p.withdrawal_id = withdrawal
    UNION ALL
    SELECT p.* FROM wallet_hold_actions a JOIN wallet_payouts p ON p.entity_id = a.entity_id AND p.hold_action_id = a.action_id
    WHERE a.entity_id = org AND (a.deposit_id = deposit OR a.bounce_id = bounce);
$$;
-- +goose StatementEnd
-- The largest amount that any report calls paid. A payment that a person decided
-- was not paid counts as nothing.
-- +goose StatementBegin
CREATE FUNCTION wallet_paid(p wallet_payouts) RETURNS numeric LANGUAGE sql STABLE AS $$
    SELECT CASE p.status WHEN 'FAILED_UNPAID' THEN 0 ELSE coalesce(max(f.settled), 0) END
    FROM wallet_payout_facts f WHERE f.entity_id = p.entity_id AND f.payout_id = p.payout_id;
$$;
-- +goose StatementEnd
-- paid is what left, booked what the source has settled, room what it can still
-- settle, owed what left beyond both and returned what came back of that.
-- unbooked left as well and still has to be settled.
-- +goose StatementBegin
CREATE FUNCTION wallet_payments(org text, withdrawal text, action text, deposit text, bounce text, OUT pending boolean, OUT disputed boolean,
    OUT owner text, OUT sent boolean, OUT paid numeric, OUT booked numeric, OUT room numeric, OUT owed numeric, OUT returned numeric, OUT unbooked numeric)
LANGUAGE plpgsql AS $$
BEGIN
    IF action IS NOT NULL THEN
        SELECT a.deposit_id, a.bounce_id INTO deposit, bounce FROM wallet_hold_actions a WHERE a.entity_id = org AND a.action_id = action;
    END IF;
    PERFORM FROM wallet_withdrawals w WHERE w.entity_id = org AND w.withdrawal_id = withdrawal FOR NO KEY UPDATE;
    PERFORM FROM wallet_deposits d WHERE d.entity_id = org AND d.deposit_id = deposit FOR NO KEY UPDATE;
    PERFORM FROM wallet_payout_bounces b WHERE b.entity_id = org AND b.bounce_id = bounce FOR NO KEY UPDATE;
    SELECT coalesce(bool_or(p.status IN ('PENDING', 'DISPATCHED')), false), coalesce(bool_or(p.status = 'MANUAL_REVIEW'), false),
        coalesce(bool_or(p.dispatched_at IS NOT NULL), false), coalesce(sum(wallet_paid(p)), 0)
    INTO pending, disputed, sent, paid FROM wallet_payouts_of(org, withdrawal, deposit, bounce) p;
    SELECT coalesce(sum(CASE o.kind WHEN 'OWED' THEN o.amount WHEN 'WITHDRAWN' THEN -o.amount END), 0), coalesce(sum(o.amount) FILTER (WHERE o.kind = 'RETURNED'), 0)
    INTO owed, returned FROM wallet_payouts_of(org, withdrawal, deposit, bounce) p JOIN wallet_overpayments o USING (entity_id, payout_id);
    IF withdrawal IS NOT NULL THEN
        SELECT w.wallet_account_id, w.settled, CASE WHEN w.completed_at IS NULL THEN w.requested - w.fee - w.settled ELSE 0 END INTO owner, booked, room
        FROM wallet_withdrawals w WHERE w.entity_id = org AND w.withdrawal_id = withdrawal;
    ELSE
        SELECT coalesce(sum(a.settled), 0) INTO booked FROM wallet_hold_actions a
        WHERE a.entity_id = org AND a.kind = 'RETURN' AND (a.deposit_id = deposit OR a.bounce_id = bounce);
        SELECT x.wallet_account_id, x.remaining INTO owner, room FROM (
            SELECT d.wallet_account_id, d.remaining FROM wallet_deposits d WHERE d.entity_id = org AND d.deposit_id = deposit
            UNION ALL
            SELECT b.wallet_account_id, b.remaining FROM wallet_payout_bounces b WHERE b.entity_id = org AND b.bounce_id = bounce) x;
    END IF;
    unbooked := paid - booked - owed;
END;
$$;
-- +goose StatementEnd

-- Record what left beyond what its source can book, or take it off again after a
-- decision that a payment was not paid. It is charged to the payment whose state
-- changed last, the one that came late. While something is owed, the account it
-- was first owed by stays the same, also when somebody else claims the deposit,
-- and taking it off goes to that account. Meets every payment of the account that
-- is on its way.
-- +goose StatementBegin
CREATE FUNCTION wallet_overpaid(org text, withdrawal text, action text, deposit text, bounce text) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
    payments record;
    change numeric;
BEGIN
    IF action IS NOT NULL THEN
        SELECT a.deposit_id, a.bounce_id INTO deposit, bounce FROM wallet_hold_actions a WHERE a.entity_id = org AND a.action_id = action;
    END IF;
    SELECT * INTO STRICT payments FROM wallet_payments(org, withdrawal, NULL, deposit, bounce);
    change := greatest(payments.paid - payments.booked - payments.room, 0) - payments.owed;
    IF change = 0 THEN
        RETURN;
    END IF;
    IF change < 0 OR payments.owed <> payments.returned THEN
        SELECT o.wallet_account_id INTO payments.owner FROM wallet_payouts_of(org, withdrawal, deposit, bounce) p JOIN wallet_overpayments o USING (entity_id, payout_id)
        ORDER BY o.overpayment_id DESC LIMIT 1;
    END IF;
    PERFORM FROM wallet_accounts a WHERE a.entity_id = org AND a.wallet_account_id = payments.owner FOR NO KEY UPDATE;
    INSERT INTO wallet_overpayments (entity_id, payout_id, wallet_account_id, currency, kind, amount)
    SELECT org, o.payout_id, payments.owner, o.currency, CASE WHEN change > 0 THEN 'OWED' ELSE 'WITHDRAWN' END, abs(change)
    FROM wallet_payouts_of(org, withdrawal, deposit, bounce) o WHERE change < 0 OR wallet_paid(o) > 0
    ORDER BY o.status_at DESC, o.payout_id LIMIT 1;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION wallet_overpaid_payment() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM wallet_overpaid(p.entity_id, p.withdrawal_id, p.hold_action_id, NULL, NULL)
    FROM wallet_payouts p WHERE p.entity_id = NEW.entity_id AND p.payout_id = NEW.payout_id;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
-- At commit, once the order and its actions agree. A fee takes room as well.
-- +goose StatementBegin
CREATE FUNCTION wallet_overpaid_source() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM wallet_overpaid(NEW.entity_id, NULL, NULL, to_jsonb(NEW) ->> 'deposit_id', to_jsonb(NEW) ->> 'bounce_id');
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

-- Money that came back covers a debt before it is anybody's again. While a
-- payment is under review there may be no debt, and what came back may be the
-- customer's. It waits as a transfer until somebody has decided.
-- +goose StatementBegin
CREATE FUNCTION wallet_overpayment_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    payments record;
BEGIN
    SELECT s.owed - s.returned AS due, s.disputed, p.withdrawal_id, a.deposit_id, a.bounce_id INTO payments
    FROM wallet_payouts p LEFT JOIN wallet_hold_actions a ON a.entity_id = p.entity_id AND a.action_id = p.hold_action_id,
        wallet_payments(p.entity_id, p.withdrawal_id, p.hold_action_id, NULL, NULL) s
    WHERE p.entity_id = NEW.entity_id AND p.payout_id = NEW.payout_id;
    IF payments.disputed THEN
        RAISE EXCEPTION 'a payment of this money is under review' USING ERRCODE = 'LP013';
    END IF;
    IF NEW.amount IS DISTINCT FROM (SELECT least(t.amount, payments.due) FROM channel_transfers t JOIN wallet_payouts p ON p.entity_id = t.entity_id
            AND p.payout_id = t.payout_reference AND (p.currency, p.rail, p.provider_account) = (t.asset, t.network, t.provider_account)
        WHERE t.entity_id = NEW.entity_id AND t.transfer_id = NEW.transfer_id AND t.kind = 'PAYOUT_RETURN' AND p.payout_id = NEW.payout_id AND p.currency = NEW.currency)
       OR NEW.wallet_account_id IS DISTINCT FROM (SELECT o.wallet_account_id
        FROM wallet_payouts_of(NEW.entity_id, payments.withdrawal_id, payments.deposit_id, payments.bounce_id) p JOIN wallet_overpayments o USING (entity_id, payout_id)
        ORDER BY o.overpayment_id DESC LIMIT 1)
       OR EXISTS (SELECT FROM wallet_payout_bounces b WHERE b.entity_id = NEW.entity_id AND b.transfer_id = NEW.transfer_id) THEN
        RAISE EXCEPTION 'the money that came back does not cover this debt' USING ERRCODE = 'LP014';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER wallet_overpayments_clock BEFORE INSERT ON wallet_overpayments
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('recorded_at');
CREATE TRIGGER wallet_overpayments_direct BEFORE INSERT ON wallet_overpayments
    FOR EACH ROW WHEN (NEW.kind <> 'RETURNED') EXECUTE FUNCTION wallet_direct();
CREATE TRIGGER wallet_overpayments_guard BEFORE INSERT ON wallet_overpayments
    FOR EACH ROW WHEN (NEW.kind = 'RETURNED') EXECUTE FUNCTION wallet_overpayment_guard();
CREATE TRIGGER wallet_overpayments_facts BEFORE UPDATE OR DELETE ON wallet_overpayments
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- +goose StatementBegin
CREATE FUNCTION wallet_hold_action_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    hold record;
    payments record;
    own record;
BEGIN
    SELECT * INTO STRICT payments FROM wallet_payments(NEW.entity_id, NULL, NULL, NEW.deposit_id, NEW.bounce_id);
    IF TG_OP = 'INSERT' THEN
        IF NEW.bounce_id IS NULL THEN
            SELECT d.wallet_account_id AS owner, d.status = 'COMPLIANCE_HOLD' AS waiting, d.remaining INTO hold
            FROM wallet_deposits d WHERE d.entity_id = NEW.entity_id AND d.deposit_id = NEW.deposit_id;
        ELSE
            SELECT b.wallet_account_id AS owner, b.remaining > 0 AS waiting, b.remaining INTO hold
            FROM wallet_payout_bounces b WHERE b.entity_id = NEW.entity_id AND b.bounce_id = NEW.bounce_id;
        END IF;
        IF NOT hold.waiting OR NEW.amount > hold.remaining
           OR (NEW.kind = 'RELEASE' AND (NEW.amount <> hold.remaining OR hold.owner IS NULL)) THEN
            RAISE EXCEPTION 'the hold cannot be used this way' USING ERRCODE = 'LP013';
        END IF;
        -- An open payment belongs to an open action, and there is only one of those.
        IF payments.disputed OR (NEW.late_payout_id IS NULL AND payments.unbooked <> 0) THEN
            RAISE EXCEPTION 'an earlier payment of this money is under review or not booked' USING ERRCODE = 'LP013';
        END IF;
        -- All that this payment paid and no such action has booked, as far as the
        -- source has not booked it. An action with two payments may have ended with
        -- the amount of the other one, so its own amount says nothing here. Only
        -- a person's decision makes a payment late. Any other was booked by its own
        -- action, and its costs with it.
        IF NEW.late_payout_id IS NOT NULL THEN
            SELECT wallet_paid(p) - (SELECT coalesce(sum(a.settled), 0) FROM wallet_hold_actions a
                WHERE a.entity_id = p.entity_id AND a.late_payout_id = p.payout_id) AS paid
            INTO own FROM wallet_payouts_of(NEW.entity_id, NULL, NEW.deposit_id, NEW.bounce_id) p
            WHERE p.payout_id = NEW.late_payout_id AND p.resolved_by IS NOT NULL;
            IF NOT FOUND OR NEW.amount <> least(own.paid, payments.unbooked) THEN
                RAISE EXCEPTION 'the late payment came to another amount' USING ERRCODE = 'LP014';
            END IF;
        END IF;
        RETURN NEW;
    END IF;
    IF NEW.status <> OLD.status THEN
        SELECT coalesce(bool_or(p.status IN ('PENDING', 'DISPATCHED', 'MANUAL_REVIEW')), false) AS open, least(coalesce(sum(wallet_paid(p)), 0), max(p.amount)) AS paid
        INTO own FROM wallet_payouts p WHERE p.entity_id = NEW.entity_id AND p.hold_action_id = NEW.action_id;
        -- What its payments have paid decides a return, once no payment of the same
        -- money is open. Two of them may both have been paid, which is owed. Booking
        -- it brings the source closer to what left, so another amount may still wait.
        -- A release needs all of that booked. Cancelling moves nothing.
        IF (CASE WHEN NEW.status = 'CANCELLED' THEN own.open OR own.paid > 0
            WHEN payments.pending OR payments.disputed THEN true
            WHEN NEW.kind = 'RELEASE' THEN payments.unbooked <> 0
            WHEN NEW.late_payout_id IS NOT NULL THEN NEW.settled <> NEW.amount
            ELSE own.paid IS DISTINCT FROM NEW.settled END) THEN
            RAISE EXCEPTION 'a payment of this money has not ended this way' USING ERRCODE = 'LP013';
        END IF;
        -- The fee is what the payment was smaller by from the start.
        IF NEW.charged_fee > NEW.amount - (SELECT max(p.amount) FROM wallet_payouts p
            WHERE p.entity_id = NEW.entity_id AND p.hold_action_id = NEW.action_id) THEN
            RAISE EXCEPTION 'the fee of a return cannot be raised afterwards' USING ERRCODE = 'LP014';
        END IF;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- Where the payments of a withdrawal or an action left from and what the channel
-- charged for them, by the last report of each. A late payment shares that charge
-- with the action it was sent for, and what one of them has booked is gone.
-- +goose StatementBegin
CREATE FUNCTION wallet_payment_route(org text, withdrawal text, action text, late text, OUT rail text, OUT pools text[], OUT costs jsonb) LANGUAGE sql STABLE AS $$
    WITH sent AS (
        SELECT p.entity_id, p.payout_id, p.rail, p.provider_account, wallet_paid(p) > 0 AS paid FROM wallet_payouts p
        WHERE p.entity_id = org AND (p.withdrawal_id = withdrawal OR p.hold_action_id = action OR p.payout_id = late)
    ), beside AS (
        SELECT p.entity_id, p.payout_id, p.hold_action_id FROM wallet_payouts l JOIN wallet_payouts p USING (entity_id, hold_action_id)
        WHERE l.entity_id = org AND l.payout_id = late
    ), charged AS (
        (SELECT DISTINCT ON (f.payout_id) f.cost_asset, f.cost_amount FROM (SELECT entity_id, payout_id FROM sent UNION SELECT entity_id, payout_id FROM beside) s
            JOIN wallet_payout_facts f USING (entity_id, payout_id)
        WHERE f.cost_asset IS NOT NULL ORDER BY f.payout_id, f.fact_no DESC)
        UNION ALL
        SELECT e.currency, -e.amount FROM wallet_hold_actions a JOIN entries e USING (entity_id, journal_id)
            JOIN ledger_accounts c ON c.entity_id = e.entity_id AND c.account_key = e.account_key AND c.currency = e.currency
        WHERE a.entity_id = org AND a.action_id <> action AND c.subaccount IN ('channel_cost_wire', 'channel_cost_gas')
          AND EXISTS (SELECT FROM beside b WHERE b.hold_action_id = a.action_id OR b.payout_id = a.late_payout_id)
    )
    -- Without a paid one the order cannot end as paid, whatever its journal says.
    SELECT (SELECT max(s.rail) FROM sent s), (SELECT coalesce(array_agg(s.provider_account) FILTER (WHERE s.paid), array_agg(s.provider_account)) FROM sent s),
        (SELECT coalesce(jsonb_object_agg(c.cost_asset, c.total), '{}') FROM (SELECT cost_asset, sum(cost_amount) AS total FROM charged GROUP BY cost_asset) c);
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION wallet_hold_journal() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    hold record;
    route record;
BEGIN
    IF NEW.journal_id IS NULL THEN
        RETURN NEW;
    END IF;
    SELECT x.wallet_account_id AS owner, wallet_held_by(NEW.entity_id, x.journal_id) AS payer INTO hold FROM (
        SELECT d.wallet_account_id, d.journal_id FROM wallet_deposits d WHERE d.entity_id = NEW.entity_id AND d.deposit_id = NEW.deposit_id
        UNION ALL
        SELECT b.wallet_account_id, b.journal_id FROM wallet_payout_bounces b WHERE b.entity_id = NEW.entity_id AND b.bounce_id = NEW.bounce_id) x;
    SELECT * INTO route FROM wallet_payment_route(NEW.entity_id, NULL, NEW.action_id, NEW.late_payout_id);
    PERFORM wallet_check_journal(TG_WHEN, NEW.entity_id, NEW.journal_id, 'WALLET_HOLD_' || NEW.kind, NEW.action_id, hold.payer, hold.owner,
        NEW.currency, NEW.settled + NEW.charged_fee, NEW.charged_fee, route.rail, route.pools, route.costs);
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER wallet_hold_actions_clock BEFORE INSERT OR UPDATE ON wallet_hold_actions
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', '+status_at');
CREATE TRIGGER wallet_hold_actions_columns BEFORE UPDATE OR DELETE ON wallet_hold_actions
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('status', 'settled', 'charged_fee', 'journal_id', 'status_at');
CREATE TRIGGER wallet_hold_actions_state BEFORE INSERT OR UPDATE ON wallet_hold_actions
    FOR EACH ROW EXECUTE FUNCTION wallet_state('status', 'PENDING',
        'PENDING>COMPLETED', 'PENDING>CANCELLED');
CREATE TRIGGER wallet_hold_actions_guard BEFORE INSERT OR UPDATE ON wallet_hold_actions
    FOR EACH ROW EXECUTE FUNCTION wallet_hold_action_guard();
CREATE TRIGGER wallet_hold_actions_guard_journal BEFORE UPDATE ON wallet_hold_actions
    FOR EACH ROW EXECUTE FUNCTION wallet_hold_journal();
CREATE CONSTRAINT TRIGGER wallet_hold_actions_commit_journal AFTER UPDATE ON wallet_hold_actions
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION wallet_hold_journal();

-- Runs at commit for the order, its events and its actions.
-- +goose StatementBegin
CREATE FUNCTION wallet_deposit_ledger() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    head wallet_deposits;
BEGIN
    SELECT * INTO STRICT head FROM wallet_deposits WHERE entity_id = NEW.entity_id AND deposit_id = NEW.deposit_id;
    IF TG_TABLE_NAME = 'wallet_deposits' THEN
        PERFORM FROM wallet_deposit_events v WHERE v.entity_id = NEW.entity_id AND v.deposit_id = NEW.deposit_id
            AND v.revision = NEW.revision AND v.to_status = NEW.status;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'every change of a deposit needs its event' USING ERRCODE = 'LP016';
        END IF;
    END IF;
    IF (SELECT max(v.revision) FROM wallet_deposit_events v
        WHERE v.entity_id = head.entity_id AND v.deposit_id = head.deposit_id) > head.revision THEN
        RAISE EXCEPTION 'an event of a deposit needs its change' USING ERRCODE = 'LP016';
    END IF;
    IF (SELECT coalesce(sum(a.settled + a.charged_fee) FILTER (WHERE a.kind = 'RETURN'), 0) <> head.returned
            OR coalesce(sum(a.settled) FILTER (WHERE a.kind = 'RELEASE'), 0) <> head.released
            OR (count(*) FILTER (WHERE a.kind = 'RETURN' AND a.status = 'PENDING') = 1) <> (head.status = 'RETURNING')
            OR (count(*) FILTER (WHERE a.status = 'PENDING') > 0 AND head.status = 'REVERSED')
        FROM wallet_hold_actions a WHERE a.entity_id = head.entity_id AND a.deposit_id = head.deposit_id) THEN
        RAISE EXCEPTION 'the hold and its actions disagree' USING ERRCODE = 'LP016';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE CONSTRAINT TRIGGER wallet_deposits_ledger AFTER INSERT OR UPDATE ON wallet_deposits
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION wallet_deposit_ledger();
CREATE CONSTRAINT TRIGGER wallet_hold_actions_ledger AFTER INSERT OR UPDATE ON wallet_hold_actions
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.bounce_id IS NULL) EXECUTE FUNCTION wallet_deposit_ledger();
CREATE CONSTRAINT TRIGGER wallet_deposits_overpaid AFTER UPDATE ON wallet_deposits
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.remaining < OLD.remaining) EXECUTE FUNCTION wallet_overpaid_source();
CREATE CONSTRAINT TRIGGER wallet_deposit_events_ledger AFTER INSERT ON wallet_deposit_events
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION wallet_deposit_ledger();

-- What came back with a transfer and does not cover a debt.
-- +goose StatementBegin
CREATE FUNCTION wallet_arrived(org text, transfer text) RETURNS numeric LANGUAGE sql STABLE AS $$
    SELECT t.amount - coalesce((SELECT o.amount FROM wallet_overpayments o WHERE o.entity_id = t.entity_id AND o.transfer_id = t.transfer_id), 0)
    FROM channel_transfers t WHERE t.entity_id = org AND t.transfer_id = transfer;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION wallet_bounce_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    payment record;
    source record;
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF NEW.returned < OLD.returned OR NEW.released < OLD.released THEN
            RAISE EXCEPTION 'a recorded amount cannot be taken back' USING ERRCODE = 'LP013';
        END IF;
        RETURN NEW;
    END IF;
    -- One at a time, so two returns cannot both fit into the same payment.
    SELECT s.* INTO source FROM wallet_payouts p, wallet_payments(p.entity_id, p.withdrawal_id, p.hold_action_id, NULL, NULL) s
    WHERE p.entity_id = NEW.entity_id AND p.payout_id = NEW.payout_id;
    IF source.owed > source.returned THEN
        RAISE EXCEPTION 'money that comes back covers the debt first' USING ERRCODE = 'LP013';
    END IF;
    -- It can only come back as far as this payment paid and its source booked.
    SELECT p.status IN ('SUCCEEDED', 'PARTIAL_PAID') AND (p.withdrawal_id IS NOT NULL OR source.booked > 0) AS ended, p.currency, p.rail, p.provider_account,
        coalesce(w.wallet_account_id, d.wallet_account_id, b.wallet_account_id) AS owner,
        least(wallet_paid(p) - (SELECT coalesce(sum(o.amount), 0) FROM wallet_overpayments o WHERE o.entity_id = p.entity_id AND o.payout_id = p.payout_id AND o.kind = 'RETURNED')
                - (SELECT coalesce(sum(o.amount), 0) FROM wallet_payout_bounces o WHERE o.entity_id = p.entity_id AND o.payout_id = p.payout_id),
            CASE WHEN p.withdrawal_id IS NULL THEN source.booked - (SELECT coalesce(sum(o.amount), 0)
                FROM wallet_payouts_of(p.entity_id, NULL, a.deposit_id, a.bounce_id) s JOIN wallet_payout_bounces o USING (entity_id, payout_id)) END) AS paid
    INTO payment FROM wallet_payouts p
    LEFT JOIN wallet_withdrawals w ON w.entity_id = p.entity_id AND w.withdrawal_id = p.withdrawal_id
    LEFT JOIN wallet_hold_actions a ON a.entity_id = p.entity_id AND a.action_id = p.hold_action_id
    LEFT JOIN wallet_deposits d ON d.entity_id = a.entity_id AND d.deposit_id = a.deposit_id
    LEFT JOIN wallet_payout_bounces b ON b.entity_id = a.entity_id AND b.bounce_id = a.bounce_id
    WHERE p.entity_id = NEW.entity_id AND p.payout_id = NEW.payout_id;
    IF NOT payment.ended THEN
        RAISE EXCEPTION 'the payment has not ended as paid' USING ERRCODE = 'LP013';
    END IF;
    IF payment.currency <> NEW.currency OR payment.owner IS DISTINCT FROM NEW.wallet_account_id OR payment.paid < NEW.amount OR NOT EXISTS (
        SELECT FROM channel_transfers t, wallet_arrived(t.entity_id, t.transfer_id) arrived
        WHERE t.entity_id = NEW.entity_id AND t.transfer_id = NEW.transfer_id AND t.kind = 'PAYOUT_RETURN' AND t.payout_reference = NEW.payout_id
          AND (t.asset, t.network, t.provider_account) = (payment.currency, payment.rail, payment.provider_account)
          AND arrived > 0 AND NEW.amount BETWEEN arrived AND arrived + t.deducted
          -- The pool received what came back and no more.
          AND arrived = (SELECT coalesce(sum(CASE e.side WHEN 'D' THEN e.amount ELSE -e.amount END), 0)
            FROM entries e JOIN ledger_accounts a USING (entity_id, account_key, currency)
            WHERE e.entity_id = NEW.entity_id AND e.journal_id = NEW.journal_id AND a.category IN ('BANK', 'CUSTODY'))
    ) THEN
        RAISE EXCEPTION 'the money that came back is not from this payment' USING ERRCODE = 'LP014';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION wallet_bounce_journal() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM wallet_check_journal(TG_WHEN, NEW.entity_id, NEW.journal_id, 'WALLET_PAYOUT_BOUNCE', NEW.bounce_id, NULL, coalesce(NEW.wallet_account_id, 'unmatched'),
        NEW.currency, NEW.amount, 0, t.network, ARRAY[t.provider_account], jsonb_build_object(NEW.currency, NEW.amount - wallet_arrived(t.entity_id, t.transfer_id)))
    FROM channel_transfers t WHERE t.entity_id = NEW.entity_id AND t.transfer_id = NEW.transfer_id;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- Runs at commit for a returned payment, its actions and its withdrawal.
-- +goose StatementBegin
CREATE FUNCTION wallet_bounce_ledger() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    head wallet_payout_bounces;
BEGIN
    SELECT * INTO STRICT head FROM wallet_payout_bounces WHERE entity_id = NEW.entity_id AND bounce_id = NEW.bounce_id;
    IF (SELECT ROW(coalesce(sum(a.settled + a.charged_fee) FILTER (WHERE a.kind = 'RETURN'), 0), coalesce(sum(a.settled) FILTER (WHERE a.kind = 'RELEASE'), 0))
            <> ROW(head.returned, head.released)
        FROM wallet_hold_actions a WHERE a.entity_id = head.entity_id AND a.bounce_id = head.bounce_id) THEN
        RAISE EXCEPTION 'the hold and its actions disagree' USING ERRCODE = 'LP016';
    END IF;
    IF EXISTS (SELECT FROM wallet_payouts p JOIN wallet_withdrawals w USING (entity_id, withdrawal_id)
        WHERE p.entity_id = head.entity_id AND p.payout_id = head.payout_id AND w.returned <> (
            SELECT sum(b.amount) FROM wallet_payout_bounces b JOIN wallet_payouts o USING (entity_id, payout_id)
            WHERE o.entity_id = w.entity_id AND o.withdrawal_id = w.withdrawal_id)) THEN
        RAISE EXCEPTION 'the withdrawal and the money that came back disagree' USING ERRCODE = 'LP016';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER wallet_payout_bounces_clock BEFORE INSERT OR UPDATE ON wallet_payout_bounces
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', '+changed_at');
CREATE TRIGGER wallet_payout_bounces_columns BEFORE UPDATE OR DELETE ON wallet_payout_bounces
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('returned', 'released', 'remaining', 'changed_at');
CREATE TRIGGER wallet_payout_bounces_guard BEFORE INSERT OR UPDATE ON wallet_payout_bounces
    FOR EACH ROW EXECUTE FUNCTION wallet_bounce_guard();
CREATE TRIGGER wallet_payout_bounces_guard_journal BEFORE INSERT ON wallet_payout_bounces
    FOR EACH ROW EXECUTE FUNCTION wallet_bounce_journal();
CREATE CONSTRAINT TRIGGER wallet_payout_bounces_commit_journal AFTER INSERT ON wallet_payout_bounces
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION wallet_bounce_journal();
CREATE CONSTRAINT TRIGGER wallet_payout_bounces_overpaid AFTER UPDATE ON wallet_payout_bounces
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.remaining < OLD.remaining) EXECUTE FUNCTION wallet_overpaid_source();
CREATE CONSTRAINT TRIGGER wallet_payout_bounces_ledger AFTER INSERT OR UPDATE ON wallet_payout_bounces
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION wallet_bounce_ledger();
CREATE CONSTRAINT TRIGGER wallet_hold_actions_bounce AFTER INSERT OR UPDATE ON wallet_hold_actions
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.bounce_id IS NOT NULL) EXECUTE FUNCTION wallet_bounce_ledger();

CREATE TRIGGER wallet_deposit_events_clock BEFORE INSERT ON wallet_deposit_events
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER wallet_deposit_events_version BEFORE INSERT ON wallet_deposit_events
    FOR EACH ROW EXECUTE FUNCTION wallet_append_version('revision', 'entity_id', 'deposit_id');
CREATE TRIGGER wallet_deposit_events_chain BEFORE INSERT ON wallet_deposit_events
    FOR EACH ROW EXECUTE FUNCTION wallet_event_chain('', 'deposit_id');
CREATE TRIGGER wallet_deposit_events_facts BEFORE UPDATE OR DELETE ON wallet_deposit_events
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- +goose StatementBegin
CREATE FUNCTION wallet_withdrawal_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    payments record;
    paid numeric;
    terms withdraw_fee_policies;
    closed boolean := NEW.status IN ('COMPLETED', 'REJECTED_REFUNDED', 'FAILED_REFUNDED', 'PARTIAL_REFUNDED');
BEGIN
    IF TG_OP = 'INSERT' THEN
        -- Without a switch in the open position nothing is accepted. The lock lets a stop
        -- go before every request that comes later. The row itself refuses a transaction
        -- that still sees it as it was before the stop.
        PERFORM wallet_policy_lock('WALLET_CONTROL', NEW.entity_id, 'WITHDRAWAL', false);
        PERFORM FROM wallet_controls c WHERE c.entity_id = NEW.entity_id AND c.control = 'WITHDRAWAL' AND NOT c.halted FOR SHARE;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'withdrawals are stopped' USING ERRCODE = 'LP013';
        END IF;
        -- The customer has agreed to the fee of now. Its number is of the rail, and the
        -- reference does not see who bears the charges.
        PERFORM wallet_policy_fresh();
        PERFORM wallet_policy_lock('WITHDRAW_FEES', NEW.entity_id, '', false);
        SELECT * INTO terms FROM withdraw_fee_policies f WHERE f.entity_id = NEW.entity_id AND f.rail = NEW.rail
            AND f.charge_bearer IS NOT DISTINCT FROM NEW.charge_bearer ORDER BY f.revision DESC LIMIT 1;
        IF terms.revision IS DISTINCT FROM NEW.fee_revision THEN
            RAISE EXCEPTION 'this is not the fee of now' USING ERRCODE = 'LP013', CONSTRAINT = 'wallet_withdrawal_terms';
        END IF;
        IF NEW.requested NOT BETWEEN terms.min_amount AND terms.max_amount THEN
            RAISE EXCEPTION 'this rail does not take such an amount' USING ERRCODE = 'LP013', CONSTRAINT = 'wallet_withdrawal_range';
        END IF;
        IF NEW.fee <> withdraw_fee(NEW.currency, NEW.requested, terms.fixed_fee, terms.fee_rate) THEN
            RAISE EXCEPTION 'the published fee is another one' USING ERRCODE = 'LP014';
        END IF;
        -- The limits come before the account. Whoever locked them later would wait for
        -- another customer with this account in hand.
        IF NOT wallet_policy_held('WITHDRAW_LIMITS', NEW.entity_id, NEW.currency) THEN
            RAISE EXCEPTION 'the limits have to be locked first' USING ERRCODE = 'LP014';
        END IF;
        PERFORM FROM wallet_beneficiaries b JOIN wallet_accounts a USING (entity_id, wallet_account_id)
        WHERE b.entity_id = NEW.entity_id AND b.wallet_account_id = NEW.wallet_account_id AND b.beneficiary_id = NEW.beneficiary_id
          AND b.deleted_at IS NULL AND b.revoked_at IS NULL AND a.status = 'ACTIVE' FOR SHARE OF b FOR NO KEY UPDATE OF a;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'the account or the target is not open for withdrawals' USING ERRCODE = 'LP013';
        END IF;
        IF wallet_owes(NEW.entity_id, NEW.wallet_account_id) THEN
            RAISE EXCEPTION 'what the customer owes has to be recovered first' USING ERRCODE = 'LP013';
        END IF;
        RETURN NEW;
    END IF;
    IF NEW.settled < OLD.settled OR NEW.charged_fee < OLD.charged_fee OR NEW.released < OLD.released OR NEW.returned < OLD.returned THEN
        RAISE EXCEPTION 'a recorded amount cannot be taken back' USING ERRCODE = 'LP013';
    END IF;
    -- What goes out by itself has its share of the limits, and what a person decides has
    -- none. So the approval of a person takes nothing from the other customers.
    IF OLD.status = 'FROZEN_EVALUATING' AND NEW.status <> OLD.status AND (NEW.status = 'PENDING_PAYOUT') <> EXISTS (
        SELECT FROM withdraw_quota_reservations q WHERE q.entity_id = NEW.entity_id AND q.withdrawal_id = NEW.withdrawal_id) THEN
        RAISE EXCEPTION 'a share of the limits belongs to what goes out by itself' USING ERRCODE = 'LP013';
    END IF;
    -- The reports of the payments decide what was settled, and an open or
    -- disputed payment keeps the rest frozen. What two payments paid beyond the
    -- order is already on record as owed.
    IF NEW.settled <> OLD.settled OR (NEW.status <> OLD.status AND (closed OR NEW.status = 'PARTIAL_SETTLED')) THEN
        SELECT * INTO STRICT payments FROM wallet_payments(NEW.entity_id, NEW.withdrawal_id, NULL, NULL, NULL);
        paid := least(payments.paid, NEW.requested - NEW.fee);
        IF payments.disputed OR (closed AND payments.pending) OR (NEW.released > OLD.released AND paid <> NEW.settled) THEN
            RAISE EXCEPTION 'a payment may still use this money or has used it' USING ERRCODE = 'LP013';
        END IF;
        IF paid <> NEW.settled THEN
            RAISE EXCEPTION 'the payments report another amount' USING ERRCODE = 'LP014';
        END IF;
        IF NEW.status = 'REJECTED_REFUNDED' AND payments.sent THEN
            RAISE EXCEPTION 'a payment that was sent cannot be rejected' USING ERRCODE = 'LP013';
        END IF;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION wallet_withdrawal_journal() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM wallet_check_journal(TG_WHEN, NEW.entity_id, NEW.freeze_journal_id, 'WALLET_WITHDRAW_FREEZE', NEW.withdrawal_id,
        NEW.wallet_account_id, NEW.wallet_account_id, NEW.currency, NEW.requested);
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER wallet_withdrawals_clock BEFORE INSERT OR UPDATE ON wallet_withdrawals
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', 'completed_at', '+status_at');
CREATE TRIGGER wallet_withdrawals_columns BEFORE UPDATE OR DELETE ON wallet_withdrawals
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('settled', 'charged_fee', 'released', 'remaining_frozen', 'returned', 'status',
        'failure_reason', 'revision', 'status_at', 'completed_at');
CREATE TRIGGER wallet_withdrawals_once_completed_at BEFORE UPDATE OF completed_at ON wallet_withdrawals
    FOR EACH ROW WHEN (OLD.completed_at IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_withdrawals_revision BEFORE UPDATE ON wallet_withdrawals
    FOR EACH ROW EXECUTE FUNCTION wallet_next_revision('revision');
CREATE TRIGGER wallet_withdrawals_state BEFORE INSERT OR UPDATE ON wallet_withdrawals
    FOR EACH ROW EXECUTE FUNCTION wallet_state('status', 'FROZEN_EVALUATING',
        'FROZEN_EVALUATING>PENDING_PAYOUT', 'FROZEN_EVALUATING>PENDING_REVIEW', 'PENDING_REVIEW>PENDING_PAYOUT',
        'PENDING_REVIEW>REJECTED_REFUNDED', 'PENDING_PAYOUT>DISPATCHING', 'PENDING_PAYOUT>REJECTED_REFUNDED',
        'DISPATCHING>SENT_PROCESSING', 'DISPATCHING>PARTIAL_SETTLED', 'DISPATCHING>COMPLETED',
        'DISPATCHING>FAILED_REFUNDED', 'DISPATCHING>UNKNOWN_RECONCILING', 'SENT_PROCESSING>PARTIAL_SETTLED',
        'SENT_PROCESSING>COMPLETED', 'SENT_PROCESSING>FAILED_REFUNDED', 'SENT_PROCESSING>UNKNOWN_RECONCILING',
        'PARTIAL_SETTLED>COMPLETED', 'PARTIAL_SETTLED>PARTIAL_REFUNDED', 'PARTIAL_SETTLED>UNKNOWN_RECONCILING',
        'UNKNOWN_RECONCILING>COMPLETED', 'UNKNOWN_RECONCILING>PARTIAL_SETTLED', 'UNKNOWN_RECONCILING>FAILED_REFUNDED',
        'UNKNOWN_RECONCILING>PARTIAL_REFUNDED');
CREATE TRIGGER wallet_withdrawals_guard BEFORE INSERT OR UPDATE ON wallet_withdrawals
    FOR EACH ROW EXECUTE FUNCTION wallet_withdrawal_guard();
CREATE TRIGGER wallet_withdrawals_guard_journal BEFORE INSERT ON wallet_withdrawals
    FOR EACH ROW EXECUTE FUNCTION wallet_withdrawal_journal();
CREATE CONSTRAINT TRIGGER wallet_withdrawals_commit_journal AFTER INSERT ON wallet_withdrawals
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION wallet_withdrawal_journal();

-- The amounts are what this one step added. One step, one journal.
CREATE TABLE wallet_withdrawal_events (
    entity_id text NOT NULL,
    withdrawal_id text NOT NULL,
    revision bigint NOT NULL,
    from_status text,
    to_status text NOT NULL,
    settled numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_withdrawal_events_settled_amount CHECK (valid_magnitude(settled)),
    charged_fee numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_withdrawal_events_charged_fee_amount CHECK (valid_magnitude(charged_fee)),
    released numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_withdrawal_events_released_amount CHECK (valid_magnitude(released)),
    returned numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_withdrawal_events_returned_amount CHECK (valid_magnitude(returned)),
    journal_id bigint,
    actor text NOT NULL CHECK (actor ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    reason_code text NOT NULL DEFAULT '' CHECK (reason_code ~ '^([A-Z][A-Z0-9_]{0,63})?$'),
    source_reference text CHECK (source_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    -- Every reason why a person has to look, and the limits that it was judged by. The
    -- limits for everybody that were not looked at are named too, not passed over.
    reasons text[] NOT NULL DEFAULT '{}' CHECK (reasons <@ ARRAY['SINGLE_LIMIT', 'CLIENT_DAY_LIMIT',
        'GLOBAL_HOUR_LIMIT', 'GLOBAL_DAY_LIMIT', 'GLOBAL_NOT_ASSESSED', 'NO_LIMITS', 'TARGET_UNVERIFIED', 'TARGET_COOLDOWN', 'TARGET_IS_OURS']),
    policy_version bigint CHECK (policy_version > 0),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, withdrawal_id, revision),
    CONSTRAINT wallet_withdrawal_event_judged CHECK (CASE WHEN from_status IS DISTINCT FROM 'FROZEN_EVALUATING' THEN reasons = '{}' AND policy_version IS NULL
        WHEN to_status = 'PENDING_PAYOUT' THEN reasons = '{}' AND policy_version IS NOT NULL
        WHEN policy_version IS NULL THEN reasons @> '{NO_LIMITS,GLOBAL_NOT_ASSESSED}' AND NOT reasons && '{SINGLE_LIMIT,CLIENT_DAY_LIMIT,GLOBAL_HOUR_LIMIT,GLOBAL_DAY_LIMIT}'
        ELSE reasons <> '{}' AND NOT reasons && '{NO_LIMITS,GLOBAL_NOT_ASSESSED}' END),
    CONSTRAINT wallet_withdrawal_event_journal UNIQUE (entity_id, journal_id),
    FOREIGN KEY (entity_id, withdrawal_id) REFERENCES wallet_withdrawals (entity_id, withdrawal_id),
    FOREIGN KEY (entity_id, journal_id) REFERENCES journals (entity_id, id),
    CONSTRAINT wallet_withdrawal_event_step CHECK (
        (settled + charged_fee > 0)::int + (released > 0)::int + (returned > 0)::int = CASE WHEN journal_id IS NULL THEN 0 ELSE 1 END)
);

-- +goose StatementBegin
CREATE FUNCTION wallet_withdrawal_event_journal() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    head wallet_withdrawals;
    came record;
    route record;
BEGIN
    SELECT * INTO STRICT head FROM wallet_withdrawals WHERE entity_id = NEW.entity_id AND withdrawal_id = NEW.withdrawal_id;
    SELECT * INTO route FROM wallet_payment_route(NEW.entity_id, NEW.withdrawal_id, NULL, NULL);
    IF NEW.returned > 0 THEN
        -- What came back is booked under its own number.
        SELECT b.bounce_id, ARRAY[t.provider_account] AS pools, jsonb_build_object(b.currency, b.amount - wallet_arrived(b.entity_id, b.transfer_id)) AS costs INTO came
        FROM wallet_payout_bounces b JOIN wallet_payouts p USING (entity_id, payout_id) JOIN channel_transfers t USING (entity_id, transfer_id)
        WHERE b.entity_id = NEW.entity_id AND b.journal_id = NEW.journal_id AND p.withdrawal_id = NEW.withdrawal_id;
        PERFORM wallet_check_journal(TG_WHEN, NEW.entity_id, NEW.journal_id, 'WALLET_PAYOUT_BOUNCE', came.bounce_id, NULL, head.wallet_account_id,
            head.currency, NEW.returned, 0, head.rail, came.pools, came.costs);
    ELSIF NEW.released > 0 THEN
        PERFORM wallet_check_journal(TG_WHEN, NEW.entity_id, NEW.journal_id, 'WALLET_WITHDRAW_RELEASE', NEW.withdrawal_id, head.wallet_account_id, head.wallet_account_id,
            head.currency, NEW.released);
    ELSE
        PERFORM wallet_check_journal(TG_WHEN, NEW.entity_id, NEW.journal_id, CASE NEW.to_status WHEN 'COMPLETED' THEN 'WALLET_WITHDRAW_SETTLE' ELSE 'WALLET_WITHDRAW_PARTIAL' END,
            NEW.withdrawal_id, head.wallet_account_id, NULL, head.currency, NEW.settled + NEW.charged_fee, NEW.charged_fee, head.rail, route.pools, route.costs);
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION wallet_withdrawal_ledger() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    head wallet_withdrawals;
BEGIN
    SELECT * INTO STRICT head FROM wallet_withdrawals WHERE entity_id = NEW.entity_id AND withdrawal_id = NEW.withdrawal_id;
    IF TG_TABLE_NAME = 'wallet_withdrawals' THEN
        PERFORM FROM wallet_withdrawal_events v WHERE v.entity_id = NEW.entity_id AND v.withdrawal_id = NEW.withdrawal_id
            AND v.revision = NEW.revision AND v.to_status = NEW.status;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'every change of a withdrawal needs its event' USING ERRCODE = 'LP016';
        END IF;
    END IF;
    IF (SELECT max(v.revision) FROM wallet_withdrawal_events v
        WHERE v.entity_id = head.entity_id AND v.withdrawal_id = head.withdrawal_id) > head.revision THEN
        RAISE EXCEPTION 'an event of a withdrawal needs its change' USING ERRCODE = 'LP016';
    END IF;
    IF (SELECT ROW(sum(v.settled), sum(v.charged_fee), sum(v.released), sum(v.returned))
            IS DISTINCT FROM ROW(head.settled, head.charged_fee, head.released, head.returned)
        FROM wallet_withdrawal_events v WHERE v.entity_id = head.entity_id AND v.withdrawal_id = head.withdrawal_id) THEN
        RAISE EXCEPTION 'the withdrawal and its events disagree' USING ERRCODE = 'LP016';
    END IF;
    -- Everything that it was judged by is locked until here, and by nobody afterwards.
    IF head.status = 'FROZEN_EVALUATING' THEN
        RAISE EXCEPTION 'a withdrawal is judged by the transaction that takes it' USING ERRCODE = 'LP016';
    END IF;
    IF EXISTS (SELECT FROM withdraw_quota_reservations q JOIN wallet_withdrawal_events v USING (entity_id, withdrawal_id)
        WHERE q.entity_id = head.entity_id AND q.withdrawal_id = head.withdrawal_id AND v.from_status = 'FROZEN_EVALUATING' AND v.policy_version <> q.policy_version) THEN
        RAISE EXCEPTION 'the withdrawal has its share under other limits' USING ERRCODE = 'LP016';
    END IF;
    IF head.status IN ('REJECTED_REFUNDED', 'FAILED_REFUNDED') AND EXISTS (SELECT FROM withdraw_quota_reservations q
        WHERE q.entity_id = head.entity_id AND q.withdrawal_id = head.withdrawal_id AND q.released_at IS NULL) THEN
        RAISE EXCEPTION 'a refunded withdrawal gives its share back' USING ERRCODE = 'LP016';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

-- No money is frozen or given back without its withdrawal. Each happens once, so there is
-- one name for its journal.
-- +goose StatementBegin
CREATE FUNCTION wallet_withdrawal_known() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT FROM wallet_withdrawals w WHERE w.entity_id = NEW.entity_id AND w.withdrawal_id = NEW.reference
        AND CASE NEW.event_kind WHEN 'WALLET_WITHDRAW_FREEZE' THEN NEW.purpose = 'freeze'
            ELSE NEW.purpose = 'release' AND EXISTS (SELECT FROM wallet_withdrawal_events v WHERE v.entity_id = NEW.entity_id AND v.journal_id = NEW.id) END) THEN
        RAISE EXCEPTION 'no withdrawal names this journal' USING ERRCODE = 'LP014';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER journals_wallet_withdrawal AFTER INSERT ON journals
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.event_kind IN ('WALLET_WITHDRAW_FREEZE', 'WALLET_WITHDRAW_RELEASE')) EXECUTE FUNCTION wallet_withdrawal_known();

CREATE TRIGGER wallet_withdrawal_events_clock BEFORE INSERT ON wallet_withdrawal_events
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER wallet_withdrawal_events_version BEFORE INSERT ON wallet_withdrawal_events
    FOR EACH ROW EXECUTE FUNCTION wallet_append_version('revision', 'entity_id', 'withdrawal_id');
CREATE TRIGGER wallet_withdrawal_events_chain BEFORE INSERT ON wallet_withdrawal_events
    FOR EACH ROW EXECUTE FUNCTION wallet_event_chain('', 'withdrawal_id');
CREATE TRIGGER wallet_withdrawal_events_journal BEFORE INSERT ON wallet_withdrawal_events
    FOR EACH ROW WHEN (NEW.journal_id IS NOT NULL) EXECUTE FUNCTION wallet_withdrawal_event_journal();
CREATE CONSTRAINT TRIGGER wallet_withdrawal_events_commit_journal AFTER INSERT ON wallet_withdrawal_events
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.journal_id IS NOT NULL) EXECUTE FUNCTION wallet_withdrawal_event_journal();
-- Nobody is judged by limits that others have replaced since, or finds none while there are some.
-- +goose StatementBegin
CREATE FUNCTION wallet_withdrawal_judged() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    limits withdraw_auto_policies := withdraw_limits_now(NEW.entity_id, (SELECT w.currency FROM wallet_withdrawals w
        WHERE w.entity_id = NEW.entity_id AND w.withdrawal_id = NEW.withdrawal_id));
BEGIN
    IF limits.version IS DISTINCT FROM NEW.policy_version THEN
        RAISE EXCEPTION 'these are not the limits of now' USING ERRCODE = 'LP013';
    END IF;
    IF (SELECT count(*) <> count(DISTINCT r) FROM unnest(NEW.reasons) r) THEN
        RAISE EXCEPTION 'a reason is given once' USING ERRCODE = 'LP014';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER wallet_withdrawal_events_judged BEFORE INSERT ON wallet_withdrawal_events
    FOR EACH ROW WHEN (NEW.from_status = 'FROZEN_EVALUATING') EXECUTE FUNCTION wallet_withdrawal_judged();
CREATE TRIGGER wallet_withdrawal_events_facts BEFORE UPDATE OR DELETE ON wallet_withdrawal_events
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE CONSTRAINT TRIGGER wallet_withdrawals_ledger AFTER INSERT OR UPDATE ON wallet_withdrawals
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION wallet_withdrawal_ledger();
CREATE CONSTRAINT TRIGGER wallet_withdrawal_events_ledger AFTER INSERT ON wallet_withdrawal_events
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION wallet_withdrawal_ledger();

-- What goes out without a person, and its share of the limits for everybody. A share
-- counts while it was taken or paid out within the hour or the day, and for as long as
-- the withdrawal has not ended. The limit of one customer counts his withdrawals instead.
CREATE TABLE withdraw_quota_reservations (
    entity_id text NOT NULL,
    withdrawal_id text NOT NULL,
    wallet_account_id text NOT NULL,
    currency text NOT NULL,
    amount numeric NOT NULL,
    policy_version bigint NOT NULL,
    reserved_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    released_at timestamptz,
    PRIMARY KEY (entity_id, withdrawal_id),
    CONSTRAINT withdraw_quota_source FOREIGN KEY (entity_id, withdrawal_id, wallet_account_id, currency, amount)
        REFERENCES wallet_withdrawals (entity_id, withdrawal_id, wallet_account_id, currency, requested),
    FOREIGN KEY (entity_id, currency, policy_version) REFERENCES withdraw_auto_policies (entity_id, currency, version)
);
-- What the limits have to bear at a moment, without the withdrawal that is being judged.
-- For one customer that is every withdrawal, whoever decided it, unless all of it came
-- back. For everybody it is what went out by itself. Whatever was asked for or reserved
-- within the time has either ended within it too, or has not ended.
-- +goose StatementBegin
CREATE FUNCTION withdraw_used(org text, account text, asset text, judged text, at timestamptz, OUT client_day numeric, OUT global_hour numeric, OUT global_day numeric) LANGUAGE plpgsql STABLE AS $$
BEGIN
    SELECT coalesce(sum(w.requested), 0) INTO STRICT client_day FROM wallet_withdrawals w
    WHERE w.entity_id = org AND w.wallet_account_id = account AND w.currency = asset AND w.withdrawal_id <> judged
      AND w.status NOT IN ('REJECTED_REFUNDED', 'FAILED_REFUNDED') AND (w.completed_at IS NULL OR w.completed_at > at - interval '24 hours');
    SELECT coalesce(sum(q.amount) FILTER (WHERE w.completed_at IS NULL OR w.completed_at > at - interval '1 hour'), 0), coalesce(sum(q.amount), 0)
    INTO STRICT global_hour, global_day FROM wallet_withdrawals w JOIN withdraw_quota_reservations q USING (entity_id, withdrawal_id)
    WHERE w.entity_id = org AND w.currency = asset AND q.released_at IS NULL
      AND (w.completed_at IS NULL OR w.completed_at > at - interval '24 hours');
END;
$$;
-- +goose StatementEnd
-- Nothing goes out by itself beyond the limits, or to a target that nobody has verified
-- long enough ago. Whether the target is one of our own only the program can tell.
-- +goose StatementBegin
CREATE FUNCTION withdraw_quota_taken() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    limits withdraw_auto_policies := withdraw_limits_now(NEW.entity_id, NEW.currency);
    moment timestamptz := clock_timestamp();
    used record;
    verified timestamptz;
BEGIN
    SELECT b.verified_at INTO verified FROM wallet_withdrawals w JOIN wallet_beneficiaries b USING (entity_id, wallet_account_id, beneficiary_id)
    WHERE w.entity_id = NEW.entity_id AND w.withdrawal_id = NEW.withdrawal_id AND w.status = 'FROZEN_EVALUATING';
    IF NOT FOUND THEN
        RAISE EXCEPTION 'this withdrawal is not being judged' USING ERRCODE = 'LP013';
    END IF;
    -- A stop sets every limit to nothing, and then nothing goes out by itself.
    SELECT * INTO STRICT used FROM withdraw_used(NEW.entity_id, NEW.wallet_account_id, NEW.currency, NEW.withdrawal_id, moment);
    IF (limits.version = NEW.policy_version AND NEW.amount <= limits.single_limit
        AND used.client_day + NEW.amount <= limits.client_day_limit
        AND used.global_hour + NEW.amount <= limits.global_hour_limit
        AND used.global_day + NEW.amount <= limits.global_day_limit) IS NOT TRUE THEN
        RAISE EXCEPTION 'the limits of now do not allow this' USING ERRCODE = 'LP013';
    END IF;
    IF (verified <= moment - make_interval(hours => limits.target_cooldown_hours)) IS NOT TRUE THEN
        RAISE EXCEPTION 'the target was not verified long enough ago' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE FUNCTION withdraw_quota_release() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (
        SELECT FROM wallet_withdrawals w WHERE w.entity_id = NEW.entity_id AND w.withdrawal_id = NEW.withdrawal_id
          AND w.status IN ('REJECTED_REFUNDED', 'FAILED_REFUNDED')
    ) THEN
        RAISE EXCEPTION 'the quota is still in use' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER withdraw_quota_reservations_clock BEFORE INSERT OR UPDATE ON withdraw_quota_reservations
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('reserved_at', 'released_at');
CREATE TRIGGER withdraw_quota_reservations_columns BEFORE UPDATE OR DELETE ON withdraw_quota_reservations
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('released_at');
CREATE TRIGGER withdraw_quota_reservations_once_released_at BEFORE UPDATE OF released_at ON withdraw_quota_reservations
    FOR EACH ROW WHEN (OLD.released_at IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER withdraw_quota_reservations_release BEFORE INSERT OR UPDATE OF released_at ON withdraw_quota_reservations
    FOR EACH ROW WHEN (NEW.released_at IS NOT NULL) EXECUTE FUNCTION withdraw_quota_release();
CREATE TRIGGER withdraw_quota_reservations_taken BEFORE INSERT ON withdraw_quota_reservations
    FOR EACH ROW EXECUTE FUNCTION withdraw_quota_taken();

-- +goose StatementBegin
CREATE FUNCTION wallet_payout_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    ready boolean;
    payments record;
BEGIN
    SELECT * INTO STRICT payments FROM wallet_payments(NEW.entity_id, NEW.withdrawal_id, NEW.hold_action_id, NULL, NULL);
    IF TG_OP = 'INSERT' OR NEW.dispatched_at IS DISTINCT FROM OLD.dispatched_at THEN
        IF NEW.source = 'WITHDRAWAL' THEN
            SELECT w.status IN ('PENDING_PAYOUT', 'DISPATCHING') AND (TG_OP = 'INSERT' OR w.status = 'DISPATCHING')
                AND (w.currency, w.rail, w.requested - w.fee) = (NEW.currency, NEW.rail, NEW.amount) INTO ready
            FROM wallet_withdrawals w WHERE w.entity_id = NEW.entity_id AND w.withdrawal_id = NEW.withdrawal_id;
        ELSE
            SELECT a.kind = 'RETURN' AND a.late_payout_id IS NULL AND a.status = 'PENDING' AND a.currency = NEW.currency AND NEW.amount <= a.amount INTO ready
            FROM wallet_hold_actions a WHERE a.entity_id = NEW.entity_id AND a.action_id = NEW.hold_action_id;
        END IF;
        IF NOT ready THEN
            RAISE EXCEPTION 'the source does not permit this payment' USING ERRCODE = 'LP014';
        END IF;
        -- An earlier payment of the same money, for whichever action, that may
        -- have gone out after all. An open one is refused by the index above.
        IF payments.disputed OR payments.unbooked <> 0 THEN
            RAISE EXCEPTION 'an earlier payment of this money is under review or not booked' USING ERRCODE = 'LP013';
        END IF;
    END IF;
    IF TG_OP = 'UPDATE' THEN
        -- Without a switch in the open position nothing is sent.
        IF NEW.dispatched_at IS DISTINCT FROM OLD.dispatched_at THEN
            PERFORM wallet_policy_lock('WALLET_CONTROL', NEW.entity_id, 'PAYOUT', false);
            PERFORM FROM wallet_controls c WHERE c.entity_id = NEW.entity_id AND c.control = 'PAYOUT' AND NOT c.halted FOR SHARE;
            IF NOT FOUND THEN
                RAISE EXCEPTION 'payments are stopped' USING ERRCODE = 'LP013';
            END IF;
            IF NEW.source = 'WITHDRAWAL' THEN
                PERFORM wallet_no_recovery(NEW.entity_id, (SELECT w.wallet_account_id FROM wallet_withdrawals w
                    WHERE w.entity_id = NEW.entity_id AND w.withdrawal_id = NEW.withdrawal_id));
            END IF;
        END IF;
        -- An end needs its proof, and no other report of a larger payment. An
        -- empty search result is no proof. Only a person may set a report of a
        -- payment aside, with a later answer to a query or a later statement.
        IF NEW.status IN ('SUCCEEDED', 'PARTIAL_PAID', 'FAILED_UNPAID') AND NOT EXISTS (
            SELECT FROM wallet_payout_facts f WHERE f.entity_id = NEW.entity_id AND f.payout_id = NEW.payout_id
              AND f.outcome = CASE NEW.status WHEN 'PARTIAL_PAID' THEN 'PARTIAL' ELSE NEW.status END
              AND f.settled + f.failed = f.requested
              AND (f.settled = (SELECT max(o.settled) FROM wallet_payout_facts o WHERE o.entity_id = f.entity_id AND o.payout_id = f.payout_id)
                OR (f.fact_no = NEW.unpaid_fact_no AND f.channel IN ('QUERY', 'STATEMENT') AND f.fact_no > (
                    SELECT max(o.fact_no) FROM wallet_payout_facts o WHERE o.entity_id = f.entity_id AND o.payout_id = f.payout_id AND o.settled > 0)))
        ) THEN
            RAISE EXCEPTION 'no final report supports this result' USING ERRCODE = 'LP013';
        END IF;
        IF NEW.unpaid_fact_no IS DISTINCT FROM OLD.unpaid_fact_no AND NOT (OLD.status = 'MANUAL_REVIEW' AND NEW.status = 'FAILED_UNPAID') THEN
            RAISE EXCEPTION 'only a decision names its proof' USING ERRCODE = 'LP013';
        END IF;
        -- What was booked as paid, or came back, did leave.
        IF NEW.status = 'FAILED_UNPAID' AND payments.paid - wallet_paid(OLD) < payments.booked + payments.returned THEN
            RAISE EXCEPTION 'this payment was already booked as paid' USING ERRCODE = 'LP013';
        END IF;
        IF (OLD.status = 'MANUAL_REVIEW' AND NEW.status <> OLD.status)
           <> ((NEW.resolved_by, NEW.resolution_reference) IS DISTINCT FROM (OLD.resolved_by, OLD.resolution_reference)) THEN
            RAISE EXCEPTION 'a review ends with a decision of its own' USING ERRCODE = 'LP013';
        END IF;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER wallet_payouts_clock BEFORE INSERT OR UPDATE ON wallet_payouts
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', 'dispatched_at', '+status_at');
CREATE TRIGGER wallet_payouts_columns BEFORE UPDATE OR DELETE ON wallet_payouts
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('status', 'dispatched_at', 'dispatched_by', 'resolved_by', 'resolution_reference', 'unpaid_fact_no', 'status_at');
CREATE TRIGGER wallet_payouts_once_dispatched BEFORE UPDATE OF dispatched_at, dispatched_by ON wallet_payouts
    FOR EACH ROW WHEN (OLD.dispatched_at IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_payouts_state BEFORE INSERT OR UPDATE ON wallet_payouts
    FOR EACH ROW EXECUTE FUNCTION wallet_state('status', 'PENDING',
        'PENDING>DISPATCHED', 'PENDING>CANCELLED', 'DISPATCHED>SUCCEEDED',
        'DISPATCHED>PARTIAL_PAID', 'DISPATCHED>FAILED_UNPAID', 'DISPATCHED>MANUAL_REVIEW',
        'SUCCEEDED>MANUAL_REVIEW', 'PARTIAL_PAID>MANUAL_REVIEW', 'FAILED_UNPAID>MANUAL_REVIEW',
        'MANUAL_REVIEW>SUCCEEDED', 'MANUAL_REVIEW>PARTIAL_PAID', 'MANUAL_REVIEW>FAILED_UNPAID');
CREATE TRIGGER wallet_payouts_permit BEFORE INSERT OR UPDATE ON wallet_payouts
    FOR EACH ROW EXECUTE FUNCTION wallet_payout_guard();
CREATE TRIGGER wallet_payouts_overpaid AFTER UPDATE OF status ON wallet_payouts
    FOR EACH ROW EXECUTE FUNCTION wallet_overpaid_payment();

-- +goose StatementBegin
CREATE FUNCTION wallet_payout_fact_sent() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    -- Whoever closes or refunds the order reads the reports under this lock.
    PERFORM wallet_payments(p.entity_id, p.withdrawal_id, p.hold_action_id, NULL, NULL)
    FROM wallet_payouts p WHERE p.entity_id = NEW.entity_id AND p.payout_id = NEW.payout_id AND p.dispatched_at IS NOT NULL;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'this payment was never sent' USING ERRCODE = 'LP014';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- A report is always stored. When it says that more was paid or more failed than
-- the others leave room for, a person decides and until then nothing is refunded.
-- +goose StatementBegin
CREATE FUNCTION wallet_payout_fact_disputes() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE wallet_payouts p SET status = 'MANUAL_REVIEW'
    WHERE p.entity_id = NEW.entity_id AND p.payout_id = NEW.payout_id AND p.status <> 'MANUAL_REVIEW' AND CASE p.status
        WHEN 'SUCCEEDED' THEN NEW.failed > 0 WHEN 'FAILED_UNPAID' THEN NEW.settled > 0
        ELSE (SELECT max(f.settled) + max(f.failed) > NEW.requested FROM wallet_payout_facts f
            WHERE f.entity_id = NEW.entity_id AND f.payout_id = NEW.payout_id) END;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER wallet_payout_facts_disputes AFTER INSERT ON wallet_payout_facts
    FOR EACH ROW EXECUTE FUNCTION wallet_payout_fact_disputes();
-- After the dispute, by name.
CREATE TRIGGER wallet_payout_facts_overpaid AFTER INSERT ON wallet_payout_facts
    FOR EACH ROW EXECUTE FUNCTION wallet_overpaid_payment();
CREATE TRIGGER wallet_payout_facts_clock BEFORE INSERT ON wallet_payout_facts
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('recorded_at');
CREATE TRIGGER wallet_payout_facts_version BEFORE INSERT ON wallet_payout_facts
    FOR EACH ROW EXECUTE FUNCTION wallet_append_version('fact_no', 'entity_id', 'payout_id');
CREATE TRIGGER wallet_payout_facts_sent BEFORE INSERT ON wallet_payout_facts
    FOR EACH ROW EXECUTE FUNCTION wallet_payout_fact_sent();
CREATE TRIGGER wallet_payout_facts_facts BEFORE UPDATE OR DELETE ON wallet_payout_facts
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
LOCK TABLE channel_transfers, wallet_deposit_policies, wallet_deposits, wallet_deposit_events, wallet_hold_actions,
    withdraw_auto_policies, withdraw_fee_policies, wallet_withdrawals, wallet_withdrawal_events, withdraw_quota_reservations,
    wallet_payouts, wallet_payout_facts, wallet_payout_bounces, wallet_overpayments, wallet_controls, wallet_control_events, wallet_policy_proposals IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
DECLARE
    kept text;
    live boolean;
BEGIN
    FOREACH kept IN ARRAY ARRAY['channel_transfers', 'wallet_deposit_policies', 'wallet_deposits', 'wallet_deposit_events', 'wallet_hold_actions',
        'withdraw_auto_policies', 'withdraw_fee_policies', 'wallet_withdrawals', 'wallet_withdrawal_events',
        'withdraw_quota_reservations', 'wallet_payouts', 'wallet_payout_facts', 'wallet_payout_bounces', 'wallet_overpayments',
        'wallet_controls', 'wallet_control_events', 'wallet_policy_proposals'] LOOP
        EXECUTE format('SELECT EXISTS (SELECT FROM %I)', kept) INTO live;
        IF live THEN
            RAISE EXCEPTION 'refusing to drop live wallet movements in %', kept USING ERRCODE = 'LP007';
        END IF;
    END LOOP;
END;
$$;
-- +goose StatementEnd
DROP TRIGGER journals_wallet_deposit ON journals;
DROP TRIGGER journals_wallet_withdrawal ON journals;
DROP TRIGGER channel_lookups_lost ON channel_lookups;
DROP INDEX journals_one_wallet_deposit;
ALTER TABLE wallet_payouts DROP CONSTRAINT wallet_payout_unpaid_fact;
ALTER TABLE wallet_hold_actions DROP CONSTRAINT wallet_hold_bounce, DROP CONSTRAINT wallet_hold_late_payout;
DROP FUNCTION wallet_payouts_of(text, text, text, text), wallet_paid(wallet_payouts), withdraw_limits_now(text, text);
DROP TABLE wallet_overpayments, wallet_payout_bounces, wallet_payout_facts, wallet_payouts, withdraw_quota_reservations, wallet_withdrawal_events, wallet_withdrawals,
    withdraw_auto_policies, withdraw_fee_policies, wallet_hold_actions, wallet_deposit_events, wallet_deposits, wallet_deposit_policies, channel_transfers,
    wallet_control_events, wallet_controls, wallet_policy_proposals;
DROP FUNCTION channel_transfer_guard(), channel_transfer_adopted(), channel_lookup_lost(), wallet_high_risk(text, text), wallet_deposit_known(), wallet_transfer_owner(text, text), wallet_held_by(text, bigint), wallet_arrived(text, text), wallet_no_recovery(text, text), wallet_owes(text, text), wallet_deposit_guard(), wallet_deposit_journal(),
    wallet_hold_action_guard(), wallet_hold_journal(), wallet_deposit_ledger(),
    wallet_withdrawal_guard(), wallet_withdrawal_journal(), wallet_withdrawal_event_journal(), wallet_withdrawal_ledger(), wallet_withdrawal_judged(), wallet_withdrawal_known(), withdraw_quota_release(), withdraw_quota_taken(), withdraw_used(text, text, text, text, timestamptz),
    wallet_payout_guard(), wallet_payout_fact_sent(), wallet_payout_fact_disputes(), wallet_payments(text, text, text, text, text), wallet_payment_route(text, text, text, text),
    wallet_overpaid(text, text, text, text, text), wallet_overpaid_payment(), wallet_overpaid_source(), wallet_overpayment_guard(),
    wallet_bounce_guard(), wallet_bounce_journal(), wallet_bounce_ledger(), wallet_control_log(), withdraw_fee(text, numeric, numeric, numeric),
    wallet_policy_carried(), wallet_policy_people(), wallet_policy_lock(text, text, text, boolean), wallet_policy_held(text, text, text), wallet_policy_name(text, text, text), wallet_policy_fresh(), wallet_policy_key(jsonb, text[]), wallet_policy_content(jsonb, text, text[]), wallet_policy_alone(), wallet_policy_publish(),
    wallet_check_journal(text, text, bigint, text, text, text, text, text, numeric, numeric, text, text[], jsonb);
DROP FUNCTION valid_wallet_amount(text, numeric);
