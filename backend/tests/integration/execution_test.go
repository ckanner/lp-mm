//go:build integration

package integration

// G0 executes single-leg, zero-fee spot facts against PostgreSQL and the local
// venue. Fixed, preapproved inputs stand in for T07–T12 quoting and validation.
// These tests do not implement a production scheduler or an HTTP endpoint.

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func executionSchema(t *testing.T) (*database, string, string) {
	t.Helper()
	d := openDatabase(t)
	migration, err := os.ReadFile("../../db/migrations/00002_execution.sql")
	requireOK(t, err)
	up, down, ok := strings.Cut(string(migration), "-- +goose Down")
	if !ok || !strings.Contains(up, "-- +goose Up") {
		t.Fatal("invalid execution migration")
	}
	requireOK(t, d.migrate(t.Context(), up))
	return d, up, down
}

func newExecution(t *testing.T) *database {
	t.Helper()
	d, _, _ := executionSchema(t)
	execute(t, d.a, `INSERT INTO capacity_usage(entity_id,institution_id,currency,ceiling)
		VALUES ('issuer','client','USD',7007);
		INSERT INTO ledger_accounts(entity_id,account_key,category,owner_key,subaccount,currency)
		SELECT 'issuer',account,category,account,'main',currency
		FROM (VALUES ('trading','TRADING'),('client','CLIENT'),('venue','VENUE')) AS a(account,category)
		CROSS JOIN (VALUES ('BTC'),('USDT')) AS c(currency);`)
	return d
}

func TestExecutionMigration(t *testing.T) {
	d, up, down := executionSchema(t)
	requireOK(t, d.migrate(t.Context(), down))
	expect(t, d.b, "to_regclass('customer_trades') IS NULL AND to_regclass('journals') IS NOT NULL")
	requireOK(t, d.migrate(t.Context(), up))
	// An identity without a posted position and durable task cannot commit.
	_, err := d.a.Exec(t.Context(), `INSERT INTO customer_trades
		(entity_id,institution_id,client_order_id,quote_id,pair,side,quantity,price)
		VALUES ('issuer','client','x','q','BTC/USDT','BUY',1,1)`)
	code(t, err, "23503")
	expect(t, d.b, "NOT EXISTS (SELECT FROM customer_trades)")
	d = newExecution(t)
	apply(t.Context(), d.a, submit(fixedTrade(t, "A"))).check(t, nil, false)
	code(t, d.migrate(t.Context(), down), "LP007")
	for _, table := range []string{"customer_trades", "position_events"} {
		_, err = d.b.Exec(t.Context(), "DELETE FROM "+table)
		code(t, err, "LP003")
	}
}

func units(t *testing.T, text string) amount.Decimal {
	t.Helper()
	d, err := amount.ParsePositive(text, amount.MaxScale)
	requireOK(t, err)
	return d
}

func fixedTrade(t *testing.T, id string) postgres.CustomerTrade {
	return postgres.CustomerTrade{
		Entity: "issuer", Institution: "client", ClientOrderID: "C-" + id, QuoteID: "Q-" + id, Pair: "BTC/USDT",
		Actor: "trader", TradingAccount: "trading", ClientAccount: "client", CapacityCurrency: "USD",
		Side: venue.Buy, Quantity: units(t, "0.10"), Price: units(t, "70070"),
		CreditUsage: units(t, "7007"), // 1 USDT = 1 USD in this fixture only.
	}
}

func submit(trade postgres.CustomerTrade) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.RecordCustomerTrade(ctx, trade)
	}
}

func enqueue(plan postgres.VenuePlan) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.QueueVenueOrder(ctx, plan)
	}
}

func acquire(order venue.Order) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.ClaimVenueSend(ctx, "issuer", order)
	}
}

func confirm(report postgres.VenueReport) operation {
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		return f.ConfirmVenueOrder(ctx, report)
	}
}

// Exercise a real write then force rollback after all dependent facts exist.
func dryRun(t *testing.T, d *database, op operation) {
	t.Helper()
	stop := errors.New("rollback fixture")
	err := postgres.New(d.a).WithinFacts(t.Context(), func(f *postgres.Facts) error {
		got, err := op(t.Context(), f)
		if err != nil || got.Replay || got.ID <= 0 {
			t.Fatalf("new write expected, got %+v %v", got, err)
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
}

func TestG0Capacity(t *testing.T) {
	d := newExecution(t)
	a, b := fixedTrade(t, "A"), fixedTrade(t, "B")
	winner, loser := d.contend(t, submit(a), submit(b), false)
	loser.check(t, postgres.ErrCapacity, false)
	a.QuoteID = "Q-changed"
	if replay := apply(t.Context(), d.b, submit(a)).check(t, nil, true); replay != winner {
		t.Fatal("successful client order changed identity")
	}
	expect(t, d.b, `(SELECT client_order_id='C-A' AND quote_id='Q-A' AND quantity=0.1 AND price=70070
		FROM customer_trades WHERE id=$1) AND NOT EXISTS(SELECT FROM venue_orders)`, winner)
	// A refusal did not burn order B. Grant temporary headroom, prove it can
	// succeed, and roll it back before observing the original committed state.
	execute(t, d.a, "UPDATE capacity_usage SET ceiling=14014")
	dryRun(t, d, submit(b))
	execute(t, d.a, "UPDATE capacity_usage SET ceiling=7007")
	t.Logf("pg_blocking_pids verified holder=%d waiter=%d winner=C-A rejected=C-B replay_id=%d", d.a.PgConn().PID(), d.b.PgConn().PID(), winner)
	checkBooks(t, d.b, books{positions: 1, net: "-0.1", tradingCash: "-7007"})
}

type books struct {
	positions, residualTasks int
	net, tradingCash         string
}

// Check the committed rows from a different connection, including an
// independent ledger rebuild. Log exact decimal text, never binary floats.
func checkBooks(t *testing.T, c *pgx.Conn, want books) {
	t.Helper()
	expect(t, c, `(SELECT used=7007 AND ceiling=7007 FROM capacity_usage)
		AND (SELECT count(*) FROM customer_trades)=1
		AND (SELECT count(*) FROM capacity_holds)=1
		AND (SELECT count(*) FROM position_events)=$1
		AND (SELECT count(*) FROM venue_fills)=$1-1
		AND (SELECT count(*) FROM journals)=$1
		AND (SELECT count(*) FROM entries)=4*$1
		AND (SELECT count(*) FROM audit_events)=$1+1
		AND (SELECT count(*) FROM hedge_tasks)=$1+$2::int
		AND (SELECT count(*) FROM hedge_tasks WHERE terminal_order_id IS NOT NULL)=$2
		AND (SELECT sum(delta) FROM position_events WHERE asset='BTC')=$3::text::numeric
		AND (SELECT balance FROM ledger_accounts WHERE account_key='trading' AND currency='BTC')=-$3::text::numeric
		AND (SELECT balance FROM ledger_accounts WHERE account_key='trading' AND currency='USDT')=$4::text::numeric
		AND (SELECT balance FROM ledger_accounts WHERE account_key='client' AND currency='BTC')=-0.1
		AND (SELECT balance FROM ledger_accounts WHERE account_key='client' AND currency='USDT')=7007`,
		want.positions, want.residualTasks, want.net, want.tradingCash)
	expect(t, c, `NOT EXISTS (SELECT FROM entries GROUP BY journal_id,currency
			HAVING sum(CASE side WHEN 'D' THEN amount ELSE -amount END)<>0)
		AND NOT EXISTS (SELECT FROM ledger_accounts a WHERE balance<>COALESCE((
			SELECT sum(CASE side WHEN 'D' THEN amount ELSE -amount END) FROM entries e
			WHERE e.entity_id=a.entity_id AND e.account_key=a.account_key AND e.currency=a.currency),0))`)
	var snapshot string
	requireOK(t, c.QueryRow(t.Context(), `SELECT json_build_object(
		'orders',(SELECT json_agg(json_build_array(client_order_id,quote_id,side,pair,quantity::text,price::text) ORDER BY id) FROM customer_trades),
		'used_usd',(SELECT used::text FROM capacity_usage),
		'hedge',(SELECT json_agg(json_build_array(client_order_id,external_id,state,filled::text,in_flight::text) ORDER BY id) FROM venue_orders),
		'fills',(SELECT json_agg(json_build_array(trade_id,quantity::text,price::text) ORDER BY id) FROM venue_fills),
		'position_btc',(SELECT sum(delta)::text FROM position_events),
		'events',(SELECT json_agg(delta::text ORDER BY id) FROM position_events),
		'tasks',(SELECT count(*) FROM hedge_tasks),
		'recalculate',(SELECT count(*) FROM hedge_tasks WHERE terminal_order_id IS NOT NULL),
		'entries',(SELECT json_agg(json_build_array(journal_id,account_key,currency,side,amount::text) ORDER BY journal_id,line_no) FROM entries),
		'balances',(SELECT json_agg(json_build_array(account_key,currency,balance::text) ORDER BY account_key,currency) FROM ledger_accounts)
	)::text`).Scan(&snapshot))
	t.Log("database", snapshot)
}
