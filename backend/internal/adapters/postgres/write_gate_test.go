package postgres

import (
	"errors"
	"io"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func TestCheckHedgeWrite(t *testing.T) {
	ctx := t.Context()
	c := hedge.Control{Entity: riskKey.Entity, Writer: "session", ID: "start", Revision: 1}
	p := hedge.Permit{Intent: requestFixture(t).Intent}
	for _, tc := range []struct{ failure, want error }{{nil, nil}, {io.EOF, io.EOF}, {pgx.ErrNoRows, venue.ErrUnavailable}} {
		tx := controlTx(t, "CheckHedgeWrite")
		tx.steps[0].err = tc.failure
		if err := New(tx).CheckHedgeWrite(ctx, c, "node", p); !errors.Is(err, tc.want) {
			t.Fatal(err)
		}
	}
	c.Halted = true
	if err := New(controlTx(t)).CheckHedgeWrite(ctx, c, "node", p); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}
