//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/adapters/httpapi"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/routes"
)

// Compare every mounted business write, not just buttons visible to the
// current user. The only exclusions are the three session lifecycle actions.
type obWrite struct {
	Method, Route, Path, Sample, Key, Action, Resource, Target string
}

func obVectors(t *testing.T) map[string]obWrite {
	t.Helper()
	raw, err := os.ReadFile("../../../tests/fixtures/ops-writes.json")
	requireOK(t, err)
	var items map[string]obWrite
	requireOK(t, json.Unmarshal(raw, &items))
	if len(items) == 0 {
		t.Fatal("empty OB08 inventory")
	}
	return items
}

func (v obWrite) payload(t *testing.T) (json.RawMessage, string) {
	t.Helper()
	if filepath.Base(v.Sample) != v.Sample || !strings.HasSuffix(v.Sample, ".json") || !strings.HasPrefix(v.Path, "/ops/v1/") {
		t.Fatal("unexpected OB08 sample or path")
	}
	raw, err := os.ReadFile(filepath.Join("../../../web/test/fixtures", v.Sample))
	requireOK(t, err)
	var examples map[string]json.RawMessage
	requireOK(t, json.Unmarshal(raw, &examples))
	var request struct {
		OperationID string `json:"operationId"`
	}
	requireOK(t, json.Unmarshal(examples[v.Key], &request))
	if !id.ValidID(request.OperationID) {
		t.Fatal("missing operation number")
	}
	raw = examples[v.Key]
	if v.Route == "/ops/v1/movements" {
		var preview struct {
			OperationID, Snapshot string
			CanSubmit             bool
		}
		requireOK(t, json.Unmarshal(examples[v.Key+"Preview"], &preview))
		if !preview.CanSubmit || preview.OperationID != request.OperationID || len(preview.Snapshot) != 64 || strings.Trim(preview.Snapshot, "0123456789abcdef") != "" {
			t.Fatal("unbound movement confirmation")
		}
		raw = []byte(fmt.Sprintf(`%s,"snapshot":%q}`, raw[:len(raw)-1], preview.Snapshot))
	}
	return raw, request.OperationID
}

type obTLS struct {
	base, host, csrf string
	client           *http.Client
	cookie           *http.Cookie
}

func obStart(t *testing.T, user authFixture, store *postgres.Store, writes map[string]obWrite) *obTLS {
	t.Helper()
	// Only use an ephemeral loopback socket and the in-process test CA.
	helper := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(helper.Close)
	browser := helper.Client()
	browser.Timeout = 6 * time.Second
	browser.Transport.(*http.Transport).Proxy = nil
	browser.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	ln, e := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{MinVersion: tls.VersionTLS13, Certificates: helper.TLS.Certificates})
	requireOK(t, e)
	s := &obTLS{host: "ops.localhost", base: "https://" + ln.Addr().String(), client: browser}
	b := httpapi.Browser{Site: id.Operations, Organization: user.user.Organization, Origin: "https://" + s.host, Rules: user.Rules}
	h := httpapi.Operations(ln)
	requireOK(t, (httpapi.Sessions{Browser: b, Login: user.Login, Lookup: store.Session}).Bind(h))
	requireOK(t, (httpapi.OpsConsole{Browser: b, Run: store.RunOperations}).Bind(h))
	done := make(chan error, 1)
	go func() { done <- h.Run() }()
	t.Cleanup(func() {
		browser.CloseIdleConnections()
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		if err := h.Shutdown(ctx); err != nil {
			t.Error(err)
			_ = ln.Close()
		}
		select {
		case e := <-done:
			if e != nil {
				t.Error(e)
			}
		case <-ctx.Done():
			t.Error("OB08 listener did not close")
		}
	})
	var installed, expected []string
	for _, r := range h.Routes() {
		if r.Method == "GET" || r.Method == "POST" && slices.Contains([]string{routes.OpsLoginPath, routes.OpsLogoutPath, routes.OpsRenewPath}, r.Path) {
			continue
		}
		installed = append(installed, r.Method+" "+r.Path)
	}
	for _, v := range writes {
		expected = append(expected, v.Method+" "+strings.NewReplacer("{", ":", "}", "").Replace(v.Route))
	}
	slices.Sort(installed)
	slices.Sort(expected)
	if !slices.Equal(expected, installed) {
		t.Fatalf("OB08 inventory mismatch, got %q, want %q", installed, expected)
	}
	body, e := json.Marshal(map[string]string{"username": user.user.Principal, "password": user.secret, "otp": user.code()})
	requireOK(t, e)
	raw, _ := s.call(t, "POST", routes.OpsLoginPath, body, 200)
	var session struct {
		CSRF string `json:"csrf"`
	}
	requireOK(t, json.Unmarshal(raw, &session))
	s.csrf = session.CSRF
	if s.cookie == nil || s.csrf == "" {
		t.Fatal("session not established")
	}
	// An authenticated read must succeed before the forbidden requests.
	s.call(t, "GET", "/ops/v1/dictionaries?limit=1", nil, 200)
	return s
}

func (s *obTLS) call(t *testing.T, method, path string, body []byte, status int) ([]byte, string) {
	t.Helper()
	req, e := http.NewRequestWithContext(t.Context(), method, s.base+path, bytes.NewReader(body))
	requireOK(t, e)
	req.Host = s.host
	req.Header.Set("Origin", "https://"+s.host)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Content-Type", "application/json")
	if s.cookie != nil {
		req.AddCookie(s.cookie)
		req.Header.Set("X-CSRF-Token", s.csrf)
	}
	resp, e := s.client.Do(req)
	requireOK(t, e)
	defer func() { requireOK(t, resp.Body.Close()) }()
	raw, e := io.ReadAll(resp.Body)
	requireOK(t, e)
	request := resp.Header.Get("X-Request-ID")
	if resp.StatusCode != status || resp.TLS.Version != tls.VersionTLS13 || resp.Header.Get("Cache-Control") != "no-store" || !id.ValidID(request) {
		t.Fatalf("%s status %d, want %d on TLS 1.3 with response policy", path, resp.StatusCode, status)
	}
	if path == routes.OpsLoginPath {
		if len(resp.Cookies()) != 1 {
			t.Fatal("unexpected number of session cookies")
		}
		s.cookie = resp.Cookies()[0]
		if s.cookie.Name != "__Host-lpmm-ops" || !s.cookie.Secure || !s.cookie.HttpOnly {
			t.Fatal("invalid ops cookie")
		}
	} else if len(resp.Cookies()) != 0 {
		t.Fatal("unexpected ticket change")
	}
	if status == 403 {
		var problem struct {
			Code    string `json:"code"`
			Request string `json:"requestId"`
		}
		requireOK(t, json.Unmarshal(raw, &problem))
		if problem.Code != "FORBIDDEN" || problem.Request != request {
			t.Fatal("wrong error code or request identity")
		}
		var fields map[string]json.RawMessage
		requireOK(t, json.Unmarshal(raw, &fields))
		for name, v := range fields {
			if name != "code" && name != "requestId" && string(v) != `""` {
				t.Fatalf("unexpected data on refusal: %s", name)
			}
		}
	}
	return raw, request
}

// Compare all stored rows except the append-only authorization log. Only
// hashes leave the isolated schema. No account data or key is printed.
func obSnapshot(t *testing.T, d *database) string {
	t.Helper()
	rows, err := d.b.Query(t.Context(), `SELECT tablename FROM pg_catalog.pg_tables
      WHERE schemaname=current_schema() AND tablename<>'access_events' ORDER BY tablename`)
	requireOK(t, err)
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	requireOK(t, err)
	for _, required := range []string{"journals", "ledger_accounts", "access_users", "ops_commands", "registry_events", "ops_receipts"} {
		if !slices.Contains(tables, required) {
			t.Fatal("incomplete database snapshot", required)
		}
	}
	queries := make([]string, 0, len(tables))
	for i, name := range tables {
		queries = append(queries, fmt.Sprintf(`SELECT %d AS n, count(*) AS sz, coalesce(string_agg(h,',' ORDER BY h),'') AS hashes
          FROM (SELECT encode(sha256(convert_to(to_jsonb(r)::text,'UTF8')),'hex') AS h FROM %s r) x`,
			i, pgx.Identifier{name}.Sanitize()))
	}
	sql := `SELECT encode(sha256(convert_to(string_agg(row(n,sz,hashes)::text,'|' ORDER BY n),'UTF8')),'hex')
        FROM (` + strings.Join(queries, " UNION ALL ") + `) all_rows`
	var result string
	requireOK(t, d.b.QueryRow(t.Context(), sql).Scan(&result))
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(tables, "|")+"|"+result)))
}

// Detect accidental reuse across local revisions. This hash is not a
// signed build identity or an independent attestation of a release candidate.
func obSource(t *testing.T) string {
	t.Helper()
	const root = "../../.."
	names := []string{"backend/go.mod", "backend/go.sum", "backend/tests/integration/ops_acceptance_test.go",
		"tests/fixtures/ops-writes.json", "contracts/operations.openapi.json"}
	for _, sub := range []string{"backend/internal", "backend/db"} {
		err := filepath.WalkDir(filepath.Join(root, sub), func(path string, entry fs.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if !entry.IsDir() && (strings.HasSuffix(path, ".sql") || strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go")) {
				rel, err := filepath.Rel(root, path)
				if err != nil {
					return err
				}
				names = append(names, filepath.ToSlash(rel))
			}
			return nil
		})
		requireOK(t, err)
	}
	slices.Sort(names)
	h := sha256.New()
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join(root, name))
		requireOK(t, err)
		_, err = fmt.Fprintf(h, "%x  %s\n", sha256.Sum256(raw), name)
		requireOK(t, err)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// Read both bounds on the same PostgreSQL clock as access_events.occurred_at.
// The go test JSON encoder may consume a subtest start after the request.
func obClock(t *testing.T, d *database) time.Time {
	t.Helper()
	var at time.Time
	requireOK(t, d.b.QueryRow(t.Context(), "SELECT clock_timestamp()").Scan(&at))
	return at.UTC()
}

func TestOpsReadOnlyWrites(t *testing.T) {
	source := obSource(t)
	d := regBench(t)
	paths, err := filepath.Glob("../../db/migrations/*.sql")
	requireOK(t, err)
	for _, path := range paths {
		if name := strings.TrimSuffix(filepath.Base(path), ".sql"); name > "00028_recipients" {
			extendSchema(t, d.database, name)
		}
	}
	expect(t, d.b, `to_regclass('ops_book_exports') IS NOT NULL AND to_regclass('ops_recon_explanations') IS NOT NULL
AND to_regclass('ops_pending_payments') IS NOT NULL AND to_regclass('ops_movement_reversals') IS NOT NULL
AND to_regclass('ops_recon_banks') IS NOT NULL AND to_regclass('ops_policy_versions') IS NOT NULL AND to_regclass('ops_resume_proofs') IS NOT NULL`)
	user := consoleSubject(t, d.database, id.Profile{Organization: "issuer", Principal: "reader", Role: id.OpsReader,
		Accounts: []id.Account{{ID: "CP-011", Name: "customer"}},
		Grants:   []string{"OPS_CONTEXT", "BALANCE_READ", "JOURNAL_READ", "CHECKS_READ", "CONFIG_READ", "RISK_READ", "BENEFICIARY_READ", "HEALTH_READ", "STAFF_READ", "RECON_READ", "REGISTRY_READ", "CASH_READ", "SETTLEMENT_READ", "EXTERNAL_READ", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"}}, true)
	apply(t.Context(), d.a, limitsFor("", 0, dailyRule("500000"))).check(t, nil, false)
	items := obVectors(t)
	client := obStart(t, user, postgres.NewProtected(d.a, d.key), items)
	// Reading both reports is allowed. Export still needs an explicit
	// writing role and the export grant, independently of financial access.
	client.call(t, "GET", "/ops/v1/balances?tab=balances&limit=1", nil, 200)
	client.call(t, "GET", "/ops/v1/journals?limit=1", nil, 200)
	client.call(t, "GET", "/ops/v1/movements?limit=1", nil, 200)
	client.call(t, "GET", "/ops/v1/movements/pending?limit=1", nil, 200)
	seen := make(map[string]bool)
	var previousEnd time.Time
	for _, name := range slices.Sorted(maps.Keys(items)) {
		t.Run(name, func(t *testing.T) {
			v := items[name]
			raw, op := v.payload(t)
			before := obSnapshot(t, d.database)
			start := obClock(t, d.database)
			_, request := client.call(t, v.Method, v.Path, raw, 403)
			end := obClock(t, d.database)
			if seen[request] || seen[op] {
				t.Fatal("duplicate evidence")
			}
			seen[request], seen[op] = true, true
			var audit string
			var at time.Time
			requireOK(t, d.b.QueryRow(t.Context(), `SELECT occurred_at,encode(sha256(convert_to(to_jsonb(a)::text,'UTF8')),'hex')
                FROM access_events a WHERE request_id=$1 AND entity_id='issuer' AND principal='reader'
                AND site='ops' AND peer='127.0.0.1' AND revision=1 AND outcome='DENIED'
                AND action=$2 AND resource=$3 AND target=$4`, request, v.Action, v.Resource, v.Target).Scan(&at, &audit))
			expect(t, d.b, "(SELECT count(*)=1 FROM access_events WHERE request_id=$1)", request)
			after := obSnapshot(t, d.database)
			if before != after {
				t.Fatal("business data changed after a denied write")
			}
			if !start.After(previousEnd) || !start.Before(end) || at.Before(start) || at.After(end) {
				t.Fatal("audit outside database request window")
			}
			previousEnd = end
			from, captured, until := start.Format(time.RFC3339Nano), at.UTC().Format(time.RFC3339Nano), end.Format(time.RFC3339Nano)
			binding := strings.Join([]string{op, request, from, captured, until, audit}, "\n")
			payload := fmt.Sprintf("%s\n%s\n%s\n%s", v.Method, v.Path, request, raw)
			event, err := json.Marshal(map[string]any{
				"callStart": from, "callEnd": until, "binding": fmt.Sprintf("%x", sha256.Sum256([]byte(binding))),
				"source": source, "operation": name, "operationId": op, "at": captured, "requestId": request,
				"action": v.Action, "resource": v.Resource, "target": v.Target, "route": v.Method + " " + v.Route, "role": user.user.Role,
				"status": 403, "request": fmt.Sprintf("%x", sha256.Sum256([]byte(payload))), "audit": audit, "before": before, "after": after,
			})
			requireOK(t, err)
			t.Logf("BG15_OB08 %s", event)
		})
	}
}

// OB13. The fixture injects only process-local monitor observations. It
// never contacts an exchange, emits a message or changes execution state.
func TestOpsHealthRefreshTLS(t *testing.T) {
	d := regBench(t)
	laterMigrations(t, d.database, "00028_recipients", "00043_wallet_recon")
	apply(t.Context(), d.a, limitsFor("", 0, dailyRule("500000"))).check(t, nil, false)
	p := id.Profile{Organization: "issuer", Principal: "monitor", Role: id.OpsReader, Grants: []string{"OPS_CONTEXT", "REGISTRY_READ", "HEALTH_READ", "OPS_ALL_ACCOUNTS", "OPS_ALL_PARTIES"}}
	reader := consoleSubject(t, d.database, p, true)
	store := postgres.NewProtected(d.a, d.key)
	c := obStart(t, reader, store, obVectors(t))
	at := time.Now().UTC().Add(-10 * time.Second)
	observe := func(state string, offset time.Duration) {
		if !store.ObserveSystem("issuer", "binance-trade", ops.Signal{State: state, At: at.Add(offset), Until: at.Add(time.Minute)}) {
			t.Fatal("monitor rejected input", state)
		}
	}
	read := func(want string) ops.HealthCard {
		t.Helper()
		raw, _ := c.call(t, "GET", "/ops/v1/health", nil, 200)
		var got ops.HealthSnapshot
		requireOK(t, json.Unmarshal(raw, &got))
		if len(got.Items) != 13 {
			t.Fatal("incomplete health coverage")
		}
		for _, v := range got.Items {
			if v.ID == "binance-trade" && v.State == want && v.Summary != "" && len(v.Diagnostics) == 0 {
				return v
			}
		}
		t.Fatal("missing card or unprivileged diagnostics", want)
		return ops.HealthCard{}
	}
	read("UNKNOWN")
	observe("ONLINE", 0)
	last := read("ONLINE").LastHealthyAt
	observe("DISCONNECTED", time.Second)
	broken := read("DISCONNECTED")
	if broken.Impact == "" || broken.LastHealthyAt != last || last == "" {
		t.Fatal("missing outage attribution")
	}
	observe("ONLINE", 2*time.Second)
	if read("ONLINE").LastHealthyAt == last || broken.State != "DISCONNECTED" {
		t.Fatal("stale or mutable snapshot")
	}
	expect(t, d.b, `(SELECT count(*)=4 FROM access_events WHERE principal='monitor' AND outcome='OK' AND resource='health')
 AND NOT EXISTS(SELECT FROM ops_commands) AND NOT EXISTS(SELECT FROM venue_orders)`)
}
