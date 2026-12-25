package s3store

import (
	"context"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/docstore"
	"github.com/ckanner/lp-mm/backend/internal/ports/porttest"
)

var storeNow = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// bucket answers like S3, over TLS and to one signature only.
type bucket struct {
	mu      sync.Mutex
	objects map[string][]byte
	seen    []string
	// instead answers a request in another way.
	instead http.HandlerFunc
}

func (b *bucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seen = append(b.seen, r.Method+" "+r.URL.RequestURI())
	if b.instead != nil {
		b.instead(w, r)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	again := r.Clone(r.Context())
	again.URL.Host = r.Host
	for name := range again.Header {
		if name != hashed && name != dated {
			again.Header.Del(name)
		}
	}
	(signer{"AK", "SK", "ap-northeast-2"}).sign(again, body, storeNow)
	if again.Header.Get("Authorization") != r.Header.Get("Authorization") {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	key := strings.TrimPrefix(r.URL.Path, "/")
	switch {
	case r.Method == http.MethodPut:
		b.objects[key] = body
	case r.Method == http.MethodDelete:
		delete(b.objects, key)
		w.WriteHeader(http.StatusNoContent)
	case key != "":
		if found, ok := b.objects[key]; ok {
			_, _ = w.Write(found)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	default:
		q := r.URL.Query()
		if q.Get("list-type") != "2" || q.Get("max-keys") != "1000" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		type content struct{ Key, LastModified string }
		var out struct {
			XMLName  xml.Name `xml:"http://s3.amazonaws.com/doc/2006-03-01/ ListBucketResult"`
			Contents []content
		}
		for name := range b.objects {
			if strings.HasPrefix(name, q.Get("prefix")) && name > q.Get("start-after") {
				out.Contents = append(out.Contents, content{name, "2026-01-02T03:04:05.000Z"})
			}
		}
		slices.SortFunc(out.Contents, func(a, b content) int { return strings.Compare(a.Key, b.Key) })
		out.Contents = out.Contents[:min(2, len(out.Contents))]
		_ = xml.NewEncoder(w).Encode(out)
	}
}

func serve(t *testing.T) (*bucket, Config) {
	t.Helper()
	b := &bucket{objects: map[string][]byte{}}
	s := httptest.NewTLSServer(b)
	t.Cleanup(s.Close)
	return b, Config{Endpoint: s.URL, Region: "ap-northeast-2", Access: ports.NewSecret("AK"), Secret: ports.NewSecret("SK"), Largest: 16, Now: func() time.Time { return storeNow },
		Authorities: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})}
}

func open(t *testing.T, cfg Config) *Store {
	t.Helper()
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestContract(t *testing.T) {
	b, cfg := serve(t)
	s := open(t, cfg)
	porttest.Documents{Keeper: s, Largest: 16}.Run(t.Context(), t)
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.seen) == 0 || slices.ContainsFunc(b.seen, func(line string) bool { return strings.Contains(line, "..") || strings.Contains(line, "other") }) {
		t.Error("an invalid request left the process", b.seen)
	}
	if !slices.Contains(b.seen, "GET /?list-type=2&max-keys=1000&prefix=quarantine%2F&start-after=quarantine%2FD1") {
		t.Error("another list", b.seen)
	}
}

func TestConfig(t *testing.T) {
	_, good := serve(t)
	for name, change := range map[string]func(*Config){
		"no endpoint": func(c *Config) { c.Endpoint = "" }, "plain": func(c *Config) { c.Endpoint = strings.Replace(c.Endpoint, "https", "http", 1) },
		"path": func(c *Config) { c.Endpoint += "/bucket" }, "login": func(c *Config) { c.Endpoint = "https://a:b@example.test" }, "unreadable": func(c *Config) { c.Endpoint = "https://a b" },
		"nameless": func(c *Config) { c.Endpoint = "https://:443" }, "no region": func(c *Config) { c.Region = "" }, "odd region": func(c *Config) { c.Region = "a/b" },
		"no access": func(c *Config) { c.Access = ports.Secret{} }, "no secret": func(c *Config) { c.Secret = ports.Secret{} }, "no size": func(c *Config) { c.Largest = 0 },
		"no clock": func(c *Config) { c.Now = nil }, "authority": func(c *Config) { c.Authorities = []byte("none") },
	} {
		cfg := good
		if change(&cfg); name == "plain" && cfg.Endpoint == good.Endpoint {
			t.Fatal("nothing changed")
		}
		if s, err := New(cfg); s != nil || err != ErrConfig {
			t.Error("accepted", name)
		}
	}
	if text := fmt.Sprintf("%+v %+v", good, open(t, good)); strings.Contains(text, "SK") || strings.Contains(text, "AK") {
		t.Error("printed a credential")
	}
}

func TestRefusals(t *testing.T) {
	b, cfg := serve(t)
	ctx := t.Context()
	if err := open(t, cfg).Put(ctx, docstore.Clean, "D1", []byte("a")); err != nil {
		t.Fatal(err)
	}
	// Another secret, the clock or the region decides about the signature.
	for name, change := range map[string]func(*Config){"secret": func(c *Config) { c.Secret = ports.NewSecret("other") }, "region": func(c *Config) { c.Region = "eu-west-1" }} {
		other := cfg
		change(&other)
		if out, err := open(t, other).Get(ctx, docstore.Clean, "D1"); err != docstore.ErrDenied || out != nil {
			t.Error(name, err)
		}
	}
	// An authority of somebody else ends the call before anything is sent.
	other := cfg
	other.Authorities = nil
	sent := len(b.seen)
	if err := open(t, other).Put(ctx, docstore.Clean, "D2", []byte("a")); err != ports.ErrUnknown || len(b.seen) != sent {
		t.Error("trusted a stranger", err)
	}
	s := open(t, cfg)
	// A bucket that is not there would make every object look lost.
	b.instead = func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>NoSuchBucket</Code><Message>x</Message></Error>`)
	}
	if _, err := s.Get(t.Context(), docstore.Clean, "a"); !errors.Is(err, docstore.ErrDenied) {
		t.Error("every document looks lost", err)
	}
	if err := s.Delete(t.Context(), docstore.Clean, "a"); !errors.Is(err, docstore.ErrDenied) {
		t.Error("deleted from nowhere", err)
	}
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(code)
			_, _ = io.WriteString(w, "octoport-bucket")
		}
	}
	for code, want := range map[int]error{401: docstore.ErrDenied, 403: docstore.ErrDenied, 404: docstore.ErrMissing, 307: ports.ErrUpstream, 400: ports.ErrUpstream, 409: ports.ErrUpstream, 500: ports.ErrUpstream, 503: ports.ErrUpstream} {
		b.instead = status(code)
		sent = len(b.seen)
		_, read := s.Get(ctx, docstore.Clean, "D1")
		for _, err := range []error{read, s.Put(ctx, docstore.Clean, "D1", []byte("a"))} {
			if err != want {
				t.Error(code, err)
			}
		}
		if len(b.seen) != sent+2 {
			t.Error("asked again", code)
		}
		if _, err := s.List(ctx, docstore.Clean, ""); err == nil || code == 404 && err != docstore.ErrDenied {
			t.Error("list", code, err)
		}
		if err := s.Delete(ctx, docstore.Clean, "D1"); (err == nil) != (code == 404) {
			t.Error("delete", code, err)
		}
	}
	for name, body := range map[string]string{"no list": "{}", "another prefix": "<ListBucketResult><Contents><Key>quarantine/a</Key></Contents></ListBucketResult>",
		"backwards": "<ListBucketResult><Contents><Key>clean/a</Key></Contents></ListBucketResult>"} {
		b.instead = func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }
		if out, err := s.List(ctx, docstore.Clean, "a"); err != ports.ErrUpstream || out != nil {
			t.Error(name, err)
		}
	}
	for size, want := range map[int]error{16: nil, 17: ports.ErrUpstream} {
		b.instead = func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(make([]byte, size)) }
		if out, err := s.Get(ctx, docstore.Clean, "D1"); err != want || (len(out) == size) != (want == nil) {
			t.Error("size", size, err)
		}
	}
	b.instead = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "9")
		_, _ = io.WriteString(w, "short")
	}
	if out, err := s.Get(ctx, docstore.Clean, "D1"); err != ports.ErrUnknown || out != nil {
		t.Error("half an object", err)
	}
}

func TestSilence(t *testing.T) {
	b, cfg := serve(t)
	s := open(t, cfg)
	b.instead = func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // Only then the server notices that nobody waits.
		<-r.Context().Done()
		panic(http.ErrAbortHandler) // A plain return answers 200, and the client may still read it.
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := s.Put(ctx, docstore.Quarantine, "D1", []byte("a")); err != ports.ErrTimeout {
		t.Error(err)
	}
	if err := silent(t.Context(), io.ErrUnexpectedEOF); err != ports.ErrUnknown {
		t.Error(err)
	}
	if err := silent(t.Context(), context.DeadlineExceeded); err != ports.ErrTimeout {
		t.Error(err)
	}
	if _, err := s.call(t.Context(), "bad method", "/", nil, nil, 1); !errors.Is(err, ports.ErrInvalid) {
		t.Error(err)
	}
}
