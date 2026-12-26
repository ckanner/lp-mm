package bootstrap

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// rekeyTrial is a database that has nothing to replace. Its user says who asks.
type rekeyTrial struct {
	*runtimeTrial
	user, wrong string
	due         int64
	open        int64
	recorded    int64
	failUse     bool
	other       bool
}

func (d *rekeyTrial) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) { return d, nil }
func (d *rekeyTrial) Begin(context.Context) (pgx.Tx, error)                  { return d, nil }

func (d *rekeyTrial) QueryRow(ctx context.Context, q string, args ...any) pgx.Row {
	return runtimeScan(func(dest ...any) error {
		switch {
		case q == rekeyTarget:
			*dest[0].(*bool) = args[1] == d.user && d.user != d.wrong
		case strings.HasPrefix(q, "-- name: OpenWalletKeys "):
			*dest[0].(*int64) = d.open
		case strings.HasPrefix(q, "-- name: CountWalletRekeys "):
			*dest[0].(*int64) = d.recorded
		case strings.HasPrefix(q, "-- name: Next"):
			return pgx.ErrNoRows
		default:
			return d.runtimeTrial.QueryRow(ctx, q, args...).Scan(dest...)
		}
		return nil
	})
}

func (d *rekeyTrial) Exec(_ context.Context, q string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (d *rekeyTrial) Query(_ context.Context, q string, args ...any) (pgx.Rows, error) {
	if d.failUse {
		return nil, errStep
	}
	if strings.HasPrefix(q, "-- name: OtherWalletKeys ") {
		return &useRows{tables: []string{"wallet_payouts"}[:map[bool]int{true: 1}[d.other]]}, nil
	}
	return &useRows{tables: args[len(args)-1].([]string), due: d.due}, nil
}

type useRows struct {
	pgx.Rows
	tables []string
	due    int64
	at     int
}

func (r *useRows) Next() bool { r.at++; return r.at <= len(r.tables) }
func (r *useRows) Scan(dest ...any) error {
	if len(dest) == 2 {
		*dest[0].(*string), *dest[1].(*int64) = r.tables[r.at-1], 5
		return nil
	}
	*dest[0].(*string), *dest[1].(*int64), *dest[2].(*int64) = r.tables[r.at-1], r.due, 4
	return nil
}
func (r *useRows) Close()     {}
func (r *useRows) Err() error { return nil }

type full struct{}

func (full) Write([]byte) (int, error) { return 0, errStep }

func TestWalletRekeyCommand(t *testing.T) {
	ctx := t.Context()
	r := runtimeFixture(t)
	d := &runtimeTrial{}
	checkLocal(t, r.start(ctx, d.dependencies(), nil))
	settings, _ := walletSettings(t)
	delete(settings, "smtp")
	r.WalletOrigin, r.WalletFile, r.Operator, r.Reference = walletSite, walletSettingsFile(t, r.Root, settings), "owner", "case-1"
	for _, named := range []Runtime{{Operator: "owner"}, {Reference: "case-1"}, {WalletFile: r.WalletFile}, {}} {
		named.Root, named.Action = r.Root, "migrate"
		if named.valid(nil) != (named == Runtime{Root: r.Root, Action: "migrate"}) {
			t.Fatal("another action takes the settings of this one")
		}
	}
	r.Action = walletRekey
	trial := &rekeyTrial{}
	fail, asked := "", ""
	pool := func(_ context.Context, cfg *pgxpool.Config) (localDB, error) {
		user := cfg.ConnConfig.User
		if cfg.ConnConfig.Host != r.Root || cfg.MaxConns != 1 {
			t.Fatal("wrong cluster")
		}
		if asked += user + " "; user == fail {
			return nil, errStep
		}
		own := *trial
		own.runtimeTrial, own.user = d, user
		return &own, nil
	}
	run := func(r Runtime, want error) string {
		t.Helper()
		var out bytes.Buffer
		before, tried := d.closed, asked
		if err := r.rekey(ctx, nil, &out, pool); err != want {
			t.Fatalf("want %v, got %v", want, err)
		}
		if made := strings.Count(asked, " ") - strings.Count(tried, " "); fail == "" && d.closed-before != made {
			t.Fatal("a connection stays open")
		}
		return out.String()
	}
	wrong := maps.Clone(settings)
	wrong["tokenContracts"] = map[string]any{"SOL": "S"}
	bad := r
	bad.WalletFile = walletSettingsFile(t, t.TempDir(), wrong)
	if err := bad.rekey(ctx, nil, io.Discard, pool); !errors.Is(err, errConfig) || !strings.Contains(err.Error(), "tokenContracts.SOL ") || asked != "" {
		t.Fatal("the command does not name the contract", err)
	}
	const table = "wallet_users replaced=0 left=0 kept=4\n"
	if out := run(r, nil); !strings.HasPrefix(out, table) || strings.Count(out, "\n") != 16 || asked != "lpmm_test lpmm_app " {
		t.Fatal(out, asked)
	}
	for user, want := range map[string]error{"lpmm_test": errRuntime, "lpmm_app": errRuntime} {
		fail = user
		run(r, want)
		fail, trial.wrong = "", user
		run(r, want)
		trial.wrong = ""
	}
	d.failQuery = runtimeHistory
	run(r, errRuntime)
	d.failQuery = ""

	trial.due = 1
	run(r, errRekeyClosed)
	trial.open = 6
	if out := run(r, errRekeyLeft); !strings.HasPrefix(out, "wallet_users replaced=0 left=1 kept=4\n") {
		t.Fatal(out)
	}
	trial.due, trial.other = 0, true
	if out := run(r, errRekeyOther); !strings.HasSuffix(out, "wallet_payouts replaced=0 left=5 kept=0\n") || strings.Count(out, "\n") != 17 {
		t.Fatal(out)
	}
	trial.other, trial.recorded = false, 1
	run(r, errRekeyForeign)
	trial.recorded, trial.failUse = 0, true
	run(r, errRekey)
	trial.failUse = false
	if err := r.rekey(ctx, nil, full{}, pool); err != errRekey {
		t.Fatal(err)
	}

	for name, change := range map[string]func(*Runtime){
		"remote database": func(r *Runtime) { r.DatabaseFile = "/srv/db" }, "no file": func(r *Runtime) { r.WalletFile = "" }, "wrong file": func(r *Runtime) { r.WalletFile = r.Root },
		"no operator": func(r *Runtime) { r.Operator = "" }, "no reference": func(r *Runtime) { r.Reference = "a case" }, "merchant": func(r *Runtime) { r.Merchant = "test-a" },
	} {
		bad := r
		if change(&bad); !errors.Is(bad.rekey(ctx, nil, &bytes.Buffer{}, pool), errConfig) {
			t.Error("accepted", name)
		}
	}
	if r.Start(ctx) == nil {
		t.Error("found a database that nobody started")
	}
	checkLocal(t, os.Remove(r.WalletFile))
}
