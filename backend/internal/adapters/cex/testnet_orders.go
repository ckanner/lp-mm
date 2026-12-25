package cex

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// No account is read when the question about their clock took longer.
const clockElapsed = time.Second

// Only the outgoing signature uses the bounded midpoint correction. Local
// leases, grant expiry, order deadlines and the signed window are unchanged.
// The true difference is at most half the elapsed time away.
func (t *testnetState) clock(ctx context.Context) (time.Duration, error) {
	start := t.now()
	var clock struct{ ServerTime int64 }
	if _, err := t.fetch(ctx, 0, http.MethodGet, "/api/v3/time", nil, &clock); err != nil {
		return 0, err
	}
	elapsed := t.now().Sub(start)
	offset := time.UnixMilli(clock.ServerTime).Sub(start.Add(elapsed / 2))
	if elapsed < 0 || elapsed > clockElapsed || offset.Abs() > signedWindow {
		return 0, venue.ErrUnavailable
	}
	return offset, nil
}

// Recovery reads verify account identity even when trading permissions,
// instruments, fees or available balances have changed.
func (t *testnetState) account(ctx context.Context) (trialAccount, error) {
	t.checked = time.Time{}
	start := t.now()
	var account trialAccount
	offset, err := t.clock(ctx)
	if err != nil {
		return account, err
	}
	t.signOffset = offset
	if err := t.request(ctx, http.MethodGet, "/api/v3/account", url.Values{}, &account); err != nil {
		return account, err
	}
	if account.UID != t.grant.UID {
		return account, venue.ErrConflict
	}
	t.checked = start
	return account, nil
}

var testnetMaxRate, _ = amount.ParsePositive("0.001", amount.MaxScale)

// Testnet's "None" setting still advertises both discount flags. Accept
// only an explicit null asset and a fully specified zero schedule. The
// order probe must independently confirm the same no-fee mode.
func testnetZeroRates(d trialDiscount, rates ...string) bool {
	if string(d.DiscountAsset) != "null" || d.EnabledForAccount == nil || !*d.EnabledForAccount ||
		d.EnabledForSymbol == nil || !*d.EnabledForSymbol {
		return false
	}
	for _, raw := range append(rates, d.Discount) {
		rate, err := amount.Parse(raw, amount.MaxScale)
		if err != nil || rate.Sign() != 0 {
			return false
		}
	}
	return true
}

func (f trialCommission) testnetFree() bool {
	for _, s := range []trialSchedule{f.StandardCommission, f.SpecialCommission, f.TaxCommission} {
		if !testnetZeroRates(f.Discount, s.Maker, s.Taker, s.Buyer, s.Seller) {
			return false
		}
	}
	return true
}

func (f trialCommission) testnetMatches(reply trialReply, side venue.Side) bool {
	if !f.testnetFree() {
		return f.matches(reply, side)
	}
	for _, r := range []trialRate{reply.StandardCommissionForOrder, reply.SpecialCommissionForOrder, reply.TaxCommissionForOrder} {
		if !testnetZeroRates(reply.Discount, r.Maker, r.Taker) {
			return false
		}
	}
	return true
}

func (t *testnetState) snapshot(ctx context.Context) error {
	t.observed = time.Time{}
	t.approved = venue.Order{}
	account, err := t.account(ctx)
	if err != nil {
		return err
	}
	q := url.Values{"symbol": {testnetSymbol}}
	var raw json.RawMessage
	if err = t.request(ctx, http.MethodGet, "/api/v3/exchangeInfo", q, &raw); err != nil {
		return err
	}
	rules, err := symbolRules(raw, "BTC/USDT", true)
	if err != nil {
		return err
	}
	// symbolRules already verified the JSON and the one-symbol shape.
	var info trialExchange
	if !decode(raw, &info, false) {
		return venue.ErrInvalid
	}
	account.Balances = slices.DeleteFunc(account.Balances, func(row struct{ Asset, Free, Locked string }) bool { return row.Asset != "BTC" && row.Asset != "USDT" })
	funds, _, ok := account.funds(PreflightInput{UID: t.grant.UID}, info.Symbols[0].PermissionSets)
	if !ok {
		return venue.ErrUnavailable
	}
	if funds[0].Asset != "BTC" {
		slices.Reverse(funds)
	}
	var fees trialCommission
	if err = t.request(ctx, http.MethodGet, "/api/v3/account/commission", q, &fees); err != nil {
		return err
	}
	_, buy, okBuy := fees.schedule(venue.Buy)
	_, sell, okSell := fees.schedule(venue.Sell)
	_, discountOff := fees.Discount.disabledRate()
	if fees.Symbol != testnetSymbol || !okBuy || !okSell || (!discountOff && !fees.testnetFree()) || buy.Max(sell).Cmp(testnetMaxRate) > 0 {
		return venue.ErrUnavailable
	}
	t.observed, t.fees, t.rate, t.rules, t.funds = t.checked, fees, buy.Max(sell), rules, [2]venue.Balance(funds)
	return nil
}

// Snapshot returns only BTC and USDT (in that order), and the taker rate this
// account pays on its more expensive side. The rules carry the grant's own cap
// on one order. Periodically refreshed inputs cannot authorize a send without
// an exact /order/test and a DB claim.
func (s *SpotTestnet) Snapshot(ctx context.Context) (spot.Rules, []venue.Balance, amount.Decimal, error) {
	t := s.state
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.snapshot(ctx); errors.Is(err, errCutShort) {
		return spot.Rules{}, nil, amount.Decimal{}, venue.ErrUnavailable
	} else if err != nil {
		return spot.Rules{}, nil, amount.Decimal{}, err
	}
	rules := t.rules
	if rules.MaxNotional.Sign() == 0 || t.limit.Cmp(rules.MaxNotional) < 0 {
		rules.MaxNotional = t.limit
	}
	return rules, slices.Clone(t.funds[:]), t.rate, nil
}

func testnetKey(k venue.Key) bool {
	return k.Venue == "alpha" && k.Account == "demo" && k.Pair == "BTC/USDT" && testnetIntent.MatchString(k.ClientID)
}

func testnetParams(o venue.Order) url.Values {
	return url.Values{"symbol": {testnetSymbol}, "newClientOrderId": {o.Key.ClientID}, "type": {"LIMIT"},
		"timeInForce": {"IOC"}, "newOrderRespType": {"RESULT"}, "quantity": {o.Quantity.String()}, "price": {o.Limit.String()}, "side": {string(o.Side)}}
}

func recent(start, now time.Time, ttl time.Duration) bool {
	return !start.IsZero() && !now.Before(start) && now.Sub(start) < ttl
}

func (t *testnetState) accepts(o venue.Order, at time.Time) bool {
	cost, err := o.Quantity.Mul(o.Limit)
	return testnetKey(o.Key) && recent(t.observed, at, time.Minute) && at.Before(t.grant.ExpiresAt) &&
		!t.attempted[o.Key.ClientID] && t.rules.Accepts(o) && err == nil && cost.Cmp(t.limit) <= 0 &&
		(o.Side == venue.Buy && cost.Cmp(t.funds[1].Available) <= 0 || o.Side == venue.Sell && o.Quantity.Cmp(t.funds[0].Available) <= 0)
}

// Validate cannot match an order, even with allowOrders=true. A successful
// response must also confirm the expected fee schedule for this side.
func (s *SpotTestnet) Validate(ctx context.Context, o venue.Order) error {
	t := s.state
	t.mu.Lock()
	defer t.mu.Unlock()
	t.approved = venue.Order{}
	start := t.now()
	if !t.accepts(o, start) {
		return venue.ErrInvalid
	}
	args := testnetParams(o)
	args.Set("computeCommissionRates", "true")
	var reply trialReply
	if err := t.request(ctx, http.MethodPost, orderPath+"/test", args, &reply); err != nil {
		return err
	}
	if !t.fees.testnetMatches(reply, o.Side) || !t.accepts(o, t.now()) {
		return venue.ErrConflict
	}
	t.approved, t.approvedAt = o, start
	return nil
}

// Consume the permission before the single network attempt, including on
// timeout. After restart the caller must use the persisted claim and Lookup.
func (s *SpotTestnet) SendOnce(ctx context.Context, o venue.Order) (venue.Evidence, error) {
	unknown := venue.Evidence{Order: o}
	t := s.state
	// A writer has already passed its final primary check. It must not
	// queue behind a read while the claim or stop epoch can change.
	if !t.mu.TryLock() {
		return unknown, venue.ErrUnavailable
	}
	defer t.mu.Unlock()
	at := t.now()
	if !s.OrdersEnabled() || !t.accepts(o, at) || t.approved != o || !recent(t.approvedAt, at, 10*time.Second) {
		return unknown, venue.ErrUnavailable
	}
	t.approved = venue.Order{}
	t.attempted[o.Key.ClientID] = true
	var raw orderReply
	if err := t.request(ctx, http.MethodPost, orderPath, testnetParams(o), &raw); err != nil {
		return unknown, err
	}
	e, err := raw.evidence(http.MethodPost, o.Key, testnetSymbol)
	if err != nil || e.Order != o {
		return unknown, venue.ErrConflict
	}
	return e, nil
}

func (t *testnetState) lookup(ctx context.Context, k venue.Key) (venue.Evidence, error) {
	unknown := venue.Evidence{Order: venue.Order{Key: k}}
	if !testnetKey(k) {
		return unknown, venue.ErrInvalid
	}
	if !recent(t.checked, t.now(), time.Minute) {
		if _, err := t.account(ctx); err != nil {
			return unknown, err
		}
	}
	var raw orderReply
	if err := t.request(ctx, http.MethodGet, orderPath, url.Values{"symbol": {testnetSymbol}, "origClientOrderId": {k.ClientID}}, &raw); err != nil {
		return unknown, err
	}
	return raw.evidence(http.MethodGet, k, testnetSymbol)
}

func (s *SpotTestnet) Lookup(ctx context.Context, k venue.Key) (venue.Evidence, error) {
	t := s.state
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lookup(ctx, k)
}

func (s *SpotTestnet) Fills(ctx context.Context, k venue.Key) ([]venue.Fill, error) {
	t := s.state
	t.mu.Lock()
	defer t.mu.Unlock()
	e, err := t.lookup(ctx, k)
	if err != nil {
		return nil, err
	}
	q := url.Values{"symbol": {testnetSymbol}, "orderId": {e.OrderID}, "limit": {"1000"}}
	var raw []tradeReply
	if err = t.request(ctx, http.MethodGet, "/api/v3/myTrades", q, &raw); err != nil {
		return nil, err
	}
	return reconcileTrades(e, testnetSymbol, raw)
}
