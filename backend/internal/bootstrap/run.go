// Package bootstrap assembles the two local HTTP listeners and owns their lifetime.
package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"sync"
	"time"

	"github.com/cloudwego/hertz/pkg/app/server"
	"golang.org/x/sync/errgroup"

	"github.com/ckanner/lp-mm/backend/internal/adapters/httpapi"
)

type Config struct {
	Platform  string
	Ops       string
	LocalDemo bool
}

// Run returns only after both listeners have stopped. Neither may serve
// until both addresses have been validated and successfully bound. Without
// a runtime this serves liveness only, whatever the feature switches say.
func Run(ctx context.Context, cfg Config) error {
	enabled, err := readFeatures(os.Environ())
	if err != nil {
		return err
	}
	if cfg.LocalDemo {
		if !syntheticMode() {
			return errIsolation
		}
		enabled.announce()
		return localBootstrap(ctx, cfg, enabled)
	}
	return run(ctx, cfg, net.Listen)
}

func run(ctx context.Context, cfg Config, listen func(string, string) (net.Listener, error)) error {
	return pair(ctx, cfg, listen, func(p, o net.Listener) (*server.Hertz, *server.Hertz, error) {
		return httpapi.Platform(p), httpapi.Operations(o), nil
	})
}

// Both route tables must be valid before either site can accept a request.
func pair(ctx context.Context, cfg Config, listen func(string, string) (net.Listener, error), bind func(net.Listener, net.Listener) (*server.Hertz, *server.Hertz, error)) error {
	var port uint16
	for _, addr := range []string{cfg.Platform, cfg.Ops} {
		ap, err := netip.ParseAddrPort(addr)
		if err != nil || !ap.Addr().IsLoopback() || ap.Addr().Zone() != "" || ap.Port() == 0 {
			return errors.New("仅允许回环 IP 和非零端口")
		}
		if ap.Port() == port {
			return errors.New("平台与运营端口必须不同")
		}
		port = ap.Port()
	}

	if ctx.Err() != nil {
		return nil
	}
	platform, err := listen("tcp", cfg.Platform)
	if err != nil {
		return fmt.Errorf("平台监听失败: %w", err)
	}
	ops, err := listen("tcp", cfg.Ops)
	if err != nil {
		return errors.Join(fmt.Errorf("运营监听失败: %w", err), platform.Close())
	}

	pReady, oReady := make(chan struct{}), make(chan struct{})
	p, o, err := bind(startupListener{platform, sync.OnceFunc(func() { close(pReady) })}, startupListener{ops, sync.OnceFunc(func() { close(oReady) })})
	if err != nil {
		return errors.Join(err, platform.Close(), ops.Close())
	}
	group, ctx := errgroup.WithContext(ctx)
	group.Go(func() error { return serve(ctx, platform, p, pReady) })
	group.Go(func() error { return serve(ctx, ops, o, oReady) })
	return group.Wait()
}

type startupListener struct {
	net.Listener
	ready func()
}

func (l startupListener) Accept() (net.Conn, error) {
	l.ready()
	return l.Listener.Accept()
}

func serve(ctx context.Context, ln net.Listener, h *server.Hertz, started <-chan struct{}) error {
	// Hertz closes ln during Shutdown. Also release it on early Run errors.
	defer func() { _ = ln.Close() }()
	// Calling Shutdown before Hertz marks itself running can leave Run
	// blocked in Accept. Even an early signal waits for the first Accept.
	done := make(chan error, 1)
	go func() { done <- h.Run() }()

	var stop <-chan struct{}
	for {
		select {
		case <-started:
			started = nil
			stop = ctx.Done()
		case err := <-done:
			return errors.Join(fmt.Errorf("监听 %s 意外结束", ln.Addr()), err)
		case <-stop:
			// The shutdown budget starts at cancellation, independently
			// of the canceled run context. Keep it below Hertz's own limit.
			grace, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return errors.Join(h.Shutdown(grace), <-done, grace.Err())
		}
	}
}
