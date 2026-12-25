package simkyc_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/simkyc"
	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/kyc"
	"github.com/ckanner/lp-mm/backend/internal/ports/porttest"
	"github.com/ckanner/lp-mm/backend/internal/ports/simkit"
)

var (
	now = time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	key = ports.WebhookKey{Version: "k1", Secret: ports.NewSecret(strings.Repeat("\x07", 32))}
)

func start(t *testing.T) *simkyc.Simulator {
	t.Helper()
	s, err := simkyc.New(simkyc.Config{Now: func() time.Time { return now }, Next: simkit.Sequence(1), Keys: []ports.WebhookKey{key}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func submission() kyc.Submission {
	return kyc.Submission{RequestID: "R1", ApplicationID: "A1", Version: 1, ApplicantType: "INDIVIDUAL", Level: "L1", Fields: map[string]ports.Secret{"lastName": ports.NewSecret("Lovelace")},
		Hold: func(context.Context, string) error { return nil }}
}

func deliveries(resend func(...simkit.Fault) []ports.SignedPayload) porttest.Webhooks {
	one := func(faults ...simkit.Fault) func() ports.SignedPayload {
		return func() ports.SignedPayload { return resend(faults...)[0] }
	}
	return porttest.Webhooks{Event: one(), Expired: one(simkit.Expired), Garbled: one(simkit.Garbled)}
}

func TestContract(t *testing.T) {
	s := start(t)
	porttest.KYC{
		Webhooks: deliveries(s.Resend), Provider: s, Submission: submission(),
		Fail: func(call string, executed bool) {
			s.FailNext(call, map[bool]simkit.Reply{true: simkit.TimeoutExecuted, false: simkit.UpstreamLost}[executed])
		},
		Decide: func(ref string) error { return s.Decide(ref, kyc.Approved, "") },
	}.Run(t.Context(), t)
	// Five for the lost, repeated and altered request, two for the one that was stopped,
	// and one at another level.
	if s.Calls(simkyc.OpSubmit) != 8 {
		t.Fatal(s.Calls(simkyc.OpSubmit))
	}
}

func TestDecisions(t *testing.T) {
	s := start(t)
	in := submission()
	first, err := s.SubmitApplication(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	in.Fields["lastName"] = ports.NewSecret("changed by the caller")
	if _, err := s.SubmitApplication(t.Context(), in); !errors.Is(err, ports.ErrConflict) {
		t.Fatal(err)
	}
	in = submission()
	in.RequestID = "R2"
	if _, err := s.SubmitApplication(t.Context(), in); !errors.Is(err, ports.ErrConflict) {
		t.Fatal("one version was submitted for review twice", err)
	}
	in.Version = 2
	second, err := s.SubmitApplication(t.Context(), in)
	if err != nil || second.VendorRef == first.VendorRef {
		t.Fatal(second, err)
	}
	if err := s.Decide("none", kyc.Approved, ""); !errors.Is(err, ports.ErrNotFound) {
		t.Fatal(err)
	}
	if err := s.Decide(first.VendorRef, kyc.Pending, ""); !errors.Is(err, ports.ErrInvalid) {
		t.Fatal(err)
	}
	if err := s.Decide(first.VendorRef, kyc.Rejected, "DOCUMENT_UNREADABLE"); err != nil {
		t.Fatal(err)
	}
	if err := s.Decide(first.VendorRef, kyc.Approved, ""); !errors.Is(err, ports.ErrConflict) {
		t.Fatal("a final decision changed", err)
	}
	if d, err := s.QueryStatus(t.Context(), kyc.Review{RequestID: second.RequestID, VendorRef: second.VendorRef, Level: "L1"}); err != nil || d.State != kyc.Pending || d.Version != 2 {
		t.Fatal("the decision reached another version", d, err)
	}
	if d, err := s.QueryStatus(t.Context(), kyc.Review{RequestID: second.RequestID, VendorRef: first.VendorRef, Level: "L1"}); !errors.Is(err, ports.ErrConflict) || d.State != kyc.Unknown {
		t.Fatal("the review of another request", d, err)
	}
	in.VendorRef = first.VendorRef
	if _, err := s.SubmitApplication(t.Context(), in); !errors.Is(err, ports.ErrConflict) {
		t.Fatal("two numbers for one request", err)
	}
	s.FailNext(simkyc.OpQuery, simkit.TimeoutExecuted)
	if d, err := s.QueryStatus(t.Context(), kyc.Review{RequestID: first.RequestID, VendorRef: first.VendorRef, Level: "L1"}); !errors.Is(err, ports.ErrUnknown) || d != (kyc.Decision{VendorRef: first.VendorRef}) {
		t.Fatal(d, err)
	}
	events := s.Drain()
	e, err := s.VerifyWebhook(events[2])
	if err != nil || len(events) != 3 || e.Kind != ports.EventDecision || e.Decision.State != kyc.Rejected || e.Decision.Version != 1 || e.Decision.Reason != "DOCUMENT_UNREADABLE" {
		t.Fatal(e, err)
	}
	if d, _ := s.QueryStatus(t.Context(), kyc.Review{RequestID: first.RequestID, VendorRef: first.VendorRef, Level: "L1"}); d != e.Decision {
		t.Fatal("the event differs from the query", d, e)
	}
}

func TestMalformedDecision(t *testing.T) {
	s := start(t)
	good := kyc.Decision{ApplicationID: "A1", Version: 1, Level: "L1", State: kyc.Approved}
	emit := func(kind ports.EventKind, data any) error {
		s.Emit(kind, data)
		e, err := s.VerifyWebhook(s.Drain()[0])
		if err != nil && (e.Delivery.EventID == "" || e != (kyc.WebhookEvent{Delivery: e.Delivery})) {
			t.Fatal("an unreadable event keeps its delivery and nothing else", e)
		}
		return err
	}
	if err := emit(ports.EventDecision, good); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"kind": emit(ports.EventPayout, good), "shape": emit(ports.EventDecision, json.RawMessage("[]")),
		"application": emit(ports.EventDecision, kyc.Decision{Level: "L1", State: kyc.Approved}), "state": emit(ports.EventDecision, kyc.Decision{ApplicationID: "A1", Level: "L1", State: "MAYBE"}),
		"level":    emit(ports.EventDecision, kyc.Decision{ApplicationID: "A1", State: kyc.Approved}),
		"no state": emit(ports.EventDecision, kyc.Decision{ApplicationID: "A1", Level: "L1"}),
	} {
		if !errors.Is(err, ports.ErrMalformed) {
			t.Error(name, err)
		}
	}
}

func TestConfiguration(t *testing.T) {
	for _, cfg := range []simkyc.Config{{Next: simkit.Sequence(1), Keys: []ports.WebhookKey{key}}, {Now: time.Now, Next: simkit.Sequence(1)}} {
		if _, err := simkyc.New(cfg); !errors.Is(err, ports.ErrInvalid) {
			t.Fatal(err)
		}
	}
}
