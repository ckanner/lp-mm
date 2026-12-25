//go:build simulation

package bootstrap

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/common/hlog"
	"github.com/jackc/pgx/v5/pgxpool"
)

func privateFolder(t *testing.T) string {
	t.Helper()
	// MkdirTemp appends a variable-length number. The valid fixture must
	// always meet the same suffix bound as the Python launcher.
	root, err := os.MkdirTemp("/tmp", "lpmm-demo-fixture-")
	checkLocal(t, err)
	t.Cleanup(func() { checkLocal(t, os.RemoveAll(root)) })
	return root
}

func TestLocalRootLength(t *testing.T) {
	for _, n := range []int{1, 7, 8, 32, 33} {
		if demoRoot.MatchString("/tmp/lpmm-demo-"+strings.Repeat("2", n)) != (n >= 8 && n <= 32) {
			t.Fatal("unexpected isolation boundary for suffix length", n)
		}
	}
}

func TestLocalInputOneUse(t *testing.T) {
	cfg := Config{"127.0.0.1:8080", "127.0.0.1:8081", true}
	t.Cleanup(func() { hlog.SetOutput(os.Stderr) })
	if Run(t.Context(), cfg) != errIsolation {
		t.Fatal("ordinary build accepted demo")
	}
	const script = "SELECT 1;"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(script)))
	for _, tc := range []struct {
		name, platform, ops, env, sql string
		private, cert, ok             bool
	}{
		{"valid", cfg.Platform, cfg.Ops, "LANG=C", script, true, true, true},
		{"feature switch", cfg.Platform, cfg.Ops, deskSwitch + "=true", script, true, true, true},
		{"other switch", cfg.Platform, cfg.Ops, deskSwitch + "S=true", script, true, true, false},
		{"changed SQL", cfg.Platform, cfg.Ops, "", script + ";", true, true, false},
		{"empty", cfg.Platform, cfg.Ops, "", "", true, true, false},
		{"platform override", "127.0.0.2:8080", cfg.Ops, "", script, true, true, false},
		{"operations override", cfg.Platform, "127.0.0.1:8181", "", script, true, true, false},
		{"connection override", cfg.Platform, cfg.Ops, "PGSERVICE=x", script, true, true, false},
		{"test DSN", cfg.Platform, cfg.Ops, "LPMM_TEST_DSN=unexpected", script, true, true, false},
		{"proxy", cfg.Platform, cfg.Ops, "https_proxy=x", script, true, true, false},
		{"permissive", cfg.Platform, cfg.Ops, "", script, false, true, false},
		{"missing keypair", cfg.Platform, cfg.Ops, "", script, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := privateFolder(t)
			if !tc.private {
				checkLocal(t, os.Chmod(root, 0750))
			}
			if tc.cert {
				ephemeralCert(t, root)
			}
			got, err := localInput(Config{tc.platform, tc.ops, true}, root, digest, []string{tc.env}, strings.NewReader(tc.sql))
			if !tc.ok {
				if !errors.Is(err, errIsolation) {
					t.Fatal("accepted unsafe input")
				}
				return
			}
			if err != nil || got.root != root || got.sql != script || got.cert.PrivateKey == nil {
				t.Fatal("missing verified input")
			}
			if _, err = localInput(cfg, root, digest, nil, strings.NewReader(script)); err != errIsolation {
				t.Fatal("reused boot")
			}
		})
	}
	real := privateFolder(t)
	link := privateFolder(t)
	checkLocal(t, os.Remove(link))
	checkLocal(t, os.Symlink(real, link))
	if _, err := localInput(cfg, link, digest, nil, strings.NewReader(script)); err != errIsolation {
		t.Fatal("symlink accepted")
	}
	if _, err := os.Stat(filepath.Join(real, "claimed")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("followed symlink")
	}
}

func TestLocalDatabaseGate(t *testing.T) {
	ctx := t.Context()
	const dir = "/tmp/lpmm-demo-testonly"
	fault := errors.New("private failure")
	for _, name := range []string{"start", "ops-pool", "existing", "query", "migration", "incomplete", "schema-error", "launch", "begin"} {
		t.Run(name, func(t *testing.T) {
			var opened []*fakeDatabase
			served := false
			setup := localSetup{root: dir, sql: "SELECT 1;"}
			open := func(c context.Context, cfg *pgxpool.Config) (localDB, error) {
				x := cfg.ConnConfig
				size, dial, lock, whole := int32(5), 5*time.Second, "5s", ""
				if len(opened) == 3 {
					size, dial, lock, whole = 20, 3*time.Second, "3s", "4s"
				}
				if cfg.MaxConns != size || x.Host != dir || x.Port != 59871 || x.User != "lpmm_test" || x.Database != "postgres" || len(x.Fallbacks) > 0 || x.ConnectTimeout != dial || x.RuntimeParams["lock_timeout"] != lock || x.RuntimeParams["transaction_timeout"] != whole {
					t.Fatal("unsafe pool")
				}
				halted, cancel := context.WithCancel(c)
				cancel()
				socket := dir + "/.s.PGSQL.59871"
				for _, bad := range [][2]string{{"tcp", socket}, {"unix", socket + "2"}} {
					if _, e := x.DialFunc(halted, bad[0], bad[1]); e != errIsolation {
						t.Fatal("outside socket")
					}
				}
				if _, e := x.DialFunc(halted, "unix", socket); !errors.Is(e, context.Canceled) {
					t.Fatalf("unexpected dial %v", e)
				}
				if len(opened) == 2 && name == "ops-pool" {
					return nil, fault
				}
				db := &fakeDatabase{t: t, fresh: name != "existing", ready: name != "incomplete", root: dir, sql: setup.sql}
				if name == "schema-error" {
					db.schema = fault
				}
				if name == "begin" {
					db.start = fault
				}
				if name == "query" {
					db.query = fault
				}
				if name == "migration" {
					db.exec = fault
				}
				opened = append(opened, db)
				return db, nil
			}
			start := func(_ context.Context, v localSetup, db localCluster) error {
				if pools := []localDB{db.trading, db.control, db.ops, db.halts}; len(opened) != 4 || slices.ContainsFunc(pools, func(p localDB) bool { return p == nil }) || len(slices.Compact(pools)) != 4 || db.trading == db.ops || db.halts == db.trading || db.halts == db.control || v.root != dir {
					t.Fatal("pools not isolated")
				}
				served = true
				if name == "launch" {
					return fault
				}
				return nil
			}
			err := launch(ctx, setup, nil, open, start)
			if name == "start" && err != nil || name != "start" && err != errIsolation || served != (name == "start" || name == "launch") {
				t.Fatal("lost failure or leaked diagnostics")
			}
			for i, db := range opened {
				canWrite := i == 0 && (served || name == "migration" || name == "incomplete" || name == "schema-error")
				if db.closed != 1 || (db.writes == 1) != canWrite || (i > 0 && db.queries != 0) {
					t.Fatal("pool leak or write before verification")
				}
			}
		})
	}
	if e := runIsolated(ctx, localSetup{root: "bad' pool_max_conns='0"}, nil, nil); e != errIsolation {
		t.Fatal("accepted invalid DSN")
	}
	cfg, err := pgxpool.ParseConfig("host=/tmp user=lpmm_test database=postgres sslmode=disable")
	checkLocal(t, err)
	pool, err := localPool(ctx, cfg)
	checkLocal(t, err)
	pool.Close()
}

func TestLocalAssemblyNoPersistenceOnFailure(t *testing.T) {
	ctx := t.Context()
	db := &fakeDatabase{start: errIsolation}
	if err := assemble(ctx, localSetup{}, localCluster{}, nil, secret()); err == nil {
		t.Fatal("empty key")
	}
	root := t.TempDir()
	if err := startSites(ctx, localSetup{root: root}, localCluster{trading: db}); !errors.Is(err, errIsolation) {
		t.Fatal("ignored transaction error")
	}
	if err := startSites(ctx, localSetup{root: root}, localCluster{trading: db}); !errors.Is(err, os.ErrExist) {
		t.Fatal("overwrote enrollment file")
	}
}
