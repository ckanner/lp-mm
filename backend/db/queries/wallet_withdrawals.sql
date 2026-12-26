-- The orders of customers to be paid out.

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
