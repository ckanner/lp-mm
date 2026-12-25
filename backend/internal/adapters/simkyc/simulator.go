// Package simkyc is a scripted, in-memory identity review provider. It has no
// network access and is never a fallback for a missing provider.
package simkyc

import (
	"context"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/kyc"
	"github.com/ckanner/lp-mm/backend/internal/ports/simkit"
)

const Provider = "simkyc"

// Operation names for FailNext and Calls.
const (
	OpReady  = "ready"
	OpSubmit = "submit"
	OpFind   = "find"
	OpQuery  = simkit.OpQuery
)

type Config struct {
	Now  func() time.Time
	Next func(kind string) string
	Keys []ports.WebhookKey
}

type review struct {
	content  ports.Secret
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

// Ready has nothing to prove here, except what a script lets fail.
func (s *Simulator) Ready(ctx context.Context) error {
	return s.Call(ctx, OpReady, func() error { return nil })
}

// SubmitApplication opens one review per request and per application version.
func (s *Simulator) SubmitApplication(ctx context.Context, in kyc.Submission) (kyc.VendorReceipt, error) {
	if !in.Valid() {
		return kyc.VendorReceipt{}, ports.ErrInvalid
	}
	if err := in.Hold(ctx, in.VendorRef); err != nil {
		return kyc.VendorReceipt{}, err
	}
	content := in.Canonical()
	var out kyc.VendorReceipt
	err := s.Call(ctx, OpSubmit, func() error {
		if old := s.requests[in.RequestID]; old != nil {
			if old.decision.Level != in.Level {
				return kyc.ErrLevel
			}
			if old.content != content || in.VendorRef != "" && in.VendorRef != old.receipt.VendorRef {
				return ports.ErrConflict
			}
			out = old.receipt
			return nil
		}
		if in.VendorRef != "" {
			return kyc.ErrHidden
		}
		v := version{in.ApplicationID, in.Version}
		if s.versions[v] {
			return ports.ErrConflict
		}
		s.versions[v] = true
		r := &review{content: content, receipt: kyc.VendorReceipt{RequestID: in.RequestID, VendorRef: s.NextID("kyc"), Filed: true, At: s.Now()}}
		r.decision = kyc.Decision{VendorRef: r.receipt.VendorRef, ApplicationID: in.ApplicationID, Version: in.Version, Level: in.Level, State: kyc.Pending, At: r.receipt.At}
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

func (s *Simulator) FindReview(ctx context.Context, at kyc.Review) (kyc.VendorReceipt, error) {
	var out kyc.VendorReceipt
	err := s.Call(ctx, OpFind, func() error {
		r := s.requests[at.RequestID]
		switch {
		case r == nil && at.VendorRef != "":
			return kyc.ErrHidden
		case r == nil:
			return ports.ErrNotFound
		case r.decision.Level != at.Level:
			return kyc.ErrLevel
		}
		out = r.receipt
		return nil
	})
	if err != nil {
		return kyc.VendorReceipt{}, err
	}
	return out, nil
}

func (s *Simulator) QueryStatus(ctx context.Context, at kyc.Review) (kyc.Decision, error) {
	out := kyc.Decision{VendorRef: at.VendorRef}
	err := s.Call(ctx, OpQuery, func() error {
		r := s.reviews[at.VendorRef]
		switch {
		case r == nil:
			return kyc.ErrHidden
		case r.receipt.RequestID != at.RequestID:
			return ports.ErrConflict
		case r.decision.Level != at.Level:
			return kyc.ErrLevel
		}
		out = r.decision
		return nil
	})
	if err != nil {
		return kyc.Decision{VendorRef: at.VendorRef}, err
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
		return kyc.WebhookEvent{Delivery: f.Delivery}, err
	}
	out := kyc.WebhookEvent{Delivery: f.Delivery, Kind: f.Kind}
	if f.Into(&out.Decision) != nil || f.Kind != ports.EventDecision || out.Decision.ApplicationID == "" || out.Decision.Level == "" || out.Decision.State != kyc.Pending && !out.Decision.State.Final() {
		return kyc.WebhookEvent{Delivery: f.Delivery}, ports.ErrMalformed
	}
	return out, nil
}
