//go:build simulation

package bootstrap

import (
	"context"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
)

type localGate interface {
	Sync(context.Context, hedge.ControlStore) error
	Revoke()
}

// execution_writer_once forbids reusing a running writer, even after a halt.
// Both local gates have no sender. The successor cannot observe a running
// epoch until the retired gate has acknowledged its halt and been revoked.
type policyHandoff struct {
	source      hedge.ControlStore
	policy      *policyPeer
	original    string
	first, next localGate
	current     hedge.Control
	acked       int64
	failed      bool
}

func newPolicyHandoff(r *localSites, first *hedge.Gate) *policyHandoff {
	return &policyHandoff{
		source: r.syncSource, policy: r.peer.policy, original: r.writer, first: first,
		next: hedge.NewGate(issuer, worker, r.peer.policy.nextWriter),
	}
}

func (h *policyHandoff) accepts(c hedge.Control) bool {
	prior := h.current
	if c.Entity != issuer || c.ChangedAt.UnixMicro() <= 0 || c.ID == "" ||
		c.Revision < prior.Revision || c.Revision > prior.Revision+1 ||
		c.ChangedAt.Before(prior.ChangedAt) || c.Revision == prior.Revision && c != prior {
		return false
	}
	switch c.Revision {
	case 1:
		return !c.Halted && c.ID == "initialize" && c.Writer == h.original
	case 2:
		return c.Halted && c.Writer == "" && c.ID == "policy-stop-first"
	case 3:
		return !c.Halted && h.acked == 2 && h.policy.finished.Load() &&
			c.Writer == h.policy.nextWriter && c.Writer != h.original
	case 4:
		return c.Halted && c.Writer == "" && c.ID == "policy-stop-final"
	}
	return false
}

// One primary read per tick, exactly as in the ordinary heartbeat. The gate
// consumes that same sample synchronously, avoiding a second read that could
// select a different generation between validation and Sync.
func (h *policyHandoff) sync(ctx context.Context, _ time.Time) (err error) {
	if h.failed {
		return errIsolation
	}
	defer func() {
		if err != nil {
			h.failed = true
			h.first.Revoke()
			h.next.Revoke()
		}
	}()
	c, err := h.source.ExecutionState(ctx, issuer)
	if err != nil {
		return err
	}
	if !h.accepts(c) {
		return errIsolation
	}
	switchNow := c.Revision == 3 && h.current.Revision == 2
	if switchNow {
		h.first.Revoke()
	}
	h.current = c
	selected := h.first
	if c.Revision >= 3 {
		selected = h.next
	}
	if err = selected.Sync(ctx, h); err != nil {
		return err
	}
	if c.Halted && h.acked != c.Revision {
		return errIsolation
	}
	if switchNow {
		// Buffered for the sole transition; never wait for the verifier here.
		h.policy.running <- c
	}
	return nil
}

func (h *policyHandoff) ExecutionState(ctx context.Context, _ string) (hedge.Control, error) {
	return h.current, ctx.Err()
}

func (h *policyHandoff) AckHalt(ctx context.Context, c hedge.Control, node, writer string) error {
	if err := h.source.AckHalt(ctx, c, node, writer); err != nil {
		return err
	}
	h.acked = c.Revision
	return nil
}

// The private verifier can confirm the observed transition once. This is
// not an ACK and grants no authority. Halt ACKs always go through AckHalt.
func (r *localSites) confirmPolicy(ctx context.Context, document string) (string, error) {
	p := r.peer.policy
	if document != `{"Revision":3}` || p.checked || !p.finished.Load() {
		return "DENIED", nil
	}
	wait, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	select {
	case <-wait.Done():
		return "", wait.Err()
	case observed := <-p.running:
		p.checked = true
		current, err := r.syncSource.ExecutionState(wait, issuer)
		if err != nil {
			return "", err
		}
		if current != observed || current.Halted || current.Revision != 3 || current.Writer != p.nextWriter {
			return "DENIED", nil
		}
		return "SYNCED", nil
	}
}
