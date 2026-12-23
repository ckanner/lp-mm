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
)

const MaxWebhookBody = 64 << 10

// SignedPayload is extracted by the HTTP adapter before anything is parsed.
// RawBody holds the exact bytes received.
type SignedPayload struct {
	Provider   string
	KeyVersion string
	Timestamp  int64
	Signature  string
	Headers    map[string]string // Lower-case names from the provider's whitelist.
	RawBody    []byte
}

type EventKind string

const (
	EventDecision  EventKind = "DECISION"
	EventAccount   EventKind = "ACCOUNT"
	EventPayout    EventKind = "PAYOUT"
	EventTransfer  EventKind = "TRANSFER"
	EventScreening EventKind = "SCREENING"
)

// Delivery identifies one webhook. Digest covers the raw bytes, which decides
// whether a repeated EventID is a replay or a conflict.
type Delivery struct {
	Provider, EventID string
	Digest            [sha256.Size]byte
	OccurredAt        time.Time
}

// WebhookKey is valid in [NotBefore, NotAfter). A zero NotAfter has no end.
// Overlapping versions let a provider rotate without a gap.
type WebhookKey struct {
	Redacted
	Version             string
	Secret              []byte
	NotBefore, NotAfter time.Time
}

// Sign implements the simulated protocol octoport-sim-webhook/v1: HMAC-SHA256
// in lower-case hex over length-prefixed fields and the raw body. A real
// provider brings its own scheme and adapter.
func (k WebhookKey) Sign(p SignedPayload) string {
	mac := hmac.New(sha256.New, k.Secret)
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
		if _, used := v.keys[k.Version]; used || k.Version == "" || len(k.Secret) < sha256.Size {
			return nil, ErrInvalid
		}
		k.Secret = slices.Clone(k.Secret)
		v.keys[k.Version] = k
	}
	for _, name := range cfg.Headers {
		if name == "" || name != strings.ToLower(name) {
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
