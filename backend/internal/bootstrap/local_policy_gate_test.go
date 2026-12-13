package bootstrap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
)

type handoffSource struct {
	c               hedge.Control
	readErr, ackErr error
	reads           int
	acks            []string
}

func (s *handoffSource) ExecutionState(_ context.Context, entity string) (hedge.Control, error) {
	s.reads++
	if entity != "issuer" {
		return hedge.Control{}, errIsolation
	}
	return s.c, s.readErr
}
func (s *handoffSource) AckHalt(_ context.Context, c hedge.Control, node, writer string) error {
	if c != s.c || !c.Halted || node != "simulation-1" {
		return errIsolation
	}
	if s.ackErr != nil {
		return s.ackErr
	}
	s.acks = append(s.acks, fmt.Sprintf("%d/%s/%s", c.Revision, c.ID, writer))
	return nil
}

type watchedGate struct {
	localGate
	name string
	log  *[]string
	skip bool
}

func (g *watchedGate) Sync(ctx context.Context, store hedge.ControlStore) error {
	*g.log = append(*g.log, g.name+" sync")
	if g.skip {
		return nil
	}
	return g.localGate.Sync(ctx, store)
}
func (g *watchedGate) Revoke() {
	*g.log = append(*g.log, g.name+" revoke")
	g.localGate.Revoke()
}

func controlSample(revision int64) hedge.Control {
	c := hedge.Control{Entity: "issuer", Revision: revision, ChangedAt: time.Unix(1234, revision*1000).UTC()}
	switch revision {
	case 1:
		c.ID, c.Writer = "initialize", "initial-writer-generation"
	case 2:
		c.ID, c.Halted = "policy-stop-first", true
	case 3:
		c.ID, c.Writer = "approved-resume", "private-writer-generation"
	case 4:
		c.ID, c.Halted = "policy-stop-final", true
	default:
		c.ID = "unknown"
	}
	return c
}

func gateFixture(t *testing.T) (*localSites, *policyHandoff, *handoffSource, *[]string) {
	t.Helper()
	r, _, _ := policyFixture(t)
	controls := &handoffSource{}
	r.syncSource = controls
	h := newPolicyHandoff(r, hedge.NewGate("issuer", "simulation-1", r.writer))
	events := new([]string)
	h.first = &watchedGate{localGate: h.first, name: "first", log: events}
	h.next = &watchedGate{localGate: h.next, name: "next", log: events}
	return r, h, controls, events
}

func stepGate(t *testing.T, h *policyHandoff, s *handoffSource, revision int64) {
	t.Helper()
	s.c = controlSample(revision)
	before := s.reads
	checkLocal(t, h.sync(t.Context(), time.Time{}))
	if s.reads != before+1 {
		t.Fatal("heartbeat did not use a single control sample")
	}
}

func TestPolicyGateAssembly(t *testing.T) {
	r, _, _ := policyFixture(t)
	peer := newPolicyPeer()
	if peer.nextWriter == "" || peer.nextWriter == newPolicyPeer().nextWriter || cap(peer.running) != 1 {
		t.Fatal("next writer is not new or heartbeat can wait for consumer")
	}
	for _, writer := range []string{"", r.writer} {
		peer.nextWriter = writer
		r.peer.policy = peer
		if !errors.Is(r.policySetup(profiles()), errIsolation) {
			t.Fatal("accepted the retired writer")
		}
	}
	r.peer.policy = newPolicyPeer()
	r.source = &seedTrace{t: t}
	// A malformed first control would pass an ordinary Gate.Sync. The
	// rehearsal must fail before material processing or site listeners.
	bad := controlSample(1)
	bad.Writer = r.peer.policy.nextWriter
	r.syncSource = &handoffSource{c: bad}
	err := r.run(t.Context(), func(string, string) (net.Listener, error) {
		t.Fatal("opened with the standby generation already active")
		return nil, errStep
	})
	if !errors.Is(err, errIsolation) {
		t.Fatal("policy heartbeat not installed")
	}
}

func TestPolicyGateRotation(t *testing.T) {
	r, h, s, events := gateFixture(t)
	_, _, now := exampleNote(t)
	for _, n := range []int64{1, 1, 2, 2} {
		stepGate(t, h, s, n)
	}
	if !slices.Equal(s.acks, []string{"2/policy-stop-first/initial-writer-generation"}) ||
		!slices.Equal(*events, []string{"first sync", "first sync", "first sync", "first sync"}) || len(h.policy.running) != 0 {
		t.Fatal("premature activation or first writer did not ACK")
	}
	h.policy.finished.Store(true)
	stepGate(t, h, s, 3)
	if !slices.Equal((*events)[4:], []string{"first revoke", "next sync"}) || len(h.policy.running) != 1 {
		t.Fatal("successor must become visible only after revocation and sync")
	}
	n := policyEnvelope(now, "RESUME_SYNC", `{"Revision":3}`)
	policyAnswer(t, r, now, n, "SYNCED")
	policyAnswer(t, r, now, n, "DENIED")
	if s.reads != 6 || len(s.acks) != 1 {
		t.Fatal("running check did not reread once or wrote an ACK")
	}
	for _, n := range []int64{3, 4, 4} {
		stepGate(t, h, s, n)
	}
	if len(h.policy.running) != 0 || !slices.Equal((*events)[6:], []string{"next sync", "next sync", "next sync"}) ||
		!slices.Equal(s.acks, []string{"2/policy-stop-first/initial-writer-generation", "4/policy-stop-final/private-writer-generation"}) {
		t.Fatal("writer reused, ACK fabricated, repeated or missed")
	}
}

func TestPolicyGateRefusesGaps(t *testing.T) {
	for _, v := range []struct {
		name           string
		after, attempt int64
		change         func(*policyHandoff, *handoffSource)
	}{
		{"initial-stop", 0, 2, nil},
		{"no-first-ack", 1, 3, nil},
		{"no-observed-resume", 2, 4, nil},
		{"another-run", 4, 5, nil},
		{"regression", 3, 2, nil},
		{"foreign", 1, 2, func(_ *policyHandoff, s *handoffSource) { s.c.Entity = "another" }},
		{"different-first-id", 0, 1, func(_ *policyHandoff, s *handoffSource) { s.c.ID = "another" }},
		{"no-time", 0, 1, func(_ *policyHandoff, s *handoffSource) { s.c.ChangedAt = time.Time{} }},
		{"late-read", 2, 3, func(h *policyHandoff, s *handoffSource) { s.c.ChangedAt = h.current.ChangedAt.Add(-time.Microsecond) }},
		{"same-revision-new-time", 2, 2, func(_ *policyHandoff, s *handoffSource) { s.c.ChangedAt = s.c.ChangedAt.Add(time.Microsecond) }},
		{"first-halt-id", 1, 2, func(_ *policyHandoff, s *handoffSource) { s.c.ID = "other" }},
		{"first-halt-writer", 1, 2, func(h *policyHandoff, s *handoffSource) { s.c.Writer = h.original }},
		{"halt-required", 1, 2, func(_ *policyHandoff, s *handoffSource) { s.c.Halted = false }},
		{"unapproved", 2, 3, func(h *policyHandoff, _ *handoffSource) { h.policy.finished.Store(false) }},
		{"lost-first-ack", 2, 3, func(h *policyHandoff, _ *handoffSource) { h.acked = 0 }},
		{"writer-reuse", 2, 3, func(h *policyHandoff, s *handoffSource) { s.c.Writer = h.original }},
		{"writer-alias", 2, 3, func(h *policyHandoff, s *handoffSource) { h.policy.nextWriter = h.original; s.c.Writer = h.original }},
		{"writer-other", 2, 3, func(_ *policyHandoff, s *handoffSource) { s.c.Writer = "someone-else" }},
		{"no-command", 2, 3, func(_ *policyHandoff, s *handoffSource) { s.c.ID = "" }},
		{"wrong-phase", 2, 3, func(_ *policyHandoff, s *handoffSource) { s.c.Halted = true }},
		{"last-halt-id", 3, 4, func(_ *policyHandoff, s *handoffSource) { s.c.ID = "policy-stop-first" }},
		{"last-halt-writer", 3, 4, func(h *policyHandoff, s *handoffSource) { s.c.Writer = h.original }},
		{"last-halt-required", 3, 4, func(_ *policyHandoff, s *handoffSource) { s.c.Halted = false }},
		{"ack-skipped", 1, 2, func(h *policyHandoff, _ *handoffSource) { h.first.(*watchedGate).skip = true }},
		{"new-ack-skipped", 3, 4, func(h *policyHandoff, _ *handoffSource) { h.next.(*watchedGate).skip = true }},
	} {
		t.Run(v.name, func(t *testing.T) {
			_, h, s, events := gateFixture(t)
			h.policy.finished.Store(true)
			for n := int64(1); n <= v.after; n++ {
				stepGate(t, h, s, n)
			}
			s.c = controlSample(v.attempt)
			if v.change != nil {
				v.change(h, s)
			}
			acks := len(s.acks)
			if !errors.Is(h.sync(t.Context(), time.Time{}), errIsolation) || !h.failed || len(s.acks) != acks || len(*events) < 2 ||
				!slices.Equal((*events)[len(*events)-2:], []string{"first revoke", "next revoke"}) {
				t.Fatal("invalid authority advanced or did not revoke")
			}
			if !errors.Is(h.sync(t.Context(), time.Time{}), errIsolation) {
				t.Fatal("failure was not permanent")
			}
		})
	}
}

func TestPolicyGateFailures(t *testing.T) {
	for _, n := range []int64{1, 2, 4} {
		_, h, s, _ := gateFixture(t)
		h.policy.finished.Store(true)
		for i := int64(1); i < n; i++ {
			stepGate(t, h, s, i)
		}
		s.c = controlSample(n)
		if n == 1 {
			s.readErr = errStep
		} else {
			s.ackErr = errStep
		}
		if !errors.Is(h.sync(t.Context(), time.Time{}), errStep) || !h.failed || h.acked == n {
			t.Fatal("missed read or ACK failure")
		}
	}
}

func TestPolicyGateReadback(t *testing.T) {
	_, _, now := exampleNote(t)
	n := policyEnvelope(now, "RESUME_SYNC", `{"Revision":3}`)
	r, h, s, _ := gateFixture(t)
	policyAnswer(t, r, now, n, "DENIED")
	h.policy.finished.Store(true)
	policyAnswer(t, r, now, policyEnvelope(now, "RESUME_SYNC", firstRequest), "DENIED")
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	answer, err := r.acceptPolicy(stopped, n, now)
	if answer != "" || !errors.Is(err, context.Canceled) || s.reads != 0 {
		t.Fatal("missing heartbeat confirmed")
	}
	for _, name := range []string{"read-failed", "new-halt", "tampered", "wrong-writer", "wrong-revision", "halted"} {
		r, h, s, _ := gateFixture(t)
		h.policy.finished.Store(true)
		s.c = controlSample(3)
		observed := s.c
		switch name {
		case "read-failed":
			s.readErr = errStep
		case "new-halt":
			s.c = controlSample(4)
		case "tampered":
			s.c.ID = "different"
		case "wrong-writer":
			s.c.Writer = h.original
			observed = s.c
		case "wrong-revision":
			s.c.Revision = 1
			observed = s.c
		case "halted":
			s.c.Halted = true
			observed = s.c
		}
		h.policy.running <- observed
		if name == "read-failed" {
			policyFailure(t, r, now, n, errStep)
		} else {
			policyAnswer(t, r, now, n, "DENIED")
		}
		if len(s.acks) != 0 || s.reads != 1 {
			t.Fatal("confirmation changed sender state")
		}
	}
}

func TestPolicyMaterialStream(t *testing.T) {
	key, _, _ := exampleNote(t)
	now := time.Now().UTC()
	x := localExample(t)
	x.client = postgres.ClientAccounts{Settlement: "posted-client", Unallocated: "pending-client"}
	run := policyCommitment(key)
	note := materialNote{Run: run, Sequence: 1, Entity: "issuer", Purpose: "POLICY_CHOICES", IssuedMS: now.UnixMilli(), Document: firstChoice}
	body := sealFrame(key, textJSON(t, note)) + "\n"
	input := append(bytes.Clone(key), []byte(body+body)...)
	channel := &scriptedMaterial{in: bytes.NewReader(input)}
	x.peer = &materialPeer{Conn: channel, run: run}
	checkLocal(t, x.materialSetup(t.Context(), profiles()))
	defer x.peer.release()
	_, s, _ := policyFixture(t)
	r := &localSites{localScenario: x, source: s}
	err := x.peer.serve(t.Context(), r.acceptMaterial, time.Now)
	if !errors.Is(err, errIsolation) || channel.out.String() != "RECORDED "+x.writerHash()+"\nDENIED\n" ||
		s.transactions != 1 || len(s.choices) != 1 || strings.Contains(channel.out.String(), x.peer.policy.nextWriter) {
		t.Fatal("private dispatch did not bind exactly one choice to the future writer")
	}
}

// The verifier can arrive on either side of a heartbeat. The sole rendezvous
// carries an observed fact and never waits while holding a database transaction.
func TestPolicyGateConcurrentWait(t *testing.T) {
	r, h, s, _ := gateFixture(t)
	stepGate(t, h, s, 1)
	stepGate(t, h, s, 2)
	h.policy.finished.Store(true)
	s.c = controlSample(3)
	verified := make(chan bool, 1)
	go func() {
		got, err := r.confirmPolicy(t.Context(), `{"Revision":3}`)
		verified <- got == "SYNCED" && err == nil
	}()
	checkLocal(t, h.sync(t.Context(), time.Time{}))
	if !<-verified || s.reads != 4 || len(s.acks) != 1 {
		t.Fatal("concurrent confirmation skipped sync or emitted another ACK")
	}
	stepGate(t, h, s, 4)
	if len(s.acks) != 2 {
		t.Fatal("final ACK not observed")
	}
}
