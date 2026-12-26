//go:build integration

package integration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func (d *boardBench) captureResume(t *testing.T) (board.ResumeCut, error) {
	t.Helper()
	var c board.ResumeCut
	e := postgres.New(d.a).WithinFacts(t.Context(), func(f *postgres.Facts) error {
		var err error
		c, err = f.CaptureBoardResume(t.Context(), d.op.Entity, 2)
		return err
	})
	return c, e
}
func (d *boardBench) resumeProof(t *testing.T, ref string) board.ResumeProof {
	t.Helper()
	c, e := d.captureResume(t)
	requireOK(t, e)
	h := sha256.Sum256(c.Facts)
	if c.Fingerprint != hex.EncodeToString(h[:]) || c.CapturedUS <= 0 || strings.Contains(string(c.Facts), "protected_number") {
		t.Fatal("bad verification cut")
	}
	return board.ResumeProof{Entity: d.op.Entity, Verifier: "reviewer", Proof: ref, Writer: "session-2", Nodes: []string{"spot-1"}, Revision: 2, Fingerprint: c.Fingerprint, CapturedUS: c.CapturedUS, VerifiedUS: orderClock(t, d.database).UnixMicro(), UntilUS: c.CapturedUS + time.Minute.Microseconds()}
}
func (d *boardBench) importResume(t *testing.T, proof board.ResumeProof) error {
	t.Helper()
	return postgres.New(d.a).WithinFacts(t.Context(), func(f *postgres.Facts) error { _, e := f.ApproveBoardResume(t.Context(), proof); return e })
}
func (d *boardBench) stopAndAck(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	_, e := d.call(t, board.Halt{OperationID: "stop", Reason: "测试中止"})
	requireOK(t, e)
	store := postgres.New(d.a)
	state, e := store.ExecutionState(ctx, d.op.Entity)
	requireOK(t, e)
	requireOK(t, store.AckHalt(ctx, state, "spot-1", "session-1"))
}
func resumeCmd(p board.ResumeProof) board.Resume {
	return board.Resume{OperationID: "resume-" + p.Proof, ExpectedVersion: "2", Proof: p.Proof, Reason: "核对完毕"}
}
func (d *boardBench) resumeAction(t *testing.T, v board.ResumeProof) operation {
	t.Helper()
	p, e := board.Prepare(d.op.Entity, resumeCmd(v))
	requireOK(t, e)
	return func(ctx context.Context, f *postgres.Facts) (postgres.Result, error) {
		_, e := f.ApplyPolicyBoard(ctx, d.op, p)
		return postgres.Result{ID: 1}, e
	}
}

func TestBoardResumeEvidence(t *testing.T) {
	d := boardSetup(t)
	requireOK(t, d.importPolicy(t, d.approval))
	d.stopAndAck(t)
	proof := d.resumeProof(t, "match")
	tooEarly := proof
	tooEarly.VerifiedUS = proof.CapturedUS - 1
	if e := d.importResume(t, tooEarly); !errors.Is(e, postgres.ErrInvalid) {
		t.Fatal("verification before capture", e)
	}
	backdated := proof
	backdated.CapturedUS = 1
	requireOK(t, d.a.QueryRow(t.Context(), "SELECT ops_resume_hash(facts,1) FROM ops_resume_state WHERE entity_id='issuer'").Scan(&backdated.Fingerprint))
	if e := d.importResume(t, backdated); !errors.Is(e, postgres.ErrConflict) {
		t.Fatal("capture before ACK", e)
	}
	for _, edit := range []func(*board.ResumeProof){
		func(p *board.ResumeProof) { p.CapturedUS-- },
		func(p *board.ResumeProof) { p.VerifiedUS = p.UntilUS - 1 },
		func(p *board.ResumeProof) { p.Fingerprint = strings.Repeat("1", 64) },
		func(p *board.ResumeProof) { p.UntilUS = p.VerifiedUS + 1 },
	} {
		v := proof
		edit(&v)
		if e := d.importResume(t, v); !errors.Is(e, postgres.ErrConflict) {
			t.Fatal("bad approval", e)
		}
	}
	requireOK(t, d.importResume(t, proof))
	d.edit(t, "SHORT_BAND", "0.1", true)
	if _, e := d.call(t, resumeCmd(proof)); e == nil {
		t.Fatal("superseded policy")
	}
	proof.Proof = "late-import"
	if e := d.importResume(t, proof); !errors.Is(e, postgres.ErrConflict) {
		t.Fatal("stale import", e)
	}
	latest := d.resumeProof(t, "fresh")
	requireOK(t, d.importResume(t, latest))
	if _, e := d.call(t, resumeCmd(latest)); e != nil {
		t.Fatal(e)
	}
}

// While a resume is decided, conversions wait for it with what the market needs. So
// it ends when a stop would, whether it waits for a lock or takes too long itself.
func TestBoardResumeLimits(t *testing.T) {
	d := boardSetup(t)
	requireOK(t, d.importPolicy(t, d.approval))
	d.stopAndAck(t)
	proof := d.resumeProof(t, "limits")
	const limits = "current_setting('lock_timeout')||' '||current_setting('transaction_timeout')"
	var usual string
	requireOK(t, d.a.QueryRow(t.Context(), "SELECT "+limits).Scan(&usual))
	timed := func(name, state string, most time.Duration, run func() error) {
		t.Helper()
		start := time.Now()
		var e *pgconn.PgError
		if err := run(); !errors.As(err, &e) || e.Code != state || time.Since(start) > most {
			t.Fatal(name, time.Since(start), err)
		}
	}
	tx, err := d.b.Begin(t.Context())
	requireOK(t, err)
	_, err = tx.Exec(t.Context(), "SELECT pg_advisory_xact_lock(hashtextextended('lpmm/resume/issuer',0))")
	requireOK(t, err)
	timed("approval behind a lock", "55P03", 3900*time.Millisecond, func() error { return d.importResume(t, proof) })
	requireOK(t, tx.Rollback(t.Context()))
	requireOK(t, d.importResume(t, proof))

	tx, err = d.b.Begin(t.Context())
	requireOK(t, err)
	_, err = tx.Exec(t.Context(), "SELECT FROM execution_locks FOR UPDATE")
	requireOK(t, err)
	timed("resume behind a stop", "55P03", 3900*time.Millisecond, func() error { return apply(t.Context(), d.a, d.resumeAction(t, proof)).err })
	requireOK(t, tx.Rollback(t.Context()))
	expect(t, d.a, "(SELECT halted FROM execution_controls ORDER BY revision DESC LIMIT 1) AND "+limits+"=$1", usual)
	execute(t, d.b, "CREATE FUNCTION slow_resume() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(6); RETURN NEW; END $$;CREATE TRIGGER slow_resume BEFORE INSERT ON execution_controls FOR EACH ROW EXECUTE FUNCTION slow_resume()")
	timed("resume that hangs", "25P04", 5500*time.Millisecond, func() error { return apply(t.Context(), d.a, d.resumeAction(t, proof)).err })
	expect(t, d.b, "(SELECT halted FROM execution_controls ORDER BY revision DESC LIMIT 1)")
}

func TestBoardResumePositionRace(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		d := boardSetup(t)
		requireOK(t, d.importPolicy(t, d.approval))
		d.stopAndAck(t)
		p := d.resumeProof(t, "snapshot")
		requireOK(t, d.importResume(t, p))
		x := riskFill(t, btcRisk, 1001, "0.5", "70000", 0)
		x.At = orderClock(t, d.database)
		_, r := d.contend(t, riskPost(x), d.resumeAction(t, p), rollback)
		if rollback {
			r.check(t, nil, false)
			expect(t, d.a, "(SELECT NOT halted AND revision=3 FROM execution_controls ORDER BY revision DESC LIMIT 1)")
		} else {
			opsWant(t, r.err, "NOT_FOUND")
			expect(t, d.a, "(SELECT halted AND revision=2 FROM execution_controls ORDER BY revision DESC LIMIT 1) AND (SELECT count(*)=1 FROM positions WHERE net=0.5)")
			fresh := d.resumeProof(t, "fresh")
			requireOK(t, d.importResume(t, fresh))
			_, e := d.call(t, resumeCmd(fresh))
			requireOK(t, e)
		}
	}
}
func TestBoardResumePendingAndOwnership(t *testing.T) {
	d := boardSetup(t)
	requireOK(t, d.importPolicy(t, d.approval))
	ctx := t.Context()
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	publishOrderBook(t, d.database, key, 1, 2, "99.99", [2]string{"100.01", "1"})
	hedgePosition(t, d.database, btcRisk, 1, "1")
	request := hedgeContract(t, btcRisk, 1)
	request.Routes[0].Revision = 1
	request.Routes[0].FeeRate = riskUnits(t, "0")
	var plan postgres.HedgeResult
	apply(ctx, d.a, reserveHedge(request, &plan)).check(t, nil, false)
	d.stopAndAck(t)
	p := d.resumeProof(t, "pending")
	requireOK(t, d.importResume(t, p))
	assertPending(t, d.a, btcRisk, "0", "1")
	apply(ctx, d.a, withdrawHedge(request)).check(t, nil, false)
	if _, e := d.call(t, resumeCmd(p)); e == nil {
		t.Fatal("pending changed")
	}
	p = d.resumeProof(t, "account")
	requireOK(t, d.importResume(t, p))
	j := postgres.Journal{Entity: "issuer", Kind: "OPENING", Reference: "balance", Purpose: "fixture", Actor: "operator", Lines: []postgres.Entry{
		{Account: "inventory", Currency: "BTC", Side: "D", Amount: "1"}, {Account: "capital", Currency: "BTC", Side: "C", Amount: "1"}}}
	apply(ctx, d.a, post(j)).check(t, nil, false)
	if _, e := d.call(t, resumeCmd(p)); e == nil {
		t.Fatal("balance changed")
	}
	p = d.resumeProof(t, "blocked")
	requireOK(t, d.importResume(t, p))
	execute(t, d.a, "UPDATE registry_externals SET active=false,revision=2,disabled_at=clock_timestamp() WHERE id='alpha-demo'")
	if _, e := d.call(t, resumeCmd(p)); e == nil {
		t.Fatal("ownership revoked")
	}
	if _, e := d.captureResume(t); e == nil {
		t.Fatal("cannot approve blocked policy")
	}
}

// An ACK learns an external order identity without changing the quantity,
// position, order state or frozen balance. It still changes the cut.
func TestBoardResumeLateAcknowledgement(t *testing.T) {
	d := boardSetup(t)
	requireOK(t, d.importPolicy(t, d.approval))
	ctx := t.Context()
	key := market.Source{Venue: "alpha", Pair: btcRisk.Instrument}
	publishOrderBook(t, d.database, key, 1, 2, "99.99", [2]string{"100.01", "1"})
	hedgePosition(t, d.database, btcRisk, 1, "1")
	r := hedgeContract(t, btcRisk, 1)
	r.Routes[0].Revision = 1
	r.Routes[0].FeeRate = riskUnits(t, "0")
	apply(ctx, d.a, reserveHedge(r, &postgres.HedgeResult{})).check(t, nil, false)
	ack := hedgeReport(t, d.database, r)
	ack.Evidence.State, ack.Evidence.Filled, ack.Fills = venue.Accepted, riskUnits(t, "0"), nil
	d.stopAndAck(t)
	p := d.resumeProof(t, "unknown")
	requireOK(t, d.importResume(t, p))
	reported(t, d.b, ack, hedge.Acknowledged)
	if _, e := d.call(t, resumeCmd(p)); e == nil {
		t.Fatal("late ACK")
	}
	assertPending(t, d.a, btcRisk, "0", "1")
	fresh := d.resumeProof(t, "accepted")
	requireOK(t, d.importResume(t, fresh))
	reported(t, d.b, ack, hedge.Duplicate)
	_, e := d.call(t, resumeCmd(fresh))
	requireOK(t, e)
	assertPending(t, d.a, btcRisk, "0", "1")
	expect(t, d.b, "(SELECT count(*)=1 FROM venue_orders WHERE state='SENDING') AND (SELECT count(*)=1 FROM hedge_holds WHERE held>0)")
}

func TestBoardResumeBrokerAndHalt(t *testing.T) {
	d := boardSetup(t)
	requireOK(t, d.importPolicy(t, d.approval))
	d.stopAndAck(t)
	execute(t, d.a, `INSERT INTO fx_trade_heads(entity_id,venue,venue_account,pair,sender,target,trading_key,position_key,collateral_key,expense_key,binding,revision,enabled)
 VALUES ('issuer','fx','paper1','EUR/USD','sender','target','desk','position','margin','expense',decode(repeat('00',32),'hex'),1,false)`)
	p := d.resumeProof(t, "broker")
	requireOK(t, d.importResume(t, p))
	execute(t, d.a, `INSERT INTO fx_broker_checks(head_id,proof,cut_us,until_us,base,counter,deposit,used,credit,local_base,local_counter,local_margin)
 SELECT id,'audit',1,2,1,-1,1,0,1,1,-1,1 FROM fx_trade_heads`)
	if _, e := d.call(t, resumeCmd(p)); e == nil {
		t.Fatal("broker statement changed")
	}
	// Import owns the exclusive facts lock, but an emergency halt on a
	// separate connection must not wait for the importer's transaction.
	p = d.resumeProof(t, "reviewed")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	requireOK(t, postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
		if _, e := f.ApproveBoardResume(ctx, p); e != nil {
			return e
		}
		_, e := postgres.New(d.b).ChangeExecution(ctx, hedge.Command{Entity: "issuer", ID: "new-stop", Actor: "operator", CanHalt: true, Halt: true})
		return e
	}))
	if _, e := d.call(t, resumeCmd(p)); e == nil {
		t.Fatal("superseded halt")
	}
	expect(t, d.a, "(SELECT halted AND revision=3 FROM execution_controls ORDER BY revision DESC LIMIT 1)")
}
