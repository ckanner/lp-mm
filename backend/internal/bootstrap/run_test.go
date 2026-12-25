package bootstrap

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/app/server"
)

var valid = Config{Platform: "127.0.0.1:8080", Ops: "[::1]:8081"}

func TestBindPolicy(t *testing.T) {
	for _, cfg := range []Config{
		{}, {Platform: "127.0.0.1:80", Ops: "0.0.0.0:8000"}, {Platform: "localhost:8080", Ops: valid.Ops},
		{Platform: "127.0.0.1:0", Ops: valid.Ops}, {Platform: valid.Platform, Ops: "[::1]:8080"},
		{Platform: valid.Platform, Ops: "[::1%lo0]:8081"},
	} {
		if err := Run(t.Context(), cfg); err == nil {
			t.Fatalf("invalid policy accepted %+v", cfg)
		}
	}
}

// A deterministic, inert listener for startup, cancellation and rollback tests.
type listener struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	closed  atomic.Bool
	err     error
}

func newListener() *listener {
	return &listener{entered: make(chan struct{}), release: make(chan struct{})}
}
func (l *listener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080} }
func (l *listener) Accept() (net.Conn, error) {
	close(l.entered)
	<-l.release
	if l.err != nil {
		return nil, l.err
	}
	return nil, net.ErrClosed
}
func (l *listener) Close() error {
	l.closed.Store(true)
	l.once.Do(func() { close(l.release) })
	return nil
}

func TestCanceledBeforeBind(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := run(ctx, valid, func(string, string) (net.Listener, error) { t.Fatal("bind after cancellation"); return nil, nil }); err != nil {
		t.Fatal(err)
	}
}

func TestBindRollback(t *testing.T) {
	for _, addr := range []string{valid.Platform, valid.Ops} {
		l := newListener()
		bindErr := errors.New("address in use")
		err := run(t.Context(), valid, func(network, address string) (net.Listener, error) {
			if network != "tcp" {
				t.Fatal(network)
			}
			if address == addr {
				return nil, bindErr
			}
			return l, nil
		})
		if !errors.Is(err, bindErr) || l.closed.Load() != (addr == valid.Ops) {
			t.Fatalf("bind %s failed: %v, closed %t", addr, err, l.closed.Load())
		}
		select {
		case <-l.entered:
			t.Fatal("served before both binds succeeded")
		default:
		}
	}
}

// A route table that cannot be built releases both addresses before anything is served.
func TestRoutesRollback(t *testing.T) {
	p, o := newListener(), newListener()
	err := pair(t.Context(), valid, func(_, address string) (net.Listener, error) {
		if address == valid.Ops {
			return o, nil
		}
		return p, nil
	}, func(net.Listener, net.Listener) (*server.Hertz, *server.Hertz, error) { return nil, nil, errStep })
	if !errors.Is(err, errStep) || !p.closed.Load() || !o.closed.Load() {
		t.Fatal("kept a listener without routes", err)
	}
}

func TestDualLifecycle(t *testing.T) {
	for _, name := range []string{"cancel", "early cancel", "accept failure", "unexpected close"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			p, o := newListener(), newListener()
			if name == "accept failure" {
				p.err = errors.New("accept failure")
			}

			result := make(chan error, 1)
			go func() {
				result <- run(ctx, valid, func(_, address string) (net.Listener, error) {
					if address == valid.Platform {
						return p, nil
					}
					if name == "early cancel" {
						cancel()
					}
					return o, nil
				})
			}()
			timer := time.NewTimer(3 * time.Second)
			defer timer.Stop()
			if name != "early cancel" {
				for _, l := range []*listener{p, o} {
					select {
					case <-l.entered:
					case <-timer.C:
						t.Fatal("listener did not start")
					}
				}
			}
			if name == "cancel" {
				cancel()
				cancel()
			} else if name != "early cancel" {
				_ = p.Close()
			}
			select {
			case err := <-result:
				if name == "cancel" || name == "early cancel" {
					if err != nil {
						t.Fatalf("cancel: %v", err)
					}
				} else if err == nil || (p.err != nil && !errors.Is(err, p.err)) {
					t.Fatalf("lost error %v", err)
				}
				if !p.closed.Load() || !o.closed.Load() {
					t.Fatal("listener leak")
				}
			case <-timer.C:
				t.Fatal("shutdown deadline")
			}
		})
	}
}
