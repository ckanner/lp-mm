package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cloudwego/hertz/pkg/protocol"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/kyc"
)

// callback sends one request through the real transport of the wallet listener and
// returns the status, and whether the answer says anything else.
func callback(t *testing.T, k KycCallback, request string) (status int, body string) {
	t.Helper()
	new(protocol.ResponseHeader).Header()
	synctest.Test(t, func(t *testing.T) {
		ln := pipes{conns: make(chan net.Conn), done: make(chan struct{})}
		h := CustomerWallet(ln)
		h.POST("/callback", k.Handle)
		stopped := make(chan error, 1)
		go func() { stopped <- h.Run() }()
		near, far := net.Pipe()
		ln.conns <- caller{far, "127.0.0.1"}
		go func() { _, _ = io.WriteString(near, request) }()
		answer, err := http.ReadResponse(bufio.NewReader(near), nil)
		if err != nil {
			t.Error(err)
		} else {
			raw, _ := io.ReadAll(answer.Body)
			status, body = answer.StatusCode, string(raw)
		}
		_ = near.Close()
		if err := h.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
		if err := <-stopped; err != nil {
			t.Error(err)
		}
	})
	return status, body
}

func TestKycCallback(t *testing.T) {
	const text = `{"type":"applicantReviewed"}`
	digest := ports.Digest(sha256.Sum256([]byte(text)))
	event := kyc.WebhookEvent{Delivery: ports.Delivery{Provider: "sim", EventID: "E1", Digest: digest}, Kind: ports.EventDecision,
		Decision: kyc.Decision{VendorRef: "V1", ApplicationID: "A1", Version: 1, State: kyc.Approved, At: time.Unix(1, 0)}}
	unread := kyc.WebhookEvent{Delivery: event.Delivery}
	post := func(body string, headers ...string) string {
		return "POST /callback HTTP/1.1\r\nHost: hooks.example.test\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n" + strings.Join(headers, "\r\n") + "\r\n\r\n" + body
	}
	signed := []string{"X-Signature: abc", "X-Method: one"}
	good := post(text, signed...)
	down := errors.New("commit unknown")
	for name, c := range map[string]struct {
		request          string
		verified, stored error
		event            kyc.WebhookEvent
		status           int
		report           string
		asked            bool // The verifier was.
		filed            ports.EventKind
	}{
		"stored":                  {good, nil, nil, event, 200, "", true, ports.EventDecision},
		"unreadable, and stored":  {good, ports.ErrMalformed, nil, unread, 200, "", true, ports.EventUnreadable},
		"of no use":               {good, ports.ErrUnneeded, nil, unread, 200, "", true, ""},
		"waits for a person":      {good, nil, inbox.ErrSuspended, event, 200, "KYC_CALLBACK_SUSPENDED", true, ports.EventDecision},
		"known with other bytes":  {good, nil, inbox.ErrConflict, event, 200, "KYC_CALLBACK_CONFLICT", true, ports.EventDecision},
		"stored nowhere":          {good, nil, errors.Join(inbox.ErrInvalid, inbox.ErrUnfiled), event, 503, "KYC_CALLBACK_UNFILED", true, ports.EventDecision},
		"nowhere, and a conflict": {good, nil, errors.Join(inbox.ErrConflict, inbox.ErrUnfiled), event, 503, "KYC_CALLBACK_UNFILED", true, ports.EventDecision},
		"nobody knows":            {good, nil, down, event, 503, "KYC_CALLBACK_FAILED", true, ports.EventDecision},
		"verifier breaks":         {good, down, nil, event, 503, "KYC_CALLBACK_UNFILED", true, ""},
		"no secret":               {good, ports.ErrUnkeyed, nil, kyc.WebhookEvent{}, 503, "KYC_CALLBACK_UNKEYED", true, ""},
		"forged":                  {good, ports.ErrSignature, nil, kyc.WebhookEvent{}, 401, "KYC_CALLBACK_REFUSED", true, ""},
		"too old":                 {good, ports.ErrWindow, nil, kyc.WebhookEvent{}, 401, "KYC_CALLBACK_REFUSED", true, ""},
		"unsigned":                {post(text, signed[1]), nil, nil, event, 401, "KYC_CALLBACK_REFUSED", false, ""},
		"signed twice":            {post(text, signed[0], signed[0], signed[1]), nil, nil, event, 401, "KYC_CALLBACK_REFUSED", false, ""},
		"no method":               {post(text, signed[0]), nil, nil, event, 401, "KYC_CALLBACK_REFUSED", false, ""},
		"two methods":             {post(text, signed[0], signed[1], "x-method: two"), nil, nil, event, 401, "KYC_CALLBACK_REFUSED", false, ""},
		"too large":               {post(strings.Repeat("a", ports.MaxWebhookBody+1), signed...), nil, nil, event, 413, "KYC_CALLBACK_TOO_LARGE", false, ""},
		"too large, unannounced": {"POST /callback HTTP/1.1\r\nHost: hooks.example.test\r\nTransfer-Encoding: chunked\r\n" + strings.Join(signed, "\r\n") + "\r\n\r\n20000\r\n" + strings.Repeat("a", 0x20000) + "\r\n0\r\n\r\n",
			nil, nil, event, 413, "KYC_CALLBACK_TOO_LARGE", false, ""},
		// A short body is awaited before the route is known, so this one is longer.
		"half of it": {strings.TrimSuffix(post(strings.Repeat("a", 20000), signed...), strings.Repeat("a", 11000)), nil, nil, event, 408, "KYC_CALLBACK_STALLED", false, ""},
	} {
		var asked bool
		var filed ports.EventKind
		var reports []string
		k := KycCallback{Provider: "sim", Signature: "X-Signature", Signed: []string{"x-method"}, Report: func(code string) { reports = append(reports, code) },
			Verify: func(p ports.SignedPayload) (kyc.WebhookEvent, error) {
				asked = true
				if p.Provider != "sim" || p.Signature != "abc" || len(p.Headers) != 1 || p.Headers["x-method"] != "one" || p.KeyVersion != "" || p.Timestamp != 0 || string(p.RawBody) != text {
					t.Error("another message", name)
				}
				return c.event, c.verified
			},
			Accept: func(ctx context.Context, e inbox.Event) (inbox.Record, error) {
				if until, ok := ctx.Deadline(); !ok || time.Until(until) > callbackTotal || !bytes.Equal(e.Raw, []byte(text)) || e.Digest != digest {
					t.Error("without an end, or something else", name)
				}
				filed = e.Kind
				return inbox.Record{}, c.stored
			}}
		if !k.Valid() {
			t.Fatal("refused a complete one")
		}
		var want []string
		if c.report != "" {
			want = []string{c.report}
		}
		status, body := callback(t, k, c.request)
		if status != c.status || body != "" || asked != c.asked || filed != c.filed || !slices.Equal(reports, want) {
			t.Error(name, status, body, asked, filed, reports)
		}
	}
	complete := KycCallback{Provider: "sim", Signature: "X-Signature", Verify: func(ports.SignedPayload) (kyc.WebhookEvent, error) { return event, nil },
		Accept: func(context.Context, inbox.Event) (inbox.Record, error) { return inbox.Record{}, nil }, Report: func(string) {}}
	for name, change := range map[string]func(*KycCallback){"provider": func(k *KycCallback) { k.Provider = "" }, "signature": func(k *KycCallback) { k.Signature = "" }, "verifier": func(k *KycCallback) { k.Verify = nil },
		"inbox": func(k *KycCallback) { k.Accept = nil }, "report": func(k *KycCallback) { k.Report = nil }} {
		bad := complete
		if change(&bad); !complete.Valid() || bad.Valid() {
			t.Error("works without", name)
		}
	}
}
