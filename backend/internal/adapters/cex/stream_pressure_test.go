//go:build integration

package cex

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// This transport has only a local test server. Clone the request to keep
// the real parser and origin-specific freshness rules intact.
type streamTLS struct {
	server *httptest.Server
	origin string
}

func (x streamTLS) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.String() != x.origin || r.Method != "GET" || len(r.Header) != 1 || r.Header.Get("Cache-Control") != "no-cache" {
		return nil, venue.ErrConflict
	}
	local, _ := url.Parse(x.server.URL)
	req := r.Clone(r.Context())
	req.URL.Scheme, req.URL.Host, req.Host = local.Scheme, local.Host, local.Host
	return x.server.Client().Transport.RoundTrip(req)
}

func TestParallelPublicBooks(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	gate := make(chan struct{})
	started := make(chan struct{}, 2)
	for _, tc := range []struct {
		name, origin string
		image        func(time.Time) string
	}{
		{"bitstamp", bitstampDepthURL, bitstampImage}, {"kraken", krakenDepthURL, krakenImage},
	} {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-gate:
			default:
				select {
				case started <- struct{}{}:
				case <-ctx.Done():
					return
				}
				select {
				case <-gate:
				case <-ctx.Done():
					return
				}
			}
			at := time.Now().UTC()
			w.Header().Set("Date", at.Format(http.TimeFormat))
			_, _ = fmt.Fprint(w, tc.image(at))
		}))
		t.Cleanup(server.Close)
		wg.Go(func() {
			f := publicFeed{url: tc.origin}
			var last uint64
			count := 0
			err := f.poll(ctx, 3, func(b venue.Book) error {
				if b.Session != 3 || b.Version <= last || b.Pair != "BTC/USDT" || len(b.Asks) != 5 || len(b.Bids) != 5 || b.Bids[0].Price.String() != "45352.53" || b.Asks[0].Price.String() != "45376.42" {
					return venue.ErrConflict
				}
				last = b.Version
				count++
				if count == 3 {
					return errFirstBook
				}
				return nil
			}, streamTLS{server, tc.origin})
			if !errors.Is(err, errFirstBook) || count != 3 {
				t.Errorf("%s got %d valid snapshots: %v", tc.name, count, err)
			}
		})
	}
	for range 2 {
		select {
		case <-ctx.Done():
			cancel()
			wg.Wait()
			t.Fatal("public requests never overlapped")
		case <-started:
		}
	}
	close(gate)
	wg.Wait()
}
