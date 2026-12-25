// Package clamd asks a ClamAV daemon of our own about a document. The document
// leaves this process in plain text, so there are two ways to the daemon only: a
// socket of this host, or TLS.
package clamd

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"path/filepath"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports/scan"
)

// ErrConfig never quotes the setting that is wrong.
var ErrConfig = errors.New("document scanner configuration is incomplete or unsafe")

const (
	piece  = 64 << 10
	reply  = 1 << 10 // Longer than any answer of the daemon.
	oldest = 7 * 24 * time.Hour
	// The daemon writes the date in its own zone and does not name it.
	zones = 15 * time.Hour
)

type Config struct {
	// Address is the absolute path of a socket, or a host and port behind TLS.
	Address     string
	Authorities []byte // PEM, for TLS only. Empty means those of the system.
	Dial        time.Duration
	Now         func() time.Time
}

type Scanner struct {
	dial func(context.Context) (net.Conn, error)
	wait time.Duration
	now  func() time.Time
}

func New(cfg Config) (*Scanner, error) {
	if cfg.Dial <= 0 || cfg.Now == nil {
		return nil, ErrConfig
	}
	s := &Scanner{wait: cfg.Dial, now: cfg.Now}
	if filepath.IsAbs(cfg.Address) {
		if len(cfg.Authorities) > 0 {
			return nil, ErrConfig
		}
		s.dial = func(ctx context.Context) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", cfg.Address)
		}
		return s, nil
	}
	host, port, err := net.SplitHostPort(cfg.Address)
	if err != nil || host == "" || port == "" {
		return nil, ErrConfig
	}
	trust := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
	if len(cfg.Authorities) > 0 {
		trust.RootCAs = x509.NewCertPool()
		if !trust.RootCAs.AppendCertsFromPEM(cfg.Authorities) {
			return nil, ErrConfig
		}
	}
	s.dial = func(ctx context.Context) (net.Conn, error) {
		return (&tls.Dialer{Config: trust}).DialContext(ctx, "tcp", cfg.Address)
	}
	return s, nil
}

// Scan first asks for the version. Signatures of last week do not know what is
// going around now, so an engine without fresh ones is no scanner.
func (s *Scanner) Scan(ctx context.Context, plain []byte) (scan.Report, error) {
	engine, err := s.ask(ctx, func(out io.Writer) error { return write(out, "zVERSION\x00") })
	if err != nil || !s.fresh(engine) {
		return scan.Report{}, scan.ErrUnavailable
	}
	entered, whole := false, false
	verdict, err := s.ask(ctx, func(out io.Writer) error {
		entered = true
		err := stream(out, plain)
		whole = err == nil
		return err
	})
	if err != nil && !entered {
		return scan.Report{}, scan.ErrUnavailable
	}
	found, bad := strings.CutSuffix(verdict, " FOUND")
	switch {
	case err != nil:
		return scan.Report{}, scan.ErrUndecided
	case verdict == "stream: OK" && whole: // Nothing good is known of half a document.
		return scan.Report{Clean: true, By: scan.Label(engine)}, nil
	case bad && strings.HasPrefix(found, "stream: "):
		return scan.Report{By: scan.Label(engine + " " + strings.TrimPrefix(found, "stream: "))}, nil
	}
	return scan.Report{}, scan.ErrUndecided
}

func write(out io.Writer, text string) error {
	_, err := io.WriteString(out, text)
	return err
}

// stream sends pieces with their length in front. An empty one is the end.
func stream(to io.Writer, plain []byte) error {
	out := bufio.NewWriterSize(to, piece+4)
	_, _ = out.WriteString("zINSTREAM\x00")
	for {
		part := plain[:min(piece, len(plain))]
		plain = plain[len(part):]
		_ = binary.Write(out, binary.BigEndian, uint32(len(part)))
		_, _ = out.Write(part)
		if len(part) == 0 {
			return out.Flush() // Reports also what has failed before.
		}
	}
}

// ask opens a connection for one question. The daemon ends its answer with a zero
// byte and then the connection.
func (s *Scanner) ask(ctx context.Context, say func(io.Writer) error) (string, error) {
	soon, cancel := context.WithTimeout(ctx, s.wait)
	defer cancel()
	conn, err := s.dial(soon)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	// The end of the attempt also ends a conversation that hangs.
	defer context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })()
	// A daemon that refuses a document may answer before it has read all of it.
	wrote := say(conn)
	text, err := bufio.NewReader(io.LimitReader(conn, reply)).ReadString(0)
	if err != nil {
		return "", errors.Join(wrote, err)
	}
	return strings.TrimSpace(strings.TrimSuffix(text, "\x00")), nil
}

// fresh reads "ClamAV 1.4.3/27500/Tue Dec 23 09:00:00 2025". A daemon that has not
// loaded any signatures names the engine alone.
func (s *Scanner) fresh(engine string) bool {
	parts := strings.SplitN(engine, "/", 3)
	if len(parts) != 3 || !strings.HasPrefix(engine, "ClamAV ") {
		return false
	}
	at, err := time.Parse(time.ANSIC, parts[2])
	age := s.now().Sub(at)
	return err == nil && age > -zones && age < oldest+zones
}
