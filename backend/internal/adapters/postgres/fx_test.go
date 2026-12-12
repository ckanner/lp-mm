package postgres

import (
	"errors"
	"io"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/ports/fx"
)

func TestFXTransaction(t *testing.T) {
	ctx := t.Context()
	b, _, _ := marketExample()
	b.Pair = "EUR/USD"
	k := fx.Binding{Source: b.Source, Sender: "FEED", Target: "DESK"}
	if _, err := New(nil).BindFX(ctx, k, 0); !errors.Is(err, market.ErrInvalid) {
		t.Fatal(err)
	}
	for _, tc := range []struct{ query, commit, want error }{
		{nil, nil, nil}, {pgx.ErrNoRows, nil, market.ErrStale}, {io.EOF, nil, io.EOF}, {nil, io.EOF, ErrCommitUnknown},
	} {
		tx := &fakeTx{t: t, steps: []step{{"BindFX", 3, tc.query}}, commitErr: tc.commit}
		n, err := New(tx).BindFX(ctx, k, 1)
		if !errors.Is(err, tc.want) || (err == nil) != (n == 3) {
			t.Fatal(n, err)
		}
	}
	if err := New(nil).RecordFX(ctx, fx.Event{}); !errors.Is(err, market.ErrInvalid) {
		t.Fatal(err)
	}
	e := fx.Event{Binding: k, Generation: b.Session, Sequence: b.Version, Next: b.Version + 1, SentAt: b.At}
	for _, tc := range []struct {
		kind  string
		steps []step
		want  error
	}{
		{fx.Logon, []step{{"RecordFX", 31, nil}}, nil},
		{fx.Heartbeat, []step{{"RecordFX", 0, pgx.ErrNoRows}}, market.ErrStale},
		{fx.Logout, []step{{"RecordFX", 31, nil}, {"CloseMarket", 1, nil}}, nil},
		{fx.Logout, []step{{"RecordFX", 31, nil}, {"CloseMarket", 0, io.EOF}}, io.EOF},
		{fx.Snapshot, []step{{"RecordFX", 31, nil}, {"AdvanceMarket", 0, io.EOF}}, io.EOF},
	} {
		event := e
		event.Kind = tc.kind
		if event.Kind == fx.Snapshot {
			event.Bids, event.Asks = b.Bids, b.Asks
		}
		tx := &fakeTx{t: t, steps: tc.steps}
		err := New(tx).RecordFX(ctx, event)
		if !errors.Is(err, tc.want) || len(tx.steps) != 0 || (err != nil) != (tx.rollback == 1) {
			t.Fatal(err, tx)
		}
	}
}
