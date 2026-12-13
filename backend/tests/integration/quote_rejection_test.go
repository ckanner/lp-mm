//go:build integration

package integration

import (
	"context"
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/jackc/pgx/v5"
)

// The admission transaction succeeds normally. Only the business COMMIT
// acknowledgement is lost, after the quote and its success audit were saved.
type lostQuoteReply struct {
	*pgx.Conn
	begins int
}

func (c *lostQuoteReply) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := c.Conn.BeginTx(ctx, opts)
	c.begins++
	if c.begins == 2 {
		return orderDropTx{tx}, err
	}
	return tx, err
}

func TestQuoteRejection(t *testing.T) {
	ctx := t.Context()
	d, _ := orderSchema(t)
	extendSchema(t, d, "00011_identity")
	s, policy := configureOrders(t, d)
	buyer := consoleClient()
	buyer.Role = id.Customer
	user := consoleSubject(t, d, buyer, true)
	ticket := user.login(t)
	trading := postgres.Desk{Trading: postgres.New(d.a), Snapshot: func(entity string) desk.Inputs {
		if entity != s.Entity {
			t.Fatal("unexpected quote scope")
		}
		return desk.Inputs{Live: s.Live, Observations: s.Observations, Controls: s.Controls}
	}}
	src := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	in := desk.Input{Task: desk.Quote, Target: buyer.Account, Quote: orders.Request{Pair: src.Pair, Side: "BUY", Quantity: "0.05"}}
	var refused, quoted int
	check := func(want error, public, event string) {
		t.Helper()
		r := user.request
		r.RequestID = rand.Text()
		out, err := trading.Run(ctx, r, user.Rules, ticket, in)
		if !errors.Is(err, want) || desk.Rejection(err) != public || (out.Quote.QuoteID != "") != (want == nil) {
			t.Fatalf("quote public=%q want %q, err=%v", desk.Rejection(err), public, err)
		}
		if event != "" {
			refused++
			expect(t, d.b, `(SELECT count(*)=1 AND bool_and(entity_id='issuer' AND institution_id='client'
 AND subject_id='client' AND actor='alice' AND channel='CUSTOMER' AND auth_revision=1 AND event=$2)
 FROM trading_audit WHERE reference=$1)
 AND (SELECT array_agg(outcome ORDER BY id)=ARRAY['ADMITTED','REJECTED']::text[]
 FROM access_events WHERE entity_id='issuer' AND principal='alice' AND request_id=$1)`, r.RequestID, event)
		} else {
			quoted++
			expect(t, d.b, `NOT EXISTS(SELECT FROM trading_audit WHERE reference=$1)
 AND (SELECT array_agg(outcome ORDER BY id)=ARRAY['ADMITTED','OK']::text[]
 FROM access_events WHERE entity_id='issuer' AND principal='alice' AND request_id=$1)`, r.RequestID)
		}
		expect(t, d.b, `(SELECT count(*)=$1 FROM order_quotes)
 AND (SELECT count(*)=$1 FROM order_quotes q JOIN trading_audit a ON a.reference=q.quote_id AND a.event='QUOTE')
 AND (SELECT count(*)=$1::bigint+$2::bigint FROM trading_audit)
 AND NOT EXISTS(SELECT FROM order_receipts)`, quoted, refused)
	}
	check(nil, "", "")
	ctrl := s.Controls[src.Pair]
	expired := ctrl
	expired.Until = orderClock(t, d)
	s.Controls[src.Pair] = expired
	check(orders.ErrUnavailable, "NO_QUOTE", "REJECT_QUOTE_RISK_VALUATION")
	s.Controls[src.Pair] = ctrl
	check(nil, "", "")

	old := policy
	old.Valuation.UntilUS = orderClock(t, d).UnixMicro()
	apply(ctx, d.a, tradingRule(s, src.Pair, old, 1)).check(t, nil, false)
	check(orders.ErrLimit, "LIMIT_EXCEEDED", "REJECT_QUOTE_RISK_VALUATION")
	apply(ctx, d.a, tradingRule(s, src.Pair, policy, 2)).check(t, nil, false)
	check(nil, "", "")

	// A valid open product outside its approved calendar is a closure.
	key := catalog.Key{Entity: s.Entity, Institution: s.Institution, Pair: src.Pair}
	product := catalog.Product{Enabled: true, PrecisionSet: true, Spot: src.Pair, QuantityScale: 8, PriceScale: 2, AmountScale: 2,
		Settlement: catalog.Stable{Asset: "USDT", Approved: true, SettlementApproved: true, Source: "observed", HoldingLimit: "300000"},
		Hours:      catalog.Calendar{Sessions: []catalog.Window{{Start: 1, End: 2}}}}
	apply(ctx, d.a, instrumentWrite(key, product, 1, "operator")).check(t, nil, false)
	check(orders.ErrClosed, "MARKET_CLOSED", "REJECT_QUOTE_MARKET_CLOSED")
	product.Hours = catalog.Calendar{Always: true}
	apply(ctx, d.a, instrumentWrite(key, product, 2, "operator")).check(t, nil, false)
	check(nil, "", "")

	direction := grant("BTC")
	direction.Long = "0"
	apply(ctx, d.a, limitsFor("client", 1, direction)).check(t, nil, false)
	check(orders.ErrLimit, "LIMIT_EXCEEDED", "REJECT_QUOTE_DIRECTION_LIMIT")
	direction.Long = "0.04"
	apply(ctx, d.a, limitsFor("client", 2, direction)).check(t, nil, false)
	check(orders.ErrUnavailable, "NO_QUOTE", "REJECT_QUOTE_DIRECTION_LIMIT")
	apply(ctx, d.a, limitsFor("client", 3, grant("BTC"))).check(t, nil, false)
	check(nil, "", "")

	// A new generation before the first frame has no expired snapshot.
	open := func(rev int64, ttl time.Duration) {
		t.Helper()
		p := feedPolicy()
		p.TTL = ttl
		apply(ctx, d.a, configureMarket(src, p, rev)).check(t, nil, false)
		gen, err := trading.Trading.OpenFeed(ctx, src)
		requireOK(t, err)
		s.Live[src] = gen
	}
	open(1, 500*time.Millisecond)
	check(orders.ErrUnavailable, "NO_QUOTE", "REJECT_QUOTE_NO_ROUTE")
	publishOrderBook(t, d, src, s.Live[src], 1, "69990", [2]string{"70000", "1"})
	_, err := d.b.Exec(ctx, "SELECT pg_sleep(0.5)")
	requireOK(t, err)
	check(orders.ErrUnavailable, "NO_QUOTE", "REJECT_QUOTE_BOOK_STALE")
	open(2, time.Minute)
	publishOrderBook(t, d, src, s.Live[src], 1, "69990", [2]string{"70000", "1"})
	check(nil, "", "")
	in.Quote.Quantity = "0.21" // Beyond the ladder, inside the direction cap.
	check(orders.ErrUnavailable, "NO_QUOTE", "REJECT_NO_QUOTE")
	in.Quote.Quantity = "0.05"
	lost := &lostQuoteReply{Conn: d.a}
	trading.Trading = postgres.New(lost)
	check(postgres.ErrCommitUnknown, "", "")
	if lost.begins != 2 {
		t.Fatal("a lost COMMIT triggered another transaction")
	}
}

// Both legs already have open risk. Validate the requested pair before
// valuing either leg's remaining portfolio, independently of Go map order.
func checkQuoteValuations(t *testing.T, d *database, s orders.Scope, req orders.Request) {
	t.Helper()
	extendSchema(t, d, "00011_identity")
	buyer := consoleClient()
	buyer.Role = id.Customer
	user := consoleSubject(t, d, buyer, true)
	ticket := user.login(t)
	app := postgres.Desk{Trading: postgres.New(d.a), Snapshot: func(string) desk.Inputs {
		return desk.Inputs{Live: s.Live, Observations: s.Observations, Controls: s.Controls, BrokerLimits: s.BrokerLimits}
	}}
	for _, pair := range []string{"BTC/USDT", "EUR/USD"} {
		good := s.Controls[pair]
		stale := good
		stale.Until = orderClock(t, d)
		s.Controls[pair] = stale
		r := user.request
		r.RequestID = rand.Text()
		reply, err := app.Run(t.Context(), r, user.Rules, ticket, desk.Input{Task: desk.Quote, Target: buyer.Account, Quote: req})
		if !errors.Is(err, orders.ErrUnavailable) || desk.Rejection(err) != "NO_QUOTE" || reply.Quote.QuoteID != "" {
			t.Fatal("stale leg", pair, err)
		}
		expect(t, d.b, `(SELECT count(*)=1 AND bool_and(event='REJECT_QUOTE_RISK_VALUATION') FROM trading_audit WHERE reference=$1)
AND (SELECT count(*)=1 FROM order_receipts) AND (SELECT count(*)=1 FROM order_quotes)`, r.RequestID)
		s.Controls[pair] = good
	}
	orderQuote(t, d, s, req, nil)
}
