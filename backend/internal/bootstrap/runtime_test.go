package bootstrap

import (
	"crypto/tls"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudwego/hertz/pkg/common/hlog"
)

func TestRuntimeOptions(t *testing.T) {
	r := runtimeFixture(t)
	t.Cleanup(func() { hlog.SetOutput(os.Stderr) })
	if (Runtime{}).Start(t.Context()) != errConfig {
		t.Fatal("zero options accepted")
	}
	if !r.valid([]string{"HOME=/home"}) || r.valid([]string{"PGSERVICE=test"}) {
		t.Fatal("environment guard")
	}
	r.Action = "load"
	if r.valid(nil) {
		t.Fatal("unexpected service")
	}
	r.Action = "seed"
	r.DatabaseFile = filepath.Join(r.Root, "postgres.conf")
	if r.valid(nil) {
		t.Fatal("initialized remote cluster")
	}
	r.Action, r.Market = "worker", "multi"
	if !r.valid(nil) || r.start(t.Context(), runtimeDeps{}, nil) != errConfig {
		t.Fatal("missing remote declaration")
	}
	r.Action, r.Market = "platform", ""
	r.PlatformAddr = "10.20.30.40:54321"
	for _, ip := range []string{"", "invalid", "10.20.30.41/24", "127.0.0.1", "0.0.0.0", "203.0.113.4", "::ffff:10.20.30.41", "fd00::1%en0"} {
		r.PlatformProxy = ip
		if r.valid(nil) {
			t.Error("untrusted proxy", ip)
		}
	}
	if !validProxy("127.0.0.1:8080", "127.0.0.1") || !validProxy("[fd00::2]:8080", "fd00::1") {
		t.Fatal("valid proxy disabled")
	}
	r.PlatformProxy = "10.20.30.41"
	if !r.valid(nil) {
		t.Fatal("private address should work in remote mode")
	}
	r.DatabaseFile = ""
	if r.valid(nil) {
		t.Fatal("private address exposed locally")
	}
	// The wallet is judged by its own address alone.
	r.Action, r.WalletAddr, r.WalletOrigin = "wallet", "127.0.0.1:8082", "https://wallet.localhost:5175"
	if !r.valid(nil) {
		t.Fatal("wallet refused")
	}
	r.WalletProxy = "203.0.113.4"
	if r.valid(nil) {
		t.Fatal("wallet accepted an untrusted proxy")
	}
	r.WalletProxy, r.WalletAddr = "", "0.0.0.0:8082"
	if r.valid(nil) {
		t.Fatal("wallet exposed")
	}
	for _, a := range []string{"127.0.0.1:0", "0.0.0.0:443", "8.8.8.8:443", "[::]:443"} {
		if validSite(a, "https://platform.test", true) {
			t.Error("invalid binding", a)
		}
	}
	for _, o := range []string{"http://ops.localhost", "https://ops.localhost/", "https://x@y", "https://x?y", "https://"} {
		if validSite("127.0.0.1:8080", o, true) {
			t.Error("invalid origin", o)
		}
	}
	r.Action = "migrate"
	cfg, err := r.connection()
	checkLocal(t, err)
	if cfg.ConnConfig.Host != r.Root || cfg.ConnConfig.User != "lpmm_test" || cfg.ConnConfig.Port != 59871 || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("not confined")
	}
}

func TestRuntimeDatabaseFile(t *testing.T) {
	r := runtimeFixture(t)
	ephemeralCert(t, r.Root)
	r.Action = "ops"
	r.DatabaseFile = filepath.Join(r.Root, "profile")
	rootcert := url.QueryEscape(filepath.Join(r.Root, "crt"))
	prefix := "postgres://lpmm_app@127.0.0.1:5432/postgres?sslmode=verify-full&sslrootcert="
	good := prefix + rootcert
	key := url.QueryEscape(filepath.Join(r.Root, "key"))
	for _, v := range []string{good, good + "&sslcert=" + rootcert + "&sslkey=" + key} {
		checkLocal(t, os.WriteFile(r.DatabaseFile, []byte(v), 0600))
		cfg, err := r.connection()
		checkLocal(t, err)
		c := cfg.ConnConfig
		if c.TLSConfig == nil || c.TLSConfig.InsecureSkipVerify || c.TLSConfig.ServerName != "127.0.0.1" || c.TLSConfig.MinVersion != tls.VersionTLS13 || len(c.Fallbacks) != 0 {
			t.Fatal("remote TLS policy")
		}
	}
	for _, v := range []string{good + "&host=/tmp", good + "&sslmode=verify-full", good + "&sslcert=" + rootcert,
		strings.Replace(good, "verify-full", "disable", 1), strings.Replace(good, "lpmm_app", "lpmm_test", 1), strings.Replace(good, "127.0.0.1", "1.1.1.1", 1),
		prefix + "missing", prefix + "/directory/not/a/cert", "postgres://lpmm_app@localhost/postgres",
	} {
		checkLocal(t, os.WriteFile(r.DatabaseFile, []byte(v), 0600))
		if _, err := r.connection(); err == nil {
			t.Fatal("invalid database configuration")
		}
	}
	checkLocal(t, os.WriteFile(r.DatabaseFile, []byte(good), 0600))
	checkLocal(t, os.Chmod(r.DatabaseFile, 0644))
	if _, err := r.connection(); err == nil {
		t.Fatal("world readable connection file")
	}
}
