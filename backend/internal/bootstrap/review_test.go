package bootstrap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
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
	var got *reviewer
	served := 0
	deps.serve = func(_ context.Context, cfg persistentConfig, _ localCluster) error {
		served++
		got = cfg.reviewer
		return nil
	}
	for i, action := range []string{"ops", "serve"} {
		r.Action, r.Market = action, map[string]string{"serve": "multi"}[action]
		r.ReviewFile = path
		if r.start(t.Context(), deps, nil) != nil || got == nil || served != 2*i+1 {
			t.Error("the keys are lost", action, served)
		}
		if r.ReviewFile = ""; r.start(t.Context(), deps, nil) != nil || got != nil || served != 2*i+2 {
			t.Error("does not start without keys", action, served)
		}
		if r.ReviewFile = filepath.Join(r.Root, "users.json"); r.start(t.Context(), deps, nil) != errConfig || served != 2*i+2 {
			t.Error("started with a wrong file", action, served)
		}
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
	x, err := newPersistentService(cfg, localCluster{})
	if err != nil || strings.Contains(out.String(), "开户复核密钥") || strings.Count(out.String(), "附件预览不可用") != 1 {
		t.Error("speaks of keys that are there", err, out)
	}
	// Nobody looks without a limit, and nobody approves what he cannot see.
	reviews := reflect.ValueOf(x.ops).Elem().FieldByName("reviews")
	if limits := reviews.FieldByName("Views"); limits.FieldByName("Hour").Int() != 60 || limits.FieldByName("Day").Int() != 200 || reviews.FieldByName("Preview").Bool() {
		t.Error("other limits", reviews)
	}
}

// drawer is a release directory. Its program answers with the prepared page.
func drawer(t *testing.T, page string) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n/bin/cat > /dev/null\nif [ \"$8\" != 20 ]; then echo words of its own >&2; exit 1; fi\n/bin/cat \"$2/page\"\n"
	checkLocal(t, errors.Join(os.Mkdir(filepath.Join(dir, "code"), 0o700), os.WriteFile(filepath.Join(dir, "code", "page"), []byte(page), 0o600), os.WriteFile(filepath.Join(dir, "lpmm-page"), []byte(script), 0o700)))
	list := fmt.Sprintf("%x  code/page\n%x  lpmm-page\n", sha256.Sum256([]byte(page)), sha256.Sum256([]byte(script)))
	checkLocal(t, os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(list), 0o600))
	return dir
}

// halved is black on the left and white on the right, like the page of the check.
var halved = "{\"Width\":4,\"Height\":2,\"Pages\":1}\n" + strings.Repeat("\x00\x00\x00\x00\x00\x00\xff\xff\xff\xff\xff\xff", 2)

// Documents are shown where all that it takes is there. In every other case the
// console says what is missing, and goes on without.
func TestPreviewOfDocuments(t *testing.T) {
	r := runtimeFixture(t)
	settings := reviewSettings(t, &r)
	keys, err := readReview(r.ReviewFile)
	checkLocal(t, err)
	if keys.files != nil {
		t.Error("a store that nobody named")
	}
	var file map[string]any
	body, err := os.ReadFile(r.ReviewFile)
	checkLocal(t, errors.Join(err, json.Unmarshal(body, &file)))
	file["documents"] = settings["documents"]
	whole, err := readReview(walletSettingsFile(t, t.TempDir(), file))
	checkLocal(t, err)
	broken := maps.Clone(settings["documents"].(map[string]any))
	broken["endpoint"] = "http://documents.example.test"
	file["documents"] = broken
	if got, e := readReview(walletSettingsFile(t, t.TempDir(), file)); got != nil || e != errConfig {
		t.Error("a store without TLS", e)
	}
	broken["endpoint"], broken["authorityFile"] = "https://documents.example.test", "crt"
	if got, e := readReview(walletSettingsFile(t, t.TempDir(), file)); got != nil || e != errConfig {
		t.Error("a store with an odd authority", e)
	}
	altered := drawer(t, halved)
	checkLocal(t, os.WriteFile(filepath.Join(altered, "code", "page"), []byte(halved+" "), 0o600))
	out := logged(t)
	for name, c := range map[string]struct {
		who   *reviewer
		terms ReviewTerms
		says  string
	}{
		"complete":          {whole, ReviewTerms{PreviewDir: drawer(t, halved), ViewsPerHour: 5, ViewsPerDay: 9}, ""},
		"no store":          {keys, ReviewTerms{PreviewDir: drawer(t, halved)}, "未配置附件存储"},
		"no program":        {whole, ReviewTerms{}, "未指定转换程序目录"},
		"another program":   {whole, ReviewTerms{PreviewDir: altered}, "the files are not those of the release"},
		"no page":           {whole, ReviewTerms{PreviewDir: drawer(t, halved), PreviewPages: 5}, "检查用的一页：STOPPED"},
		"another page":      {whole, ReviewTerms{PreviewDir: drawer(t, strings.ReplaceAll(halved, "\xff", "\x00"))}, "looks wrong"},
		"no keys, and said": {nil, ReviewTerms{PreviewDir: drawer(t, halved)}, "开户复核密钥"},
	} {
		out.Reset()
		console := postgres.New(nil)
		viewer := openReview(console, c.who, c.terms)
		reviews := reflect.ValueOf(console).Elem().FieldByName("reviews")
		if reviews.FieldByName("Preview").Bool() != (c.says == "") || !strings.Contains(out.String(), c.says) || (c.says == "") != (out.Len() == 0) || strings.Count(out.String(), "\n") > 1 || strings.Contains(out.String(), "words of its own") {
			t.Error(name, out)
		}
		if want := c.terms.views(); reviews.FieldByName("Views").FieldByName("Hour").Int() != want.Hour || reviews.FieldByName("Views").FieldByName("Day").Int() != want.Day {
			t.Error(name, "other limits")
		}
		// One at a time, and all of it within the time of a request.
		if viewer.Entity != issuer || cap(viewer.Turn) != 1 || viewer.Wait <= 0 || viewer.Timeout <= 0 || viewer.Wait+viewer.Timeout > 7*time.Second || viewer.Now == nil {
			t.Error(name, "another viewer")
		}
		if c.who != nil && viewer.Files != c.who.files {
			t.Error(name, "another store")
		}
	}
	if got := (ReviewTerms{ViewsPerHour: 5, ViewsPerDay: 9}).views(); got != (kyc.ViewRules{Hour: 5, Day: 9}) {
		t.Error("other limits", got)
	}
}

// What the viewer reports names the look and the code only. The record of a page
// goes to the database of the console.
func TestViewerOfTheConsole(t *testing.T) {
	broken := errors.New("broken")
	viewer := openReview(postgres.New(&fakeDatabase{start: broken}), nil, ReviewTerms{})
	if err := viewer.Shown(t.Context(), 9, 3); !errors.Is(err, broken) {
		t.Error("not on record", err)
	}
	out := logged(t)
	viewer.Report(t.Context(), "PREVIEW_FAILED", "look-1")
	if line := out.String(); !strings.Contains(line, "PREVIEW_FAILED") || !strings.Contains(line, "look-1") || strings.Count(line, "=") != 5 {
		t.Error(line)
	}
}

func TestReviewTerms(t *testing.T) {
	for name, c := range map[string]struct {
		terms ReviewTerms
		valid bool
	}{
		"complete":     {ReviewTerms{"/opt/preview", 100, 60, 10000}, true},
		"only limits":  {ReviewTerms{ViewsPerHour: 200}, true},
		"relative":     {ReviewTerms{PreviewDir: "preview"}, false},
		"not clean":    {ReviewTerms{PreviewDir: "/opt/../preview"}, false},
		"only pages":   {ReviewTerms{PreviewPages: 5}, false},
		"many pages":   {ReviewTerms{PreviewDir: "/opt/preview", PreviewPages: 101}, false},
		"no pages":     {ReviewTerms{PreviewDir: "/opt/preview", PreviewPages: -1}, false},
		"hour":         {ReviewTerms{ViewsPerHour: -1}, false},
		"day":          {ReviewTerms{ViewsPerHour: -9, ViewsPerDay: -1}, false},
		"hour and day": {ReviewTerms{ViewsPerHour: 201}, false},
		"too many":     {ReviewTerms{ViewsPerDay: 10001}, false},
	} {
		if c.terms.valid() != c.valid {
			t.Error(name)
		}
	}
	r := runtimeFixture(t)
	r.PreviewDir = "/opt/preview"
	for _, action := range []string{"ops", "serve", "platform", "wallet", "worker", "seed"} {
		if r.Action, r.Market = action, map[string]string{"serve": "multi", "worker": "multi"}[action]; r.valid(nil) != (action == "ops" || action == "serve") {
			t.Error("another process shows documents", action)
		}
	}
	r.Action, r.Market, r.PreviewPages = "ops", "", 101
	if r.valid(nil) {
		t.Error("terms that are not valid")
	}
}
