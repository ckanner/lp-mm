// Package smtp hands transactional mail to one submission server. There is no
// connection without TLS and no other way to send if the server is away.
package smtp

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"net"
	netmail "net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/mail"
)

// ErrConfig never quotes the setting that is wrong.
var ErrConfig = errors.New("mail server configuration is incomplete or unsafe")

// Security names how TLS starts. Any other word is refused.
const (
	Implicit = "tls"      // From the first byte, usually port 465.
	StartTLS = "starttls" // Required before the login, usually port 587.
)

type Config struct {
	ports.Redacted
	Host           string
	Port           int
	Security       string
	Username       string
	Password       ports.Secret
	Sender, Name   string
	Authorities    []byte // PEM. Empty means those of the system.
	ConnectTimeout time.Duration
	Now            func() time.Time
}

type Mailer struct {
	ports.Redacted
	cfg    Config
	tls    *tls.Config
	domain string
}

func New(cfg Config) (*Mailer, error) {
	from, err := netmail.ParseAddress(cfg.Sender)
	if err != nil || from.Address != cfg.Sender || cfg.Host == "" || cfg.Port < 1 || cfg.Port > 65535 || cfg.Security != Implicit && cfg.Security != StartTLS ||
		cfg.Username == "" || cfg.Password.Reveal() == "" || strings.ContainsAny(cfg.Name, "\r\n") || cfg.ConnectTimeout <= 0 || cfg.Now == nil {
		return nil, ErrConfig
	}
	m := &Mailer{cfg: cfg, tls: &tls.Config{MinVersion: tls.VersionTLS12, ServerName: cfg.Host}, domain: cfg.Sender[strings.LastIndex(cfg.Sender, "@")+1:]}
	if len(cfg.Authorities) > 0 {
		m.tls.RootCAs = x509.NewCertPool()
		if !m.tls.RootCAs.AppendCertsFromPEM(cfg.Authorities) {
			return nil, ErrConfig
		}
	}
	return m, nil
}

// Send reports ErrInvalid only after the server has refused this very letter for
// good. Everything else may be sent again under the same number: the Message-ID
// stays, so a mail program can show a repeated letter once.
func (m *Mailer) Send(ctx context.Context, in mail.Message) (mail.Receipt, error) {
	if !in.Valid() {
		return mail.Receipt{}, ports.ErrInvalid
	}
	if err := m.deliver(ctx, in); err != nil {
		return mail.Receipt{}, outcome(ctx, err)
	}
	return mail.Receipt{MessageID: in.MessageID, ProviderRef: m.reference(in), At: m.cfg.Now()}, nil
}

func (m *Mailer) reference(in mail.Message) string { return in.MessageID + "@" + m.domain }

// refused marks a permanent answer about the recipient or the content. The
// answer itself may quote the address and goes nowhere.
type refused struct{}

func (refused) Error() string { return "the server refused the letter" }

func permanent(err error) error {
	if reply, ok := errors.AsType[*textproto.Error](err); ok && reply.Code >= 500 {
		return refused{}
	}
	return err
}

func outcome(ctx context.Context, err error) error {
	reply := (*textproto.Error)(nil)
	timeout := net.Error(nil)
	switch {
	case errors.Is(err, refused{}):
		return ports.ErrInvalid
	case ctx.Err() != nil, errors.As(err, &timeout) && timeout.Timeout():
		return ports.ErrTimeout
	case errors.As(err, &reply):
		return ports.ErrUpstream
	}
	return ports.ErrUnknown
}

func (m *Mailer) connect(ctx context.Context) (*smtp.Client, error) {
	dial, cancel := context.WithTimeout(ctx, m.cfg.ConnectTimeout)
	defer cancel()
	address := net.JoinHostPort(m.cfg.Host, strconv.Itoa(m.cfg.Port))
	var conn net.Conn
	var err error
	if m.cfg.Security == Implicit {
		conn, err = (&tls.Dialer{Config: m.tls}).DialContext(dial, "tcp", address)
	} else {
		conn, err = (&net.Dialer{}).DialContext(dial, "tcp", address)
	}
	if err != nil {
		return nil, err
	}
	// The end of the attempt also ends a conversation that hangs.
	if until, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(until)
	}
	c, err := smtp.NewClient(conn, m.cfg.Host)
	if err != nil {
		_ = conn.Close()
	}
	return c, err
}

func (m *Mailer) deliver(ctx context.Context, in mail.Message) error {
	c, err := m.connect(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if err = c.Hello(m.domain); err != nil {
		return err
	}
	if m.cfg.Security == StartTLS {
		// A server that does not offer it answers with an error here.
		if err = c.StartTLS(m.tls); err != nil {
			return err
		}
	}
	if err = c.Auth(smtp.PlainAuth("", m.cfg.Username, m.cfg.Password.Reveal(), m.cfg.Host)); err != nil {
		return err
	}
	if err = c.Mail(m.cfg.Sender); err != nil {
		return err
	}
	if err = c.Rcpt(in.To.Reveal()); err != nil {
		return permanent(err)
	}
	body, err := c.Data()
	if err != nil {
		return permanent(err)
	}
	if _, err = body.Write(m.compose(in)); err != nil {
		return err
	}
	if err = body.Close(); err != nil {
		return permanent(err)
	}
	// Accepted. A connection that breaks now changes nothing.
	_ = c.Quit()
	return nil
}

func (m *Mailer) compose(in mail.Message) []byte {
	var out bytes.Buffer
	from := netmail.Address{Name: m.cfg.Name, Address: m.cfg.Sender}
	for _, h := range [][2]string{
		{"From", from.String()}, {"To", "<" + in.To.Reveal() + ">"}, {"Subject", mime.QEncoding.Encode("utf-8", in.Subject)},
		{"Date", m.cfg.Now().UTC().Format(time.RFC1123Z)}, {"Message-ID", "<" + m.reference(in) + ">"},
		{"Auto-Submitted", "auto-generated"}, {"MIME-Version", "1.0"}, {"Content-Type", "text/plain; charset=utf-8"}, {"Content-Transfer-Encoding", "base64"},
	} {
		_, _ = fmt.Fprintf(&out, "%s: %s\r\n", h[0], h[1])
	}
	text := base64.StdEncoding.EncodeToString([]byte(in.Body.Reveal()))
	for len(text) > 76 {
		_, _ = fmt.Fprintf(&out, "\r\n%s", text[:76])
		text = text[76:]
	}
	_, _ = fmt.Fprintf(&out, "\r\n%s\r\n", text)
	return out.Bytes()
}
