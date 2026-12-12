package cex

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// KrakenSequence serializes private requests for one synthetic API key.
// Share it across symbols and adapter replacements. A real integration
// needs an externally maintained nonce high-water mark and key ownership.
type KrakenSequence struct {
	gate          chan struct{}
	last          uint64
	ordersBlocked atomic.Bool
}

func NewKrakenSequence(previous uint64) *KrakenSequence {
	return &KrakenSequence{gate: make(chan struct{}, 1), last: previous}
}

// Kraken supports only the two explicit spot symbol aliases in this
// isolated protocol profile. No leverage, funds access or live endpoint.
type Kraken struct {
	*counterparty
	seq              *KrakenSequence
	symbol, baseCode string
}

func NewKrakenLoopback(cfg ReplayAccount, seq *KrakenSequence) (*Kraken, error) {
	shared, err := replayAccount(cfg, "kraken-fixture")
	if err != nil || seq == nil || seq.gate == nil {
		return nil, venue.ErrInvalid
	}
	k := &Kraken{counterparty: shared, seq: seq}
	switch cfg.Rules.Pair {
	case "BTC/USDT":
		k.symbol, k.baseCode = "XBTUSDT", "XXBT"
	case "ETH/USDT":
		k.symbol, k.baseCode = "ETHUSDT", "XETH"
	default:
		return nil, venue.ErrInvalid
	}
	return k, nil
}

// Kraken free-text client references are shorter than the internal ID.
// Use the allowed short UUID form, deterministically scoped to the batch.
func (k *Kraken) wireID(client string) string {
	d := sha256.Sum256([]byte(k.account + "\x00" + k.symbol + "\x00" + client))
	return hex.EncodeToString(d[:16])
}

type krakenResult struct {
	Errors   []string `json:"error"`
	Result   json.RawMessage
	response response
	nonce    string
}

func (v krakenResult) read(dst any) bool {
	return len(v.Errors) == 0 && v.Errors != nil && string(v.Result) != "null" && decode(v.Result, dst, false)
}
func (k *Kraken) private(ctx context.Context, op string, q url.Values) (krakenResult, error) {
	var none krakenResult
	select {
	case k.seq.gate <- struct{}{}:
		defer func() { <-k.seq.gate }()
	case <-ctx.Done():
		return none, venue.ErrUnavailable
	}
	now := k.now().UnixMilli()
	if ctx.Err() != nil || k.seq.last == math.MaxUint64 || now <= 0 || k.seq.ordersBlocked.Load() && (op == "AddOrder" || op == "CancelOrder") {
		return none, venue.ErrUnavailable
	}
	k.seq.last = max(k.seq.last+1, uint64(now))
	nonce := strconv.FormatUint(k.seq.last, 10)
	q.Set("nonce", nonce)
	body, path := q.Encode(), "/0/private/"+op
	digest := sha256.Sum256([]byte(nonce + body))
	// The synthetic bytes here stand in for the decoded secret.
	mac := hmac.New(sha512.New, []byte("kraken-loopback/"+k.account))
	mac.Write([]byte(path))
	mac.Write(digest[:])
	headers := http.Header{}
	headers.Set("Content-Type", formType)
	headers.Set("API-Key", k.account)
	headers.Set("API-Sign", base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	r, err := k.request(ctx, path, body, headers)
	if err != nil {
		return none, err
	}
	var v krakenResult
	if r.status != 200 || !decode(r.body, &v, true) || v.Errors == nil {
		return none, venue.ErrUnknown
	}
	for _, e := range v.Errors {
		switch e {
		case "EOrder:Rate limit exceeded", "EOrder:Domain rate limit exceeded":
			// Keep original-ID recovery available after an order-only ban.
			k.seq.ordersBlocked.Store(true)
			return none, venue.ErrUnavailable
		case "EAPI:Rate limit exceeded", "EAuth:Rate limit exceeded":
			k.ban(r.headers.Get("Retry-After"))
			return none, venue.ErrUnavailable
		}
	}
	v.response, v.nonce = r, nonce
	return v, nil
}
func (k *Kraken) read(ctx context.Context, op string, q url.Values, dst any) error {
	reply, err := k.private(ctx, op, q)
	if err != nil {
		return err
	}
	if !reply.read(dst) {
		return venue.ErrUnknown
	}
	return nil
}
func (k *Kraken) Depth(ctx context.Context, pair string) (venue.Book, error) {
	if !k.cfg.Enabled || pair != k.cfg.Rules.Pair {
		return venue.Book{}, venue.ErrUnavailable
	}
	start := k.now()
	r, err := k.request(ctx, "/0/public/Depth?count=5&pair="+k.symbol, "", nil)
	if err != nil {
		return venue.Book{}, err
	}
	var reply krakenResult
	var books map[string]struct{ Bids, Asks [][]json.RawMessage }
	if r.status != 200 || !decode(r.body, &reply, true) || !reply.read(&books) || len(books) != 1 {
		return venue.Book{}, venue.ErrUnknown
	}
	book := books[k.symbol]
	// A level timestamp is the last trade/update of that level. Bound the
	// age of this REST observation by request start, never response arrival.
	return k.snapshot(pair, uint64(start.UnixMicro()), start, krakenLevels(book.Bids, r.at), krakenLevels(book.Asks, r.at))
}
func krakenLevels(rows [][]json.RawMessage, at time.Time) [][]string {
	out := make([][]string, 0, len(rows))
	for _, row := range rows {
		var p, q string
		var ts int64
		if len(row) != 3 || json.Unmarshal(row[0], &p) != nil || json.Unmarshal(row[1], &q) != nil || json.Unmarshal(row[2], &ts) != nil || ts <= 0 || ts > at.Unix() {
			return nil
		}
		out = append(out, []string{p, q})
	}
	return out
}

type krakenBalance struct {
	Balance, Credit json.Number
	Held            json.Number `json:"hold_trade"`
	Used            json.Number `json:"credit_used"`
}

func (k *Kraken) Balances(ctx context.Context) ([]venue.Balance, error) {
	var wallet map[string]krakenBalance
	if err := k.read(ctx, "BalanceEx", url.Values{}, &wallet); err != nil {
		return nil, err
	}
	var out []venue.Balance
	for _, asset := range []string{k.baseCode, k.quote} {
		x := wallet[asset]
		for _, credit := range []json.Number{x.Credit, x.Used} {
			if credit != "" {
				q, err := amount.Parse(credit.String(), amount.MaxScale)
				if err != nil || q.Sign() != 0 {
					return nil, venue.ErrUnknown
				}
			}
		}
		total, e1 := amount.Parse(x.Balance.String(), amount.MaxScale)
		frozen, e2 := amount.Parse(x.Held.String(), amount.MaxScale)
		free, _ := total.Sub(frozen)
		if e1 != nil || e2 != nil || free.Sign() < 0 {
			return nil, venue.ErrConflict
		}
		if asset == k.baseCode {
			asset = k.base
		}
		out = append(out, venue.Balance{Asset: asset, Available: free, Frozen: frozen})
	}
	return out, nil
}
func (k *Kraken) SendOnce(ctx context.Context, o venue.Order) (venue.Evidence, error) {
	unknown := venue.Evidence{Order: o}
	if !k.approved(o) {
		return unknown, venue.ErrInvalid
	}
	reply, err := k.private(ctx, "AddOrder", url.Values{
		"pair": {k.symbol}, "type": {strings.ToLower(string(o.Side))}, "ordertype": {"limit"}, "timeinforce": {"IOC"},
		"volume": {o.Quantity.String()}, "price": {o.Limit.String()}, "cl_ord_id": {k.wireID(o.Key.ClientID)}, "oflags": {"fciq"},
	})
	if err != nil {
		return unknown, err
	}
	if len(reply.Errors) == 1 && reply.Result == nil {
		switch reply.Errors[0] {
		case "EOrder:Insufficient funds":
			return k.refusal(o, "INSUFFICIENT_FUNDS", reply.nonce, reply.response), nil
		case "EOrder:Cost minimum not met":
			return k.refusal(o, "MIN_NOTIONAL", reply.nonce, reply.response), nil
		}
	}
	var result struct{ Txid []string }
	if !reply.read(&result) || len(result.Txid) != 1 || !krakenOrder.MatchString(result.Txid[0]) {
		return unknown, venue.ErrUnknown
	}
	return venue.Evidence{Order: o, OrderID: result.Txid[0], State: venue.Accepted, At: reply.response.at}, nil
}
func (k *Kraken) Cancel(ctx context.Context, key venue.Key) (venue.Evidence, error) {
	e, err := k.Lookup(ctx, key)
	if err != nil || e.State.Terminal() {
		return e, err
	}
	unknown := venue.Evidence{Order: e.Order}
	var result struct{ Count int }
	if err = k.read(ctx, "CancelOrder", url.Values{"cl_ord_id": {k.wireID(key.ClientID)}}, &result); err != nil {
		return unknown, err
	}
	if result.Count != 1 {
		return unknown, venue.ErrUnknown
	}
	confirmed, err := k.Lookup(ctx, key)
	if err != nil || e.OrderID != confirmed.OrderID || !confirmed.State.Terminal() {
		return unknown, venue.ErrUnknown
	}
	return confirmed, nil
}
