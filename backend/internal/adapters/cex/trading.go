package cex

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Numbers sent as strings remain exact. A missing numeric identifier is
// different from a legitimate zero-valued exchange identifier.
type orderReply struct {
	Symbol, ClientOrderID, OrigClientOrderID, Status, Type, TimeInForce, OrigQty, ExecutedQty, Price string
	Side                                                                                             venue.Side
	OrderID                                                                                          *int64
	TransactTime, UpdateTime                                                                         int64
}

func (c *Client) SendOnce(ctx context.Context, o venue.Order) (venue.Evidence, error) {
	return c.send(ctx, o, nil)
}

// Keep the transport callback local. The primary checks the approval
// without obtaining the ability to release a live writer.
type checkedWrite struct {
	hedge.WriteApproval
	endWrite func()
}

func (c *Client) SendChecked(ctx context.Context, a hedge.WriteApproval, endWrite func()) (venue.Evidence, error) {
	if endWrite == nil {
		return venue.Evidence{Order: a.Permit.Order}, venue.ErrInvalid
	}
	return c.send(ctx, a.Permit.Order, &checkedWrite{a, endWrite})
}

func (c *Client) send(ctx context.Context, o venue.Order, approval *checkedWrite) (venue.Evidence, error) {
	unknown := venue.Evidence{Order: o}
	// Managed sending must arrive through a gate that can repeat the
	// primary stop check after quota contention. Isolated replays do not wait.
	if w := c.window; w != nil && (approval == nil || approval.Permit.Entity != w.Scope.Entity || approval.Control.Entity != w.Scope.Entity) {
		return unknown, venue.ErrUnavailable
	}
	if !c.owns(o.Key) || !c.rules.Accepts(o) {
		return unknown, venue.ErrInvalid
	}
	q := url.Values{"symbol": {c.symbol}, "newClientOrderId": {o.Key.ClientID}, "type": {"LIMIT"},
		"timeInForce": {"IOC"}, "newOrderRespType": {"RESULT"}, "quantity": {o.Quantity.String()},
		"price": {o.Limit.String()}, "side": {string(o.Side)}}
	e, err := c.order(ctx, http.MethodPost, o.Key, q, approval)
	if err != nil {
		return unknown, err
	}
	if e.Order != o {
		return unknown, venue.ErrConflict
	}
	return e, nil
}

func (c *Client) Lookup(ctx context.Context, key venue.Key) (venue.Evidence, error) {
	return c.order(ctx, http.MethodGet, key, url.Values{"symbol": {c.symbol}, "origClientOrderId": {key.ClientID}}, nil)
}

func (c *Client) Cancel(ctx context.Context, key venue.Key) (venue.Evidence, error) {
	return c.order(ctx, http.MethodDelete, key, url.Values{"symbol": {c.symbol}, "origClientOrderId": {key.ClientID}}, nil)
}

func (c *Client) order(ctx context.Context, method string, key venue.Key, q url.Values, approval *checkedWrite) (venue.Evidence, error) {
	unknown := venue.Evidence{Order: venue.Order{Key: key}}
	if !c.owns(key) {
		return unknown, venue.ErrInvalid
	}
	var raw orderReply
	if err := c.requestChecked(ctx, method, orderPath, q, &raw, approval); err != nil {
		return unknown, err
	}
	return raw.evidence(method, key, c.symbol)
}

func (raw orderReply) evidence(method string, key venue.Key, symbol string) (venue.Evidence, error) {
	unknown := venue.Evidence{Order: venue.Order{Key: key}}
	id, at := raw.ClientOrderID, raw.TransactTime
	if method == http.MethodDelete {
		id = raw.OrigClientOrderID
	}
	if method == http.MethodGet {
		at = raw.UpdateTime
	}
	price, err1 := amount.ParsePositive(raw.Price, amount.MaxScale)
	qty, err2 := amount.ParsePositive(raw.OrigQty, amount.MaxScale)
	filled, err3 := amount.Parse(raw.ExecutedQty, amount.MaxScale)
	if err1 != nil || err2 != nil || err3 != nil || id != key.ClientID || raw.OrderID == nil || *raw.OrderID < 0 ||
		raw.Symbol != symbol || raw.Type != "LIMIT" || raw.TimeInForce != "IOC" || at <= 0 {
		return unknown, venue.ErrConflict
	}
	e := venue.Evidence{Order: venue.Order{Key: key, Side: raw.Side, Limit: price, Quantity: qty},
		OrderID: strconv.FormatInt(*raw.OrderID, 10), State: orderState(raw.Status), Filled: filled, At: time.UnixMilli(at).UTC()}
	if e.State == venue.Rejected {
		e.Reason = raw.Status
	}
	if !spot.ValidStatus(e) {
		return unknown, venue.ErrUnknown
	}
	return e, nil
}

// A state between two others, like PENDING_CANCEL, says nothing yet.
func orderState(status string) venue.State {
	switch status {
	case "NEW":
		return venue.Accepted
	case "PARTIALLY_FILLED":
		return venue.Partial
	case "FILLED":
		return venue.Filled
	case "CANCELED", "EXPIRED", "EXPIRED_IN_MATCH":
		return venue.Canceled
	case "REJECTED":
		return venue.Rejected
	}
	return venue.Unknown
}

type tradeReply struct {
	ID, OrderID                                     *int64
	Symbol, Price, Qty, Commission, CommissionAsset string
	Time                                            int64
	IsBuyer                                         *bool
}

func (c *Client) Fills(ctx context.Context, key venue.Key) ([]venue.Fill, error) {
	e, err := c.Lookup(ctx, key)
	if err != nil {
		return nil, err
	}
	// The client ID is not an exchange order ID. Resolve it from the primary
	// order record on each recovery, including after a process restart.
	q := url.Values{"symbol": {c.symbol}, "orderId": {e.OrderID}, "limit": {"1000"}}
	var raw []tradeReply
	if err := c.request(ctx, http.MethodGet, "/api/v3/myTrades", q, &raw); err != nil {
		return nil, err
	}
	return reconcileTrades(e, c.symbol, raw)
}

func reconcileTrades(e venue.Evidence, symbol string, raw []tradeReply) ([]venue.Fill, error) {
	key := e.Order.Key
	// A full page is inconclusive. This bounded fixture cannot certify a
	// longer history, so it must not offer a release on truncated data.
	if raw == nil || len(raw) >= 1000 {
		return nil, venue.ErrUnknown
	}
	fills := make([]venue.Fill, 0, len(raw))
	for _, f := range raw {
		price, err1 := amount.ParsePositive(f.Price, amount.MaxScale)
		qty, err2 := amount.ParsePositive(f.Qty, amount.MaxScale)
		fee, err3 := amount.Parse(f.Commission, amount.MaxScale)
		if err1 != nil || err2 != nil || err3 != nil || f.Time <= 0 || f.Symbol != symbol ||
			f.OrderID == nil || strconv.FormatInt(*f.OrderID, 10) != e.OrderID || f.ID == nil || *f.ID < 0 ||
			f.IsBuyer == nil || *f.IsBuyer != (e.Order.Side == venue.Buy) || !asset.MatchString(f.CommissionAsset) {
			return nil, venue.ErrConflict
		}
		fills = append(fills, venue.Fill{Key: key, OrderID: e.OrderID, TradeID: strconv.FormatInt(*f.ID, 10),
			Price: price, Quantity: qty, Fee: fee, FeeAsset: f.CommissionAsset, At: time.UnixMilli(f.Time).UTC()})
	}
	return spot.Reconcile(e.Order, e, fills)
}

func (c *Client) Balances(ctx context.Context) ([]venue.Balance, error) {
	var raw struct {
		Balances []struct{ Asset, Free, Locked string }
	}
	if err := c.request(ctx, http.MethodGet, "/api/v3/account", url.Values{}, &raw); err != nil {
		return nil, err
	}
	if len(raw.Balances) == 0 {
		return nil, venue.ErrUnknown
	}
	seen := map[string]bool{}
	out := make([]venue.Balance, 0, len(raw.Balances))
	for _, b := range raw.Balances {
		free, err1 := amount.Parse(b.Free, amount.MaxScale)
		locked, err2 := amount.Parse(b.Locked, amount.MaxScale)
		if err1 != nil || err2 != nil || !asset.MatchString(b.Asset) || seen[b.Asset] {
			return nil, venue.ErrConflict
		}
		seen[b.Asset] = true
		out = append(out, venue.Balance{Asset: b.Asset, Available: free, Frozen: locked})
	}
	return out, nil
}
