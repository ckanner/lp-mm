package bootstrap

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

func persistentExample(t *testing.T) persistentConfig {
	t.Helper()
	return persistentConfig{Testnet: new(testnetTerms), Action: "serve", Root: t.TempDir(), SeedTime: time.Now().UTC().Truncate(time.Microsecond), Writer: "test-writer", AuthKey: secret(), BankKey: secret(), PlatformAddr: "127.0.0.1:5173", OpsAddr: "127.0.0.1:5174", WalletAddr: "127.0.0.1:5175", WalletOrigin: "https://wallet.localhost:5175", PlatformOrigin: "https://platform.localhost:5173", OpsOrigin: "https://ops.localhost:5174"}
}

func (s *seedTrace) ClockUS(context.Context) (int64, error) {
	return s.authority.FromUS + 70000123, s.step("clock")
}

func TestPersistentSeedIsExplicit(t *testing.T) {
	ctx := t.Context()
	if persistentSeed(ctx, persistentConfig{}, nil) == nil || persistentRun(ctx, persistentConfig{}, localCluster{}) == nil {
		t.Fatal("missing persistent keys accepted")
	}
	cfg := persistentExample(t)
	guarded := &fakeDatabase{start: errStep}
	if err := persistentSeed(ctx, cfg, guarded); !errors.Is(err, errStep) {
		t.Fatal("database error not propagated", err)
	}
	path := filepath.Join(cfg.Root, "users.json")
	before, err := os.ReadFile(path)
	checkLocal(t, err)
	if err = persistentSeed(ctx, cfg, guarded); !errors.Is(err, os.ErrExist) {
		t.Fatal("replaced existing users", err)
	}
	if err = persistentRun(ctx, persistentConfig{Action: "worker", AuthKey: cfg.AuthKey, BankKey: cfg.BankKey, SeedTime: cfg.SeedTime, Root: cfg.Root}, localCluster{trading: guarded}); !errors.Is(err, errStep) {
		t.Fatal("worker ignored failed connection", err)
	}
	after, err := os.ReadFile(path)
	checkLocal(t, err)
	if !slices.Equal(before, after) {
		t.Fatal("credentials regenerated on restart")
	}
	for _, user := range persistentProfiles(false) {
		if !user.Valid() {
			t.Fatal("invalid profile", user.Role)
		}
		for _, permission := range []string{"USER_ADMIN", "ACCOUNT_MANAGE", "CASH_REGISTER", "SETTLEMENT_ALLOCATE", ops.ResourceID(issuer, "CREDIT_LIMIT", "client", "", ""), ops.ResourceID(issuer, "GLOBAL_BPS", "client", "client", symbol)} {
			if slices.Contains(user.Grants, permission) != (user.Role == id.Operator) {
				t.Fatal("wrong scope", user.Role, permission)
			}
		}
	}
	x, err := persistentImport(cfg)
	checkLocal(t, err)
	s := &materialSeed{&seedTrace{t: t}}
	checkLocal(t, x.seedPersistent(ctx, s))
	if x.writer != cfg.Writer || s.authority.UntilUS != cfg.SeedTime.AddDate(1, 0, 0).UnixMicro() || !slices.Equal(s.authority.Choices[ops.ResourceID(issuer, "CREDIT_LIMIT", "client", "", "")], []string{"100000", "150000", "200000"}) {
		t.Fatal("incorrect persistent terms")
	}
}

// Nothing is kept of a seed that stops halfway, so every fault must come back.
func TestPersistentSeedFailures(t *testing.T) {
	cfg := persistentExample(t)
	cfg.Market, cfg.Testnet.FeeRate, cfg.Testnet.UntilUS = "testnet", "0.0007", time.Now().Add(time.Hour).UnixMicro()
	cfg.Testnet.opening = balances()
	cfg.Testnet.opening[0].Available, cfg.Testnet.opening[1].Available = fixed("1.5"), fixed("100000")
	x, err := persistentImport(cfg)
	checkLocal(t, err)
	seed := func(failAt int) (*seedTrace, error) {
		s := &seedTrace{t: t, failAt: failAt, ttl: x.approval.Sources[0].Market().TTL}
		return s, x.seedPersistent(t.Context(), s)
	}
	s, err := seed(0)
	checkLocal(t, err)
	n := len(s.order)
	if !slices.Equal(s.order[n-4:], []string{"control", "clock", "stock", "stock"}) || s.stocks[1].Available.String() != "100000" ||
		s.stocks[0].Observed.UnixMicro() != s.authority.FromUS+70000123 {
		t.Fatal("inventory without a database time", s.order, s.stocks)
	}
	for at := n - 3; at <= n; at++ {
		if s, err = seed(at); !errors.Is(err, errStep) || len(s.order) != at {
			t.Fatal("continued after seed failure", at, err, s.order)
		}
	}
}

// Outside the harness no payment proof, recipient or balance is made up. Public
// prices open empty books. The testnet opens with what its account reported.
func TestPersistentSeedWithoutMaterials(t *testing.T) {
	seed := func(cfg persistentConfig) *seedTrace {
		t.Helper()
		x, err := persistentImport(cfg)
		checkLocal(t, err)
		trace := &seedTrace{t: t, ttl: x.approval.Sources[0].Market().TTL}
		// The base trace has no recipient and no proof importer. Either call fails.
		checkLocal(t, x.seedPersistent(t.Context(), &materialSeed{trace}))
		if slices.Contains(trace.order, "wallet") || slices.Contains(trace.order, "RECEIPT") || slices.Contains(trace.order, "DELIVERY") {
			t.Fatal("imported a payment nobody made", trace.order)
		}
		if n := len(localDirectory("")) + 2; len(x.directory) != n {
			t.Fatal("unexpected master data", len(x.directory), n)
		}
		return trace
	}
	venue := func(cfg persistentConfig) string {
		t.Helper()
		x, err := persistentImport(cfg)
		checkLocal(t, err)
		return x.directory[len(localDirectory(""))-1].Payload().(registry.ExternalChange).Name
	}
	cfg := persistentExample(t)
	testnet := cfg
	v := newFixture()
	v.wallets[0].Available, v.wallets[1].Available = fixed("1.234"), fixed("8123")
	terms, err := readTestnet(t.Context(), v)
	checkLocal(t, err)
	testnet.Market, testnet.Testnet = "testnet", &terms
	s := seed(testnet)
	if s.posted["BTC"] != "1.234" || s.posted["USDT"] != "8123" || len(s.stocks) != 2 || s.stocks[1].Available != fixed("8123") ||
		s.stocks[0].Observed.UnixMicro() != s.authority.FromUS+70000123 || venue(testnet) != "币安现货测试网" {
		t.Fatal("the venue account's own balances", s.posted, s.stocks)
	}
	withoutBook(t)
	s = seed(cfg)
	accounts := 0
	for _, name := range s.order {
		if name == "account" {
			accounts++
		}
	}
	if len(s.posted) != 0 || len(s.stocks) != 0 || accounts != 8 || venue(cfg) != "公开盘口（无账户）" {
		t.Fatal("public prices opened with a balance", s.posted, s.stocks, accounts)
	}
	if balances()[0].Available.Sign() != 0 || balances()[1].Available.Sign() != 0 {
		t.Fatal("a balance is compiled into the program")
	}
}

func TestPersistentAPIIsolation(t *testing.T) {
	cfg := persistentExample(t)
	trace := &seedTrace{t: t}
	r := persistentService{localSites: testSites(t, trace)}
	for _, site := range []id.Surface{id.Platform, id.Operations, id.Wallet} {
		h, err := r.bindAPI(newListener(), site, "https://private.example")
		checkLocal(t, err)
		seen := make(map[string]bool)
		for _, route := range h.Routes() {
			if strings.HasPrefix(route.Path, "/ops/") != (site == id.Operations) || strings.HasPrefix(route.Path, "/wallet/") != (site == id.Wallet) || strings.HasPrefix(route.Path, "/webhooks/") {
				t.Fatal("cross-site route", route.Path)
			}
			seen[route.Path] = true
		}
		if site == id.Platform && (!seen["/v1/quotes"] || !seen["/v1/orders"]) || site == id.Operations && (!seen["/ops/v1/session/login"] || !seen["/ops/v1/health"]) || site == id.Wallet && (!seen["/wallet/v1/session/login"] || !seen["/wallet/healthz"]) {
			t.Fatal("missing routes", site)
		}
		cfg.Action = map[id.Surface]string{id.Platform: "platform", id.Operations: "ops", id.Wallet: "wallet"}[site]
		ctx, cancel := context.WithCancel(t.Context())
		ln := newListener()
		ch := make(chan error, 1)
		go func() {
			ch <- r.start(ctx, cfg, func(network, addr string) (net.Listener, error) {
				if network != "tcp" || site == id.Platform && addr != cfg.PlatformAddr || site == id.Operations && addr != cfg.OpsAddr || site == id.Wallet && addr != cfg.WalletAddr {
					return nil, errStep
				}
				return ln, nil
			})
		}()
		select {
		case <-ln.entered:
		case <-time.After(3 * time.Second):
			cancel()
			t.Fatal("API did not start")
		}
		cancel()
		checkLocal(t, <-ch)
		if !ln.closed.Load() {
			t.Fatal("listener leaked")
		}
	}
	if len(trace.order) != 0 {
		t.Fatal("API started worker tasks", trace.order)
	}
	ctx := t.Context()
	if !errors.Is(r.start(ctx, cfg, func(string, string) (net.Listener, error) { return nil, errStep }), errStep) {
		t.Fatal("ignored bind error")
	}
	cfg.Action, cfg.OpsOrigin = "ops", "http://ops.example"
	l := newListener()
	if !errors.Is(r.start(ctx, cfg, func(string, string) (net.Listener, error) { return l, nil }), id.ErrInvalid) || !l.closed.Load() {
		t.Fatal("accepted insecure origin")
	}
}

// This test fixture gives each transaction its own read and write assertions.
// No invocation of the HTTP surface may mutate market heads or publish prices.
type persistentDB struct {
	pgx.Tx
	revision       int64
	btc, usdt      string
	peg            [2]string
	pegAt          int64
	pegUntil       int64
	scanErr        error
	last           string
	reads, signals int
	closed, paused bool
	unknown        bool // No current inventory row.
	closedAt       time.Time
	coins          []int64 // closed generations of USDT/USD
	// The worker and the market watcher report signals at the same time.
	signal sync.Mutex
}

func (*persistentDB) Close()                                                   {}
func (d *persistentDB) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) { return d, nil }
func (d *persistentDB) Commit(context.Context) error                           { return nil }
func (d *persistentDB) Rollback(context.Context) error                         { return nil }
func (d *persistentDB) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	d.reads++
	d.last = sql
	return d
}
func (d *persistentDB) Scan(dest ...any) error {
	if d.scanErr != nil {
		return d.scanErr
	}
	switch {
	case d.last == simulatorWriter:
		*dest[0].(*string) = d.btc
	case strings.Contains(d.last, "trim_scale(b.available)"): // the simulator reads its own balance
		*dest[4].(*bool) = d.paused
		*dest[0].(*int64) = d.revision
		*dest[1].(*string) = d.btc
		*dest[2].(*string) = d.usdt
		*dest[3].(*time.Time) = time.Unix(1000, 0).UTC()
	case d.last == persistentMarket():
		*dest[0].(*int64) = d.revision
		if !d.unknown {
			*dest[1].(*string), *dest[2].(*int64), *dest[3].(*int64) = d.usdt, 1000, 2000
		}
		*dest[4].(*string), *dest[5].(*string) = d.peg[0], d.peg[1]
		*dest[6].(*int64), *dest[7].(*int64), *dest[8].(*int64) = d.pegAt, d.pegUntil, 6
		*dest[9].(*string), *dest[10].(*string), *dest[11].(*int64), *dest[12].(*int64) = "kraken", "kraken", 4, 950
		*dest[13].(*string), *dest[14].(*string) = "10", "20"
	case strings.Contains(d.last, "FROM lpmm_runtime_signals"):
		*dest[0].(*time.Time) = time.Now().UTC()
		*dest[1].(*string) = "ONLINE"
		*dest[2].(*bool) = false
		*dest[3].(**time.Time) = dest[0].(*time.Time)
	default:
		return errStep
	}
	return nil
}
func (d *persistentDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(sql, "UPDATE market_heads SET active=false") && args[1] == market.StableDollar:
		d.signal.Lock()
		d.coins = append(d.coins, args[2].(int64))
		d.signal.Unlock()
	case strings.Contains(sql, "INSERT INTO lpmm_runtime_signals"):
		d.signal.Lock()
		d.signals++
		d.signal.Unlock()
	case strings.HasPrefix(sql, "-- name: LimitMarket "):
	case strings.Contains(sql, "UPDATE market_heads SET active=false"):
		d.closed = true
		d.closedAt = time.Now()
	default:
		return pgconn.CommandTag{}, errStep
	}
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func TestPersistentRefresh(t *testing.T) {
	ctx := t.Context()
	db := &persistentDB{revision: 19, btc: "1.5", usdt: "100000", peg: [2]string{"0.9988", "0.9989"}, pegAt: 1100, pegUntil: 1900}
	trace := &seedTrace{t: t}
	r := persistentService{localSites: testSites(t, trace), db: localCluster{trading: db, ops: db}}
	r.trading = postgres.New(db)
	r.ops = postgres.New(db)
	if v := r.marketInputs(ctx); v(issuer).Live[feed()] != db.revision || len(v("not-owner").Live) != 0 || v(issuer).Observations["USDT"].Inventory.String() != "100000" {
		t.Fatal("incorrect feed generation")
	}
	// Depth and prices remain visible without a venue account. The balance is
	// neither zero nor the last one seen.
	db.unknown = true
	if v := r.marketInputs(ctx)(issuer); !v.InventoryUnknown || v.Live[feed()] != db.revision || len(v.Observations) != 0 || len(v.Controls) != 1 {
		t.Fatal("unknown inventory was filled in", v)
	}
	db.unknown = false
	if r.marketInputs(ctx)(issuer).InventoryUnknown {
		t.Fatal("known inventory was withheld")
	}
	db.usdt = "malformed"
	if len(r.marketInputs(ctx)(issuer).Live) != 0 {
		t.Fatal("bad inventory allowed a live handle")
	}
	db.usdt = "100000"
	for _, missing := range []error{nil, pgx.ErrNoRows, errStep} {
		db.scanErr = missing
		if missing != nil && len(r.marketInputs(ctx)(issuer).Live) != 0 {
			t.Fatal("missing generation accepted")
		}
		before := db.reads
		if _, err := r.trade(ctx, id.Request{}, r.rules, authn.Ticket{}, desk.Input{Task: desk.Quote}); !errors.Is(err, id.ErrDenied) || db.reads != before {
			t.Fatal("feed read bypassed auth")
		}
		before = db.reads
		_, err := r.operate(ctx, id.Request{}, r.rules, authn.Ticket{}, ops.Request{Query: ops.Query{Resource: "health"}})
		if missing == errStep {
			if !errors.Is(err, errStep) {
				t.Fatal("health read ignored storage failure")
			}
		} else if !errors.Is(err, id.ErrDenied) || db.reads != before+6 {
			t.Fatal("health read bypassed auth")
		}
	}
}

func TestSimulationHalt(t *testing.T) {
	for _, sim := range []bool{false, true} {
		for _, user := range persistentProfiles(sim) {
			for _, grant := range []string{"HALT", "RESUME_SENDING"} {
				// A lead can always let hedges out again after an order ended short.
				if !user.Valid() || slices.Contains(user.Grants, grant) != ((sim || grant != "HALT") && user.Role == id.Operator && user.TradingLead) {
					t.Fatal("wrong simulation scope", user.Role, grant)
				}
			}
		}
	}
	ctx := t.Context()
	db := &persistentDB{paused: true, btc: "second"}
	src := &handoffSource{}
	s := simulationControl{src, db}
	src.c.Halted = true
	src.c.Revision = 2
	src.c.ID = "stop"
	checkLocal(t, s.AckHalt(ctx, src.c, worker, "first"))
	src.c.Revision = 4
	src.c.ID = "again"
	checkLocal(t, s.AckHalt(ctx, src.c, worker, "first"))
	db.scanErr = errStep
	if !errors.Is(s.AckHalt(ctx, src.c, worker, "first"), errStep) || !slices.Equal(src.acks, []string{"2/stop/first", "4/again/second"}) {
		t.Fatal("wrong epoch", src.acks)
	}
}
