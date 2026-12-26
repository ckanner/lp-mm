package postgres

import (
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func recoveryScope(entity string) hedge.Scope {
	return hedge.Scope{Entity: entity, Desk: risk.TradingDesk, Accounts: []hedge.Account{{Venue: "alpha", Name: "demo"}}}
}

func TestHasOpenProbes(t *testing.T) {
	ctx := t.Context()
	if open, err := New(mockHedge(t)).HasOpenProbes(ctx, hedge.Scope{Entity: "entity"}); open || !errors.Is(err, ErrInvalid) {
		t.Fatal(open, err)
	}
	for _, tc := range []struct {
		open                      bool
		queryErr, commitErr, want error
	}{
		{true, nil, nil, nil}, {false, nil, nil, nil},
		{true, io.EOF, nil, io.EOF}, {true, nil, io.EOF, ErrCommitUnknown},
	} {
		tx := mockHedge(t, "HasOpenProbes")
		tx.steps[0].err, tx.commitErr = tc.queryErr, tc.commitErr
		tx.values["HasOpenProbes"] = []any{tc.open}
		open, err := New(tx).HasOpenProbes(ctx, recoveryScope("entity"))
		if !errors.Is(err, tc.want) || open != (tc.open && tc.want == nil) || len(tx.steps) != 0 {
			t.Fatal(tc, open, err, tx.steps)
		}
	}
}

func TestRecoveryClaims(t *testing.T) {
	ctx := t.Context()
	i := requestFixture(t).Intent
	for _, s := range []hedge.Scope{{Entity: i.Entity}, recoveryScope("a b")} {
		_, e1 := New(mockHedge(t)).HasOpenProbes(ctx, s)
		_, e2 := New(mockHedge(t)).UnsentHedges(ctx, s, 0, 20)
		_, e3 := New(mockHedge(t)).ClaimProbe(ctx, s, "worker", time.Second)
		if !errors.Is(e1, ErrInvalid) || !errors.Is(e2, ErrInvalid) || !errors.Is(e3, ErrInvalid) {
			t.Fatal(s, e1, e2, e3)
		}
	}
	if _, err := New(mockHedge(t)).UnsentHedges(ctx, recoveryScope(i.Entity), 0, 0); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	for _, e := range []error{nil, io.EOF} {
		tx := mockHedge(t, "UnsentHedges")
		tx.rows = [][]any{{int64(5), i.Instrument, i.Trigger}}
		tx.steps[0].err = e
		rows, err := New(tx).UnsentHedges(ctx, recoveryScope(i.Entity), 0, 20)
		if !errors.Is(err, e) || e == nil && (len(rows) != 1 || rows[0].Intent != i) {
			t.Fatal(rows, err)
		}
	}
	if _, err := New(mockHedge(t)).ClaimProbe(ctx, recoveryScope(i.Entity), "worker", 0); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		err, want error
		qty       string
	}{
		{pgx.ErrNoRows, nil, ""}, {io.EOF, io.EOF, ""}, {nil, ErrInvalid, "0"}, {nil, nil, "0.9"},
	} {
		tx := mockHedge(t, "ClaimProbe")
		tx.steps[0].err = tc.err
		tx.values["ClaimProbe"] = []any{int64(4), int64(11), int64(1), int64(20), int64(30), int64(10), i.Instrument, i.Trigger, "alpha", "demo", i.ClientID(), "SELL", tc.qty, "99.9"}
		p, err := New(tx).ClaimProbe(ctx, recoveryScope(i.Entity), "worker", time.Second)
		if !errors.Is(err, tc.want) || (p.ID != 0) != (tc.err == nil && err == nil) {
			t.Fatal(p, err)
		}
	}
}
func TestRecoveryReceipts(t *testing.T) {
	ctx := t.Context()
	r := receiptExample(t)
	p := hedge.Probe{ID: 4, OrderID: 11, Attempt: 2, Worker: "worker", Intent: r.Intent, Order: r.Evidence.Order}
	if _, err := New(mockHedge(t)).FinishProbe(ctx, p, hedge.Observation{}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	o := hedge.Observation{Reason: hedge.Empty, Evidence: venue.Evidence{Order: p.Order}, Delay: time.Second}
	names := slices.Concat(receiptRead, []string{"RecordHedgeReport", "FinishProbe"})
	for _, tc := range []struct{ e, want error }{{nil, nil}, {pgx.ErrNoRows, ErrConflict}, {io.EOF, io.EOF}} {
		tx := mockReceipt(t, names...)
		tx.steps[len(names)-1].err = tc.e
		tx.values["FinishProbe"] = []any{true, sampleTime.UnixMicro()}
		x, err := New(tx).FinishProbe(ctx, p, o)
		if !errors.Is(err, tc.want) || err == nil && (!x.Manual || x.Next != sampleTime || x.Assessment.Outcome != hedge.Verify) {
			t.Fatal(x, err)
		}
	}
	tx := mockReceipt(t, "LockHedgePlan")
	tx.steps[0].err = io.ErrUnexpectedEOF
	if _, err := New(tx).FinishProbe(ctx, p, o); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
}
