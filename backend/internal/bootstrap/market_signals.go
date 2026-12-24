package bootstrap

import (
	"context"
	"sync"
	"time"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// Observe the three public transports independently of the pricing winner.
// The testnet has one, which takes the place of Binance.
// This is neither a trading permission nor proof of private API availability.
const marketSignalTTL = 4 * time.Second

type publishSignal func(context.Context, string, ops.Signal) error

type marketSignals struct {
	testnet bool
	mu      sync.Mutex
	latest  map[string]ops.Signal
}

// source names the sensor of a reader. Neither mode can write for the other.
func (m *marketSignals) source(mode string) string {
	switch {
	case m.testnet && mode == "testnet":
		return "binance"
	case !m.testnet && (mode == "binance" || mode == "bitstamp" || mode == "kraken"):
		return mode
	}
	return ""
}

func (m *marketSignals) observe(source string, at time.Time, state string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.latest[source]
	at = at.UTC().Truncate(time.Microsecond)
	if at.Before(s.At) || at.Equal(s.At) && state != "DISCONNECTED" {
		return
	}
	if state == "ONLINE" {
		s.LastOnline = at
	}
	m.latest[source] = ops.Signal{LastOnline: s.LastOnline, At: at, Until: at.Add(marketSignalTTL), State: state}
}

func (m *marketSignals) wrap(read depthReader) depthReader {
	return func(ctx context.Context, mode string, gen uint64, send func(venue.Book) error) error {
		source := m.source(mode)
		if source == "" {
			return venue.ErrInvalid
		}
		defer func() { m.observe(source, time.Now(), "DISCONNECTED") }()
		return read(ctx, mode, gen, func(b venue.Book) error {
			age := time.Since(b.At)
			if b.Pair != symbol || b.Session != gen || !spot.ValidBook(b) || age < 0 || age >= marketSignalTTL {
				return venue.ErrUnknown
			}
			m.observe(source, b.At, "ONLINE")
			return send(b)
		})
	}
}

// Snapshot under the mutex but never hold it during a database write.
// A failed save is retried on a later tick with the original observation time.
func (m *marketSignals) flush(ctx context.Context, save publishSignal) {
	m.mu.Lock()
	latest := make(map[string]ops.Signal, len(m.latest))
	for key, s := range m.latest {
		latest[key] = s
	}
	m.mu.Unlock()
	// A slow row cannot consume the write budget of the other two sources.
	for _, source := range []string{"binance", "bitstamp", "kraken"} {
		s, ok := latest[source]
		if !ok {
			continue
		}
		c, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		_ = save(c, source+"-market", s)
		cancel()
	}
}

// Start before the first usable book: even a complete outage must be
// observable. Limit the number of buffered samples to one per transport.
func watchPublic(ctx context.Context, mode string, read depthReader, save publishSignal) (depthReader, func()) {
	if mode == synthetic {
		return read, func() {}
	}
	m := &marketSignals{testnet: mode == "testnet", latest: make(map[string]ops.Signal)}
	c, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-c.Done():
				return
			case <-ticker.C:
				m.flush(c, save)
			}
		}
	}()
	return m.wrap(read), func() {
		cancel()
		<-done
		m.flush(context.WithoutCancel(ctx), save)
	}
}
