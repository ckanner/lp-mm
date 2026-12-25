//go:build integration

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestProcess exercises a separately built binary. It is excluded from unit
// coverage and uses only loopback listeners, never the configured HTTP proxy.
func TestProcess(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "lpmm")
	build := exec.CommandContext(t.Context(), "go", "build", "-mod=readonly", "-o", bin, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}

	t.Run("malformed feature switch", func(t *testing.T) {
		for _, args := range [][]string{nil, {"-local-demo"}, {"-runtime", t.TempDir(), "-action", "wallet"}} {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			cmd := exec.CommandContext(ctx, bin, args...)
			cmd.Env = append(os.Environ(), "LPMM_ENABLE_OTC_DESK=canary")
			out, err := cmd.CombinedOutput()
			cancel()
			var status *exec.ExitError
			if !errors.As(err, &status) || status.ExitCode() != 1 || !bytes.Contains(out, []byte("LPMM_ENABLE_OTC_DESK")) || bytes.Contains(out, []byte("canary")) {
				t.Fatalf("switch accepted %v: %v\n%s", args, err, out)
			}
		}
	})

	// What is built without the tag has no simulated venue and says so.
	t.Run("simulated venue", func(t *testing.T) {
		for _, args := range [][]string{{"-local-demo"}, {"-runtime", t.TempDir(), "-action", "worker", "-market", "synthetic"},
			{"-runtime", t.TempDir(), "-action", "serve", "-market", "synthetic"}} {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
			cancel()
			var status *exec.ExitError
			if !errors.As(err, &status) || status.ExitCode() != 1 || !strings.HasSuffix(string(out), "lpmm: 本程序不含模拟场所，拒绝启动。本地演示和编排请用 scripts/local_demo.py 或 scripts/services.py 构建的测试程序\n") {
				t.Fatalf("simulated venue %v: %v\n%s", args, err, out)
			}
		}
	})

	t.Run("occupied operations port", func(t *testing.T) {
		p, o := reserve(t), reserve(t)
		platform, ops := p.Addr().String(), o.Addr().String()
		mustClose(t, p)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, bin, "-platform", platform, "-ops", ops).CombinedOutput()
		var status *exec.ExitError
		if !errors.As(err, &status) || status.ExitCode() != 1 || !bytes.Contains(out, []byte("运营监听失败")) {
			t.Fatalf("expected ops bind failure: %v\n%s", err, out)
		}
		checkReleased(t, platform)
	})

	for _, sig := range []os.Signal{syscall.SIGTERM, os.Interrupt} {
		t.Run(sig.String(), func(t *testing.T) {
			p, o := reserve(t), reserve(t)
			platform, ops := p.Addr().String(), o.Addr().String()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bin, "-platform", platform, "-ops", ops)
			var out bytes.Buffer
			cmd.Stderr, cmd.Stdout = &out, &out
			mustClose(t, p)
			mustClose(t, o)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				}
				if t.Failed() {
					t.Log(out.String())
				}
			}()
			client := &http.Client{
				Timeout:       2 * time.Second,
				Transport:     &http.Transport{DisableKeepAlives: true},
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			}
			waitStatus(t, client, platform, "/healthz", http.StatusOK)
			waitStatus(t, client, ops, "/ops/healthz", http.StatusOK)
			waitStatus(t, client, platform, "/ops/healthz", http.StatusNotFound)
			waitStatus(t, client, ops, "/healthz", http.StatusNotFound)

			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err != nil {
				t.Fatalf("shutdown: %v", err)
			}
			checkReleased(t, platform)
			checkReleased(t, ops)
		})
	}
}

func reserve(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

func checkReleased(t *testing.T, addr string) {
	t.Helper()
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		t.Fatalf("port %s not released: %v", addr, err)
	}
	mustClose(t, ln)
}

func mustClose(t *testing.T, c io.Closer) {
	t.Helper()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}

func waitStatus(t *testing.T, client *http.Client, addr, path string, status int) {
	t.Helper()
	url := "http://" + addr + path
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for {
		res, err := client.Do(req)
		if err == nil {
			body, readErr := io.ReadAll(res.Body)
			mustClose(t, res.Body)
			if readErr != nil || res.StatusCode != status || (status == http.StatusOK && strings.TrimSpace(string(body)) != "{\"status\":\"ok\"}") {
				t.Fatalf("%s expected %d got %d %q (%v)", url, status, res.StatusCode, body, readErr)
			}
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("startup %s: %v", url, err)
		case <-tick.C:
		}
	}
}
