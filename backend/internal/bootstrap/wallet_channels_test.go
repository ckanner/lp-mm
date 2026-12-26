package bootstrap

import (
	"bytes"
	"context"
	"encoding/base64"
	"maps"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/adapters/sumsub"
	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
)

// channelSettings are those of the process that speaks to the provider. The token
// is made here and belongs to nobody.
func channelSettings(t *testing.T) (settings map[string]any, dir string) {
	t.Helper()
	settings, dir = walletSettings(t)
	delete(settings, "smtp")
	delete(settings, "scanner")
	part := func(b byte) string { return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{b}, 12)) }
	settings["facts"] = map[string]any{"currentKey": 2, "keys": []any{map[string]any{"version": 1, "secret": bytes.Repeat([]byte{3}, 32)}, map[string]any{"version": 2, "secret": bytes.Repeat([]byte{4}, 32)}}}
	settings["kyc"] = map[string]any{"environment": "sandbox", "token": "sbx:" + part(5) + "." + part(6), "secret": "canary-" + part(7), "level": "sample-level", "webhooks": []string{"canary-" + part(8)}}
	return settings, dir
}

func TestWalletChannelsFile(t *testing.T) {
	settings, dir := channelSettings(t)
	got, err := readWallet(walletSettingsFile(t, dir, settings), walletSite)
	if err != nil || got.channel == nil || got.channel.provider == nil || got.channel.sealer == nil || got.channel.environment != "sandbox" || got.channel.account().Level != "sample-level" {
		t.Fatal("refused a complete file", err)
	}
	change := func(section, key string, value any) func(map[string]any) {
		return func(s map[string]any) {
			m := maps.Clone(s[section].(map[string]any))
			m[key] = value
			s[section] = m
		}
	}
	token := settings["kyc"].(map[string]any)["token"].(string)
	for name, change := range map[string]func(map[string]any){
		"account without keys": func(s map[string]any) { delete(s, "facts") }, "keys without an account": func(s map[string]any) { delete(s, "kyc") },
		"unknown field": change("kyc", "simulate", true), "no environment": change("kyc", "environment", ""), "another environment": change("kyc", "environment", "test"),
		"sandbox token in production": change("kyc", "environment", "production"), "production token in the sandbox": change("kyc", "token", "prd:"+strings.TrimPrefix(token, "sbx:")),
		"no token": change("kyc", "token", ""), "no secret": change("kyc", "secret", ""), "no level": change("kyc", "level", ""), "level that no request can keep": change("kyc", "level", strings.Repeat("x", 513)), "empty webhook secret": change("kyc", "webhooks", []string{""}),
		"no current key": change("facts", "currentKey", 3), "short key": change("facts", "keys", []any{map[string]any{"version": 2, "secret": []byte("short")}}),
		"key of the customers": func(s map[string]any) {
			own := s["keys"].([]any)[0].(map[string]any)["secret"]
			change("facts", "keys", []any{map[string]any{"version": 2, "secret": own}})(s)
		},
		"older key of the customers": func(s map[string]any) {
			own := s["keys"].([]any)
			own = own[len(own)-1:]
			change("facts", "keys", []any{map[string]any{"version": 1, "secret": own[0].(map[string]any)["secret"]}, map[string]any{"version": 2, "secret": bytes.Repeat([]byte{4}, 32)}})(s)
		},
	} {
		changed := maps.Clone(settings)
		change(changed)
		if got, err := readWallet(walletSettingsFile(t, dir, changed), walletSite); got != nil || err != errConfig {
			t.Error("accepted", name, err)
		}
	}
	// Each file fits one process, and the account at the provider lies with one only.
	idle, whole := &walletSetup{vault: got.vault}, got
	lost := &walletSetup{vault: got.vault, channel: got.channel}
	papers := &walletSetup{vault: got.vault, files: got.files}
	for name, c := range map[string]struct {
		in     *walletSetup
		action string
		want   bool
	}{
		"no file": {nil, "platform", true}, "wallet": {papers, "wallet", true}, "wallet with an account": {whole, "wallet", false},
		"documents": {papers, walletDocuments, true}, "documents without a store": {idle, walletDocuments, false}, "documents with an account": {whole, walletDocuments, false},
		"channels": {whole, walletChannels, true}, "channels without an account": {idle, walletChannels, true}, "channels without a store": {lost, walletChannels, false},
	} {
		if c.in.fits(c.action) != c.want {
			t.Error(name)
		}
	}
}

func TestHandoff(t *testing.T) {
	out := logged(t)
	settings, dir := channelSettings(t)
	full, err := readWallet(walletSettingsFile(t, dir, settings), walletSite)
	checkLocal(t, err)
	h, err := newHandoff(full, localCluster{})
	checkLocal(t, err)
	if h.Entity != issuer || h.Registry == nil || h.Files != full.files || h.Provider != full.channel.provider || h.Mark == nil || h.Now == nil || h.Wait == nil || h.Idle <= 0 || h.Timeout <= channelLease || out.Len() != 0 {
		t.Error("incomplete", out)
	}
	if other, _ := newHandoff(full, localCluster{}); other.Worker == h.Worker || !strings.HasPrefix(h.Worker, "wallet-channels-") {
		t.Error("two processes with one name", h.Worker)
	}
	h.Report("CREDENTIALS")
	channelAlarm(t.Context(), inbox.Incident{Kind: inbox.NeedsPerson, Subject: "kyc:sumsub:A1:2", Source: inbox.Source{Channel: inbox.Query, Reference: "number-of-the-provider"}})
	if text := out.String(); !strings.Contains(text, "CREDENTIALS") || !strings.Contains(text, "kyc:sumsub:A1:2") || strings.Contains(text, "number-of-the-provider") || strings.Contains(text, "canary") {
		t.Error("a failure nobody sees, or too much", text)
	}
	// Without an account nothing answers in its place.
	if in, out := full.channel.place(), (*walletChannel)(nil).place(); in == "" || in != full.channel.environment || out != "UNCONFIGURED" {
		t.Error("the state of another environment", in, out)
	}
	out.Reset()
	h, err = newHandoff(&walletSetup{vault: full.vault, files: full.files}, localCluster{trading: &fakeDatabase{t: t, start: errStep}})
	if err != nil || h.Provider != nil || h.Registry != nil || h.Files != nil || h.Mark == nil || strings.Count(out.String(), kyc.Unconfigured) != 1 {
		t.Error("speaks to somebody", err, out)
	}
	if err = h.Mark(t.Context(), kyc.Health{Status: "UNKNOWN", Code: kyc.Unconfigured}); err == nil {
		t.Error("a mark that nobody stored", err)
	}
	for name, in := range map[string]*walletSetup{"keys": {}, "place": {vault: full.vault, channel: &walletChannel{provider: full.channel.provider, sealer: full.channel.sealer}}} {
		if _, err = newHandoff(in, localCluster{}); err == nil {
			t.Error("without its", name)
		}
	}
	cfg := persistentConfig{Action: walletChannels, customers: &walletSetup{}}
	if err = persistentRun(t.Context(), cfg, localCluster{}); err == nil {
		t.Error("runs without keys")
	}
	// It needs no market, no listener and no certificate, and ends with its context.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cfg.customers = full
	checkLocal(t, persistentRun(ctx, cfg, localCluster{}))
	if sumsub.Provider != "sumsub" {
		t.Error("another name in the database")
	}
}

func TestWalletChannelsProcess(t *testing.T) {
	d := &runtimeTrial{}
	r := runtimeFixture(t)
	r.WalletAddr, r.WalletOrigin = "127.0.0.1:8082", walletSite
	deps := d.dependencies()
	for _, action := range []string{"migrate", "seed"} {
		r.Action = action
		checkLocal(t, r.start(t.Context(), deps, nil))
	}
	var got *walletSetup
	served := 0
	deps.serve = func(_ context.Context, cfg persistentConfig, _ localCluster) error {
		served++
		got = cfg.customers
		return nil
	}
	r.Action = walletChannels
	if r.valid(nil) {
		t.Error("runs without a file")
	}
	settings, dir := channelSettings(t)
	r.WalletFile = walletSettingsFile(t, dir, settings)
	if checkLocal(t, r.start(t.Context(), deps, nil)); got == nil || got.channel == nil || got.files == nil || served != 1 {
		t.Error("the file is lost")
	}
	// The other processes never get the account at the provider.
	ephemeralCert(t, r.Root)
	for _, action := range []string{"wallet", walletDocuments} {
		if r.Action = action; r.start(t.Context(), deps, nil) != errConfig || served != 1 {
			t.Error("account given to", action)
		}
	}
	r.Action = walletChannels
	delete(settings, "documents")
	r.WalletFile = walletSettingsFile(t, dir, settings)
	if err := r.start(t.Context(), deps, nil); err != errConfig || served != 1 {
		t.Error("started without the documents", err)
	}
	delete(settings, "kyc")
	delete(settings, "facts")
	r.WalletFile = walletSettingsFile(t, dir, settings)
	if checkLocal(t, r.start(t.Context(), deps, nil)); got.channel != nil || served != 2 {
		t.Error("an account from nowhere")
	}
	r.WalletFile = filepath.Join(dir, "none")
	if err := r.start(t.Context(), deps, nil); err != errConfig || served != 2 {
		t.Error("started without its file", err)
	}
}
