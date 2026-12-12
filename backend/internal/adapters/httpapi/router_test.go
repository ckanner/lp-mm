package httpapi

import (
	"bytes"
	"context"
	"net"
	"testing"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/common/ut"
)

// Any network I/O here is a test error. Hertz is exercised via in-memory requests.
type inertListener struct{ net.Listener }

func (inertListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080}
}

func TestListenersAreIsolated(t *testing.T) {
	p, o := Platform(inertListener{}), Operations(inertListener{})
	for _, tc := range []struct {
		path          string
		platform, ops int
	}{
		{"/healthz", 200, 404},
		{"/ops/healthz", 404, 200},
		{"/ops/v1", 404, 404},
		{"/healthz/", 404, 404},
	} {
		for _, side := range []struct {
			name   string
			status int
			result *ut.ResponseRecorder
		}{
			{"platform", tc.platform, ut.PerformRequest(p.Engine, "GET", tc.path, nil)},
			{"ops", tc.ops, ut.PerformRequest(o.Engine, "GET", tc.path, nil)},
		} {
			if side.result.Code != side.status {
				t.Errorf("%s %s status=%d, want %d", side.name, tc.path, side.result.Code, side.status)
			}
			if side.status == 200 {
				resp := side.result.Result()
				if string(resp.Body()) != "{\"status\":\"ok\"}" || !bytes.Contains(resp.Header.ContentType(), []byte("application/json")) || string(resp.Header.Peek("Cache-Control")) != "no-store" {
					t.Errorf("unexpected health response: %d %q", resp.StatusCode(), resp.Body())
				}
			}
		}
	}
	if got := ut.PerformRequest(p.Engine, "POST", "/healthz", nil).Code; got != 405 {
		t.Errorf("POST /healthz: %d", got)
	}
}

func TestPanicDoesNotLeakPartialResponse(t *testing.T) {
	s := Platform(inertListener{})
	s.GET("/failure", func(_ context.Context, c *app.RequestContext) {
		c.Header("X-Partial", "private")
		c.String(200, "private")
		panic("private")
	})
	r := ut.PerformRequest(s.Engine, "GET", "/failure", nil).Result()
	if r.StatusCode() != 500 || len(r.Header.Peek("X-Partial")) != 0 || bytes.Contains(r.Body(), []byte("private")) {
		t.Errorf("panic escaped: %d %q", r.StatusCode(), r.Body())
	}
}
