-- The orders of customers to be paid out.

-- name: BoundTransaction :exec
-- In milliseconds, until the end of the transaction. Zero is no bound.
SELECT set_config('lock_timeout', sqlc.arg(wait)::bigint::text, true), set_config('transaction_timeout', sqlc.arg(whole)::bigint::text, true);

-- name: WithdrawalsOpen :one
SELECT EXISTS (SELECT FROM wallet_controls WHERE entity_id = sqlc.arg(entity_id) AND control = 'WITHDRAWAL' AND NOT halted)::boolean AS open;

-- name: WithdrawalTerms :one
-- What a rail takes now. For SWIFT each way to bear the charges has terms of its own.
SELECT revision, trim_scale(fixed_fee)::text AS fixed_fee, trim_scale(fee_rate)::text AS fee_rate, trim_scale(min_amount)::text AS min_amount, trim_scale(max_amount)::text AS max_amount
FROM withdraw_fee_policies WHERE entity_id = sqlc.arg(entity_id) AND rail = sqlc.arg(rail) AND charge_bearer IS NOT DISTINCT FROM sqlc.narg(charge_bearer)::text
ORDER BY revision DESC LIMIT 1;

-- name: WalletOwes :one
SELECT wallet_owes(sqlc.arg(entity_id), sqlc.arg(wallet_account_id))::boolean AS owes;

-- name: WalletWithdrawal :one
-- By the number here or by that of the customer. The other one is empty, which none is.
SELECT w.wallet_account_id, w.withdrawal_id, w.client_withdrawal_id, w.intent_hmac, w.intent_hmac_key_version, w.rail, w.currency, w.charge_bearer, b.display_target,
    trim_scale(w.requested)::text AS requested, trim_scale(w.fee)::text AS fee, trim_scale(w.settled)::text AS settled, trim_scale(w.charged_fee)::text AS charged_fee,
    trim_scale(w.released)::text AS released, trim_scale(w.returned)::text AS returned, w.status, coalesce(w.failure_reason, '')::text AS failure_reason, w.created_at, w.completed_at
FROM wallet_accounts a JOIN wallet_withdrawals w USING (entity_id, wallet_account_id) JOIN wallet_beneficiaries b USING (entity_id, wallet_account_id, beneficiary_id)
WHERE a.entity_id = sqlc.arg(entity_id) AND a.uid = sqlc.arg(uid) AND (w.withdrawal_id = sqlc.arg(withdrawal_id)::text OR w.client_withdrawal_id = sqlc.arg(client_withdrawal_id)::text);

-- name: WithdrawalPayee :one
-- A saved target as it is named, before anything is locked. Its rail never changes.
SELECT b.rail, b.display_target, b.target_cipher, b.target_key_version FROM wallet_beneficiaries b
WHERE b.entity_id = sqlc.arg(entity_id) AND b.wallet_account_id = sqlc.arg(wallet_account_id) AND b.beneficiary_id = sqlc.arg(beneficiary_id) AND b.saved AND b.deleted_at IS NULL;

-- name: WalletPayeeNow :one
-- As it stays until the end, since its place is held. The cooldown runs by the clock of the database.
SELECT (b.deleted_at IS NOT NULL)::boolean AS deleted, (b.verified_at IS NOT NULL)::boolean AS verified,
    coalesce(b.verified_at <= clock_timestamp() - make_interval(hours => sqlc.arg(hours)::integer), false)::boolean AS settled
FROM wallet_beneficiaries b WHERE b.entity_id = sqlc.arg(entity_id) AND b.beneficiary_id = sqlc.arg(beneficiary_id);

-- name: WithdrawLimitsNow :one
-- The version is 0 when nobody has published any. The lock goes first, so the shares of
-- the others are added up by a statement of its own.
SELECT coalesce(l.version, 0)::bigint AS version, coalesce(trim_scale(l.single_limit), 0)::text AS single_limit, coalesce(trim_scale(l.client_day_limit), 0)::text AS client_day_limit,
    coalesce(trim_scale(l.global_hour_limit), 0)::text AS global_hour_limit, coalesce(trim_scale(l.global_day_limit), 0)::text AS global_day_limit, coalesce(l.target_cooldown_hours, 0)::integer AS target_cooldown_hours
FROM withdraw_limits_now(sqlc.arg(entity_id)::text, sqlc.arg(currency)::text) l;

-- name: WithdrawUsed :one
SELECT trim_scale(u.client_day)::text AS client_day, trim_scale(u.global_hour)::text AS global_hour, trim_scale(u.global_day)::text AS global_day
FROM withdraw_used(sqlc.arg(entity_id)::text, sqlc.arg(wallet_account_id)::text, sqlc.arg(currency)::text, sqlc.arg(withdrawal_id)::text, clock_timestamp()) u;

-- name: HoldWalletAccount :one
SELECT a.status FROM wallet_accounts a WHERE a.entity_id = sqlc.arg(entity_id) AND a.wallet_account_id = sqlc.arg(wallet_account_id) FOR NO KEY UPDATE;

-- name: WithdrawalAccounts :one
-- The two sub-accounts of a customer, if both are open.
SELECT coalesce(max(o.account_key) FILTER (WHERE o.subaccount = 'wallet_available'), '')::text AS available, coalesce(max(o.account_key) FILTER (WHERE o.subaccount = 'wallet_withdraw_frozen'), '')::text AS frozen
FROM ledger_accounts o WHERE o.entity_id = sqlc.arg(entity_id) AND o.business_scope = 'WALLET' AND o.category = 'CLIENT' AND o.currency = sqlc.arg(currency) AND o.owner_key = sqlc.arg(wallet_account_id);

-- name: AvailableBalance :one
-- What we owe the customer is written as a negative balance.
SELECT trim_scale(-o.balance)::text AS available FROM ledger_accounts o WHERE o.entity_id = sqlc.arg(entity_id) AND o.account_key = sqlc.arg(account_key) AND o.currency = sqlc.arg(currency);

-- name: OwnWalletAddress :one
-- Where customers pay in, and the places of our own, also after their end. A bank account
-- has no network, and is found only where the provider names an account by its number.
SELECT (EXISTS (SELECT FROM wallet_virtual_accounts v WHERE v.entity_id = sqlc.arg(entity_id) AND sqlc.arg(network)::text = '' AND v.provider_reference = sqlc.arg(address)::text)
    OR EXISTS (SELECT FROM channel_own_receivers r WHERE r.network IS NULL AND sqlc.arg(network)::text = '' AND r.location = sqlc.arg(address)::text)
    OR EXISTS (SELECT FROM wallet_crypto_addresses a WHERE a.entity_id = sqlc.arg(entity_id) AND a.network = sqlc.arg(network)::text
        AND CASE WHEN a.network = 'ERC20' THEN lower(a.address) ELSE a.address END = sqlc.arg(address)::text)
    OR EXISTS (SELECT FROM channel_own_receivers r WHERE channel_place(r.network, r.provider, r.location) = channel_place(sqlc.arg(network)::text, '', sqlc.arg(address)::text)))::boolean AS ours;

-- name: AddWalletWithdrawal :exec
INSERT INTO wallet_withdrawals (entity_id, withdrawal_id, wallet_account_id, client_withdrawal_id, intent_hmac, intent_hmac_key_version, request_cipher, request_key_version, contact_email_masked,
    beneficiary_id, rail, currency, charge_bearer, fee_revision, requested, fee, remaining_frozen, freeze_journal_id)
VALUES (sqlc.arg(entity_id), sqlc.arg(withdrawal_id), sqlc.arg(wallet_account_id), sqlc.arg(client_withdrawal_id), sqlc.arg(intent_hmac), sqlc.arg(key_version)::integer, sqlc.arg(request_cipher), sqlc.arg(key_version)::integer,
    sqlc.arg(contact_email_masked), sqlc.arg(beneficiary_id), sqlc.arg(rail), sqlc.arg(currency), sqlc.narg(charge_bearer), sqlc.arg(fee_revision), sqlc.arg(requested)::text::numeric, sqlc.arg(fee)::text::numeric,
    sqlc.arg(requested)::text::numeric, sqlc.arg(freeze_journal_id));

-- name: AddWithdrawalEvent :exec
INSERT INTO wallet_withdrawal_events (entity_id, withdrawal_id, revision, from_status, to_status, actor, reasons, policy_version)
VALUES (sqlc.arg(entity_id), sqlc.arg(withdrawal_id), sqlc.arg(revision), nullif(sqlc.arg(from_status)::text, ''), sqlc.arg(to_status), sqlc.arg(actor), coalesce(sqlc.narg(reasons)::text[], '{}'), nullif(sqlc.arg(policy_version)::bigint, 0));

-- name: TakeWithdrawQuota :exec
INSERT INTO withdraw_quota_reservations (entity_id, withdrawal_id, wallet_account_id, currency, amount, policy_version)
VALUES (sqlc.arg(entity_id), sqlc.arg(withdrawal_id), sqlc.arg(wallet_account_id), sqlc.arg(currency), sqlc.arg(amount)::text::numeric, sqlc.arg(policy_version));

-- name: JudgeWalletWithdrawal :exec
-- The guards of the table compare this with the events when the transaction ends.
UPDATE wallet_withdrawals SET status = sqlc.arg(status), revision = revision + 1 WHERE entity_id = sqlc.arg(entity_id) AND withdrawal_id = sqlc.arg(withdrawal_id) AND status = 'FROZEN_EVALUATING';

-- name: WithdrawalTarget :one
-- The targets come before the order itself. Which one it has never changes.
SELECT w.wallet_account_id, b.beneficiary_id, b.target_hmac, b.target_hmac_key_version FROM wallet_withdrawals w JOIN wallet_beneficiaries b USING (entity_id, wallet_account_id, beneficiary_id)
WHERE w.entity_id = sqlc.arg(entity_id) AND w.withdrawal_id = sqlc.arg(withdrawal_id);

-- name: HoldWithdrawal :exec
SELECT FROM wallet_withdrawals WHERE entity_id = sqlc.arg(entity_id) AND withdrawal_id = sqlc.arg(withdrawal_id) FOR NO KEY UPDATE;

-- name: WithdrawalHolds :one
-- What keeps the money of an account back for now. A switch without a row is stopped.
SELECT ((SELECT count(*) FROM wallet_controls c WHERE c.entity_id = a.entity_id AND c.control = ANY(sqlc.arg(controls)::text[]) AND NOT c.halted) < cardinality(sqlc.arg(controls)::text[]))::boolean AS halted,
    wallet_owes(a.entity_id, a.wallet_account_id)::boolean AS owes,
    EXISTS (SELECT FROM wallet_security_cooldowns c WHERE c.entity_id = a.entity_id AND c.uid = a.uid AND c.created_at + c.hours * interval '1 hour' > clock_timestamp())::boolean AS cooling
FROM wallet_accounts a WHERE a.entity_id = sqlc.arg(entity_id) AND a.wallet_account_id = sqlc.arg(wallet_account_id);
