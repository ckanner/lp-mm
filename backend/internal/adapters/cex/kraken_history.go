package cex

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

var krakenOrder = regexp.MustCompile(`^O[A-Z0-9]{5}-[A-Z0-9]{5}-[A-Z0-9]{6}$`)
var krakenTrade = regexp.MustCompile(`^T[A-Z0-9]{5}-[A-Z0-9]{5}-[A-Z0-9]{6}$`)

// OpenOrders and ClosedOrders both accept cl_ord_id. QueryOrders requires
// a known txid, which is exactly what can be lost during a disconnect.
type krakenHistory struct {
	ClientID                       string `json:"cl_ord_id"`
	Status, Vol, Cost, Fee, Oflags string
	Executed                       string `json:"vol_exec"`
	Opentm, Closetm                json.Number
	Trades                         []string
	Descr                          struct{ Pair, Type, Ordertype, Price, Leverage string }
}
type krakenPage struct {
	Open, Closed map[string]krakenHistory
	Cursor       struct{ Next string }
}

func krakenTime(raw json.Number) time.Time {
	d, err := amount.ParsePositive(raw.String(), 6)
	if err != nil {
		return time.Time{}
	}
	text, _ := d.Fixed(6)
	micros, err := strconv.ParseInt(strings.Replace(text, ".", "", 1), 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.UnixMicro(micros).UTC()
}
func (k *Kraken) history(ctx context.Context, key venue.Key) (venue.Evidence, krakenHistory, error) {
	unknown := venue.Evidence{Order: venue.Order{Key: key}}
	var none krakenHistory
	o, err := k.original(ctx, key)
	if err != nil {
		return unknown, none, err
	}
	wireID := k.wireID(key.ClientID)
	fields := func() url.Values {
		return url.Values{"cl_ord_id": {wireID}, "trades": {"true"}, "with_cursor": {"true"}, "consolidate_taker": {"false"}}
	}
	var live, done krakenPage
	if err = k.read(ctx, "OpenOrders", fields(), &live); err != nil {
		return unknown, none, err
	}
	if err = k.read(ctx, "ClosedOrders", fields(), &done); err != nil {
		return unknown, none, err
	}
	// A reused client ID, a partial page, or a transition racing the two
	// reads does not uniquely identify an order. Retry the lookup only.
	if live.Open == nil || done.Closed == nil || live.Closed != nil || done.Open != nil || live.Cursor.Next != "" || done.Cursor.Next != "" || len(live.Open)+len(done.Closed) != 1 {
		return unknown, none, venue.ErrUnknown
	}
	var id string
	var h krakenHistory
	match := live.Open
	if len(done.Closed) == 1 {
		match = done.Closed
	}
	for id, h = range match {
		break
	}
	q, e1 := amount.ParsePositive(h.Vol, amount.MaxScale)
	filled, e2 := amount.Parse(h.Executed, amount.MaxScale)
	price, e3 := amount.ParsePositive(h.Descr.Price, amount.MaxScale)
	if !krakenOrder.MatchString(id) || h.ClientID != wireID || h.Descr.Pair != k.symbol || h.Descr.Type != strings.ToLower(string(o.Side)) ||
		h.Descr.Ordertype != "limit" || h.Descr.Leverage != "none" || h.Oflags != "fciq" || e1 != nil || e2 != nil || e3 != nil || q != o.Quantity || price != o.Limit || h.Trades == nil {
		return unknown, none, venue.ErrConflict
	}
	e := venue.Evidence{Order: o, OrderID: id, At: krakenTime(h.Opentm), Filled: filled}
	if e.At.IsZero() {
		return unknown, none, venue.ErrUnknown
	}
	if len(done.Closed) == 1 {
		closeAt := krakenTime(h.Closetm)
		if closeAt.Before(e.At) {
			return unknown, none, venue.ErrConflict
		}
		e.At = closeAt
		switch h.Status {
		case "closed":
			e.State = venue.Filled
		case "canceled", "expired":
			e.State = venue.Canceled
		}
	} else if h.Status == "open" {
		e.State = venue.Accepted
		if filled.Sign() > 0 {
			e.State = venue.Partial
		}
	}
	if !spot.ValidStatus(e) || e.At.After(k.now()) || len(h.Trades) > 1000 {
		return unknown, none, venue.ErrUnknown
	}
	return e, h, nil
}
func (k *Kraken) Lookup(ctx context.Context, key venue.Key) (venue.Evidence, error) {
	e, _, err := k.history(ctx, key)
	return e, err
}

type krakenFill struct {
	Ordertxid, Pair, Type, Ordertype, Price, Vol, Fee, Cost, Margin string
	Time                                                            json.Number
}

func (k *Kraken) fill(e venue.Evidence, id string, x krakenFill) (venue.Fill, error) {
	p, e1 := amount.ParsePositive(x.Price, amount.MaxScale)
	q, e2 := amount.ParsePositive(x.Vol, amount.MaxScale)
	fee, e3 := amount.Parse(x.Fee, amount.MaxScale)
	cost, e4 := amount.ParsePositive(x.Cost, amount.MaxScale)
	margin, e5 := amount.Parse(x.Margin, amount.MaxScale)
	value, _ := p.Mul(q)
	at := krakenTime(x.Time)
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil || e5 != nil || cost != value || margin.Sign() != 0 || at.IsZero() || at.After(k.now()) ||
		x.Ordertxid != e.OrderID || x.Pair != k.symbol || x.Type != strings.ToLower(string(e.Order.Side)) || x.Ordertype != "limit" ||
		fee.Sign() != 0 && k.cfg.FeeAsset != k.quote {
		return venue.Fill{}, venue.ErrConflict
	}
	return venue.Fill{Key: e.Order.Key, OrderID: e.OrderID, TradeID: id, Quantity: q, Price: p, Fee: fee, FeeAsset: k.quote, At: at}, nil
}
func (k *Kraken) Fills(ctx context.Context, key venue.Key) ([]venue.Fill, error) {
	e, h, err := k.history(ctx, key)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	for _, id := range h.Trades {
		if !krakenTrade.MatchString(id) || seen[id] {
			return nil, venue.ErrConflict
		}
		seen[id] = true
	}
	out := make([]venue.Fill, 0, len(h.Trades))
	var total, fees amount.Decimal
	for i := 0; i < len(h.Trades); i += 20 {
		batch := h.Trades[i:min(i+20, len(h.Trades))]
		var trades map[string]krakenFill
		if err = k.read(ctx, "QueryTrades", url.Values{"txid": {strings.Join(batch, ",")}, "trades": {"false"}}, &trades); err != nil {
			return nil, err
		}
		if len(trades) != len(batch) {
			return nil, venue.ErrUnknown
		}
		for _, id := range batch {
			f, err := k.fill(e, id, trades[id])
			if err != nil {
				return nil, err
			}
			if f.At.Before(krakenTime(h.Opentm)) || e.State.Terminal() && f.At.After(e.At) {
				return nil, venue.ErrConflict
			}
			value, _ := f.Price.Mul(f.Quantity)
			total, _ = total.Add(value)
			fees, _ = fees.Add(f.Fee)
			out = append(out, f)
		}
	}
	cash, e1 := amount.Parse(h.Cost, amount.MaxScale)
	commission, e2 := amount.Parse(h.Fee, amount.MaxScale)
	if e1 != nil || e2 != nil || cash != total || commission != fees {
		return nil, venue.ErrConflict
	}
	return spot.Reconcile(e.Order, e, out)
}
