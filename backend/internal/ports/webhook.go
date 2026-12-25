package ports

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

var (
	ErrSignature = errors.New("webhook signature rejected")
	ErrWindow    = errors.New("webhook outside the accepted time window")
	ErrMalformed = errors.New("signed webhook has an unexpected body")
	// ErrUnneeded is genuine and says nothing that this channel uses, for example a
	// test. It is acknowledged and not kept.
	ErrUnneeded = errors.New("signed webhook is of no use here")
	// ErrUnkeyed means that no secret is configured, so nobody can tell. The
	// provider has to come again.
	ErrUnkeyed = errors.New("no webhook secret is configured")
)

const MaxWebhookBody = 64 << 10

// SignedPayload is extracted by the HTTP adapter before anything is parsed.
// RawBody holds the exact bytes received, which may contain personal data.
type SignedPayload struct {
	Redacted
	Provider   string
	KeyVersion string
	Timestamp  int64
	Signature  string
	// Headers has lower-case names from the provider's whitelist. A map cannot
	// show that a name arrived twice, so the HTTP adapter must reject a request
	// that repeats a signed header instead of picking or joining the values.
	Headers map[string]string
	RawBody []byte
}

type EventKind string

const (
	EventDecision  EventKind = "DECISION"
	EventAccount   EventKind = "ACCOUNT"
	EventPayout    EventKind = "PAYOUT"
	EventTransfer  EventKind = "TRANSFER"
	EventScreening EventKind = "SCREENING"
	// EventUnreadable is genuine, but its body cannot be interpreted.
	EventUnreadable EventKind = "UNREADABLE"
)

// Delivery identifies one webhook. Digest covers the raw bytes, which decides
// whether a repeated EventID is a replay or a conflict.
//
// VerifyWebhook returns ErrSignature or ErrWindow with an empty event. With
// ErrMalformed the event has its Delivery and nothing else: the sender is
// genuine, so the evidence must be kept for a person to read.
type Delivery struct {
	Provider, EventID string
	Digest            Digest
	OccurredAt        time.Time
}

// WebhookKey is valid in [NotBefore, NotAfter). A zero NotAfter has no end.
// Overlapping versions let a provider rotate without a gap.
type WebhookKey struct {
	Redacted
	Version             string
	Secret              Secret // At least 32 bytes.
	NotBefore, NotAfter time.Time
}

// Sign implements the simulated protocol octoport-sim-webhook/v1: HMAC-SHA256
// in lower-case hex over length-prefixed fields and the raw body. A real
// provider brings its own scheme and adapter.
func (k WebhookKey) Sign(p SignedPayload) string {
	mac := hmac.New(sha256.New, []byte(k.Secret.Reveal()))
	field := func(v string) { _, _ = fmt.Fprintf(mac, "%d:%s\n", len(v), v) }
	field("octoport-sim-webhook/v1")
	field(p.Provider)
	field(p.KeyVersion)
	field(fmt.Sprint(p.Timestamp))
	names := make([]string, 0, len(p.Headers))
	for name := range p.Headers {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		field(name)
		field(p.Headers[name])
	}
	field(string(p.RawBody))
	return hex.EncodeToString(mac.Sum(nil))
}

type VerifierConfig struct {
	Provider string
	Keys     []WebhookKey
	Headers  []string // The complete set of signed header names.
	// A timestamp is accepted while its age is below MaxAge and it is at most
	// MaxSkew ahead of the local clock.
	MaxAge, MaxSkew time.Duration
	Now             func() time.Time
}

type Verifier struct {
	cfg  VerifierConfig
	keys map[string]WebhookKey
}

func NewVerifier(cfg VerifierConfig) (*Verifier, error) {
	v := &Verifier{cfg: cfg, keys: make(map[string]WebhookKey)}
	v.cfg.Headers = slices.Clone(cfg.Headers)
	for _, k := range cfg.Keys {
		if _, used := v.keys[k.Version]; used || k.Version == "" || !k.Secret.UsableKey() ||
			!k.NotAfter.IsZero() && !k.NotAfter.After(k.NotBefore) {
			return nil, ErrInvalid
		}
		v.keys[k.Version] = k
	}
	for i, name := range cfg.Headers {
		if name == "" || name != strings.ToLower(name) || slices.Contains(cfg.Headers[:i], name) {
			return nil, ErrInvalid
		}
	}
	if cfg.Provider == "" || len(v.keys) == 0 || cfg.MaxAge <= 0 || cfg.MaxSkew < 0 || cfg.Now == nil {
		return nil, ErrInvalid
	}
	return v, nil
}

// Verify authenticates the raw bytes. Parse nothing before it returns nil.
// The time window comes last because only a signed timestamp means anything.
func (v *Verifier) Verify(p SignedPayload) error {
	now := v.cfg.Now()
	key, ok := v.keys[p.KeyVersion]
	if !ok || p.Provider != v.cfg.Provider || len(p.RawBody) > MaxWebhookBody || len(p.Headers) != len(v.cfg.Headers) ||
		now.Before(key.NotBefore) || !key.NotAfter.IsZero() && !now.Before(key.NotAfter) {
		return ErrSignature
	}
	for _, name := range v.cfg.Headers {
		if _, ok := p.Headers[name]; !ok {
			return ErrSignature
		}
	}
	if !hmac.Equal([]byte(key.Sign(p)), []byte(p.Signature)) {
		return ErrSignature
	}
	if age := now.Sub(time.Unix(p.Timestamp, 0)); age >= v.cfg.MaxAge || age < -v.cfg.MaxSkew {
		return ErrWindow
	}
	return nil
}
