package bootstrap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/jackc/pgx/v5"
)

func (s *seedTrace) ApprovePolicyChoices(context.Context, postgres.PolicyChoices) (postgres.Result, error) {
	return postgres.Result{}, s.step("unexpected-policy-choice")
}
func (s *seedTrace) CaptureBoardResume(context.Context, string, int64) (board.ResumeCut, error) {
	return board.ResumeCut{}, s.step("unexpected-policy-cut")
}
func (s *seedTrace) ApproveBoardResume(context.Context, board.ResumeProof) (postgres.Result, error) {
	return postgres.Result{}, s.step("unexpected-policy-proof")
}

const (
	firstChoice  = `{"Party":"client","Subject":"client","Pair":"BTC/USDT","Kind":"QUOTE_TEMPLATE","Expected":1,"Proof":"choice-one","Name":"small","Through":"0.02","ExtraBPS":"1","PrivateThrough":"0.06","PrivateExtraBPS":"3"}`
	secondChoice = `{"Party":"client","Subject":"client","Pair":"BTC/USDT","Kind":"QUOTE_TEMPLATE","Expected":2,"Proof":"choice-two","Name":"small","Through":"0.03","ExtraBPS":"17","PrivateThrough":"0.06","PrivateExtraBPS":"3"}`
	firstRequest = `{"Revision":2}`
	finalRequest = `{"Revision":4}`
)

// The original statement and policy roles use the same wire framing, but
// neither commitment may enroll the other's capabilities.
func TestPolicyMaterialRoles(t *testing.T) {
	key, original, _ := exampleNote(t)
	run := fmt.Sprintf("%x", sha256.Sum256(append([]byte("lpmm/local/policy/v1\n"), key...)))
	template := ops.ResourceID("issuer", "QUOTE_TEMPLATE", "client", "client", "BTC/USDT")
	for _, scope := range []string{"ordinary", "settlement", "policy"} {
		x := localExample(t)
		users, want := profiles(), profiles()
		origin := len(x.directory)
		if scope != "ordinary" {
			binding := original.Run
			if scope == "policy" {
				binding = run
			}
			x.peer = &materialPeer{Conn: &scriptedMaterial{in: bytes.NewReader(key)}, run: binding}
			checkLocal(t, x.materialSetup(t.Context(), users))
			defer x.peer.release()
		}
		switch scope {
		case "policy":
			want[4].Grants = []string{"OPS_CONTEXT", "CONFIG_READ", "AUDIT_READ", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", "RULE_MANAGE", template, "RESUME_SENDING"}
			if x.peer.policy == nil || len(x.directory) != origin ||
				!slices.Equal(x.approval.Choices[template], []string{"small"}) || len(x.approval.Choices) != 2 {
				t.Fatal("incorrect policy authority")
			}
			// Legitimate funding proof content cannot cross to this role.
			x.client = postgres.ClientAccounts{Settlement: "posted-client", Unallocated: "pending-client"}
			n := original
			n.Run, n.IssuedMS = run, time.Now().UnixMilli()
			n.Document = textJSON(t, samplePair(n.IssuedMS))
			answer, err := (&localSites{localScenario: x}).acceptMaterial(t.Context(), n)
			if answer != "DENIED" || err != nil {
				t.Fatal("statement imported through policy source")
			}
		case "settlement":
			want[4].Grants = append(want[4].Grants, "CASH_REGISTER", "SETTLEMENT_ALLOCATE")
			if x.peer.policy != nil || len(x.directory) != origin+3 || len(x.approval.Choices) != 1 {
				t.Fatal("choice authority shared with settlement role")
			}
			original.Purpose, original.Document = "POLICY_CHOICES", firstChoice
			answer, err := (&localSites{localScenario: x}).acceptMaterial(t.Context(), original)
			if answer != "DENIED" || err != nil {
				t.Fatal("policy imported through statement source")
			}
			original.Purpose = "SETTLEMENT_PAIR"
		case "ordinary":
			if len(x.approval.Choices) != 1 || len(x.approval.Choices[template]) != 0 {
				t.Fatal("ordinary authority expanded")
			}
		}
		if !reflect.DeepEqual(users, want) || !users[4].Valid() || users[4].Role != id.Operator || !users[4].TradingLead {
			t.Fatalf("wrong authorization for %s", scope)
		}
	}
}

// An isolated control feed and a transaction spy. SQL locking, expiry and
// actual ACK insertion are verified separately against a disposable PG19.
type approvalTrace struct {
	*seedTrace
	control                        hedge.Control
	cut                            board.ResumeCut
	controlErr, callErr, commitErr error
	result                         postgres.Result
	choices                        []postgres.PolicyChoices
	proofs                         []board.ResumeProof
	calls                          int
	transactions                   int
}

func (s *approvalTrace) change(ctx context.Context, fn func(context.Context, localFacts) error) error {
	s.transactions++
	if err := fn(ctx, s); err != nil {
		return err
	}
	return s.commitErr
}
func (s *approvalTrace) ExecutionState(_ context.Context, entity string) (hedge.Control, error) {
	if entity != "issuer" {
		s.t.Fatal("control outside entity")
	}
	return s.control, s.controlErr
}
func (s *approvalTrace) AckHalt(context.Context, hedge.Control, string, string) error {
	s.t.Fatal("material source attempted acknowledgement")
	return errStep
}
func (s *approvalTrace) CaptureBoardResume(_ context.Context, entity string, revision int64) (board.ResumeCut, error) {
	if entity != "issuer" || revision != s.control.Revision {
		s.t.Fatal("wrong cut scope")
	}
	s.calls++
	return s.cut, s.callErr
}
func (s *approvalTrace) ApproveBoardResume(_ context.Context, v board.ResumeProof) (postgres.Result, error) {
	s.proofs = append(s.proofs, v)
	return s.result, s.callErr
}
func (s *approvalTrace) ApprovePolicyChoices(_ context.Context, v postgres.PolicyChoices) (postgres.Result, error) {
	s.choices = append(s.choices, v)
	return s.result, s.callErr
}

func policyFixture(t *testing.T) (*localSites, *approvalTrace, time.Time) {
	t.Helper()
	_, _, now := exampleNote(t)
	x := &localScenario{writer: "initial-writer-generation", approval: localApproval(now),
		peer:   &materialPeer{run: strings.Repeat("b", 64), policy: newPolicyPeer()},
		client: postgres.ClientAccounts{Settlement: "posted-client", Unallocated: "pending-client"}}
	x.peer.policy.nextWriter = "private-writer-generation"
	checkLocal(t, x.policySetup(profiles()))
	s := &approvalTrace{seedTrace: &seedTrace{t: t}, result: postgres.Result{ID: 2},
		control: hedge.Control{Entity: "issuer", ID: "policy-stop-first", Revision: 2, Halted: true, ChangedAt: now.Add(-time.Second)}}
	s.cut = sampleCut(now, 2, 7)
	return &localSites{localScenario: x, source: s, syncSource: s}, s, now
}
func sampleCut(now time.Time, revision, stock int64) board.ResumeCut {
	us := now.Add(-100 * time.Millisecond).UnixMicro()
	facts := fmt.Appendf(nil, `{"entity": "issuer", "halt": %d, "policy": 2, "nodes": ["simulation-1"], "captured_us": %d, "inventory": [{"revision": %d}, {"revision": %d}], "amount": 1.000000000000000001}`, revision, us, stock, stock)
	return board.ResumeCut{Facts: facts, Fingerprint: fmt.Sprintf("%x", sha256.Sum256(facts)), CapturedUS: us}
}
func policyEnvelope(now time.Time, purpose, document string) materialNote {
	return materialNote{Run: strings.Repeat("b", 64), Sequence: 9, Entity: "issuer", Purpose: purpose, IssuedMS: now.UnixMilli(), Document: document}
}
func policyAnswer(t *testing.T, r *localSites, now time.Time, n materialNote, want string) {
	t.Helper()
	got, err := r.acceptPolicy(t.Context(), n, now)
	if err != nil || got != want {
		t.Fatalf("%s returned unexpected policy outcome", n.Purpose)
	}
}
func policyFailure(t *testing.T, r *localSites, now time.Time, n materialNote, target error) {
	t.Helper()
	got, err := r.acceptPolicy(t.Context(), n, now)
	if got != "" || !errors.Is(err, target) {
		t.Fatalf("%s: storage failure treated as domain answer", n.Purpose)
	}
}

func TestPolicyMaterialChoices(t *testing.T) {
	r, s, now := policyFixture(t)
	v := policyEnvelope(now, "POLICY_CHOICES", firstChoice)
	writer := fmt.Sprintf("%x", sha256.Sum256([]byte("private-writer-generation")))
	policyAnswer(t, r, now, v, "RECORDED "+writer)
	s.result.Replay = true
	policyAnswer(t, r, now, v, "REPLAY")
	v.Document, s.result = secondChoice, postgres.Result{ID: 3}
	policyAnswer(t, r, now, v, "RECORDED")
	expected := postgres.PolicyChoices{Entity: "issuer", Party: "client", Subject: "client", Pair: "BTC/USDT", Actor: "local-choices", Proof: "choice-one", Expected: 1,
		Templates: map[string][]orders.Tier{"small": {{Through: "0.02", ExtraBPS: "1"}}, "private": {{Through: "0.06", ExtraBPS: "3"}}}}
	if s.transactions != 3 || len(s.choices) != 3 || !reflect.DeepEqual(s.choices[0], expected) || !reflect.DeepEqual(s.choices[1], expected) {
		t.Fatal("initial template, source, proof or exact replay changed")
	}
	expected.Proof, expected.Expected, expected.Templates["small"] = "choice-two", 2, []orders.Tier{{Through: "0.03", ExtraBPS: "17"}}
	if !reflect.DeepEqual(s.choices[2], expected) {
		t.Fatal("replacement not bound to exact terms")
	}
	s.result.ID = 1
	policyFailure(t, r, now, v, errIsolation)
	s.callErr = postgres.ErrConflict
	policyAnswer(t, r, now, v, "DENIED")
	s.callErr = errStep
	policyFailure(t, r, now, v, errStep)
	s.callErr, s.commitErr, s.result.ID = nil, postgres.ErrCommitUnknown, 3
	policyFailure(t, r, now, v, postgres.ErrCommitUnknown)
	s.commitErr = errors.Join(postgres.ErrConflict, errStep)
	policyFailure(t, r, now, v, errStep)
}

func TestPolicyMaterialScope(t *testing.T) {
	r, s, now := policyFixture(t)
	n := policyEnvelope(now, "POLICY_CHOICES", firstChoice)
	for _, bad := range []string{"{", firstChoice + " ", strings.Replace(firstChoice, `"Party":`, `"Party":"client","Party":`, 1), strings.Replace(firstChoice, `"Party":`, `"Actor":"finance","Party":`, 1)} {
		policyAnswer(t, r, now, policyEnvelope(now, "POLICY_CHOICES", bad), "DENIED")
	}
	for _, raw := range []string{firstChoice, secondChoice} {
		var v choiceNote
		checkLocal(t, json.Unmarshal([]byte(raw), &v))
		for _, edit := range []func(*choiceNote){
			func(c *choiceNote) { c.Party = "internal" }, func(c *choiceNote) { c.Subject = "internal" },
			func(c *choiceNote) { c.Kind = "RATING" }, func(c *choiceNote) { c.Pair = "ETH/USDT" },
			func(c *choiceNote) { c.Name = "private" }, func(c *choiceNote) { c.Proof = "new" },
			func(c *choiceNote) { c.Expected++ }, func(c *choiceNote) { c.Through += "0" },
			func(c *choiceNote) { c.ExtraBPS = "8" }, func(c *choiceNote) { c.PrivateThrough = "0.3" },
			func(c *choiceNote) { c.PrivateExtraBPS = "6" },
		} {
			bad := v
			edit(&bad)
			policyAnswer(t, r, now, policyEnvelope(now, "POLICY_CHOICES", textJSON(t, bad)), "DENIED")
		}
	}
	if s.transactions != 0 {
		t.Fatal("wrong template entered transaction")
	}
	for _, edit := range []func(*localSites, *materialNote){
		func(_ *localSites, n *materialNote) { n.Entity = "other" },
		func(_ *localSites, n *materialNote) { n.Purpose = "SETTLEMENT_PAIR" },
		func(_ *localSites, n *materialNote) { n.Run = "another" },
		func(_ *localSites, n *materialNote) { n.IssuedMS++ },
		func(r *localSites, _ *materialNote) { r.approval.Entity = "other" },
		func(r *localSites, _ *materialNote) { r.writer = "" },
		func(r *localSites, _ *materialNote) { r.approval.FromUS = now.UnixMicro() + 1 },
		func(r *localSites, _ *materialNote) { r.approval.UntilUS = now.UnixMicro() },
		func(r *localSites, _ *materialNote) { r.client.Settlement = "" },
		func(r *localSites, _ *materialNote) {
			r.approval.Choices[policyResource()] = []string{"small", "private"}
		},
	} {
		x, trace, _ := policyFixture(t)
		bad := n
		edit(x, &bad)
		policyAnswer(t, x, now, bad, "DENIED")
		if trace.transactions != 0 {
			t.Fatal("unbound request entered transaction")
		}
	}
}

func captureReply(t *testing.T, r *localSites, s *approvalTrace, now time.Time, document string) cutReply {
	t.Helper()
	n := policyEnvelope(now, "RESUME_CUT", document)
	answer, err := r.acceptPolicy(t.Context(), n, now)
	checkLocal(t, err)
	if !strings.HasPrefix(answer, "CUT ") || strings.ContainsAny(answer, "\r\n") || len(answer)+1 > 32768 || strings.Contains(answer, r.writer) || strings.Contains(answer, r.peer.policy.nextWriter) {
		t.Fatal("incomplete cut or exposed writer")
	}
	var reply cutReply
	checkLocal(t, json.Unmarshal([]byte(strings.TrimPrefix(answer, "CUT ")), &reply))
	want := cutReply{n.Run, n.Sequence, "issuer", s.control.Revision, s.control.ID, s.control.ChangedAt.UnixMicro(),
		fmt.Sprintf("%x", sha256.Sum256([]byte("private-writer-generation"))), s.cut.Fingerprint, s.cut.CapturedUS, s.cut.Facts}
	if !reflect.DeepEqual(reply, want) || !strings.Contains(answer, `"Facts":"`+base64.StdEncoding.EncodeToString(s.cut.Facts)+`"`) {
		t.Fatal("cut differs from the observed facts or control")
	}
	return reply
}

func TestPolicyMaterialCut(t *testing.T) {
	r, s, now := policyFixture(t)
	n := policyEnvelope(now, "RESUME_CUT", firstRequest)
	for _, document := range []string{"", `{"Revision":1}`, `{"Revision":3}`, `{"Revision":5}`, firstRequest + " ", `{"Revision":2,"Writer":"other"}`} {
		policyAnswer(t, r, now, policyEnvelope(now, "RESUME_CUT", document), "DENIED")
	}
	original := s.control
	for _, edit := range []func(*hedge.Control){
		func(c *hedge.Control) { c.Halted = false },
		func(c *hedge.Control) { c.ID = "wrong" },
		func(c *hedge.Control) { c.Revision = 4 },
		func(c *hedge.Control) { c.ChangedAt = time.Time{} },
		func(c *hedge.Control) { c.Entity = "other" },
	} {
		s.control = original
		edit(&s.control)
		policyAnswer(t, r, now, n, "DENIED")
	}
	s.control, s.controlErr = original, errStep
	policyFailure(t, r, now, n, errStep)
	if s.transactions != 0 {
		t.Fatal("lookup mismatch reached capture")
	}
	s.controlErr, s.callErr = nil, pgx.ErrNoRows
	policyAnswer(t, r, now, n, "DENIED") // Valid halt, no ACK yet.
	s.callErr = errStep
	policyFailure(t, r, now, n, errStep)
	s.callErr, s.commitErr = nil, postgres.ErrCommitUnknown
	policyFailure(t, r, now, n, postgres.ErrCommitUnknown)
	if r.peer.policy.latest != (policyWitness{}) {
		t.Fatal("failed capture became signable")
	}
	s.commitErr = nil
	captureReply(t, r, s, now, firstRequest)
	if s.calls != 4 || s.transactions != 4 || r.peer.policy.latest.stock != 7 {
		t.Fatal("wrong transaction count")
	}
	s.control.ID, s.control.Revision = "policy-stop-final", 4
	s.cut = sampleCut(now, 4, 8)
	policyAnswer(t, r, now, n, "DENIED")
	captureReply(t, r, s, now, finalRequest)
	if r.peer.policy.latest.command != "policy-stop-final" {
		t.Fatal("second ACK not bound to second halt")
	}
}

func TestPolicyMaterialCutBinding(t *testing.T) {
	r, s, now := policyFixture(t)
	n := policyEnvelope(now, "RESUME_CUT", firstRequest)
	cut := s.cut
	for _, tc := range []struct{ from, to string }{
		{`"issuer"`, `"other"`},
		{`"halt": 2`, `"halt": 4`},
		{`"policy": 2`, `"policy": 1`},
		{`"simulation-1"`, `"other"`},
		{`"simulation-1"`, `"simulation-1", "extra"`},
		{`"captured_us":`, `"missing":`},
		{`"inventory":`, `"missing":`},
		{`"revision": 7`, `"revision": 8`},
		{`{"revision": 7}, {"revision": 7}`, `{"revision": 0}, {"revision": 0}`},
		{"1.000000000000000001", `"` + strings.Repeat("x", 23000) + `"`},
		{"{", "!"},
	} {
		s.cut.Facts = []byte(strings.Replace(string(cut.Facts), tc.from, tc.to, 1))
		if bytes.Equal(s.cut.Facts, cut.Facts) {
			t.Fatal("missing fixture key")
		}
		s.cut.Fingerprint = fmt.Sprintf("%x", sha256.Sum256(s.cut.Facts))
		policyAnswer(t, r, now, n, "DENIED")
	}
	s.cut = cut
	s.cut.Fingerprint = strings.Repeat("a", 64)
	policyAnswer(t, r, now, n, "DENIED")
	s.cut = cut
	s.control.ChangedAt = now
	policyAnswer(t, r, now, n, "DENIED")
	if r.peer.policy.latest != (policyWitness{}) {
		t.Fatal("invalid cut was stored")
	}
}

func signedProof(reply cutReply, now time.Time, alias string) proofNote {
	return proofNote{Revision: reply.Revision, CommandID: reply.CommandID, Nodes: []string{"simulation-1"},
		WriterHash: reply.WriterHash, Fingerprint: reply.Fingerprint, CapturedUS: reply.CapturedUS,
		VerifiedUS: now.Add(-time.Microsecond).UnixMicro(), UntilUS: reply.CapturedUS + 15_000_000, Proof: alias}
}
func proofEnvelope(t *testing.T, now time.Time, v proofNote) materialNote {
	t.Helper()
	return policyEnvelope(now, "RESUME_PROOF", textJSON(t, v))
}

func TestPolicyMaterialProofBinding(t *testing.T) {
	r, s, now := policyFixture(t)
	reply := captureReply(t, r, s, now, firstRequest)
	witness := r.peer.policy.latest
	v := signedProof(reply, now, "stock-old")
	good := proofEnvelope(t, now, v)
	policyAnswer(t, r, now, policyEnvelope(now, "RESUME_PROOF", good.Document+" "), "DENIED")
	for _, edit := range []func(*proofNote){
		func(p *proofNote) { p.Revision = 4 },
		func(p *proofNote) { p.CommandID = "policy-stop-final" },
		func(p *proofNote) { p.Nodes = nil },
		func(p *proofNote) { p.Nodes = []string{"other"} },
		func(p *proofNote) { p.Nodes = []string{"simulation-1", "simulation-1"} },
		func(p *proofNote) { p.WriterHash = strings.Repeat("a", 64) },
		func(p *proofNote) { p.Fingerprint = strings.Repeat("b", 64) },
		func(p *proofNote) { p.CapturedUS--; p.UntilUS-- },
		func(p *proofNote) { p.VerifiedUS = p.CapturedUS - 1 },
		func(p *proofNote) { p.VerifiedUS = now.UnixMicro() + 1 },
		func(p *proofNote) { p.UntilUS++ },
		func(p *proofNote) { p.UntilUS-- },
		func(p *proofNote) { p.Proof = "stock-new" },
	} {
		bad := v
		edit(&bad)
		policyAnswer(t, r, now, proofEnvelope(t, now, bad), "DENIED")
	}
	backdated := good
	backdated.IssuedMS -= 2
	policyAnswer(t, r, now, backdated, "DENIED")
	policyAnswer(t, r, time.UnixMicro(v.UntilUS), good, "DENIED")
	until := r.approval.UntilUS
	r.approval.UntilUS = v.UntilUS - 1
	policyAnswer(t, r, now, good, "DENIED")
	r.approval.UntilUS = until
	if len(s.proofs) != 0 || s.transactions != 1 || witness != r.peer.policy.latest {
		t.Fatal("unbound proof reached storage or consumed a legitimate cut")
	}
	s.callErr = postgres.ErrConflict
	policyAnswer(t, r, now, good, "DENIED") // Storage detected a concurrent change.
	s.callErr = errStep
	policyFailure(t, r, now, good, errStep)
	s.callErr = nil
	s.result.Replay = true
	policyFailure(t, r, now, good, errIsolation)
	s.result = postgres.Result{ID: 3}
	policyFailure(t, r, now, good, errIsolation)
	s.result, s.commitErr = postgres.Result{ID: 2}, postgres.ErrCommitUnknown
	policyFailure(t, r, now, good, postgres.ErrCommitUnknown)
	if witness != r.peer.policy.latest || r.peer.policy.oldStock != 0 {
		t.Fatal("failed commit advanced the rehearsal")
	}
}

func TestPolicyMaterialLifecycle(t *testing.T) {
	r, s, now := policyFixture(t)
	first := captureReply(t, r, s, now, firstRequest)
	old := signedProof(first, now, "stock-old")
	oldEnvelope := proofEnvelope(t, now, old)
	policyAnswer(t, r, now, oldEnvelope, "RECORDED")
	want := board.ResumeProof{Entity: "issuer", Verifier: "local-review", Proof: "stock-old", Writer: "private-writer-generation",
		Revision: 2, Nodes: []string{"simulation-1"}, Fingerprint: s.cut.Fingerprint, CapturedUS: s.cut.CapturedUS, VerifiedUS: old.VerifiedUS, UntilUS: old.UntilUS}
	if !reflect.DeepEqual(s.proofs, []board.ResumeProof{want}) || !want.ValidReference() {
		t.Fatal("incorrect approval authority, cut or period")
	}
	policyAnswer(t, r, now, oldEnvelope, "DENIED")
	// Different capture time, same inventory revision: never a new witness.
	now = now.Add(time.Second)
	s.cut = sampleCut(now, 2, 7)
	same := captureReply(t, r, s, now, firstRequest)
	stale := signedProof(same, now, "stock-new")
	policyAnswer(t, r, now, proofEnvelope(t, now, stale), "DENIED")
	now = now.Add(5 * time.Second)
	s.cut = sampleCut(now, 2, 8)
	fresh := captureReply(t, r, s, now, firstRequest)
	policyAnswer(t, r, now, proofEnvelope(t, now, stale), "DENIED")
	next := signedProof(fresh, now, "stock-new")
	if old.UntilUS <= now.UnixMicro() {
		t.Fatal("test masked stale inventory by expiry")
	}
	policyAnswer(t, r, now, proofEnvelope(t, now, next), "RECORDED")
	if len(s.proofs) != 2 || s.proofs[1].Proof != "stock-new" || s.proofs[1].Fingerprint != fresh.Fingerprint || !r.peer.policy.finished.Load() {
		t.Fatal("new cut not imported")
	}
	// A third valid historical cut may be read but not signed for this role.
	now = now.Add(5 * time.Second)
	s.cut = sampleCut(now, 2, 9)
	third := captureReply(t, r, s, now, firstRequest)
	policyAnswer(t, r, now, proofEnvelope(t, now, signedProof(third, now, "stock-new")), "DENIED")
	if len(s.proofs) != 2 {
		t.Fatal("approval replayed")
	}
}

func TestPolicyMaterialNoFinalResume(t *testing.T) {
	r, s, now := policyFixture(t)
	s.control.ID, s.control.Revision = "policy-stop-final", 4
	s.cut = sampleCut(now, 4, 8)
	last := captureReply(t, r, s, now, finalRequest)
	unsigned := signedProof(last, now, "stock-old")
	policyAnswer(t, r, now, proofEnvelope(t, now, unsigned), "DENIED")
	unsigned.Revision = 2
	policyAnswer(t, r, now, proofEnvelope(t, now, unsigned), "DENIED")
	if len(s.proofs) != 0 {
		t.Fatal("last STOP must remain read-only")
	}
}
