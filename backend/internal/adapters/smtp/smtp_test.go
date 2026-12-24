package smtp

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	netmail "net/mail"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/mail"
)

var sentAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// server is one mail server on a loopback port. say replaces the answer to a
// command, and hangs or breaks the connection if the answer is empty.
type server struct {
	t         *testing.T
	ln        net.Listener
	tls       *tls.Config
	authority []byte
	starttls  bool
	say       map[string]string
	hang      bool
	commands  chan string
	letters   chan string
	done      chan struct{}
}

func listen(t *testing.T, implicit bool, say map[string]string) *server {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	s := &server{t: t, starttls: !implicit, say: say, commands: make(chan string, 64), letters: make(chan string, 4), authority: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		tls: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}}
	if s.ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	if implicit {
		s.ln = tls.NewListener(s.ln, s.tls)
	}
	s.done = make(chan struct{})
	go func() {
		defer close(s.done)
		for {
			conn, err := s.ln.Accept()
			if err != nil {
				return
			}
			s.serve(conn)
		}
	}()
	t.Cleanup(func() { _ = s.ln.Close(); <-s.done })
	return s
}

func (s *server) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	in := bufio.NewReader(conn)
	reply := func(verb, usual string) bool {
		text, changed := s.say[verb]
		if !changed {
			text = usual
		}
		if text == "" {
			if s.hang {
				_, _ = in.ReadString(0)
			}
			return false
		}
		_, err := io.WriteString(conn, text+"\r\n")
		return err == nil
	}
	if !reply("hello", "220 ready") {
		return
	}
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		s.commands <- strings.TrimSpace(line)
		verb, _, _ := strings.Cut(strings.TrimSpace(line), " ")
		usual := map[string]string{"EHLO": "250-here\r\n250 AUTH PLAIN", "STARTTLS": "220 go", "AUTH": "235 in", "MAIL": "250 ok", "RCPT": "250 ok", "DATA": "354 go", "QUIT": "221 bye"}[verb]
		if verb == "EHLO" && s.starttls {
			usual = "250-here\r\n250-STARTTLS\r\n250 AUTH PLAIN"
		}
		if !reply(verb, usual) {
			return
		}
		switch verb {
		case "STARTTLS":
			conn = tls.Server(conn, s.tls)
			in = bufio.NewReader(conn)
		case "DATA":
			var body strings.Builder
			for {
				line, err := in.ReadString('\n')
				if err != nil {
					return
				}
				if line == ".\r\n" {
					break
				}
				body.WriteString(line)
			}
			s.letters <- body.String()
			if !reply("sent", "250 queued") {
				return
			}
		case "QUIT":
			return
		}
	}
}

func (s *server) config() Config {
	host := s.ln.Addr().(*net.TCPAddr)
	security := Implicit
	if s.starttls {
		security = StartTLS
	}
	return Config{Host: "127.0.0.1", Port: host.Port, Security: security, Username: "sender", Password: ports.NewSecret("mail password"), Sender: "no-reply@example.test", Name: "示例",
		Authorities: s.authority, ConnectTimeout: 5 * time.Second, Now: func() time.Time { return sentAt }}
}

func letter() mail.Message {
	return mail.Message{MessageID: "M1", Template: "mail.verifyEmail", To: ports.NewSecret("person@example.test"), Subject: "验证您的邮箱",
		Body: ports.NewSecret("请打开链接 https://wallet.example.test/app#/verify-email?token=" + strings.Repeat("a", 43) + " 。")}
}

func send(t *testing.T, cfg Config, limit time.Duration) (mail.Receipt, error) {
	t.Helper()
	m, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	return m.Send(ctx, letter())
}

func TestSend(t *testing.T) {
	for _, implicit := range []bool{true, false} {
		s := listen(t, implicit, nil)
		got, err := send(t, s.config(), 5*time.Second)
		if err != nil || got != (mail.Receipt{MessageID: "M1", ProviderRef: "M1@example.test", At: sentAt}) {
			t.Fatal(implicit, got, err)
		}
		parsed, err := netmail.ReadMessage(strings.NewReader(<-s.letters))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, parsed.Body))
		if err != nil || string(body) != letter().Body.Reveal() {
			t.Error("wrong text", err)
		}
		from, err := parsed.Header.AddressList("From")
		if err != nil || from[0].Name != "示例" || from[0].Address != "no-reply@example.test" {
			t.Error("wrong sender", err)
		}
		at, err := parsed.Header.Date()
		if err != nil || !at.Equal(sentAt) || parsed.Header.Get("Message-ID") != "<M1@example.test>" || parsed.Header.Get("To") != "<person@example.test>" ||
			parsed.Header.Get("Auto-Submitted") != "auto-generated" || !strings.HasPrefix(parsed.Header.Get("Subject"), "=?utf-8?q?") {
			t.Error("wrong header", err)
		}
	}
}

// The password and the letter never travel before TLS.
func TestNoPlainText(t *testing.T) {
	bare := listen(t, false, map[string]string{"EHLO": "250-here\r\n250 AUTH PLAIN", "STARTTLS": "502 unknown command"})
	stranger := listen(t, false, nil)
	trusting := stranger.config()
	trusting.Authorities = listen(t, false, nil).authority
	unknown := listen(t, true, nil)
	public := unknown.config()
	public.Authorities = nil
	renamed := listen(t, true, nil)
	other := renamed.config()
	other.Host = "localhost"
	for name, c := range map[string]struct {
		s    *server
		cfg  Config
		want error
	}{"no STARTTLS": {bare, bare.config(), ports.ErrUpstream}, "another authority": {stranger, trusting, ports.ErrUnknown}, "unknown authority": {unknown, public, ports.ErrUnknown},
		"another name": {renamed, other, ports.ErrUnknown}} {
		if _, err := send(t, c.cfg, 5*time.Second); !errors.Is(err, c.want) {
			t.Error(name, err)
		}
		_ = c.s.ln.Close()
		<-c.s.done
		close(c.s.commands)
		for line := range c.s.commands {
			if verb, _, _ := strings.Cut(line, " "); verb != "EHLO" && verb != "STARTTLS" && verb != "QUIT" {
				t.Error(name, "sent", verb)
			}
		}
	}
}

func TestOutcomes(t *testing.T) {
	for name, c := range map[string]struct {
		say  map[string]string
		want error
	}{
		"busy at first":         {map[string]string{"hello": "421 later"}, ports.ErrUpstream},
		"greeting refused":      {map[string]string{"EHLO": "554 no", "HELO": "554 no"}, ports.ErrUpstream},
		"password refused":      {map[string]string{"AUTH": "535 no"}, ports.ErrUpstream},
		"sender refused":        {map[string]string{"MAIL": "550 no"}, ports.ErrUpstream},
		"recipient refused":     {map[string]string{"RCPT": "550 person@example.test unknown"}, ports.ErrInvalid},
		"recipient later":       {map[string]string{"RCPT": "451 later"}, ports.ErrUpstream},
		"content not wanted":    {map[string]string{"DATA": "554 no"}, ports.ErrInvalid},
		"content refused":       {map[string]string{"sent": "554 person@example.test spam"}, ports.ErrInvalid},
		"content later":         {map[string]string{"sent": "452 full"}, ports.ErrUpstream},
		"broken after the text": {map[string]string{"sent": ""}, ports.ErrUnknown},
		"broken before":         {map[string]string{"RCPT": ""}, ports.ErrUnknown},
	} {
		s := listen(t, true, c.say)
		got, err := send(t, s.config(), 5*time.Second)
		if !errors.Is(err, c.want) || got != (mail.Receipt{}) || c.want == ports.ErrUnknown && (errors.Is(err, ports.ErrUpstream) || errors.Is(err, ports.ErrTimeout)) {
			t.Error(name, err)
		}
		if text := fmt.Sprint(err); strings.Contains(text, "person") {
			t.Error(name, "quotes the address")
		}
	}
	s := listen(t, true, map[string]string{"QUIT": ""})
	if _, err := send(t, s.config(), 5*time.Second); err != nil {
		t.Error("lost an accepted letter", err)
	}
	s = listen(t, true, map[string]string{"sent": ""})
	s.hang = true
	started := time.Now()
	if _, err := send(t, s.config(), 300*time.Millisecond); !errors.Is(err, ports.ErrTimeout) || time.Since(started) > 5*time.Second {
		t.Error("no limit", err)
	}
	_ = s.ln.Close()
	if _, err := send(t, s.config(), 5*time.Second); !errors.Is(err, ports.ErrUnknown) || errors.Is(err, ports.ErrInvalid) {
		t.Error("nobody there", err)
	}
	m, _ := New(s.config())
	if _, err := m.Send(t.Context(), mail.Message{}); err != ports.ErrInvalid {
		t.Error("sent an empty letter", err)
	}
	if err := outcome(t.Context(), &net.DNSError{IsTimeout: true}); err != ports.ErrTimeout {
		t.Error(err)
	}
	if text := (refused{}).Error(); text != "the server refused the letter" {
		t.Error(text)
	}
}

// failing breaks while the text is written.
func TestBrokenWrite(t *testing.T) {
	s := listen(t, true, nil)
	m, err := New(s.config())
	if err != nil {
		t.Fatal(err)
	}
	in := letter()
	in.Body = ports.NewSecret(strings.Repeat("long text ", 4<<20))
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err = m.Send(ctx, in); !errors.Is(err, ports.ErrUnknown) {
		t.Fatal(err)
	}
}

func TestConfig(t *testing.T) {
	s := listen(t, true, nil)
	for name, change := range map[string]func(*Config){
		"sender": func(c *Config) { c.Sender = "nobody" }, "named sender": func(c *Config) { c.Sender = "Name <no-reply@example.test>" }, "host": func(c *Config) { c.Host = "" },
		"port": func(c *Config) { c.Port = 0 }, "large port": func(c *Config) { c.Port = 65536 }, "security": func(c *Config) { c.Security = "none" },
		"username": func(c *Config) { c.Username = "" }, "password": func(c *Config) { c.Password = ports.Secret{} }, "name": func(c *Config) { c.Name = "a\r\nBcc: b" },
		"timeout": func(c *Config) { c.ConnectTimeout = 0 }, "clock": func(c *Config) { c.Now = nil }, "authority": func(c *Config) { c.Authorities = []byte("text") },
	} {
		cfg := s.config()
		change(&cfg)
		if _, err := New(cfg); err != ErrConfig {
			t.Error("accepted", name, err)
		}
	}
	m, err := New(s.config())
	if err != nil || strings.Contains(fmt.Sprintf("%v %+v %#v", m, s.config(), s.config()), "password") {
		t.Error("shows its password", err)
	}
}
