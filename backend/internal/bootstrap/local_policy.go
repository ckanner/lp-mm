//go:build simulation

package bootstrap

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/jackc/pgx/v5"
)

// The private material reader owns the pending cut. Only the approved
// flag and the one-shot observation cross the heartbeat boundary.
type policyPeer struct {
	latest     policyWitness
	oldStock   int64
	nextWriter string
	finished   atomic.Bool
	running    chan hedge.Control
	checked    bool
}

func newPolicyPeer() *policyPeer {
	return &policyPeer{nextWriter: rand.Text(), running: make(chan hedge.Control, 1)}
}

type policyWitness struct {
	command, fingerprint string
	capturedUS, stock    int64
}

func policyCommitment(key []byte) string {
	sum := sha256.New()
	_, _ = sum.Write([]byte("lpmm/local/policy/v1\n"))
	_, _ = sum.Write(key)
	return fmt.Sprintf("%x", sum.Sum(nil))
}

func policyResource() string {
	return ops.ResourceID(issuer, "QUOTE_TEMPLATE", "client", "client", symbol)
}

func (x *localScenario) policySetup(users []id.Profile) error {
	if x.peer.policy.nextWriter == "" || x.peer.policy.nextWriter == x.writer {
		return errIsolation
	}
	// The independent source also knows a private template. Importing it
	// never expands the board's allow-list or the operator's grants.
	resource := policyResource()
	x.approval.Choices[resource] = []string{"small"}
	for i := range users {
		if users[i].Role == id.Operator {
			users[i].Grants = []string{"OPS_CONTEXT", "CONFIG_READ", "AUDIT_READ", "OPS_ALL_PARTIES",
				"OPS_ALL_ACCOUNTS", "RULE_MANAGE", resource, "RESUME_SENDING"}
		}
	}
	return nil
}

func (x *localScenario) writerHash() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(x.peer.policy.nextWriter)))
}

func materialDocument(document string, value any) bool {
	if json.Unmarshal([]byte(document), value) != nil {
		return false
	}
	raw, _ := json.Marshal(value)
	return bytes.Equal(raw, []byte(document))
}

func (r *localSites) acceptPolicy(ctx context.Context, n materialNote, now time.Time) (string, error) {
	issued := time.UnixMilli(n.IssuedMS)
	if n.Run != r.peer.run || n.Entity != issuer || r.approval.Entity != issuer || r.writer == "" ||
		issued.Before(time.UnixMicro(r.approval.FromUS)) || issued.After(now) || now.UnixMicro() >= r.approval.UntilUS {
		return "DENIED", nil
	}
	switch n.Purpose {
	case "POLICY_CHOICES":
		return r.acceptChoices(ctx, n.Document)
	case "RESUME_CUT":
		return r.capturePolicy(ctx, n)
	case "RESUME_PROOF":
		return r.acceptProof(ctx, n, now)
	case "RESUME_SYNC":
		return r.confirmPolicy(ctx, n.Document)
	}
	return "DENIED", nil
}

type choiceNote struct {
	Party, Subject, Pair, Kind                                      string
	Expected                                                        int64
	Proof, Name, Through, ExtraBPS, PrivateThrough, PrivateExtraBPS string
}

func (r *localSites) acceptChoices(ctx context.Context, document string) (string, error) {
	var v choiceNote
	first := choiceNote{"client", "client", symbol, "QUOTE_TEMPLATE", 1, "choice-one", "small", "0.02", "1", "0.06", "3"}
	second := choiceNote{"client", "client", symbol, "QUOTE_TEMPLATE", 2, "choice-two", "small", "0.03", "17", "0.06", "3"}
	if !materialDocument(document, &v) || v != first && v != second ||
		r.client.Settlement == "" || !slices.Equal(r.approval.Choices[policyResource()], []string{"small"}) {
		return "DENIED", nil
	}
	options := postgres.PolicyChoices{
		Entity: issuer, Party: v.Party, Subject: v.Subject, Pair: v.Pair,
		Actor: "local-choices", Proof: v.Proof, Expected: v.Expected,
		Templates: map[string][]orders.Tier{
			v.Name:    {{Through: v.Through, ExtraBPS: v.ExtraBPS}},
			"private": {{Through: v.PrivateThrough, ExtraBPS: v.PrivateExtraBPS}},
		},
	}
	var answer string
	err := r.source.change(ctx, func(ctx context.Context, f localFacts) error {
		result, e := f.ApprovePolicyChoices(ctx, options)
		if e != nil {
			return e
		}
		if result.ID != v.Expected+1 {
			return errIsolation
		}
		answer = "RECORDED"
		if result.Replay {
			answer = "REPLAY"
		} else if v == first {
			answer += " " + r.writerHash()
		}
		return nil
	})
	return policyOutcome(answer, err)
}

// Only definitive rejections qualify as a negative test. A failed commit,
// rollback error or broken connection aborts the rehearsal without an ACK.
func policyOutcome(answer string, err error) (string, error) {
	if err == postgres.ErrConflict || err == pgx.ErrNoRows {
		return "DENIED", nil
	}
	if err != nil {
		return "", err
	}
	return answer, nil
}

type cutReply struct {
	Run                     string
	Sequence                int64
	Entity                  string
	Revision                int64
	CommandID               string
	RequestedUS             int64
	WriterHash, Fingerprint string
	CapturedUS              int64
	Facts                   []byte
}

// Keep the exact JSONB bytes. Decoding and reserializing money or changing
// whitespace before hashing would no longer identify the database cut.
func (v cutReply) witness() (policyWitness, bool) {
	var facts struct {
		Entity       string
		Halt, Policy int64
		CapturedUS   int64 `json:"captured_us"`
		Nodes        []string
		Inventory    []struct{ Revision int64 }
	}
	if len(v.Facts) > 23000 || fmt.Sprintf("%x", sha256.Sum256(v.Facts)) != v.Fingerprint ||
		json.Unmarshal(v.Facts, &facts) != nil || facts.Entity != issuer || facts.Halt != v.Revision ||
		facts.Policy != 2 || facts.CapturedUS != v.CapturedUS || v.CapturedUS < v.RequestedUS ||
		!slices.Equal(facts.Nodes, []string{worker}) || len(facts.Inventory) != 2 ||
		facts.Inventory[0].Revision < 1 || facts.Inventory[0].Revision != facts.Inventory[1].Revision {
		return policyWitness{}, false
	}
	return policyWitness{v.CommandID, v.Fingerprint, v.CapturedUS, facts.Inventory[0].Revision}, true
}

func (r *localSites) capturePolicy(ctx context.Context, n materialNote) (string, error) {
	var request struct{ Revision int64 }
	if !materialDocument(n.Document, &request) || request.Revision != 2 && request.Revision != 4 {
		return "DENIED", nil
	}
	state, err := r.syncSource.ExecutionState(ctx, issuer)
	if err != nil {
		return "", err
	}
	command := "policy-stop-first"
	if request.Revision == 4 {
		command = "policy-stop-final"
	}
	if state.Entity != issuer || state.Revision != request.Revision || state.ID != command || !state.Halted || state.ChangedAt.UnixMicro() <= 0 {
		return "DENIED", nil
	}
	// An intervening halt, missing ACK or expired policy makes the query
	// return no rows. No sender can fill these observations on our behalf.
	var cut board.ResumeCut
	err = r.source.change(ctx, func(ctx context.Context, f localFacts) error {
		var e error
		cut, e = f.CaptureBoardResume(ctx, issuer, state.Revision)
		return e
	})
	if err != nil {
		return policyOutcome("", err)
	}
	reply := cutReply{n.Run, n.Sequence, issuer, state.Revision, state.ID, state.ChangedAt.UnixMicro(),
		r.writerHash(), cut.Fingerprint, cut.CapturedUS, cut.Facts}
	witness, valid := reply.witness()
	if !valid {
		return "DENIED", nil
	}
	r.peer.policy.latest = witness
	raw, _ := json.Marshal(reply)
	return "CUT " + string(raw), nil
}

type proofNote struct {
	Revision                        int64
	CommandID                       string
	Nodes                           []string
	WriterHash, Fingerprint         string
	CapturedUS, VerifiedUS, UntilUS int64
	Proof                           string
}

func (r *localSites) acceptProof(ctx context.Context, n materialNote, now time.Time) (string, error) {
	state := r.peer.policy
	cut := state.latest
	alias := "stock-old"
	if state.oldStock > 0 {
		alias = "stock-new"
	}
	var v proofNote
	if !materialDocument(n.Document, &v) || state.finished.Load() || cut.stock <= state.oldStock ||
		v.Revision != 2 || cut.command != "policy-stop-first" || v.CommandID != cut.command ||
		v.WriterHash != r.writerHash() || !slices.Equal(v.Nodes, []string{worker}) || v.Proof != alias ||
		v.CapturedUS != cut.capturedUS || v.Fingerprint != cut.fingerprint ||
		v.VerifiedUS < cut.capturedUS || v.VerifiedUS > now.UnixMicro() || v.VerifiedUS/1000 > n.IssuedMS ||
		v.UntilUS != cut.capturedUS+15*time.Second.Microseconds() || v.UntilUS > r.approval.UntilUS || now.UnixMicro() >= v.UntilUS {
		return "DENIED", nil
	}
	proof := board.ResumeProof{Entity: issuer, Verifier: "local-review", Proof: v.Proof, Writer: state.nextWriter,
		Revision: v.Revision, Nodes: v.Nodes, Fingerprint: v.Fingerprint, CapturedUS: v.CapturedUS,
		VerifiedUS: v.VerifiedUS, UntilUS: v.UntilUS}
	err := r.source.change(ctx, func(ctx context.Context, f localFacts) error {
		result, e := f.ApproveBoardResume(ctx, proof)
		if e != nil {
			return e
		}
		if result.ID != proof.Revision || result.Replay {
			return errIsolation
		}
		return nil
	})
	if err != nil {
		return policyOutcome("", err)
	}
	state.finished.Store(state.oldStock != 0)
	state.oldStock, state.latest = cut.stock, policyWitness{}
	return "RECORDED", nil
}
