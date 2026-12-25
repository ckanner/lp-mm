package bootstrap

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
)

// Without a store nothing is accepted. Neither memory nor a local directory
// stands in for it.
func TestWalletApplications(t *testing.T) {
	out := logged(t)
	settings, dir := walletSettings(t)
	full, err := readWallet(walletSettingsFile(t, dir, settings), walletSite)
	checkLocal(t, err)
	service, err := walletApplications(full, localCluster{})
	checkLocal(t, err)
	if service.Store == nil || service.Matrix == nil || service.Files != full.files || service.Entity != issuer || service.Banking || out.Len() != 0 {
		t.Error("incomplete service", out)
	}
	service.Report("DOCUMENT_STORE_DENIED")
	if !strings.Contains(out.String(), "DOCUMENT_STORE_DENIED") {
		t.Error("a failure nobody sees")
	}
	out.Reset()
	service, err = walletApplications(&walletSetup{vault: full.vault}, localCluster{})
	if err != nil || service.Files != nil || strings.Count(out.String(), "附件存储") != 1 {
		t.Error("no store", err, out)
	}
	in := kyc.Upload{Document: kyc.Document{Slot: "passport"}, ID: "00000000-0000-4000-8000-000000000001", MediaType: "image/png"}
	if err = service.Expects(kyc.Customer{Verified: true}, in); err == nil || !strings.Contains(err.Error(), "UPLOADS_CLOSED") {
		t.Error("accepts a document without a store", err)
	}
	if _, err = walletApplications(&walletSetup{}, localCluster{}); err == nil {
		t.Error("applications without keys")
	}
}

func TestChecker(t *testing.T) {
	out := logged(t)
	settings, dir := walletSettings(t)
	full, err := readWallet(walletSettingsFile(t, dir, settings), walletSite)
	checkLocal(t, err)
	c, err := newChecker(full, localCluster{})
	checkLocal(t, err)
	if c.Desk == nil || c.Files != full.files || c.Scanner != full.scanner || c.Entity != issuer || c.Timeout <= 0 || c.Idle <= 0 || c.Now == nil || c.Wait == nil || out.Len() != 0 {
		t.Error("incomplete checker", out)
	}
	c.Report("DOCUMENT_DAMAGED")
	if !strings.Contains(out.String(), "DOCUMENT_DAMAGED") {
		t.Error("a failure nobody sees")
	}
	out.Reset()
	if c, err = newChecker(&walletSetup{vault: full.vault, files: full.files}, localCluster{}); err != nil || c.Scanner != nil || !strings.Contains(out.String(), "隔离区") {
		t.Error("no scanner", err, out)
	}
	cfg := persistentConfig{Action: walletDocuments, customers: &walletSetup{}}
	if err = persistentRun(t.Context(), cfg, localCluster{}); err == nil {
		t.Error("a checker without keys")
	}
	// It needs no market, no listener and no certificate, and ends with its context.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cfg.customers = full
	checkLocal(t, persistentRun(ctx, cfg, localCluster{}))
}

func TestWalletDocumentsProcess(t *testing.T) {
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
	r.Action = walletDocuments
	if r.valid(nil) {
		t.Error("runs without a file")
	}
	settings, dir := walletSettings(t)
	r.WalletFile = walletSettingsFile(t, dir, settings)
	if checkLocal(t, r.start(t.Context(), deps, nil)); got == nil || got.files == nil || got.scanner == nil || served != 1 {
		t.Error("the file is lost")
	}
	wrong := maps.Clone(settings)
	wrong["tokenContracts"] = map[string]any{"TRC20": "T"}
	r.WalletFile = walletSettingsFile(t, dir, wrong)
	if err := r.start(t.Context(), deps, nil); !errors.Is(err, errConfig) || !strings.Contains(err.Error(), "tokenContracts.TRC20 ") || served != 1 {
		t.Error("the start does not name the contract", err)
	}
	delete(settings, "scanner")
	r.WalletFile = walletSettingsFile(t, dir, settings)
	if checkLocal(t, r.start(t.Context(), deps, nil)); got.scanner != nil || served != 2 {
		t.Error("a scanner from nowhere")
	}
	delete(settings, "documents")
	r.WalletFile = walletSettingsFile(t, dir, settings)
	if err := r.start(t.Context(), deps, nil); err != errConfig || served != 2 {
		t.Error("started without a store", err)
	}
	r.WalletFile = filepath.Join(dir, "none")
	if err := r.start(t.Context(), deps, nil); err != errConfig || served != 2 {
		t.Error("started without its file", err)
	}
}
