package main

import (
	"context"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"image"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Execute real statements in order, injecting one failure at every DB
// boundary. The caller must never see a ticket or temporary password.
type faultPool struct {
	pool *pgxpool.Pool
	left int
}
type faultTx struct {
	pgx.Tx
	pool *faultPool
}
type faultRows struct {
	pgx.Rows
	pool *faultPool
}

func (p *faultPool) fail() bool { p.left--; return p.left == 0 }
func (p *faultPool) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, e := p.pool.Begin(ctx)
	return &faultTx{tx, p}, e
}
func (t *faultTx) Exec(c context.Context, q string, args ...any) (pgconn.CommandTag, error) {
	if t.pool.fail() {
		return pgconn.CommandTag{}, io.ErrUnexpectedEOF
	}
	return t.Tx.Exec(c, q, args...)
}
func (t *faultTx) QueryRow(c context.Context, q string, args ...any) pgx.Row {
	if t.pool.fail() {
		return t.Tx.QueryRow(c, "select 1/0")
	}
	return t.Tx.QueryRow(c, q, args...)
}
func (t *faultTx) Query(c context.Context, q string, args ...any) (pgx.Rows, error) {
	if t.pool.fail() {
		return nil, io.ErrUnexpectedEOF
	}
	r, e := t.Tx.Query(c, q, args...)
	return &faultRows{r, t.pool}, e
}
func (r *faultRows) Scan(v ...any) error {
	if r.pool.fail() {
		return io.ErrUnexpectedEOF
	}
	return r.Rows.Scan(v...)
}
func (r *faultRows) Err() error {
	if r.pool.fail() {
		return io.ErrUnexpectedEOF
	}
	return r.Rows.Err()
}

type brokenWriter struct{ *httptest.ResponseRecorder }

func (b brokenWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

type failedListener struct{ net.Listener }

func (l failedListener) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func more(t *testing.T, s *service) {
	t.Helper()
	req := func(method string) *http.Request {
		r := httptest.NewRequest(method, platform+"/access", nil)
		r.Header.Set("X-Octo-IP", "127.0.0.1")
		return r
	}
	h := s.handler(id.Platform)
	h(brokenWriter{httptest.NewRecorder()}, req("GET"))
	for method, status := range map[string]int{"POST": 403, "PUT": 405} {
		w := httptest.NewRecorder()
		h(w, req(method))
		if w.Code != status {
			t.Fatal(w.Code)
		}
	}
	for range cap(s.slots) {
		s.slots <- struct{}{}
	}
	w := httptest.NewRecorder()
	h(w, req("GET"))
	if w.Code != 429 {
		t.Fatal(w.Code)
	}
	for range cap(s.slots) {
		<-s.slots
	}
	x := request{service: s, form: req("POST"), Context: context.Background()}
	if x.issue(user{Temporary: true}) != denied || x.save(&user{}, "", "") != denied {
		t.Fatal("invalid state")
	}
	oldGenerate, oldWrite := makeOTP, writePNG
	defer func() { makeOTP = oldGenerate; writePNG = oldWrite }()
	makeOTP = func(totp.GenerateOpts) (*otp.Key, error) { return nil, denied }
	if x.start(user{}, true) == nil {
		t.Fatal("generator error")
	}
	makeOTP = func(totp.GenerateOpts) (*otp.Key, error) {
		return otp.NewKeyFromURL("otpauth://totp/" + strings.Repeat("a", 5000))
	}
	if x.start(user{}, true) == nil {
		t.Fatal("image error")
	}
	makeOTP = oldGenerate
	writePNG = func(io.Writer, image.Image) error { return io.ErrShortWrite }
	if x.start(user{}, true) == nil {
		t.Fatal("encoder error")
	}
	s.pending = map[string]challenge{"expired": {}}
	for i := range 512 {
		s.pending[strconv.Itoa(i)] = challenge{until: time.Now().Add(time.Minute)}
	}
	if x.start(user{}, false) != denied || len(s.pending) != 512 {
		t.Fatal("pending limit")
	}
	s.pending = map[string]challenge{}
	old := runtime
	defer func() {
		runtime = old
		if recover() == nil {
			t.Fatal("serve error not returned")
		}
	}()
	dir := t.TempDir()
	runtime.key = dir + "/key"
	must(os.WriteFile(runtime.key, secret32(), 0600))
	runtime.dsn = "user=octologin"
	runtime.dir = dir
	runtime.listen = func(network, path string) (net.Listener, error) {
		l, e := net.Listen(network, path)
		return failedListener{l}, e
	}
	main()
}

type busyVault struct{}

func (busyVault) Enroll(string, string, string, []byte) (id.Credential, error) {
	return id.Credential{}, id.ErrLimited
}
