package ports

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

var (
	webhookNow = time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	oldKey     = WebhookKey{Version: "k1", Secret: NewSecret(strings.Repeat("\x01", 32)), NotAfter: webhookNow.Add(time.Hour)}
	newKey     = WebhookKey{Version: "k2", Secret: NewSecret(strings.Repeat("\x02", 32)), NotBefore: webhookNow}
)

func newVerifier(t *testing.T, now time.Time) *Verifier {
	t.Helper()
	v, err := NewVerifier(VerifierConfig{Provider: "sim", Keys: []WebhookKey{oldKey, newKey}, Headers: []string{"x-id", "x-topic"},
		MaxAge: 5 * time.Minute, MaxSkew: 30 * time.Second, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func signed(k WebhookKey, at time.Time) SignedPayload {
	p := SignedPayload{Provider: "sim", KeyVersion: k.Version, Timestamp: at.Unix(), Headers: map[string]string{"x-topic": "t", "x-id": "e1"}, RawBody: []byte(`{"a":1}`)}
	p.Signature = k.Sign(p)
	return p
}

// The expected text is spelled out here, so a change of the simulated protocol
// cannot pass unnoticed.
func TestWebhookCanonicalForm(t *testing.T) {
	mac := hmac.New(sha256.New, []byte(newKey.Secret.Reveal()))
	mac.Write([]byte("23:octoport-sim-webhook/v1\n3:sim\n2:k2\n10:1797987600\n4:x-id\n2:e1\n7:x-topic\n1:t\n7:{\"a\":1}\n"))
	p := signed(newKey, webhookNow)
	if want := hex.EncodeToString(mac.Sum(nil)); p.Signature != want {
		t.Fatal(p.Timestamp, p.Signature, want)
	}
}

func TestWebhookSignature(t *testing.T) {
	v := newVerifier(t, webhookNow)
	for _, k := range []WebhookKey{oldKey, newKey} {
		if err := v.Verify(signed(k, webhookNow)); err != nil {
			t.Fatal(k.Version, err)
		}
	}
	full := signed(newKey, webhookNow)
	full.RawBody = bytes.Repeat([]byte("x"), MaxWebhookBody)
	full.Signature = newKey.Sign(full)
	if err := v.Verify(full); err != nil {
		t.Fatal("largest body", err)
	}
	for name, change := range map[string]func(*SignedPayload){
		"one body byte":   func(p *SignedPayload) { p.RawBody = []byte(`{"a":2}`) },
		"equal JSON":      func(p *SignedPayload) { p.RawBody = []byte(`{"a": 1}`) },
		"timestamp":       func(p *SignedPayload) { p.Timestamp-- },
		"header value":    func(p *SignedPayload) { p.Headers["x-id"] = "e2" },
		"header boundary": func(p *SignedPayload) { p.Headers["x-id"], p.Headers["x-topic"] = "e1\n7:x-topic", "" },
		"provider":        func(p *SignedPayload) { p.Provider = "other"; p.Signature = newKey.Sign(*p) },
		"empty":           func(p *SignedPayload) { p.Signature = "" },
		"last digit": func(p *SignedPayload) {
			p.Signature = p.Signature[:63] + map[bool]string{true: "1", false: "0"}[p.Signature[63] == '0']
		},
		"upper case":      func(p *SignedPayload) { p.Signature = strings.ToUpper(p.Signature) },
		"longer":          func(p *SignedPayload) { p.Signature += "00" },
		"wrong version":   func(p *SignedPayload) { p.KeyVersion = "k1" },
		"unknown version": func(p *SignedPayload) { p.KeyVersion = "k3"; p.Signature = newKey.Sign(*p) },
		"unlisted header": func(p *SignedPayload) { p.Headers["x-forwarded-for"] = "y"; p.Signature = newKey.Sign(*p) },
		"missing header":  func(p *SignedPayload) { delete(p.Headers, "x-topic"); p.Signature = newKey.Sign(*p) },
		"renamed header": func(p *SignedPayload) {
			delete(p.Headers, "x-topic")
			p.Headers["x-other"] = "t"
			p.Signature = newKey.Sign(*p)
		},
		"oversized": func(p *SignedPayload) {
			p.RawBody = bytes.Repeat([]byte("x"), MaxWebhookBody+1)
			p.Signature = newKey.Sign(*p)
		},
	} {
		p := signed(newKey, webhookNow)
		change(&p)
		if err := v.Verify(p); !errors.Is(err, ErrSignature) {
			t.Error("accepted", name, err)
		}
	}
}

func TestWebhookWindow(t *testing.T) {
	v := newVerifier(t, webhookNow)
	for _, c := range []struct {
		at   time.Time
		want error
	}{
		{webhookNow.Add(-5*time.Minute + time.Second), nil},
		{webhookNow.Add(-5 * time.Minute), ErrWindow},
		{webhookNow.Add(-5*time.Minute - time.Second), ErrWindow},
		{webhookNow.Add(30 * time.Second), nil},
		{webhookNow.Add(31 * time.Second), ErrWindow},
		{time.Unix(0, 0), ErrWindow}, {time.Unix(math.MaxInt64, 0), ErrWindow}, {time.Unix(math.MinInt64, 0), ErrWindow},
	} {
		if err := v.Verify(signed(oldKey, c.at)); !errors.Is(err, c.want) {
			t.Error("wrong window", c.at.Unix(), err)
		}
	}
	// A forged stale payload reports the signature and reveals nothing about the clock.
	p := signed(oldKey, time.Unix(0, 0))
	p.Signature = strings.Repeat("0", 64)
	if err := v.Verify(p); !errors.Is(err, ErrSignature) {
		t.Fatal(err)
	}
}

func TestWebhookKeyRotation(t *testing.T) {
	for _, c := range []struct {
		now  time.Time
		key  WebhookKey
		want error
	}{
		{webhookNow.Add(-time.Second), newKey, ErrSignature}, {webhookNow, newKey, nil},
		{webhookNow.Add(time.Hour - time.Second), oldKey, nil}, {webhookNow.Add(time.Hour), oldKey, ErrSignature},
		{webhookNow.Add(1000 * time.Hour), newKey, nil},
	} {
		if err := newVerifier(t, c.now).Verify(signed(c.key, c.now)); !errors.Is(err, c.want) {
			t.Error("wrong key period", c.now, c.key.Version, err)
		}
	}
}

func TestWebhookConfiguration(t *testing.T) {
	good := VerifierConfig{Provider: "sim", Keys: []WebhookKey{oldKey}, Headers: []string{"x-id"}, MaxAge: time.Second, Now: time.Now}
	if _, err := NewVerifier(good); err != nil {
		t.Fatal(err)
	}
	short, zero, backwards, instant := oldKey, oldKey, newKey, newKey
	short.Secret = NewSecret(strings.Repeat("x", 31))
	zero.Secret = NewSecret(strings.Repeat("\x00", 64))
	backwards.NotAfter, instant.NotAfter = newKey.NotBefore.Add(-time.Second), newKey.NotBefore
	for name, change := range map[string]func(*VerifierConfig){
		"provider": func(c *VerifierConfig) { c.Provider = "" }, "keys": func(c *VerifierConfig) { c.Keys = nil },
		"repeated version": func(c *VerifierConfig) { c.Keys = []WebhookKey{oldKey, oldKey} }, "short secret": func(c *VerifierConfig) { c.Keys = []WebhookKey{short} },
		"empty secret": func(c *VerifierConfig) { c.Keys = []WebhookKey{{Version: "k1"}} }, "zero secret": func(c *VerifierConfig) { c.Keys = []WebhookKey{zero} },
		"inverted validity": func(c *VerifierConfig) { c.Keys = []WebhookKey{oldKey, backwards} }, "empty validity": func(c *VerifierConfig) { c.Keys = []WebhookKey{instant} },
		"repeated header": func(c *VerifierConfig) { c.Headers = []string{"x-id", "x-topic", "x-id"} },
		"no version":      func(c *VerifierConfig) { c.Keys = []WebhookKey{{Secret: oldKey.Secret}} }, "header case": func(c *VerifierConfig) { c.Headers = []string{"X-Id"} },
		"empty header": func(c *VerifierConfig) { c.Headers = []string{""} }, "age": func(c *VerifierConfig) { c.MaxAge = 0 },
		"skew": func(c *VerifierConfig) { c.MaxSkew = -1 }, "clock": func(c *VerifierConfig) { c.Now = nil },
	} {
		bad := good
		change(&bad)
		if _, err := NewVerifier(bad); !errors.Is(err, ErrInvalid) {
			t.Error("accepted", name)
		}
	}
	// The caller's slices no longer matter once the verifier exists.
	keys, names := []WebhookKey{oldKey}, []string{"x-id"}
	v, _ := NewVerifier(VerifierConfig{Provider: "sim", Keys: keys, Headers: names, MaxAge: time.Minute, Now: func() time.Time { return webhookNow }})
	keys[0], names[0] = newKey, "x-other"
	p := SignedPayload{Provider: "sim", KeyVersion: "k1", Timestamp: webhookNow.Unix(), Headers: map[string]string{"x-id": "1"}}
	p.Signature = oldKey.Sign(p)
	if err := v.Verify(p); err != nil {
		t.Fatal(err)
	}
}
