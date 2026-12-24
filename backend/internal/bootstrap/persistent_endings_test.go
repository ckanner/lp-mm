package bootstrap

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type endingsDatabase struct {
	fakeDatabase
	missing int
	started int
}

func (d *endingsDatabase) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	d.started++
	return endingsTx{db: d}, d.start
}

type endingsTx struct {
	pgx.Tx
	db *endingsDatabase
}

func (endingsTx) Commit(context.Context) error   { return nil }
func (endingsTx) Rollback(context.Context) error { return nil }
func (tx endingsTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	if !strings.Contains(sql, "RestoreHedgeEndings") || len(args) != 1 || args[0] != issuer {
		return nil, errStep
	}
	return &endingsRows{left: tx.db.missing}, nil
}

type endingsRows struct {
	pgx.Rows
	left int
}

func (*endingsRows) Close()     {}
func (*endingsRows) Err() error { return nil }
func (r *endingsRows) Next() bool {
	r.left--
	return r.left >= 0
}
func (*endingsRows) Scan(dest ...any) error { *dest[0].(*int64) = 41; return nil }

// Every process that quotes or hedges first looks for ended orders without a
// row, and does not start if it cannot. The wallet does neither.
func TestStartRestoresHedgeEndings(t *testing.T) {
	cfg := persistentExample(t)
	// No listener may open here, whatever the check lets through.
	cfg.PlatformAddr, cfg.OpsAddr, cfg.WalletAddr = "nowhere", "nowhere", "nowhere"
	run := func(action string, d *endingsDatabase) error {
		cfg.Action = action
		return persistentRun(t.Context(), cfg, localCluster{trading: d})
	}
	for _, action := range []string{"worker", "serve", "platform", "ops"} {
		if err := run(action, &endingsDatabase{fakeDatabase: fakeDatabase{start: errStep}}); !errors.Is(err, errStep) {
			t.Fatal("started without the check", action, err)
		}
	}
	for missing, want := range map[int]bool{0: false, 1: true} {
		out, d := logged(t), &endingsDatabase{missing: missing}
		if err := run("unknown", d); !errors.Is(err, errSurface) || d.started != 1 {
			t.Fatal(err, d.started)
		}
		if strings.Contains(out.String(), "orders=[41]") != want || (out.Len() > 0) != want {
			t.Fatal("nobody is told which orders stop business", missing, out.String())
		}
	}
	d := new(endingsDatabase)
	if err := run("wallet", d); err == nil || d.started != 0 {
		t.Fatal("the wallet asked for hedges", err, d.started)
	}
}
