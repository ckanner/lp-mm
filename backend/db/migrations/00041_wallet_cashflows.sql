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
-- is credited to its own revenue account, so what is left was really paid. The
-- posting trigger already guarantees that the lines balance.
-- +goose StatementBegin
CREATE FUNCTION wallet_check_journal(org text, journal bigint, kind text, record text, owners text[], asset text, total numeric, fee numeric DEFAULT 0)
RETURNS void LANGUAGE plpgsql AS $$
DECLARE
    rule record;
BEGIN
    SELECT * INTO STRICT rule FROM (VALUES
        ('WALLET_DEPOSIT', NULL, 'wallet_available', true, false, NULL),
        ('WALLET_DEPOSIT_HOLD', NULL, 'wallet_compliance_hold', true, false, NULL),
        ('WALLET_DEPOSIT_REVERSAL', 'wallet_available', NULL, true, false, NULL),
        ('WALLET_HOLD_REVERSAL', 'wallet_compliance_hold', NULL, true, false, NULL),
        ('WALLET_HOLD_RETURN', 'wallet_compliance_hold', NULL, true, true, 'return_fee_recovery'),
        ('WALLET_HOLD_RELEASE', 'wallet_compliance_hold', 'wallet_available', false, false, NULL),
        ('WALLET_WITHDRAW_FREEZE', 'wallet_available', 'wallet_withdraw_frozen', false, false, NULL),
        ('WALLET_WITHDRAW_PARTIAL', 'wallet_withdraw_frozen', NULL, true, true, 'withdraw_fee_revenue'),
        ('WALLET_WITHDRAW_SETTLE', 'wallet_withdraw_frozen', NULL, true, true, 'withdraw_fee_revenue'),
        ('WALLET_WITHDRAW_RELEASE', 'wallet_withdraw_frozen', 'wallet_available', false, false, NULL),
        ('WALLET_PAYOUT_BOUNCE', NULL, 'wallet_compliance_hold', true, true, NULL)
    ) AS r(event, debit, credit, outside, costs, revenue) WHERE r.event = kind;
    PERFORM FROM journals j WHERE j.entity_id = org AND j.id = journal AND j.event_kind = kind AND j.reference = record;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'the journal belongs to another event or record' USING ERRCODE = 'LP014';
    END IF;
    IF (SELECT coalesce(sum(e.amount) FILTER (WHERE a.category = 'CLIENT' AND e.side = 'D'), 0) <> CASE WHEN rule.debit IS NULL THEN 0 ELSE total END
            OR coalesce(sum(e.amount) FILTER (WHERE a.category = 'CLIENT' AND e.side = 'C'), 0) <> CASE WHEN rule.credit IS NULL THEN 0 ELSE total END
            OR coalesce(sum(e.amount) FILTER (WHERE a.category = 'FEE' AND e.side = 'C'), 0) <> fee
            OR NOT bool_and(coalesce(CASE
                WHEN a.category = 'CLIENT' THEN a.owner_key = ANY (owners) AND e.currency = asset
                    AND a.subaccount = CASE e.side WHEN 'D' THEN rule.debit ELSE rule.credit END
                WHEN a.category = 'FEE' AND e.side = 'C' THEN a.subaccount = rule.revenue AND e.currency = asset
                WHEN a.category = 'FEE' THEN rule.costs AND a.subaccount IN ('channel_cost_wire', 'channel_cost_gas')
                ELSE rule.outside AND a.category IN ('BANK', 'CUSTODY') AND (rule.costs OR e.currency = asset) END, false))
        FROM entries e JOIN ledger_accounts a USING (entity_id, account_key, currency)
        WHERE e.entity_id = org AND e.journal_id = journal) THEN
        RAISE EXCEPTION 'the journal moved another amount or another customer' USING ERRCODE = 'LP014';
    END IF;
END;
$$;
-- +goose StatementEnd

-- One real movement of money, however often and by whichever way it is reported.
CREATE TABLE channel_transfers (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    transfer_id text NOT NULL CHECK (transfer_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    env text NOT NULL CHECK (env ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    provider_account text NOT NULL CHECK (provider_account ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    asset text NOT NULL,
    network text NOT NULL,
    external_tx_id text NOT NULL CHECK (external_tx_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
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
    provider text NOT NULL CHECK (provider ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    -- The event that reported it, or the page of the statement that lists it.
    delivery_event_id text,
    statement_reference text CHECK (statement_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    occurred_at timestamptz NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, transfer_id),
    CONSTRAINT channel_transfer_once UNIQUE (env, provider_account, asset, network, external_tx_id, line_index),
    UNIQUE (entity_id, transfer_id, kind, asset, network, amount),
    FOREIGN KEY (provider, delivery_event_id) REFERENCES channel_webhook_events (provider, delivery_event_id),
    CONSTRAINT channel_transfer_network CHECK (asset || '/' || network IN (
        'USD/USD_ABA', 'USD/USD_SWIFT', 'USDT/ERC20', 'USDT/TRC20', 'USDT/SOL', 'ETH/ERC20', 'TRX/TRC20', 'SOL/SOL')),
    CONSTRAINT channel_transfer_moves CHECK (amount > 0),
    -- One spelling for one transaction. Base58 on SOL depends on letter case. The
    -- simulator numbers its own transactions.
    CONSTRAINT channel_transfer_hash CHECK (network NOT IN ('ERC20', 'TRC20') OR CASE
        WHEN env = 'SIMULATED' THEN external_tx_id !~ '[A-Z]'
        WHEN network = 'ERC20' THEN external_tx_id ~ '^0x[0-9a-f]{64}$' ELSE external_tx_id ~ '^[0-9a-f]{64}$' END),
    CONSTRAINT channel_transfer_receiver CHECK (num_nonnulls(destination, destination_missing) = CASE kind WHEN 'DEPOSIT' THEN 1 ELSE 0 END),
    CONSTRAINT channel_transfer_evidence CHECK (num_nonnulls(delivery_event_id, statement_reference) = 1),
    CONSTRAINT channel_transfer_counterparty CHECK ((counterparty_cipher IS NULL) = (counterparty_key_version IS NULL))
);
CREATE TRIGGER channel_transfers_clock BEFORE INSERT ON channel_transfers
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('recorded_at');
CREATE TRIGGER channel_transfers_facts BEFORE UPDATE OR DELETE ON channel_transfers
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
    confirmations integer NOT NULL DEFAULT 0 CHECK (confirmations >= 0),
    required_confirmations integer NOT NULL CHECK (required_confirmations >= 0),
    kyt_result text CHECK (kyt_result IN ('PASSED', 'HIGH_RISK')),
    name_result text CHECK (name_result IN ('MATCHED', 'MISMATCHED')),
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
    claimed_by text CHECK (claimed_by ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    claim_reference text CHECK (claim_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    claimed_at timestamptz,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    status_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, deposit_id),
    CONSTRAINT wallet_deposit_transfer UNIQUE (entity_id, transfer_id),
    UNIQUE (entity_id, deposit_id, currency),
    -- Same asset, network and amount as the money that arrived.
    CONSTRAINT wallet_deposit_source FOREIGN KEY (entity_id, transfer_id, transfer_kind, currency, network, amount)
        REFERENCES channel_transfers (entity_id, transfer_id, kind, asset, network, amount),
    FOREIGN KEY (entity_id, wallet_account_id) REFERENCES wallet_accounts (entity_id, wallet_account_id),
    FOREIGN KEY (entity_id, journal_id) REFERENCES journals (entity_id, id),
    FOREIGN KEY (entity_id, reversal_journal_id) REFERENCES journals (entity_id, id),
    CONSTRAINT wallet_deposit_confirmed CHECK (status IN ('OBSERVED', 'CONFIRMING', 'REVERSED') OR confirmations >= required_confirmations),
    CONSTRAINT wallet_deposit_posted CHECK (CASE status WHEN 'REVERSED' THEN held = 0 OR journal_id IS NOT NULL
        ELSE (status IN ('OBSERVED', 'CONFIRMING', 'KYT_PENDING')) = (journal_id IS NULL) END),
    -- What was posted needs its reversal, for all that did not go back before.
    CONSTRAINT wallet_deposit_reversal CHECK ((reversal_journal_id IS NOT NULL) = (status = 'REVERSED' AND journal_id IS NOT NULL)
        AND reversed = CASE WHEN reversal_journal_id IS NULL THEN 0 ELSE amount - returned END),
    CONSTRAINT wallet_deposit_recovery CHECK (recovery_due IN (0, amount - returned) AND (recovery_due = 0 OR status IN ('AVAILABLE', 'REVERSED'))
        AND num_nonnulls(recovery_reference, recovery_at) = CASE WHEN recovery_due = 0 THEN 0 ELSE 2 END),
    -- Money that never was on hold became available through its screening.
    CONSTRAINT wallet_deposit_cleared CHECK (status <> 'AVAILABLE' OR held > 0 OR
        coalesce(CASE currency WHEN 'USD' THEN name_result = 'MATCHED' ELSE kyt_result = 'PASSED' END, false)),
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
CREATE INDEX wallet_deposits_account ON wallet_deposits (entity_id, wallet_account_id, created_at DESC);
CREATE INDEX wallet_deposits_recovery ON wallet_deposits (entity_id, wallet_account_id) WHERE recovery_due > 0 AND status <> 'REVERSED';
-- The customer whose address or virtual account received the money.
-- +goose StatementBegin
CREATE FUNCTION wallet_transfer_owner(org text, transfer text) RETURNS text LANGUAGE sql STABLE AS $$
    SELECT coalesce(
        (SELECT a.wallet_account_id FROM wallet_crypto_addresses a WHERE a.entity_id = t.entity_id AND a.network = t.network
            AND CASE a.network WHEN 'ERC20' THEN lower(a.address) = lower(t.destination) ELSE a.address = t.destination END),
        (SELECT v.wallet_account_id FROM wallet_virtual_accounts v WHERE v.entity_id = t.entity_id AND v.provider = t.provider
            AND v.currency = t.asset AND v.provider_reference = t.destination))
    FROM channel_transfers t WHERE t.entity_id = org AND t.transfer_id = transfer;
$$;
-- +goose StatementEnd

-- While a reversed deposit has not been recovered, its customer pays nothing out.
-- +goose StatementBegin
CREATE FUNCTION wallet_no_recovery(org text, account text) RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    PERFORM FROM wallet_accounts a WHERE a.entity_id = org AND a.wallet_account_id = account FOR SHARE;
    IF EXISTS (SELECT FROM wallet_deposits d WHERE d.entity_id = org AND d.wallet_account_id = account
        AND d.recovery_due > 0 AND d.status <> 'REVERSED') THEN
        RAISE EXCEPTION 'a reversed deposit has to be recovered first' USING ERRCODE = 'LP013';
    END IF;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION wallet_deposit_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    receiver text;
BEGIN
    IF TG_OP = 'INSERT' OR NEW.wallet_account_id IS DISTINCT FROM OLD.wallet_account_id THEN
        receiver := wallet_transfer_owner(NEW.entity_id, NEW.transfer_id);
        IF receiver <> NEW.wallet_account_id OR (TG_OP = 'INSERT' AND receiver IS DISTINCT FROM NEW.wallet_account_id) THEN
            RAISE EXCEPTION 'the money arrived for somebody else' USING ERRCODE = 'LP014';
        END IF;
    END IF;
    IF TG_OP = 'UPDATE' THEN
        IF NEW.confirmations < OLD.confirmations OR NEW.returned < OLD.returned OR NEW.released < OLD.released
           OR (OLD.held > 0 AND NEW.held <> OLD.held) THEN
            RAISE EXCEPTION 'a recorded amount or confirmation cannot be taken back' USING ERRCODE = 'LP013';
        END IF;
        IF OLD.wallet_account_id IS NULL AND NEW.wallet_account_id IS NOT NULL AND NEW.claimed_by IS NULL THEN
            RAISE EXCEPTION 'unmatched money needs an approved claim' USING ERRCODE = 'LP013';
        END IF;
    END IF;
    IF NEW.journal_id IS NOT NULL AND (TG_OP = 'INSERT' OR OLD.journal_id IS NULL) THEN
        PERFORM wallet_check_journal(NEW.entity_id, NEW.journal_id,
            CASE WHEN NEW.held > 0 THEN 'WALLET_DEPOSIT_HOLD' ELSE 'WALLET_DEPOSIT' END,
            NEW.deposit_id, ARRAY[coalesce(NEW.wallet_account_id, 'unmatched')], NEW.currency, NEW.amount);
    END IF;
    IF NEW.reversal_journal_id IS NOT NULL AND OLD.reversal_journal_id IS NULL THEN
        PERFORM wallet_check_journal(NEW.entity_id, NEW.reversal_journal_id,
            CASE OLD.status WHEN 'COMPLIANCE_HOLD' THEN 'WALLET_HOLD_REVERSAL' ELSE 'WALLET_DEPOSIT_REVERSAL' END, NEW.deposit_id,
            CASE WHEN NEW.wallet_account_id IS NULL OR (NEW.claimed_by IS NOT NULL AND OLD.status = 'COMPLIANCE_HOLD')
                THEN ARRAY[NEW.wallet_account_id, 'unmatched'] ELSE ARRAY[NEW.wallet_account_id] END, NEW.currency, NEW.reversed);
    END IF;
    -- Meet every payment of this account that is on its way out.
    IF TG_OP = 'UPDATE' AND NEW.recovery_due <> OLD.recovery_due THEN
        PERFORM FROM wallet_accounts a WHERE a.entity_id = NEW.entity_id AND a.wallet_account_id = NEW.wallet_account_id FOR NO KEY UPDATE;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER wallet_deposits_clock BEFORE INSERT OR UPDATE ON wallet_deposits
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at', 'claimed_at', 'recovery_at', '+status_at');
CREATE TRIGGER wallet_deposits_columns BEFORE UPDATE OR DELETE ON wallet_deposits
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('wallet_account_id', 'status', 'confirmations', 'kyt_result', 'name_result', 'journal_id',
        'held', 'returned', 'released', 'remaining', 'reversal_journal_id', 'reversed', 'recovery_due', 'recovery_reference',
        'recovery_at', 'claimed_by', 'claim_reference', 'claimed_at', 'revision', 'status_at');
CREATE TRIGGER wallet_deposits_once_wallet_account_id BEFORE UPDATE OF wallet_account_id ON wallet_deposits
    FOR EACH ROW WHEN (OLD.wallet_account_id IS NOT NULL) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_deposits_once_journal_id BEFORE UPDATE OF journal_id ON wallet_deposits
    FOR EACH ROW WHEN (OLD.journal_id IS NOT NULL) EXECUTE FUNCTION wallet_once();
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

-- What an operator did with money on hold. One at a time, so a return and a
-- release can never both take the same money.
CREATE TABLE wallet_hold_actions (
    entity_id text NOT NULL,
    action_id text NOT NULL CHECK (action_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    -- The deposit, or the payment that came back.
    deposit_id text,
    bounce_id text,
    currency text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('RETURN', 'RELEASE')),
    amount numeric NOT NULL CONSTRAINT wallet_hold_actions_amount_amount CHECK (valid_wallet_amount(currency, amount)),
    status text NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'COMPLETED', 'CANCELLED')),
    -- What left the hold: paid to the sender or released, and the fee kept from it.
    settled numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_hold_actions_settled_amount CHECK (valid_wallet_amount(currency, settled)),
    charged_fee numeric NOT NULL DEFAULT 0 CONSTRAINT wallet_hold_actions_charged_fee_amount CHECK (valid_wallet_amount(currency, charged_fee)),
    requested_by text NOT NULL CHECK (requested_by ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    approved_by text NOT NULL CHECK (approved_by ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    evidence_reference text NOT NULL CHECK (evidence_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    journal_id bigint,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    status_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, action_id),
    FOREIGN KEY (entity_id, deposit_id, currency) REFERENCES wallet_deposits (entity_id, deposit_id, currency),
    FOREIGN KEY (entity_id, journal_id) REFERENCES journals (entity_id, id),
    CONSTRAINT wallet_hold_source CHECK (num_nonnulls(deposit_id, bounce_id) = 1),
    CONSTRAINT wallet_hold_moves CHECK (amount > 0),
    CONSTRAINT wallet_hold_two_people CHECK (requested_by <> approved_by),
    CONSTRAINT wallet_hold_result CHECK (CASE status
        WHEN 'COMPLETED' THEN journal_id IS NOT NULL AND settled > 0 AND settled + charged_fee <= amount AND (kind = 'RETURN' OR settled = amount)
        ELSE journal_id IS NULL AND settled = 0 AND charged_fee = 0 END)
);
CREATE UNIQUE INDEX wallet_hold_one_action ON wallet_hold_actions (entity_id, deposit_id) WHERE status = 'PENDING';
CREATE UNIQUE INDEX wallet_hold_one_bounce_action ON wallet_hold_actions (entity_id, bounce_id) WHERE status = 'PENDING';
CREATE TABLE wallet_deposit_events (
    entity_id text NOT NULL,
    deposit_id text NOT NULL,
    revision bigint NOT NULL,
    from_status text,
    to_status text NOT NULL,
    actor text NOT NULL CHECK (actor ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    reason_code text NOT NULL DEFAULT '' CHECK (reason_code ~ '^([A-Z][A-Z0-9_]{0,63})?$'),
    source_reference text CHECK (source_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, deposit_id, revision),
    FOREIGN KEY (entity_id, deposit_id) REFERENCES wallet_deposits (entity_id, deposit_id)
);

-- The customer's four automatic limits, as published. A withdrawal keeps the
-- version it was judged by.
CREATE TABLE withdraw_auto_policies (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    currency text NOT NULL CHECK (currency IN ('USD', 'USDT')),
    version bigint NOT NULL CHECK (version > 0),
    single_limit numeric NOT NULL CONSTRAINT withdraw_auto_policies_single_limit_amount CHECK (valid_wallet_amount(currency, single_limit)),
    client_day_limit numeric NOT NULL CONSTRAINT withdraw_auto_policies_client_day_limit_amount CHECK (valid_wallet_amount(currency, client_day_limit)),
    global_hour_limit numeric NOT NULL CONSTRAINT withdraw_auto_policies_global_hour_limit_amount CHECK (valid_wallet_amount(currency, global_hour_limit)),
    global_day_limit numeric NOT NULL CONSTRAINT withdraw_auto_policies_global_day_limit_amount CHECK (valid_wallet_amount(currency, global_day_limit)),
    target_cooldown_hours integer NOT NULL CHECK (target_cooldown_hours BETWEEN 0 AND 720),
    requested_by text NOT NULL CHECK (requested_by ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    approved_by text NOT NULL CHECK (approved_by ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, currency, version),
    CONSTRAINT withdraw_policy_two_people CHECK (requested_by <> approved_by),
    CONSTRAINT withdraw_policy_order CHECK (single_limit <= client_day_limit AND client_day_limit <= global_day_limit
        AND single_limit <= global_hour_limit AND global_hour_limit <= global_day_limit)
);
CREATE TRIGGER withdraw_auto_policies_clock BEFORE INSERT ON withdraw_auto_policies
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER withdraw_auto_policies_version BEFORE INSERT ON withdraw_auto_policies
    FOR EACH ROW EXECUTE FUNCTION wallet_append_version('version', 'entity_id', 'currency');
CREATE TRIGGER withdraw_auto_policies_facts BEFORE UPDATE OR DELETE ON withdraw_auto_policies
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- settled is what the recipient was paid, without the fee.
CREATE TABLE wallet_withdrawals (
    entity_id text NOT NULL,
    withdrawal_id text NOT NULL CHECK (withdrawal_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    wallet_account_id text NOT NULL,
    client_withdrawal_id text NOT NULL CHECK (client_withdrawal_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    -- Keyed digest of the whole request. The same number with other content is a
    -- conflict and never a second withdrawal.
    intent_hmac bytea NOT NULL CHECK (octet_length(intent_hmac) = 32),
    intent_hmac_key_version integer NOT NULL CHECK (intent_hmac_key_version > 0),
    beneficiary_id text NOT NULL,
    rail text NOT NULL,
    currency text NOT NULL,
    charge_bearer text CHECK (charge_bearer IN ('SHA', 'OUR')),
    fee_revision text NOT NULL CHECK (fee_revision ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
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
    amount numeric NOT NULL CONSTRAINT wallet_payouts_amount_amount CHECK (valid_wallet_amount(currency, amount)),
    -- Where a return goes. A withdrawal uses its beneficiary.
    target_cipher bytea CHECK (octet_length(target_cipher) BETWEEN 29 AND 16384),
    target_key_version integer CHECK (target_key_version > 0),
    status text NOT NULL DEFAULT 'PENDING' CHECK (status IN (
        'PENDING', 'DISPATCHED', 'SUCCEEDED', 'PARTIAL_PAID', 'FAILED_UNPAID', 'MANUAL_REVIEW', 'CANCELLED')),
    dispatched_by text CHECK (dispatched_by ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    dispatched_at timestamptz,
    -- Who settled the last contradiction between the reports, and in which case.
    resolved_by text CHECK (resolved_by ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    resolution_reference text CHECK (resolution_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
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
-- A disputed payment is left out, or a late report about a failed payment could
-- not be stored once its successor exists. The guard below stops the successor.
CREATE UNIQUE INDEX wallet_payout_withdrawal ON wallet_payouts (entity_id, withdrawal_id) WHERE status NOT IN ('FAILED_UNPAID', 'MANUAL_REVIEW', 'CANCELLED');
CREATE UNIQUE INDEX wallet_payout_return ON wallet_payouts (entity_id, hold_action_id) WHERE status NOT IN ('FAILED_UNPAID', 'MANUAL_REVIEW', 'CANCELLED');
-- Every observation of a payment, from whichever channel. Never overwritten.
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
    channel text NOT NULL CHECK (channel IN ('RESPONSE', 'WEBHOOK', 'QUERY', 'STATEMENT')),
    source_reference text NOT NULL CHECK (source_reference ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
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

CREATE TABLE wallet_controls (
    entity_id text NOT NULL CHECK (entity_id ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    control text NOT NULL CHECK (control IN ('WITHDRAWAL', 'PAYOUT')),
    version bigint NOT NULL DEFAULT 1,
    halted boolean NOT NULL,
    changed_by text NOT NULL CHECK (changed_by ~ '^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,127}$'),
    reason text NOT NULL CHECK (btrim(reason) <> '' AND length(reason) <= 500),
    changed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, control)
);

CREATE TABLE wallet_control_events (
    entity_id text NOT NULL,
    control text NOT NULL,
    version bigint NOT NULL,
    halted boolean NOT NULL,
    changed_by text NOT NULL,
    reason text NOT NULL,
    changed_at timestamptz NOT NULL,
    PRIMARY KEY (entity_id, control, version),
    FOREIGN KEY (entity_id, control) REFERENCES wallet_controls (entity_id, control)
);

-- The history is written by the switch itself, never by a caller.
-- +goose StatementBegin
CREATE FUNCTION wallet_control_log() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO wallet_control_events (entity_id, control, version, halted, changed_by, reason, changed_at)
    VALUES (NEW.entity_id, NEW.control, NEW.version, NEW.halted, NEW.changed_by, NEW.reason, NEW.changed_at);
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION wallet_control_direct() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF pg_trigger_depth() = 1 THEN
        RAISE EXCEPTION 'change the switch to write its history' USING ERRCODE = 'LP003';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER wallet_controls_clock BEFORE INSERT OR UPDATE ON wallet_controls
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('+changed_at');
CREATE TRIGGER wallet_controls_columns BEFORE UPDATE OR DELETE ON wallet_controls
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('version', 'halted', 'changed_by', 'reason', 'changed_at');
CREATE TRIGGER wallet_controls_once_first BEFORE INSERT ON wallet_controls
    FOR EACH ROW WHEN (NEW.version <> 1) EXECUTE FUNCTION wallet_once();
CREATE TRIGGER wallet_controls_revision BEFORE UPDATE ON wallet_controls
    FOR EACH ROW EXECUTE FUNCTION wallet_next_revision('version');
CREATE TRIGGER wallet_controls_log AFTER INSERT OR UPDATE ON wallet_controls
    FOR EACH ROW EXECUTE FUNCTION wallet_control_log();
CREATE TRIGGER wallet_control_events_direct BEFORE INSERT ON wallet_control_events
    FOR EACH ROW EXECUTE FUNCTION wallet_control_direct();
CREATE TRIGGER wallet_control_events_facts BEFORE UPDATE OR DELETE ON wallet_control_events
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- What the payments of one order have done so far. A report counts by itself, so
-- a payment cannot be closed around it. Locking the payments makes a report that
-- is being stored at this moment come first or wait.
-- +goose StatementBegin
CREATE FUNCTION wallet_payments(org text, withdrawal text, action text, OUT pending boolean, OUT disputed boolean, OUT sent boolean, OUT paid numeric)
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM FROM wallet_payouts p WHERE p.entity_id = org AND (p.withdrawal_id = withdrawal OR p.hold_action_id = action)
    ORDER BY p.payout_id FOR SHARE;
    SELECT coalesce(bool_or(p.status IN ('PENDING', 'DISPATCHED')), false), coalesce(bool_or(p.status = 'MANUAL_REVIEW'), false),
        coalesce(bool_or(p.dispatched_at IS NOT NULL), false),
        coalesce(sum((SELECT max(f.settled) FROM wallet_payout_facts f WHERE f.entity_id = p.entity_id AND f.payout_id = p.payout_id)), 0)
    INTO pending, disputed, sent, paid
    FROM wallet_payouts p WHERE p.entity_id = org AND (p.withdrawal_id = withdrawal OR p.hold_action_id = action);
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION wallet_hold_action_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    hold record;
    payments record;
BEGIN
    IF NEW.bounce_id IS NULL THEN
        SELECT d.wallet_account_id AS owner, d.claimed_by IS NOT NULL AS claimed, d.status = 'COMPLIANCE_HOLD' AS waiting, d.remaining INTO hold
        FROM wallet_deposits d WHERE d.entity_id = NEW.entity_id AND d.deposit_id = NEW.deposit_id FOR NO KEY UPDATE;
    ELSE
        SELECT b.wallet_account_id AS owner, false AS claimed, b.remaining > 0 AS waiting, b.remaining INTO hold
        FROM wallet_payout_bounces b WHERE b.entity_id = NEW.entity_id AND b.bounce_id = NEW.bounce_id FOR NO KEY UPDATE;
    END IF;
    IF TG_OP = 'INSERT' THEN
        IF NOT hold.waiting OR NEW.amount > hold.remaining
           OR (NEW.kind = 'RELEASE' AND (NEW.amount <> hold.remaining OR hold.owner IS NULL)) THEN
            RAISE EXCEPTION 'the hold cannot be used this way' USING ERRCODE = 'LP013';
        END IF;
        RETURN NEW;
    END IF;
    -- What the payments have paid decides a return, once none of them is open.
    IF NEW.kind = 'RETURN' AND NEW.status <> OLD.status THEN
        SELECT * INTO STRICT payments FROM wallet_payments(NEW.entity_id, NULL, NEW.action_id);
        IF payments.pending OR payments.disputed OR payments.paid <> NEW.settled THEN
            RAISE EXCEPTION 'the return payment has not ended this way' USING ERRCODE = 'LP013';
        END IF;
        -- The fee is what the payment was smaller by from the start.
        IF NEW.charged_fee > 0 AND NEW.charged_fee > NEW.amount - (SELECT max(p.amount) FROM wallet_payouts p
            WHERE p.entity_id = NEW.entity_id AND p.hold_action_id = NEW.action_id) THEN
            RAISE EXCEPTION 'the fee of a return cannot be raised afterwards' USING ERRCODE = 'LP014';
        END IF;
    END IF;
    IF NEW.journal_id IS NOT NULL AND OLD.journal_id IS NULL THEN
        PERFORM wallet_check_journal(NEW.entity_id, NEW.journal_id, 'WALLET_HOLD_' || NEW.kind, NEW.action_id,
            CASE WHEN hold.owner IS NULL THEN ARRAY['unmatched'] WHEN hold.claimed THEN ARRAY[hold.owner, 'unmatched']
                ELSE ARRAY[hold.owner] END, NEW.currency, NEW.settled + NEW.charged_fee, NEW.charged_fee);
    END IF;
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
CREATE CONSTRAINT TRIGGER wallet_deposit_events_ledger AFTER INSERT ON wallet_deposit_events
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION wallet_deposit_ledger();

-- +goose StatementBegin
CREATE FUNCTION wallet_bounce_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    payment record;
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF NEW.returned < OLD.returned OR NEW.released < OLD.released THEN
            RAISE EXCEPTION 'a recorded amount cannot be taken back' USING ERRCODE = 'LP013';
        END IF;
        RETURN NEW;
    END IF;
    -- One at a time, so two returns cannot both fit into the same payment.
    PERFORM FROM wallet_payouts p WHERE p.entity_id = NEW.entity_id AND p.payout_id = NEW.payout_id FOR NO KEY UPDATE;
    SELECT p.status IN ('SUCCEEDED', 'PARTIAL_PAID') AND (a.action_id IS NULL OR a.status = 'COMPLETED') AS ended, p.currency,
        coalesce(w.wallet_account_id, d.wallet_account_id, b.wallet_account_id) AS owner,
        (SELECT max(f.settled) FROM wallet_payout_facts f WHERE f.entity_id = p.entity_id AND f.payout_id = p.payout_id)
            - (SELECT coalesce(sum(o.amount), 0) FROM wallet_payout_bounces o WHERE o.entity_id = p.entity_id AND o.payout_id = p.payout_id) AS paid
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
        SELECT FROM channel_transfers t WHERE t.entity_id = NEW.entity_id AND t.transfer_id = NEW.transfer_id AND t.kind = 'PAYOUT_RETURN'
          AND t.payout_reference = NEW.payout_id AND t.asset = NEW.currency AND NEW.amount BETWEEN t.amount AND t.amount + t.deducted
          -- The outside account received what came back and no more.
          AND t.amount = (SELECT coalesce(sum(CASE e.side WHEN 'D' THEN e.amount ELSE -e.amount END), 0)
            FROM entries e JOIN ledger_accounts a USING (entity_id, account_key, currency)
            WHERE e.entity_id = NEW.entity_id AND e.journal_id = NEW.journal_id AND e.currency = NEW.currency AND a.category IN ('BANK', 'CUSTODY'))
    ) THEN
        RAISE EXCEPTION 'the money that came back is not from this payment' USING ERRCODE = 'LP014';
    END IF;
    PERFORM wallet_check_journal(NEW.entity_id, NEW.journal_id, 'WALLET_PAYOUT_BOUNCE', NEW.bounce_id,
        ARRAY[coalesce(NEW.wallet_account_id, 'unmatched')], NEW.currency, NEW.amount);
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
CREATE CONSTRAINT TRIGGER wallet_payout_bounces_ledger AFTER INSERT OR UPDATE ON wallet_payout_bounces
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION wallet_bounce_ledger();
CREATE CONSTRAINT TRIGGER wallet_hold_actions_bounce AFTER INSERT OR UPDATE ON wallet_hold_actions
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.bounce_id IS NOT NULL) EXECUTE FUNCTION wallet_bounce_ledger();

-- An event continues the state its predecessor left. Arguments: the order id.
-- +goose StatementBegin
CREATE FUNCTION wallet_event_chain() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    last text;
BEGIN
    EXECUTE format('SELECT v.to_status FROM %1$s v WHERE v.entity_id = $1.entity_id AND v.%2$I = $1.%2$I AND v.revision = $1.revision - 1',
        TG_RELID::regclass, TG_ARGV[0]) INTO last USING NEW;
    IF NEW.from_status IS DISTINCT FROM last THEN
        RAISE EXCEPTION 'the event does not continue the last state' USING ERRCODE = 'LP013';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER wallet_deposit_events_clock BEFORE INSERT ON wallet_deposit_events
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER wallet_deposit_events_version BEFORE INSERT ON wallet_deposit_events
    FOR EACH ROW EXECUTE FUNCTION wallet_append_version('revision', 'entity_id', 'deposit_id');
CREATE TRIGGER wallet_deposit_events_chain BEFORE INSERT ON wallet_deposit_events
    FOR EACH ROW EXECUTE FUNCTION wallet_event_chain('deposit_id');
CREATE TRIGGER wallet_deposit_events_facts BEFORE UPDATE OR DELETE ON wallet_deposit_events
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- +goose StatementBegin
CREATE FUNCTION wallet_withdrawal_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    payments record;
    closed boolean := NEW.status IN ('COMPLETED', 'REJECTED_REFUNDED', 'FAILED_REFUNDED', 'PARTIAL_REFUNDED');
BEGIN
    IF TG_OP = 'INSERT' THEN
        -- Without a switch in the open position nothing is accepted.
        PERFORM FROM wallet_controls c WHERE c.entity_id = NEW.entity_id AND c.control = 'WITHDRAWAL' AND NOT c.halted FOR SHARE;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'withdrawals are stopped' USING ERRCODE = 'LP013';
        END IF;
        PERFORM FROM wallet_beneficiaries b JOIN wallet_accounts a USING (entity_id, wallet_account_id)
        WHERE b.entity_id = NEW.entity_id AND b.wallet_account_id = NEW.wallet_account_id AND b.beneficiary_id = NEW.beneficiary_id
          AND b.deleted_at IS NULL AND a.status = 'ACTIVE' FOR SHARE;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'the account or the target is not open for withdrawals' USING ERRCODE = 'LP013';
        END IF;
        PERFORM wallet_no_recovery(NEW.entity_id, NEW.wallet_account_id);
        PERFORM wallet_check_journal(NEW.entity_id, NEW.freeze_journal_id, 'WALLET_WITHDRAW_FREEZE', NEW.withdrawal_id,
            ARRAY[NEW.wallet_account_id], NEW.currency, NEW.requested);
        RETURN NEW;
    END IF;
    IF NEW.settled < OLD.settled OR NEW.charged_fee < OLD.charged_fee OR NEW.released < OLD.released OR NEW.returned < OLD.returned THEN
        RAISE EXCEPTION 'a recorded amount cannot be taken back' USING ERRCODE = 'LP013';
    END IF;
    -- The reports of the payments decide what was settled, and an open or
    -- disputed payment keeps the rest frozen.
    IF NEW.settled <> OLD.settled OR NEW.released <> OLD.released
       OR (NEW.status <> OLD.status AND (closed OR NEW.status = 'PARTIAL_SETTLED')) THEN
        SELECT * INTO STRICT payments FROM wallet_payments(NEW.entity_id, NEW.withdrawal_id, NULL);
        IF payments.disputed OR (closed AND payments.pending) OR (NEW.released > OLD.released AND payments.paid <> NEW.settled) THEN
            RAISE EXCEPTION 'a payment may still use this money or has used it' USING ERRCODE = 'LP013';
        END IF;
        IF payments.paid <> NEW.settled THEN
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
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (entity_id, withdrawal_id, revision),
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
BEGIN
    SELECT * INTO STRICT head FROM wallet_withdrawals WHERE entity_id = NEW.entity_id AND withdrawal_id = NEW.withdrawal_id;
    PERFORM wallet_check_journal(NEW.entity_id, NEW.journal_id, CASE
            WHEN NEW.released > 0 THEN 'WALLET_WITHDRAW_RELEASE' WHEN NEW.returned > 0 THEN 'WALLET_PAYOUT_BOUNCE'
            WHEN NEW.to_status = 'COMPLETED' THEN 'WALLET_WITHDRAW_SETTLE' ELSE 'WALLET_WITHDRAW_PARTIAL' END,
        -- What came back is booked under its own number.
        CASE WHEN NEW.returned > 0 THEN (SELECT b.bounce_id FROM wallet_payout_bounces b JOIN wallet_payouts p USING (entity_id, payout_id)
            WHERE b.entity_id = NEW.entity_id AND b.journal_id = NEW.journal_id AND p.withdrawal_id = NEW.withdrawal_id) ELSE NEW.withdrawal_id END,
        ARRAY[head.wallet_account_id], head.currency, NEW.settled + NEW.charged_fee + NEW.released + NEW.returned, NEW.charged_fee);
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
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER wallet_withdrawal_events_clock BEFORE INSERT ON wallet_withdrawal_events
    FOR EACH ROW EXECUTE FUNCTION wallet_clock('created_at');
CREATE TRIGGER wallet_withdrawal_events_version BEFORE INSERT ON wallet_withdrawal_events
    FOR EACH ROW EXECUTE FUNCTION wallet_append_version('revision', 'entity_id', 'withdrawal_id');
CREATE TRIGGER wallet_withdrawal_events_chain BEFORE INSERT ON wallet_withdrawal_events
    FOR EACH ROW EXECUTE FUNCTION wallet_event_chain('withdrawal_id');
CREATE TRIGGER wallet_withdrawal_events_journal BEFORE INSERT ON wallet_withdrawal_events
    FOR EACH ROW WHEN (NEW.journal_id IS NOT NULL) EXECUTE FUNCTION wallet_withdrawal_event_journal();
CREATE TRIGGER wallet_withdrawal_events_facts BEFORE UPDATE OR DELETE ON wallet_withdrawal_events
    FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();
CREATE CONSTRAINT TRIGGER wallet_withdrawals_ledger AFTER INSERT OR UPDATE ON wallet_withdrawals
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION wallet_withdrawal_ledger();
CREATE CONSTRAINT TRIGGER wallet_withdrawal_events_ledger AFTER INSERT ON wallet_withdrawal_events
    DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION wallet_withdrawal_ledger();

-- Automatic quota. The windows of one hour and one day slide over reserved_at.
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
CREATE INDEX withdraw_quota_global ON withdraw_quota_reservations (entity_id, currency, reserved_at) INCLUDE (amount) WHERE released_at IS NULL;
CREATE INDEX withdraw_quota_client ON withdraw_quota_reservations (entity_id, wallet_account_id, currency, reserved_at) INCLUDE (amount) WHERE released_at IS NULL;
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

-- +goose StatementBegin
CREATE FUNCTION wallet_payout_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    ready boolean;
BEGIN
    IF TG_OP = 'INSERT' OR NEW.dispatched_at IS DISTINCT FROM OLD.dispatched_at THEN
        IF NEW.source = 'WITHDRAWAL' THEN
            SELECT w.status IN ('PENDING_PAYOUT', 'DISPATCHING') AND (TG_OP = 'INSERT' OR w.status = 'DISPATCHING')
                AND (w.currency, w.rail, w.requested - w.fee) = (NEW.currency, NEW.rail, NEW.amount) INTO ready
            FROM wallet_withdrawals w WHERE w.entity_id = NEW.entity_id AND w.withdrawal_id = NEW.withdrawal_id FOR SHARE;
        ELSE
            SELECT a.kind = 'RETURN' AND a.status = 'PENDING' AND a.currency = NEW.currency AND NEW.amount <= a.amount INTO ready
            FROM wallet_hold_actions a WHERE a.entity_id = NEW.entity_id AND a.action_id = NEW.hold_action_id FOR SHARE;
        END IF;
        IF NOT ready THEN
            RAISE EXCEPTION 'the source does not permit this payment' USING ERRCODE = 'LP014';
        END IF;
        -- An earlier payment of the same money that may have gone out after all.
        PERFORM FROM wallet_payouts p WHERE p.entity_id = NEW.entity_id AND p.payout_id <> NEW.payout_id
            AND (p.withdrawal_id = NEW.withdrawal_id OR p.hold_action_id = NEW.hold_action_id) ORDER BY p.payout_id FOR SHARE;
        IF EXISTS (SELECT FROM wallet_payouts p WHERE p.entity_id = NEW.entity_id AND p.payout_id <> NEW.payout_id
            AND (p.withdrawal_id = NEW.withdrawal_id OR p.hold_action_id = NEW.hold_action_id) AND p.status = 'MANUAL_REVIEW') THEN
            RAISE EXCEPTION 'an earlier payment is under review' USING ERRCODE = 'LP013';
        END IF;
    END IF;
    IF TG_OP = 'UPDATE' THEN
        -- Without a switch in the open position nothing is sent.
        IF NEW.dispatched_at IS DISTINCT FROM OLD.dispatched_at THEN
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
        -- empty search result is no proof.
        IF NEW.status IN ('SUCCEEDED', 'PARTIAL_PAID', 'FAILED_UNPAID') AND NEW.status <> OLD.status AND NOT EXISTS (
            SELECT FROM wallet_payout_facts f WHERE f.entity_id = NEW.entity_id AND f.payout_id = NEW.payout_id
              AND f.outcome = CASE NEW.status WHEN 'PARTIAL_PAID' THEN 'PARTIAL' ELSE NEW.status END
              AND f.settled + f.failed = f.requested
              AND f.settled = (SELECT max(o.settled) FROM wallet_payout_facts o WHERE o.entity_id = f.entity_id AND o.payout_id = f.payout_id)
        ) THEN
            RAISE EXCEPTION 'no final report supports this result' USING ERRCODE = 'LP013';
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
    FOR EACH ROW EXECUTE FUNCTION wallet_columns('status', 'dispatched_at', 'dispatched_by', 'resolved_by', 'resolution_reference', 'status_at');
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

-- +goose StatementBegin
CREATE FUNCTION wallet_payout_fact_sent() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    -- Whoever closes or refunds the order reads the reports under this lock.
    PERFORM FROM wallet_payouts p WHERE p.entity_id = NEW.entity_id AND p.payout_id = NEW.payout_id AND p.dispatched_at IS NOT NULL
        FOR NO KEY UPDATE;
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
LOCK TABLE channel_transfers, wallet_deposits, wallet_deposit_events, wallet_hold_actions,
    withdraw_auto_policies, wallet_withdrawals, wallet_withdrawal_events, withdraw_quota_reservations,
    wallet_payouts, wallet_payout_facts, wallet_payout_bounces, wallet_controls, wallet_control_events IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
DECLARE
    kept text;
    live boolean;
BEGIN
    FOREACH kept IN ARRAY ARRAY['channel_transfers', 'wallet_deposits', 'wallet_deposit_events', 'wallet_hold_actions',
        'withdraw_auto_policies', 'wallet_withdrawals', 'wallet_withdrawal_events',
        'withdraw_quota_reservations', 'wallet_payouts', 'wallet_payout_facts', 'wallet_payout_bounces',
        'wallet_controls', 'wallet_control_events'] LOOP
        EXECUTE format('SELECT EXISTS (SELECT FROM %I)', kept) INTO live;
        IF live THEN
            RAISE EXCEPTION 'refusing to drop live wallet movements in %', kept USING ERRCODE = 'LP007';
        END IF;
    END LOOP;
END;
$$;
-- +goose StatementEnd
DROP INDEX journals_one_wallet_deposit;
DROP TABLE wallet_payout_bounces, wallet_payout_facts, wallet_payouts, withdraw_quota_reservations, wallet_withdrawal_events, wallet_withdrawals,
    withdraw_auto_policies, wallet_hold_actions, wallet_deposit_events, wallet_deposits, channel_transfers,
    wallet_control_events, wallet_controls;
DROP FUNCTION wallet_transfer_owner(text, text), wallet_no_recovery(text, text), wallet_deposit_guard(), wallet_hold_action_guard(), wallet_deposit_ledger(), wallet_event_chain(),
    wallet_withdrawal_guard(), wallet_withdrawal_event_journal(), wallet_withdrawal_ledger(), withdraw_quota_release(),
    wallet_payout_guard(), wallet_payout_fact_sent(), wallet_payout_fact_disputes(), wallet_payments(text, text, text), wallet_bounce_guard(), wallet_bounce_ledger(),
    wallet_control_log(), wallet_control_direct(),
    wallet_check_journal(text, bigint, text, text, text[], text, numeric, numeric);
DROP FUNCTION valid_wallet_amount(text, numeric);
