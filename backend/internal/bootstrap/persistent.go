package bootstrap

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/ckanner/lp-mm/backend/internal/adapters/httpapi"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/wire"
	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	walletpb "github.com/ckanner/lp-mm/backend/internal/gen/wallet"
)

// Test market terms are anchored to the initial import. A restart never
// extends a deadline or grants a user a permission revoked in the database.
// On the testnet the authority ends with the grant and carries the rate that
// the account really paid when it was opened.
func persistentScenario(cfg persistentConfig, extra ...registry.Command) (*localScenario, error) {
	x, err := newScenario(cfg.SeedTime, venueName(cfg.Market), slices.Clone(cfg.AuthKey), slices.Clone(cfg.BankKey), extra...)
	if err != nil {
		return nil, err
	}
	x.writer = cfg.Writer
	x.approval.UntilUS = cfg.SeedTime.AddDate(1, 0, 0).UnixMicro()
	if cfg.Market == "testnet" {
		if cfg.Testnet == nil || !cfg.Testnet.valid(cfg.SeedTime) {
			return nil, errConfig
		}
		x.resize(testnetSizes)
		x.dollars = true
		x.approval.UntilUS = cfg.Testnet.UntilUS
		s := &x.approval.Sources[0]
		s.FeeBasis, s.FeeRate, s.TTLMS = "RECEIVED", cfg.Testnet.FeeRate, "5000"
		schedule := s.Schedules[s.Schedule]
		schedule.TTL = 5 * time.Second
		s.Schedules[s.Schedule] = schedule
	}
	x.approval.Choices[ops.ResourceID(issuer, "CREDIT_LIMIT", "client", "", "")] = []string{"100000", "150000", "200000"}
	return x, nil
}

// The directory names what stands behind the venue account. Public prices have
// no account at all.
func venueName(market string) string {
	if market == "testnet" {
		return "币安现货测试网"
	}
	return cmp.Or(syntheticName(), "公开盘口（无账户）")
}

func persistentProfiles(simulated bool) []id.Profile {
	users := profiles()
	for i, p := range users {
		if p.Role == id.Operator {
			// Every venue can end a hedge short, so its restart is always granted.
			p.Grants = append(p.Grants, "RESUME_SENDING")
			if simulated {
				p.Grants = append(p.Grants, "HALT")
			}
			users[i].Grants = append(p.Grants,
				"STAFF_ADMIN", "USER_ADMIN", "ACCOUNT_MANAGE", "DICTIONARY_MANAGE", "EXTERNAL_MANAGE", "RECIPIENT_MANAGE",
				"CASH_REGISTER", "CASH_REVERSE", "SETTLEMENT_ALLOCATE", "RECON_FOLLOWUP", "RECON_BANK", "RECON_VERIFY",
				ops.ResourceID(issuer, "CREDIT_LIMIT", "client", "", ""))
		}
	}
	return users
}

// Called only in the migration owner's seed transaction. Startup of either
// site or the scheduler never calls enroll, OpenClient or ChangeExecution.
func persistentSeed(ctx context.Context, cfg persistentConfig, db postgres.Beginner) error {
	if cfg.Market == "testnet" {
		if cfg.Sandbox == nil || cfg.Testnet == nil {
			return errIsolation
		}
		var err error
		if *cfg.Testnet, err = readTestnet(ctx, cfg.Sandbox); err != nil {
			return err
		}
	}
	x, err := persistentImport(cfg)
	if err != nil {
		return err
	}
	if err = errors.Join(x.enroll(cfg.Root, persistentProfiles(cfg.Market != "testnet" && cfg.Sandbox == nil)), x.enrollStaff(cfg.Root)); err != nil {
		return err
	}
	return (localStore{postgres.New(db)}).change(ctx, x.seedPersistent)
}

// Only the harness adds a recipient and two payment proofs of its own. The
// testnet opens with the balances its account reported, public prices with none.
func persistentImport(cfg persistentConfig) (*localScenario, error) {
	x, err := persistentScenario(cfg, localChannel("BITCOIN"), localChannel("ETHEREUM"))
	if err != nil {
		return nil, err
	}
	if cfg.Market == "testnet" {
		x.opening = cfg.Testnet.opening
		return x, nil
	}
	return x, x.prepareRehearsal()
}

func (x *localScenario) seedPersistent(ctx context.Context, f localFacts) error {
	if err := x.seed(ctx, f); err != nil {
		return err
	}
	if x.opening[0].Available.Sign() == 0 {
		// Public prices come without an account. The books open empty, and the
		// inventory stays unknown until a real account reports one.
		return nil
	}
	// The registry must already be active when the synthetic statements
	// occur. The original seed timestamp predates account provisioning.
	us, err := f.ClockUS(ctx)
	if err != nil {
		return err
	}
	at := time.UnixMicro(us).UTC()
	if err = x.rehearse(ctx, f, at); err == nil {
		err = observeLocal(ctx, f, x.opening, at, 0)
	}
	return err
}

type persistentService struct {
	notices riskListener
	wake    <-chan struct{}
	mode    string
	pegs    *pegBoard
	sandbox testnetVenue
	public  depthReader // the public books, without an account
	seeded  time.Time   // before the opening balances were read
	*localSites
	db      localCluster
	proxies map[id.Surface]string
	pin     pinGeneration
	// All are missing in every process but the wallet.
	accounts httpapi.Accounts
	papers   httpapi.Applications
	payees   httpapi.Payees
	orders   httpapi.Withdrawals
	courier  *walletauth.Courier
	// Only the console shows documents.
	viewer *kyc.Viewer
}

func persistentRun(ctx context.Context, cfg persistentConfig, db localCluster) error {
	if cfg.Action == walletDocuments {
		checker, err := newChecker(cfg.customers, db)
		if err != nil {
			return err
		}
		return checker.Run(ctx)
	}
	if cfg.Action == walletChannels {
		handoff, err := newHandoff(cfg.customers, db)
		if err != nil {
			return err
		}
		return handoff.Run(ctx)
	}
	r, err := newPersistentService(cfg, db)
	if err != nil {
		return err
	}
	// The wallet neither quotes nor hedges.
	if cfg.Action != "wallet" {
		missing, err := r.trading.RestoreHedgeEndings(ctx, issuer)
		if err != nil {
			return err
		}
		if len(missing) > 0 {
			slog.Error("终态外单缺少确认状态，已按未确认补上，报价与对冲停止，等待人工确认", "orders", missing)
		}
	}
	return r.start(ctx, cfg, net.Listen)
}

func newPersistentService(cfg persistentConfig, db localCluster) (persistentService, error) {
	x, err := persistentScenario(cfg)
	if err != nil {
		return persistentService{}, err
	}
	trading, control, console := postgres.NewTrading(db.trading), postgres.New(db.control), postgres.NewProtected(db.ops, x.protector)
	if cfg.Market == "testnet" {
		console.LabelTestnet()
	}
	var viewer *kyc.Viewer
	if cfg.Action == "ops" || cfg.Action == "serve" {
		viewer = openReview(console, cfg.reviewer, cfg.terms)
	}
	var accounts httpapi.Accounts
	var papers httpapi.Applications
	var targets httpapi.Payees
	var orders httpapi.Withdrawals
	var courier *walletauth.Courier
	if cfg.customers != nil {
		service, letters, refused := walletAccounts(cfg.customers, db)
		var unknown, unserved error
		papers, unknown = walletApplications(cfg.customers, db)
		saved, unready := walletPayees(cfg.customers, service, db)
		targets = saved
		orders, unserved = walletWithdrawals(cfg.customers, service, saved, db)
		accounts, courier = service, letters
		if err = errors.Join(refused, unknown, unready, unserved); err != nil {
			return persistentService{}, err
		}
	} else if cfg.Action == "wallet" {
		slog.Warn("钱包未配置客户密钥，认证接口全部不可用")
	}
	return persistentService{viewer: viewer, accounts: accounts, papers: papers, payees: targets, orders: orders, courier: courier, localSites: &localSites{
		enabled:       cfg.enabled,
		localScenario: x, trading: trading, control: control, ops: console, halts: postgres.NewHalts(db.halts), cert: cfg.Cert,
		source: localStore{trading}, syncSource: control,
		rules: id.Rules{Failures: 3, LoginPerMinute: 20, UserPerSecond: 30, ClientPerSecond: 100, Idle: 10 * time.Minute, Absolute: time.Hour},
	}, sandbox: cfg.Sandbox, public: liveDepth, seeded: cfg.SeedTime, db: db, proxies: map[id.Surface]string{id.Platform: cfg.PlatformProxy, id.Operations: cfg.OpsProxy, id.Wallet: cfg.WalletProxy}}, nil
}

// The supervisor consumes one line per process, not per feed generation.
// A reconnect must never block the worker on an undrained readiness pipe.
func workerSignal(out io.Writer) func() error {
	return sync.OnceValue(func() error {
		_, err := io.WriteString(out, "LPMM_WORKER_READY\n")
		return err
	})
}

func (r persistentService) start(ctx context.Context, cfg persistentConfig, listen func(string, string) (net.Listener, error)) error {
	r.mode = cfg.Market
	r.pin = cfg.Pin
	r.notices = cfg.notices
	if cfg.Action == "worker" {
		return r.worker(ctx, func(ctx context.Context) error {
			if ctx.Err() != nil {
				return nil
			}
			return cfg.ready()
		})
	}
	surfaces, err := cfg.surfaces()
	if err != nil {
		return err
	}
	listening := func(ctx context.Context) error {
		group, ctx := errgroup.WithContext(ctx)
		for _, s := range surfaces {
			group.Go(func() error { return r.listen(ctx, listen, s.site, s.addr, s.origin) })
		}
		if r.courier != nil {
			group.Go(func() error { return r.courier.Run(ctx) })
		}
		return group.Wait()
	}
	sites := func(ctx context.Context) error { return r.halts.Serve(ctx, listening) }
	if cfg.Action == "serve" {
		return r.worker(ctx, sites)
	}
	return sites(ctx)
}

var errSurface = errors.New("未知的监听面，拒绝启动")

type surface struct {
	site         id.Surface
	addr, origin string
}

// Every action names its listeners. The wallet runs only as its own process,
// so neither its load nor its failure can reach the institution sites.
func (cfg persistentConfig) surfaces() ([]surface, error) {
	platform := surface{id.Platform, cfg.PlatformAddr, cfg.PlatformOrigin}
	operations := surface{id.Operations, cfg.OpsAddr, cfg.OpsOrigin}
	switch cfg.Action {
	case "platform":
		return []surface{platform}, nil
	case "ops":
		return []surface{operations}, nil
	case "serve":
		return []surface{platform, operations}, nil
	case "wallet":
		return []surface{{id.Wallet, cfg.WalletAddr, cfg.WalletOrigin}}, nil
	}
	return nil, errSurface
}

func (r persistentService) listen(ctx context.Context, listen func(string, string) (net.Listener, error), site id.Surface, addr, origin string) error {
	ln, err := listen("tcp", addr)
	if err != nil {
		return err
	}
	ready := make(chan struct{})
	h, err := r.bindAPI(startupListener{ln, sync.OnceFunc(func() { close(ready) })}, site, origin)
	if err != nil {
		return errors.Join(err, ln.Close())
	}
	return serve(ctx, ln, h, ready)
}

func (r persistentService) bindAPI(ln net.Listener, site id.Surface, origin string) (*server.Hertz, error) {
	secure := tls.NewListener(ln, &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{r.cert}})
	b := httpapi.Browser{Site: site, Organization: issuer, Origin: origin, Rules: r.rules, TrustedProxy: r.proxies[site]}
	switch site {
	case id.Platform:
		h := httpapi.Platform(secure)
		return h, r.institution(h, b, r.halts.Desk(r.trade))
	case id.Operations:
		h := httpapi.Operations(secure)
		return h, errors.Join(r.sessions(b, r.ops).Bind(h), (httpapi.OpsConsole{Browser: b, Run: r.halts.Console(ops.WithPages(r.operate, r.viewer, time.Now))}).Bind(h))
	case id.Wallet:
		h := httpapi.CustomerWallet(secure)
		return h, httpapi.Wallet{Browser: b, Problem: walletProblem, Accounts: r.accounts, Applications: r.papers, Payees: r.payees, Withdrawals: r.orders, Decode: wire.DecodeWallet, Encode: wire.EncodeWallet}.Bind(h)
	}
	return nil, errSurface
}

// Status and body come from the shared contract table, never from a literal.
func walletProblem(t httpapi.Trouble) (int, []byte) {
	problem := &walletpb.WalletProblem{Code: t.Code, RequestId: t.RequestID, Fields: t.Fields}
	if t.RetryAt != "" {
		problem.RetryAt = &t.RetryAt
	}
	if t.Limit != "" {
		problem.LimitAmount, problem.LimitCurrency = &t.Limit, &t.Currency
	}
	body, err := wire.EncodeWallet(problem)
	if err != nil {
		panic("invalid wallet problem")
	}
	return wire.ProblemStatus(t.Code), body
}

// Desk calls the snapshot function only after admitting an authenticated
// request. Use a separate pool so a busy order pool never waits on itself.
// The order transaction then locks the precise generation and rechecks book
// age and spending limits. Missing data may still yield a committed receipt.
func (r persistentService) trade(ctx context.Context, req id.Request, rules id.Rules, ticket authn.Ticket, in desk.Input) (desk.Output, error) {
	return r.leasedDesk(ctx).Run(ctx, req, rules, ticket, in)
}

func (r persistentService) leasedDesk(ctx context.Context) postgres.Desk {
	source := feed()
	return postgres.Desk{Trading: r.trading, Control: r.control, Snapshot: r.enabled.limit(r.marketInputs(ctx)), LeasedFeed: &source, LeasedAccount: hedgeAccount}
}

// Without a current USDT/USD range the depth stays visible, the settlement
// asset has no observation and the base has no price. Either one refuses every
// new quote and every old one. The inventory columns are null unless both
// assets have a current observation from the venue account.
func persistentMarket() string {
	return `SELECT h.generation,coalesce(i.available,''),coalesce(i.observed_us,0),coalesce(i.expires_us,0),
 coalesce(h.peg_bid::text,''),coalesce(h.peg_ask::text,''),coalesce(h.peg_at,0),coalesce(h.peg_until,0),
 coalesce(h.peg_version,0),coalesce(h.peg_sources,''),
 h.origin,h.version,h.captured_us,h.bid,h.ask
 FROM (` + postgres.LeasedMarketHeads() + `) h LEFT JOIN LATERAL (
  SELECT max(trim_scale(available)::text) FILTER (WHERE asset=$3) AS available,max(observed_us) AS observed_us,min(expires_us) AS expires_us
  FROM hedge_inventory WHERE venue=h.venue AND entity_id=$4 AND venue_account='` + hedgeAccount + `' AND ledger_key='inventory'
  AND asset IN (split_part(h.pair,'/',1),$3) AND NOT refresh_required
  AND expires_us > (extract(epoch FROM clock_timestamp())*1000000)::bigint
  HAVING count(*)=2) i ON true
 WHERE h.venue=$1 AND h.pair=$2
 AND ` + postgres.TradeAllowed("'"+hedgeAccount+"'")
}

func (r persistentService) marketInputs(ctx context.Context) func(string) desk.Inputs {
	return func(entity string) desk.Inputs {
		if entity != issuer {
			return desk.Inputs{}
		}
		var generation, observed, expires int64
		var inventory, bid, ask string
		var peg market.Peg
		var pegAt, pegUntil, captured int64
		best := market.Snapshot{Source: feed()}
		var top [2]string
		err := pgx.BeginTxFunc(ctx, r.db.ops, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, persistentMarket(), feed().Venue, symbol, "USDT", entity).Scan(&generation, &inventory, &observed, &expires,
				&bid, &ask, &pegAt, &pegUntil, &peg.Version, &peg.Sources,
				&best.Origin, &best.Version, &captured, &top[0], &top[1])
		})
		if err != nil {
			return desk.Inputs{}
		}
		x := r.snapshot(generation)
		// Never quote on a balance nobody reported. Zero would be a claim too.
		if x.InventoryUnknown = expires == 0; x.InventoryUnknown {
			inventory = "0"
		}
		qty, err := amount.Parse(inventory, amount.MaxScale)
		if err != nil || qty.Sign() < 0 || generation < 1 || expires < observed {
			return desk.Inputs{}
		}
		peg.Bid, peg.Ask, peg.At, peg.Until = fixed(bid), fixed(ask), time.UnixMicro(pegAt).UTC(), time.UnixMicro(pegUntil).UTC()
		m := x.Observations["USDT"]
		delete(x.Observations, "USDT")
		best.At, best.Peg = time.UnixMicro(captured).UTC(), peg
		best.Bids, best.Asks = []market.Level{{Price: fixed(top[0])}}, []market.Level{{Price: fixed(top[1])}}
		x.Controls = priced(x.Controls, best)
		if peg.Valid() && !x.InventoryUnknown {
			// Both the inventory and the range have to be current.
			m.Inventory, m.At, m.Until = qty, time.UnixMicro(max(observed, pegAt)).UTC(), time.UnixMicro(min(expires, pegUntil)).UTC()
			m.Price, m.High, m.Origin, m.Version = peg.Bid, peg.Ask, peg.Sources, peg.Version
			x.Observations["USDT"] = m
		}
		return x
	}
}

// priced replaces every configured price with the one just read. A mark lives
// as long as the older of its book and its USDT/USD range. No mark, no control.
func priced(all map[string]orders.Control, b market.Snapshot) map[string]orders.Control {
	mark, ok := orders.BookMark(b)
	if !ok {
		return nil
	}
	c := all[b.Pair]
	c.USDPerBase, c.USDPerQuote, c.At, c.Until = mark, b.Peg.Ask, b.At, b.Peg.Until
	if b.Peg.At.After(c.At) {
		c.At = b.Peg.At
	}
	if end := b.At.Add(market.BookTTL); !market.Synthetic(b.Origin) && end.Before(c.Until) {
		c.Until = end
	}
	return map[string]orders.Control{b.Pair: c}
}

func (r persistentService) operate(ctx context.Context, req id.Request, rules id.Rules, ticket authn.Ticket, in ops.Request) (any, error) {
	if in.Query.Resource == "health" {
		if err := r.loadSignals(ctx); err != nil {
			return nil, err
		}
	}
	return r.ops.RunOperations(ctx, req, rules, ticket, in)
}
