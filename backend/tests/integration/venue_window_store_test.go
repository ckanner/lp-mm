//go:build integration

package integration

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/jackc/pgx/v5"
)

func venueApproval() spot.WindowApproval {
	return spot.WindowApproval{Venue: "binance-fixture", Egress: "shared", Batch: "batch-a", Revision: 1,
		FromUS: 1_000_000, UntilUS: 1_100_000, Raw: 20, Weight: 400, ReserveRaw: 2, ReserveWeight: 5,
		Accounts: []spot.WindowAccount{
			{Account: "one", Entity: "customer.1:HK", UID: 101, Orders: 5, GapUS: 150_000},
			{Account: "two", Entity: "customer.2", UID: 202, Orders: 5, GapUS: 1},
		}}
}

func windowScope(a spot.WindowApproval, i int) spot.WindowScope {
	x := a.Accounts[i]
	return spot.WindowScope{Venue: a.Venue, Egress: a.Egress, Batch: a.Batch, Revision: a.Revision, Entity: x.Entity, Account: x.Account, UID: x.UID}
}

// Override only this disposable schema's database clock. Production calls
// have no caller-supplied time, including when made by the second connection.
func windowSchema(t *testing.T) *database {
	t.Helper()
	d := openDatabase(t)
	extendSchema(t, d, "00035_venue_windows")
	execute(t, d.a, `CREATE TABLE window_clock(us bigint NOT NULL);
 INSERT INTO window_clock VALUES(1000000);
 CREATE OR REPLACE FUNCTION venue_window_now() RETURNS bigint LANGUAGE sql VOLATILE AS
 $$ SELECT us FROM window_clock $$;`)
	return d
}

func windowWant(t *testing.T, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("window error=%v, want %v", got, want)
	}
}

func windowClaim(t *testing.T, s *postgres.Store, p spot.WindowScope, kind, ref string, want error) int64 {
	t.Helper()
	ticket, err := s.ClaimVenueWindow(t.Context(), p, spot.WindowUse{Kind: kind, Reference: ref})
	windowWant(t, err, want)
	if (err == nil && ticket <= 0) || (err != nil && ticket != 0) {
		t.Fatal("invalid provisional ticket", ticket, err)
	}
	return ticket
}

func windowFinish(t *testing.T, s *postgres.Store, p spot.WindowScope, ticket, delay int64, live bool, want error) {
	t.Helper()
	ok, err := s.FinishVenueWindow(t.Context(), p, ticket, delay)
	windowWant(t, err, want)
	if ok != live {
		t.Fatal("wrong live result", ok, err)
	}
}

func TestVenueWindowMigration(t *testing.T) {
	ctx := t.Context()
	b := payments(t)
	d := b.database
	extendSchema(t, d, "00034_recon_exchange")
	cmd, proof := b.inbound(t, "RECEIPT", "before-window", "9")
	apply(ctx, d.a, paymentTrust(proof)).check(t, nil, false)
	approved := b.confirmed(t, cmd)
	original := b.submit(t, approved, "")
	a := venueApproval()
	clock := orderClock(t, d)
	a.FromUS, a.UntilUS = clock.Add(-time.Hour).UnixMicro(), clock.Add(time.Hour).UnixMicro()
	p, s := windowScope(a, 0), postgres.New(d.b)
	if ticket, err := s.ClaimVenueWindow(ctx, p, spot.WindowUse{Kind: "LOOKUP"}); err == nil || ticket != 0 {
		t.Fatal("missing migration authorized a call")
	}
	up, down := extendSchema(t, d, "00035_venue_windows")
	requireOK(t, d.migrate(ctx, down))
	expect(t, d.b, "to_regclass('venue_windows') IS NULL AND to_regclass('venue_rest_calls_ticket_seq') IS NULL")
	requireOK(t, d.migrate(ctx, up))
	windowClaim(t, s, p, "NEW", "missing", postgres.ErrCapacity)
	requireOK(t, s.ApproveVenueWindow(ctx, a))
	code(t, d.migrate(ctx, down), "LP007")
	ticket := windowClaim(t, s, p, "NEW", "once", nil)
	windowFinish(t, s, p, ticket, 0, true, nil)
	_, err := d.a.Exec(ctx, "DELETE FROM venue_rest_calls")
	code(t, err, "LP003")
	code(t, d.migrate(ctx, down), "LP007")
	expect(t, d.a, `(SELECT count(*)=1 AND bool_and(ticket=$1) FROM venue_rest_calls)
 AND NOT EXISTS(SELECT FROM capacity_holds) AND NOT EXISTS(SELECT FROM venue_orders)
 AND NOT EXISTS(SELECT FROM ledger_accounts GROUP BY entity_id,currency HAVING sum(balance)<>0)`, ticket)
	query := ops.Query{Resource: "operations", ID: approved.CommandID()}
	opsGet(t, d, b.op, query, "FORBIDDEN")
	reader := b.op
	reader.Grants = append(reader.Grants, "OPS_CONTEXT")
	got := opsGet(t, d, reader, query, "").(ops.Receipt)
	if got.Journal == nil || got.OperationID != approved.CommandID() || got.Audit == nil || got.Audit.Actor != reader.Actor || got.Journal.ID != original.Journal.ID || got.Journal.Amount != "9" {
		t.Fatal("prior financial receipt changed across upgrade")
	}
}

func TestVenueWindowSharedReserve(t *testing.T) {
	d := windowSchema(t)
	ctx := t.Context()
	a := venueApproval()
	a.Raw, a.Weight, a.Accounts[0].Orders = 7, 125, 2
	p, q := windowScope(a, 0), windowScope(a, 1)
	one, two := postgres.New(d.a), postgres.New(d.b)
	requireOK(t, one.ApproveVenueWindow(ctx, a))
	ticket := windowClaim(t, one, p, "TRIAL", "five-calls", nil)
	requireOK(t, two.CheckVenueWindow(ctx, p, ticket))
	requireOK(t, two.CheckVenueWindow(ctx, q, 0))
	windowWant(t, two.CheckVenueWindow(ctx, q, ticket), postgres.ErrConflict)
	windowClaim(t, two, q, "LOOKUP", "", postgres.ErrCapacity)
	windowFinish(t, two, q, ticket, -1, false, postgres.ErrConflict)
	windowFinish(t, two, p, ticket+1, 0, false, postgres.ErrConflict)
	for _, change := range []func(*spot.WindowScope){
		func(s *spot.WindowScope) { s.UID++ }, func(s *spot.WindowScope) { s.Entity = q.Entity },
		func(s *spot.WindowScope) { s.Account = q.Account }, func(s *spot.WindowScope) { s.Batch = "absent" },
		func(s *spot.WindowScope) { s.Revision++ }, func(s *spot.WindowScope) { s.Egress = "absent" },
	} {
		wrong := p
		change(&wrong)
		windowWant(t, two.RetireVenueBatch(ctx, wrong), postgres.ErrCapacity)
		windowFinish(t, two, wrong, ticket, -1, false, postgres.ErrCapacity)
	}
	expect(t, d.b, `(SELECT raw_left=2 AND weight_left=5 AND blocked_until_us=0 AND live_ticket=$1 FROM venue_windows)
 AND (SELECT orders_left=0 FROM venue_window_accounts WHERE uid=101)
 AND (SELECT orders_left=5 FROM venue_window_accounts WHERE uid=202)`, ticket)
	windowFinish(t, two, p, ticket, 0, true, nil)
	windowFinish(t, one, p, ticket, -1, false, postgres.ErrConflict)
	windowWant(t, one.CheckVenueWindow(ctx, p, ticket), postgres.ErrConflict)
	windowClaim(t, two, q, "NEW", "cannot-spend-reserve", postgres.ErrCapacity)
	// No order capacity or gap is needed for a lookup/cancellation.
	windowFinish(t, one, p, windowClaim(t, two, p, "LOOKUP", "", nil), 0, true, nil)
	windowFinish(t, two, q, windowClaim(t, one, q, "CANCEL", "", nil), 0, true, nil)
	windowClaim(t, two, p, "CANCEL", "", postgres.ErrCapacity)
	expect(t, d.b, `(SELECT raw_left=0 AND weight_left=0 AND live_ticket=0 FROM venue_windows)
 AND (SELECT array_agg(kind ORDER BY ticket)=ARRAY['TRIAL','LOOKUP','CANCEL']
  AND sum(orders_cost)=2 AND sum(raw_cost)=7 AND sum(weight_cost)=125 FROM venue_rest_calls)`)
}

func TestVenueWindowIndependentLimits(t *testing.T) {
	for _, reason := range []string{"raw", "weight", "orders", "all-reserved"} {
		t.Run(reason, func(t *testing.T) {
			d := windowSchema(t)
			a := venueApproval()
			switch reason {
			case "raw":
				a.Raw = 6
			case "weight":
				a.Weight = 124
			case "orders":
				a.Accounts[0].Orders = 0
			case "all-reserved":
				a.ReserveRaw, a.ReserveWeight = a.Raw, a.Weight
			}
			s, p := postgres.New(d.a), windowScope(a, 0)
			requireOK(t, s.ApproveVenueWindow(t.Context(), a))
			windowClaim(t, s, p, "TRIAL", "insufficient", postgres.ErrCapacity)
			if reason == "orders" || reason == "all-reserved" {
				windowClaim(t, s, p, "NEW", "zero", postgres.ErrCapacity)
			}
			expect(t, d.b, `(SELECT raw_left=raw_total AND weight_left=weight_total AND live_ticket=0 FROM venue_windows)
 AND NOT EXISTS(SELECT FROM venue_rest_calls) AND NOT EXISTS(SELECT FROM venue_window_accounts WHERE orders_left<>orders_total)`)
			windowFinish(t, s, p, windowClaim(t, s, p, "BALANCE", "", nil), 0, true, nil)
			windowFinish(t, s, p, windowClaim(t, s, p, "FILLS", "", nil), 0, true, nil)
			expect(t, d.b, "(SELECT raw_left=raw_total-2 AND weight_left=weight_total-40 FROM venue_windows)")
		})
	}
}

func TestVenueWindowRenewal(t *testing.T) {
	d := windowSchema(t)
	a := venueApproval()
	ctx := t.Context()
	p, q := windowScope(a, 0), windowScope(a, 1)
	s := postgres.New(d.a)
	reject := func(b spot.WindowApproval) {
		t.Helper()
		windowWant(t, s.ApproveVenueWindow(ctx, b), postgres.ErrConflict)
	}
	b := a
	b.Revision = 2
	reject(b)
	requireOK(t, s.ApproveVenueWindow(ctx, a))
	reject(a)
	windowFinish(t, s, p, windowClaim(t, s, p, "NEW", "persist", nil), 0, true, nil)
	windowClaim(t, s, p, "NEW", "too-soon", postgres.ErrCapacity)
	windowFinish(t, s, q, windowClaim(t, s, q, "NEW", "persist", nil), 0, true, nil)
	// Another exit cannot adopt a batch, UID, or canonical alias.
	for _, kind := range []string{"batch", "uid", "alias"} {
		b = venueApproval()
		b.Egress = "elsewhere"
		b.Accounts = []spot.WindowAccount{{Account: "other", Entity: "other", UID: 303, Orders: 4, GapUS: 1}}
		if kind != "batch" {
			b.Batch = "other"
		}
		if kind == "uid" {
			b.Accounts[0].UID = p.UID
		}
		if kind == "alias" {
			b.Accounts[0].Account = p.Account
		}
		reject(b)
	}
	expect(t, d.b, `(SELECT count(*)=1 FROM venue_egresses) AND (SELECT count(*)=1 FROM venue_batches)
 AND (SELECT count(*)=2 FROM venue_aliases) AND (SELECT count(*)=2 FROM venue_uids)`)
	b = venueApproval()
	b.FromUS, b.UntilUS, b.Revision = a.UntilUS, 1_200_000, 2
	b.Accounts[0].GapUS = 1
	reject(b) // prior window still open
	execute(t, d.a, "UPDATE window_clock SET us=1100000")
	windowWant(t, s.CheckVenueWindow(ctx, p, 0), postgres.ErrCapacity)
	b.FromUS--
	reject(b) // overlaps by one microsecond
	b.FromUS++
	b.Revision++
	reject(b)
	b.Revision--
	b.Batch = "batch-b"
	reject(b) // expired but not retired
	b.Batch = a.Batch
	b.Accounts[0].UID = 303
	reject(b)
	b.Accounts[0].UID = p.UID
	b.Accounts[0].Entity = "other"
	reject(b)
	b.Accounts[0].Entity = p.Entity
	requireOK(t, s.ApproveVenueWindow(ctx, b))
	s = postgres.New(connect(t, d.cfg))
	windowClaim(t, s, p, "LOOKUP", "", postgres.ErrCapacity)
	p = windowScope(b, 0)
	execute(t, d.a, "UPDATE window_clock SET us=1149999")
	windowClaim(t, s, p, "NEW", "later", postgres.ErrCapacity)
	execute(t, d.a, "UPDATE window_clock SET us=1150000")
	windowClaim(t, s, p, "NEW", "persist", postgres.ErrConflict)
	windowClaim(t, s, p, "TRIAL", "persist", postgres.ErrConflict)
	// A database writer outside the adapter cannot replay a reference
	// across revisions even if the read-side duplicate test is skipped.
	_, err := d.a.Exec(ctx, `INSERT INTO venue_rest_calls(venue,egress,revision,batch,account,uid,kind,reference,raw_cost,weight_cost,orders_cost,claimed_us,next_us)
 SELECT venue,egress,2,batch,account,uid,kind,reference,raw_cost,weight_cost,orders_cost,1150000,1150001
 FROM venue_rest_calls WHERE uid=101 AND reference='persist'`)
	code(t, err, "23505")
	windowFinish(t, s, p, windowClaim(t, s, p, "NEW", "later", nil), 0, true, nil)
	expect(t, d.b, `(SELECT count(*)=3 FROM venue_rest_calls)
 AND (SELECT raw_left=19 AND weight_left=399 FROM venue_windows WHERE revision=2)
 AND (SELECT orders_left=4 FROM venue_window_accounts WHERE revision=2 AND uid=101)`)
}

func TestVenueWindowRetirement(t *testing.T) {
	ctx := t.Context()
	d := windowSchema(t)
	a := venueApproval()
	a.FromUS++
	p, q := windowScope(a, 0), windowScope(a, 1)
	s, peer := postgres.New(d.a), postgres.New(d.b)
	requireOK(t, s.ApproveVenueWindow(ctx, a))
	windowClaim(t, s, p, "NEW", "before", postgres.ErrCapacity)
	execute(t, d.b, "UPDATE window_clock SET us=1000001")
	ticket := windowClaim(t, s, p, "NEW", "earlier", nil)
	requireOK(t, peer.RetireVenueBatch(ctx, q))
	windowWant(t, s.CheckVenueWindow(ctx, p, ticket), postgres.ErrCapacity)
	windowClaim(t, s, q, "LOOKUP", "", postgres.ErrCapacity)
	windowFinish(t, s, p, ticket, 200, false, nil)
	// The previous result is no longer usable. The shared ban still spans
	// the next batch, even for a verified replacement UID on an old alias.
	b := venueApproval()
	b.Batch, b.FromUS, b.UntilUS, b.Revision = "reset", a.UntilUS, 1_300_000, 2
	b.Accounts[1].UID = 303
	windowWant(t, peer.ApproveVenueWindow(ctx, b), postgres.ErrConflict)
	execute(t, d.a, "UPDATE window_clock SET us=1100000")
	requireOK(t, peer.ApproveVenueWindow(ctx, b))
	p, q = windowScope(b, 0), windowScope(b, 1)
	old := q
	old.UID = 202
	windowWant(t, s.CheckVenueWindow(ctx, old, 0), postgres.ErrCapacity)
	expect(t, d.a, `(SELECT count(*)=2 AND bool_and(blocked_until_us=1200001 AND live_ticket=0) FROM venue_windows)
 AND (SELECT count(*)=2 AND bool_and(retired=(batch='batch-a')) FROM venue_batches)`)
	execute(t, d.a, "UPDATE window_clock SET us=1200000")
	windowClaim(t, peer, q, "BALANCE", "", postgres.ErrCapacity)
	execute(t, d.a, "UPDATE window_clock SET us=1200001")
	requireOK(t, peer.CheckVenueWindow(ctx, q, 0))
	windowClaim(t, s, p, "NEW", "earlier", postgres.ErrConflict)
	ticket = windowClaim(t, peer, q, "TRIAL", "reset-test", nil)
	// Even an expired request prevents a new approval until its actual
	// owner finishes. Neither a clock change nor a new process can reclaim it.
	execute(t, d.a, "UPDATE window_clock SET us=1300000")
	b.Revision++
	b.FromUS, b.UntilUS = b.UntilUS, 1_400_000
	windowWant(t, s.ApproveVenueWindow(ctx, b), postgres.ErrConflict)
	windowFinish(t, s, q, ticket, -1, false, nil)
	requireOK(t, s.RetireVenueBatch(ctx, p))
	b.Batch = a.Batch
	windowWant(t, s.ApproveVenueWindow(ctx, b), postgres.ErrConflict)
	b.Batch = "third"
	requireOK(t, peer.ApproveVenueWindow(ctx, b))
	windowClaim(t, postgres.New(connect(t, d.cfg)), windowScope(b, 0), "LOOKUP", "", postgres.ErrCapacity)
	expect(t, d.b, `(SELECT count(*)=2 AND bool_and(live_ticket=0 AND blocked_until_us=$1) FROM venue_windows WHERE revision>=2)
 AND (SELECT count(*)=2 FROM venue_rest_calls)`, int64(math.MaxInt64))
}

func TestVenueWindowUnknownCommit(t *testing.T) {
	ctx := t.Context()
	d := windowSchema(t)
	a := venueApproval()
	p, q := windowScope(a, 0), windowScope(a, 1)
	s, lost := postgres.New(d.b), postgres.New(orderDropReply{d.a})
	requireOK(t, s.ApproveVenueWindow(ctx, a))
	windowClaim(t, lost, p, "NEW", "original", postgres.ErrCommitUnknown)
	windowClaim(t, s, q, "NEW", "other", postgres.ErrCapacity)
	var ticket int64
	requireOK(t, d.b.QueryRow(ctx, "SELECT live_ticket FROM venue_windows WHERE raw_left=19 AND weight_left=399").Scan(&ticket))
	requireOK(t, s.CheckVenueWindow(ctx, p, ticket))
	// The database applies a finite cooldown even though its own COMMIT
	// reply is lost. A duplicate completion cannot shorten the deadline.
	windowFinish(t, lost, p, ticket, 1, false, postgres.ErrCommitUnknown)
	windowFinish(t, s, p, ticket, 0, false, postgres.ErrConflict)
	windowClaim(t, s, q, "CANCEL", "", postgres.ErrCapacity)
	execute(t, d.b, "UPDATE window_clock SET us=1001000")
	windowFinish(t, s, q, windowClaim(t, s, q, "CANCEL", "", nil), math.MaxInt64, true, nil)
	expect(t, d.a, "(SELECT blocked_until_us=$1 AND live_ticket=0 AND raw_left=18 AND weight_left=398 FROM venue_windows)", int64(math.MaxInt64))
}

// Pause the winner at INSERT, after it has locked the egress. Require the
// second backend to wait on the winner, not on the guard or a test sleep.
func TestVenueWindowConcurrent(t *testing.T) {
	for _, failure := range []bool{false, true} {
		name := "commit"
		if failure {
			name = "rollback"
		}
		t.Run(name, func(t *testing.T) {
			d := windowSchema(t)
			a := venueApproval()
			ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
			defer cancel()
			requireOK(t, postgres.New(d.a).ApproveVenueWindow(ctx, a))
			if failure {
				// Only the five-unit trial fails, at the final egress debit.
				execute(t, d.a, "ALTER TABLE venue_windows ADD CONSTRAINT fail_after_ticket CHECK(raw_left<>15)")
			}
			var ids [2]int64
			var errs [2]error
			guard := connect(t, d.cfg)
			func() {
				tx, err := guard.Begin(ctx)
				requireOK(t, err)
				var writers sync.WaitGroup
				defer writers.Wait()
				defer func() { requireOK(t, tx.Rollback(t.Context())) }()
				_, err = tx.Exec(ctx, "LOCK TABLE venue_rest_calls IN SHARE MODE")
				requireOK(t, err)
				blocker := int32(guard.PgConn().PID())
				uses := [2]spot.WindowUse{{Kind: "TRIAL", Reference: "primary"}, {Kind: "NEW", Reference: "other"}}
				for i, c := range []*pgx.Conn{d.a, d.b} {
					pid := int32(c.PgConn().PID())
					done := make(chan struct{})
					writers.Go(func() {
						defer close(done)
						ids[i], errs[i] = postgres.New(c).ClaimVenueWindow(ctx, windowScope(a, i), uses[i])
					})
					for {
						select {
						case <-done:
							t.Fatalf("writer %d escaped the barrier: %v", i, errs[i])
						default:
						}
						var waiting bool
						requireOK(t, tx.QueryRow(ctx, "SELECT $1::int=ANY(pg_blocking_pids($2::int))", blocker, pid).Scan(&waiting))
						if waiting {
							break
						}
					}
					blocker = pid
				}
				expect(t, guard, `NOT EXISTS(SELECT FROM venue_rest_calls)
 AND (SELECT live_ticket=0 AND raw_left=20 AND weight_left=400 FROM venue_windows)`)
			}()
			var winner int
			if failure {
				winner = 1
				code(t, errs[0], "23514")
				expect(t, d.b, `(SELECT raw_left=19 AND weight_left=399 FROM venue_windows)
 AND (SELECT array_agg(orders_left ORDER BY uid)=ARRAY[5,4]::bigint[] FROM venue_window_accounts)`)
			} else {
				windowWant(t, errs[1], postgres.ErrCapacity)
				expect(t, d.b, `(SELECT raw_left=15 AND weight_left=280 FROM venue_windows)
 AND (SELECT array_agg(orders_left ORDER BY uid)=ARRAY[3,5]::bigint[] FROM venue_window_accounts)`)
			}
			requireOK(t, errs[winner])
			if ids[winner] <= 0 || ids[1-winner] != 0 {
				t.Fatal("expected exactly one usable ticket", ids)
			}
			s := postgres.New(d.b)
			p := windowScope(a, winner)
			requireOK(t, s.CheckVenueWindow(ctx, p, ids[winner]))
			expect(t, d.a, "(SELECT count(*)=1 AND bool_and(ticket=$1 AND uid=$2) FROM venue_rest_calls)", ids[winner], p.UID)
			windowFinish(t, s, p, ids[winner], 0, true, nil)
			if failure {
				execute(t, d.a, "ALTER TABLE venue_windows DROP CONSTRAINT fail_after_ticket")
				windowFinish(t, s, windowScope(a, 0), windowClaim(t, s, windowScope(a, 0), "TRIAL", "primary", nil), 0, true, nil)
			}
		})
	}
}

// A valid claim is weaker than a dispatch permit. Check again after a
// backwards jump, including a jump that remains inside the same window.
func TestVenueWindowClock(t *testing.T) {
	ctx := t.Context()
	d := windowSchema(t)
	a := venueApproval()
	a.UntilUS = 2_000_000
	one, two := postgres.New(d.a), postgres.New(d.b)
	p, q := windowScope(a, 0), windowScope(a, 1)
	requireOK(t, one.ApproveVenueWindow(ctx, a))
	execute(t, d.b, "UPDATE window_clock SET us=1050000")
	ticket := windowClaim(t, one, p, "NEW", "clock", nil)
	execute(t, d.b, "UPDATE window_clock SET us=1000001")
	windowWant(t, two.CheckVenueWindow(ctx, p, ticket), postgres.ErrCapacity)
	execute(t, d.b, "UPDATE window_clock SET us=1060000")
	requireOK(t, two.CheckVenueWindow(ctx, p, ticket))
	execute(t, d.b, "UPDATE window_clock SET us=1059999")
	windowWant(t, one.CheckVenueWindow(ctx, p, ticket), postgres.ErrCapacity)
	windowFinish(t, two, p, ticket, 100, false, nil)
	// Even when the clock is still ahead of the claim, a delayed reply
	// must not move the ban earlier than the last verified dispatch.
	expect(t, d.a, "(SELECT blocked_until_us=1160000 AND live_ticket=0 FROM venue_windows)")
	execute(t, d.b, "UPDATE window_clock SET us=1159999")
	windowClaim(t, one, q, "LOOKUP", "", postgres.ErrCapacity)
	execute(t, d.b, "UPDATE window_clock SET us=1160000")
	windowFinish(t, two, q, windowClaim(t, one, q, "LOOKUP", "", nil), 0, true, nil)
	execute(t, d.b, "UPDATE window_clock SET us=1200000")
	requireOK(t, one.CheckVenueWindow(ctx, q, 0))
	execute(t, d.b, "UPDATE window_clock SET us=1199999")
	windowClaim(t, two, p, "BALANCE", "", postgres.ErrCapacity)
	execute(t, d.b, "UPDATE window_clock SET us=2000000")
	windowClaim(t, two, p, "LOOKUP", "", postgres.ErrCapacity)
	execute(t, d.b, "UPDATE window_clock SET us=1999999")
	windowClaim(t, one, p, "LOOKUP", "", postgres.ErrCapacity)
	expect(t, d.a, "(SELECT count(*)=2 FROM venue_rest_calls)")
}

func TestVenueWindowClockDenial(t *testing.T) {
	for _, way := range []string{"contended", "inbound", "duplicate"} {
		t.Run(way, func(t *testing.T) {
			d := windowSchema(t)
			a := venueApproval()
			a.UntilUS = 2_000_000
			ctx := t.Context()
			p, q := windowScope(a, 0), windowScope(a, 1)
			one, two := postgres.New(d.a), postgres.New(d.b)
			requireOK(t, one.ApproveVenueWindow(ctx, a))
			execute(t, d.a, "UPDATE window_clock SET us=1050000")
			ticket := windowClaim(t, one, p, "NEW", "held", nil)
			if way == "contended" {
				execute(t, d.a, "UPDATE window_clock SET us=1090000")
				windowClaim(t, two, q, "LOOKUP", "", postgres.ErrCapacity)
				execute(t, d.a, "UPDATE window_clock SET us=1060000")
				windowWant(t, one.CheckVenueWindow(ctx, p, ticket), postgres.ErrCapacity)
				windowFinish(t, one, p, ticket, 100, false, nil)
				expect(t, d.b, "(SELECT observed_us=1090000 AND blocked_until_us=1190000 FROM venue_windows)")
				return
			}
			windowFinish(t, one, p, ticket, 0, true, nil)
			if way == "inbound" {
				execute(t, d.a, "UPDATE window_clock SET us=2000000")
				windowWant(t, two.CheckVenueInbound(ctx, p), postgres.ErrCapacity)
				execute(t, d.a, "UPDATE window_clock SET us=1999999")
			} else {
				execute(t, d.a, "UPDATE window_clock SET us=1300000")
				windowClaim(t, two, p, "NEW", "held", postgres.ErrConflict)
				execute(t, d.a, "UPDATE window_clock SET us=1299999")
			}
			windowClaim(t, two, q, "NEW", "no", postgres.ErrCapacity)
			expect(t, d.b, "(SELECT count(*)=1 FROM venue_rest_calls)")
		})
	}
}
