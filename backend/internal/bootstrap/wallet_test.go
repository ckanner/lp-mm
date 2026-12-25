package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/common/ut"

	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

const walletSite = "https://wallet.localhost:5175"

// walletSettings are complete. The secrets are made here, for this run only.
func walletSettings(t *testing.T) (settings map[string]any, dir string) {
	t.Helper()
	dir = t.TempDir()
	ephemeralCert(t, dir)
	return map[string]any{
		"currentKey": 2, "keys": []any{map[string]any{"version": 1, "secret": bytes.Repeat([]byte{1}, 32)}, map[string]any{"version": 2, "secret": bytes.Repeat([]byte{2}, 32)}},
		"supportEmail": "help@example.test",
		"smtp": map[string]any{"host": "mail.example.test", "port": 465, "security": "tls", "username": "sender", "password": "canary", "sender": "no-reply@example.test", "senderName": "Sample",
			"authorityFile": filepath.Join(dir, "crt")},
		"documents": map[string]any{"endpoint": "https://documents.example.test", "region": "sample-region", "accessKey": "an identity", "secretKey": "canary", "authorityFile": filepath.Join(dir, "crt")},
		"scanner":   map[string]any{"address": "scanner.example.test:3310", "authorityFile": filepath.Join(dir, "crt")},
	}, dir
}

func walletSettingsFile(t *testing.T, dir string, settings any) string {
	t.Helper()
	body, err := json.Marshal(settings)
	checkLocal(t, err)
	path := filepath.Join(dir, "wallet.json")
	checkLocal(t, os.WriteFile(path, body, 0600))
	return path
}

func logged(t *testing.T) *bytes.Buffer {
	t.Helper()
	out, before := new(bytes.Buffer), slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(out, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	return out
}

func TestWalletFile(t *testing.T) {
	if got, err := readWallet("", walletSite); got != nil || err != nil {
		t.Fatal("a wallet without a file", err)
	}
	settings, dir := walletSettings(t)
	got, err := readWallet(walletSettingsFile(t, dir, settings), walletSite)
	if err != nil || got.vault == nil || got.sender == nil || got.letters == nil || got.files == nil || got.scanner == nil {
		t.Fatal("refused a complete file", err)
	}
	// The texts of the contract, with the site and the address of this one.
	if got.letters.Origin != walletSite || got.letters.Support != "help@example.test" || got.letters.Brand == "" {
		t.Error("wrong letters")
	}
	// The pages of the site itself, so a link never opens one that is not there.
	if p := got.letters.Pages; p["VERIFY_BENEFICIARY"] != "/recipients" || p["RECOVERY"] != "/recovery" {
		t.Error("wrong pages", p)
	}
	for _, locale := range []string{"zh-CN", "en-US"} {
		subject, body := got.letters.Text(locale, "mail.verifyEmail.subject"), got.letters.Text(locale, "mail.verifyEmail.body")
		if subject == "" || !strings.Contains(body, "{link}") || !strings.Contains(body, "{minutes}") {
			t.Error("missing text", locale)
		}
	}
	part := func(name string) func(string, any) func(map[string]any) {
		return func(key string, value any) func(map[string]any) {
			return func(s map[string]any) {
				m := maps.Clone(s[name].(map[string]any))
				m[key] = value
				s[name] = m
			}
		}
	}
	mail, files, scanner := part("smtp"), part("documents"), part("scanner")
	empty := filepath.Join(dir, "empty")
	checkLocal(t, os.WriteFile(empty, nil, 0600))
	for name, change := range map[string]func(map[string]any){
		"unknown field": func(s map[string]any) { s["fallback"] = true }, "no keys": func(s map[string]any) { delete(s, "keys") }, "another current key": func(s map[string]any) { s["currentKey"] = 3 },
		"one key twice": func(s map[string]any) { s["keys"] = append(s["keys"].([]any), s["keys"].([]any)[1]) },
		"short key":     func(s map[string]any) { s["keys"] = []any{map[string]any{"version": 2, "secret": []byte("short")}} },
		"no support":    func(s map[string]any) { delete(s, "supportEmail") }, "plain text": mail("security", "none"), "no password": mail("password", ""),
		"relative authority": mail("authorityFile", "crt"), "missing authority": mail("authorityFile", filepath.Join(dir, "none")), "empty authority": mail("authorityFile", empty),
		// A store that is not complete is no reason to go on without one.
		"store without TLS": files("endpoint", "http://documents.example.test"), "no secret": files("secretKey", ""), "store with another authority": files("authorityFile", empty),
		"unknown store field": files("skipScan", true), "scanner without a port": scanner("address", "scanner.example.test"), "scanner with another authority": scanner("authorityFile", empty),
		"unknown scanner field": scanner("optional", true),
	} {
		changed := maps.Clone(settings)
		change(changed)
		if got, err := readWallet(walletSettingsFile(t, dir, changed), walletSite); got != nil || err != errConfig {
			t.Error("accepted", name, err)
		}
	}
	path := walletSettingsFile(t, dir, settings)
	if _, err = readWallet(path, "http://wallet.localhost"); err != errConfig {
		t.Error("links without TLS", err)
	}
	checkLocal(t, os.Chmod(path, 0644))
	if _, err = readWallet(path, walletSite); err != errConfig {
		t.Error("read a public file", err)
	}
	checkLocal(t, os.Chmod(path, 0600))
	checkLocal(t, os.WriteFile(empty, []byte("{} {}"), 0600))
	if _, err = readWallet(empty, walletSite); err != errConfig {
		t.Error("read two values", err)
	}
	// Without a mail server the keys still work. Its certificate may be a public one.
	files("authorityFile", "")(settings)
	if got, err = readWallet(walletSettingsFile(t, dir, settings), walletSite); err != nil || got.files == nil {
		t.Error("a public certificate", err)
	}
	delete(settings, "smtp")
	delete(settings, "documents")
	delete(settings, "scanner")
	if got, err = readWallet(walletSettingsFile(t, dir, settings), walletSite); err != nil || got.vault == nil || got.sender != nil || got.letters != nil || got.files != nil || got.scanner != nil {
		t.Error("keys alone", err)
	}
}

func TestWalletAccounts(t *testing.T) {
	out := logged(t)
	settings, dir := walletSettings(t)
	full, err := readWallet(walletSettingsFile(t, dir, settings), walletSite)
	checkLocal(t, err)
	service, courier, err := walletAccounts(full, localCluster{})
	checkLocal(t, err)
	if service.Store == nil || service.Hasher == nil || service.Letters != full.letters || !service.Rules.Valid() || service.Step != walletStep || service.Wait == nil || service.Now == nil {
		t.Error("incomplete service")
	}
	if courier == nil || courier.Outbox == nil || courier.Sender != full.sender || courier.Idle <= 0 || courier.Wait == nil || courier.Timeout >= mailLease || out.Len() != 0 {
		t.Fatal("incomplete courier", out)
	}
	courier.Report("MAIL_TIMEOUT")
	if !strings.Contains(out.String(), "MAIL_TIMEOUT") {
		t.Error("a failure nobody sees")
	}
	out.Reset()
	if service, courier, err = walletAccounts(&walletSetup{vault: full.vault}, localCluster{}); err != nil || courier != nil || service.Letters != nil || !strings.Contains(out.String(), "发信服务器") {
		t.Error("no mail server", err, out)
	}
	if _, _, err = walletAccounts(&walletSetup{}, localCluster{}); err == nil {
		t.Error("accounts without keys")
	}
}

// Without the file the wallet starts, says so once and refuses its customers.
func TestWalletService(t *testing.T) {
	out := logged(t)
	settings, dir := walletSettings(t)
	full, err := readWallet(walletSettingsFile(t, dir, settings), walletSite)
	checkLocal(t, err)
	cfg := persistentExample(t)
	cfg.Action = "wallet"
	call := func(s persistentService) int {
		t.Helper()
		h, err := s.bindAPI(newListener(), id.Wallet, walletSite)
		checkLocal(t, err)
		return ut.PerformRequest(h.Engine, "GET", "/wallet/v1/session", nil, ut.Header{Key: "Host", Value: strings.TrimPrefix(walletSite, "https://")}).Code
	}
	s, err := newPersistentService(cfg, localCluster{})
	checkLocal(t, err)
	if s.accounts != nil || s.courier != nil || strings.Count(out.String(), "客户密钥") != 1 || call(s) != 503 {
		t.Error("serves customers without keys", out)
	}
	cfg.customers = full
	s, err = newPersistentService(cfg, localCluster{})
	checkLocal(t, err)
	if s.accounts == nil || s.courier == nil || call(s) != 401 || strings.Contains(out.String(), "canary") {
		t.Error("customers are not served")
	}
	cfg.customers = &walletSetup{}
	if _, err = newPersistentService(cfg, localCluster{}); err == nil {
		t.Error("started without keys")
	}
	cfg.Action, cfg.customers = "platform", nil
	out.Reset()
	if s, err = newPersistentService(cfg, localCluster{}); err != nil || s.accounts != nil || out.Len() != 0 {
		t.Error("another process speaks of the wallet", err, out)
	}
}

// idleOutbox tells that the courier runs. It never has a letter.
type idleOutbox struct {
	walletauth.Outbox
	asked chan struct{}
}

func (o idleOutbox) Claim(context.Context) (walletauth.Job, walletauth.Claimed, error) {
	select {
	case o.asked <- struct{}{}:
	default:
	}
	return walletauth.Job{}, walletauth.Nothing, nil
}

func TestWalletCourierRuns(t *testing.T) {
	cfg := persistentExample(t)
	cfg.Action = "wallet"
	outbox := idleOutbox{asked: make(chan struct{}, 1)}
	r := persistentService{localSites: testSites(t, &seedTrace{t: t}), courier: &walletauth.Courier{Outbox: outbox, Timeout: time.Second, Idle: time.Millisecond, Wait: walletauth.Pause}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- r.start(ctx, cfg, func(string, string) (net.Listener, error) { return newListener(), nil })
	}()
	select {
	case <-outbox.asked:
	case <-time.After(3 * time.Second):
		t.Error("nobody sends the letters")
	}
	cancel()
	checkLocal(t, <-done)
}

func TestWalletFileReachesTheService(t *testing.T) {
	d := &runtimeTrial{}
	r := runtimeFixture(t)
	r.WalletAddr, r.WalletOrigin = "127.0.0.1:8082", walletSite
	deps := d.dependencies()
	for _, action := range []string{"migrate", "seed"} {
		r.Action = action
		checkLocal(t, r.start(t.Context(), deps, nil))
	}
	ephemeralCert(t, r.Root)
	r.Action = "wallet"
	var got *walletSetup
	served := 0
	deps.serve = func(_ context.Context, cfg persistentConfig, _ localCluster) error {
		served++
		got = cfg.customers
		return nil
	}
	if checkLocal(t, r.start(t.Context(), deps, nil)); got != nil || served != 1 {
		t.Error("keys from nowhere")
	}
	settings, dir := walletSettings(t)
	r.WalletFile = walletSettingsFile(t, dir, settings)
	if checkLocal(t, r.start(t.Context(), deps, nil)); got == nil || got.sender == nil || served != 2 {
		t.Error("the file is lost")
	}
	r.WalletFile = filepath.Join(dir, "none")
	if err := r.start(t.Context(), deps, nil); err != errConfig || served != 2 {
		t.Error("started without its keys", err)
	}
	// No other process may hold the keys of the customers.
	for _, action := range []string{"platform", "ops", "migrate", "seed"} {
		if r.Action = action; r.valid(nil) {
			t.Error("customer keys given to", action)
		}
		file := r.WalletFile
		if r.WalletFile = ""; !r.valid(nil) {
			t.Error("refused", action)
		}
		r.WalletFile = file
	}
}
