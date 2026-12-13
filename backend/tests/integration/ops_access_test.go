//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/httpapi"
	"github.com/ckanner/lp-mm/backend/internal/adapters/password"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func consoleSubject(t *testing.T, d *database, p id.Profile, enabled bool) authFixture {
	t.Helper()
	vault, e := password.New(bytes.Repeat([]byte{19}, 32), 4)
	requireOK(t, e)
	f := authFixture{database: d, Service: authn.Service{Repository: postgres.New(d.a), Verifier: vault, Rules: id.Rules{Failures: 3, LoginPerMinute: 100, UserPerSecond: 100, ClientPerSecond: 100, Idle: time.Minute, Absolute: time.Hour}},
		user: p, secret: rand.Text(), seed: make([]byte, 32), request: id.Request{Surface: p.Surface(), Organization: p.Organization, RequestID: rand.Text(), Address: "127.0.0.1"}}
	rand.Read(f.seed)
	c, e := vault.Enroll(p.Organization, p.Principal, f.secret, f.seed)
	requireOK(t, e)
	requireOK(t, f.update(t, postgres.IdentityChange{Profile: p, Enabled: enabled, Credential: c}))
	return f
}
func consoleAdmin() id.Profile {
	s := opsAdmin()
	g := append(s.Grants, "OPS_ALL_ACCOUNTS", "OPS_ALL_PARTIES", ops.ResourceID("issuer", "CREDIT_LIMIT", "client", "", ""))
	return id.Profile{Organization: "issuer", Principal: "finance", Role: id.Operator, TradingLead: true, Grants: g, Accounts: []id.Account{{ID: "client", Name: "客户"}, {ID: "internal", Name: "内部", Internal: true}}}
}
func consoleClient() id.Profile {
	return id.Profile{Organization: "issuer", Principal: "alice", Account: "client", Role: id.CustomerReader, Accounts: []id.Account{{ID: "client", Name: "客户"}}}
}
func TestOpsAccessIsolation(t *testing.T) {
	d, _ := opsSchema(t)
	extendSchema(t, d, "00011_identity")
	ctx := t.Context()
	manager := consoleSubject(t, d, consoleAdmin(), true)
	client := consoleSubject(t, d, consoleClient(), true)
	customerToken := client.login(t)
	adminToken := manager.login(t)
	auth := func(ticket authn.Ticket, input ops.Request) (any, error) {
		return postgres.New(d.a).RunOperations(ctx, manager.request, manager.Rules, ticket, input)
	}
	users := ops.Request{Query: ops.Query{Resource: "customer-users", ID: "client"}}
	for _, query := range []ops.Request{users, {Query: ops.Query{Resource: "risk"}}} {
		if data, e := auth(customerToken, query); !errors.Is(e, id.ErrLogin) || data != nil {
			t.Fatal(e, data)
		}
	}
	cfg := ops.Request{Command: ops.Change{OperationID: "confused", ResourceID: "USER_ADMIN", Reason: "must deny"}}
	if _, e := auth(adminToken, cfg); !errors.Is(e, id.ErrInvalid) {
		t.Fatal(e)
	}
	read := consoleAdmin()
	read.TradingLead = false
	read.Role, read.Principal, read.Grants = id.OpsReader, "reader", []string{"CASH_READ", "OPS_ALL_ACCOUNTS", "OPS_ALL_PARTIES"}
	reader := consoleSubject(t, d, read, true).login(t)
	if _, e := auth(reader, ops.Request{Query: ops.Query{Resource: "cash-events"}}); e != nil {
		t.Fatal(e)
	}
	for _, c := range []ops.Command{ops.CashEvent{}, ops.Reversal{}, ops.Review{}, ops.Allocation{}, ops.Followup{}, ops.Change{ResourceID: ops.ResourceID("issuer", "CREDIT_LIMIT", "client", "", "")}, ops.UserChange{Party: "client", Principal: "alice"}} {
		if data, e := auth(reader, ops.Request{Command: c}); !errors.Is(e, id.ErrDenied) || data != nil {
			t.Fatalf("reader accepted %T: %v", c, e)
		}
	}
	job := ops.UserChange{OperationID: "edit", Reason: "pre-checked", Party: "client", Principal: "alice", Role: "customer", ExpectedVersion: "1", Enabled: true}
	for _, field := range []string{"internal", "foreign", "self", "elevate", "missing"} {
		c := job
		switch field {
		case "internal":
			c.Party = "internal"
		case "foreign":
			c.Party = "foreign"
		case "self":
			c.Principal = "finance"
		case "elevate":
			c.Role = "operator"
		case "missing":
			c.Principal = "unregistered"
		}
		if data, e := auth(adminToken, ops.Request{Command: c}); e == nil || data != nil {
			t.Fatal(field, e)
		}
	}
	expect(t, d.a, "NOT EXISTS (SELECT FROM ops_commands)")
	data, e := auth(adminToken, ops.Request{Command: job})
	requireOK(t, e)
	if x := data.(ops.Receipt); x.Audit.NewValue != "customer / enabled" || x.Audit.Version != "2" {
		t.Fatal(x)
	}
	if _, e = postgres.New(d.b).Session(ctx, client.request, client.Rules, customerToken, id.Current); !errors.Is(e, id.ErrLogin) {
		t.Fatal("revoked ticket still accepted", e)
	}
	job.OperationID = "provider2"
	_, e = auth(adminToken, ops.Request{Command: job})
	opsWant(t, e, "VERSION_CONFLICT")
	// Synthetic invalid attempts exercise a real lockout. Unlocking cannot
	// change credentials or reopen an already spent one-time code.
	for i := 0; i < 3; i++ {
		_, e = client.Login(ctx, client.request, "alice", "invalid", "000000")
		if !errors.Is(e, id.ErrLogin) {
			t.Fatal(e)
		}
	}
	locked, e := auth(adminToken, users)
	requireOK(t, e)
	if p := locked.(ops.CustomerPage); len(p.Items) != 1 || !p.Items[0].Locked {
		t.Fatal(p)
	}
	job.ExpectedVersion, job.Unlock = "2", true
	_, e = auth(adminToken, ops.Request{Command: job})
	requireOK(t, e)
	job.ExpectedVersion, job.Unlock, job.Enabled, job.OperationID = "3", false, false, "disable"
	_, e = auth(adminToken, ops.Request{Command: job})
	requireOK(t, e)
	expect(t, d.a, `(SELECT NOT enabled AND NOT locked AND failures=0 AND revision=4 AND last_step>0 FROM access_users WHERE principal='alice')
 AND (SELECT count(*)=4 FROM access_revisions WHERE principal='alice')
 AND (SELECT count(*)=3 FROM ops_commands WHERE action='USER_ADMIN')
 AND NOT EXISTS(SELECT FROM access_sessions WHERE principal='alice')`)
	after := manager.user
	after.Accounts = nil
	requireOK(t, manager.update(t, postgres.IdentityChange{Profile: after, Enabled: true, Expected: 1}))
	if _, e = auth(adminToken, users); !errors.Is(e, id.ErrLogin) {
		t.Fatal(e)
	}
}

func TestOpsConsoleTLS(t *testing.T) {
	d, _ := opsSchema(t)
	extendSchema(t, d, "00025_fix_execution")
	extendSchema(t, d, "00011_identity")
	manager := consoleSubject(t, d, consoleAdmin(), true)
	client := consoleSubject(t, d, consoleClient(), false)
	opsTrade(t, d)
	opsCashAccounts(t, d)
	store := postgres.New(d.a)
	v := opsVerified("payment", "USDT", "200", "RECEIPT")
	apply(t.Context(), d.a, opsTrust(v)).check(t, nil, false)
	helper := httptest.NewTLSServer(http.NotFoundHandler())
	defer helper.Close()
	browser := helper.Client()
	browser.Timeout = 8 * time.Second
	browser.Transport.(*http.Transport).Proxy = nil
	ln, e := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{MinVersion: tls.VersionTLS13, Certificates: helper.TLS.Certificates})
	requireOK(t, e)
	const host = "ops.localhost:5182"
	b := httpapi.Browser{Site: id.Operations, Organization: "issuer", Origin: "https://" + host, Rules: manager.Rules}
	h := httpapi.Operations(ln)
	requireOK(t, (httpapi.Sessions{Browser: b, Login: manager.Login, Lookup: store.Session}).Bind(h))
	requireOK(t, (httpapi.OpsConsole{Browser: b, Run: store.RunOperations}).Bind(h))
	done := make(chan error, 1)
	go func() { done <- h.Run() }()
	defer func() {
		browser.CloseIdleConnections()
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		if err := h.Shutdown(ctx); err != nil {
			t.Error(err)
			_ = ln.Close()
		}
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-ctx.Done():
			t.Error("listener did not stop")
		}
	}()
	var cookie *http.Cookie
	var csrf string
	call := func(path string, payload any, want int, dest any) {
		t.Helper()
		var body []byte
		method := "GET"
		if payload != nil {
			method = "POST"
			body, e = json.Marshal(payload)
			requireOK(t, e)
		}
		req, err := http.NewRequestWithContext(t.Context(), method, "https://"+ln.Addr().String()+path, bytes.NewReader(body))
		requireOK(t, err)
		req.Host = host
		req.Header.Set("Origin", b.Origin)
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		resp, err := browser.Do(req)
		requireOK(t, err)
		defer func() { requireOK(t, resp.Body.Close()) }()
		raw, err := io.ReadAll(resp.Body)
		requireOK(t, err)
		if resp.StatusCode != want || resp.TLS.Version != tls.VersionTLS13 {
			t.Fatalf("%s got %d, want %d", path, resp.StatusCode, want)
		}
		if want == 404 {
			return
		}
		if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("X-Request-ID") == "" {
			t.Fatal("missing response policy")
		}
		for _, secret := range []string{client.secret, manager.secret, "encrypted_factor", "password_hash", "last_step"} {
			if bytes.Contains(raw, []byte(secret)) {
				t.Fatal("credential leakage")
			}
		}
		if dest != nil {
			requireOK(t, json.Unmarshal(raw, dest))
		}
		if cookies := resp.Cookies(); len(cookies) > 0 {
			cookie = cookies[0]
			if !cookie.Secure || !cookie.HttpOnly || cookie.Name != "__Host-lpmm-ops" {
				t.Fatal("unprotected ticket")
			}
		}
	}
	call("/v1/session", nil, 404, nil)
	call("/ops/v1/risk", nil, 401, nil)
	var session struct {
		CSRF string `json:"csrf"`
	}
	call("/ops/v1/session/login", map[string]string{"username": manager.user.Principal, "password": manager.secret, "otp": manager.code()}, 200, &session)
	const path = "/ops/v1/customer-users"
	var p ops.CustomerPage
	call(path+"?party=client&limit=1", nil, 403, nil)
	csrf = authn.Issue().CSRF()
	call(path+"?party=client&limit=1", nil, 403, nil)
	csrf = session.CSRF
	call(path+"?party=client&limit=1", nil, 200, &p)
	if len(p.Items) != 1 || p.Items[0].Enabled || p.Items[0].Role != "platform-reader" {
		t.Fatal(p)
	}
	c := ops.UserChange{OperationID: "activate", Reason: "matched", Party: "client", Principal: "alice", Role: "customer", ExpectedVersion: "1", Enabled: true}
	csrf = ""
	call(path, c, 403, nil)
	csrf = session.CSRF
	var receipt, again ops.Receipt
	call(path, c, 200, &receipt)
	call(path, c, 200, &again)
	sameReceipt(t, receipt, again)
	call("/ops/v1/operations/activate", nil, 200, &again)
	sameReceipt(t, receipt, again)
	if receipt.Audit.ResourceID != "alice" || receipt.Audit.Version != "2" || receipt.Audit.Actor != "finance" {
		t.Fatal(receipt)
	}
	c.OperationID = "conflict"
	c.Enabled = false
	call(path, c, 409, nil)
	call("/ops/v1/customer-users?party=internal", nil, 403, nil)
	call("/ops/v1/catalogue?section=parties", nil, 200, nil)
	call("/ops/v1/traces/O1", nil, 200, nil)
	call("/ops/v1/counterparties/client/capacity", nil, 200, nil)
	call("/ops/v1/obligations/S-1", nil, 200, nil)
	x := v.Event
	x.OperationID, x.Reason = "cash", "verified"
	var payment ops.Receipt
	call("/ops/v1/cash-events", x, 200, &payment)
	if payment.Journal == nil || payment.Journal.Amount != "200" {
		t.Fatal(payment)
	}
	x.OperationID = "again"
	call("/ops/v1/cash-events", x, 409, nil)
	var ledger ops.CashPage
	call("/ops/v1/cash-events?party=client", nil, 200, &ledger)
	if len(ledger.Journal) != 1 || ledger.Journal[0] != *payment.Journal {
		t.Fatal(ledger)
	}
	var audit string
	requireOK(t, d.a.QueryRow(t.Context(), `SELECT coalesce(jsonb_agg(receipt)::text,'') FROM ops_receipts`).Scan(&audit))
	if strings.Contains(audit, manager.secret) || strings.Contains(audit, client.secret) || strings.Contains(audit, csrf) || strings.Contains(audit, cookie.Value) {
		t.Fatal("sensitive audit entry")
	}
	expect(t, d.a, "(SELECT count(*)=2 FROM ops_commands) AND (SELECT count(*)=1 FROM cash_evidence) AND EXISTS(SELECT FROM access_events WHERE outcome='REJECTED')")
}

func TestOpsCustomerSnapshot(t *testing.T) {
	d, _ := opsSchema(t)
	extendSchema(t, d, "00011_identity")
	manager := consoleSubject(t, d, consoleAdmin(), true)
	ticket := manager.login(t)
	ctx := t.Context()
	read := func(cursor string) ops.CustomerPage {
		in := ops.Request{Query: ops.Query{Resource: "customer-users", ID: "client", Limit: 1, Cursor: cursor}}
		raw, e := postgres.New(d.a).RunOperations(ctx, manager.request, manager.Rules, ticket, in)
		requireOK(t, e)
		p := raw.(ops.CustomerPage)
		stamp, e := time.Parse("2006-01-02T15:04:05.000Z", p.AsOf)
		requireOK(t, e)
		if stamp.IsZero() || stamp.Before(time.Now().Add(-time.Minute)) || stamp.After(time.Now().Add(time.Second)) {
			t.Fatal(p.AsOf)
		}
		return p
	}
	if empty := read(""); len(empty.Items) != 0 || empty.NextCursor != "" {
		t.Fatal(empty)
	}
	for _, name := range []string{"zulu", "alpha", "delta"} {
		user := consoleClient()
		user.Principal = name
		consoleSubject(t, d, user, true)
	}
	cursor := ""
	for i, want := range []string{"delta", "alpha", "zulu"} {
		p := read(cursor)
		if len(p.Items) != 1 || p.Items[0].Principal != want || (p.NextCursor == "") != (i == 2) {
			t.Fatal(p)
		}
		cursor = p.NextCursor
	}
}
