-- +goose Up
-- Account metadata is permanent. A new owner or subaccount is a new account.
-- For the runtime role also revoke DDL/TRUNCATE and direct balance updates.
CREATE TRIGGER ledger_dimensions_immutable
    BEFORE UPDATE OF id, entity_id, account_key, category, owner_key, subaccount, currency
    OR DELETE ON ledger_accounts FOR EACH ROW EXECUTE FUNCTION reject_fact_mutation();

-- Avoid silently creating or overwriting a balance without a journal.
-- Depth is an application error check, not an authorization boundary.
-- +goose StatementBegin
CREATE FUNCTION guard_account_balances() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF (TG_OP = 'INSERT' AND NEW.balance <> 0) OR
       (TG_OP = 'UPDATE' AND pg_trigger_depth() = 1) THEN
        RAISE EXCEPTION 'post a journal to change a balance' USING ERRCODE = 'LP003';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER ledger_balance_posted BEFORE INSERT OR UPDATE OF balance ON ledger_accounts
    FOR EACH ROW EXECUTE FUNCTION guard_account_balances();

-- Reject fractional minor units, never round. Zero padding on exact amounts
-- may be preserved for internal entries. Wire precision is checked earlier.
ALTER TABLE entries ADD CONSTRAINT ledger_fiat_unit CHECK (
    CASE WHEN currency = 'JPY' THEN amount = trunc(amount)
         WHEN currency IN ('USD','GBP','EUR','CAD','CHF','AUD','HKD','SGD') THEN amount = trunc(amount,2)
         ELSE TRUE END
);

-- +goose Down
-- Do not downgrade the defenses of a ledger that already has accounts.
LOCK TABLE ledger_accounts IN ACCESS EXCLUSIVE MODE;
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT FROM ledger_accounts) THEN
        RAISE EXCEPTION 'refusing to remove active ledger safeguards' USING ERRCODE = 'LP007';
    END IF;
END;
$$;
-- +goose StatementEnd
ALTER TABLE entries DROP CONSTRAINT ledger_fiat_unit;
DROP TRIGGER ledger_balance_posted ON ledger_accounts;
DROP TRIGGER ledger_dimensions_immutable ON ledger_accounts;
DROP FUNCTION guard_account_balances();
