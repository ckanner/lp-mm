package cex

import (
	"context"
	"crypto/sha256"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// ReplayAccount is deliberately incapable of holding external credentials.
// The order reader must return the committed immutable order, never infer
// its price or quantity from a later incomplete venue response.
type ReplayAccount struct {
	Origin, Batch, Alias string
	FeeAsset             string // approved quote fee currency, empty permits zero fees only
	Rules                spot.Rules
	Enabled              bool
	Now                  func() time.Time
	Original             func(context.Context, venue.Key) (venue.Order, error)
}

type counterparty struct {
	cfg                         ReplayAccount
	venue, account, base, quote string
	transport                   http.RoundTripper
	session                     atomic.Uint64
	retired                     atomic.Bool
	throttleUntil               atomic.Int64
}

func replayAccount(cfg ReplayAccount, name string) (*counterparty, error) {
	match := loopback.FindStringSubmatch(cfg.Origin)
	base, quote, _ := strings.Cut(cfg.Rules.Pair, "/")
	if match == nil || cfg.Now == nil || cfg.Original == nil || !label.MatchString(cfg.Batch) || !label.MatchString(cfg.Alias) ||
		cfg.FeeAsset != "" && cfg.FeeAsset != quote || !asset.MatchString(base) || !asset.MatchString(quote) || base == quote {
		return nil, venue.ErrInvalid
	}
	if _, err := strconv.ParseUint(match[1], 10, 16); err != nil {
		return nil, venue.ErrInvalid
	}
	return &counterparty{cfg: cfg, venue: name, account: "loopback/" + cfg.Batch + "/" + cfg.Alias, base: base, quote: quote,
		transport: &http.Transport{DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 16 << 10}}, nil
}
func (v *counterparty) Key(id string) venue.Key {
	return venue.Key{Venue: v.venue, Account: v.account, Pair: v.cfg.Rules.Pair, ClientID: id}
}
func (v *counterparty) RetireBatch() { v.retired.Store(true) }
func (v *counterparty) owns(k venue.Key) bool {
	return k == v.Key(k.ClientID) && clientID.MatchString(k.ClientID)
}
func (v *counterparty) original(ctx context.Context, k venue.Key) (venue.Order, error) {
	if !v.owns(k) || v.retired.Load() {
		return venue.Order{}, venue.ErrInvalid
	}
	o, err := v.cfg.Original(ctx, k)
	if err != nil {
		return venue.Order{}, err
	}
	if o.Key != k || o.Quantity.Sign() <= 0 || o.Limit.Sign() <= 0 || o.Side != venue.Buy && o.Side != venue.Sell {
		return venue.Order{}, venue.ErrConflict
	}
	return o, nil
}
func (v *counterparty) approved(o venue.Order) bool {
	return v.cfg.Enabled && v.owns(o.Key) && v.cfg.Rules.Accepts(o)
}
func (v *counterparty) now() time.Time { return v.cfg.Now().UTC().Truncate(time.Microsecond) }

type response struct {
	status  int
	headers http.Header
	body    []byte
	at      time.Time
}

func (v *counterparty) ban(after string) {
	seconds, err := strconv.ParseUint(after, 10, 31)
	if err != nil || seconds == 0 {
		v.RetireBatch()
		return
	}
	until := v.now().Unix() + int64(seconds) + 1
	for old := v.throttleUntil.Load(); old < until; old = v.throttleUntil.Load() {
		if v.throttleUntil.CompareAndSwap(old, until) {
			return
		}
	}
}
func (v *counterparty) request(ctx context.Context, path, body string, headers http.Header) (response, error) {
	start := v.now()
	if v.retired.Load() || start.Unix() <= 0 || start.Unix() < v.throttleUntil.Load() {
		return response{}, venue.ErrUnavailable
	}
	method := http.MethodGet
	if headers != nil {
		method = http.MethodPost
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, v.cfg.Origin+path, strings.NewReader(body))
	if err != nil {
		return response{}, venue.ErrInvalid
	}
	if headers != nil {
		req.Header = headers
	}
	res, err := v.transport.RoundTrip(req)
	if err != nil {
		return response{}, venue.ErrUnavailable
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusTeapot {
		v.ban(res.Header.Get("Retry-After"))
		return response{}, venue.ErrUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	end := v.now()
	if err != nil || len(raw) > maxBytes || v.retired.Load() || end.Before(start) || ctx.Err() != nil {
		return response{}, venue.ErrUnknown
	}
	return response{status: res.StatusCode, headers: res.Header, body: raw, at: end}, nil
}
func (v *counterparty) refusal(o venue.Order, reason, requestID string, r response) venue.Evidence {
	// Bind account, operation and this authenticated request. Persist just
	// the digest, never the signature, credentials or raw trading payload.
	prefix := strings.Join([]string{v.venue, v.account, o.Key.Pair, o.Key.ClientID, string(o.Side), o.Quantity.String(), o.Limit.String(), requestID, ""}, "\x00")
	digest := sha256.Sum256(append([]byte(prefix), r.body...))
	return venue.DirectRefusal(o, reason, r.at, digest)
}

func (v *counterparty) snapshot(pair string, seq uint64, at time.Time, bids, asks [][]string) (venue.Book, error) {
	// This replay profile consumes at most five levels per side. Never
	// make claims about liquidity beyond the visible prefix.
	b := venue.Book{Pair: pair, At: at, Session: v.session.Add(1), Version: seq,
		Bids: levels(bids[:min(5, len(bids))]), Asks: levels(asks[:min(5, len(asks))])}
	if !spot.ValidBook(b) || at.After(v.now()) || v.retired.Load() {
		return venue.Book{}, venue.ErrUnknown
	}
	return b, nil
}
