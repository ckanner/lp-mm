//go:build integration

package integration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func postAll(journals ...postgres.Journal) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		results, err := f.PostAll(ctx, journals)
		if err != nil {
			return postgres.Result{}, err
		}
		return results[0], nil
	}
}

func sqlState(err error) string {
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		return refused.Code
	}
	return ""
}

// Two units of work each post the same two pairs of accounts, crosswise.
func crossed(ref string) (postgres.Journal, postgres.Journal) {
	return walletEntry("WALLET_DEPOSIT", ref+"-chain", "USDT", "10", "wallet:vault", "wallet:client"),
		walletEntry("WALLET_DEPOSIT", ref+"-wire", "USD", "3", "wallet:bank", "wallet:client")
}

func TestWalletJournalLocks(t *testing.T) {
	d := walletBoard(t, walletMigration).database
	openWallet(t, d, "USD", "USDT")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	both := func(run func(conn *pgx.Conn, first, second postgres.Journal, reached chan<- struct{}, other <-chan struct{}) error, ref string) (failed []string) {
		t.Helper()
		done, a, b := make(chan error, 2), make(chan struct{}, 1), make(chan struct{}, 1)
		chain, wire := crossed(ref + "-a")
		otherChain, otherWire := crossed(ref + "-b")
		go func() { done <- run(d.a, chain, wire, a, b) }()
		go func() { done <- run(d.b, otherWire, otherChain, b, a) }()
		for range 2 {
			if err := <-done; err != nil {
				failed = append(failed, sqlState(err))
			}
		}
		return failed
	}

	// Posted one by one, each holds its first pair and wants the other's.
	failed := both(func(conn *pgx.Conn, first, second postgres.Journal, reached chan<- struct{}, other <-chan struct{}) error {
		return postgres.New(conn).WithinFacts(ctx, func(f *postgres.Facts) error {
			if _, err := f.Post(ctx, first); err != nil {
				return err
			}
			if _, err := conn.Exec(ctx, "SET CONSTRAINTS ALL IMMEDIATE;SET CONSTRAINTS ALL DEFERRED"); err != nil {
				return err
			}
			reached <- struct{}{}
			select {
			case <-other:
			case <-ctx.Done():
				return ctx.Err()
			}
			_, err := f.Post(ctx, second)
			return err
		})
	}, "single")
	if len(failed) != 1 || failed[0] != "40P01" {
		t.Fatal("separate posts must still show the deadlock", failed)
	}
	walletBalance(t, d, "wallet:client", "USDT", "-10")
	walletBalance(t, d, "wallet:client", "USD", "-3")

	// Locked together, the second waits for the first and then succeeds.
	chain, wire := crossed("held-a")
	otherChain, otherWire := crossed("held-b")
	_, waited := d.contend(t, postAll(chain, wire), postAll(otherWire, otherChain), false)
	waited.check(t, nil, false)
	walletBalance(t, d, "wallet:client", "USDT", "-30")
	walletBalance(t, d, "wallet:client", "USD", "-9")
	for _, ref := range []string{"r1", "r2", "r3", "r4", "r5", "r6", "r7", "r8"} {
		if failed := both(func(conn *pgx.Conn, first, second postgres.Journal, _ chan<- struct{}, _ <-chan struct{}) error {
			return apply(ctx, conn, postAll(first, second)).err
		}, ref); len(failed) != 0 {
			t.Fatal("journals locked together failed", ref, failed)
		}
	}
	walletBalance(t, d, "wallet:client", "USDT", "-190")
	walletBalance(t, d, "wallet:vault", "USDT", "190")
	walletBalance(t, d, "wallet:client", "USD", "-57")
	walletBalance(t, d, "wallet:bank", "USD", "57")

	// The order is that of the keys. While the smallest one is taken, none of
	// the others may be held.
	chain, wire = crossed("order")
	done := make(chan outcome, 1)
	requireOK(t, pgx.BeginFunc(ctx, d.a, func(tx pgx.Tx) error {
		const lock = "SELECT FROM ledger_accounts WHERE entity_id='issuer' AND account_key=$1 AND currency=$2 FOR NO KEY UPDATE NOWAIT"
		if _, err := tx.Exec(ctx, lock, "wallet:bank", "USD"); err != nil {
			return err
		}
		waiter := int32(d.b.PgConn().PID())
		go func() { done <- apply(ctx, d.b, postAll(chain, wire)) }()
		for blocked := false; !blocked; {
			if err := tx.QueryRow(ctx, "SELECT pg_backend_pid()=ANY(pg_blocking_pids($1::int))", waiter).Scan(&blocked); err != nil {
				return err
			}
		}
		for _, x := range [][2]string{{"wallet:client", "USD"}, {"wallet:client", "USDT"}, {"wallet:vault", "USDT"}} {
			if _, err := tx.Exec(ctx, lock, x[0], x[1]); err != nil {
				return err
			}
		}
		return nil
	}))
	(<-done).check(t, nil, false)

	// One bad journal leaves nothing of the good one.
	chain, wire = crossed("atomic")
	wire.Lines[0].Amount = "4"
	apply(ctx, d.a, postAll(chain, wire)).check(t, postgres.ErrUnbalanced, false)
	chain, wire = crossed("closed")
	wire.Lines[0].Account = "wallet:none"
	apply(ctx, d.a, postAll(chain, wire)).check(t, postgres.ErrNoAccount, false)
	walletBalance(t, d, "wallet:client", "USDT", "-200")
}
