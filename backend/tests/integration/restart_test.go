//go:build integration && pgrestart

package integration

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
)

// The restart suite owns a separate disposable cluster. Never use PGDATA,
// a DSN, an existing postmaster PID, or any service supplied by the caller.
func crashCluster(t *testing.T) (string, func(string, ...string) error) {
	t.Helper()
	bin := os.Getenv("LPMM_TEST_PG_BIN")
	if !filepath.IsAbs(bin) {
		t.Fatal("LPMM_TEST_PG_BIN must be an absolute PostgreSQL 19 binary directory")
	}
	base, err := os.MkdirTemp("", "lpmm-")
	if err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(base, "pg")
	run := func(tool string, args ...string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, filepath.Join(bin, tool), args...)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + base, "LC_ALL=C", "TMPDIR=" + base}
		output, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%s failed: %w %s", tool, err, output)
		}
		return nil
	}
	ctl := func(action string, opts ...string) error {
		args := []string{"-D", data, "-t", "15", "-w", "-l", filepath.Join(base, "server.log"), action}
		return run("pg_ctl", append(args, opts...)...)
	}
	t.Cleanup(func() {
		if _, err := os.Stat(filepath.Join(data, "postmaster.pid")); err == nil {
			if err := ctl("stop", "-m", "fast"); err != nil {
				t.Error(err)
				return
			}
		}
		if err := os.RemoveAll(base); err != nil {
			t.Error(err)
		}
	})
	if len(base) > 85 || strings.ContainsAny(base, "'\n\r\\") {
		t.Fatal("use a short private temporary directory")
	}
	if err := run("initdb", "-D", data, "-U", "lpmm_test", "--locale=C", "--encoding=UTF8", "--auth-local=trust", "--auth-host=reject"); err != nil {
		t.Fatal(err)
	}
	// Use an isolated directory, no listening TCP socket, and full durability. The
	// cleanup drops the whole schema at once, which takes one lock per object, thousands
	// by now. So few connections would not leave enough of them by default.
	config := fmt.Sprintf("listen_addresses = ''\nunix_socket_directories = '%s'\nunix_socket_permissions = 0700\nport = 59871\nshared_buffers = '16MB'\nmax_connections = 16\nmax_locks_per_transaction = 256\nfsync = on\nsynchronous_commit = on\nlog_error_verbosity = terse\n", base)
	if err := os.WriteFile(filepath.Join(data, "postgresql.conf"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ctl("start"); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("host='%s' port=59871 user=lpmm_test dbname=postgres sslmode=disable connect_timeout=5", base), ctl
}
func TestPostgresCrashAndReplay(t *testing.T) {
	dsn, ctl := crashCluster(t)
	var err error
	d := fresh(t, dsn)
	d.seed(t)
	riskBeforeCrash(t, d)
	ctx := t.Context()
	var hold, book postgres.Result
	if err := postgres.New(d.a).WithinFacts(ctx, func(f *postgres.Facts) error {
		hold, err = reserve("order", "15")(ctx, f)
		if err != nil {
			return err
		}
		book, err = post(journal("posted", "15"))(ctx, f)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Break the second session with a valid but uncommitted hold.
	execute(t, d.b, `BEGIN; INSERT INTO capacity_holds (entity_id,institution_id,reference,currency,amount)
   VALUES ('issuer','client','incomplete','USD',1)`)
	if err := ctl("stop", "-m", "immediate"); err != nil {
		t.Fatal(err)
	}
	if err := ctl("start"); err != nil {
		t.Fatal(err)
	}
	after := connect(t, d.cfg)
	riskAfterCrash(t, after)
	expect(t, after, `(SELECT sum(used) FROM capacity_usage)=15 AND (SELECT count(*) FROM capacity_holds)=1
  AND (SELECT count(*) FROM journals)=1 AND (SELECT count(*) FROM entries)=4 AND (SELECT count(*) FROM audit_events)=2`)
	if apply(ctx, after, reserve("order", "15")).check(t, nil, true) != hold.ID ||
		apply(ctx, after, post(journal("posted", "15"))).check(t, nil, true) != book.ID {
		t.Fatal("replay did not find original facts")
	}
	expect(t, after, "(SELECT count(*) FROM audit_events)=2")
}
