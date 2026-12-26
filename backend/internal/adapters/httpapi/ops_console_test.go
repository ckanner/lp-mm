package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/ut"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

// opsExamples holds a command for every route that takes one.
func opsExamples(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	raw, e := os.ReadFile("../../../../web/test/fixtures/operations.json")
	if e != nil {
		t.Fatal(e)
	}
	var examples map[string]json.RawMessage
	if e = json.Unmarshal(raw, &examples); e != nil {
		t.Fatal(e)
	}
	system, e := os.ReadFile("../../../../web/test/fixtures/operations-new.json")
	if e != nil || json.Unmarshal(system, &examples) != nil {
		t.Fatal("system fixtures")
	}
	registryRaw, err := os.ReadFile("../../../../web/test/fixtures/registry-commands.json")
	if err != nil || json.Unmarshal(registryRaw, &examples) != nil {
		t.Fatal("registry fixtures")
	}
	policyRaw, err := os.ReadFile("../../../../web/test/fixtures/board-commands.json")
	if err != nil || json.Unmarshal(policyRaw, &examples) != nil {
		t.Fatal("policy fixtures")
	}
	finance, err := os.ReadFile("../../../../web/test/fixtures/finance-commands.json")
	if err != nil || json.Unmarshal(finance, &examples) != nil {
		t.Fatal("finance fixtures")
	}
	customers, err := os.ReadFile("../../../../web/test/fixtures/wallet-review.json")
	var desk map[string]json.RawMessage
	if err != nil || json.Unmarshal(customers, &desk) != nil {
		t.Fatal("wallet fixtures")
	}
	examples["walletDecision"], examples["recoveryDecision"] = desk["decision"], desk["agreement"]
	rates, err := os.ReadFile("../../../../web/test/fixtures/wallet-policy.json")
	if err != nil || json.Unmarshal(rates, &examples) != nil {
		t.Fatal("wallet policy fixtures")
	}
	examples["fieldView"], examples["paperView"] = desk["fieldView"], desk["paperView"]
	entries, err := os.ReadFile("../../../../web/test/fixtures/movements.json")
	var moves map[string]json.RawMessage
	if err != nil || json.Unmarshal(entries, &moves) != nil {
		t.Fatal("movement fixtures")
	}
	var confirmed map[string]json.RawMessage
	if json.Unmarshal(moves["receipt"], &confirmed) != nil {
		t.Fatal("movement command")
	}
	var quote map[string]json.RawMessage
	if json.Unmarshal(moves["receiptPreview"], &quote) != nil || quote["snapshot"] == nil {
		t.Fatal("movement preview")
	}
	confirmed["snapshot"] = quote["snapshot"]
	examples["previewMovement"] = moves["receipt"]
	examples["registerMovement"], err = json.Marshal(confirmed)
	if err != nil {
		t.Fatal(err)
	}
	return examples
}

func opsSample(t *testing.T, route opsRoute, examples map[string]json.RawMessage) (path, body string) {
	t.Helper()
	path = strings.ReplaceAll(route.path, ":id", "B-301")
	path = strings.ReplaceAll(path, ":findingId", stringValue(t, examples["followup"], "findingId"))
	for _, pair := range [][2]string{{"role!", "role=FEE&owner=issuer&subaccount=maker&currency=USD"}, {"scope!", "scope=operations"}, {"tab!", "tab=balances"}, {"section!", "section=risk"}, {"party!", "party=client"}, {"operationId!", "operationId=op"}, {"reference!", "reference=trade.7%3Aside%2Fpart"}} {
		if strings.Contains(route.parameters, pair[0]) {
			path += "?" + pair[1]
		}
	}
	if route.resource == "rule-history" {
		path += "&actor=finance&resourceId=rule"
	}
	if route.method == "POST" {
		body = string(examples[strings.ToLower(route.body[:1])+route.body[1:]])
	}
	return path, body
}

func TestOpsListener(t *testing.T) {
	b := browserFor(id.Operations)
	h := Operations(inertListener{})
	o := OpsConsole{Browser: b}
	if o.Bind(h) != id.ErrInvalid {
		t.Fatal("missing runner")
	}
	tk := authn.Issue()
	var in ops.Request
	var calls int
	var fail error
	var response any = ops.Receipt{OperationID: "op"}
	o.Run = func(_ context.Context, r id.Request, rules id.Rules, k authn.Ticket, i ops.Request) (any, error) {
		calls++
		if r.Surface != id.Operations || k.Cookie() != tk.Cookie() || r.Organization != b.Organization || rules != b.Rules {
			t.Fatal("wrong boundary")
		}
		in = i
		return response, fail
	}
	other := o
	other.Site = id.Platform
	if other.Bind(Operations(inertListener{})) != id.ErrInvalid {
		t.Fatal("wrong browser surface")
	}
	if o.Bind(Platform(inertListener{})) != id.ErrInvalid || o.Bind(server.New()) != id.ErrInvalid {
		t.Fatal("platform route accepted")
	}
	if e := o.Bind(h); e != nil {
		t.Fatal(e)
	}
	cookie := b.cookie() + "=" + tk.Cookie()
	call := func(method, path, body string, status int, extra ...string) {
		t.Helper()
		headers := append([]string{"Cookie", cookie, "X-CSRF-Token", tk.CSRF()}, extra...)
		out := browserCall(h, b, method, path, body, headers...)
		if out.Code != status {
			t.Fatalf("%s %s expected %d, got %d %s", method, path, status, out.Code, out.Body.String())
		}
		if out.Code != 404 && string(out.Result().Header.Peek("Cache-Control")) != "no-store" {
			t.Fatal("cacheable")
		}
	}
	examples := opsExamples(t)
	for _, route := range consoleRoutes {
		path, body := opsSample(t, route, examples)
		if route.method == "GET" {
			call("GET", path, "", 200)
			if in.Query.Resource != route.resource || in.Command != nil {
				t.Fatal(in)
			}
		} else {
			call("POST", path, body, 200)
			if in.Command == nil || in.Command.CommandID() == "" {
				t.Fatal(in)
			}
			if c, ok := in.Command.(ops.Followup); ok && c.Batch != "B-301" {
				t.Fatal(c)
			}
			if c, ok := in.Command.(ops.WalletDecision); ok && (c.ApplicationID != "B-301" || c.Version != "2" || c.ExpectedVersion != "1" || c.Action != "REJECT" || c.ReasonCode != "DOCUMENT_BLURRED") {
				t.Fatal(c)
			}
			if c, ok := in.Command.(ops.RecoveryDecision); ok && (c.RecoveryID != "B-301" || c.ExpectedVersion != "1" || c.Consent != "AGREE" || c.Reason != "证件与开户资料一致") {
				t.Fatal(c)
			}
			if c, ok := in.Command.(ops.FieldView); ok && (!c.Valid() || c.Section != "NAME") {
				t.Fatal(c)
			}
			if c, ok := in.Command.(ops.PaperView); ok && (!c.Valid() || c.Page != "1") {
				t.Fatal(c)
			}
			if c, ok := in.Command.(ops.PolicyProposal); ok && (c.Kind != "WITHDRAW_LIMITS" || c.Key != "USD" || c.ExpectedVersion != "3" || len(c.Content) != 6 || *c.Content["single_limit"] != "150" || c.Content["review_single_limit"] != nil) {
				t.Fatal(c)
			}
			if c, ok := in.Command.(ops.PolicyDecision); ok && (c.ProposalID != "B-301" || c.Consent != "AGREE") {
				t.Fatal(c)
			}
			if c, ok := in.Command.(ops.PolicyStop); ok && (c.Kind != "WALLET_CONTROL" || c.Key != "WITHDRAWAL") {
				t.Fatal(c)
			}
			if c, ok := in.Command.(ops.Review); ok && c.ExternalID != "B-301" {
				t.Fatal(c)
			}
			if c, ok := in.Command.(ops.HedgeResume); ok && (c.ExternalID != "B-301" || c.Terminal != "CANCELED" || c.Filled != "0.06" || c.ExpectedVersion != "5") {
				t.Fatal(c)
			}
		}
	}
	if calls != len(consoleRoutes) {
		t.Fatal(calls)
	}
	const customer = "/ops/v1/wallet/"
	call("GET", customer+"customers?status=REFUSED&kind=INDIVIDUAL&search=abc&from=2026-12-01T00:00:00.000Z&until=2026-12-02T00:00:00.000Z&limit=20&cursor=next", "", 200)
	if in.Query != (ops.Query{Resource: "wallet-customers", Status: "REFUSED", Kind: "INDIVIDUAL", Search: "abc", From: "2026-12-01T00:00:00.000Z", Until: "2026-12-02T00:00:00.000Z", Limit: 20, Cursor: "next"}) {
		t.Fatal("a filter of the customers is lost", in.Query)
	}
	call("GET", customer+"applications/APP-1?version=2", "", 200)
	if in.Query != (ops.Query{Resource: "wallet-application", ID: "APP-1", Version: "2"}) {
		t.Fatal("another version", in.Query)
	}
	for _, bad := range []string{"customers?version=2", "customers?email=a", "customers?limit=201", "applications/APP-1?version=", "applications/APP-1?version=1&version=2", "applications/APP-1?limit=2"} {
		call("GET", customer+bad, "", 400)
	}
	decision := string(examples["walletDecision"])
	for _, change := range [][2]string{{"{", `{"actor":"compliance-b",`}, {"{", `{"applicationId":"APP-2",`}, {`"note"`, `"Note"`}, {`"consent": ""`, `"consent": null`}} {
		altered := strings.Replace(decision, change[0], change[1], 1)
		if altered == decision {
			t.Fatal("test failed to alter the decision")
		}
		call("POST", customer+"applications/APP-1/decisions", altered, 400)
	}
	call("GET", customer+"recoveries?status=EXPIRED&kind=LOST_TOTP&search=abc&from=2026-12-01T00:00:00.000Z&until=2026-12-02T00:00:00.000Z&limit=20&cursor=next", "", 200)
	if in.Query != (ops.Query{Resource: "wallet-recoveries", Status: "EXPIRED", Kind: "LOST_TOTP", Search: "abc", From: "2026-12-01T00:00:00.000Z", Until: "2026-12-02T00:00:00.000Z", Limit: 20, Cursor: "next"}) {
		t.Fatal("a filter of the recoveries is lost", in.Query)
	}
	for _, bad := range []string{"recoveries?version=2", "recoveries/REC-1?version=1", "recoveries/REC-1?limit=2"} {
		call("GET", customer+bad, "", 400)
	}
	agreement := string(examples["recoveryDecision"])
	for _, change := range [][2]string{{"{", `{"actor":"compliance-b",`}, {"{", `{"recoveryId":"REC-2",`}, {`"reason"`, `"Reason"`}} {
		altered := strings.Replace(agreement, change[0], change[1], 1)
		if altered == agreement {
			t.Fatal("test failed to alter the decision")
		}
		call("POST", customer+"recoveries/REC-1/decisions", altered, 400)
	}
	call("GET", customer+"policy-proposals?status=STALE&kind=WITHDRAW_FEES&key=USD_SWIFT%2FSHA&limit=20&cursor=next", "", 200)
	if in.Query != (ops.Query{Resource: "wallet-proposals", Status: "STALE", Kind: "WITHDRAW_FEES", ResourceID: "USD_SWIFT/SHA", Limit: 20, Cursor: "next"}) {
		t.Fatal("a filter of the proposals is lost", in.Query)
	}
	for _, bad := range []string{"policies?kind=WITHDRAW_FEES", "policies?limit=2", "policy-proposals?resourceId=USD", "policy-proposals?limit=201", "policy-proposals?key="} {
		call("GET", customer+bad, "", 400)
	}
	// A number is text, every column is named once, and nobody says who asks.
	for _, x := range []struct{ name, path, old, next string }{
		{"policyProposal", "policy-proposals", `"150"`, `150`}, {"policyProposal", "policy-proposals", `"150"`, `{"n":"150"}`}, {"policyProposal", "policy-proposals", "{", `{"requestedBy":"policy-b",`},
		{"policyProposal", "policy-proposals", `"single_limit"`, `"single_limit":"1","single_limit"`}, {"policyProposal", "policy-proposals", `"reason"`, `"Reason"`},
		{"policyDecision", "policy-proposals/P-1/decisions", "{", `{"proposalId":"P-2",`}, {"policyDecision", "policy-proposals/P-1/decisions", `"AGREE"`, "null"},
		{"policyStop", "policy-stops", "{", `{"content":{"halted":"false"},`}, {"policyStop", "policy-stops", "{", `{"expectedVersion":"1",`},
	} {
		altered := strings.Replace(string(examples[x.name]), x.old, x.next, 1)
		if altered == string(examples[x.name]) {
			t.Fatal("test failed to alter the command")
		}
		call("POST", customer+x.path, altered, 400)
	}
	const register = "/ops/v1/movements"
	const preview = register + "/preview"
	call("GET", register+"?limit=200&party=alice&kind=RECEIPT&currency=USD", "", 200)
	if in.Query.Party != "alice" || in.Query.Limit != 200 || in.Query.Kind != "RECEIPT" || in.Query.Currency != "USD" {
		t.Fatal(in)
	}
	call("GET", register+"?limit=201", "", 400)
	const pending = register + "/pending"
	call("GET", pending+"?kind=DELIVERY&party=alpha&currency=USDT&limit=200&cursor=next&from=2026-12-01T00:00:00.000Z&until=2026-12-02T00:00:00.000Z", "", 200)
	if q := in.Query; q.Resource != "pending-movements" || q.Party != "alpha" || q.Currency != "USDT" || q.Limit != 200 || q.Kind != "DELIVERY" ||
		q.Cursor != "next" || q.From != "2026-12-01T00:00:00.000Z" || q.Until != "2026-12-02T00:00:00.000Z" {
		t.Fatal(in)
	}
	for _, bad := range []string{"limit=201", "limit=0", "limit=02", "kind=DEPOSIT&kind=RECEIPT", "proof=plain", "party="} {
		call("GET", pending+"?"+bad, "", 400)
	}
	call("POST", register, string(examples["previewMovement"]), 400)
	call("POST", preview, string(examples["registerMovement"]), 400)
	call("POST", preview, "[]", 400)
	valid := string(examples["registerMovement"])
	for _, invalid := range []string{strings.Replace(valid, `"network":"",`, "", 1), strings.Replace(valid, `"network":""`, `"network":null`, 1), strings.Replace(valid, `"network":""`, `"Network":""`, 1)} {
		if invalid == valid {
			t.Fatal("test failed to alter payload")
		}
		call("POST", register, invalid, 400)
	}
	call("GET", "/ops/v1/reconciliations/B-301?findingId=D-301-3&limit=30&cursor=next", "", 200)
	if in.Query.ID != "B-301" || in.Query.FindingID != "D-301-3" || in.Query.Limit != 30 || in.Query.Cursor != "next" {
		t.Fatal(in)
	}
	call("GET", "/ops/v1/reconciliations?findingId=D-301-3", "", 400)
	call("GET", "/ops/v1/cash-events?limit=2&cursor=x&party=a", "", 200)
	if in.Query.Limit != 2 || in.Query.Cursor != "x" || in.Query.ID != "a" {
		t.Fatal(in)
	}
	call("GET", "/ops/v1/traces/trade.7", "", 200)
	token := "T.F1.37." + strings.Repeat("a", 64)
	call("GET", "/ops/v1/traces/trade.7?cursor="+token, "", 200)
	if in.Query != (ops.Query{Resource: "traces", ID: "trade.7", Cursor: token}) {
		t.Fatal("trace cursor or reference was lost")
	}
	for _, bad := range []string{"limit=1", "cursor=", "cursor=a&cursor=b", "cursor=x&scope=other"} {
		call("GET", "/ops/v1/traces/O1?"+bad, "", 400)
	}
	const byReference = "/ops/v1/traces?reference="
	value := "a.1%3Af%2FQ" + strings.Repeat("z", 121)
	call("GET", byReference+value+"&cursor="+token, "", 200)
	if in.Query != (ops.Query{Resource: "traces", ID: "a.1:f/Q" + strings.Repeat("z", 121), Cursor: token}) {
		t.Fatal("extended reference was not forwarded verbatim")
	}
	for _, bad := range []string{"", value + "x", "%2Funknown", "hello+world", "two%26parts", "bad%252Fquoting", "a%00b", "%23tag", "X&reference=Y", "X&limit=1", "X&cursor=a&cursor=b", "X&entity=other"} {
		call("GET", byReference+bad, "", 400)
	}
	call("GET", "/ops/v1/traces?cursor="+token, "", 400)
	call("GET", "/ops/v1/traces/O1?reference=other", "", 400)
	call("GET", "/ops/v1/checkup?currency=EUR&section=RED&limit=8&cursor="+token, "", 200)
	if in.Query != (ops.Query{Resource: "checkup", Currency: "EUR", Section: "RED", Limit: 8, Cursor: token}) || in.Command != nil {
		t.Fatal("preview target lost", in)
	}
	call("GET", "/ops/v1/checkup", "", 200)
	if in.Query != (ops.Query{Resource: "checkup"}) {
		t.Fatal("preview changed current checkup", in)
	}
	const historyPath = "/ops/v1/rule-history?"
	call("GET", historyPath+"operationId=action&actor=lead&resourceId=field", "", 200)
	if in.Query != (ops.Query{Resource: "rule-history", ID: "action", Actor: "lead", ResourceID: "field"}) || in.Command != nil {
		t.Fatal(in)
	}
	for _, invalid := range []string{"actor=lead&resourceId=field", "operationId=action&resourceId=field", "operationId=action&actor=lead", "operationId=action&actor=lead&resourceId=field&actor=other", "operationId=action&actor=lead&resourceId=field&entity=other", "operationId=action&actor=lead&resourceId=field&cursor=x"} {
		call("GET", historyPath+invalid, "", 400)
	}
	const tradePath = "/ops/v1/audit-log?scope=trading"
	call("GET", tradePath+"&actor=dealer&party=client&resourceId=Q100&action=QUOTE_ADJUSTED&limit=50&cursor=abc", "", 200)
	if in.Query != (ops.Query{Resource: "audit-log", Scope: "trading", Actor: "dealer", ID: "client", ResourceID: "Q100", Action: "QUOTE_ADJUSTED", Limit: 50, Cursor: "abc"}) || in.Command != nil {
		t.Fatal("wrong trading audit scope", in.Query)
	}
	for _, filter := range []string{"party=client.1%3AHK&scope=trading", "scope=trading&party=client.1:HK"} {
		call("GET", "/ops/v1/audit-log?"+filter, "", 200)
		if in.Query.ID != "client.1:HK" || in.Query.Scope != "trading" {
			t.Fatal("lost historical trading institution")
		}
	}
	for _, path := range []string{"/ops/v1/cash-events?party=client.1", "/ops/v1/audit-log?party=client.1&scope=operations", "/ops/v1/audit-log?party=client:1&scope=configuration", historyPath + "operationId=client.1&actor=lead&resourceId=field"} {
		call("GET", path, "", 400)
	}
	for _, invalid := range []string{"party=client%2F1", "party=client%253A1", "party=.client", "party=client&party=other", "actor=dealer&actor=other", "party=" + strings.Repeat("p", 65), "entity=other", "resourceId="} {
		call("GET", tradePath+"&"+invalid, "", 400)
	}
	call("GET", "/ops/v1/audit-log?scope=configuration&actor=staff&action=LOGIN&resourceId=admin&from=a&until=b", "", 200)
	if in.Query.Scope != "configuration" || in.Query.Actor != "staff" || in.Query.Action != "LOGIN" || in.Query.ResourceID != "admin" || in.Query.From != "a" || in.Query.Until != "b" {
		t.Fatal(in)
	}
	call("GET", "/ops/v1/recipients?ownerKind=CUSTOMER&party=user&channel=wire&status=ACTIVE&currency=USD&id=a", "", 200)
	if in.Query.OwnerKind != "CUSTOMER" || in.Query.Party != "user" || in.Query.Channel != "wire" || in.Query.ID != "a" || in.Query.Status != "ACTIVE" || in.Query.Currency != "USD" {
		t.Fatal(in)
	}
	call("GET", "/ops/v1/externals?kind=CEX&search=desk", "", 200)
	if in.Query.Kind != "CEX" || in.Query.Search != "desk" {
		t.Fatal(in)
	}
	call("GET", "/ops/v1/journals?referenceType=CLIENT_ORDER&reference=X&party=alpha&ledgerKey=a&limit=200", "", 200)
	if in.Query.ReferenceType != "CLIENT_ORDER" || in.Query.Reference != "X" || in.Query.Party != "alpha" || in.Query.LedgerKey != "a" || in.Query.Limit != 200 {
		t.Fatal(in)
	}
	for _, x := range []struct{ path, resource, prefix string }{
		{"/ops/v1/external-orders/H-11/review", "review", "L."},
		{"/ops/v1/operations/op", "operations", "R."},
	} {
		cursor := x.prefix + "F1.50." + strings.Repeat("a", 64)
		call("GET", x.path+"?cursor="+cursor, "", 200)
		if in.Query.Resource != x.resource || in.Query.Cursor != cursor {
			t.Fatal("review cursor was not passed to the selected route")
		}
		call("GET", x.path+"?cursor=x&cursor=y", "", 400)
		call("GET", x.path+"?limit=2", "", 400)
	}
	linkToken := "L.50." + strings.Repeat("a", 64)
	call("GET", "/ops/v1/journals/J-CASH-2?cursor="+linkToken, "", 200)
	if in.Query.Resource != "journal" || in.Query.ID != "J-CASH-2" || in.Query.Cursor != linkToken {
		t.Fatal(in)
	}
	call("GET", "/ops/v1/journals/J-CASH-2?cursor=x&cursor=y", "", 400)
	call("GET", "/ops/v1/journals/J-CASH-2?limit=2", "", 400)
	call("GET", "/ops/v1/balances?tab=balances&category=FEE&limit=150", "", 200)
	if in.Query.Tab != "balances" || in.Query.BookCategory != "FEE" || in.Query.Limit != 150 {
		t.Fatal(in)
	}
	call("GET", "/ops/v1/balances?tab=settlement&party=alpha&venue=demo", "", 200)
	if in.Query.Party != "alpha" || in.Query.Venue != "demo" {
		t.Fatal(in)
	}
	call("GET", "/ops/v1/reconciliations/B-301/board?layer=EXTERNAL&view=issues&asset=USD", "", 200)
	if in.Query.ID != "B-301" || in.Query.View != "issues" || in.Query.Layer != "EXTERNAL" || in.Query.Asset != "USD" {
		t.Fatal(in)
	}
	response = ops.Obligation{ID: "S-1", Sources: []ops.Source{{ID: "one", Account: "desk-A"}}}
	detail := browserCall(h, b, "GET", "/ops/v1/obligations/S-1?limit=30", "", "Cookie", cookie, "X-CSRF-Token", tk.CSRF())
	if detail.Code != 200 || strings.Contains(detail.Body.String(), `"allocationOnly"`) || !strings.Contains(detail.Body.String(), `"account":"desk-A"`) {
		t.Fatal("detail contains a receipt-only field or is missing its source alias")
	}
	response = ops.Receipt{OperationID: "op", Current: ops.Obligation{AllocationOnly: true, ID: "S-1"}}
	ack := browserCall(h, b, "GET", "/ops/v1/operations/op", "", "Cookie", cookie, "X-CSRF-Token", tk.CSRF())
	if ack.Code != 200 || !strings.Contains(ack.Body.String(), `"allocationOnly":true`) {
		t.Fatal("missing receipt-only marker")
	}
	response = ops.Receipt{OperationID: "op"}
	start := calls
	call("GET", "/ops/v1/journals?limit=201", "", 400)
	call("GET", "/ops/v1/balances?limit=3", "", 400)
	call("GET", "/ops/v1/journals/J-1?party=client", "", 400)
	call("GET", "/ops/v1/reconciliations/B-301/board?limit=101", "", 400)
	call("POST", "/ops/v1/reconciliations/B-302/banks", string(examples["bankEntry"]), 400)
	call("POST", "/ops/v1/reconciliations/B-302/verifications", string(examples["verification"]), 400)
	call("POST", "/ops/v1/balances/export", strings.Replace(string(examples["balanceExport"]), "{", `{"limit":100,`, 1), 400)
	call("POST", "/ops/v1/externals", strings.Replace(string(examples["externalChange"]), "{", `{"bank":null,`, 1), 400)
	call("POST", "/ops/v1/externals", `{"id":"x","name":"bad","bank":{"phone":true}}`, 400)
	call("GET", "/ops/v1/accounts/preview?role=FEE&owner=issuer", "", 400)
	for _, extra := range [][]string{nil, {"X-CSRF-Token", authn.Issue().CSRF()}} {
		headers := append([]string{"Cookie", cookie}, extra...)
		if out := browserCall(h, b, "GET", "/ops/v1/risk", "", headers...); out.Code != 403 {
			t.Fatalf("read without the current tab's proof returned %d", out.Code)
		}
	}
	for _, bad := range []string{"catalogue", "catalogue?section=risk&section%21=users", "audit?operationId=.", "customer-users?party=a&party=b", "checkup?currency=", "checkup?currency=EUR&currency=USD", "checkup?currency=EUR&entity=y", "risk?actor=a", "risk?bad;%20=x", "cash-events?limit=0", "cash-events?limit=101", "cash-events?limit=01", "obligations/wrong.key", "risk?x=" + strings.Repeat("x", 1536)} {
		call("GET", "/ops/v1/"+bad, "", 400)
	}
	call("GET", "/ops/v1/risk", "", 401, "Cookie", "-")
	call("GET", "/ops/v1/risk", "", 403, "Origin", "https://platform.localhost")
	call("GET", "/ops/v1/risk", "", 400, "X-Account-ID", "client")
	call("POST", "/ops/v1/reversals", "{}", 403, "X-CSRF-Token", "-")
	call("POST", "/ops/v1/reversals?party=admin", "{}", 400)
	call("POST", "/ops/v1/reconciliations/B-1/findings/D-1/notes", string(examples["followup"]), 400)
	u, err := json.Marshal(examples["userChange"])
	if err != nil {
		t.Fatal(err)
	}
	user := string(u)
	for _, raw := range []string{"null", "{}", strings.Replace(user, `"unlock":false`, `"unlock": null`, 1), strings.Replace(user, `"unlock":false`, `"unlock": "false"`, 1),
		strings.Replace(user, `"unlock":false,`, "", 1), strings.Replace(user, `"role":`, `"r\u006fle":"dealer", "role":`, 1), strings.Replace(user, `"role":`, `"actor":"p","role":`, 1)} {
		call("POST", "/ops/v1/customer-users", raw, 400)
	}
	if calls != start {
		t.Fatal("invalid request reached command")
	}
	if _, err := opsBody("unknown", nil, "", ""); err != id.ErrInvalid {
		t.Fatal(err)
	}
	for code, status := range map[string]int{"FORBIDDEN": 403, "NOT_FOUND": 404, "VERSION_CONFLICT": 409, "ALREADY_RESUMED": 409, "TERMINAL_UNCONFIRMED": 422, "INVALID_CONFIG": 422,
		kyc.Stale: 409, kyc.RequestOpen: 409, kyc.BankOpen: 409, kyc.Disputed: 409, kyc.Lost: 409, kyc.Awaited: 409, kyc.Conflict: 409, kyc.NoPreview: 409, kyc.PreviewFailed: 409, kyc.DocumentAway: 409, kyc.ManyViews: 429, kyc.PreviewBusy: 429, kyc.DocumentLocked: 422, kyc.NoSuchPage: 422, kyc.Lapsed: 409, kyc.HalfReviewed: 409, kyc.Unopened: 422,
		"SAME_PERSON": 409, ops.RecoveryStale: 409, ops.RecoveryUnchecked: 409, ops.RecoveryUnmatched: 409, ops.RecoveryUnseen: 409,
		ops.PolicyDecided: 409, ops.PolicyLate: 409, ops.PolicySame: 422, ops.PolicyRefused: 422, ops.PolicyHeld: 503} {
		fail = &ops.Failure{Code: code}
		call("GET", "/ops/v1/risk", "", status)
	}
	// Whoever proposed a policy does not approve it, and the page is told so.
	fail = &ops.Failure{Code: "SAME_PERSON"}
	call("POST", "/ops/v1/wallet/policy-proposals/P-1/decisions", string(examples["policyDecision"]), 409, "Content-Type", "application/json")
	fail = &ops.Failure{Code: "REPORT_TOO_LARGE", OperationID: "edit-one"}
	denied := browserCall(h, b, "POST", "/ops/v1/rules", string(examples["ruleChange"]), "Cookie", cookie, "X-CSRF-Token", tk.CSRF())
	var problem struct {
		ops.Failure
		RequestID string `json:"requestId"`
	}
	if denied.Code != 422 || json.Unmarshal(denied.Body.Bytes(), &problem) != nil || problem.RequestID == "" || problem.Code != "REPORT_TOO_LARGE" || problem.OperationID != "edit-one" {
		t.Fatal("unbound rejection", denied.Code, problem)
	}
	fail = errors.New("hidden")
	call("GET", "/ops/v1/risk", "", 503)
	fail = nil
	// A page is a picture. Whoever sends the number again gets the receipt only.
	const papers = "/ops/v1/wallet/attachment-views"
	response = ops.PaperPage{PNG: []byte("\x89PNG"), Pages: 12, Plain: true, ExpiresAt: "2026-12-25T00:02:00.000Z"}
	look := func() *ut.ResponseRecorder {
		return browserCall(h, b, "POST", papers, string(examples["paperView"]), "Cookie", cookie, "X-CSRF-Token", tk.CSRF())
	}
	page := look()
	for name, want := range map[string]string{"Content-Type": "image/png", "X-Page-Count": "12", "X-Page-Plain": "true", "X-Page-Expires": "2026-12-25T00:02:00.000Z", "Cache-Control": "no-store", "X-Content-Type-Options": "nosniff", "Content-Disposition": ""} {
		if got := string(page.Result().Header.Peek(name)); got != want {
			t.Errorf("%s: %q", name, got)
		}
	}
	if page.Code != 200 || page.Body.String() != "\x89PNG" {
		t.Error("another page", page.Code)
	}
	response = ops.PaperLook{Receipt: ops.Receipt{OperationID: "wallet-look-2"}, View: 9}
	var again ops.Receipt
	if page = look(); page.Code != 200 || string(page.Result().Header.ContentType()) != "application/json" || json.Unmarshal(page.Body.Bytes(), &again) != nil || again.OperationID != "wallet-look-2" {
		t.Error("no receipt", page.Code, page.Body)
	}
	response = make(chan int)
	call("GET", "/ops/v1/risk", "", 503)
	response = ops.Receipt{Status: "EXECUTION_MISMATCH", Audit: &ops.Audit{Version: "4"}}
	call("POST", "/ops/v1/external-orders/H-11/review", string(examples["review"]), 409)
	call("GET", "/ops/v1/operations/lookup", "", 200)
}
func stringValue(t *testing.T, raw []byte, k string) string {
	t.Helper()
	var x map[string]string
	if e := json.Unmarshal(raw, &x); e != nil {
		t.Fatal(e)
	}
	return x[k]
}

func TestRuleProofPresence(t *testing.T) {
	const change = `{"operationId":"test","expectedVersion":"1","resourceId":"SHORT_BAND-7e9edfce6d6da5bef4d61381","oldValue":"0","value":"0.1","reason":"checked"`
	if _, err := opsBody("RuleChange", []byte(change+"}"), "", ""); err != nil {
		t.Fatal("pre-upgrade receipt cannot be replayed", err)
	}
	for _, proof := range []string{`""`, "null", "[]", "0"} {
		if _, err := opsBody("RuleChange", []byte(change+`,"detailFingerprint":`+proof+"}"), "", ""); err != id.ErrInvalid {
			t.Errorf("accepted explicit proof %s", proof)
		}
	}
	approved := strings.Replace(change, "SHORT_BAND-", "RATING-", 1)
	if _, err := opsBody("RuleChange", []byte(approved+`,"detailFingerprint":"`+strings.Repeat("f", 64)+`"}`), "", ""); err != nil {
		t.Fatal("approved proof", err)
	}
}
