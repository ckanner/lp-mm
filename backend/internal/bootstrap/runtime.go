package bootstrap

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cloudwego/hertz/pkg/common/hlog"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
)

var (
	errRuntime = errors.New("常驻服务未启动，请核对独立数据库、版本、初始化文件及运行权限")
	errConfig  = errors.New("常驻配置无效，请核对操作、私有目录、服务地址或数据库配置")
	errLeader  = errors.New("当前已有任务进程，或数据库租约中断")
)

// Runtime describes one process. No implicit database address, sample account
// or credential fallback is available to a service that cannot reach its DB.
type Runtime struct {
	Market, TestnetFile                   string
	Root, Action, DatabaseFile, Merchant  string
	PlatformAddr, OpsAddr                 string
	PlatformOrigin, OpsOrigin             string
	PlatformProxy, OpsProxy               string
	WalletAddr, WalletOrigin, WalletProxy string
	WalletFile, Operator, Reference       string
	ReviewFile                            string
	ApproveUnviewed                       bool
}

type persistentConfig struct {
	customers                                        *walletSetup
	reviewer                                         *postgres.ReviewKeys
	unviewed                                         bool
	notices                                          riskListener
	Market                                           string
	Sandbox                                          testnetVenue
	Testnet                                          *testnetTerms
	Pin                                              pinGeneration
	ready                                            func() error
	Action, Root, Merchant                           string
	AuthKey, BankKey                                 []byte
	Writer                                           string
	SeedTime                                         time.Time
	Cert                                             tls.Certificate
	PlatformAddr, OpsAddr, PlatformOrigin, OpsOrigin string
	PlatformProxy, OpsProxy                          string
	WalletAddr, WalletOrigin, WalletProxy            string
	enabled                                          features
}

type runtimeImport func(context.Context, persistentConfig, postgres.Beginner) error

type runtimeDeps struct {
	pool          poolMaker
	seed, onboard runtimeImport
	serve         func(context.Context, persistentConfig, localCluster) error
	enabled       features
}

func (r Runtime) Start(ctx context.Context) error {
	hlog.SetOutput(io.Discard)
	// Every action refuses a malformed switch, also those that ignore it.
	enabled, err := readFeatures(os.Environ())
	if err != nil {
		return err
	}
	if r.Action == "platform" || r.Action == "serve" {
		enabled.announce()
	}
	if strings.HasPrefix(r.Action, "receipt-") {
		return r.receipt(ctx, os.Environ(), os.Stdin, os.Stdout, localPool)
	}
	if r.Action == walletReviewKeys {
		return r.deriveReview(os.Environ())
	}
	if r.Action == walletRekey {
		return r.rekey(ctx, os.Environ(), os.Stdout, localPool)
	}
	return r.start(ctx, runtimeDeps{pool: localPool, seed: persistentSeed, onboard: persistentOnboard, serve: persistentRun, enabled: enabled}, os.Environ())
}

func (r Runtime) start(ctx context.Context, deps runtimeDeps, env []string) error {
	if r.Market == synthetic && !syntheticMode() {
		return errSimulation
	}
	if !r.valid(env) {
		return errConfig
	}
	cfg, err := r.connection()
	if err != nil {
		return errConfig
	}
	customers, err := readWallet(r.WalletFile, r.WalletOrigin)
	if err != nil {
		return err // It names the network whose contract is wrong.
	}
	if !customers.fits(r.Action) {
		return errConfig
	}
	var reviewer *postgres.ReviewKeys
	if r.console() {
		if reviewer, err = readReview(r.ReviewFile); err != nil {
			return errConfig
		}
	}
	var fingerprint string
	if !r.admin() {
		body, e := readPrivate(filepath.Join(r.Root, "keys.json"))
		if e != nil {
			return errConfig
		}
		fingerprint = keyDigest(body)
		cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			return r.verifyTarget(ctx, conn, fingerprint)
		}
	}
	var cluster localCluster
	slots := []*localDB{&cluster.trading, &cluster.control, &cluster.ops}
	if r.halting() {
		cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = orphan
		slots = append(slots, &cluster.halts)
	}
	var opened []localDB
	defer func() { parted(opened) }()
	for _, slot := range slots {
		own := cfg.Copy()
		if slot == &cluster.halts {
			own = postgres.HaltPool(cfg)
		}
		p, err := deps.pool(ctx, own)
		if err != nil {
			return errRuntime
		}
		opened = append(opened, p)
		*slot = p
	}
	run, err := r.prepare(ctx, cluster.trading, deps)
	if err != nil {
		return errRuntime
	}
	if r.admin() {
		return nil
	}
	run.notices = riskListener{config: cfg.ConnConfig, runtime: r, fingerprint: fingerprint}
	run.customers, run.reviewer, run.unviewed = customers, reviewer, r.ApproveUnviewed
	run.ready = workerSignal(os.Stdout)
	start := func(ctx context.Context, pin pinGeneration) error {
		run.Pin = pin
		return deps.serve(ctx, run, cluster)
	}
	if r.Action == "serve" || r.Action == "worker" {
		return r.reconnect(ctx, func() error { return singleton(ctx, cluster.control, start) })
	}
	return start(ctx, nil)
}

// halting are the processes whose sites can stop trading.
func (r Runtime) halting() bool {
	return r.Action == "platform" || r.Action == "ops" || r.Action == "serve"
}

func (r Runtime) admin() bool {
	return r.Action == "migrate" || r.Action == "seed" || r.Action == "onboard"
}

// console says whether the action serves the operator site.
func (r Runtime) console() bool { return r.Action == "ops" || r.Action == "serve" }

// background processes of the wallet listen nowhere.
func (r Runtime) background() bool {
	return r.Action == walletDocuments || r.Action == walletChannels
}

// The process that writes prices names its source. There is no default.
func (r Runtime) valid(env []string) bool {
	publisher := r.Action == "worker" || r.Action == "serve"
	switch r.Market {
	case "":
		if publisher || r.TestnetFile != "" {
			return false
		}
	case "binance", "bitstamp", "kraken", "multi":
		if !publisher || r.TestnetFile != "" {
			return false
		}
	case synthetic:
		if !publisher || r.TestnetFile != "" || !syntheticMode() {
			return false
		}
	case "testnet":
		if (r.Action != "worker" && r.Action != "seed") || !filepath.IsAbs(r.TestnetFile) {
			return false
		}
	default:
		return false
	}
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(strings.ToUpper(key), "PG") {
			return false
		}
	}
	// Only these hold the keys of the customers: the wallet process, those that check
	// and hand on the documents, and the command that replaces the keys.
	rekey, derive := r.Action == walletRekey, r.Action == walletReviewKeys
	if r.ReviewFile != "" && !r.console() && !derive || r.WalletFile != "" && r.Action != "wallet" && !r.background() && !rekey && !derive || r.Operator+r.Reference != "" && !rekey {
		return false
	}
	if r.ApproveUnviewed && (!r.console() || r.ReviewFile == "") {
		return false
	}
	dir, err := os.Lstat(r.Root)
	if err != nil || !dir.IsDir() || dir.Mode().Perm() != 0700 || !filepath.IsAbs(r.Root) || filepath.Clean(r.Root) != r.Root || strings.ContainsAny(r.Root, "'\\\r\n") {
		return false
	}
	if r.Action == "onboard" {
		return r.DatabaseFile == "" && validMerchant(r.Merchant)
	}
	if r.Merchant != "" {
		return false
	}
	if r.admin() {
		return r.DatabaseFile == ""
	}
	if rekey {
		return r.DatabaseFile == "" && r.WalletFile != ""
	}
	if derive {
		return r.DatabaseFile == "" && r.WalletFile != "" && filepath.IsAbs(r.ReviewFile)
	}
	if r.background() {
		return r.WalletFile != ""
	}
	if r.Action == "worker" {
		return true
	}
	remote := r.DatabaseFile != ""
	platform := validSite(r.PlatformAddr, r.PlatformOrigin, remote) && validProxy(r.PlatformAddr, r.PlatformProxy)
	operations := validSite(r.OpsAddr, r.OpsOrigin, remote) && validProxy(r.OpsAddr, r.OpsProxy)
	switch r.Action {
	case "platform":
		return platform
	case "ops":
		return operations
	case "wallet":
		return validSite(r.WalletAddr, r.WalletOrigin, remote) && validProxy(r.WalletAddr, r.WalletProxy)
	case "serve":
		return platform && operations && r.PlatformAddr != r.OpsAddr && r.PlatformOrigin != r.OpsOrigin
	}
	return false
}

func validProxy(addr, peer string) bool {
	host, _ := netip.ParseAddrPort(addr)
	if peer == "" {
		return host.Addr().IsLoopback()
	}
	p, err := netip.ParseAddr(peer)
	return err == nil && p.Zone() == "" && p.Unmap().String() == peer && (p.IsPrivate() || p.IsLoopback() && host.Addr().IsLoopback())
}

func validSite(addr, origin string, remote bool) bool {
	host, err := netip.ParseAddrPort(addr)
	u, e := url.Parse(origin)
	return err == nil && host.Port() != 0 && host.Addr().Zone() == "" && (host.Addr().IsLoopback() || remote && host.Addr().IsPrivate()) &&
		e == nil && u.Scheme == "https" && u.Hostname() != "" && origin == "https://"+u.Host
}

func privateFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && filepath.IsAbs(path) && info.Mode().IsRegular() && info.Mode().Perm() == 0600 && info.Size() > 0 && info.Size() <= 1<<20
}

func remoteDSN(path string) (string, error) {
	if !privateFile(path) {
		return "", errConfig
	}
	data, err := os.ReadFile(path)
	value := strings.TrimSpace(string(data))
	u, e := url.Parse(value)
	if err != nil || e != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.User.Username() != "lpmm_app" || u.Path != "/postgres" || u.Fragment != "" {
		return "", errConfig
	}
	host, herr := netip.ParseAddr(u.Hostname())
	q, qerr := url.ParseQuery(u.RawQuery)
	if herr != nil || host.Zone() != "" || !host.IsPrivate() && !host.IsLoopback() || qerr != nil || q.Get("sslmode") != "verify-full" || !filepath.IsAbs(q.Get("sslrootcert")) {
		return "", errConfig
	}
	for k, v := range q {
		if len(v) != 1 || (k != "sslmode" && k != "sslrootcert" && k != "sslcert" && k != "sslkey") {
			return "", errConfig
		}
	}
	if (q.Has("sslkey") || q.Has("sslcert")) && (!privateFile(q.Get("sslkey")) || !filepath.IsAbs(q.Get("sslcert"))) {
		return "", errConfig
	}
	return value, nil
}

func (r Runtime) connection() (*pgxpool.Config, error) {
	login := "lpmm_app"
	if r.admin() {
		login = "lpmm_test"
	}
	dsn := "host='" + r.Root + "' port=59871 user=" + login + " dbname=postgres sslmode=disable"
	if r.DatabaseFile != "" {
		value, err := remoteDSN(r.DatabaseFile)
		if err != nil {
			return nil, err
		}
		dsn = value
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = postgres.TradingConnections
	c := cfg.ConnConfig
	c.ConnectTimeout = 5 * time.Second
	c.RuntimeParams = map[string]string{"statement_timeout": "15s", "lock_timeout": "5s", "search_path": "public"}
	c.Fallbacks = nil
	if r.DatabaseFile != "" {
		c.TLSConfig.MinVersion = tls.VersionTLS13
	}
	return cfg, nil
}
