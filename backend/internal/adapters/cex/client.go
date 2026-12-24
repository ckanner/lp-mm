// Package cex isolates exchange adapters. NewLoopback is fixture-only.
// NewSpotTestnet has a distinct fixed origin and no production fallback.
package cex

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const (
	maxBytes     = 1 << 20
	signedWindow = 5 * time.Second
	localVenue   = "binance-fixture"
	orderPath    = "/api/v3/order"
)

var (
	loopback = regexp.MustCompile("^http://127[.]0[.]0[.]1:([1-9][0-9]{0,4})$")
	label    = regexp.MustCompile("^[A-Za-z0-9_-]{1,32}$")
	clientID = regexp.MustCompile("^[A-Za-z0-9_-]{1,36}$")
	asset    = regexp.MustCompile("^[A-Z][A-Z0-9]{1,11}$")
)

type Client struct {
	window                *Window
	base, account, symbol string
	rules                 spot.Rules
	now                   func() time.Time
	stream                Stream
	transport             http.RoundTripper
	retired               atomic.Bool
	blockedUntil          atomic.Int64
	session               atomic.Uint64
}

// NewLoopback accepts a numeric IPv4 loopback HTTP origin only. Account is a
// synthetic alias, namespaced by reset batch before any order can be created.
func NewLoopback(origin, batch, alias string, rules spot.Rules, now func() time.Time) (*Client, error) {
	match := loopback.FindStringSubmatch(origin)
	base, quote, _ := strings.Cut(rules.Pair, "/")
	if match == nil || !label.MatchString(batch) || !label.MatchString(alias) || now == nil ||
		!asset.MatchString(base) || !asset.MatchString(quote) || base == quote {
		return nil, venue.ErrInvalid
	}
	port, err := strconv.ParseUint(match[1], 10, 16)
	if err != nil {
		return nil, venue.ErrInvalid
	}
	return &Client{base: origin, account: "loopback/" + batch + "/" + alias, symbol: base + quote, rules: rules, now: now,
		stream:    Stream{Port: uint16(port), Now: now, ReadTimeout: 30 * time.Second},
		transport: &http.Transport{DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 16 << 10}}, nil
}

func (c *Client) Key(id string) venue.Key {
	return venue.Key{Venue: localVenue, Account: c.account, Pair: c.rules.Pair, ClientID: id}
}

func (c *Client) owns(k venue.Key) bool {
	return k == c.Key(k.ClientID) && clientID.MatchString(k.ClientID)
}

// A venue-wide limit blocks every REST request until the stated deadline.
// Missing/invalid Retry-After requires explicit operator recovery. A later
// response cannot shorten an already observed ban.
func (c *Client) throttle(raw string) int64 {
	return applyCooldown(raw, c.now(), &c.blockedUntil)
}

func applyCooldown(raw string, now time.Time, blockedUntil *atomic.Int64) int64 {
	delay := int64(-1)
	deadline := int64(math.MaxInt64)
	if seconds, err := strconv.ParseUint(raw, 10, 32); err == nil && seconds > 0 {
		delay = int64(seconds) * 1000
		deadline = now.UnixMilli() + delay
	}
	extend(blockedUntil, deadline)
	return delay
}

func extend(blockedUntil *atomic.Int64, deadline int64) {
	for old := blockedUntil.Load(); old < deadline; old = blockedUntil.Load() {
		if blockedUntil.CompareAndSwap(old, deadline) {
			break
		}
	}
}

// Only synthetic key material exists here. Never log a request, response body,
// signed query, remote diagnostic or transport error containing a URL.
func (c *Client) request(ctx context.Context, method, path string, args url.Values, dst any) error {
	return c.requestChecked(ctx, method, path, args, dst, nil)
}

func (c *Client) requestChecked(ctx context.Context, method, path string, args url.Values, dst any, approval *checkedWrite) error {
	r, err := c.claim(ctx, restUse(method, path, args))
	if err != nil {
		return err
	}
	if approval != nil {
		r.approval = &approval.WriteApproval
	}
	err = r.requestDuring(ctx, method, path, args, dst, nil)
	// A shared writer can never reach the transport again. Drain before
	// waiting for the egress lock. The independent completion still owns
	// its ticket and must persist any 418/429, even during a halt.
	if approval != nil && c.window != nil {
		approval.endWrite()
	}
	return r.finish(ctx, err)
}

// A time-limited rehearsal must still be valid at the signing timestamp
// and when the request is handed to the in-memory or loopback transport.
func (r *windowCall) requestDuring(ctx context.Context, method, path string, args url.Values, dst any, valid func(time.Time) bool) error {
	c := r.client
	at := c.now()
	now := at.UnixMilli()
	signedAt := time.UnixMilli(now)
	if c.retired.Load() || now <= 0 || now < c.blockedUntil.Load() || valid != nil && (!valid(at) || !valid(signedAt)) {
		return venue.ErrUnavailable
	}
	args.Set("timestamp", strconv.FormatInt(now, 10))
	args.Set("recvWindow", strconv.FormatInt(signedWindow.Milliseconds(), 10))
	payload := args.Encode()
	mac := hmac.New(sha256.New, []byte("local-only/"+c.account))
	mac.Write([]byte(payload))
	payload += "&signature=" + hex.EncodeToString(mac.Sum(nil))
	target := c.base + path
	var body io.Reader
	if method == http.MethodPost {
		body = strings.NewReader(payload)
	} else {
		target += "?" + payload
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return venue.ErrInvalid
	}
	req.Header.Set("X-MBX-APIKEY", c.account)
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if !c.active(ctx, r.ticket) || ctx.Err() != nil {
		return venue.ErrUnavailable
	}
	if w := c.window; w != nil && r.approval != nil && (w.Store.ConfirmVenueWrite(ctx, w.Scope, r.ticket, *r.approval) != nil || ctx.Err() != nil) {
		return venue.ErrUnavailable
	}
	if valid != nil || c.window != nil {
		dispatch := c.now()
		if r.approval != nil && c.window != nil && (dispatch.Before(r.approval.Permit.Claimed) || !dispatch.Before(r.approval.Permit.Deadline)) {
			return venue.ErrUnavailable
		}
		if valid != nil && !valid(dispatch) || c.retired.Load() || dispatch.UnixMilli() < c.blockedUntil.Load() ||
			dispatch.UTC().Before(at.UTC()) || dispatch.After(signedAt.Add(signedWindow)) {
			return venue.ErrUnavailable
		}
	}
	// One fresh connection and one RoundTrip: no proxy, redirect or retry.
	res, err := c.transport.RoundTrip(req)
	if err != nil {
		return venue.ErrUnavailable
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusTeapot {
		var retry string
		if values := res.Header.Values("Retry-After"); len(values) == 1 {
			retry = values[0]
		}
		r.retryMS = c.throttle(retry)
		return venue.ErrUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	if err != nil || len(data) > maxBytes || c.retired.Load() {
		return venue.ErrUnknown
	}
	if method == http.MethodGet && path == orderPath && res.StatusCode == http.StatusBadRequest {
		var reply struct{ Code int }
		if decode(data, &reply, false) && reply.Code == -2013 {
			return venue.ErrUnknown
		}
	}
	if res.StatusCode != http.StatusOK || !decode(data, dst, false) {
		return venue.ErrUnavailable
	}
	return nil
}
