package cex

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const (
	publicBids = `[["45352.53000","0.02204806"],["45352","0.1"],["45351","0.2"],["45350","0.3"],["45349","0.4"]]`
	publicAsks = `[["45376.42","0.02203722"],["45377","0.1"],["45378","0.2"],["45379","0.3"],["45380","0.5"]]`
)

// Every case has a host of its own, with the spacing of the real one.
func testFeed(url string) *publicFeed {
	for _, f := range publicFeeds {
		if f.url == url {
			return &publicFeed{url: url, host: &publicHost{spacing: f.host.spacing}}
		}
	}
	panic(url)
}

func bitstampImage(at time.Time) string {
	// The public endpoint returns more than five levels per side.
	return fmt.Sprintf(`{"timestamp":"%d","microtimestamp":"%d","bids":%s,["45348","0.7"]],"asks":%s,["45381","0.6"]]}`,
		at.Unix(), at.UnixMicro(), strings.TrimSuffix(publicBids, "]"), strings.TrimSuffix(publicAsks, "]"))
}

func krakenImage(at time.Time) string {
	// A resting level can be much older than the observation.
	level := func(side string) string {
		return strings.ReplaceAll(side, `"]`, fmt.Sprintf(`",%d]`, at.Add(-time.Hour).Unix()))
	}
	return fmt.Sprintf(`{"error":[],"result":{"XBTUSDT":{"asks":%s,"bids":%s}}}`, level(publicAsks), level(publicBids))
}

func TestPublicDepthOrigins(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	consume := func(venue.Book) error { t.Fatal("unexpected publication"); return nil }
	for _, tc := range []struct {
		mode, url string
	}{
		{"bitstamp", "https://www.bitstamp.net/api/v2/order_book/btcusdt/"},
		{"kraken", "https://api.kraken.com/0/public/Depth?pair=XBTUSDT&count=5"},
		{"bitstamp-usdt", "https://www.bitstamp.net/api/v2/order_book/usdtusd/"},
		{"kraken-usdt", "https://api.kraken.com/0/public/Depth?pair=USDTUSD&count=5"},
		{"coinbase-usdt", "https://api.exchange.coinbase.com/products/USDT-USD/book?level=1"},
	} {
		if publicFeeds[tc.mode].url != tc.url || PublicDepth(ctx, tc.mode, 1, consume) != context.Canceled {
			t.Fatal(tc.mode)
		}
	}
	if len(publicFeeds) != 5 || PublicDepth(ctx, "binance", 1, consume) != venue.ErrInvalid ||
		PublicDepth(ctx, "https://api.kraken.com", 1, consume) != venue.ErrInvalid ||
		PublicDepth(ctx, "kraken", 0, consume) != venue.ErrInvalid ||
		PublicDepth(ctx, "kraken", math.MaxUint64, consume) != venue.ErrInvalid ||
		PublicDepth(ctx, "bitstamp", 1, nil) != venue.ErrInvalid {
		t.Fatal("unrecognized subscription")
	}
}

func TestPublicDepthPoll(t *testing.T) {
	for _, tc := range []struct {
		url   string
		image func(time.Time) string
	}{
		{bitstampDepthURL, bitstampImage}, {krakenDepthURL, krakenImage},
	} {
		synctest.Test(t, func(t *testing.T) {
			feed := testFeed(tc.url)
			start := time.Now()
			calls := 0
			var observed time.Time
			tr := recorded(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.String() != tc.url || r.Body != nil || len(r.Header) != 1 || r.Header.Get("Cache-Control") != "no-cache" {
					t.Fatal("unexpected public request")
				}
				if deadline, ok := r.Context().Deadline(); !ok || time.Until(deadline) != 4*time.Second {
					t.Fatal(deadline)
				}
				if time.Since(start) != time.Duration(calls)*1100*time.Millisecond {
					t.Fatal("poll interval")
				}
				time.Sleep(100 * time.Millisecond)
				observed = time.Now().UTC().Add(3 * time.Second)
				w.Header().Set("Date", observed.Format(http.TimeFormat))
				_, _ = w.Write([]byte(tc.image(observed)))
			})
			err := feed.poll(t.Context(), 9, func(b venue.Book) error {
				calls++
				version := uint64(observed.Unix())
				if tc.url == bitstampDepthURL {
					version = uint64(observed.UnixMicro())
				}
				if b.At.Location() != time.UTC || !b.At.Equal(time.Now().Add(-100*time.Millisecond)) || b.Session != 9 || b.Pair != "BTC/USDT" || b.Version != version ||
					len(b.Bids) != 5 || len(b.Asks) != 5 || b.Bids[0].Price.String() != "45352.53" || b.Bids[0].Quantity.String() != "0.02204806" ||
					b.Asks[0].Price.String() != "45376.42" || b.Asks[0].Quantity.String() != "0.02203722" ||
					b.Bids[4].Price.String() != "45349" || b.Asks[4].Quantity.String() != "0.5" {
					t.Fatal(b)
				}
				if calls == 2 {
					return errFirstBook
				}
				return nil
			}, tr)
			if err != errFirstBook || calls != 2 {
				t.Fatal(err, calls)
			}
		})
	}
}

func TestPublicDepthSequence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, delta := range []time.Duration{0, -time.Second, time.Second} {
			feed := testFeed(krakenDepthURL)
			ctx, cancel := context.WithCancel(t.Context())
			first := time.Now().UTC()
			calls := 0
			err := feed.poll(ctx, 3, func(venue.Book) error {
				calls++
				if delta > 0 || calls > 1 {
					cancel()
				}
				return nil
			}, recorded(func(w http.ResponseWriter, r *http.Request) {
				at := first.Add(time.Duration(calls) * delta)
				w.Header().Set("Date", at.Format(http.TimeFormat))
				_, _ = w.Write([]byte(krakenImage(at)))
			}))
			cancel()
			if calls != 1 || delta > 0 && err != context.Canceled || delta <= 0 && err != venue.ErrUnknown {
				t.Fatal(delta, calls, err)
			}
		}
	})
}

func TestPublicDepthFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			offset time.Duration
			age    string
			size   int
			delay  time.Duration
			want   error
		}{
			{"redirect", 302, 0, "", 0, 0, venue.ErrUnavailable},
			{"busy", 503, 0, "", 0, 0, venue.ErrUnavailable},
			{"timeout", 200, 0, "", 0, 4 * time.Second, venue.ErrUnavailable},
			{"large", 200, 0, "", maxBytes + 1, 0, venue.ErrUnknown},
			{"invalid", 200, 0, "", 0, 0, venue.ErrUnavailable},
			{"old", 200, -4 * time.Second, "", 0, 0, venue.ErrUnavailable},
			{"future", 200, 5 * time.Second, "", 0, 0, venue.ErrUnavailable},
			{"cached", 200, 0, "1", 0, 0, venue.ErrUnavailable},
			{"bad payload", 200, 0, "0", 1, 0, venue.ErrUnknown},
		} {
			feed := testFeed(krakenDepthURL)
			tr := recorded(func(w http.ResponseWriter, r *http.Request) {
				time.Sleep(tc.delay)
				if tc.name != "invalid" {
					w.Header().Set("Date", time.Now().UTC().Add(tc.offset).Format(http.TimeFormat))
				}
				w.Header().Set("Age", tc.age)
				w.Header().Set("Location", "https://example.invalid/")
				w.WriteHeader(tc.status)
				if tc.size != 0 {
					_, _ = w.Write(make([]byte, tc.size))
					return
				}
				_, _ = w.Write([]byte(krakenImage(time.Now())))
			})
			err := feed.poll(t.Context(), 1, func(venue.Book) error { return errFirstBook }, tr)
			if err != tc.want {
				t.Fatal(tc.name, err)
			}
		}
	})
}

func TestPublicDepthBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, delay := range []time.Duration{2 * time.Second, 10 * time.Second, time.Minute} {
			feed := testFeed(bitstampDepthURL)
			until := time.Now().UTC().Add(delay)
			tr := recorded(func(w http.ResponseWriter, r *http.Request) {
				if delay == 2*time.Second {
					w.Header().Set("Retry-After", "2")
				}
				if delay == 10*time.Second {
					w.Header().Set("Retry-After", until.Format(http.TimeFormat))
				}
				w.WriteHeader(429)
			})
			if _, err := feed.fetch(t.Context(), 1, tr); err != venue.ErrUnavailable || !feed.host.until.Equal(until) {
				t.Fatal(delay, err, feed.host.until)
			}
			failure := new(brokenConnection)
			for _, want := range []int{0, 1, 1} {
				if _, err := feed.fetch(t.Context(), 2, failure); err != venue.ErrUnavailable || failure.calls != want {
					t.Fatal(delay, err, failure.calls)
				}
				if want == 0 {
					time.Sleep(delay)
				}
			}
		}
	})
}

func TestPublicDepthWire(t *testing.T) {
	at := time.Unix(1797331480, 495585000).UTC()
	b, k := bitstampImage(at), krakenImage(at)
	for _, tc := range []struct{ image, old, new string }{
		{b, `"timestamp":"1797331480"`, `"timestamp":"1797331481"`},
		{b, "1797331480495585", "-1"},
		{b, "1797331480495585", "x"},
		{b, "1797331480495585", "01797331480495585"},
		{b, `"bids"`, `"BIDS":[],"bids"`},
		{b, `"45352.53000"`, `"45376.42"`},
		{b, `"45351"`, `"45352"`},
		{b, `"0.02204806"`, `"0"`},
		{b, `"0.4"`, `"0.4","0.9"`},
		{b, `,["45349","0.4"],["45348","0.7"]`, ""},
		{b, `,["45380","0.5"],["45381","0.6"]`, ""},
		{k, `"error":[]`, `"error":["EAPI:Invalid"]`},
		{k, `"error":[],`, ""},
		{k, `"XBTUSDT"`, `"XBTUSD"`},
		{k, `"XBTUSDT"`, `"other":{},"XBTUSDT"`},
		{k, `"0.02204806"`, `0.02204806`},
		{k, strconv.FormatInt(at.Unix()-3600, 10), strconv.FormatInt(at.Unix()+1, 10)},
		{k, `,["45380","0.5",1797327880]`, ""},
		{k, `["45349","0.4",1797327880]`, `["45349","0.4",1797327880],["45348","0.3",1797327880]`},
	} {
		feed := testFeed(bitstampDepthURL)
		if tc.image == k {
			feed.url = krakenDepthURL
		}
		data := strings.Replace(tc.image, tc.old, tc.new, 1)
		if _, err := feed.parse([]byte(data), 1, at, at); data == tc.image || err != venue.ErrUnknown {
			t.Fatal(tc.old, tc.new, err)
		}
	}
	feed := testFeed(bitstampDepthURL)
	for _, delta := range []time.Duration{2 * time.Second, -2 * time.Second} {
		if _, err := feed.parse([]byte(b), 1, at, at.Add(delta)); err != venue.ErrUnavailable {
			t.Fatal(delta, err)
		}
	}
}

func TestPublicDepthConcurrentCancel(t *testing.T) {
	feed := testFeed(krakenDepthURL)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		result <- feed.poll(ctx, 1, func(venue.Book) error { return errFirstBook }, recorded(func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			<-r.Context().Done()
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
	}()
	<-entered
	failure := new(brokenConnection)
	if _, err := feed.fetch(t.Context(), 2, failure); err != venue.ErrUnavailable || failure.calls != 0 {
		t.Fatal(err, failure.calls)
	}
	cancel()
	if err := <-result; err != context.Canceled {
		t.Fatal(err)
	}
}

func TestPublicDepthTransit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct {
			url   string
			image func(time.Time) string
		}{{bitstampDepthURL, bitstampImage}, {krakenDepthURL, krakenImage}} {
			start := time.Now().UTC()
			feed := testFeed(tc.url)
			book, err := feed.fetch(t.Context(), 7, recorded(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Date", start.Format(http.TimeFormat))
				time.Sleep(3500 * time.Millisecond)
				_, _ = w.Write([]byte(tc.image(start)))
			}))
			if err != nil || !book.At.Equal(start) {
				t.Fatal("network latency renewed depth", book.At, start, err)
			}
			_, err = feed.fetch(t.Context(), 8, recorded(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Date", start.Format(http.TimeFormat))
				_, _ = w.Write([]byte(tc.image(start)))
			}))
			// Kraken's version is the second of the reply. Bitstamp names its images.
			want := venue.ErrUnknown
			if tc.url == bitstampDepthURL {
				want = errSameImage
			}
			if err != want {
				t.Fatal("replayed image on reconnect", err)
			}
			time.Sleep(500 * time.Millisecond)
		}
		feed := testFeed(bitstampDepthURL)
		start := time.Now().UTC()
		err := feed.poll(t.Context(), 1, func(b venue.Book) error {
			if !b.At.Equal(start.Add(750 * time.Millisecond)) {
				t.Fatal("pre-lease or retimed observation", b.At)
			}
			return venue.ErrInvalid
		}, recorded(func(w http.ResponseWriter, _ *http.Request) {
			observed := time.Now().UTC().Add(-250 * time.Millisecond)
			w.Header().Set("Date", observed.Format(http.TimeFormat))
			_, _ = w.Write([]byte(bitstampImage(observed)))
		}))
		if err != venue.ErrInvalid {
			t.Fatal(err)
		}
	})
}

// Both pairs of a venue count against one address.
func TestPublicHostBudget(t *testing.T) {
	for _, pair := range [][2]string{{"kraken", "kraken-usdt"}, {"bitstamp", "bitstamp-usdt"}} {
		if publicFeeds[pair[0]].host != publicFeeds[pair[1]].host {
			t.Fatal("separate budgets", pair)
		}
	}
	if k, b, c := publicFeeds["kraken"].host, publicFeeds["bitstamp"].host, publicFeeds["coinbase-usdt"].host; k == b || b == c || k == c || k.spacing != time.Second || b.spacing != 500*time.Millisecond || c.spacing != time.Second {
		t.Fatal("wrong allowance")
	}
	synctest.Test(t, func(t *testing.T) {
		btc, peg := testFeed(krakenDepthURL), testFeed(krakenPegURL)
		peg.host = btc.host
		ctx, cancel := context.WithTimeout(t.Context(), 19500*time.Millisecond)
		defer cancel()
		var mu sync.Mutex
		var starts []time.Time
		calls := map[string]int{}
		tr := recorded(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			starts = append(starts, time.Now())
			calls[r.URL.String()]++
			mu.Unlock()
			time.Sleep(100 * time.Millisecond)
			at := time.Now().UTC()
			w.Header().Set("Date", at.Format(http.TimeFormat))
			image := krakenImage(at)
			if r.URL.String() == krakenPegURL {
				image = strings.ReplaceAll(image, "XBTUSDT", "USDTZUSD")
			}
			_, _ = w.Write([]byte(image))
		})
		seen := map[*publicFeed]int{}
		var wg sync.WaitGroup
		for _, f := range []*publicFeed{btc, peg} {
			var last time.Time
			wg.Go(func() {
				err := f.poll(ctx, 1, func(b venue.Book) error {
					// Neither pair goes stale while the other takes its turn.
					if !last.IsZero() && b.At.Sub(last) != 2*time.Second || !b.At.Equal(time.Now().Add(-100*time.Millisecond)) {
						t.Error("uneven turns", b.At, last)
					}
					last = b.At
					mu.Lock()
					seen[f]++
					mu.Unlock()
					return nil
				}, tr)
				if err != context.DeadlineExceeded {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		for i := 1; i < len(starts); i++ {
			if starts[i].Sub(starts[i-1]) < time.Second {
				t.Fatal("two requests in one second", starts[i-1], starts[i])
			}
		}
		if calls[krakenDepthURL] != 10 || calls[krakenPegURL] != 10 || seen[btc] != 10 || seen[peg] != 10 {
			t.Fatal("starved pair", calls, len(seen))
		}
	})
}

// A refusal of one pair stops the other, even one already waiting for its turn.
func TestPublicHostPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct {
			name, body string
			status     int
			paused     bool
		}{
			{"status", "", 429, true},
			{"rate limit", `{"error":["EAPI:Rate limit exceeded"]}`, 200, true},
			{"requests", `{"error":["EGeneral:Too many requests"]}`, 200, true},
			{"lockout", `{"error":["EGeneral:Temporary lockout"]}`, 200, true},
			{"throttled", `{"error":["EService:Throttled: 1797331480"],"result":{}}`, 200, true},
			{"documented throttle", `{"error":["EService: Throttled: 1797331480"]}`, 200, true},
			{"other error", `{"error":["EService:Unavailable"]}`, 200, false},
		} {
			btc, peg := testFeed(krakenDepthURL), testFeed(krakenPegURL)
			peg.host = btc.host
			start := time.Now()
			waiting := make(chan error, 1)
			failure := new(brokenConnection)
			_, err := btc.fetch(t.Context(), 1, recorded(func(w http.ResponseWriter, _ *http.Request) {
				go func() {
					_, err := peg.fetch(t.Context(), 1, failure)
					waiting <- err
				}()
				synctest.Wait()
				w.Header().Set("Date", start.UTC().Format(http.TimeFormat))
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			if other := <-waiting; other != venue.ErrUnavailable || (failure.calls == 0) != tc.paused {
				t.Fatal(tc.name, "contacted during the pause", failure.calls)
			}
			if !tc.paused {
				if err != venue.ErrUnknown || !btc.host.until.IsZero() {
					t.Fatal(tc.name, err)
				}
				continue
			}
			if err != venue.ErrUnavailable || !btc.host.until.Equal(start.Add(time.Minute)) {
				t.Fatal(tc.name, err, btc.host.until)
			}
			// A shorter answer that arrives later does not end the pause.
			btc.host.pause("1")
			time.Sleep(time.Until(start.Add(time.Minute - time.Nanosecond)))
			for _, want := range []int{0, 1} {
				if _, err := peg.fetch(t.Context(), 1, failure); err != venue.ErrUnavailable || failure.calls != want {
					t.Fatal(tc.name, want, failure.calls)
				}
				time.Sleep(time.Nanosecond)
			}
		}
		// Shutdown does not wait for the turn.
		feed := testFeed(krakenDepthURL)
		feed.host.next = time.Now().Add(time.Second)
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		start, failure := time.Now(), new(brokenConnection)
		if _, err := feed.fetch(ctx, 1, failure); err != venue.ErrUnavailable || failure.calls != 0 || time.Since(start) != time.Millisecond {
			t.Fatal(err, failure.calls, time.Since(start))
		}
	})
}

// A quiet Bitstamp book keeps its microtimestamp. The image is not offered
// again, does not end the connection and is not kept beyond four seconds.
func TestBitstampRepeat(t *testing.T) {
	for _, tc := range []struct {
		name  string
		on    int
		moved time.Duration
		want  error
		calls int
		seen  int
	}{
		{"new image", 4, 3 * time.Second, errFirstBook, 4, 2},
		{"older image", 2, -time.Microsecond, venue.ErrUnknown, 2, 1},
		{"expired", 0, 0, venue.ErrUnavailable, 5, 1},
	} {
		synctest.Test(t, func(t *testing.T) {
			feed := testFeed(bitstampPegURL)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			first := time.Now().UTC()
			calls, seen := 0, 0
			err := feed.poll(ctx, 1, func(b venue.Book) error {
				seen++
				if seen == 2 {
					if !b.At.Equal(first.Add(tc.moved)) {
						t.Error(b.At)
					}
					return errFirstBook
				}
				if !b.At.Equal(first) {
					t.Error("retimed", b.At)
				}
				return nil
			}, recorded(func(w http.ResponseWriter, _ *http.Request) {
				calls++
				image := first
				if calls == tc.on {
					image = first.Add(tc.moved)
				}
				w.Header().Set("Date", time.Now().UTC().Format(http.TimeFormat))
				_, _ = w.Write([]byte(bitstampImage(image)))
			}))
			if err != tc.want || calls != tc.calls || seen != tc.seen {
				t.Fatal(tc.name, err, calls, seen)
			}
		})
	}
}

func coinbaseImage(at time.Time) string {
	return fmt.Sprintf(`{"bids":[["0.99886","137062.99",2]],"asks":[["0.99887","1521.28",3]],"sequence":13120937581,"auction_mode":false,"auction":null,"time":"%s"}`,
		at.Format(time.RFC3339Nano))
}

func TestPublicPeg(t *testing.T) {
	peg := strings.NewReplacer("45352.53000", "0.99888", "45352", "0.99887", "45351", "0.99886", "45350", "0.99885", "45349", "0.99884", "45348", "0.99883",
		"45376.42", "0.99889", "45377", "0.99890", "45378", "0.99891", "45379", "0.99892", "45380", "0.99893", "45381", "0.99894", "XBTUSDT", "USDTZUSD")
	for _, tc := range []struct {
		mode, url, bid, ask string
		depth               int
		image               func(time.Time) string
	}{
		{"bitstamp-usdt", bitstampPegURL, "0.99888", "0.99889", 5, func(at time.Time) string { return peg.Replace(bitstampImage(at)) }},
		{"kraken-usdt", krakenPegURL, "0.99888", "0.99889", 5, func(at time.Time) string { return peg.Replace(krakenImage(at)) }},
		{"coinbase-usdt", coinbasePegURL, "0.99886", "0.99887", 1, coinbaseImage},
	} {
		synctest.Test(t, func(t *testing.T) {
			feed := testFeed(publicFeeds[tc.mode].url)
			at := time.Now().UTC()
			book, err := feed.fetch(t.Context(), 4, recorded(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.String() != tc.url {
					t.Fatal(r.URL)
				}
				w.Header().Set("Date", at.Format(http.TimeFormat))
				_, _ = w.Write([]byte(tc.image(at)))
			}))
			if err != nil || book.Pair != "USDT/USD" || book.Session != 4 || len(book.Bids) != tc.depth || len(book.Asks) != tc.depth ||
				book.Bids[0].Price.String() != tc.bid || book.Asks[0].Price.String() != tc.ask || !book.At.Equal(at) {
				t.Fatal(tc.mode, book, err)
			}
			// The BTC image never answers for the dollar pair.
			if tc.mode == "kraken-usdt" {
				if _, err := feed.parse([]byte(krakenImage(at)), 4, at, at); err != venue.ErrUnknown {
					t.Fatal("wrong pair", err)
				}
			}
		})
	}
}

// The CDN may repeat an image. It is neither an outage nor a fresh price.
func TestCoinbaseCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		feed := testFeed(coinbasePegURL)
		image := time.Now().UTC()
		calls := 0
		var seen []time.Time
		err := feed.poll(t.Context(), 1, func(b venue.Book) error {
			seen = append(seen, b.At)
			if len(seen) == 2 {
				return errFirstBook
			}
			return nil
		}, recorded(func(w http.ResponseWriter, _ *http.Request) {
			calls++
			if calls == 3 {
				image = time.Now().UTC().Add(-500 * time.Millisecond)
			}
			w.Header().Set("Date", time.Now().UTC().Format(http.TimeFormat))
			w.Header().Set("Age", "1")
			_, _ = w.Write([]byte(coinbaseImage(image)))
		}))
		if err != errFirstBook || calls != 3 || len(seen) != 2 || !seen[1].Equal(image) {
			t.Fatal("repeated image was refreshed", err, calls, seen)
		}
	})
}

func TestCoinbaseWire(t *testing.T) {
	at := time.Unix(1797331480, 495585000).UTC()
	feed := testFeed(coinbasePegURL)
	good := coinbaseImage(at)
	for _, tc := range []struct {
		old, new string
		want     error
	}{
		{"13120937581", "0", venue.ErrUnknown}, {`"auction_mode":false`, `"auction_mode":true`, venue.ErrUnknown},
		{`"time":"2026`, `"time":"1926`, venue.ErrUnknown}, {`"time":"2026`, `"time":"2025`, venue.ErrUnavailable}, {`"time":"2026`, `"time":"2027`, venue.ErrUnavailable},
		{`"0.99886"`, `"0.99887"`, venue.ErrUnknown}, {`"0.99886"`, `0.99886`, venue.ErrUnknown}, {`"137062.99"`, `137062.99`, venue.ErrUnknown},
		{`"137062.99",2`, `"137062.99","2"`, venue.ErrUnknown}, {`"137062.99",2`, `"137062.99"`, venue.ErrUnknown}, {`"137062.99"`, `"0"`, venue.ErrUnknown},
		{`[["0.99887","1521.28",3]]`, `[]`, venue.ErrUnknown}, {`3]]`, `3],["0.99888","1",1]]`, venue.ErrUnknown}, {`"sequence"`, `"other":1,"sequence"`, venue.ErrUnknown},
	} {
		data := strings.Replace(good, tc.old, tc.new, 1)
		if _, err := feed.parse([]byte(data), 1, at, at); data == good || err != tc.want {
			t.Fatal(tc.old, tc.new, err)
		}
	}
}
