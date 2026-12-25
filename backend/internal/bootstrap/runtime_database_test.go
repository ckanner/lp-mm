package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ckanner/lp-mm/backend/db"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
)

type runtimeTrial struct {
	pgx.Tx
	history                                                 []string
	invalid, busy, installed, foreign, badSchema            bool
	failBegin, failCommit                                   bool
	failQuery, failExec                                     string
	reads, writes, closed, commits, rolled, seeded, started int
	keyHash, userHash, merchantHash                         string
}

func (d *runtimeTrial) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	if d.failBegin {
		return nil, errRuntime
	}
	return d, nil
}
func (d *runtimeTrial) Begin(context.Context) (pgx.Tx, error) { return d, nil }
func (d *runtimeTrial) Close()                                { d.closed++ }
func (d *runtimeTrial) Commit(context.Context) error {
	if d.failCommit {
		return errRuntime
	}
	d.commits++
	return nil
}
func (d *runtimeTrial) Rollback(context.Context) error { d.rolled++; return nil }

type runtimeScan func(...any) error

func (f runtimeScan) Scan(dest ...any) error { return f(dest...) }

func (d *runtimeTrial) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	d.reads++
	return runtimeScan(func(dest ...any) error {
		if d.failQuery == sql {
			return errRuntime
		}
		switch {
		case sql == runtimeIdentity:
			*dest[0].(*bool) = !d.invalid
			*dest[1].(*bool) = d.installed
		case sql == emptyRuntimeDB:
			*dest[0].(*bool) = !d.foreign
		case sql == runtimeHistory:
			*dest[0].(*[]string) = slices.Clone(d.history)
		case strings.Contains(sql, "pg_try_advisory_xact_lock"):
			*dest[0].(*bool) = !d.busy
		case strings.Contains(sql, "SELECT keys_hash="):
			*dest[0].(*bool) = !d.badSchema && args[0] == d.keyHash
		case strings.Contains(sql, "lpmm_check_schema"):
			*dest[0].(*bool) = !d.badSchema
		case strings.Contains(sql, "SELECT users_hash FROM public.lpmm_runtime_merchants"):
			if d.merchantHash == "" {
				return pgx.ErrNoRows
			}
			*dest[0].(*string) = d.merchantHash
		case strings.Contains(sql, "keys_hash,users_hash"):
			if d.keyHash == "" {
				return pgx.ErrNoRows
			}
			*dest[0].(*string), *dest[1].(*string) = d.keyHash, d.userHash
		default:
			panic("unexpected query")
		}
		return nil
	})
}
func (d *runtimeTrial) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d.writes++
	if d.failExec != "" && strings.HasPrefix(sql, d.failExec) {
		return pgconn.CommandTag{}, errRuntime
	}
	switch {
	case sql == runtimeInstall:
		d.installed = true
	case strings.HasPrefix(sql, "INSERT INTO public.lpmm_runtime_versions"):
		d.history = append(d.history, fmt.Sprintf("%d:%s:%s", args...))
	case strings.HasPrefix(sql, "INSERT INTO public.lpmm_runtime_merchants"):
		d.merchantHash = args[1].(string)
	case strings.HasPrefix(sql, "INSERT INTO public.lpmm_runtime_seed"):
		d.keyHash, d.userHash = args[0].(string), args[1].(string)
	}
	return pgconn.CommandTag{}, nil
}

func seedFiles(root string) error {
	return errors.Join(os.WriteFile(filepath.Join(root, "users.json"), []byte("temporary"), 0600), os.WriteFile(filepath.Join(root, walletStaff), []byte("staff"), 0600))
}
func (d *runtimeTrial) dependencies() runtimeDeps {
	return runtimeDeps{
		pool: func(context.Context, *pgxpool.Config) (localDB, error) { return d, nil },
		seed: func(ctx context.Context, c persistentConfig, b postgres.Beginner) error {
			if _, err := b.BeginTx(ctx, pgx.TxOptions{}); err != nil {
				return err
			}
			d.seeded++
			return seedFiles(c.Root)
		},
		serve: func(_ context.Context, c persistentConfig, _ localCluster) error {
			if len(c.AuthKey) != 32 || len(c.BankKey) != 32 || c.Writer == "" || c.SeedTime.IsZero() {
				return errRuntime
			}
			d.started++
			return nil
		},
	}
}
func runtimeFixture(t *testing.T) Runtime {
	t.Helper()
	dir := t.TempDir()
	checkLocal(t, os.Chmod(dir, 0700))
	return Runtime{Root: dir, Action: "migrate", PlatformAddr: "127.0.0.1:8080", OpsAddr: "127.0.0.1:8081", PlatformOrigin: "https://platform.localhost:5173", OpsOrigin: "https://ops.localhost:5174"}
}
func TestRuntimeMigrations(t *testing.T) {
	r := runtimeFixture(t)
	ctx := t.Context()
	for _, got := range []*runtimeTrial{
		{failBegin: true}, {failCommit: true}, {invalid: true}, {busy: true}, {foreign: true}, {badSchema: true},
		{failQuery: runtimeHistory}, {failExec: runtimeMaintenance}, {failExec: runtimeInstall}, {failExec: runtimeGrant},
		{failExec: "INSERT INTO public.lpmm_runtime_versions"},
	} {
		if err := r.start(ctx, got.dependencies(), nil); err == nil || got.commits != 0 || got.closed != 3 {
			t.Fatal("accepted invalid database or failed upgrade")
		}
	}
	deps := (&runtimeTrial{}).dependencies()
	deps.pool = func(context.Context, *pgxpool.Config) (localDB, error) { return nil, errRuntime }
	if r.start(ctx, deps, nil) == nil {
		t.Fatal("pool failure")
	}
	scripts, err := db.Migrations()
	checkLocal(t, err)
	d := &runtimeTrial{failExec: scripts[0].Up}
	if checkRuntimeSchema(ctx, d, true, scripts) == nil {
		t.Fatal("ignored migration failure")
	}
	d = &runtimeTrial{}
	checkLocal(t, r.start(ctx, d.dependencies(), nil))
	writes := d.writes
	if len(d.history) != len(scripts) || writes != 2*len(scripts)+3 || d.commits != 1 {
		t.Fatal("partial migration")
	}
	checkLocal(t, r.start(ctx, d.dependencies(), nil))
	// The owner-only handoff register is checked on each maintenance run.
	if d.writes != writes+1 {
		t.Fatal("migrations repeated")
	}
	last := d.history[len(d.history)-1]
	d.history = d.history[:len(d.history)-1]
	if checkRuntimeSchema(ctx, d, false, scripts) == nil {
		t.Fatal("runtime accepted stale database")
	}
	checkLocal(t, r.start(ctx, d.dependencies(), nil))
	if d.writes != writes+5 || d.history[len(d.history)-1] != last {
		t.Fatal("did not apply only missing version")
	}
	d.history[0] += "changed"
	if r.start(ctx, d.dependencies(), nil) == nil {
		t.Fatal("history mismatch")
	}
	if checkRuntimeSchema(ctx, d, true, scripts[:1]) == nil {
		t.Fatal("future version")
	}
}
func TestRuntimeSeedAndRestart(t *testing.T) {
	ctx := t.Context()
	r := runtimeFixture(t)
	d := &runtimeTrial{}
	start := func(action string) error {
		r.Action, r.Market = action, ""
		if action == "worker" || action == "serve" {
			r.Market = "multi"
		}
		return r.start(ctx, d.dependencies(), nil)
	}
	if start("seed") == nil {
		t.Fatal("seed before migrate")
	}
	checkLocal(t, start("migrate"))
	if start("worker") == nil {
		t.Fatal("serve before seed")
	}
	checkLocal(t, start("seed"))
	if body, err := os.ReadFile(filepath.Join(r.Root, walletStaff)); err != nil || string(body) != "staff" {
		t.Fatal("the logins of the staff are lost", err)
	}
	writes := d.writes
	checkLocal(t, start("seed"))
	checkLocal(t, start("worker"))
	if start("platform") == nil {
		t.Fatal("missing tls")
	}
	checkLocal(t, os.WriteFile(filepath.Join(r.Root, "key"), []byte("invalid"), 0600))
	if start("platform") == nil {
		t.Fatal("invalid tls")
	}
	ephemeralCert(t, r.Root)
	for _, action := range []string{"platform", "ops", "serve"} {
		checkLocal(t, start(action))
	}
	if d.writes != writes || d.seeded != 1 || d.started != 4 {
		t.Fatal("reinitialization on restart")
	}
	checkLocal(t, os.Remove(filepath.Join(r.Root, "users.json")))
	if start("seed") == nil || start("worker") == nil {
		t.Fatal("replaced accounts")
	}
	cfg := persistentConfig{}
	r.DatabaseFile = "remote"
	checkLocal(t, r.prepareIdentity(ctx, d, &cfg, nil))
	checkLocal(t, os.WriteFile(filepath.Join(r.Root, "keys.json"), []byte("changed"), 0600))
	if r.prepareIdentity(ctx, d, &cfg, nil) == nil {
		t.Fatal("accepted key drift")
	}
}
func TestRuntimeStagedSeed(t *testing.T) {
	ctx := t.Context()
	r := runtimeFixture(t)
	r.Action = "seed"
	d := &runtimeTrial{}
	cfg := persistentConfig{Root: r.Root}
	seed := d.dependencies().seed
	reject := func(e error) {
		t.Helper()
		if e == nil {
			t.Fatal("invalid seed accepted")
		}
	}
	for _, err := range []error{errRuntime, nil} {
		reject(r.prepareIdentity(ctx, d, &cfg, func(context.Context, persistentConfig, postgres.Beginner) error { return err }))
	}
	d.failExec = "INSERT INTO public.lpmm_runtime_seed"
	reject(r.prepareIdentity(ctx, d, &cfg, seed))
	d.failExec = ""
	keys, users, staff := filepath.Join(r.Root, "keys.json"), filepath.Join(r.Root, "users.json"), filepath.Join(r.Root, walletStaff)
	reject(publishSeed(filepath.Join(r.Root, "missing"), []byte("x"), r.Root))
	for _, path := range []string{staff, users, keys} {
		checkLocal(t, os.WriteFile(path, []byte("present"), 0600))
		d.keyHash = ""
		reject(r.prepareIdentity(ctx, d, &cfg, seed))
		data, err := os.ReadFile(path)
		if err != nil || string(data) != "present" {
			t.Fatal("existing credential overwritten")
		}
		for _, other := range []string{keys, users, staff} {
			if _, err = os.Stat(other); other != path && !errors.Is(err, os.ErrNotExist) {
				t.Fatal("part of a seed stays", other)
			}
		}
		checkLocal(t, os.Remove(path))
	}
	d.keyHash = ""
	cfg.Root = filepath.Join(r.Root, "absent")
	reject(r.prepareIdentity(ctx, d, &cfg, seed))
}

// Only the seed reads the venue account. Every later process gets the same rate
// and end from the sealed file, and nobody stores the balances.
func TestRuntimeTestnetTerms(t *testing.T) {
	ctx := t.Context()
	r := runtimeFixture(t)
	r.Action = "seed"
	d := &runtimeTrial{}
	v := newFixture()
	cfg := persistentConfig{Root: r.Root, Sandbox: v}
	checkLocal(t, r.prepareIdentity(ctx, d, &cfg, func(_ context.Context, c persistentConfig, _ postgres.Beginner) error {
		terms, err := readTestnet(ctx, c.Sandbox)
		*c.Testnet = terms
		return errors.Join(err, seedFiles(c.Root))
	}))
	sealed, err := os.ReadFile(filepath.Join(r.Root, "keys.json"))
	checkLocal(t, err)
	if strings.Contains(string(sealed), "200000") {
		t.Fatal("stored a balance")
	}
	r.Action = "platform"
	later := persistentConfig{Root: r.Root}
	checkLocal(t, r.prepareIdentity(ctx, d, &later, nil))
	if later.Market != "testnet" || later.Testnet == nil || later.Testnet.FeeRate != "0.0007" || later.Testnet.UntilUS != v.ExpiresUS() || later.Testnet.opening != nil {
		t.Fatal("a site approves other terms than the seed", later.Testnet)
	}
	x, err := persistentScenario(later)
	checkLocal(t, err)
	if x.approval.UntilUS != v.ExpiresUS() {
		t.Fatal("authority outlives the grant")
	}
}

func TestRuntimeWorkerLease(t *testing.T) {
	for _, d := range []*runtimeTrial{{busy: true}, {failBegin: true}} {
		if !errors.Is(singleton(t.Context(), d, nil), errLeader) {
			t.Fatal("duplicate leader")
		}
	}
	for _, busy := range []bool{true, false} {
		lease := &workerLease{tx: &runtimeTrial{busy: busy}}
		if (lease.pin(t.Context(), 42) == errLeader) != busy {
			t.Fatal("invalid generation lease")
		}
	}
	ch := make(chan time.Time, 1)
	ch <- time.Now()
	if watchWorker(t.Context(), &workerLease{tx: &runtimeTrial{failExec: "SELECT 1"}}, ch) != errLeader {
		t.Fatal("missed lost lease")
	}
}

func TestRuntimeMerchant(t *testing.T) {
	ctx := t.Context()
	d := &runtimeTrial{}
	deps := d.dependencies()
	deps.onboard = deps.seed
	r := runtimeFixture(t)
	checkLocal(t, r.start(ctx, deps, nil))
	r.Action = "seed"
	checkLocal(t, r.start(ctx, deps, nil))
	r.Merchant = "test-alpha"
	if r.valid(nil) {
		t.Fatal("merchant outside onboarding")
	}
	r.Action = "onboard"
	r.DatabaseFile = "remote"
	if r.valid(nil) {
		t.Fatal("onboard from remote")
	}
	r.DatabaseFile = ""
	r.Merchant = "../users"
	if r.valid(nil) {
		t.Fatal("unsafe merchant")
	}
	r.Merchant = "test-alpha"
	reject := func(err error) {
		t.Helper()
		if err == nil {
			t.Fatal("invalid onboarding accepted")
		}
	}
	reject(importMerchant(ctx, d, persistentConfig{Root: filepath.Join(r.Root, "absent")}, deps.onboard))
	for _, err := range []error{nil, errRuntime} {
		deps.onboard = func(context.Context, persistentConfig, postgres.Beginner) error { return err }
		reject(r.start(ctx, deps, nil))
	}
	deps.onboard = deps.seed
	d.failExec = "INSERT INTO public.lpmm_runtime_merchants"
	reject(r.start(ctx, deps, nil))
	d.failExec = ""
	checkLocal(t, r.start(ctx, deps, nil))
	writes := d.writes
	checkLocal(t, r.start(ctx, deps, nil))
	if d.writes != writes {
		t.Fatal("duplicate initialization")
	}
	account := filepath.Join(r.Root, "users-test-alpha.json")
	checkLocal(t, os.WriteFile(account, []byte("changed"), 0600))
	reject(r.start(ctx, deps, nil))
	d.merchantHash = ""
	reject(r.start(ctx, deps, nil))
	body, err := os.ReadFile(account)
	if err != nil || string(body) != "changed" {
		t.Fatal("overwrote handoff")
	}
}

func TestRuntimeReconnection(t *testing.T) {
	ctx := t.Context()
	d := &runtimeTrial{}
	r := runtimeFixture(t)
	deps := d.dependencies()
	checkLocal(t, r.start(ctx, deps, nil))
	r.Action = "seed"
	checkLocal(t, r.start(ctx, deps, nil))
	r.Action, r.Market = "worker", "multi"
	pool := deps.pool
	deps.pool = func(ctx context.Context, cfg *pgxpool.Config) (localDB, error) {
		canceled, stop := context.WithCancel(ctx)
		stop()
		if cfg.AfterConnect == nil || cfg.AfterConnect(canceled, nil) != context.Canceled {
			t.Fatal("lost reconnect guard")
		}
		return pool(ctx, cfg)
	}
	checkLocal(t, r.start(ctx, deps, nil))
	checkLocal(t, r.verifyTarget(ctx, d, d.keyHash))
	if r.verifyTarget(ctx, d, "other") == nil {
		t.Fatal("foreign seed")
	}
	d.invalid = true
	if r.verifyTarget(ctx, d, d.keyHash) == nil {
		t.Fatal("wrong cluster")
	}
	d.invalid = false
	d.history[0] += "changed"
	if r.verifyTarget(ctx, d, d.keyHash) == nil {
		t.Fatal("modified version")
	}
	d.history = nil
	if r.verifyTarget(ctx, d, d.keyHash) == nil {
		t.Fatal("missing migrations")
	}
}
