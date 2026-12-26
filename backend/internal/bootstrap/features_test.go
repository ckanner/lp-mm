package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/cloudwego/hertz/pkg/common/ut"

	"github.com/ckanner/lp-mm/backend/internal/adapters/httpapi"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func TestFeatureSwitches(t *testing.T) {
	for _, tc := range []struct {
		env  []string
		want features
	}{
		{nil, features{}},
		{[]string{"HOME=/home", "LPMM_ENABLE_OTC=true", "lpmm_enable_otc_desk=true"}, features{}},
		{[]string{deskSwitch + "=true"}, features{desk: true}},
		{[]string{creditSwitch + "=true", deskSwitch + "=false"}, features{credit: true}},
		{[]string{creditSwitch + "=true", deskSwitch + "=true"}, features{desk: true, credit: true}},
	} {
		if got, err := readFeatures(tc.env); err != nil || got != tc.want {
			t.Error(tc.env, got, err)
		}
	}
	for _, key := range featureSwitches {
		for _, value := range []string{"", "1", "0", "TRUE", "True", "yes", "on", " true", "true ", "canary"} {
			got, err := readFeatures([]string{key + "=" + value})
			if err != errFeature || got != (features{}) || !strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "canary") {
				t.Errorf("accepted %s=%q: %v", key, value, err)
			}
		}
	}
}

// The operator must be able to tell a forgotten switch from an outage. Only
// the processes with a platform surface report the two states.
func TestFeatureAnnouncement(t *testing.T) {
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	started := func(start func() error) string {
		t.Helper()
		var out bytes.Buffer
		slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
		if start() == nil {
			t.Error("the counterexample must stop after the switches")
		}
		return out.String()
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	for _, on := range []string{"true", "false"} {
		t.Setenv(deskSwitch, "true")
		t.Setenv(creditSwitch, on)
		t.Setenv("DATABASE_PASSWORD", "canary")
		want := deskSwitch + "=true " + creditSwitch + "=" + on + "\n"
		for action, reported := range map[string]bool{"platform": true, "serve": true, "ops": false, "wallet": false, "worker": false, "migrate": false} {
			got := started(func() error { return (Runtime{Action: action}).Start(ctx) })
			if reported != strings.HasSuffix(got, want) || !reported && got != "" || strings.Contains(got, "canary") {
				t.Errorf("%s %q", action, got)
			}
		}
	}
}

// The switches and the trusted proxies survive the way from the process
// options to the listeners, each at its own site.
func TestProcessOptionsReachTheSites(t *testing.T) {
	d := &runtimeTrial{}
	r := runtimeFixture(t)
	r.WalletAddr, r.WalletOrigin = "127.0.0.1:8082", "https://wallet.localhost:5175"
	r.PlatformProxy, r.OpsProxy, r.WalletProxy = "127.0.0.2", "127.0.0.3", "127.0.0.4"
	deps := d.dependencies()
	for _, action := range []string{"migrate", "seed"} {
		r.Action = action
		checkLocal(t, r.start(t.Context(), deps, nil))
	}
	ephemeralCert(t, r.Root)
	r.Action = "platform"
	for _, want := range []features{{}, {desk: true}, {credit: true}, {desk: true, credit: true}} {
		served := false
		deps.enabled = want
		deps.serve = func(_ context.Context, cfg persistentConfig, db localCluster) error {
			served = true
			s, err := newPersistentService(cfg, db)
			checkLocal(t, err)
			if s.enabled != want {
				t.Error("switches lost", want, s.enabled)
			}
			for site, proxy := range map[id.Surface]string{id.Platform: r.PlatformProxy, id.Operations: r.OpsProxy, id.Wallet: r.WalletProxy} {
				if s.proxies[site] != proxy {
					t.Error("trusted proxy lost", site, s.proxies[site])
				}
			}
			return nil
		}
		checkLocal(t, r.start(t.Context(), deps, nil))
		if !served {
			t.Error("not started")
		}
	}
}

// Both entry points refuse a malformed switch before any other check.
func TestFeatureStartup(t *testing.T) {
	// Already stopped: a start that ignores the refusal returns at once instead
	// of binding a port or serving until the test times out.
	ctx, stop := context.WithCancel(t.Context())
	stop()
	for _, key := range featureSwitches {
		t.Setenv(key, "enabled")
		if err := Run(ctx, valid); err != errFeature {
			t.Error("bare", err)
		}
		for _, action := range []string{"platform", "wallet", "migrate", "receipt-scope", ""} {
			if err := (Runtime{Action: action}).Start(ctx); err != errFeature {
				t.Error(action, err)
			}
		}
		t.Setenv(key, "false")
	}
}

func TestCreditMark(t *testing.T) {
	for _, on := range []bool{true, false} {
		x := features{credit: on}.limit(func(entity string) desk.Inputs {
			if entity != issuer {
				t.Error(entity)
			}
			return desk.Inputs{}
		})(issuer)
		if x.DepositOnly == on {
			t.Error("credit switch", on)
		}
		// The desk carries the mark, even without a market.
		sites := testSites(t, &seedTrace{t: t})
		sites.enabled.credit = on
		r := persistentService{localSites: sites, db: localCluster{ops: &fakeDatabase{t: t, start: errStep}}}
		d := r.leasedDesk(t.Context())
		if d.Snapshot(issuer).DepositOnly == on || d.Snapshot("other").DepositOnly == on {
			t.Error("unmarked desk", on)
		}
	}
}

// All four combinations: only the desk switch changes the route table. The
// operations site is identical in each of them.
func TestFeatureCombinations(t *testing.T) {
	call := func(r persistentService, site id.Surface, path string) int {
		t.Helper()
		h, err := r.bindAPI(newListener(), site, "https://private.example")
		checkLocal(t, err)
		return ut.PerformRequest(h.Engine, "GET", path, nil).Code
	}
	for _, enabled := range []features{{}, {credit: true}, {desk: true}, {desk: true, credit: true}} {
		sites := testSites(t, &seedTrace{t: t})
		sites.enabled = enabled
		r := persistentService{localSites: sites}
		want := 503
		if enabled.desk {
			// The request reaches the origin check of the real handler.
			want = 403
		}
		if got := call(r, id.Platform, "/v1/session"); got != want {
			t.Error("platform", enabled, got)
		}
		if call(r, id.Platform, "/healthz") != 200 || call(r, id.Operations, "/ops/v1/session") != 403 || call(r, id.Wallet, "/wallet/v1/session") != 403 {
			t.Error("unrelated surface", enabled)
		}
	}
}

func TestUnknownSurface(t *testing.T) {
	r := persistentService{localSites: testSites(t, &seedTrace{t: t})}
	for _, site := range []id.Surface{"", "Wallet", "admin"} {
		if h, err := r.bindAPI(newListener(), site, "https://private.example"); h != nil || err != errSurface {
			t.Error("bound", site, err)
		}
		l := newListener()
		err := r.listen(t.Context(), func(string, string) (net.Listener, error) { return l, nil }, site, "127.0.0.1:8082", "https://private.example")
		if !errors.Is(err, errSurface) || !l.closed.Load() {
			t.Error("listening", site, err)
		}
	}
	cfg := persistentExample(t)
	for _, action := range []string{"", "Wallet", "admin", "all"} {
		cfg.Action = action
		err := r.start(t.Context(), cfg, func(string, string) (net.Listener, error) { t.Error("bound", action); return nil, errStep })
		if err != errSurface {
			t.Error(action, err)
		}
	}
	if (Runtime{Action: "wallet"}).valid(nil) {
		t.Error("wallet without a private directory")
	}
}

func TestWalletProblem(t *testing.T) {
	status, body := walletProblem(httpapi.Trouble{Code: "UNAVAILABLE", RequestID: "R1"})
	if status != 503 || string(body) != "{\"code\":\"UNAVAILABLE\",\"requestId\":\"R1\",\"fields\":[]}" {
		t.Fatalf("%d %s", status, body)
	}
	if status, _ = walletProblem(httpapi.Trouble{Code: "ATTACHMENT_TOO_LARGE", RequestID: "R1"}); status != 413 {
		t.Fatal(status)
	}
	const retry = "2026-01-02T03:04:05.678Z"
	if status, body = walletProblem(httpapi.Trouble{Code: "RATE_LIMITED", RequestID: "R1", RetryAt: retry}); status != 429 || !strings.Contains(string(body), "\"retryAt\":\""+retry+"\"") {
		t.Fatalf("%d %s", status, body)
	}
	if status, body = walletProblem(httpapi.Trouble{Code: "AMOUNT_ABOVE_MAXIMUM", RequestID: "R1", Limit: "1000.5", Currency: "USD"}); status != 422 || !strings.Contains(string(body), "\"limitAmount\":\"1000.5\",\"limitCurrency\":\"USD\"") {
		t.Fatalf("%d %s", status, body)
	}
	// Every name that the matrix can answer has to fit the contract.
	raw, err := os.ReadFile("../../../contracts/examples/kyc.json")
	checkLocal(t, err)
	var samples struct{ Cases []struct{ Want []string } }
	checkLocal(t, json.Unmarshal(raw, &samples))
	for _, c := range samples.Cases {
		var seen struct{ Fields []string }
		if status, body = walletProblem(httpapi.Trouble{Code: "KYC_INCOMPLETE", RequestID: "R1", Fields: c.Want}); status != 422 || json.Unmarshal(body, &seen) != nil || !slices.Equal(seen.Fields, c.Want) {
			t.Fatalf("%d %s", status, body)
		}
	}
	defer func() {
		if recover() == nil {
			t.Fatal("undeclared code sent")
		}
	}()
	walletProblem(httpapi.Trouble{Code: "SECRET", RequestID: "R1"})
}
