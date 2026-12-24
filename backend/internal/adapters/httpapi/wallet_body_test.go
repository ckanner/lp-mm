package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/protocol"

	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	wallet "github.com/ckanner/lp-mm/backend/internal/gen/walletroutes"
)

// pipes accepts in-memory connections, whose deadlines follow the fake clock.
type pipes struct {
	inertListener
	conns chan net.Conn
	done  chan struct{}
}

func (p pipes) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case <-p.done:
		return nil, net.ErrClosed
	}
}

func (p pipes) Close() error { close(p.done); return nil }

type caller struct{ net.Conn }

func (caller) RemoteAddr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 40000} }

// walletServer runs the real transport of the wallet listener.
func walletServer(t *testing.T, use func(t *testing.T, dial func() net.Conn)) {
	t.Helper()
	// Hertz starts its shared date clock with the first answer it encodes. It
	// never ends, so it must not belong to a single test.
	new(protocol.ResponseHeader).Header()
	synctest.Test(t, func(t *testing.T) {
		ln := pipes{conns: make(chan net.Conn), done: make(chan struct{})}
		h := CustomerWallet(ln)
		if err := walletFor(browserFor(id.Wallet)).Bind(h); err != nil {
			t.Fatal(err)
		}
		h.POST("/wallet/failure", func(context.Context, *app.RequestContext) { panic("private") })
		// The body exactly as a wallet use case would receive it.
		h.POST("/wallet/echo", func(_ context.Context, c *app.RequestContext) {
			if _, err := receive(c, 64<<10, false); err != nil {
				c.AbortWithStatus(http.StatusRequestTimeout)
				return
			}
			c.Data(http.StatusOK, "application/octet-stream", c.Request.Body())
		})
		stopped := make(chan error, 1)
		go func() { stopped <- h.Run() }()
		defer func() {
			if err := h.Shutdown(context.Background()); err != nil {
				t.Error(err)
			}
			if err := <-stopped; err != nil {
				t.Error(err)
			}
		}()
		use(t, func() net.Conn {
			near, far := net.Pipe()
			ln.conns <- caller{far}
			return near
		})
	})
}

func head(method, path, host string, headers ...string) string {
	return method + " " + path + " HTTP/1.1\r\nHost: " + host + "\r\nOrigin: https://wallet.localhost:4166\r\n" + strings.Join(headers, "\r\n") + "\r\n\r\n"
}

func TestWalletBodyAdmission(t *testing.T) {
	const own, upload = "wallet.localhost:4166", "/wallet/v1/recovery/attachments/item-1"
	const attachment = 5 << 20
	if wallet.BodyLimits["PUT /wallet/v1/recovery/attachments/:attachmentId"] != attachment || wallet.BodyLimits["POST /wallet/v1/session/login"] != 64<<10 {
		t.Fatal("the counterexamples need the contract limits")
	}
	login := wallet.SignInPath
	announced := func(n int) string { return "Content-Length: " + strconv.Itoa(n) }
	filler := strings.Repeat("a", attachment)
	chunked := "Transfer-Encoding: chunked"
	for _, tc := range []struct {
		name, request string
		body          string
		status        int
		after         time.Duration
		accepted      int
	}{
		// Refused on the headers. The rest of the body is never received.
		{"foreign host", head("PUT", upload, "platform.localhost:4166", announced(attachment)), filler, 403, 0, 32 << 10},
		{"unknown path", head("POST", "/wallet/v1/unknown", own, announced(attachment)), filler, 404, 0, 32 << 10},
		{"wrong method", head("DELETE", login, own, announced(attachment)), filler, 405, 0, 32 << 10},
		{"json route", head("POST", login, own, announced(attachment)), filler, 413, 0, 32 << 10},
		{"attachment route", head("PUT", upload, own, announced(attachment+1)), filler, 413, 0, 32 << 10},
		{"panic", head("POST", "/wallet/failure", own, announced(attachment)), filler, 500, 0, 32 << 10},
		// A chunked body has no announced length. Stop just past the limit.
		{"chunked json", head("POST", login, own, chunked), "500000\r\n" + filler, 413, 0, 96 << 10},
		// Read completely, so the connection waits for another request.
		{"attachment", head("PUT", upload, own, announced(attachment)), filler, 503, 5 * time.Second, attachment + 1024},
		// Stalled before and after the request reaches its route.
		{"nothing", "", "", 0, walletRead, 0},
		{"headers", head("POST", login, own, announced(100))[:40], "", 0, walletRead, 40},
		{"no body", head("POST", login, own, announced(100)), "", 408, walletRead, 1024},
		{"half json", head("POST", login, own, announced(20000)), filler[:9000], 408, walletRead, 16 << 10},
		{"half attachment", head("PUT", upload, own, announced(attachment)), filler[:9000], 408, uploadRead, 16 << 10},
		{"half foreign", head("PUT", upload, "platform.localhost:4166", announced(attachment)), filler[:9000], 403, 0, 16 << 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			walletServer(t, func(t *testing.T, dial func() net.Conn) {
				conn, start := dial(), time.Now()
				defer func() { _ = conn.Close() }()
				sent := make(chan int64, 1)
				go func() {
					n, _ := io.Copy(conn, io.MultiReader(strings.NewReader(tc.request), strings.NewReader(tc.body)))
					sent <- n
				}()
				// The connection always ends, with at most a single answer.
				answer, err := io.ReadAll(conn)
				elapsed := time.Since(start)
				if err != nil || elapsed != tc.after || strings.Count(string(answer), "HTTP/1.1 ") > 1 {
					t.Fatalf("%v after %s: %q", err, elapsed, answer)
				}
				if n := <-sent; n > int64(tc.accepted) {
					t.Errorf("received %d bytes", n)
				}
				if tc.status == 0 {
					return
				}
				res, err := http.ReadResponse(bufio.NewReader(strings.NewReader(string(answer))), nil)
				if err != nil || res.StatusCode != tc.status || strings.Contains(string(answer), "private") {
					t.Fatalf("%v %q", err, answer)
				}
				_ = res.Body.Close()
			})
		})
	}
}

// exchange sends everything at once, the way a proxy pipelines, and returns
// all answers until the server ends the connection.
func exchange(t *testing.T, conn net.Conn, raw string) (statuses []int, bodies [][]byte) {
	t.Helper()
	go func() { _, _ = io.WriteString(conn, raw) }()
	all, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	for in := bufio.NewReader(bytes.NewReader(all)); ; {
		if _, err := in.Peek(1); err != nil {
			return statuses, bodies
		}
		res, err := http.ReadResponse(in, nil)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		statuses, bodies = append(statuses, res.StatusCode), append(bodies, body)
	}
}

// Hertz fills the buffer of its caller with whatever has arrived, including
// the request behind an announced body.
func TestWalletPipelinedRequest(t *testing.T) {
	const own = "wallet.localhost:4166"
	next := head("GET", "/wallet/healthz", own)
	const alive = "{\"status\":\"ok\"}"
	for _, size := range []int{0, 1, 8191, 8192, 8193, 20000, 65535, 65536} {
		body := make([]byte, size)
		for i := range body {
			body[i] = byte(i>>8) ^ byte(i*7)
		}
		length := "Content-Length: " + strconv.Itoa(size)
		chunked := strconv.FormatInt(int64(size), 16) + "\r\n" + string(body) + "\r\n0\r\n\r\n"
		if size == 0 {
			chunked = "0\r\n\r\n"
		}
		for name, tc := range map[string]struct {
			request string
			want    []int
		}{
			"announced": {head("POST", "/wallet/echo", own, length) + string(body), []int{200, 200}},
			"chunked":   {head("POST", "/wallet/echo", own, "Transfer-Encoding: chunked") + chunked, []int{200, 200}},
			"route":     {head("POST", wallet.SignInPath, own, length) + string(body), []int{503, 200}},
		} {
			t.Run(name+" "+strconv.Itoa(size), func(t *testing.T) {
				walletServer(t, func(t *testing.T, dial func() net.Conn) {
					statuses, bodies := exchange(t, dial(), tc.request+next)
					if !slices.Equal(statuses, tc.want) || string(bodies[1]) != alive {
						t.Fatal(statuses)
					}
					if tc.want[0] == http.StatusOK && !bytes.Equal(bodies[0], body) {
						t.Fatalf("%d bytes changed, received %d", size, len(bodies[0]))
					}
				})
			})
		}
	}
}

// A refused body may contain a whole request. It must never be answered.
func TestWalletHiddenRequest(t *testing.T) {
	const own = "wallet.localhost:4166"
	hidden := head("GET", "/wallet/healthz", own)
	over := strings.Repeat("a", 64<<10+1)
	chunk := func(data string) string {
		return strconv.FormatInt(int64(len(data)), 16) + "\r\n" + data + "\r\n0\r\n\r\n"
	}
	const chunked = "Transfer-Encoding: chunked"
	for name, tc := range map[string]struct {
		request string
		status  int
	}{
		// Exactly the first byte beyond the limit is received.
		"in a chunk": {head("POST", wallet.SignInPath, own, chunked) + chunk(over+hidden), 413},
		// A reader that skips to the next chunk takes this for the last one.
		"after a false end": {head("POST", wallet.SignInPath, own, chunked) + chunk(over+"0\r\n\r\n"+hidden), 413},
		"announced":         {head("POST", wallet.SignInPath, own, "Content-Length: "+strconv.Itoa(len(over)+len(hidden))) + over + hidden, 413},
		"length first":      {head("POST", wallet.SignInPath, own, "Content-Length: 5", chunked) + "0\r\n\r\n" + hidden, 400},
		"chunked first":     {head("POST", wallet.SignInPath, own, chunked, "Content-Length: 5") + "0\r\n\r\n" + hidden, 400},
	} {
		t.Run(name, func(t *testing.T) {
			walletServer(t, func(t *testing.T, dial func() net.Conn) {
				start := time.Now()
				statuses, _ := exchange(t, dial(), tc.request)
				if !slices.Equal(statuses, []int{tc.status}) || time.Since(start) != 0 {
					t.Fatal(statuses, time.Since(start))
				}
			})
		})
	}
}

// Attachments share a few slots, taken before the body is read. Every way a
// request can end gives its slot back, and nothing else waits for one.
func TestWalletUploadSlots(t *testing.T) {
	const own, some, attachment = "wallet.localhost:4166", 9000, 5 << 20
	paths := []string{"/wallet/v1/recovery/attachments/item-1", "/wallet/v1/kyc/attachments/item-1"}
	rest := strings.Repeat("a", attachment-some)
	status := func(t *testing.T, in io.Reader) *http.Response {
		t.Helper()
		res, err := http.ReadResponse(bufio.NewReader(in), nil)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	for name, end := range map[string]func(t *testing.T, conn net.Conn){
		"answered": func(t *testing.T, conn net.Conn) {
			go func() { _, _ = io.WriteString(conn, rest) }()
			if res := status(t, conn); res.StatusCode != 503 || res.Header.Get("Retry-After") != "" {
				t.Fatal(res.StatusCode, res.Header)
			}
		},
		"stalled": func(t *testing.T, conn net.Conn) {
			if res := status(t, conn); res.StatusCode != 408 {
				t.Fatal(res.StatusCode)
			}
		},
		"disconnected": func(t *testing.T, conn net.Conn) { _ = conn.Close() },
	} {
		t.Run(name, func(t *testing.T) {
			walletServer(t, func(t *testing.T, dial func() net.Conn) {
				var opened []net.Conn
				defer func() {
					for _, conn := range opened {
						_ = conn.Close()
					}
				}()
				call := func(request string) net.Conn {
					conn := dial()
					opened = append(opened, conn)
					go func() { _, _ = io.WriteString(conn, request) }()
					return conn
				}
				upload := func(i int, size int) net.Conn {
					request := head("PUT", paths[i%len(paths)], own, "Content-Length: "+strconv.Itoa(size))
					return call(request + rest[:some])
				}
				var held []net.Conn
				fill := func() {
					held = nil
					for i := range 4 {
						conn := upload(i, attachment)
						_ = conn.SetReadDeadline(time.Now().Add(time.Millisecond))
						if n, err := conn.Read(make([]byte, 1)); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
							t.Fatalf("attachment %d was not admitted: %d %v", i, n, err)
						}
						_ = conn.SetReadDeadline(time.Time{})
						held = append(held, conn)
					}
				}
				fill()
				for i := range paths {
					start, conn := time.Now(), upload(i, attachment)
					answer, err := io.ReadAll(conn)
					if err != nil || time.Since(start) != 0 {
						t.Fatal("refused attachment kept its connection", err, time.Since(start))
					}
					res := status(t, bytes.NewReader(answer))
					body, _ := io.ReadAll(res.Body)
					if res.StatusCode != 503 || res.Header.Get("Retry-After") != "10" || !res.Close || problemCode(t, body) != "UNAVAILABLE" {
						t.Fatalf("%d %v %s", res.StatusCode, res.Header, body)
					}
				}
				for _, tc := range []struct {
					conn net.Conn
					want int
				}{
					{call(head("GET", "/wallet/healthz", own)), 200},
					{call(head("POST", wallet.SignInPath, own, "Content-Length: 20000") + rest[:20000]), 503},
					{upload(0, attachment+1), 413},
				} {
					if res := status(t, tc.conn); res.StatusCode != tc.want || res.Header.Get("Retry-After") != "" {
						t.Fatal("ordinary request", res.StatusCode, res.Header)
					}
				}
				// One lost slot would refuse the last of the next four.
				for range 2 {
					for _, conn := range held {
						end(t, conn)
						_ = conn.Close()
					}
					synctest.Wait()
					fill()
				}
			})
		})
	}
}

// Growing a buffer to 5 MiB would leave several times as much behind.
func TestWalletAttachmentAllocation(t *testing.T) {
	const size = 5 << 20
	c := app.NewContext(0)
	c.Request.SetBodyStream(strings.NewReader(strings.Repeat("a", size)), size)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	n, err := receive(c, size, true)
	runtime.ReadMemStats(&after)
	if spent := after.TotalAlloc - before.TotalAlloc; n != size || err != nil || len(c.Request.Body()) != size || spent > size+size/8 {
		t.Fatal(n, err, spent)
	}
}

// The listener allows its largest route and nothing beyond. The institution
// sites keep their own totals and never hand over a partial body.
func TestWalletTotalLimit(t *testing.T) {
	for _, tc := range []struct {
		h        *server.Hertz
		limit    int
		streamed bool
	}{
		{CustomerWallet(inertListener{}), 5 << 20, true},
		{Platform(inertListener{}), 64 << 10, false},
		{Operations(inertListener{}), 256 << 10, false},
	} {
		if o := tc.h.GetOptions(); o.MaxRequestBodySize != tc.limit || o.StreamRequestBody != tc.streamed || (o.OnAccept != nil) != tc.streamed {
			t.Error(o.MaxRequestBodySize, o.StreamRequestBody, tc.limit)
		}
	}
}

// A body that was read completely must not cost a new connection, and none of
// its bytes may be taken for another request.
func TestWalletConnectionReuse(t *testing.T) {
	walletServer(t, func(t *testing.T, dial func() net.Conn) {
		conn := dial()
		defer func() { _ = conn.Close() }()
		in := bufio.NewReader(conn)
		body := strings.Repeat("GET /wallet/healthz HTTP/1.1\r\n\r\n", 600)
		for _, status := range []int{503, 503, 200} {
			request := head("POST", wallet.SignInPath, "wallet.localhost:4166", "Content-Length: "+strconv.Itoa(len(body))) + body
			if status == 200 {
				request = head("GET", "/wallet/healthz", "wallet.localhost:4166")
			}
			go func() { _, _ = io.WriteString(conn, request) }()
			res, err := http.ReadResponse(in, nil)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, res.Body)
			if res.StatusCode != status || res.Close {
				t.Fatal(res.StatusCode, res.Close)
			}
		}
	})
}
