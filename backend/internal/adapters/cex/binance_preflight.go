package cex

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"sync/atomic"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// PreflightInput is an offline BTC/USDT fixture, never an execution permit.
// Observed is the oldest source observation in this trial window.
// Grants and SpotOnly describe a separately verified synthetic key. An
// account's canTrade/canWithdraw flags do not establish the API key scope.
type PreflightInput struct {
	Entity, Trial, Account       string
	UID                          int64
	Grants                       []string
	SpotOnly                     bool
	Route                        hedge.Route
	Book                         venue.Book
	ExchangeInfo, ExecutionRules []byte
	Observed                     time.Time
	Price                        PriceBasis
	Usage                        TrialUsage
	LimitUSDT                    amount.Decimal
}

// With a confirmed null reference, the weighted price must use exactly the
// filter's avgPriceMins window. A zero-minute window uses the last trade.
type PriceBasis struct {
	Reference, Average, Last amount.Decimal
	NoReference              bool
	Minutes                  int
}

// Usage includes all open orders (including algos) and pending local holds.
// The remaining quotas are the most restrictive applicable windows.
type TrialUsage struct {
	Verified, Unresolved                                 bool
	SymbolOpen, AllOpen, RawLeft, WeightLeft, OrdersLeft int64
	OpenBuys, HeldBTC, HeldUSDT                          amount.Decimal
}

// TrialEstimate estimates a single full fill in each direction. Neither
// order/test response is evidence of an order, fill or available proceeds.
type TrialEstimate struct {
	MinBuy, MinSell, FundingBuy, BuyCost, BuyRate, SellRate amount.Decimal
	ReceivedBTC, DustBTC, ReceivedUSDT                      amount.Decimal
}

var unitTrial, _ = amount.ParsePositive("1", 0)

func trialAmount(v amount.Decimal) bool {
	_, err := amount.Parse(v.String(), amount.MaxScale)
	return err == nil
}

func (in PreflightInput) validAt(at time.Time) bool {
	r := in.Route
	return !r.Starts.IsZero() && !at.Before(r.Starts) && at.Before(r.Ends) &&
		!at.Before(r.ReadAfter) && !at.Before(r.SendAfter) && in.Observed.UnixMilli() > 0 &&
		!in.Observed.Before(r.Starts) && !at.Before(in.Observed) &&
		at.Sub(in.Observed) < r.MaxAge && !in.Book.At.Before(in.Observed) && !in.Book.At.After(at)
}

func (c *Client) currentTrial(in PreflightInput) bool {
	if c == nil || c.now == nil || c.transport == nil {
		return false
	}
	r, u, at := in.Route, in.Usage, c.now()
	return c.symbol == "BTCUSDT" && c.rules.Pair == "BTC/USDT" && loopback.MatchString(c.base) && !c.retired.Load() && at.UnixMilli() >= c.blockedUntil.Load() &&
		in.Account == c.account && r.Venue == localVenue && r.Account == c.account && in.UID > 0 && label.MatchString(in.Trial) &&
		in.SpotOnly && len(in.Grants) == 2 && slices.Contains(in.Grants, "USER_DATA") && slices.Contains(in.Grants, "TRADE") &&
		r.Valid(risk.Key{Entity: in.Entity, Instrument: c.rules.Pair}) && r.Rules == c.rules && r.FeeBasis == hedge.ReceiptFee &&
		r.Enabled && r.AuthoritativeHistory && in.validAt(at) &&
		in.Book.Pair == c.rules.Pair && in.Book.Session == uint64(r.Session) && spot.ValidBook(in.Book) &&
		u.Verified && !u.Unresolved && u.SymbolOpen >= 0 && u.AllOpen >= u.SymbolOpen && (u.AllOpen > 0 || u.OpenBuys.Sign() == 0) && u.RawLeft >= 5 && u.WeightLeft >= 120 && u.OrdersLeft >= 2 &&
		trialAmount(u.OpenBuys) && trialAmount(u.HeldBTC) && trialAmount(u.HeldUSDT) &&
		in.LimitUSDT.Sign() > 0 && trialAmount(in.LimitUSDT)
}

type trialAccount struct {
	UID                        int64
	AccountType                string
	CanTrade                   bool
	RequireSelfTradePrevention *bool
	Permissions                []string
	Balances                   []struct{ Asset, Free, Locked string }
}

func (a trialAccount) funds(in PreflightInput, required [][]string) ([]venue.Balance, amount.Decimal, bool) {
	if a.UID != in.UID || !a.CanTrade || a.AccountType != "SPOT" || !slices.Contains(a.Permissions, "SPOT") ||
		a.RequireSelfTradePrevention == nil || *a.RequireSelfTradePrevention || len(required) == 0 {
		return nil, amount.Decimal{}, false
	}
	for _, group := range required {
		if !slices.ContainsFunc(group, func(permission string) bool {
			return permission != "" && slices.Contains(a.Permissions, permission)
		}) {
			return nil, amount.Decimal{}, false
		}
	}
	held := map[string]amount.Decimal{"BTC": in.Usage.HeldBTC, "USDT": in.Usage.HeldUSDT}
	seen := map[string]bool{}
	var out []venue.Balance
	position := in.Usage.OpenBuys
	for _, entry := range a.Balances {
		free, e1 := amount.Parse(entry.Free, amount.MaxScale)
		locked, e2 := amount.Parse(entry.Locked, amount.MaxScale)
		if !asset.MatchString(entry.Asset) || seen[entry.Asset] || e1 != nil || e2 != nil || free.Cmp(held[entry.Asset]) < 0 {
			return nil, amount.Decimal{}, false
		}
		seen[entry.Asset] = true
		if entry.Asset == "BTC" {
			position, _ = position.Add(free)
			position, _ = position.Add(locked)
		}
		free, _ = free.Sub(held[entry.Asset])
		out = append(out, venue.Balance{Asset: entry.Asset, Available: free, Frozen: locked})
	}
	return out, position, seen["BTC"] && seen["USDT"]
}

// TrialOwner comes from a separate synthetic fixture, not the response being checked.
type TrialOwner struct {
	Entity, Trial string
	UID           int64
}

// Rehearsal can consume one synthetic quota snapshot, even when copied. Only
// the test endpoint is exposed. A new instance requires a new budget review
// by the caller. Only Window.Rehearsal claims shared fixture quota. Neither
// constructor reserves external quota.
type Rehearsal struct {
	client *Client
	owner  TrialOwner
	used   *atomic.Bool
}

func NewRehearsal(origin, batch, alias string, rules spot.Rules, now func() time.Time, owner TrialOwner) (*Rehearsal, error) {
	if owner.UID <= 0 || !label.MatchString(owner.Trial) || !(risk.Key{Entity: owner.Entity, Instrument: rules.Pair}).Valid() {
		return nil, venue.ErrInvalid
	}
	c, err := NewLoopback(origin, batch, alias, rules, now)
	if err != nil {
		return nil, err
	}
	return &Rehearsal{client: c, owner: owner, used: new(atomic.Bool)}, nil
}

// Run reads only synthetic account data and sends two
// non-matching LIMIT IOC validations through the loopback-only client.
// Never fall back to order creation, including after an empty test reply.
func (p *Rehearsal) Run(ctx context.Context, in PreflightInput) (TrialEstimate, error) {
	var none TrialEstimate
	if p == nil || p.used == nil || p.owner != (TrialOwner{Entity: in.Entity, Trial: in.Trial, UID: in.UID}) || !p.used.CompareAndSwap(false, true) {
		return none, venue.ErrUnavailable
	}
	c := p.client
	var info trialExchange
	if !c.currentTrial(in) || !info.read(in) {
		return none, venue.ErrUnavailable
	}
	r, err := c.claim(ctx, spot.WindowUse{Kind: "TRIAL", Reference: p.owner.Trial})
	if err != nil {
		return none, err
	}
	estimate, err := r.runTrial(ctx, in, info)
	if e := r.finish(ctx, err); e != nil {
		return none, e
	}
	if c.window != nil && !c.currentTrial(in) {
		return none, venue.ErrUnavailable
	}
	return estimate, nil
}

func (r *windowCall) runTrial(ctx context.Context, in PreflightInput, info trialExchange) (TrialEstimate, error) {
	var none TrialEstimate
	c := r.client
	s := info.Symbols[0]
	var account trialAccount
	if err := r.requestDuring(ctx, http.MethodGet, "/api/v3/account", url.Values{}, &account, in.validAt); err != nil {
		return none, err
	}
	balances, position, ok := account.funds(in, s.PermissionSets)
	if !ok || !c.currentTrial(in) {
		return none, venue.ErrUnavailable
	}
	var filters trialLimits
	if err := r.requestDuring(ctx, http.MethodGet, "/api/v3/myFilters", url.Values{"symbol": {c.symbol}}, &filters, in.validAt); err != nil {
		return none, err
	}
	// If the latest fixture includes a fresh quota snapshot, only one
	// commission read and two test validations (20 each) remain.
	if !c.currentTrial(in) || !filters.remainingQuota() {
		return none, venue.ErrUnavailable
	}
	var fees trialCommission
	if err := r.requestDuring(ctx, http.MethodGet, "/api/v3/account/commission", url.Values{"symbol": {c.symbol}}, &fees, in.validAt); err != nil {
		return none, err
	}
	estimate, ok := fees.estimate(in, s)
	if !ok || !info.allows(in, filters, position, estimate) {
		return none, venue.ErrUnavailable
	}
	buy := venue.Order{Key: c.Key(in.Trial + "-B"), Side: venue.Buy, Limit: in.Book.Asks[0].Price, Quantity: estimate.FundingBuy}
	sell := venue.Order{Key: c.Key(in.Trial + "-S"), Side: venue.Sell, Limit: in.Book.Bids[0].Price, Quantity: estimate.MinSell}
	route := in.Route.Route
	route.Now = c.now
	for _, o := range []venue.Order{buy, sell} {
		if err := route.Preflight(o, in.Book, balances, spot.FeeReserve{}); err != nil {
			return none, err
		}
	}
	for _, o := range []venue.Order{buy, sell} {
		if !c.currentTrial(in) {
			return none, venue.ErrUnavailable
		}
		args := url.Values{"symbol": {c.symbol}, "side": {string(o.Side)}, "type": {"LIMIT"}, "timeInForce": {"IOC"},
			"newClientOrderId": {o.Key.ClientID}, "price": {o.Limit.String()}, "quantity": {o.Quantity.String()}, "computeCommissionRates": {"true"}}
		var raw json.RawMessage
		var reply trialReply
		if err := r.requestDuring(ctx, http.MethodPost, "/api/v3/order/test", args, &raw, in.validAt); err != nil {
			return none, err
		}
		if !c.currentTrial(in) || !decode(raw, &reply, true) || !fees.matches(reply, o.Side) {
			return none, venue.ErrConflict
		}
	}
	return estimate, nil
}
