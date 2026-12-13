//go:build integration

package integration

import (
	"context"
	"crypto/rand"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	mv "github.com/ckanner/lp-mm/backend/internal/app/movements"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
)

// OB04. Race the independent importers before the operator has a proof
// to spend. contend verifies the waiting backend with pg_blocking_pids.
func TestOpsAcceptanceConcurrentChainImport(t *testing.T) {
	d := payments(t)
	run := paymentConsole(t, d)
	leg := obBitcoin(t, d)
	v := mv.Verification{Entity: "issuer", Kind: "CAPITAL_IN", Verifier: "auditor",
		Legs: []mv.Evidence{{Leg: leg, Counter: "equity", OccurredAt: d.paymentAt(t)}}}
	alias := func(v mv.Verification, proof string) mv.Verification {
		v.Legs = slices.Clone(v.Legs)
		v.Legs[0].Leg.Proof = proof
		v.Legs[0].Leg.Reference = "0X" + strings.ToUpper(leg.Reference)
		return v
	}
	ctx := t.Context()
	alternate := alias(v, "competing-proof")
	id, other := d.contend(t, paymentTrust(v), paymentTrust(alternate), false)
	other.check(t, postgres.ErrConflict, false)
	replay := func() {
		t.Helper()
		if got := apply(ctx, d.b, paymentTrust(v)).check(t, nil, true); got != id {
			t.Fatal("original verification changed")
		}
	}
	replay()
	expect(t, d.b, `(SELECT count(*)=1 FROM ops_movement_proofs)
      AND (SELECT count(*)=1 FROM ops_pending_payments)
      AND NOT EXISTS(SELECT FROM journals) AND NOT EXISTS(SELECT FROM ops_commands)`)

	post := func(c mv.Command) (mv.Command, ops.Receipt) {
		t.Helper()
		draft := run.write(t, c).(mv.Preview)
		if !draft.CanSubmit || draft.Snapshot == "" || len(draft.Warnings) != 0 {
			t.Fatal("verification did not produce a valid draft")
		}
		c.Snapshot = draft.Snapshot
		return c, run.write(t, c).(ops.Receipt)
	}
	c, posted := post(mv.Command{OperationID: "original", Kind: v.Kind, Legs: []mv.Leg{leg}, Reason: "confirmed on chain"})
	undo := ops.Reversal{OperationID: "undo-original", JournalID: posted.Current.(mv.Current).JournalID, ExpectedVersion: "1", Proof: "approved-correction", Reason: "incorrect quantity"}
	apply(ctx, d.a, paymentApproval(undo.JournalID, undo.Proof)).check(t, nil, false)
	reversed := run.write(t, undo).(ops.Receipt)
	if reversed.Current.(mv.Current).Reverses != undo.JournalID {
		t.Fatal("correction did not reference the original")
	}
	replay()
	samePayment(t, posted, run.write(t, c).(ops.Receipt))
	c.OperationID = "new-number"
	obCashDenied(t, run, c, "DUPLICATE_CASH_EVENT")
	apply(ctx, d.a, paymentTrust(alternate)).check(t, postgres.ErrConflict, false)
	expect(t, d.b, `(SELECT count(*)=1 FROM ops_movement_proofs)
      AND NOT EXISTS(SELECT FROM ops_pending_payments)
      AND (SELECT count(*)=2 FROM journals) AND (SELECT count(*)=4 FROM entries)
      AND (SELECT count(*)=2 FROM ops_commands) AND (SELECT count(*)=2 FROM ops_receipts)
      AND NOT EXISTS(SELECT FROM ledger_accounts WHERE balance<>0)`)

	// A fresh verification explicitly linked to the reversed journal is the
	// correction path. Two successors of the same physical leg cannot branch.
	next := alias(v, "verified-successor")
	next.Replaces = undo.JournalID
	next.Legs[0].Leg.Amount = "0.02"
	_, other = d.contend(t, paymentTrust(next), paymentTrust(alias(next, "another-successor")), false)
	other.check(t, postgres.ErrConflict, false)
	_, fixed := post(mv.Command{OperationID: "repost", Kind: v.Kind, Legs: []mv.Leg{next.Legs[0].Leg}, Reason: "quantity rechecked"})
	if fixed.Current.(mv.Current).JournalID == undo.JournalID {
		t.Fatal("replacement overwrote original")
	}
	expect(t, d.b, `(SELECT count(*)=2 AND count(DISTINCT original_key)=1 AND count(DISTINCT physical_key)=2 FROM ops_movement_proofs)
      AND (SELECT count(*)=1 FROM ops_movement_proofs WHERE proof=$1 AND 'J-CASH-'||prior_journal=$2)
      AND (SELECT count(*)=1 FROM ops_payment_aliases) AND NOT EXISTS(SELECT FROM ops_pending_payments)
      AND (SELECT count(*)=2 FROM ops_movement_legs) AND (SELECT count(*)=1 FROM ops_movement_reversals)
      AND (SELECT count(*)=3 FROM ops_commands) AND (SELECT count(*)=3 FROM ops_receipts)
      AND (SELECT count(*)=3 FROM journals) AND (SELECT count(*)=6 FROM entries)
      AND (SELECT balance=0.02 FROM ledger_accounts WHERE account_key=$3 AND currency='BTC')`, next.Legs[0].Leg.Proof, undo.JournalID, leg.LedgerKey)
}

// OB05. Hold the first command just before it links its reversal. The second
// session must wait on the original movement, before any duplicate posting.
func TestOpsAcceptanceConcurrentTransferReversal(t *testing.T) {
	d := payments(t)
	first := paymentConsole(t, d)
	p := consoleAdmin()
	p.Principal, p.TradingLead = "second-operator", false
	p.Grants = []string{"OPS_CONTEXT", "OPS_ALL_ACCOUNTS", "OPS_ALL_PARTIES", "CASH_READ", "CASH_REVERSE", "JOURNAL_READ", "REGISTRY_READ"}
	actor := consoleSubject(t, d.database, p, true)
	ticket := actor.login(t)
	store := postgres.NewProtected(d.b, d.key)
	second := financeConsole(func(input ops.Request) (any, error) {
		req := actor.request
		req.RequestID = rand.Text()
		return store.RunOperations(t.Context(), req, actor.Rules, ticket, input)
	})
	c, v, _, dest, _ := obWire(t, d, first, "transfer", "TRANSFER")
	c, posted := obPost(t, d, first, c, v)
	undo := ops.Reversal{OperationID: "undo-one", JournalID: posted.Current.(mv.Current).JournalID, ExpectedVersion: "1", Proof: "verified-undo", Reason: "wrong transfer"}
	apply(t.Context(), d.a, paymentApproval(undo.JournalID, undo.Proof)).check(t, nil, false)
	retry := undo
	retry.OperationID = "undo-two"
	var outcomes [2]struct {
		data any
		err  error
	}
	func() {
		ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
		defer cancel()
		guard := connect(t, d.cfg)
		tx, err := guard.Begin(ctx)
		requireOK(t, err)
		var jobs sync.WaitGroup
		defer jobs.Wait()
		defer func() { requireOK(t, tx.Rollback(t.Context())) }()
		_, err = tx.Exec(ctx, "LOCK TABLE ops_movement_reversals IN SHARE MODE")
		requireOK(t, err)
		blocker := int32(guard.PgConn().PID())
		pids := [2]int32{int32(d.a.PgConn().PID()), int32(d.b.PgConn().PID())}
		for i, client := range []financeConsole{first, second} {
			finished := make(chan struct{})
			command := [2]ops.Reversal{undo, retry}[i]
			jobs.Go(func() {
				defer close(finished)
				outcomes[i].data, outcomes[i].err = client(ops.Request{Command: command})
			})
			for {
				select {
				case <-finished:
					t.Fatalf("reversal %d returned without waiting: %v", i+1, outcomes[i].err)
				default:
				}
				var waiting bool
				requireOK(t, tx.QueryRow(ctx, "SELECT $1::int=ANY(pg_blocking_pids($2::int))", blocker, pids[i]).Scan(&waiting))
				if waiting {
					break
				}
			}
			var onOriginal bool
			requireOK(t, tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_locks WHERE pid=$1 AND relation='ops_movements'::regclass
              AND mode='RowShareLock' AND granted)`, pids[i]).Scan(&onOriginal))
			if !onOriginal {
				t.Fatal("reversal waited on an unrelated statement")
			}
			blocker = pids[i]
		}
	}()
	requireOK(t, outcomes[0].err)
	opsWant(t, outcomes[1].err, "ALREADY_REVERSED")
	if outcomes[1].data != nil {
		t.Fatal("second actor received a result")
	}
	won := outcomes[0].data.(ops.Receipt)
	current := won.Current.(mv.Current)
	if won.Status != "APPLIED" || won.Audit == nil || won.Audit.Actor != "finance" || current.Status != "REVERSED" || current.Reverses != undo.JournalID {
		t.Fatal("wrong reversal receipt")
	}
	samePayment(t, won, first.write(t, undo).(ops.Receipt))
	samePayment(t, posted, first.get(t, ops.Query{Resource: "operations", ID: c.OperationID}).(ops.Receipt))
	obCashDenied(t, second, retry, "ALREADY_REVERSED")
	expect(t, d.a, `(SELECT count(*)=1 FROM ops_movement_reversals)
      AND (SELECT count(*)=1 FROM ops_commands WHERE action='CASH_REVERSE')
      AND NOT EXISTS(SELECT FROM ops_commands WHERE operation_id=$1)
      AND (SELECT count(*)=1 FROM ops_commands c JOIN ops_receipts r ON c.entity_id=r.entity_id AND c.id=r.command_id
           WHERE c.operation_id=$2 AND c.actor='finance' AND r.receipt#>>'{current,journalId}'=$3)
      AND (SELECT count(*)=3 FROM journals) AND (SELECT count(*)=10 FROM entries)
      AND (SELECT count(*)=4 FROM ops_movement_reversals r
         JOIN journals j ON j.entity_id=r.entity_id AND j.id=r.journal_id AND j.reverses_journal_id=r.original_id
         JOIN entries a ON a.entity_id=r.entity_id AND a.journal_id=r.original_id
         JOIN entries b ON b.entity_id=r.entity_id AND b.journal_id=r.journal_id AND b.line_no=a.line_no
              AND (b.account_key,b.currency,b.amount)=(a.account_key,a.currency,a.amount) AND b.side<>a.side
         WHERE r.operation_id=$2 AND 'J-CASH-'||r.journal_id=$3 AND 'J-CASH-'||r.original_id=$4)
      AND (SELECT balance=21 FROM ledger_accounts WHERE account_key=$5 AND currency='USD')
      AND (SELECT balance=0 FROM ledger_accounts WHERE account_key=$6 AND currency='USD')
      AND (SELECT balance=0 FROM ledger_accounts WHERE account_key='expense' AND currency='USD')`,
		retry.OperationID, undo.OperationID, current.JournalID, undo.JournalID, d.bank, dest)
}
