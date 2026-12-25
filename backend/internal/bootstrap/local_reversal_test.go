//go:build simulation

package bootstrap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/books"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

func TestReversalRoles(t *testing.T) {
	key, ordinary, _ := exampleNote(t)
	run := fmt.Sprintf("%x", sha256.Sum256(append([]byte("lpmm/local/reversal/v1\n"), key...)))
	for _, domain := range []string{run, ordinary.Run, venueCommitment(key), reconCommitment(key), policyCommitment(key)} {
		r := demoSites(t, &seedTrace{t: t})
		r.peer = &materialPeer{Conn: &scriptedMaterial{in: bytes.NewReader(key)}, run: domain}
		defer r.peer.release()
		users := profiles()
		checkLocal(t, r.materialSetup(t.Context(), users))
		if domain != run {
			if r.peer.reversal != nil || slices.Contains(users[4].Grants, "CASH_REVERSE") {
				t.Fatal("cross-domain correction grant")
			}
			venueAnswer(t, r, "REVERSAL_TARGET", sampleTarget, "DENIED")
			continue
		}
		want := profiles()
		want[4].TradingLead = false
		want[4].Grants = []string{"OPS_CONTEXT", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", "CASH_READ", "CASH_REGISTER",
			"CASH_REVERSE", "REGISTRY_READ", "JOURNAL_READ", "AUDIT_READ", "RISK_READ", "SETTLEMENT_READ"}
		if !reflect.DeepEqual(want, users) || !users[4].Valid() || r.peer.reversal == nil || r.peer.policy != nil || r.peer.venue != nil {
			t.Fatal("reversal domain or operator authority")
		}
		trace := &seedTrace{t: t}
		checkLocal(t, r.seed(t.Context(), trace))
		if r.client.Settlement != "posted-client" || r.client.Unallocated != "pending-client" || len(r.directory) != len(localDirectory("fixture"))+1 {
			t.Fatal("wrong posting keys or unexpected master data")
		}
		entry, ok := r.directory[len(localDirectory("fixture"))].Payload().(registry.DictionaryChange)
		if !ok || entry.Kind != "CHANNEL" || entry.Code != "ETHEREUM" || entry.ChannelType != "CHAIN" {
			t.Fatal("expected only the inbound channel")
		}
	}
	for _, users := range [][]id.Profile{profiles()[:4], append(profiles(), profiles()[4]),
		{{Role: id.Operator, Organization: "other", Principal: "finance"}}, {{Role: id.Operator, Organization: "issuer", Principal: "other"}}} {
		if !errors.Is(localExample(t).reversalSetup(users), errIsolation) {
			t.Fatal("unexpected operator or ambiguous role accepted")
		}
	}
}

const sampleTarget = `{"ClientOrderID":"demo-only","Proof":"payment"}`

// Independently encode the three documents; these tests also cover key order
// and the exact compact encoding of the private response.
func (p *reversalProbe) payment() string {
	return fmt.Sprintf(`{"ClientOrderID":"demo-only","Party":"client","External":"alpha-demo","Version":"1","Network":"ETHEREUM","Currency":"USDT","Amount":"3503.5","Source":"user-credit","Proof":"payment","Reference":"%s","AtMS":%d}`, strings.Repeat("a", 64), p.paid.UnixMilli())
}
func (p *reversalProbe) target() string {
	return fmt.Sprintf(`{"OperationID":"register-49","JournalID":"J-CASH-27","Version":"1","PostedMS":%d}`, p.posted.UnixMilli())
}
func (p *reversalProbe) correction() string {
	return fmt.Sprintf(`{"Target":%s,"Payment":%s,"Correction":"payment-correction","Operator":"finance"}`, p.target(), p.payment())
}

type reversalProbe struct {
	*seedTrace
	r                               *localSites
	now, paid, posted               time.Time
	orderReceipt                    orders.Receipt
	page                            ops.CashPage
	book                            books.Journal
	transactions, commits           int
	active                          bool
	trace                           string
	fail                            string
	failure                         error
	paymentResult, correctionResult postgres.Result
	approvalInTx                    string
	shapeInvalid                    bool
}

func reversalFixture(t *testing.T) *reversalProbe {
	t.Helper()
	at := time.Date(2026, 12, 12, 16, 0, 7, 456000000, time.UTC)
	p := &reversalProbe{seedTrace: &seedTrace{t: t}, now: at, paid: at.Add(-3 * time.Second), posted: at.Add(-time.Second),
		paymentResult: postgres.Result{ID: at.Add(-3 * time.Second).UnixMicro()}, correctionResult: postgres.Result{ID: 27}, approvalInTx: "payment-correction", failure: errStep}
	x := statementScenario(at.Add(-6 * time.Second))
	x.peer = &materialPeer{run: strings.Repeat("d", 64), reversal: &reversalPeer{}}
	p.r = &localSites{localScenario: x, source: p}
	p.orderReceipt = orders.Receipt{ClientOrderID: "demo-only", OrderID: "O11", FillID: "F11", Pair: "BTC/USDT", Side: "BUY",
		Quantity: "0.05", Amount: "3503.5", Price: "70070", FilledAt: p.paid.Add(-time.Microsecond)}
	physical := fmt.Sprintf("ETHEREUM|%x", sha256.Sum256([]byte(strings.Repeat("a", 64))))
	e := ops.Evidence{ID: "payment", Entity: "issuer", Account: "inventory", Party: "client", Statement: fmt.Sprintf("mv-%x", sha256.Sum256([]byte(physical))),
		Line: "in", Proof: "payment", Asset: "USDT", Scale: 6, Amount: "3503.5", Direction: "IN", Purpose: "RECEIPT", At: p.paid.Format(mv.Stamp), Related: "J-CASH-27"}
	j := ops.Journal{ID: "J-CASH-27", Source: "payment", OperationID: "register-49", Actor: "finance", Reason: "测试已核实收款", At: p.posted.Format(mv.Stamp),
		Proof: "payment", Version: "1", Amount: "3503.5", Asset: "USDT", Debit: "inventory", Credit: "unallocated-1"}
	p.page = ops.CashPage{Sources: []ops.Evidence{e}, Journal: []ops.Journal{j}}
	p.book = books.Journal{ID: "J-CASH-27", Kind: "RECEIPT", Status: "POSTED", Source: "MOVEMENT", Version: "1", BlockedReason: "FORBIDDEN",
		At:    p.posted.Add(-time.Millisecond).Format(mv.Stamp),
		Links: []books.Link{{Type: "EVIDENCE", Reference: "V-5", Party: "client"}, {Type: "OPERATION", Reference: "register-49", Party: "client"}},
		Entries: []books.Entry{{LedgerKey: "inventory", Currency: "USDT", Side: "D", Amount: "3503.5", Category: "VENUE"},
			{LedgerKey: "unallocated-1", Currency: "USDT", Side: "C", Amount: "-3503.5", Category: "CLIENT"}}}
	return p
}

func (p *reversalProbe) change(ctx context.Context, fn func(context.Context, localFacts) error) error {
	if p.active {
		p.t.Fatal("nested transaction")
	}
	p.transactions++
	p.active, p.trace = true, ""
	err := fn(ctx, p)
	p.active = false
	if err != nil {
		if p.fail == "rollback" {
			return errors.Join(err, errStep)
		}
		return err
	}
	if p.fail == "commit" {
		return postgres.ErrCommitUnknown
	}
	p.commits++
	return nil
}
func (p *reversalProbe) stepTx(step string) error {
	if !p.active {
		p.t.Fatal("detached operation")
	}
	p.trace += step
	if p.fail == step {
		return p.failure
	}
	return nil
}
func (p *reversalProbe) LookupOrder(_ context.Context, s orders.Scope, key string) (orders.Receipt, error) {
	want := orders.Scope{Entity: "issuer", Institution: "client", Subject: "client", Actor: "local-payment", Channel: orders.Customer, AuthorizationRevision: 1, CanRead: true}
	if !reflect.DeepEqual(s, want) || key != "demo-only" || p.trace != "" {
		p.t.Fatal("unexpected trade binding")
	}
	return p.orderReceipt, p.stepTx("lookup")
}
func (p *reversalProbe) VerifyMovement(_ context.Context, v mv.Verification) (postgres.Result, error) {
	l := mv.Leg{LegID: "in", ExternalID: "alpha-demo", ExternalVersion: "1", LedgerKey: "inventory", Channel: "ETHEREUM", Network: "ETHEREUM",
		Currency: "USDT", Amount: "3503.5", Reference: strings.Repeat("a", 64), Proof: "payment", Source: "user-credit"}
	want := mv.Verification{Entity: "issuer", Verifier: "local-payment", Kind: "RECEIPT", Party: "client", Legs: []mv.Evidence{{Leg: l, Counter: "unallocated-1", OccurredAt: p.paid.Format(mv.Stamp)}}}
	if !reflect.DeepEqual(v, want) || p.trace != "lookup" {
		p.t.Fatal("wrong payment or transaction boundary")
	}
	return p.paymentResult, p.stepTx("verify")
}
func (p *reversalProbe) VerifyMovementCorrection(_ context.Context, entity, verifier, journal, proof string) (postgres.Result, error) {
	if p.trace != "" || entity != "issuer" || verifier != "local-correction" || journal != "J-CASH-27" || proof != "payment-correction" {
		p.t.Fatal("unbound correction or wrong verifier")
	}
	return p.correctionResult, p.stepTx("lock")
}
func (p *reversalProbe) reader(s ops.Operator) {
	want := ops.Operator{Entity: "issuer", Actor: "local-correction", Role: "ops-reader", Revision: 1, AllParties: true, AllAccounts: true, Grants: []string{"CASH_READ", "JOURNAL_READ"}}
	if !reflect.DeepEqual(s, want) || !s.Valid() {
		p.t.Fatal("unexpected reader grants")
	}
}
func (p *reversalProbe) ReadOperations(_ context.Context, s ops.Operator, q ops.Query) (any, error) {
	p.reader(s)
	if q != (ops.Query{Resource: "cash-events", ID: "client", Limit: 2}) || p.trace != "" && p.trace != "lock" {
		p.t.Fatal("unscoped or unordered read")
	}
	if p.shapeInvalid {
		return nil, nil
	}
	page := p.page
	if p.trace == "lock" && len(page.Sources) > 0 {
		page.Sources = slices.Clone(page.Sources)
		page.Sources[0].Correction = p.approvalInTx
	}
	return page, p.stepTx("cash")
}
func (p *reversalProbe) ReadJournal(_ context.Context, s ops.Operator, journal string) (books.Journal, error) {
	p.reader(s)
	if journal != "J-CASH-27" || p.trace != "cash" && p.trace != "lockcash" {
		p.t.Fatal("wrong journal or transaction boundary")
	}
	return p.book, p.stepTx("book")
}
func (p *reversalProbe) note(purpose, doc string) materialNote {
	return materialNote{Run: p.r.peer.run, Sequence: 1, Entity: "issuer", Purpose: purpose, Document: doc, IssuedMS: p.now.UnixMilli()}
}
func (p *reversalProbe) expect(purpose, doc, want string) {
	p.t.Helper()
	got, err := p.r.acceptReversal(p.t.Context(), p.note(purpose, doc), p.now)
	if err != nil || got != want {
		p.t.Fatal("unexpected reversal protocol result", purpose, want == "DENIED")
	}
}
func (p *reversalProbe) record() {
	p.t.Helper()
	p.expect("PAYMENT_RECEIPT", p.payment(), "RECORDED")
	p.paymentResult.Replay = true
}
func (p *reversalProbe) bind() {
	p.t.Helper()
	p.record()
	p.expect("REVERSAL_TARGET", sampleTarget, "BOUND "+p.target())
}
func TestReversalSequence(t *testing.T) {
	p := reversalFixture(t)
	p.expect("REVERSAL_TARGET", sampleTarget, "DENIED")
	p.expect("REVERSAL_PROOF", p.correction(), "DENIED")
	p.fail, p.failure = "lookup", orders.ErrMissing
	p.expect("PAYMENT_RECEIPT", p.payment(), "DENIED")
	if p.commits != 0 || p.trace != "lookup" {
		t.Fatal("supplied proof before the trade")
	}
	p.fail = ""
	p.record()
	p.expect("PAYMENT_RECEIPT", p.payment(), "REPLAY")
	p.expect("REVERSAL_PROOF", p.correction(), "DENIED")
	stored := p.page
	p.page = ops.CashPage{}
	p.expect("REVERSAL_TARGET", sampleTarget, "DENIED")
	p.page = stored
	p.expect("REVERSAL_TARGET", sampleTarget, "BOUND "+p.target())
	p.expect("REVERSAL_TARGET", sampleTarget, "BOUND "+p.target())
	if p.trace != "cashbook" || p.commits != 4 {
		t.Fatal("target never verified")
	}
	p.expect("PAYMENT_RECEIPT", p.payment(), "DENIED")
	p.expect("REVERSAL_PROOF", p.correction(), "AUTHORIZED")
	if p.trace != "lockcashbook" || p.commits != 5 {
		t.Fatal("proof accepted without verifying locked source and entries")
	}
	p.correctionResult.Replay = true
	p.expect("REVERSAL_PROOF", p.correction(), "REPLAY")
	p.expect("REVERSAL_TARGET", sampleTarget, "DENIED")
	p.page.Journal = append(p.page.Journal, ops.Journal{Reverses: "J-CASH-27"})
	p.expect("REVERSAL_PROOF", p.correction(), "DENIED")
	if p.trace != "lockcash" || p.commits != 6 {
		t.Fatal("approved an already reversed registration")
	}
}

func TestReversalPrivateFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := reversalFixture(t)
		time.Sleep(time.Until(p.now))
		key, ordinary, _ := exampleNote(t)
		run := reversalCommitment(key)
		frame := func(domain string, seq int64, purpose, doc string) string {
			n := p.note(purpose, doc)
			n.Run, n.Sequence = domain, seq
			return sealFrame(key, textJSON(t, n)) + "\n"
		}
		record := frame(run, 1, "PAYMENT_RECEIPT", p.payment())
		frames := frame(ordinary.Run, 1, "PAYMENT_RECEIPT", p.payment()) + record + record +
			frame(run, 2, "SETTLEMENT_PAIR", ordinary.Document) + frame(run, 3, "REVERSAL_TARGET", sampleTarget) + frame(run, 4, "REVERSAL_PROOF", p.correction())
		conn := &scriptedMaterial{in: bytes.NewReader([]byte(frames))}
		peer := p.r.peer
		peer.Conn, peer.run, peer.key = conn, run, key
		defer peer.release()
		err := peer.serve(t.Context(), p.r.acceptMaterial, time.Now)
		if !errors.Is(err, errIsolation) || conn.out.String() != "DENIED\nRECORDED\nDENIED\nDENIED\nBOUND "+p.target()+"\nAUTHORIZED\n" || p.transactions != 3 {
			t.Fatal("channel accepted a wrong domain or purpose, or lost the post-commit response")
		}
	})
}
