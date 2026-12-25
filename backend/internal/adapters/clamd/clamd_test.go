package clamd

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports/scan"
)

var scanNow = time.Date(2026, 1, 8, 9, 0, 0, 0, time.UTC)

const engine = "ClamAV 1.4.3/27500/Thu Jan  8 08:00:00 2026"

// daemon speaks the part of the protocol that is used here.
type daemon struct {
	version string
	verdict func(document []byte) string // An empty answer ends the connection.
	hang    bool
	early   bool // Answers before it has read the document.
	some    int  // Answers after so many bytes, and leaves.
	got     chan []byte
}

func (d *daemon) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	word, buf := "", []byte{0}
	for !strings.HasSuffix(word, "\x00") {
		if _, err := conn.Read(buf); err != nil {
			return
		}
		word += string(buf)
	}
	switch word {
	case "zVERSION\x00":
		_, _ = io.WriteString(conn, d.version)
	case "zINSTREAM\x00":
		if d.early {
			_, _ = io.WriteString(conn, d.verdict(nil))
			return
		}
		if d.some > 0 {
			_, _ = io.CopyN(io.Discard, conn, int64(d.some))
			_, _ = io.WriteString(conn, d.verdict(nil))
			return
		}
		var all []byte
		for {
			var size uint32
			if binary.Read(conn, binary.BigEndian, &size) != nil || size > 64<<10 {
				return
			}
			if size == 0 {
				break
			}
			part := make([]byte, size)
			if _, err := io.ReadFull(conn, part); err != nil {
				return
			}
			all = append(all, part...)
		}
		d.got <- all
		if d.hang {
			_, _ = conn.Read(buf)
			return
		}
		_, _ = io.WriteString(conn, d.verdict(all))
	}
}

func run(t *testing.T, ln net.Listener, d *daemon) {
	t.Helper()
	d.got = make(chan []byte, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			d.serve(conn)
		}
	}()
	t.Cleanup(func() { _ = ln.Close(); <-done })
}

// near starts a daemon behind a socket. Its path has to be short.
func near(t *testing.T, d *daemon) Config {
	t.Helper()
	dir, err := os.MkdirTemp("", "clamd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	run(t, ln, d)
	return Config{Address: path, Dial: time.Second, Now: func() time.Time { return scanNow }}
}

func scanner(t *testing.T, cfg Config) *Scanner {
	t.Helper()
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func always(text string) func([]byte) string { return func([]byte) string { return text } }

func TestScan(t *testing.T) {
	d := &daemon{version: engine + "\x00", verdict: func(document []byte) string {
		if bytes.Contains(document, []byte("harmful")) {
			return "stream: Win.Test (EICAR)-1 FOUND\x00"
		}
		return "stream: OK\x00"
	}}
	s := scanner(t, near(t, d))
	for _, size := range []int{0, 1, 64<<10 - 1, 64 << 10, 64<<10 + 1, 5 << 20} {
		plain := make([]byte, size)
		_, _ = rand.Read(plain)
		if got, err := s.Scan(t.Context(), plain); err != nil || got != (scan.Report{Clean: true, By: engine}) || !bytes.Equal(<-d.got, plain) {
			t.Error(size, got, err)
		}
	}
	if got, err := s.Scan(t.Context(), []byte("something harmful")); err != nil || got != (scan.Report{By: engine + " Win.Test _EICAR_-1"}) {
		t.Error(got, err)
	}
}

// Nobody has seen the whole document. That is enough to refuse it, but not to
// let it through.
func TestHalfRead(t *testing.T) {
	for verdict, want := range map[string]scan.Report{"stream: OK": {}, "INSTREAM size limit exceeded. ERROR": {}, "stream: Win.Test FOUND": {By: engine + " Win.Test"}} {
		d := &daemon{version: engine + "\x00", verdict: always(verdict + "\x00"), some: 1000}
		s := scanner(t, near(t, d))
		got, err := s.Scan(t.Context(), make([]byte, 5<<20))
		if got != want || (err == scan.ErrUndecided) != (want == scan.Report{}) {
			t.Error(verdict, got, err)
		}
	}
}

func TestNoVerdict(t *testing.T) {
	ok := always("stream: OK\x00")
	for name, tc := range map[string]struct {
		d    daemon
		want error
	}{
		"no version":     {daemon{verdict: ok}, scan.ErrUnavailable},
		"no signatures":  {daemon{version: "ClamAV 1.4.3\x00", verdict: ok}, scan.ErrUnavailable},
		"another engine": {daemon{version: strings.Replace(engine, "ClamAV", "Other", 1) + "\x00", verdict: ok}, scan.ErrUnavailable},
		"no date":        {daemon{version: "ClamAV 1.4.3/27500/today\x00", verdict: ok}, scan.ErrUnavailable},
		"old signatures": {daemon{version: "ClamAV 1.4.3/27400/Wed Dec 31 17:59:59 2025\x00", verdict: ok}, scan.ErrUnavailable},
		"of tomorrow":    {daemon{version: "ClamAV 1.4.3/27600/Fri Jan  9 00:00:01 2026\x00", verdict: ok}, scan.ErrUnavailable},
		"unended":        {daemon{version: engine, verdict: ok}, scan.ErrUnavailable},
		"endless":        {daemon{version: strings.Repeat("a", 2000) + "\x00", verdict: ok}, scan.ErrUnavailable},
		"broken off":     {daemon{version: engine + "\x00", verdict: always("")}, scan.ErrUndecided},
		"half a verdict": {daemon{version: engine + "\x00", verdict: always("stream: OK")}, scan.ErrUndecided},
		"too large":      {daemon{version: engine + "\x00", verdict: always("INSTREAM size limit exceeded. ERROR\x00")}, scan.ErrUndecided},
		"failed":         {daemon{version: engine + "\x00", verdict: always("stream: Can't allocate memory ERROR\x00")}, scan.ErrUndecided},
		"something else": {daemon{version: engine + "\x00", verdict: always("OK\x00")}, scan.ErrUndecided},
		"odd finding":    {daemon{version: engine + "\x00", verdict: always("OK FOUND\x00")}, scan.ErrUndecided},
		"early":          {daemon{version: engine + "\x00", verdict: always("INSTREAM size limit exceeded. ERROR\x00"), early: true}, scan.ErrUndecided},
	} {
		if got, err := scanner(t, near(t, &tc.d)).Scan(t.Context(), []byte("a")); got != (scan.Report{}) || err != tc.want {
			t.Error(name, got, err)
		}
	}
	// A week, and the zone that the daemon does not name.
	last := &daemon{version: "ClamAV 1.4.3/27400/Wed Dec 31 18:00:01 2025\x00", verdict: ok}
	if got, err := scanner(t, near(t, last)).Scan(t.Context(), nil); err != nil || !got.Clean {
		t.Error(err)
	}
	// Nobody waits longer than the caller.
	hung := scanner(t, near(t, &daemon{version: engine + "\x00", verdict: ok, hang: true}))
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if got, err := hung.Scan(ctx, []byte("a")); got != (scan.Report{}) || err != scan.ErrUndecided {
		t.Error("hung", err)
	}
	if _, err := hung.Scan(ctx, []byte("a")); err != scan.ErrUnavailable {
		t.Error("too late", err)
	}
	// The daemon ends between the two questions.
	calls := 0
	gone := scanner(t, near(t, &daemon{version: engine + "\x00", verdict: ok}))
	reach := gone.dial
	gone.dial = func(ctx context.Context) (net.Conn, error) {
		if calls++; calls > 1 {
			return nil, io.EOF
		}
		return reach(ctx)
	}
	if _, err := gone.Scan(t.Context(), []byte("a")); err != scan.ErrUnavailable {
		t.Error("gone", err)
	}
}

func TestRemote(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	run(t, tls.NewListener(ln, &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}),
		&daemon{version: engine + "\x00", verdict: always("stream: OK\x00")})
	cfg := Config{Address: ln.Addr().String(), Authorities: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), Dial: time.Second, Now: func() time.Time { return scanNow }}
	if got, err := scanner(t, cfg).Scan(t.Context(), []byte("a")); err != nil || !got.Clean {
		t.Error(err)
	}
	// Whoever cannot prove its name gets no document.
	cfg.Authorities = nil
	if _, err := scanner(t, cfg).Scan(t.Context(), []byte("a")); err != scan.ErrUnavailable {
		t.Error("trusted a stranger", err)
	}
}

func TestConfig(t *testing.T) {
	good := Config{Address: "/run/clamd.sock", Dial: time.Second, Now: time.Now}
	for name, change := range map[string]func(*Config){
		"no address": func(c *Config) { c.Address = "" }, "relative": func(c *Config) { c.Address = "clamd.sock" }, "no host": func(c *Config) { c.Address = ":3310" }, "no port": func(c *Config) { c.Address = "host:" },
		"no time": func(c *Config) { c.Dial = 0 }, "no clock": func(c *Config) { c.Now = nil }, "authority of a socket": func(c *Config) { c.Authorities = []byte("a") },
		"bad authority": func(c *Config) { c.Address, c.Authorities = "host:3310", []byte("a") },
	} {
		cfg := good
		change(&cfg)
		if s, err := New(cfg); s != nil || err != ErrConfig {
			t.Error("accepted", name)
		}
	}
	scanner(t, good)
}
