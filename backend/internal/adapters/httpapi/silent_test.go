package httpapi

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cloudwego/hertz/pkg/app/server"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/gen/routes"
)

// frost is how long the database of these tests stays silent, longer than anybody waits.
const frost = time.Minute

func stalled(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-time.After(frost):
	}
}

// Every request has its answer before the site in front gives up. It is never a refusal,
// even where the code under it takes what it could not read for one.
func TestSilentDatabase(t *testing.T) {
	type sample struct{ method, path, body, account string }
	tk := authn.Issue()
	answers := func(t *testing.T, h *server.Hertz, b Browser, s sample, code int, problem string, after time.Duration) {
		t.Helper()
		headers := []string{"Cookie", b.cookie() + "=" + tk.Cookie(), "X-CSRF-Token", tk.CSRF()}
		if s.account != "" {
			headers = append(headers, "X-Account-ID", s.account)
		}
		start := time.Now()
		got := browserCall(h, b, s.method, s.path, s.body, headers...)
		if got.Code != code || time.Since(start) != after || problem != "" && problemCode(t, got.Body.Bytes()) != problem {
			t.Error(s.method, s.path, got.Code, got.Body.String(), time.Since(start))
		}
	}
	unknown := func(t *testing.T, h *server.Hertz, b Browser, s sample) {
		t.Helper()
		answers(t, h, b, s, 503, "RESULT_UNKNOWN", 8*time.Second)
	}
	sessions := func(b Browser) Sessions {
		return Sessions{Browser: b, Login: func(ctx context.Context, _ id.Request, _, _, _ string) (authn.Ticket, error) {
			stalled(ctx)
			return authn.Ticket{}, context.DeadlineExceeded
		}, Lookup: func(ctx context.Context, _ id.Request, _ id.Rules, _ authn.Ticket, _ id.Action) (authn.Ticket, error) {
			stalled(ctx)
			return authn.Ticket{}, context.DeadlineExceeded
		}}
	}
	const login = `{"username":"alice","password":"canary","otp":"000009"}`
	synctest.Test(t, func(t *testing.T) {
		b := browserFor(id.Platform)
		h := Platform(inertListener{})
		if err := sessions(b).Bind(h); err != nil {
			t.Fatal(err)
		}
		if err := (Trading{Browser: b, Run: func(ctx context.Context, _ id.Request, _ id.Rules, _ authn.Ticket, _ desk.Input) (desk.Output, error) {
			stalled(ctx)
			return desk.Output{}, orders.ErrUnavailable
		}}).Bind(h); err != nil {
			t.Fatal(err)
		}
		all := []sample{
			{"POST", routes.LoginPath, login, ""}, {"GET", routes.SessionInfoPath, "", ""}, {"POST", routes.RenewPath, "{}", ""}, {"POST", routes.LogoutPath, "{}", ""},
			{"GET", "/v1/pairs", "", "p"}, {"POST", "/v1/quotes", quoteBody, "p"}, {"GET", "/v1/quotes/q1", "", "p"},
			{"POST", "/v1/orders", orderBody, "p"}, {"GET", "/v1/orders/by-client-id/c1", "", "p"}, {"GET", "/v1/orders", "", "p"},
			{"GET", "/v1/orders/o1", "", "p"}, {"GET", "/v1/orders/o1/confirmation", "", "p"}, {"GET", "/v1/trader/depth", "", ""},
			{"GET", "/v1/trader/ladder?pair=BTC%2FUSDT&quantity=1", "", "p"}, {"POST", "/v1/trader/quotes/manual", manualBody, "p"},
			{"GET", "/v1/trader/positions", "", ""}, {"GET", "/v1/trader/control", "", ""}, {"GET", "/v1/trader/halt/stop", "", ""},
			{"POST", "/v1/trader/halt", `{"commandId":"stop"}`, ""},
		}
		// Liveness reads nothing.
		if len(all)+1 != len(h.Routes()) {
			t.Fatal("a route is missing", len(all), len(h.Routes()))
		}
		for _, s := range all {
			unknown(t, h, b, s)
		}
		answers(t, h, b, sample{"GET", "/healthz", "", ""}, 200, "", 0)
	})
	examples := opsExamples(t)
	synctest.Test(t, func(t *testing.T) {
		b := browserFor(id.Operations)
		h := Operations(inertListener{})
		if err := sessions(b).Bind(h); err != nil {
			t.Fatal(err)
		}
		if err := (OpsConsole{Browser: b, Run: func(ctx context.Context, _ id.Request, _ id.Rules, _ authn.Ticket, _ ops.Request) (any, error) {
			stalled(ctx)
			return nil, &ops.Failure{Code: "FORBIDDEN"}
		}}).Bind(h); err != nil {
			t.Fatal(err)
		}
		for _, s := range []sample{{"POST", routes.OpsLoginPath, login, ""}, {"GET", routes.OpsSessionInfoPath, "", ""}, {"POST", routes.OpsRenewPath, "{}", ""}, {"POST", routes.OpsLogoutPath, "{}", ""}} {
			unknown(t, h, b, s)
		}
		for _, route := range consoleRoutes {
			path, body := opsSample(t, route, examples)
			unknown(t, h, b, sample{route.method, path, body, ""})
		}
	})
}

// What is stored is said, however late, and a refusal in time stays one.
func TestTimely(t *testing.T) {
	refused := errors.New("refused")
	gone, leave := context.WithDeadline(t.Context(), time.Now())
	defer leave()
	for name, c := range map[string]struct {
		ctx       context.Context
		said, err error
	}{
		"stored at the end": {gone, nil, nil},
		"refused in time":   {t.Context(), refused, refused},
		"refused too late":  {gone, refused, context.DeadlineExceeded},
		"slow on its own":   {t.Context(), context.DeadlineExceeded, context.DeadlineExceeded},
	} {
		if err := timely(c.ctx, c.said); err != c.err {
			t.Error(name, err)
		}
	}
}
