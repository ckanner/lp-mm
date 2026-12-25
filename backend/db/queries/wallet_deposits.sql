-- Movements that the providers report, and the deposits that come of them. Every
-- transaction holds the guard of its movement, see GuardChannel.

-- name: MovementListing :one
-- A wire is one movement, whichever of the two networks the bank names.
SELECT EXISTS (SELECT FROM channel_accounts a WHERE a.entity_id = sqlc.arg(entity_id) AND a.provider = sqlc.arg(provider) AND a.environment = sqlc.arg(environment)
        AND a.provider_account = sqlc.arg(provider_account))::boolean AS registered,
    (t.transfer_id IS NOT NULL)::boolean AS listed, (t.counterparty_cipher IS NOT NULL)::boolean AS payer, coalesce(t.adopted_case_id, 0)::bigint AS adopted, coalesce(t.kind <> 'DEPOSIT' OR t.destination IS NOT NULL, false)::boolean AS destination,
    coalesce((SELECT o.transfer_id FROM channel_transfers o WHERE o.environment = sqlc.arg(environment) AND o.provider_account = sqlc.arg(provider_account) AND o.asset = 'USD' AND sqlc.arg(asset)::text = 'USD'
        AND o.external_tx_id = sqlc.arg(external_tx_id) AND o.line_index = sqlc.arg(line_index) AND o.transfer_id <> sqlc.arg(transfer_id)), '')::text AS other,
    EXISTS (SELECT FROM channel_lookups l WHERE l.entity_id = sqlc.arg(entity_id) AND l.provider = sqlc.arg(provider) AND l.environment = sqlc.arg(environment) AND l.kind = 'TRANSFER'
        AND l.reference = sqlc.arg(transfer_id) AND l.recorded AND l.ended_at IS NULL)::boolean AS asked,
    (t.transfer_id IS NOT NULL AND NOT EXISTS (SELECT FROM wallet_deposits d WHERE d.entity_id = t.entity_id AND d.transfer_id = t.transfer_id
        AND (d.status IN ('OBSERVED', 'CONFIRMING', 'KYT_PENDING') OR d.status IN ('COMPLIANCE_HOLD', 'RETURNING') AND d.kyt_result IS NULL)))::boolean AS done
FROM (SELECT) one LEFT JOIN channel_transfers t ON t.entity_id = sqlc.arg(entity_id) AND t.transfer_id = sqlc.arg(transfer_id);

-- name: HoldChannelPlace :exec
-- Whoever registers this place comes before or after the movement, see channel_own_guard.
SELECT pg_advisory_xact_lock_shared(hashtextextended('channel-place/' || channel_place(CASE WHEN sqlc.arg(asset)::text <> 'USD' THEN sqlc.arg(network)::text END, sqlc.arg(provider)::text, sqlc.arg(destination)::text), 0));

-- name: MovementPlace :one
-- The customer is found as in wallet_transfer_owner. A place of ours stays one after
-- its end, and the last registration for the asset names the pool.
SELECT coalesce((SELECT a.wallet_account_id FROM wallet_crypto_addresses a WHERE a.entity_id = sqlc.arg(entity_id) AND a.network = sqlc.arg(network)::text
        AND (CASE WHEN a.network = 'ERC20' THEN lower(a.address) ELSE a.address END) = CASE WHEN sqlc.arg(network)::text = 'ERC20' THEN lower(sqlc.arg(destination)::text) ELSE sqlc.arg(destination)::text END),
        (SELECT v.wallet_account_id FROM wallet_virtual_accounts v WHERE v.entity_id = sqlc.arg(entity_id) AND v.provider = sqlc.arg(provider)::text AND v.currency = sqlc.arg(asset)::text
            AND v.provider_reference = sqlc.arg(destination)::text), '')::text AS account,
    EXISTS (SELECT FROM channel_own_receivers r WHERE channel_place(r.network, r.provider, r.location)
        = channel_place(CASE WHEN sqlc.arg(asset)::text <> 'USD' THEN sqlc.arg(network)::text END, sqlc.arg(provider)::text, sqlc.arg(destination)::text))::boolean AS ours,
    coalesce((SELECT r.receiver_id FROM channel_own_receivers r WHERE channel_place(r.network, r.provider, r.location)
            = channel_place(CASE WHEN sqlc.arg(asset)::text <> 'USD' THEN sqlc.arg(network)::text END, sqlc.arg(provider)::text, sqlc.arg(destination)::text)
        AND r.entity_id = sqlc.arg(entity_id) AND r.provider = sqlc.arg(provider)::text AND r.environment = sqlc.arg(environment) AND r.provider_account = sqlc.arg(provider_account)
        AND r.asset = sqlc.arg(asset)::text AND r.ended_receiver_id IS NULL ORDER BY r.created_at DESC, r.receiver_id LIMIT 1), '')::text AS receiver;

-- name: DepositPolicy :one
SELECT version, confirmations FROM wallet_deposit_policies WHERE entity_id = sqlc.arg(entity_id) AND network = sqlc.arg(network) ORDER BY version DESC LIMIT 1;

-- name: AddMovement :exec
INSERT INTO channel_transfers (entity_id, transfer_id, provider, environment, provider_account, asset, network, external_tx_id, line_index, kind, amount, deducted, contract,
    destination, destination_missing, payout_reference, counterparty_cipher, counterparty_key_version, own_receiver_id, source_channel, source_reference, occurred_at)
VALUES (sqlc.arg(entity_id), sqlc.arg(transfer_id), sqlc.arg(provider), sqlc.arg(environment), sqlc.arg(provider_account), sqlc.arg(asset), sqlc.arg(network), sqlc.arg(external_tx_id), sqlc.arg(line_index),
    sqlc.arg(kind), sqlc.arg(amount)::text::numeric, sqlc.arg(deducted)::text::numeric, nullif(sqlc.arg(contract)::text, ''),
    CASE WHEN sqlc.arg(kind)::text = 'DEPOSIT' THEN nullif(sqlc.arg(destination)::text, '') END,
    CASE WHEN sqlc.arg(kind)::text = 'DEPOSIT' AND sqlc.arg(destination)::text = '' THEN 'NOT_REPORTED' END,
    nullif(sqlc.arg(payout_reference)::text, ''), sqlc.narg(counterparty_cipher), sqlc.narg(counterparty_key_version), nullif(sqlc.arg(own_receiver_id)::text, ''),
    sqlc.arg(source_channel), sqlc.arg(source_reference), sqlc.arg(occurred_at));

-- name: CompleteMovement :exec
-- Only what was missing.
UPDATE channel_transfers SET counterparty_key_version = CASE WHEN counterparty_cipher IS NULL THEN sqlc.narg(counterparty_key_version) ELSE counterparty_key_version END,
    counterparty_cipher = coalesce(counterparty_cipher, sqlc.narg(counterparty_cipher)),
    destination_missing = CASE WHEN kind = 'DEPOSIT' AND sqlc.arg(destination)::text = '' THEN destination_missing END,
    destination = coalesce(destination, CASE WHEN kind = 'DEPOSIT' THEN nullif(sqlc.arg(destination)::text, '') END)
WHERE entity_id = sqlc.arg(entity_id) AND transfer_id = sqlc.arg(transfer_id);

-- name: OpenWalletDeposit :exec
INSERT INTO wallet_deposits (entity_id, deposit_id, transfer_id, wallet_account_id, currency, network, amount)
SELECT t.entity_id, sqlc.arg(deposit_id), t.transfer_id, nullif(sqlc.arg(wallet_account_id)::text, ''), t.asset, t.network, t.amount FROM channel_transfers t
WHERE t.entity_id = sqlc.arg(entity_id) AND t.transfer_id = sqlc.arg(transfer_id);

-- name: AddWalletDepositEvent :exec
-- The next event of a deposit, before the deposit itself changes. The first one has no
-- state to come from.
INSERT INTO wallet_deposit_events (entity_id, deposit_id, revision, from_status, to_status, actor, reason_code, source_reference)
SELECT d.entity_id, d.deposit_id, d.revision + CASE WHEN sqlc.arg(first)::boolean THEN 0 ELSE 1 END, CASE WHEN NOT sqlc.arg(first)::boolean THEN d.status END, sqlc.arg(to_status), sqlc.arg(actor),
    sqlc.arg(reason_code), sqlc.arg(source_reference)::text
FROM wallet_deposits d WHERE d.entity_id = sqlc.arg(entity_id) AND d.deposit_id = sqlc.arg(deposit_id);

-- name: LockWalletDeposit :one
-- Until the money is booked, whoever receives money there today is its owner.
SELECT d.deposit_id, d.status, d.currency, d.network, trim_scale(d.amount)::text AS amount, coalesce(d.wallet_account_id, '') AS wallet_account_id,
    coalesce(CASE WHEN d.wallet_account_id IS NULL AND d.journal_id IS NULL THEN wallet_transfer_owner(d.entity_id, d.transfer_id) END, '')::text AS found,
    coalesce(d.kyt_result, '') AS kyt_result, coalesce(d.name_result, '') AS name_result, d.hold_reasons,
    t.provider, t.provider_account, coalesce(t.destination, '') AS destination, t.counterparty_cipher, coalesce(t.counterparty_key_version, 0)::integer AS counterparty_key_version,
    EXISTS (SELECT FROM channel_cases c WHERE c.entity_id = d.entity_id AND c.transfer_id = d.transfer_id AND c.kind = 'TRANSFER_DIVERGENT' AND c.status <> 'CLOSED')::boolean AS reports_differ,
    EXISTS (SELECT FROM channel_cases c WHERE c.entity_id = d.entity_id AND c.transfer_id = d.transfer_id AND c.kind = 'SCREENING_DIVERGENT' AND c.status <> 'CLOSED')::boolean AS risks_differ,
    EXISTS (SELECT FROM channel_cases c WHERE c.entity_id = d.entity_id AND c.transfer_id = d.transfer_id AND c.kind = 'SCREENING_DIVERGENT' AND c.status = 'CLOSED' AND c.decision = 'CONFIRM_RISK')::boolean AS risk_confirmed,
    wallet_high_risk(d.entity_id, d.transfer_id)::boolean AS risk_reported
FROM wallet_deposits d JOIN channel_transfers t USING (entity_id, transfer_id)
WHERE d.entity_id = sqlc.arg(entity_id) AND d.transfer_id = sqlc.arg(transfer_id) FOR NO KEY UPDATE OF d;

-- name: LockWalletReceiver :one
-- Whoever activates or suspends the account comes before or after the decision.
SELECT uid, status FROM wallet_accounts WHERE entity_id = sqlc.arg(entity_id) AND wallet_account_id = sqlc.arg(wallet_account_id) FOR NO KEY UPDATE;

-- name: WalletReceiverClosed :one
SELECT EXISTS (SELECT FROM wallet_virtual_accounts v WHERE v.entity_id = sqlc.arg(entity_id) AND v.provider = sqlc.arg(provider) AND v.provider_reference = sqlc.arg(destination) AND v.status = 'CLOSED')::boolean AS closed;

-- name: VerifiedKyc :one
-- The last version whose identity the provider has confirmed.
SELECT application_id, version, applicant_type, schema_version, payload_cipher, payload_key_version FROM kyc_applications
WHERE entity_id = sqlc.arg(entity_id) AND uid = sqlc.arg(uid) AND status IN ('APPROVED_KYC_VENDOR', 'PENDING_VA_PROVIDER', 'REJECTED_VA_PROVIDER', 'VA_OPENED', 'ALLOCATING_ADDRESSES',
    'PROVISIONING_REVIEW', 'ACTIVE', 'SUSPENDED', 'RENEWED')
ORDER BY submitted_at DESC, version DESC LIMIT 1;

-- name: WalletDepositAccounts :one
-- The pool of the provider account and the sub-account of the owner, if both are open.
SELECT coalesce((SELECT p.account_key FROM ledger_accounts p WHERE p.entity_id = sqlc.arg(entity_id) AND p.business_scope = 'WALLET' AND p.currency = sqlc.arg(currency) AND p.owner_key = sqlc.arg(provider_account)
        AND p.category || ':' || p.subaccount = CASE sqlc.arg(currency)::text WHEN 'USD' THEN 'BANK:va_pool' ELSE 'CUSTODY:hot_vault:' || sqlc.arg(network)::text END), '')::text AS pool,
    coalesce((SELECT o.account_key FROM ledger_accounts o WHERE o.entity_id = sqlc.arg(entity_id) AND o.business_scope = 'WALLET' AND o.currency = sqlc.arg(currency) AND o.owner_key = sqlc.arg(owner)
        AND o.category = 'CLIENT' AND o.subaccount = sqlc.arg(subaccount)), '')::text AS owner;

-- Each change comes after its event. What can be decided only once has a statement of
-- its own, because naming such a column a second time is refused.

-- name: MoveWalletDeposit :execrows
UPDATE wallet_deposits SET status = sqlc.arg(status), revision = revision + 1 WHERE entity_id = sqlc.arg(entity_id) AND deposit_id = sqlc.arg(deposit_id);

-- name: NameDepositReceiver :execrows
UPDATE wallet_deposits SET wallet_account_id = sqlc.arg(wallet_account_id)::text, revision = revision + 1 WHERE entity_id = sqlc.arg(entity_id) AND deposit_id = sqlc.arg(deposit_id);

-- name: ConfirmWalletDeposit :execrows
UPDATE wallet_deposits SET status = sqlc.arg(status), confirmations = sqlc.arg(confirmations)::integer, required_confirmations = sqlc.arg(required_confirmations)::integer,
    policy_version = nullif(sqlc.arg(policy_version)::bigint, 0), revision = revision + 1
WHERE entity_id = sqlc.arg(entity_id) AND deposit_id = sqlc.arg(deposit_id);

-- name: BookWalletDeposit :execrows
UPDATE wallet_deposits SET status = sqlc.arg(status), journal_id = sqlc.arg(journal_id)::bigint, kyt_result = nullif(sqlc.arg(kyt_result)::text, ''), name_result = nullif(sqlc.arg(name_result)::text, ''),
    hold_reasons = sqlc.arg(hold_reasons), held = CASE WHEN sqlc.arg(holds)::boolean THEN amount ELSE 0 END, remaining = CASE WHEN sqlc.arg(holds)::boolean THEN amount ELSE 0 END, revision = revision + 1
WHERE entity_id = sqlc.arg(entity_id) AND deposit_id = sqlc.arg(deposit_id);

-- name: ScreenWalletDeposit :execrows
UPDATE wallet_deposits SET kyt_result = sqlc.arg(kyt_result)::text, revision = revision + 1 WHERE entity_id = sqlc.arg(entity_id) AND deposit_id = sqlc.arg(deposit_id);

-- name: CompareDepositName :execrows
UPDATE wallet_deposits SET name_result = sqlc.arg(name_result)::text, revision = revision + 1 WHERE entity_id = sqlc.arg(entity_id) AND deposit_id = sqlc.arg(deposit_id);

-- name: AddDepositReasons :execrows
UPDATE wallet_deposits SET hold_reasons = sqlc.arg(hold_reasons), revision = revision + 1 WHERE entity_id = sqlc.arg(entity_id) AND deposit_id = sqlc.arg(deposit_id);

-- name: MovementRecord :one
SELECT coalesce(d.deposit_id, '') AS deposit_id, coalesce(d.status, '') AS status, t.kind, t.environment, t.provider_account, t.asset, t.network, t.external_tx_id, t.line_index, trim_scale(t.amount)::text AS amount, trim_scale(t.deducted)::text AS deducted,
    coalesce(t.contract, '') AS contract, coalesce(t.destination, '') AS destination, coalesce(t.payout_reference, '') AS payout_reference, t.counterparty_cipher,
    coalesce(t.counterparty_key_version, 0)::integer AS counterparty_key_version, (t.adopted_case_id IS NOT NULL)::boolean AS adopted, t.occurred_at,
    EXISTS (SELECT FROM channel_facts f WHERE f.entity_id = t.entity_id AND f.stage = 'FINAL'
        AND f.subject = coalesce('case-' || t.adopted_case_id || '-', '') || 'transfer:' || t.provider || ':' || t.transfer_id)::boolean AS final
FROM channel_transfers t LEFT JOIN wallet_deposits d ON d.entity_id = t.entity_id AND d.transfer_id = t.transfer_id
WHERE t.entity_id = sqlc.arg(entity_id) AND t.transfer_id = sqlc.arg(transfer_id);

-- name: AdoptMovement :execrows
UPDATE channel_transfers SET adopted_case_id = sqlc.arg(case_id)::bigint, amount = coalesce(nullif(sqlc.arg(amount)::text, '')::numeric, amount),
    deducted = coalesce(nullif(sqlc.arg(deducted)::text, '')::numeric, deducted),
    counterparty_cipher = coalesce(sqlc.narg(counterparty_cipher), counterparty_cipher), counterparty_key_version = coalesce(sqlc.narg(counterparty_key_version), counterparty_key_version)
WHERE entity_id = sqlc.arg(entity_id) AND transfer_id = sqlc.arg(transfer_id);

-- name: AmendWalletDeposit :execrows
UPDATE wallet_deposits SET amount = sqlc.arg(amount)::text::numeric, revision = revision + 1 WHERE entity_id = sqlc.arg(entity_id) AND deposit_id = sqlc.arg(deposit_id);

-- name: UnclaimedMovements :many
-- Money at a place of ours, also one that has ended since, and payments that nobody
-- here has ordered. No journal can name them yet.
SELECT transfer_id, provider, environment, provider_account, asset, network, kind, trim_scale(amount)::text AS amount, coalesce(own_receiver_id, own_source_id, '') AS place, occurred_at
FROM channel_transfers WHERE entity_id = sqlc.arg(entity_id) AND (own_receiver_id IS NOT NULL OR kind = 'PAYOUT' AND payout_reference IS NULL) AND transfer_id > sqlc.arg(after)
ORDER BY transfer_id LIMIT sqlc.arg(page);
