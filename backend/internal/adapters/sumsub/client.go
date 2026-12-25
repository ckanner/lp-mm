// Package sumsub hands individual applicants to Sumsub for review and asks for
// the decision. It implements ports/kyc over the documented HTTP API. Which
// environment answers depends on the token alone, so the token has to say it.
package sumsub

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/kyc"
)

const (
	// The same address serves both environments, and there is no other one.
	host     = "https://api.sumsub.com"
	patience = 30 * time.Second // For one request and its answer.
	largest  = 4 << 20          // Of an answer. The list of all levels is the longest.
	// After a 429 without a time the token stays quiet for about as long as the
	// provider does, and never longer than the last one.
	quiet     = 40 * time.Second
	mostQuiet = 5 * time.Minute
)

// gaps keep a token at half of what the provider allows: 300 GET and 50 POST
// within five seconds.
var gaps = map[string]time.Duration{http.MethodGet: 34 * time.Millisecond, http.MethodPost: 200 * time.Millisecond}

// refusal is an answer that says the request was not carried out, and why in
// numbers. The words of the provider may contain personal data and stay behind.
type refusal struct{ status, code int }

func (r refusal) Error() string { return "the provider refused the request: " + r.word() }

func (r refusal) word() string {
	out := fmt.Sprintf("HTTP_%d", r.status)
	if r.code > 0 {
		out += "_" + strconv.Itoa(r.code)
	}
	return out
}

// Numbers of the provider for what its status alone does not tell.
const (
	sameImage = 1000 // This very image is there already.
	lateClock = 4004 // The time of the signature is too far from its own.
)

type client struct {
	base, token, secret string
	http                *http.Client
	now                 func() time.Time
	wait                func(context.Context, time.Duration)

	mu    sync.Mutex
	next  map[string]time.Time
	until time.Time // Nothing is sent before.
}

func newClient(cfg Config) *client {
	// The address is final: no proxy of the environment and no redirect.
	return &client{base: host, token: cfg.Token.Reveal(), secret: cfg.Secret.Reveal(), now: cfg.Now, wait: cfg.Wait, next: map[string]time.Time{}, http: &http.Client{
		Timeout:       patience,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}, DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			TLSHandshakeTimeout: 5 * time.Second, MaxIdleConns: 2, MaxConnsPerHost: 2, IdleConnTimeout: 30 * time.Second},
	}}
}

// turn waits for the place of this request, or says that the token has none.
func (c *client) turn(ctx context.Context, method string) error {
	c.mu.Lock()
	now := c.now()
	if left := c.until.Sub(now); left > 0 {
		c.mu.Unlock()
		return busy(left)
	}
	at := c.next[method]
	if at.Before(now) {
		at = now
	}
	c.next[method] = at.Add(gaps[method])
	c.mu.Unlock()
	if wait := at.Sub(now); wait > 0 {
		c.wait(ctx, wait)
	}
	if ctx.Err() != nil {
		return ports.ErrTimeout
	}
	return nil
}

func busy(wait time.Duration) error {
	return kyc.Trouble{Code: "BUSY", Again: true, Channel: true, Wait: wait}
}

// call sends one signed request, once. A refusal and a Trouble are certain. After
// anything else nobody knows whether a POST was carried out.
func (c *client) call(ctx context.Context, method, path, media string, body []byte, out any) error {
	if err := c.turn(ctx, method); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return ports.ErrInvalid
	}
	if media != "" {
		req.Header.Set("Content-Type", media)
	}
	req.Header.Set("Accept", "application/json")
	c.sign(req, body)
	res, err := c.http.Do(req)
	if err != nil {
		return silent(ctx, err)
	}
	defer func() { _ = res.Body.Close() }()
	text, err := io.ReadAll(io.LimitReader(res.Body, largest+1))
	if err != nil {
		return silent(ctx, err)
	}
	if err = c.judge(res, text); err != nil {
		return err
	}
	if len(text) > largest || out != nil && json.Unmarshal(text, out) != nil {
		return ports.ErrUpstream
	}
	return nil
}

// sign covers the time, the method, the path with its query, and the raw body.
func (c *client) sign(req *http.Request, body []byte) {
	at := strconv.FormatInt(c.now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(c.secret))
	_, _ = mac.Write([]byte(at + req.Method + req.URL.RequestURI()))
	_, _ = mac.Write(body)
	req.Header.Set("X-App-Token", c.token)
	req.Header.Set("X-App-Access-Ts", at)
	req.Header.Set("X-App-Access-Sig", hex.EncodeToString(mac.Sum(nil)))
}

func (c *client) judge(res *http.Response, text []byte) error {
	var why struct {
		Code int `json:"errorCode"`
	}
	status := res.StatusCode
	if status >= 400 && status < 500 {
		_ = json.Unmarshal(text, &why) // It may be missing.
	}
	switch {
	case status >= 200 && status < 300:
		return nil
	case status == http.StatusTooManyRequests:
		wait := quiet
		if seconds, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && seconds > 0 {
			wait = min(time.Duration(seconds)*time.Second, mostQuiet)
		}
		c.mu.Lock()
		c.until = c.now().Add(wait)
		c.mu.Unlock()
		return busy(wait)
	case status == http.StatusUnauthorized && why.Code == lateClock:
		return kyc.Trouble{Code: "CLOCK_SKEW", Again: true, Channel: true}
	case status == http.StatusUnauthorized:
		return kyc.Trouble{Code: "CREDENTIALS", Again: true, Channel: true}
	case status == http.StatusForbidden:
		return kyc.Trouble{Code: "ACCESS_DENIED", Again: true, Channel: true}
	case status >= 400 && status < 500 && status != http.StatusRequestTimeout:
		return refusal{status, why.Code}
	}
	return ports.ErrUpstream
}

// silent drops the text of a broken connection, which names the applicant.
func silent(ctx context.Context, err error) error {
	timeout := net.Error(nil)
	if ctx.Err() != nil || errors.As(err, &timeout) && timeout.Timeout() {
		return ports.ErrTimeout
	}
	return ports.ErrUnknown
}
