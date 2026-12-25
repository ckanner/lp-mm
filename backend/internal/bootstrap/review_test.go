package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Two people have to look at some applications, so the seed has two of them. The
// people that were there before stay as they are, and in their own file.
func TestWalletStaff(t *testing.T) {
	x, dir := localExample(t), t.TempDir()
	checkLocal(t, errors.Join(x.enroll(dir, profiles()), x.enrollStaff(dir)))
	read := func(name string) map[string]demoUser {
		t.Helper()
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		checkLocal(t, err)
		body, err := os.ReadFile(path)
		checkLocal(t, err)
		var out map[string]demoUser
		checkLocal(t, json.Unmarshal(body, &out))
		if info.Mode().Perm() != 0600 {
			t.Error("others can read", name)
		}
		return out
	}
	users, staff := read("users.json"), read("wallet-staff.json")
	if want := []string{"customer", "dealer", "operator", "ops-reader", "platform-reader"}; !slices.Equal(slices.Sorted(maps.Keys(users)), want) || users["operator"].Username != "finance" || users["ops-reader"].Username != "observer" {
		t.Error("another first file", slices.Sorted(maps.Keys(users)))
	}
	if !slices.Equal(slices.Sorted(maps.Keys(staff)), []string{"compliance-a", "compliance-b", "payout-viewer", "policy-a", "policy-b", "wallet-duty", "wallet-viewer"}) {
		t.Fatal("other staff", len(staff))
	}
	secrets := map[string]bool{}
	for name, u := range staff {
		if u.Username != name || len(u.Password) < 20 || secrets[u.Password] || secrets[u.Secret] {
			t.Error("a weak or shared login", name)
		}
		secrets[u.Password], secrets[u.Secret] = true, true
	}
	reviewers, deciders := 0, 0
	for _, change := range x.identities {
		p := change.Profile
		_, mine := staff[p.Principal]
		if !p.Valid() || !change.Enabled {
			t.Error("cannot log in", p.Principal)
		}
		if slices.Contains(p.Grants, id.WalletCompliance) {
			reviewers++
			if p.Role != id.Operator || !mine {
				t.Error("this one must not decide", p.Principal)
			}
		}
		if slices.Contains(p.Grants, id.WalletPolicies) {
			deciders++
			if p.Role != id.Operator || !mine || slices.Contains(p.Grants, id.WalletStops) {
				t.Error("this one must not decide", p.Principal)
			}
		}
		if slices.Contains(p.Grants, id.WalletPayoutsRead) && p.Role != id.OpsReader {
			t.Error("a reader who writes", p.Principal)
		}
		if slices.Contains(p.Grants, id.WalletCustomers) && p.Role != id.OpsReader {
			t.Error("a reader who writes", p.Principal)
		}
		for _, grant := range []string{id.WalletPayouts, "CASH_REGISTER", "USER_ADMIN", "OPS_ALL_PARTIES"} {
			if mine && slices.Contains(p.Grants, grant) {
				t.Error("staff with more than its work", p.Principal, grant)
			}
		}
	}
	if reviewers != 2 || deciders != 2 {
		t.Error("two people have to look", reviewers, deciders)
	}
	if err := x.enrollStaff(dir); !errors.Is(err, os.ErrExist) {
		t.Error("replaced the logins", err)
	}
}

func reviewSettings(t *testing.T, r *Runtime) map[string]any {
	t.Helper()
	settings, dir := walletSettings(t)
	r.WalletFile, r.ReviewFile, r.Action = walletSettingsFile(t, dir, settings), filepath.Join(r.Root, "review.json"), walletReviewKeys
	checkLocal(t, r.Start(t.Context()))
	return settings
}

func TestReviewKeyFile(t *testing.T) {
	r := runtimeFixture(t)
	settings := reviewSettings(t, &r)
	info, err := os.Stat(r.ReviewFile)
	checkLocal(t, err)
	body, err := os.ReadFile(r.ReviewFile)
	checkLocal(t, err)
	var got reviewFile
	checkLocal(t, json.Unmarshal(body, &got))
	if info.Mode().Perm() != 0600 || got.Purpose != "wallet-review" || got.CurrentKey != 2 || len(got.Keys) != 2 || got.Keys[0].Version != 2 || got.Keys[1].Version != 1 {
		t.Fatal("another file")
	}
	for i, k := range got.Keys {
		raw := bytes.Repeat([]byte{byte(k.Version)}, 32)
		want, e := postgres.ReviewKey(postgres.VaultKey{Version: k.Version, Secret: ports.NewSecret(string(raw))})
		checkLocal(t, e)
		if bytes.Equal(k.Secret, raw) || string(k.Secret) != want.Secret.Reveal() || bytes.Equal(k.Secret, got.Keys[1-i].Secret) {
			t.Error("the key of the wallet itself, or a wrong one")
		}
	}
	if keys, e := readReview(r.ReviewFile); keys == nil || e != nil {
		t.Error("nobody can use the file", e)
	}
	if r.deriveReview(nil) != errConfig {
		t.Error("replaced the file")
	}
	if now, e := os.ReadFile(r.ReviewFile); e != nil || !bytes.Equal(now, body) {
		t.Error("changed the file")
	}
	if keys, e := readReview(""); keys != nil || e != nil {
		t.Error("keys from nowhere", e)
	}
	// The file of the wallet opens much more, and has no place here.
	alone := walletSettingsFile(t, t.TempDir(), map[string]any{"currentKey": settings["currentKey"], "keys": settings["keys"]})
	for name, path := range map[string]string{"all of the wallet": r.WalletFile, "its keys": alone, "nothing": filepath.Join(r.Root, "none")} {
		if keys, e := readReview(path); keys != nil || e != errConfig {
			t.Error("accepted", name, e)
		}
	}
	whole := map[string]any{"purpose": got.Purpose, "currentKey": 2, "keys": got.Keys}
	for name, change := range map[string]any{"purpose": "wallet", "currentKey": 3, "keys": got.Keys[:0], "smtp": map[string]any{}} {
		changed := maps.Clone(whole)
		changed[name] = change
		if keys, e := readReview(walletSettingsFile(t, t.TempDir(), changed)); keys != nil || e == nil {
			t.Error("accepted another", name)
		}
	}
	checkLocal(t, os.Chmod(r.ReviewFile, 0644))
	if _, e := readReview(r.ReviewFile); e != errConfig {
		t.Error("read a public file", e)
	}
}

func TestReviewKeyCommand(t *testing.T) {
	r := runtimeFixture(t)
	settings := reviewSettings(t, &r)
	checkLocal(t, os.Remove(r.ReviewFile))
	key := func(version int, size int) map[string]any {
		return map[string]any{"version": version, "secret": bytes.Repeat([]byte{7}, size)}
	}
	for name, change := range map[string]func(*Runtime){
		"a remote database": func(r *Runtime) { r.DatabaseFile = "/srv/db" }, "no source": func(r *Runtime) { r.WalletFile = "" }, "a lost source": func(r *Runtime) { r.WalletFile = r.Root },
		"no target": func(r *Runtime) { r.ReviewFile = "" }, "a relative target": func(r *Runtime) { r.ReviewFile = "review.json" }, "an operator": func(r *Runtime) { r.Operator = "someone" },
		"no current key": func(r *Runtime) {
			r.WalletFile = walletSettingsFile(t, t.TempDir(), map[string]any{"currentKey": 3, "keys": settings["keys"]})
		},
		"a short key": func(r *Runtime) {
			r.WalletFile = walletSettingsFile(t, t.TempDir(), map[string]any{"currentKey": 1, "keys": []any{key(1, 16)}})
		},
		"a key twice": func(r *Runtime) {
			r.WalletFile = walletSettingsFile(t, t.TempDir(), map[string]any{"currentKey": 1, "keys": []any{key(1, 32), key(1, 32)}})
		},
	} {
		bad := r
		change(&bad)
		if err := bad.deriveReview(nil); err != errConfig {
			t.Error("accepted", name, err)
		}
		if _, err := os.Stat(r.ReviewFile); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("wrote a file for", name)
		}
	}
	for _, action := range []string{"migrate", "seed", "platform", "wallet", "worker", walletDocuments, walletChannels, walletRekey} {
		bad := Runtime{Root: r.Root, Action: action, ReviewFile: r.ReviewFile, PlatformAddr: r.PlatformAddr, PlatformOrigin: r.PlatformOrigin, WalletAddr: "127.0.0.1:8082", WalletOrigin: walletSite}
		if action == "worker" {
			bad.Market = "multi"
		}
		if action == walletDocuments || action == walletChannels || action == walletRekey {
			bad.WalletFile = r.WalletFile
		}
		if bad.valid(nil) {
			t.Error("the keys of the console with", action)
		}
		if bad.ReviewFile = ""; !bad.valid(nil) {
			t.Error("refused", action)
		}
		if bad.ApproveUnviewed = true; bad.valid(nil) {
			t.Error("approvals with", action)
		}
	}
	// Whoever cannot open an application has nothing to approve.
	console := Runtime{Root: r.Root, Action: "ops", OpsAddr: r.OpsAddr, OpsOrigin: r.OpsOrigin, ApproveUnviewed: true}
	if console.valid(nil) {
		t.Error("approvals without keys")
	}
	if console.ReviewFile = r.ReviewFile; !console.valid(nil) {
		t.Error("refused the switch")
	}
	r.ApproveUnviewed = true
	if r.valid(nil) {
		t.Error("approvals while making the keys")
	}
}

// Without the keys the console starts and says so once. A wrong file stops it.
func TestReviewKeysReachTheConsole(t *testing.T) {
	r, d := runtimeFixture(t), &runtimeTrial{}
	deps := d.dependencies()
	for _, action := range []string{"migrate", "seed"} {
		r.Action = action
		checkLocal(t, r.start(t.Context(), deps, nil))
	}
	ephemeralCert(t, r.Root)
	reviewSettings(t, &r)
	path := r.ReviewFile
	r.WalletFile = ""
	var got *postgres.ReviewKeys
	var unviewed bool
	served := 0
	deps.serve = func(_ context.Context, cfg persistentConfig, _ localCluster) error {
		served++
		got, unviewed = cfg.reviewer, cfg.unviewed
		return nil
	}
	for i, action := range []string{"ops", "serve"} {
		r.Action, r.Market = action, map[string]string{"serve": "multi"}[action]
		r.ReviewFile, r.ApproveUnviewed = path, true
		if r.start(t.Context(), deps, nil) != nil || got == nil || !unviewed || served != 4*i+1 {
			t.Error("the switch is lost", action, served)
		}
		r.ApproveUnviewed = false
		if r.start(t.Context(), deps, nil) != nil || got == nil || unviewed || served != 4*i+2 {
			t.Error("the keys are lost", action, served)
		}
		if r.ReviewFile = ""; r.start(t.Context(), deps, nil) != nil || got != nil || served != 4*i+3 {
			t.Error("does not start without keys", action, served)
		}
		if r.ReviewFile = filepath.Join(r.Root, "users.json"); r.start(t.Context(), deps, nil) != errConfig || served != 4*i+3 {
			t.Error("started with a wrong file", action, served)
		}
		served++
	}
	out := logged(t)
	cfg := persistentExample(t)
	for action, warned := range map[string]int{"ops": 1, "platform": 0, "worker": 0} {
		out.Reset()
		cfg.Action = action
		_, err := newPersistentService(cfg, localCluster{})
		checkLocal(t, err)
		if strings.Count(out.String(), "开户复核密钥") != warned {
			t.Error(action, out)
		}
	}
	cfg.Action = "ops"
	var err error
	cfg.reviewer, err = readReview(path)
	checkLocal(t, err)
	out.Reset()
	if _, err = newPersistentService(cfg, localCluster{}); err != nil || out.Len() != 0 {
		t.Error("speaks of keys that are there", err, out)
	}
	for _, open := range []bool{false, true} {
		out.Reset()
		cfg.unviewed = open
		x, err := newPersistentService(cfg, localCluster{})
		checkLocal(t, err)
		if strings.Contains(out.String(), "未核对附件即可通过") != open || reflect.ValueOf(x.ops).Elem().FieldByName("reviews").FieldByName("unviewed").Bool() != open {
			t.Error("approves without the documents", !open, out)
		}
	}
}
