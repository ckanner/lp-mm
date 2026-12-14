package postgres

import (
	"errors"
	"io"
	"math"
	"slices"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

func TestVenueWindowTransactions(t *testing.T) {
	ctx := t.Context()
	p := spot.WindowScope{Venue: "binance-fixture", Egress: "out", Batch: "first", Entity: "issuer", Account: "one", UID: 123, Revision: 1}
	a := spot.WindowApproval{Venue: p.Venue, Egress: p.Egress, Batch: p.Batch, Revision: p.Revision, FromUS: 1, UntilUS: 10000,
		Raw: 6, Weight: 124, ReserveRaw: 1, ReserveWeight: 4, Accounts: []spot.WindowAccount{{Entity: p.Entity, Account: p.Account, UID: p.UID, Orders: 2, GapUS: 10}}}
	approval := []sqlStep{rowOf("AdvanceVenueEgress", int64(1)), countOf("OpenVenueBatch", 1), countOf("InstallVenueWindow", 1),
		countOf("BindVenueUIDs", 1), countOf("InstallVenueAccounts", 1)}
	locked := rowOf("LockVenueEgress", int64(1))
	read := func(w db.ReadVenueWindowRow) []sqlStep {
		return []sqlStep{locked, rowOf("ReadVenueWindow", w.RawLeft, w.WeightLeft, w.ReserveRaw, w.ReserveWeight,
			w.LiveTicket, w.OrdersLeft, w.GapUs, w.AtUs, w.ObservedUs, w.NextUs, w.Active, w.OwnsTicket, w.NewReference, w.DuplicateRef)}
	}
	idle := db.ReadVenueWindowRow{RawLeft: a.Raw, WeightLeft: a.Weight, ReserveRaw: 1, ReserveWeight: 4,
		OrdersLeft: 2, GapUs: 10, AtUs: 100, ObservedUs: 100, NextUs: 100, Active: true}
	held := idle
	held.LiveTicket, held.OwnsTicket = 42, true
	proof := hedge.WriteApproval{Control: hedge.Control{Entity: p.Entity, ID: "start", Writer: "writer", Revision: 1}, Node: "node", Permit: hedge.Permit{Intent: requestFixture(t).Intent, OrderID: 1}}
	proof.Permit.Entity = p.Entity
	key := &proof.Permit.Order.Key
	key.ClientID, key.Account, key.Pair, key.Venue = proof.Permit.ClientID(), p.ManagedAccount(), proof.Permit.Instrument, p.Venue
	held.NewReference = key.ClientID
	expired := held
	expired.Active = false
	other := held
	other.OwnsTicket = false
	issued := rowOf("ClaimVenueTicket", int64(42))
	finished := countOf("ReleaseVenueTicket", 1)
	type call func(*Store) (int64, error)
	approve := func(s *Store) (int64, error) { return 0, s.ApproveVenueWindow(ctx, a) }
	claim := func(s *Store) (int64, error) {
		return s.ClaimVenueWindow(ctx, p, spot.WindowUse{Kind: "TRIAL", Reference: "trial"})
	}
	lookup := func(s *Store) (int64, error) {
		return s.ClaimVenueWindow(ctx, p, spot.WindowUse{Kind: "LOOKUP"})
	}
	check := func(s *Store) (int64, error) { return 0, s.CheckVenueWindow(ctx, p, 42) }
	authorize := func(s *Store) (int64, error) { return 0, s.ConfirmVenueWrite(ctx, p, 42, proof) }
	inbound := func(s *Store) (int64, error) { return 0, s.CheckVenueInbound(ctx, p) }
	retire := func(s *Store) (int64, error) { return 0, s.RetireVenueBatch(ctx, p) }
	finish := func(delay int64) call {
		return func(s *Store) (int64, error) {
			live, err := s.FinishVenueWindow(ctx, p, 42, delay)
			if live {
				return 1, err
			}
			return 0, err
		}
	}
	committedDuplicate := errors.New("expect committed duplicate only")
	committedDenial := errors.New("expect committed clock only")
	run := func(t *testing.T, fn call, steps []sqlStep, commit, want error, value int64) {
		t.Helper()
		tx := &scriptTx{fakeTx: &fakeTx{t: t, commitErr: commit}, script: steps}
		for _, k := range steps {
			tx.steps = append(tx.steps, k.step)
		}
		got, err := fn(New(tx))
		// A clock-only denial commits the observed time, never a permit.
		clockOnly := want == committedDenial || want == committedDuplicate
		if want == committedDuplicate {
			want = ErrConflict
		} else if clockOnly {
			want = ErrCapacity
		}
		if got != value || !errors.Is(err, want) || len(tx.script) != 0 || (tx.begin == 1) != (len(steps) > 0) ||
			(tx.commit == 1) != (want == nil || commit != nil || clockOnly) || (tx.rollback == 1) != (want != nil && len(steps) > 0 && !clockOnly) {
			t.Fatalf("got (%d,%v) want (%d,%v), SQL left=%d, tx=%d/%d/%d", got, err, value, want, len(tx.script), tx.begin, tx.commit, tx.rollback)
		}
	}
	// A failure at any statement or an unknown COMMIT never returns an
	// authorization or a positive result, even after a successful scan.
	for _, path := range []struct {
		name  string
		fn    call
		steps []sqlStep
		value int64
	}{
		{"approve", approve, approval, 0},
		{"trial", claim, append(read(idle), issued), 42},
		{"lookup", lookup, append(read(idle), issued), 42},
		{"check", check, read(held), 0},
		{"inbound", inbound, []sqlStep{rowOf("VenueInboundAllowed", true, int64(0))}, 0},
		{"authorized", authorize, append(read(held), rowOf("CheckHedgeWrite", int64(1)), rowOf("FinalVenueTime", true)), 0},
		{"finish", finish(25), append(read(held), finished), 1},
		{"late", finish(-1), append(read(expired), finished), 0},
		{"retire", retire, append(read(expired), countOf("RetireVenueBatch", 1)), 0},
	} {
		t.Run(path.name, func(t *testing.T) {
			run(t, path.fn, path.steps, nil, nil, path.value)
			run(t, path.fn, path.steps, io.EOF, ErrCommitUnknown, 0)
			for i, step := range path.steps {
				run(t, path.fn, append(slices.Clone(path.steps[:i]), sqlError(step.name, io.EOF)), nil, io.EOF, 0)
			}
		})
	}
	for _, fn := range []call{
		func(s *Store) (int64, error) { return 0, s.ApproveVenueWindow(ctx, spot.WindowApproval{}) },
		func(s *Store) (int64, error) { return 0, s.RetireVenueBatch(ctx, spot.WindowScope{}) },
		func(s *Store) (int64, error) { return s.ClaimVenueWindow(ctx, p, spot.WindowUse{Kind: "NEW"}) },
		func(s *Store) (int64, error) { return 0, s.CheckVenueWindow(ctx, p, -1) },
		finish(-2),
		func(s *Store) (int64, error) { return 0, s.CheckVenueInbound(ctx, spot.WindowScope{}) },
	} {
		run(t, fn, nil, nil, ErrInvalid, 0)
	}
	for _, steps := range [][]sqlStep{
		{rowOf("AdvanceVenueEgress", int64(2))}, {approval[0], countOf("OpenVenueBatch", 0)},
		append(slices.Clone(approval[:2]), countOf("InstallVenueWindow", 0)),
		append(slices.Clone(approval[:4]), countOf("InstallVenueAccounts", 0)),
	} {
		run(t, approve, steps, nil, ErrConflict, 0)
	}
	run(t, check, []sqlStep{sqlError("LockVenueEgress", pgx.ErrNoRows)}, nil, ErrCapacity, 0)
	run(t, check, []sqlStep{rowOf("LockVenueEgress", int64(2))}, nil, ErrCapacity, 0)
	run(t, check, []sqlStep{locked, sqlError("ReadVenueWindow", pgx.ErrNoRows)}, nil, ErrCapacity, 0)
	run(t, check, read(expired), nil, committedDenial, 0)
	run(t, claim, read(expired), nil, committedDenial, 0)
	run(t, check, read(expired), io.EOF, ErrCommitUnknown, 0)
	run(t, inbound, []sqlStep{rowOf("VenueInboundAllowed", false, int64(0))}, nil, committedDenial, 0)
	run(t, inbound, []sqlStep{sqlError("VenueInboundAllowed", pgx.ErrNoRows)}, nil, ErrCapacity, 0)
	run(t, inbound, []sqlStep{rowOf("VenueInboundAllowed", false, int64(500)), countOf("ObserveVenueExpiry", 1)}, nil, committedDenial, 0)
	run(t, inbound, []sqlStep{rowOf("VenueInboundAllowed", false, int64(500)), sqlError("ObserveVenueExpiry", io.EOF)}, nil, io.EOF, 0)
	late := append(read(held), rowOf("CheckHedgeWrite", int64(1)), rowOf("FinalVenueTime", false))
	run(t, authorize, late, nil, committedDenial, 0)
	run(t, authorize, late, io.EOF, ErrCommitUnknown, 0)
	run(t, authorize, read(other), nil, ErrConflict, 0)
	wrong := held
	wrong.NewReference = "other"
	run(t, authorize, read(wrong), nil, ErrConflict, 0)
	wrong.LiveTicket++
	wrong.NewReference = held.NewReference
	run(t, authorize, read(wrong), nil, ErrConflict, 0)
	duplicate := idle
	duplicate.DuplicateRef = true
	run(t, claim, read(duplicate), nil, committedDuplicate, 0)
	run(t, claim, read(duplicate), io.EOF, ErrCommitUnknown, 0)
	for _, edit := range []func(*hedge.WriteApproval){
		func(x *hedge.WriteApproval) { x.Control.Halted = true },
		func(x *hedge.WriteApproval) { x.Permit.Entity = "foreign"; x.Control.Entity = "foreign" },
		func(x *hedge.WriteApproval) { x.Permit.Order.Key.Venue = "other" },
		func(x *hedge.WriteApproval) { x.Permit.Order.Key.Account = "other" },
		func(x *hedge.WriteApproval) { x.Permit.Order.Key.Pair = "ETH/USD" },
		func(x *hedge.WriteApproval) { x.Permit.Order.Key.ClientID = "other" },
		func(x *hedge.WriteApproval) { x.Permit.OrderID = 0 },
	} {
		bad := proof
		edit(&bad)
		run(t, func(s *Store) (int64, error) { return 0, s.ConfirmVenueWrite(ctx, p, 42, bad) }, nil, nil, ErrInvalid, 0)
	}
	run(t, check, read(other), nil, ErrConflict, 0)
	run(t, finish(0), read(other), nil, ErrConflict, 0)
	run(t, finish(0), append(read(held), countOf("ReleaseVenueTicket", 0)), nil, ErrConflict, 0)
	run(t, finish(math.MaxInt64), append(read(held), finished), nil, nil, 1)
	run(t, claim, append(read(idle), sqlError("ClaimVenueTicket", pgx.ErrNoRows)), nil, ErrConflict, 0)
	run(t, claim, append(read(idle), rowOf("ClaimVenueTicket", int64(0))), nil, ErrConflict, 0)
	run(t, claim, read(held), nil, committedDenial, 0)
	for _, change := range []func(*db.ReadVenueWindowRow){
		func(w *db.ReadVenueWindowRow) { w.RawLeft = 4 },
		func(w *db.ReadVenueWindowRow) { w.WeightLeft = 119 },
		func(w *db.ReadVenueWindowRow) { w.OrdersLeft = 1 },
		func(w *db.ReadVenueWindowRow) { w.NextUs++ },
		func(w *db.ReadVenueWindowRow) { w.RawLeft-- },
		func(w *db.ReadVenueWindowRow) { w.WeightLeft-- },
	} {
		w := idle
		change(&w)
		run(t, claim, read(w), nil, committedDenial, 0)
	}
	idle.RawLeft, idle.WeightLeft, idle.OrdersLeft, idle.NextUs = 1, 4, 0, 200
	run(t, lookup, append(read(idle), issued), nil, nil, 42)
}
