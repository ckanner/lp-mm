package cex

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const (
	bitstampDepthURL = "https://www.bitstamp.net/api/v2/order_book/btcusdt/"
	krakenDepthURL   = "https://api.kraken.com/0/public/Depth?pair=XBTUSDT&count=5"
	// Binance lists no USDT/USD spot pair. USDC/USDT is not a substitute.
	bitstampPegURL = "https://www.bitstamp.net/api/v2/order_book/usdtusd/"
	krakenPegURL   = "https://api.kraken.com/0/public/Depth?pair=USDTUSD&count=5"
	coinbasePegURL = "https://api.exchange.coinbase.com/products/USDT-USD/book?level=1"
	publicTimeout  = 4 * time.Second
)

// Protect the public request budget across reconnects, including HTTP 429.
type publicFeed struct {
	url  string
	mu   sync.Mutex
	next time.Time
	last uint64
}

var publicFeeds = map[string]*publicFeed{
	"bitstamp": {url: bitstampDepthURL},
	"kraken":   {url: krakenDepthURL},
	// Independent USDT/USD books. Each keeps its own request budget.
	"bitstamp-usdt": {url: bitstampPegURL},
	"kraken-usdt":   {url: krakenPegURL},
	"coinbase-usdt": {url: coinbasePegURL},
}

// The CDN repeats a Coinbase image for up to two seconds. That is neither an
// error nor a new observation. The image keeps its own time and ages out.
var errSameImage = errors.New("unchanged public image")

func (f *publicFeed) peg() bool {
	return f.url == bitstampPegURL || f.url == krakenPegURL || f.url == coinbasePegURL
}

func (f *publicFeed) bitstamp() bool { return f.url == bitstampDepthURL || f.url == bitstampPegURL }

// PublicDepth polls independent full images. No account, credential, proxy,
// redirect or caller-supplied URL is involved. The owner handles reconnects.
func PublicDepth(ctx context.Context, mode string, session uint64, consume func(venue.Book) error) error {
	feed := publicFeeds[mode]
	if feed == nil || session == 0 || session > math.MaxInt64 || consume == nil {
		return venue.ErrInvalid
	}
	tr := &http.Transport{DisableCompression: true, MaxResponseHeaderBytes: 16 << 10, IdleConnTimeout: 10 * time.Second}
	defer tr.CloseIdleConnections()
	return feed.poll(ctx, session, consume, tr)
}

func (f *publicFeed) poll(ctx context.Context, session uint64, consume func(venue.Book) error, tr http.RoundTripper) error {
	opened := time.Now().UTC()
	for {
		book, err := f.fetch(ctx, session, tr)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && err != errSameImage {
			return err
		}
		// A slightly lagging upstream clock can place the first frame before
		// this feed opened. Wait for a new image, never retime that frame.
		if err == nil && !book.At.Before(opened) {
			if err := consume(book); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (f *publicFeed) fetch(ctx context.Context, session uint64, tr http.RoundTripper) (venue.Book, error) {
	var none venue.Book
	if ctx.Err() != nil || !f.mu.TryLock() {
		return none, venue.ErrUnavailable
	}
	defer f.mu.Unlock()
	start := time.Now()
	if start.Before(f.next) {
		return none, venue.ErrUnavailable
	}
	f.next = start.Add(time.Second)
	ctx, cancel := context.WithTimeout(ctx, publicTimeout)
	defer cancel()
	// Every URL is a constant. RoundTrip performs one GET without following redirects.
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, f.url, nil)
	req.Header.Set("Cache-Control", "no-cache")
	res, err := tr.RoundTrip(req)
	if err != nil {
		return none, venue.ErrUnavailable
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusTooManyRequests {
		f.next = publicRetry(res.Header.Get("Retry-After"), time.Now())
	}
	if res.StatusCode != http.StatusOK {
		return none, venue.ErrUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	at := time.Now().UTC()
	if err != nil || ctx.Err() != nil || at.Before(start) || at.Sub(start) >= publicTimeout {
		return none, venue.ErrUnavailable
	}
	if len(data) > maxBytes {
		return none, venue.ErrUnknown
	}
	// Date has one-second resolution. Allow modest clock skew, but never
	// renew a cached image by simply assigning it a new local receive time.
	date, err := http.ParseTime(res.Header.Get("Date"))
	age := res.Header.Get("Age")
	coinbase := f.url == coinbasePegURL
	if err != nil || date.Unix() <= 0 || !currentPublicObservation(date, at) || !coinbase && age != "" && age != "0" {
		return none, venue.ErrUnavailable
	}
	book, err := f.parse(data, session, at, date)
	if err != nil {
		return none, err
	}
	if book.Version <= f.last {
		if coinbase {
			return none, errSameImage
		}
		return none, venue.ErrUnknown
	}
	f.last = book.Version
	// The request's full transit time consumes the local freshness budget.
	// Bitstamp and Coinbase give us a finer bound when the snapshot predates the GET.
	book.At = start.UTC()
	if f.bitstamp() || coinbase {
		if image := time.UnixMicro(int64(book.Version)).UTC(); image.Before(book.At) {
			book.At = image
		}
	}
	return book, nil
}

func currentPublicObservation(observed, received time.Time) bool {
	// A source clock can lead our wall clock. Bound that skew separately
	// from the four-second limit for a past observation.
	return received.Sub(observed) < publicTimeout && observed.Sub(received) < 5*time.Second
}

func publicRetry(raw string, at time.Time) time.Time {
	if seconds, err := strconv.ParseUint(raw, 10, 32); err == nil && seconds > 0 {
		return at.Add(time.Duration(seconds) * time.Second)
	}
	if date, err := http.ParseTime(raw); err == nil && !date.Before(at.Add(time.Second)) {
		return date
	}
	return at.Add(time.Minute)
}

func (f *publicFeed) parse(data []byte, session uint64, at, date time.Time) (venue.Book, error) {
	var none venue.Book
	book, depth := venue.Book{Pair: "BTC/USDT", Session: session, At: at}, 5
	if f.peg() {
		book.Pair = "USDT/USD"
	}
	switch {
	case f.url == coinbasePegURL:
		var raw struct {
			Bids, Asks [][]json.RawMessage
			Sequence   uint64
			Auction    json.RawMessage
			InAuction  bool `json:"auction_mode"`
			Time       time.Time
		}
		if !decode(data, &raw, true) || raw.Sequence == 0 || raw.InAuction || raw.Time.UnixMicro() <= 0 {
			return none, venue.ErrUnknown
		}
		if !currentPublicObservation(raw.Time, at) {
			return none, venue.ErrUnavailable
		}
		// Only the best level is published for this pair at this endpoint.
		depth, book.Version = 1, uint64(raw.Time.UnixMicro())
		book.Bids, book.Asks = levels(coinbaseLevels(raw.Bids)), levels(coinbaseLevels(raw.Asks))
	case f.bitstamp():
		var raw struct {
			Timestamp, Microtimestamp string
			Bids, Asks                [][]string
		}
		if !decode(data, &raw, true) || len(raw.Bids) < 5 || len(raw.Asks) < 5 {
			return none, venue.ErrUnknown
		}
		micros, err := strconv.ParseInt(raw.Microtimestamp, 10, 64)
		if err != nil || micros <= 0 || strconv.FormatInt(micros, 10) != raw.Microtimestamp || strconv.FormatInt(micros/1e6, 10) != raw.Timestamp {
			return none, venue.ErrUnknown
		}
		image := time.UnixMicro(micros)
		if image.Sub(date).Abs() >= 2*time.Second || !currentPublicObservation(image, at) {
			return none, venue.ErrUnavailable
		}
		book.Version = uint64(micros)
		book.Bids, book.Asks = levels(raw.Bids[:5]), levels(raw.Asks[:5])
	default:
		var reply struct {
			Error  []string
			Result map[string]struct{ Bids, Asks [][]json.RawMessage }
		}
		if !decode(data, &reply, true) || reply.Error == nil || len(reply.Error) != 0 || len(reply.Result) != 1 {
			return none, venue.ErrUnknown
		}
		// Kraken provides only level-change times, not a book sequence.
		// Date orders HTTP observations at our <= 1 request/second cadence.
		name := "XBTUSDT"
		if f.peg() {
			name = "USDTZUSD"
		}
		raw := reply.Result[name]
		book.Version = uint64(date.Unix())
		book.Bids = levels(krakenLevels(raw.Bids, date))
		book.Asks = levels(krakenLevels(raw.Asks, date))
	}
	if len(book.Bids) != depth || len(book.Asks) != depth || !spot.ValidBook(book) {
		return none, venue.ErrUnknown
	}
	return book, nil
}

// A row is the price, the size and the number of orders behind it.
func coinbaseLevels(rows [][]json.RawMessage) [][]string {
	out := make([][]string, 0, len(rows))
	for _, row := range rows {
		var p, q string
		var orders uint32
		if len(row) != 3 || json.Unmarshal(row[0], &p) != nil || json.Unmarshal(row[1], &q) != nil || json.Unmarshal(row[2], &orders) != nil {
			return nil
		}
		out = append(out, []string{p, q})
	}
	return out
}
