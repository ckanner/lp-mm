package cex

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Notice is an executionReport hint bound to the original order and
// subscription. I is a venue execution ID, not a contiguous stream sequence.
// Missing history must be recovered via order + myTrades before release.
type Notice struct {
	ExecutionID int64
	Summary     venue.Evidence
	Last        *venue.Fill
}

type fields map[string]json.RawMessage

func (f fields) text(key string) string {
	var out string
	_ = json.Unmarshal(f[key], &out)
	return out
}
func (f fields) number(key string) int64 {
	n, err := strconv.ParseInt(string(f[key]), 10, 64)
	if err != nil {
		return -2
	}
	return n
}

// Reports use distinct one-letter fields such as s/S and t/T. Decode exact
// names instead of case folding the fields of a Go struct.
func (c *Client) ExecutionReport(ctx context.Context, data []byte, subscription int64, order venue.Order) (Notice, error) {
	var envelope, evt fields
	if !c.owns(order.Key) || subscription < 0 || len(data) > 64<<10 || !utf8.Valid(data) || !c.inbound(ctx) ||
		json.Unmarshal(data, &envelope) != nil || envelope.number("subscriptionId") != subscription ||
		json.Unmarshal(envelope["event"], &evt) != nil {
		return Notice{}, venue.ErrInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if !distinct(decoder, false) || evt.text("e") != "executionReport" || evt.text("s") != c.symbol ||
		evt.text("S") != string(order.Side) || evt.text("o") != "LIMIT" || evt.text("f") != "IOC" ||
		evt.number("I") < 0 || evt.number("i") < 0 || evt.number("T") <= 0 || evt.number("E") < evt.number("T") {
		return Notice{}, venue.ErrConflict
	}
	id := evt.text("c")
	if evt.text("x") == "CANCELED" && evt.text("C") != "" {
		id = evt.text("C")
	}
	qty, e1 := amount.ParsePositive(evt.text("q"), amount.MaxScale)
	price, e2 := amount.ParsePositive(evt.text("p"), amount.MaxScale)
	total, e3 := amount.Parse(evt.text("z"), amount.MaxScale)
	if id != order.Key.ClientID || e1 != nil || e2 != nil || e3 != nil || qty != order.Quantity || price != order.Limit {
		return Notice{}, venue.ErrConflict
	}
	e := venue.Evidence{Order: order, OrderID: strconv.FormatInt(evt.number("i"), 10),
		At: time.UnixMilli(evt.number("T")).UTC(), Filled: total}
	switch evt.text("x") + "/" + evt.text("X") {
	case "NEW/NEW":
		e.State = venue.Accepted
	case "TRADE/FILLED":
		e.State = venue.Filled
	case "TRADE/PARTIALLY_FILLED":
		e.State = venue.Partial
	case "CANCELED/CANCELED", "EXPIRED/EXPIRED", "TRADE_PREVENTION/EXPIRED_IN_MATCH":
		e.State = venue.Canceled
	case "REJECTED/REJECTED":
		e.State = venue.Rejected
		e.Reason = evt.text("r")
	default:
		return Notice{}, venue.ErrUnknown
	}
	if !spot.ValidStatus(e) || e.State == venue.Rejected && e.Reason == "NONE" {
		return Notice{}, venue.ErrConflict
	}
	out := Notice{ExecutionID: evt.number("I"), Summary: e}
	q, e1 := amount.Parse(evt.text("l"), amount.MaxScale)
	p, e2 := amount.Parse(evt.text("L"), amount.MaxScale)
	fee, e3 := amount.Parse(evt.text("n"), amount.MaxScale)
	assetID := evt.text("N")
	if e1 != nil || e2 != nil || e3 != nil || len(evt["N"]) == 0 ||
		(string(evt["N"]) != "null" && !asset.MatchString(assetID)) || fee.Sign() > 0 && assetID == "" {
		return Notice{}, venue.ErrConflict
	}
	if evt.text("x") != "TRADE" {
		if evt.number("t") != -1 || q.Sign() != 0 || p.Sign() != 0 || fee.Sign() != 0 {
			return Notice{}, venue.ErrConflict
		}
		return out, nil
	}
	if evt.number("t") < 0 || q.Sign() <= 0 || p.Sign() <= 0 || q.Cmp(total) > 0 ||
		order.Side == venue.Buy && p.Cmp(order.Limit) > 0 || order.Side == venue.Sell && p.Cmp(order.Limit) < 0 {
		return Notice{}, venue.ErrConflict
	}
	out.Last = &venue.Fill{Key: order.Key, OrderID: e.OrderID, TradeID: strconv.FormatInt(evt.number("t"), 10),
		Quantity: q, Price: p, Fee: fee, FeeAsset: assetID, At: e.At}
	return out, nil
}
