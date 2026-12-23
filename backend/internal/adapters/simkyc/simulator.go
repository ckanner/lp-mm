// Package simkyc is a scripted, in-memory identity review provider. It has no
// network access and is never a fallback for a missing provider.
package simkyc

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/kyc"
	"github.com/ckanner/lp-mm/backend/internal/ports/simkit"
)

const Provider = "simkyc"

// Operation names for FailNext and Calls.
const (
	OpSubmit = "submit"
	OpQuery  = simkit.OpQuery
)

type Config struct {
	Now  func() time.Time
	Next func(kind string) string
	Keys []ports.WebhookKey
}

type review struct {
	digest   [sha256.Size]byte
	receipt  kyc.VendorReceipt
	decision kyc.Decision
}

type version struct {
	application string
	number      int
}

type Simulator struct {
	*simkit.Hooks
	requests map[string]*review
	reviews  map[string]*review
	versions map[version]bool
}

func New(cfg Config) (*Simulator, error) {
	core, err := simkit.NewCore(cfg.Now, cfg.Next)
	if err != nil {
		return nil, err
	}
	hooks, err := simkit.NewHooks(core, Provider, cfg.Keys...)
	if err != nil {
		return nil, err
	}
	return &Simulator{Hooks: hooks, requests: make(map[string]*review), reviews: make(map[string]*review), versions: make(map[version]bool)}, nil
}

// SubmitApplication opens one review per request and per application version.
func (s *Simulator) SubmitApplication(ctx context.Context, in kyc.Submission) (kyc.VendorReceipt, error) {
	if !in.Valid() {
		return kyc.VendorReceipt{}, ports.ErrInvalid
	}
	raw, _ := json.Marshal(in) // Text, numbers and maps with text keys always encode.
	digest := sha256.Sum256(raw)
	var out kyc.VendorReceipt
	err := s.Call(ctx, OpSubmit, func() error {
		if old := s.requests[in.RequestID]; old != nil {
			if old.digest != digest {
				return ports.ErrConflict
			}
			out = old.receipt
			return nil
		}
		v := version{in.ApplicationID, in.Version}
		if s.versions[v] {
			return ports.ErrConflict
		}
		s.versions[v] = true
		r := &review{digest: digest, receipt: kyc.VendorReceipt{RequestID: in.RequestID, VendorRef: s.NextID("kyc"), At: s.Now()}}
		r.decision = kyc.Decision{VendorRef: r.receipt.VendorRef, ApplicationID: in.ApplicationID, Version: in.Version, State: kyc.Pending, At: r.receipt.At}
		s.requests[in.RequestID], s.reviews[r.receipt.VendorRef] = r, r
		s.Emit(ports.EventDecision, r.decision)
		out = r.receipt
		return nil
	})
	if err != nil {
		return kyc.VendorReceipt{}, err
	}
	return out, nil
}

func (s *Simulator) QueryStatus(ctx context.Context, vendorRef string) (kyc.Decision, error) {
	out := kyc.Decision{VendorRef: vendorRef}
	err := s.Call(ctx, OpQuery, func() error {
		r := s.reviews[vendorRef]
		if r == nil {
			return ports.ErrNotFound
		}
		out = r.decision
		return nil
	})
	if err != nil {
		return kyc.Decision{VendorRef: vendorRef}, err
	}
	return out, nil
}

// Decide records the final result once.
func (s *Simulator) Decide(vendorRef string, to kyc.State, reason string) error {
	return s.Script(func() error {
		r := s.reviews[vendorRef]
		if r == nil {
			return ports.ErrNotFound
		}
		if !to.Final() {
			return ports.ErrInvalid
		}
		if r.decision.State.Final() {
			return ports.ErrConflict
		}
		r.decision.State, r.decision.Reason, r.decision.At = to, reason, s.Now()
		s.Emit(ports.EventDecision, r.decision)
		return nil
	})
}

func (s *Simulator) VerifyWebhook(p ports.SignedPayload) (kyc.WebhookEvent, error) {
	f, err := s.Open(p)
	if err != nil {
		return kyc.WebhookEvent{}, err
	}
	out := kyc.WebhookEvent{Delivery: f.Delivery, Kind: f.Kind}
	if f.Into(&out.Decision) != nil || f.Kind != ports.EventDecision || out.Decision.ApplicationID == "" || out.Decision.State != kyc.Pending && !out.Decision.State.Final() {
		return kyc.WebhookEvent{}, ports.ErrMalformed
	}
	return out, nil
}
