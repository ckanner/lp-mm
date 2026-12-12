package postgres

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func decimalValue(t *testing.T, s string) amount.Decimal {
	t.Helper()
	d, err := amount.Parse(s, amount.MaxScale)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestCashAndPriceBounds(t *testing.T) {
	for _, tc := range []struct {
		code, value string
		want        bool
	}{
		{"JPY", "1", true}, {"JPY", "0.1", false}, {"USD", "0.01", true}, {"HKD", "0.001", false},
		{"BTC", "0.000000000000000001", true}, {"BTC", "0", false}, {"btc", "1", false},
	} {
		if validCash(tc.code, decimalValue(t, tc.value)) != tc.want {
			t.Errorf("%+v", tc)
		}
	}
	q, p := decimalValue(t, "1"), decimalValue(t, "7.812345")
	if !validLeg("USD/HKD", venue.Buy, q, p) || validLeg("JPY/USD", venue.Buy, p, q) ||
		validLeg("BTC/BTC", venue.Sell, q, p) || validLeg("BTC/USD/JPY", venue.Sell, q, p) ||
		validLeg("BTC/USD", "?", q, p) || validLeg("BTC/USD", venue.Buy, q, amount.Decimal{}) {
		t.Fatal("price has its own scale and quantity is base-denominated")
	}
}

func TestExecutionTransactions(t *testing.T) {
	ctx := t.Context()
	n := func(s string) amount.Decimal { return decimalValue(t, s) }
	customer := CustomerTrade{
		Entity: "issuer", Institution: "client", ClientOrderID: "C-1", QuoteID: "Q-1", Pair: "BTC/USDT",
		Actor: "trader", TradingAccount: "trading", ClientAccount: "client", CapacityCurrency: "USD",
		Side: venue.Buy, Quantity: n("0.1"), Price: n("70070"), CreditUsage: n("7007"),
	}
	o := venue.Order{Key: venue.Key{Venue: "sim", Account: "local", Pair: "BTC/USDT", ClientID: "H-1"},
		Side: venue.Buy, Quantity: n("0.1"), Limit: n("70000")}
	plan := VenuePlan{Entity: "issuer", TradingAccount: "trading", InventoryAccount: "venue", TaskID: 1, Order: o}
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	fill := venue.Fill{Key: o.Key, OrderID: "O-1", TradeID: "T-1", Quantity: n("0.04"), Price: o.Limit, At: now}
	r := VenueReport{Entity: "issuer", Actor: "worker", TradingAccount: "trading", InventoryAccount: "venue",
		Evidence: venue.Evidence{Order: o, OrderID: fill.OrderID, State: venue.Partial, Filled: fill.Quantity, At: now},
		Fills:    []venue.Fill{fill}}
	type action func(*Facts) (Result, error)
	trade := func(c CustomerTrade) action {
		return func(f *Facts) (Result, error) { return f.RecordCustomerTrade(ctx, c) }
	}
	queue := func(p VenuePlan) action { return func(f *Facts) (Result, error) { return f.QueueVenueOrder(ctx, p) } }
	claim := func(order venue.Order) action {
		return func(f *Facts) (Result, error) { return f.ClaimVenueSend(ctx, "issuer", order) }
	}
	report := func(e VenueReport) action {
		return func(f *Facts) (Result, error) { return f.ConfirmVenueOrder(ctx, e) }
	}

	// Deliberately ignore the operation error. A failed statement, including
	// a nested reservation or journal, must still prevent a commit.
	check := func(t *testing.T, run action, steps []step, want Result, failure error) {
		t.Helper()
		tx := &fakeTx{t: t, steps: steps}
		err := New(tx).WithinFacts(ctx, func(f *Facts) error {
			got, err := run(f)
			if got != want || !errors.Is(err, failure) {
				t.Fatalf("got %+v %v want %+v %v", got, err, want, failure)
			}
			return nil
		})
		if len(tx.steps) != 0 || !errors.Is(err, failure) || (tx.commit == 1) != (failure == nil) || (tx.rollback == 1) != (failure != nil) {
			t.Fatalf("remaining=%v err=%v commit=%d rollback=%d", tx.steps, err, tx.commit, tx.rollback)
		}
	}
	ok := func(name string) step { return step{name, 42, nil} }
	miss := func(name string) step { return step{name, 0, pgx.ErrNoRows} }
	success := Result{ID: 42}
	replayed := Result{ID: 42, Replay: true}
	posting := []step{ok("ClaimJournal"), ok("WriteEntry"), ok("WriteEntry"), ok("WriteEntry"), ok("WriteEntry"), ok("AuditJournal"), ok("PositionAndTask")}
	holding := []step{ok("ClaimCustomerTrade"), ok("ClaimHold"), ok("AuditHold")}
	lock := ok("LockVenueOrder")
	cancel := r
	cancel.Evidence.State = venue.Canceled
	for _, tc := range []struct {
		name  string
		run   action
		steps []step
	}{
		{"trade", trade(customer), slices.Concat(holding, posting)},
		{"queue", queue(plan), []step{ok("QueueVenueOrder")}},
		{"claim", claim(o), []step{ok("ClaimVenueSend")}},
		{"partial", report(r), slices.Concat([]step{lock, ok("ClaimVenueFill")}, posting, []step{ok("ConfirmVenueOrder")})},
		{"cancel", report(cancel), []step{lock, miss("ClaimVenueFill"), ok("MatchVenueFill"), ok("ConfirmVenueOrder"), ok("RecomputeResidual")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check(t, tc.run, tc.steps, success, nil)
			for i, s := range tc.steps {
				t.Run(fmt.Sprintf("fail-%d-%s", i, s.name), func(t *testing.T) {
					broken := slices.Clone(tc.steps[:i+1])
					broken[i].err = io.EOF
					check(t, tc.run, broken, Result{}, io.EOF)
				})
			}
		})
	}
	check(t, trade(customer), []step{miss("ClaimCustomerTrade"), ok("ExistingCustomerTrade")}, replayed, nil)
	check(t, trade(customer), []step{ok("ClaimCustomerTrade"), miss("ClaimHold"), ok("MatchHold")}, Result{}, ErrConflict)
	check(t, trade(customer), slices.Concat(holding, []step{miss("ClaimJournal"), ok("MatchJournal")}), Result{}, ErrConflict)
	check(t, queue(plan), []step{miss("QueueVenueOrder")}, Result{}, ErrConflict)
	check(t, claim(o), []step{miss("ClaimVenueSend")}, Result{}, ErrConflict)
	check(t, report(r), []step{miss("LockVenueOrder")}, Result{}, ErrConflict)
	check(t, report(r), []step{lock, miss("ClaimVenueFill"), miss("MatchVenueFill")}, Result{}, ErrConflict)
	for _, replay := range []bool{false, true} {
		steps := []step{lock, miss("ClaimVenueFill"), ok("MatchVenueFill"), miss("ConfirmVenueOrder")}
		if replay {
			check(t, report(r), append(steps, ok("MatchVenueOrder")), replayed, nil)
		} else {
			check(t, report(r), append(steps, miss("MatchVenueOrder")), Result{}, ErrConflict)
		}
	}

	for _, run := range []action{trade(CustomerTrade{}), queue(VenuePlan{}), claim(venue.Order{}), report(VenueReport{})} {
		check(t, run, nil, Result{}, ErrInvalid)
	}
	unpostable := plan
	unpostable.Order.Limit = n("0.000000000000000001")
	check(t, queue(unpostable), nil, Result{}, ErrInvalid)
	unpostable.Order.Quantity = n("10000000000000000000000000000000000000")
	unpostable.Order.Limit = n("10")
	check(t, queue(unpostable), nil, Result{}, ErrInvalid)
	for _, state := range []venue.State{venue.Accepted, venue.Unknown, "INVALID"} {
		bad := r
		bad.Evidence.State = state
		check(t, report(bad), nil, Result{}, ErrInvalid)
	}
	for _, change := range []func(*venue.Fill){
		func(x *venue.Fill) { x.Key.Account = "other" },
		func(x *venue.Fill) { x.OrderID = "other" },
		func(x *venue.Fill) { x.TradeID = "" },
		func(x *venue.Fill) { x.Quantity = amount.Decimal{} },
		func(x *venue.Fill) { x.At = now.Add(time.Nanosecond) },
		func(x *venue.Fill) { x.Fee = n("0.01") },
		func(x *venue.Fill) { x.Price = n("70000.01") },
	} {
		bad := r
		bad.Fills = []venue.Fill{fill}
		change(&bad.Fills[0])
		check(t, report(bad), []step{lock}, Result{}, ErrInvalid)
	}
	badSell := r
	badSell.Evidence.Order.Side = venue.Sell
	badSell.Evidence.Order.Limit = n("70001")
	check(t, report(badSell), []step{lock}, Result{}, ErrInvalid)
	for _, price := range []string{"0.000000000000000001", "70000.001"} {
		inexact := customer
		inexact.Pair = "BTC/USD"
		inexact.Price = n(price)
		check(t, trade(inexact), holding, Result{}, ErrInvalid)
	}
}
