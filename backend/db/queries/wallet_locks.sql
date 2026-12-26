-- The locks of what is published. Everybody takes them from here.

-- name: LockWalletPolicy :exec
-- Whoever acts under a version holds its lock together with others, and whoever
-- writes the next one has it alone, both until the end of the transaction. Read the
-- version with a statement of its own after this one: a statement sees what was
-- committed before it began, not before it got the lock.
SELECT wallet_policy_lock(sqlc.arg(kind)::text, sqlc.arg(entity)::text, sqlc.arg(key)::text, sqlc.arg(alone)::boolean);
