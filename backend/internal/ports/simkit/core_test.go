package simkit

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

var (
	start = time.Date(2026, 12, 23, 1, 0, 0, 999, time.FixedZone("fixture", 3600))
	key   = ports.WebhookKey{Version: "k1", Secret: ports.NewSecret(strings.Repeat("\x07", 32))}
	cash  = Pool{Asset: "USD"}
	token = Pool{Asset: "USDT", Network: "ERC20", Vault: "HOT"}
	gas   = Pool{Asset: "ETH", Network: "ERC20", Vault: "HOT"}
)

func dec(t *testing.T, text string) amount.Decimal {
	t.Helper()
	d, err := amount.ParseSigned(text, amount.MaxScale)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func newHooks(t *testing.T) *Hooks {
	t.Helper()
	core, err := NewCore(func() time.Time { return start }, Sequence(7))
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHooks(core, "sim", key)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func newTreasury(t *testing.T) *Treasury {
	t.Helper()
	x, err := NewTreasury(newHooks(t), "pool", 2, Opening{cash, dec(t, "5000")}, Opening{token, dec(t, "5000")}, Opening{gas, dec(t, "0.001")})
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func TestScriptedReplies(t *testing.T) {
	if _, err := NewCore(nil, Sequence(1)); !errors.Is(err, ports.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := NewCore(time.Now, nil); !errors.Is(err, ports.ErrInvalid) {
		t.Fatal(err)
	}
	c := newHooks(t).Core
	if got := c.Now(); got != start.UTC().Truncate(time.Microsecond) || got.Location() != time.UTC {
		t.Fatal(got)
	}
	if a, b := c.NextID("x"), c.NextID("y"); a != "sim-7-x-1" || b != "sim-7-y-2" {
		t.Fatal(a, b)
	}
	c.FailNext("a", TimeoutExecuted, TimeoutLost, UpstreamExecuted, UpstreamLost)
	c.FailNext("b", TimeoutLost)
	refused := errors.New("refused")
	for i, step := range []struct {
		runs bool
		want error
	}{{true, ports.ErrTimeout}, {false, ports.ErrTimeout}, {true, ports.ErrUpstream}, {false, ports.ErrUpstream}, {true, refused}} {
		ran := false
		err := c.Call(t.Context(), "a", func() error { ran = true; return refused })
		if !errors.Is(err, step.want) || ran != step.runs || errors.Is(err, ports.ErrUnknown) == (step.want == refused) {
			t.Fatal(i, ran, err)
		}
	}
	if c.Calls("a") != 5 || c.Calls("b") != 0 {
		t.Fatal(c.Calls("a"))
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.Call(ctx, "a", func() error { t.Fatal("ran"); return nil }); !errors.Is(err, ports.ErrUnknown) || !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := c.Call(t.Context(), "a", func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if recover() != refused {
			t.Fatal("a broken fixture must stop the replay")
		}
	}()
	exact(amount.Decimal{}, refused)
}

func TestDeliveryFaults(t *testing.T) {
	if _, err := NewHooks(newHooks(t).Core, "sim", ports.WebhookKey{}); !errors.Is(err, ports.ErrInvalid) {
		t.Fatal(err)
	}
	h := newHooks(t)
	send := func(faults ...Fault) []ports.SignedPayload {
		t.Helper()
		h.Emit("A", map[string]string{"n": "1"})
		h.Emit("B", map[string]string{"n": "2"})
		return h.Drain(faults...)
	}
	kinds := func(list []ports.SignedPayload) (out string) {
		t.Helper()
		for _, p := range list {
			f, err := h.Open(p)
			if err != nil {
				t.Fatal(err)
			}
			out += string(f.Kind)
		}
		return out
	}
	if got := kinds(send()); got != "AB" || len(h.Drain()) != 0 {
		t.Fatal(got)
	}
	if got := kinds(send(Repeated)); got != "AABB" {
		t.Fatal(got)
	}
	if got := kinds(send(Reordered, Repeated)); got != "BBAA" {
		t.Fatal(got)
	}
	list := send(Altered)
	if got := kinds(list); got != "AABB" {
		t.Fatal(got)
	}
	a, _ := h.Open(list[0])
	b, _ := h.Open(list[1])
	if a.Delivery.EventID != b.Delivery.EventID || a.Delivery.Digest == b.Delivery.Digest {
		t.Fatal("the altered copy must reuse the number with other content")
	}
	if got := kinds(h.Resend(Repeated)); got != "BB" || len(h.Drain()) != 0 {
		t.Fatal(got)
	}
	for fault, want := range map[Fault]error{Forged: ports.ErrSignature, Expired: ports.ErrWindow, Garbled: ports.ErrMalformed} {
		list := send(fault)
		if len(list) != 2 {
			t.Fatal(fault, len(list))
		}
		for _, p := range list {
			if f, err := h.Open(p); !errors.Is(err, want) || f.Kind != "" {
				t.Fatal(fault, err)
			}
		}
	}
}

// Even a genuine signature does not make a body acceptable.
func TestSignedButMalformed(t *testing.T) {
	h := newHooks(t)
	// The delivery comes from signed parts, so the evidence can be filed.
	garbled := h.sign(event{"e1", []byte("{")}, h.Now())
	if f, err := h.Open(garbled); !errors.Is(err, ports.ErrMalformed) || f.Kind != "" || f.data != nil ||
		f.Delivery != (ports.Delivery{Provider: "sim", EventID: "e1", Digest: sha256.Sum256([]byte("{")), OccurredAt: h.Now().Truncate(time.Second)}) {
		t.Fatal(f, err)
	}
	nameless := h.sign(event{"", []byte(`{"event_id":"","occurred_at":"2026-12-23T01:00:00Z"}`)}, h.Now())
	first, err := h.Open(nameless)
	second, _ := h.Open(nameless)
	if !errors.Is(err, ports.ErrMalformed) || !strings.HasPrefix(first.Delivery.EventID, "sha256:") || first.Delivery != second.Delivery {
		t.Fatal(first, err)
	}
	for _, body := range []string{`{`, `{}`, `{"event_id":"","occurred_at":"2026-12-23T01:00:00Z"}`, `{"event_id":"e2","occurred_at":"2026-12-23T01:00:00Z"}`, `{"event_id":"e1"}`} {
		if _, err := h.Open(h.sign(event{"e1", []byte(body)}, h.Now())); !errors.Is(err, ports.ErrMalformed) {
			t.Error(body, err)
		}
	}
	if err := (Frame{data: []byte(`[]`)}).Into(&struct{}{}); !errors.Is(err, ports.ErrMalformed) {
		t.Fatal(err)
	}
	payout := `{"payout_id":"P1","outcome":"ACCEPTED","network":"ERC20","target":"abababababababababababababababababababababababababababababababab","asset":"USDT","requested":"1000","settled":"0","failed":"0","at":"2026-12-23T01:00:00Z"`
	if o, err := (Frame{data: []byte(payout + "}")}).Payout(); err != nil || o.Outcome != ports.Accepted {
		t.Fatal(o, err)
	}
	for _, tail := range []string{``, `,"outcome":""}`, `,"outcome":"SETTLED"}`, `,"target":""}`, `,"target":"abab"}`, `,"target":"zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"}`, `,"requested":1000}`, `,"requested":"1e3"}`, `,"settled":"-1"}`, `,"failed":"0.0000001"}`,
		`,"outcome":"FAILED_UNPAID"}`, `,"cost_asset":"ETH","cost":"x"}`} {
		if o, err := (Frame{data: []byte(payout + tail)}).Payout(); !errors.Is(err, ports.ErrMalformed) || o != (ports.PayoutObservation{}) {
			t.Error(tail, err)
		}
	}
	transfer := `{"Env":"SIMULATED","ProviderAccount":"p","Asset":"USD","Network":"USD_ABA","ExternalTxID":"t","LineIndex":0,"kind":"DEPOSIT","status":"BOOKED","amount":"1","deducted":"0","at":"2026-12-23T01:00:00Z"`
	if o, err := (Frame{data: []byte(transfer + "}")}).Transfer(); err != nil || !o.Valid() {
		t.Fatal(o, err)
	}
	for _, tail := range []string{``, `,"amount":"0.001"}`, `,"deducted":""}`, `,"status":"DONE"}`, `,"Env":""}`} {
		if o, err := (Frame{data: []byte(transfer + tail)}).Transfer(); !errors.Is(err, ports.ErrMalformed) || o != (ports.Transfer{}) {
			t.Error(tail, err)
		}
	}
}
