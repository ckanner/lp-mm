package postgres

import (
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

type leaseTx struct {
	*orderTx
	want []any
}

func (tx *leaseTx) BeginTx(ctx context.Context, o pgx.TxOptions) (pgx.Tx, error) {
	_, err := tx.orderTx.BeginTx(ctx, o)
	return tx, err
}

func (tx *leaseTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.HasPrefix(sql, "-- name: CheckMarketLease ") &&
		(tx.begin != 2 || !slices.Equal(args, tx.want) || !strings.Contains(sql, "h.generation=$3")) {
		tx.t.Fatal("lease check did not bind the exact generation inside the order transaction")
	}
	return tx.orderTx.QueryRow(ctx, sql, args...)
}

// Force loss of authority after all business writes, including the access
// audit. The scripted transaction must roll back and expose no provisional
// output. A retry of a committed receipt never depends on this check.
func TestDeskMarketLease(t *testing.T) {
	m := orderFixture(t)
	in := desk.Input{Target: m.scope.Institution, Reference: m.intent.ClientOrderID, Quote: m.req, Intent: m.intent,
		Manual: orders.Override{QuoteID: "Q1", Price: "100.05", Quantity: "1", Reason: "reviewed"}}
	save := []sqlStep{rowOf("CreateQuote", "Q2"), countOf("OrderAudit", 1)}
	denied := rowOf("CheckMarketLease", false)
	authorize := rowOf("CheckMarketLease", true)
	for _, tc := range []struct {
		name  string
		task  desk.Task
		work  []sqlStep
		check sqlStep
		want  error
	}{
		{"live", desk.Place, m.steps(), authorize, nil},
		{"place", desk.Place, m.steps(), denied, orders.ErrUnavailable},
		{"quote", desk.Quote, slices.Concat(m.gates(), save), denied, orders.ErrUnavailable},
		{"override", desk.Override, slices.Concat(m.terms(), m.gates(), save), denied, orders.ErrUnavailable},
		{"ladder", desk.LadderView, slices.Concat(m.gates(), m.gates()), denied, orders.ErrUnavailable},
		{"unreadable", desk.Place, m.steps(), sqlError("CheckMarketLease", io.EOF), io.EOF},
		{"replay", desk.Place, []sqlStep{sqlError("ClaimOrderIntent", pgx.ErrNoRows), rowOf("FindReceipt", sampleReceipt())}, sqlStep{}, nil},
		{"lookup", desk.Lookup, []sqlStep{rowOf("FindReceipt", sampleReceipt())}, sqlStep{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := authReq
			req.Organization = m.scope.Entity
			p := id.Profile{Organization: req.Organization, Principal: m.scope.Actor, Role: id.Customer, Account: in.Target, Accounts: []id.Account{{ID: in.Target, Name: "测试账户"}}}
			if tc.task == desk.Override || tc.task == desk.LadderView {
				p.Role, p.Account = id.Trader, ""
			}
			steps := []sqlStep{sessionSQL("LockSession", p, 320000), meterSQL, auditSQL,
				sessionSQL("ReadSession", p, 320000)}
			steps = append(steps, tc.work...)
			steps = append(steps, activeSQL)
			if tc.check.name != "" {
				steps = append(steps, tc.check)
			}
			if tc.want != nil {
				steps = append(steps, auditSQL)
				if tc.want == orders.ErrUnavailable && tc.task != desk.LadderView {
					steps = append(steps, countOf("OrderAudit", 1))
				}
			}
			tx := &leaseTx{&orderTx{&scriptTx{fakeTx: &fakeTx{t: t}, script: steps}}, []any{m.source.Venue, m.source.Pair, int64(7), m.scope.Entity, "0.995", "1.005", "demo"}}
			for _, s := range steps {
				tx.steps = append(tx.steps, s.step)
			}
			reads := 0
			d := Desk{Trading: New(tx), LeasedFeed: &m.source, LeasedAccount: "demo", Snapshot: func(string) desk.Inputs {
				reads++
				if tc.check.name == "" || reads > 1 {
					t.Fatal("unnecessary market read", tc.name)
				}
				return desk.Inputs{Live: m.scope.Live, Observations: m.scope.Observations, Controls: m.scope.Controls}
			}}
			in.Task = tc.task
			out, err := d.Run(t.Context(), req, authPolicy, authn.Issue(), in)
			if tc.check.name != "" && reads != 1 {
				t.Fatal("missing market authority")
			}
			if !errors.Is(err, tc.want) || len(tx.steps) != 0 || tx.commit+tx.rollback != tx.begin {
				t.Fatalf("want %v got %v, remaining %d", tc.want, err, len(tx.steps))
			}
			if tc.want != nil {
				if tx.rollback != 1 || !reflect.DeepEqual(out, desk.Output{}) {
					t.Fatal("exposed a provisional decision")
				}
			} else if tx.rollback != 0 || out.Receipt.OrderID != "O3" || out.Receipt.Replay != (tc.name == "replay") {
				t.Fatal("lost or replaced a confirmed receipt")
			}
		})
	}
}
