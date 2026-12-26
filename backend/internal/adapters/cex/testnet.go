package cex

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const testnetOrigin = "https://testnet.binance.vision"
const testnetSymbol = "BTCUSDT"

const (
	// TestnetBan is the longest pause the exchange documents. Anything beyond
	// is no statement about time.
	TestnetBan = 72 * time.Hour
	// A refusal without a usable time still is one. One question every ten
	// minutes does no harm, and the pause ends by itself.
	testnetCaution = 10 * time.Minute
)

// errCutShort is an answer the server failed to give. For an order that leaves
// the result unknown like any other. A reader of balances may ask again.
var errCutShort = fmt.Errorf("answer cut short: %w", venue.ErrUnknown)

type testnetGrant struct {
	Environment, APIKey, APISecret, Batch, MaxUSDT string
	UID                                            int64
	ExpiresAt                                      time.Time
	AllowOrders                                    bool
}

var testnetToken = regexp.MustCompile("^[A-Za-z0-9]{32,128}$")
var testnetIntent = regexp.MustCompile("^H-[a-f0-9]{34}$")

// SpotTestnet is a capability for one explicitly provisioned virtual account.
// A copy shares the validation, cooldown and one-shot state. Only the worker
// may own this capability. Persistent order identity is enforced by the DB.
type SpotTestnet struct {
	state          *testnetState
	bitcoin, coins *testnetReader
}

type testnetState struct {
	grant        testnetGrant
	limit        amount.Decimal
	now          func() time.Time
	transport    http.RoundTripper
	blockedUntil atomic.Int64
	opened       testnetOpened // belongs to the one reader of statements

	mu         sync.Mutex
	signOffset time.Duration
	checked    time.Time
	observed   time.Time
	rules      spot.Rules
	fees       trialCommission
	rate       amount.Decimal
	funds      [2]venue.Balance
	approved   venue.Order
	approvedAt time.Time
	attempted  map[string]bool
}

// NewSpotTestnet never reads process credentials or a caller-supplied URL.
// Inspect and read the same descriptor. Do not propagate paths, secrets or
// the provider's diagnostic text through logs, API errors or audit events.
func NewSpotTestnet(path string) (*SpotTestnet, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, venue.ErrInvalid
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, venue.ErrInvalid
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() < 1 || info.Size() > 4096 ||
		info.Sys().(*syscall.Stat_t).Nlink != 1 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return nil, venue.ErrInvalid
	}
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	var grant testnetGrant
	if err != nil || int64(len(data)) != info.Size() || !decode(data, &grant, true) || grant.Environment != "BINANCE_SPOT_TESTNET" ||
		!label.MatchString(grant.Batch) || grant.UID <= 0 || grant.ExpiresAt.UnixMilli() <= 0 ||
		!testnetToken.MatchString(grant.APIKey) || !testnetToken.MatchString(grant.APISecret) || grant.APIKey == grant.APISecret {
		return nil, venue.ErrInvalid
	}
	limit, err := amount.ParsePositive(grant.MaxUSDT, amount.MaxScale)
	if err != nil {
		return nil, venue.ErrInvalid
	}
	state := &testnetState{grant: grant, limit: limit, now: time.Now, attempted: map[string]bool{},
		transport: &http.Transport{DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 16 << 10, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}}
	return &SpotTestnet{state: state, bitcoin: newReader(state, testnetPair, 5), coins: newReader(state, market.StableDollar, 20)}, nil
}

func (s *SpotTestnet) UID() int64    { return s.state.grant.UID }
func (s *SpotTestnet) Batch() string { return s.state.grant.Batch }

// ExpiresUS is the end of the grant, whether or not it permits orders.
func (s *SpotTestnet) ExpiresUS() int64 { return s.state.grant.ExpiresAt.UnixMicro() }
func (s *SpotTestnet) OrderExpiryUS() int64 {
	if !s.OrdersEnabled() {
		return 0
	}
	return s.state.grant.ExpiresAt.UnixMicro()
}

func (s *SpotTestnet) OrdersEnabled() bool {
	t := s.state
	now := t.now()
	return t.grant.AllowOrders && now.Before(t.grant.ExpiresAt) && now.UnixMilli() >= t.blockedUntil.Load()
}

// Only internal paths are accepted. Public probes are unsigned. For signed
// calls sign the exact transmitted bytes and append the signature last.
// RoundTrip with a fresh connection disallows redirects, proxy and retries.
func (t *testnetState) request(ctx context.Context, method, path string, args url.Values, dst any) error {
	_, err := t.fetch(ctx, t.signOffset, method, path, args, dst)
	return err
}

// fetch also returns the answer as it was received. It needs no lock, so a
// reader with a clock offset of its own never stands in the way of a writer.
func (t *testnetState) fetch(ctx context.Context, offset time.Duration, method, path string, args url.Values, dst any) ([]byte, error) {
	at := t.now()
	if ctx.Err() != nil || at.UnixMilli() < t.blockedUntil.Load() ||
		method == http.MethodPost && (!at.Before(t.grant.ExpiresAt) || path == orderPath && !t.grant.AllowOrders) {
		return nil, venue.ErrUnavailable
	}
	signed := path != "/api/v3/exchangeInfo" && path != "/api/v3/time"
	if signed {
		args.Set("timestamp", strconv.FormatInt(at.Add(offset).UnixMilli(), 10))
		args.Set("recvWindow", strconv.FormatInt(signedWindow.Milliseconds(), 10))
	}
	payload := args.Encode()
	if signed {
		mac := hmac.New(sha256.New, []byte(t.grant.APISecret))
		mac.Write([]byte(payload))
		payload += "&signature=" + hex.EncodeToString(mac.Sum(nil))
	}
	target := testnetOrigin + path
	var body io.Reader
	if method == http.MethodPost {
		body = strings.NewReader(payload)
	} else if payload != "" {
		target += "?" + payload
	}
	budget := signedWindow
	if method == http.MethodPost {
		budget = min(budget, t.grant.ExpiresAt.Sub(at))
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, venue.ErrInvalid
	}
	if signed {
		req.Header.Set("X-MBX-APIKEY", t.grant.APIKey)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	// The gate may have been revoked during signing. Never pass an expired
	// request to the wire, even if the caller supplied a long-lived context.
	if dispatch := t.now(); ctx.Err() != nil || dispatch.Before(at) || !dispatch.Before(at.Add(budget)) {
		return nil, venue.ErrUnavailable
	}
	res, err := t.transport.RoundTrip(req)
	if err != nil {
		return nil, venue.ErrUnavailable
	}
	defer func() { _ = res.Body.Close() }()
	if t.throttled(res) {
		return nil, venue.ErrUnavailable
	}
	if res.StatusCode >= http.StatusInternalServerError {
		slog.Warn("测试网没有给出完整答复", "path", path, "status", res.StatusCode)
		return nil, errCutShort
	}
	if res.StatusCode != http.StatusOK {
		if path != "/api/v3/exchangeInfo" {
			return nil, venue.ErrUnknown
		}
		// The status tells a delisted pair from a refused address. The question
		// and the words of the server stay out of the logs.
		return nil, fmt.Errorf("status %d: %w", res.StatusCode, venue.ErrUnknown)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	if err != nil {
		slog.Warn("测试网没有给出完整答复", "path", path, "status", res.StatusCode)
		return nil, errCutShort
	}
	if len(data) > maxBytes || !decode(data, dst, false) {
		return nil, venue.ErrUnknown
	}
	return data, nil
}

// throttled records the pause the exchange asked for. All requests to the
// testnet leave from one address and share it.
func (t *testnetState) throttled(res *http.Response) bool {
	if res.StatusCode != http.StatusTooManyRequests && res.StatusCode != http.StatusTeapot {
		return false
	}
	pause := time.Duration(0)
	if values := res.Header.Values("Retry-After"); len(values) == 1 {
		seconds, _ := strconv.ParseUint(values[0], 10, 32) // zero is as useless as none
		pause = time.Duration(seconds) * time.Second
	}
	if pause == 0 || pause > TestnetBan {
		slog.Warn("测试网拒绝请求但没有给出可用的停顿时长，按 10 分钟处理")
		pause = testnetCaution
	}
	slog.Warn("测试网限流，这个地址的请求全部暂停", "status", res.StatusCode, "pause", pause)
	extend(&t.blockedUntil, t.now().Add(pause).UnixMilli())
	return true
}

// PausedUntil is the end of the longest pause so far, also once it is over.
func (s *SpotTestnet) PausedUntil() time.Time { return time.UnixMilli(s.state.blockedUntil.Load()) }

// PauseUntil takes over the pause an earlier process was given. It never
// shortens the present one.
func (s *SpotTestnet) PauseUntil(end time.Time) { extend(&s.state.blockedUntil, end.UnixMilli()) }

// PreflightOnly distinguishes deliberate non-matching validation from an
// expired or throttled order-capable grant.
func (s *SpotTestnet) PreflightOnly() bool { return !s.state.grant.AllowOrders }
