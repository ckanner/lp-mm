// Package s3store keeps sealed documents in one S3 bucket. It signs with the
// credentials it is given and looks for no others: neither the environment nor
// the metadata of the host is ever asked.
package s3store

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/xml"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
)

// ErrConfig never quotes the setting that is wrong.
var ErrConfig = errors.New("document store configuration is incomplete or unsafe")

const (
	page    = 1000
	listing = 4 << 20 // Far more than one page of names needs.
)

type Config struct {
	ports.Redacted
	// Endpoint is the address of the bucket itself, https and nothing else.
	Endpoint, Region string
	Access, Secret   ports.Secret
	Authorities      []byte // PEM. Empty means those of the system.
	Largest          int    // Of a sealed object, in bytes.
	Now              func() time.Time
}

type Store struct {
	ports.Redacted
	bucket  url.URL
	signer  signer
	largest int
	now     func() time.Time
	client  *http.Client
}

func New(cfg Config) (*Store, error) {
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || cfg.Endpoint != "https://"+u.Host || cfg.Region == "" || strings.ContainsAny(cfg.Region, "/\r\n ") ||
		cfg.Access.Reveal() == "" || cfg.Secret.Reveal() == "" || cfg.Largest < 1 || cfg.Now == nil {
		return nil, ErrConfig
	}
	trust := &tls.Config{MinVersion: tls.VersionTLS12}
	if len(cfg.Authorities) > 0 {
		trust.RootCAs = x509.NewCertPool()
		if !trust.RootCAs.AppendCertsFromPEM(cfg.Authorities) {
			return nil, ErrConfig
		}
	}
	// The endpoint is final: no proxy of the environment and no redirect.
	return &Store{bucket: *u, signer: signer{cfg.Access.Reveal(), cfg.Secret.Reveal(), cfg.Region}, largest: cfg.Largest, now: cfg.Now, client: &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{TLSClientConfig: trust, DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext, TLSHandshakeTimeout: 5 * time.Second,
			MaxIdleConns: 4, MaxConnsPerHost: 8, IdleConnTimeout: 5 * time.Second, DisableCompression: true},
	}}, nil
}

// call sends one signed request. The answer is an error, or a body of at most so
// many bytes.
func (s *Store) call(ctx context.Context, method, path string, query url.Values, body []byte, most int) ([]byte, error) {
	target := s.bucket
	target.Path, target.RawQuery = path, question(query)
	req, err := http.NewRequestWithContext(ctx, method, target.String(), bytes.NewReader(body))
	if err != nil {
		return nil, ports.ErrInvalid
	}
	s.signer.sign(req, body, s.now())
	res, err := s.client.Do(req)
	if err != nil {
		return nil, silent(ctx, err)
	}
	defer func() { _ = res.Body.Close() }()
	switch code := res.StatusCode; {
	case code == http.StatusNotFound:
		return nil, gone(res.Body)
	case code == http.StatusForbidden || code == http.StatusUnauthorized:
		return nil, docstore.ErrDenied
	case code != http.StatusOK && code != http.StatusNoContent:
		return nil, ports.ErrUpstream
	}
	out, err := io.ReadAll(io.LimitReader(res.Body, int64(most)+1))
	if err != nil {
		return nil, silent(ctx, err)
	}
	if len(out) > most {
		return nil, ports.ErrUpstream
	}
	return out, nil
}

// gone tells an object that is not there from a bucket that is not there. The second is
// about the configuration, and would make every object look lost.
func gone(body io.Reader) error {
	var why struct{ Code string }
	if xml.NewDecoder(io.LimitReader(body, listing)).Decode(&why) == nil && why.Code == "NoSuchBucket" {
		return docstore.ErrDenied
	}
	return docstore.ErrMissing
}

// silent drops the text of a broken connection, which names the bucket.
func silent(ctx context.Context, err error) error {
	timeout := net.Error(nil)
	if ctx.Err() != nil || errors.As(err, &timeout) && timeout.Timeout() {
		return ports.ErrTimeout
	}
	return ports.ErrUnknown
}

func path(area docstore.Area, name string) string { return "/" + string(area) + "/" + name }

func (s *Store) Put(ctx context.Context, area docstore.Area, name string, sealed []byte) error {
	if err := docstore.Check(area, name); err != nil || len(sealed) == 0 || len(sealed) > s.largest {
		return ports.ErrInvalid
	}
	_, err := s.call(ctx, http.MethodPut, path(area, name), nil, sealed, listing)
	return err
}

func (s *Store) Get(ctx context.Context, area docstore.Area, name string) ([]byte, error) {
	if err := docstore.Check(area, name); err != nil {
		return nil, err
	}
	return s.call(ctx, http.MethodGet, path(area, name), nil, nil, s.largest)
}

func (s *Store) Delete(ctx context.Context, area docstore.Area, name string) error {
	if err := docstore.Check(area, name); err != nil {
		return err
	}
	if _, err := s.call(ctx, http.MethodDelete, path(area, name), nil, nil, listing); !errors.Is(err, docstore.ErrMissing) {
		return err
	}
	return nil
}

func (s *Store) List(ctx context.Context, area docstore.Area, after string) ([]docstore.Entry, error) {
	// Any object of ours checks the area.
	if err := docstore.Check(area, "a"); err != nil {
		return nil, err
	}
	folder := string(area) + "/"
	query := url.Values{"list-type": {"2"}, "max-keys": {strconv.Itoa(page)}, "prefix": {folder}}
	if after != "" {
		query.Set("start-after", folder+after)
	}
	raw, err := s.call(ctx, http.MethodGet, "/", query, nil, listing)
	if errors.Is(err, docstore.ErrMissing) {
		return nil, docstore.ErrDenied // There is no such bucket.
	}
	if err != nil {
		return nil, err
	}
	var in struct {
		XMLName  xml.Name `xml:"ListBucketResult"`
		Contents []struct {
			Key          string
			LastModified time.Time
		}
	}
	if xml.Unmarshal(raw, &in) != nil {
		return nil, ports.ErrUpstream
	}
	out := make([]docstore.Entry, len(in.Contents))
	for i, c := range in.Contents {
		name, found := strings.CutPrefix(c.Key, folder)
		// A list that does not move on would never end.
		if !found || name <= after {
			return nil, ports.ErrUpstream
		}
		out[i], after = docstore.Entry{Name: name, At: c.LastModified}, name
	}
	return out, nil
}
