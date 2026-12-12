package cex

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const (
	bitstampVenue = "bitstamp-fixture"
	formType      = "application/x-www-form-urlencoded"
	jsonType      = "application/json"
)

// Bitstamp implements the isolated v2 IOC profile. The authenticated
// status response has dynamic currency keys and no original limit/size.
// Local records supply those fields only after exact client-ID matching.
type Bitstamp struct {
	*counterparty
	symbol string
}

func NewBitstampLoopback(cfg ReplayAccount) (*Bitstamp, error) {
	shared, err := replayAccount(cfg, bitstampVenue)
	if err != nil {
		return nil, err
	}
	return &Bitstamp{shared, strings.ToLower(shared.base + shared.quote)}, nil
}
func (b *Bitstamp) Depth(ctx context.Context, pair string) (venue.Book, error) {
	if !b.cfg.Enabled || pair != b.cfg.Rules.Pair {
		return venue.Book{}, venue.ErrUnavailable
	}
	r, err := b.request(ctx, "/api/v2/order_book/"+b.symbol+"/", "", nil)
	if err != nil {
		return venue.Book{}, err
	}
	var raw struct {
		Microtimestamp string
		Bids, Asks     [][]string
	}
	if r.status != 200 || !decode(r.body, &raw, false) {
		return venue.Book{}, venue.ErrUnknown
	}
	micros, err := strconv.ParseInt(raw.Microtimestamp, 10, 64)
	if err != nil || micros <= 0 {
		return venue.Book{}, venue.ErrUnknown
	}
	return b.snapshot(pair, uint64(micros), time.UnixMicro(micros).UTC(), raw.Bids, raw.Asks)
}

func bitstampMAC(secret []byte, data string) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(data))
	return m.Sum(nil)
}

func (b *Bitstamp) private(ctx context.Context, path, content, body string) (response, string, error) {
	var n [16]byte
	_, _ = rand.Read(n[:])
	n[6], n[8] = n[6]&0x0f|0x40, n[8]&0x3f|0x80
	nonce := fmt.Sprintf("%x-%x-%x-%x-%x", n[:4], n[4:6], n[6:8], n[8:10], n[10:])
	ts := strconv.FormatInt(b.now().UnixMilli(), 10)
	key := "BITSTAMP " + b.account
	secret := []byte("bitstamp-loopback/" + b.account)
	prefix := key + "POST" + strings.TrimPrefix(b.cfg.Origin, "http://") + path + content + nonce + ts + "v2"
	signature := hex.EncodeToString(bitstampMAC(secret, prefix+body))
	headers := http.Header{}
	headers.Set("X-Auth", key)
	headers.Set("X-Auth-Signature", signature)
	headers.Set("X-Auth-Nonce", nonce)
	headers.Set("X-Auth-Timestamp", ts)
	headers.Set("X-Auth-Version", "v2")
	if body != "" {
		headers.Set("Content-Type", content)
	}
	r, err := b.request(ctx, path, body, headers)
	if err != nil {
		return response{}, "", err
	}
	mac, err := hex.DecodeString(r.headers.Get("X-Server-Auth-Signature"))
	typ := r.headers.Get("Content-Type")
	if err != nil || typ == "" || !hmac.Equal(mac, bitstampMAC(secret, nonce+ts+typ+string(r.body))) {
		return response{}, "", venue.ErrUnknown
	}
	return r, nonce, nil
}
func (b *Bitstamp) Balances(ctx context.Context) ([]venue.Balance, error) {
	r, _, err := b.private(ctx, "/api/v2/account_balances/", "", "")
	if err != nil {
		return nil, err
	}
	var raw []struct{ Currency, Total, Available, Reserved string }
	if r.status != 200 || !decode(r.body, &raw, false) || len(raw) == 0 {
		return nil, venue.ErrUnknown
	}
	out := make([]venue.Balance, 0, len(raw))
	seen := make(map[string]bool)
	for _, x := range raw {
		code := strings.ToUpper(x.Currency)
		total, e1 := amount.Parse(x.Total, amount.MaxScale)
		free, e2 := amount.Parse(x.Available, amount.MaxScale)
		held, e3 := amount.Parse(x.Reserved, amount.MaxScale)
		sum, _ := free.Add(held)
		if e1 != nil || e2 != nil || e3 != nil || sum != total || seen[code] || !asset.MatchString(code) {
			return nil, venue.ErrConflict
		}
		seen[code] = true
		out = append(out, venue.Balance{Asset: code, Available: free, Frozen: held})
	}
	return out, nil
}

func stampSide(s venue.Side) string {
	if s == venue.Buy {
		return "0"
	}
	return "1"
}
func stampTime(raw string) time.Time {
	t, _ := time.Parse("2006-01-02 15:04:05", raw)
	if t.UnixMicro() <= 0 || t.Nanosecond()%1000 != 0 {
		return time.Time{}
	}
	return t
}

type stampOrder struct {
	ID                                                     json.Number
	ClientID                                               string `json:"client_order_id"`
	Market, Type, Subtype, Datetime, Amount, Price, Status string
	Remaining                                              string                       `json:"amount_remaining"`
	Trades                                                 []map[string]json.RawMessage `json:"transactions"`
	Code                                                   string                       `json:"response_code"`
}

func (a stampOrder) matches(o venue.Order) bool {
	id, err := a.ID.Int64()
	return err == nil && id > 0 && a.Code == "" && a.ClientID == o.Key.ClientID && a.Market == o.Key.Pair &&
		a.Type == stampSide(o.Side) && a.Subtype == "LIMIT" && !stampTime(a.Datetime).IsZero()
}

func (b *Bitstamp) SendOnce(ctx context.Context, o venue.Order) (venue.Evidence, error) {
	unknown := venue.Evidence{Order: o}
	if !b.approved(o) {
		return unknown, venue.ErrInvalid
	}
	fields := url.Values{"price": {o.Limit.String()}, "amount": {o.Quantity.String()}, "client_order_id": {o.Key.ClientID}, "ioc_order": {"true"}}
	path := "/api/v2/" + strings.ToLower(string(o.Side)) + "/" + b.symbol + "/"
	r, nonce, err := b.private(ctx, path, formType, fields.Encode())
	if err != nil {
		return unknown, err
	}
	var raw stampOrder
	if !decode(r.body, &raw, false) {
		return unknown, venue.ErrUnknown
	}
	if r.status == http.StatusBadRequest {
		// A contradictory execution field, even with an authenticated
		// response code, cannot certify a zero-fill refusal.
		var refusal struct {
			Status      string
			Code        string `json:"response_code"`
			Explanation string `json:"response_explanation"`
		}
		if !decode(r.body, &refusal, true) || refusal.Status != "error" {
			return unknown, venue.ErrUnknown
		}
		switch refusal.Code {
		case "400.009":
			return b.refusal(o, "INSUFFICIENT_FUNDS", nonce, r), nil
		case "400.020":
			return b.refusal(o, "MIN_NOTIONAL", nonce, r), nil
		case "400.002":
			b.ban(r.headers.Get("Retry-After"))
		}
	}
	q, e1 := amount.ParsePositive(raw.Amount, amount.MaxScale)
	p, e2 := amount.ParsePositive(raw.Price, amount.MaxScale)
	if r.status != 200 || !raw.matches(o) || e1 != nil || e2 != nil || q != o.Quantity || p != o.Limit || raw.Status != "" && raw.Status != "Open" {
		return unknown, venue.ErrUnknown
	}
	// A successful acknowledgement never claims a fill.
	return venue.Evidence{Order: o, OrderID: raw.ID.String(), At: stampTime(raw.Datetime), State: venue.Accepted}, nil
}

func (b *Bitstamp) status(ctx context.Context, k venue.Key) (venue.Evidence, []venue.Fill, error) {
	unknown := venue.Evidence{Order: venue.Order{Key: k}}
	o, err := b.original(ctx, k)
	if err != nil {
		return unknown, nil, err
	}
	body, _ := json.Marshal(map[string]string{"client_order_id": k.ClientID})
	r, _, err := b.private(ctx, "/api/v2/order_status/", jsonType, string(body))
	if err != nil {
		return unknown, nil, err
	}
	var raw stampOrder
	if r.status != 200 || !decode(r.body, &raw, false) || !raw.matches(o) || raw.Trades == nil {
		return unknown, nil, venue.ErrUnknown
	}
	remaining, err := amount.Parse(raw.Remaining, amount.MaxScale)
	if err != nil || remaining.Cmp(o.Quantity) > 0 {
		return unknown, nil, venue.ErrConflict
	}
	filled, _ := o.Quantity.Sub(remaining)
	e := venue.Evidence{Order: o, OrderID: raw.ID.String(), Filled: filled, At: stampTime(raw.Datetime)}
	switch raw.Status {
	case "Open":
		e.State = venue.Accepted
		if filled.Sign() > 0 {
			e.State = venue.Partial
		}
	case "Finished":
		e.State = venue.Filled
	case "Canceled":
		e.State = venue.Canceled
	default:
		return unknown, nil, venue.ErrUnknown
	}
	fills := make([]venue.Fill, 0, len(raw.Trades))
	for _, row := range raw.Trades {
		f, err := b.fill(o, e.OrderID, row)
		if err != nil {
			return unknown, nil, err
		}
		if f.At.After(e.At) {
			e.At = f.At
		}
		fills = append(fills, f)
	}
	verified, err := spot.Reconcile(o, e, fills)
	if err != nil {
		return unknown, nil, err
	}
	return e, verified, nil
}
func (b *Bitstamp) fill(o venue.Order, id string, row map[string]json.RawMessage) (venue.Fill, error) {
	var trade, side json.Number
	var price, qty, cash, fee, date string
	if json.Unmarshal(row["tid"], &trade) != nil || json.Unmarshal(row["type"], &side) != nil ||
		json.Unmarshal(row["price"], &price) != nil || json.Unmarshal(row["fee"], &fee) != nil || json.Unmarshal(row["datetime"], &date) != nil ||
		json.Unmarshal(row[strings.ToLower(b.base)], &qty) != nil || json.Unmarshal(row[strings.ToLower(b.quote)], &cash) != nil {
		return venue.Fill{}, venue.ErrUnknown
	}
	tid, e1 := trade.Int64()
	q, e2 := amount.ParsePositive(qty, amount.MaxScale)
	p, e3 := amount.ParsePositive(price, amount.MaxScale)
	value, e4 := amount.ParsePositive(cash, amount.MaxScale)
	charge, e5 := amount.Parse(fee, amount.MaxScale)
	actual, _ := q.Mul(p)
	if e1 != nil || tid <= 0 || e2 != nil || e3 != nil || e4 != nil || e5 != nil || value != actual || side.String() != stampSide(o.Side) {
		return venue.Fill{}, venue.ErrConflict
	}
	// The status response has no fee currency. A nonzero fee requires
	// an explicit approved quote-currency profile from the account.
	if charge.Sign() != 0 && b.cfg.FeeAsset != b.quote {
		return venue.Fill{}, venue.ErrUnknown
	}
	return venue.Fill{Key: o.Key, OrderID: id, TradeID: trade.String(), Quantity: q, Price: p, Fee: charge, FeeAsset: b.quote, At: stampTime(date)}, nil
}
func (b *Bitstamp) Lookup(ctx context.Context, k venue.Key) (venue.Evidence, error) {
	e, _, err := b.status(ctx, k)
	return e, err
}
func (b *Bitstamp) Fills(ctx context.Context, k venue.Key) ([]venue.Fill, error) {
	_, f, err := b.status(ctx, k)
	return f, err
}
func (b *Bitstamp) Cancel(ctx context.Context, k venue.Key) (venue.Evidence, error) {
	e, err := b.Lookup(ctx, k)
	if err != nil || e.State.Terminal() {
		return e, err
	}
	unknown := venue.Evidence{Order: e.Order}
	q := url.Values{"client_order_id": {k.ClientID}}
	r, _, err := b.private(ctx, "/api/v2/cancel_order/", formType, q.Encode())
	if err != nil {
		return unknown, err
	}
	var reply struct {
		ID             json.Number
		Status, Market string
	}
	if r.status != 200 || !decode(r.body, &reply, false) || reply.ID.String() != e.OrderID || reply.Status != "Canceled" || reply.Market != k.Pair {
		return unknown, venue.ErrUnknown
	}
	confirmed, err := b.Lookup(ctx, k)
	if err != nil || confirmed.OrderID != e.OrderID || !confirmed.State.Terminal() {
		return unknown, venue.ErrUnknown
	}
	return confirmed, nil
}
