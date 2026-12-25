package httpapi

import (
	"context"
	"errors"
	"fmt"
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

// Every request but a halt has its answer before the site in front gives up. It is
// never a refusal, even where the code under it takes what it could not read for one.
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
		if err := (Trading{Browser: b, Run: func(ctx context.Context, _ id.Request, _ id.Rules, _ authn.Ticket, in desk.Input) (desk.Output, error) {
			stalled(ctx)
			if in.Task == desk.Halt {
				return desk.Output{}, nil
			}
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
		}
		// Liveness reads nothing, and the halt comes last.
		if len(all)+2 != len(h.Routes()) {
			t.Fatal("a route is missing", len(all), len(h.Routes()))
		}
		for _, s := range all {
			unknown(t, h, b, s)
		}
		answers(t, h, b, sample{"GET", "/healthz", "", ""}, 200, "", 0)
		// It takes effect as soon as the database hears of it, however late.
		answers(t, h, b, sample{"POST", "/v1/trader/halt", `{"commandId":"stop"}`, ""}, 200, "", frost)
	})
	examples := opsExamples(t)
	synctest.Test(t, func(t *testing.T) {
		b := browserFor(id.Operations)
		h := Operations(inertListener{})
		if err := sessions(b).Bind(h); err != nil {
			t.Fatal(err)
		}
		if err := (OpsConsole{Browser: b, Run: func(ctx context.Context, _ id.Request, _ id.Rules, _ authn.Ticket, in ops.Request) (any, error) {
			stalled(ctx)
			if in.Command != nil && in.Command.CommandID() == "late" {
				return ops.Receipt{OperationID: "late"}, nil
			}
			return nil, &ops.Failure{Code: "FORBIDDEN"}
		}}).Bind(h); err != nil {
			t.Fatal(err)
		}
		for _, s := range []sample{{"POST", routes.OpsLoginPath, login, ""}, {"GET", routes.OpsSessionInfoPath, "", ""}, {"POST", routes.OpsRenewPath, "{}", ""}, {"POST", routes.OpsLogoutPath, "{}", ""}} {
			unknown(t, h, b, s)
		}
		halts := 0
		for _, route := range consoleRoutes {
			path, body := opsSample(t, route, examples)
			s := sample{route.method, path, body, ""}
			if route.path == "/ops/v1/halt" {
				halts++
				answers(t, h, b, s, 403, "FORBIDDEN", frost)
				continue
			}
			unknown(t, h, b, s)
		}
		if halts != 1 {
			t.Error("no halt", halts)
		}
	})
}

// What is stored is said, however late, and a refusal in time stays one. Only a halt is
// repeated, and only while it has run out of time.
func TestWithin(t *testing.T) {
	refused := errors.New("refused")
	late := fmt.Errorf("dial: %w", context.DeadlineExceeded)
	gone, leave := context.WithDeadline(t.Context(), time.Now())
	defer leave()
	for name, c := range map[string]struct {
		ctx   context.Context
		halt  bool
		said  []error
		want  error
		calls int
	}{
		"stored at the end": {gone, false, []error{nil}, nil, 1},
		"refused in time":   {t.Context(), false, []error{refused}, refused, 1},
		"refused too late":  {gone, false, []error{refused}, context.DeadlineExceeded, 1},
		"slow on its own":   {t.Context(), false, []error{late}, late, 1},
		"halt at once":      {gone, true, []error{nil}, nil, 1},
		"halt refused":      {gone, true, []error{refused}, refused, 1},
		"halt that waits":   {gone, true, []error{late, late, nil}, nil, 3},
		"halt with no end":  {gone, true, []error{late, postgresUnknown}, postgresUnknown, 2},
	} {
		calls := 0
		out, err := within(c.ctx, c.halt, func(ctx context.Context) (int, error) {
			if c.halt && ctx.Err() != nil {
				t.Error(name, "halt out of time")
			}
			calls++
			if calls > len(c.said) {
				t.Error(name, "asked again")
				return calls, nil
			}
			return calls, c.said[calls-1]
		})
		if err != c.want || calls != c.calls || out != calls {
			t.Error(name, out, err, calls)
		}
	}
}

// postgresUnknown stands for a COMMIT without an answer. Its number is looked up, not sent again.
var postgresUnknown = errors.New("unknown commit result")
