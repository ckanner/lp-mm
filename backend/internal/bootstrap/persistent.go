package bootstrap

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/ckanner/lp-mm/backend/internal/adapters/httpapi"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/registry"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

// Test market terms are anchored to the initial import. A restart never
// extends a deadline or grants a user a permission revoked in the database.
func persistentScenario(cfg persistentConfig, extra ...registry.Command) (*localScenario, error) {
	x, err := newScenario(cfg.SeedTime, slices.Clone(cfg.AuthKey), slices.Clone(cfg.BankKey), extra...)
	if err != nil {
		return nil, err
	}
	x.writer = cfg.Writer
	if cfg.Market == "testnet" {
		s := &x.approval.Sources[0]
		s.FeeBasis, s.FeeRate, s.TTLMS = "RECEIVED", testnetFee, "5000"
		schedule := s.Schedules[s.Schedule]
		schedule.TTL = 5 * time.Second
		s.Schedules[s.Schedule] = schedule
		x.approval.Marks[0].Ceiling = "200000"
	}
	x.approval.UntilUS = cfg.SeedTime.AddDate(10, 0, 0).UnixMicro()
	x.approval.Choices[ops.ResourceID(issuer, "CREDIT_LIMIT", "client", "", "")] = []string{"100000", "150000", "200000"}
	return x, nil
}

func persistentProfiles(simulated bool) []id.Profile {
	users := profiles()
	for i, p := range users {
		if p.Role == id.Operator {
			if simulated {
				p.Grants = append(p.Grants, "HALT", "RESUME_SENDING")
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
	x, err := persistentScenario(cfg, localChannel("BITCOIN"), localChannel("ETHEREUM"), wallet())
	if err != nil {
		return err
	}
	if cfg.Market == "testnet" {
		if err = x.testnetOpening(ctx, cfg.Sandbox); err != nil {
			return err
		}
	}
	if err = x.enroll(cfg.Root, persistentProfiles(cfg.Market != "testnet" && cfg.Sandbox == nil)); err != nil {
		return err
	}
	return (localStore{postgres.New(db)}).change(ctx, x.seedPersistent)
}

func (x *localScenario) seedPersistent(ctx context.Context, f localFacts) error {
	if err := x.seed(ctx, f); err != nil {
		return err
	}
	// The registry must already be active when the synthetic statements
	// occur. The original seed timestamp predates account provisioning.
	us, err := f.ClockUS(ctx)
	if err != nil {
		return err
	}
	at := time.UnixMicro(us).UTC()
	// Statements use the next whole millisecond. Let the DB clock cross
	// that boundary before import. The DB still rejects any future proof.
	time.Sleep(time.Millisecond)
	if err := x.preloadStatements(ctx, f, at); err != nil {
		return err
	}
	return observeLocal(ctx, f, x.opening, at, 0)
}

type persistentService struct {
	notices riskListener
	wake    <-chan struct{}
	mode    string
	sandbox testnetVenue
	*localSites
	db      localCluster
	proxies map[id.Surface]string
	pin     pinGeneration
}

func persistentRun(ctx context.Context, cfg persistentConfig, db localCluster) error {
	x, err := persistentScenario(cfg)
	if err != nil {
		return err
	}
	trading, control, console := postgres.NewTrading(db.trading), postgres.New(db.control), postgres.NewProtected(db.ops, x.protector)
	r := persistentService{localSites: &localSites{
		localScenario: x, trading: trading, control: control, ops: console, cert: cfg.Cert,
		source: localStore{trading}, syncSource: control,
		rules: id.Rules{Failures: 3, LoginPerMinute: 20, UserPerSecond: 30, ClientPerSecond: 100, Idle: 10 * time.Minute, Absolute: time.Hour},
	}, sandbox: cfg.Sandbox, db: db, proxies: map[id.Surface]string{id.Platform: cfg.PlatformProxy, id.Operations: cfg.OpsProxy}}
	return r.start(ctx, cfg, net.Listen)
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
	sites := func(ctx context.Context) error {
		group, ctx := errgroup.WithContext(ctx)
		if cfg.Action == "platform" || cfg.Action == "serve" {
			group.Go(func() error { return r.listen(ctx, listen, id.Platform, cfg.PlatformAddr, cfg.PlatformOrigin) })
		}
		if cfg.Action == "ops" || cfg.Action == "serve" {
			group.Go(func() error { return r.listen(ctx, listen, id.Operations, cfg.OpsAddr, cfg.OpsOrigin) })
		}
		return group.Wait()
	}
	if cfg.Action == "serve" {
		return r.worker(ctx, sites)
	}
	return sites(ctx)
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
	if site == id.Platform {
		h := httpapi.Platform(secure)
		return h, errors.Join(r.sessions(b, r.trading).Bind(h), (httpapi.Trading{Browser: b, Run: r.trade}).Bind(h))
	}
	h := httpapi.Operations(secure)
	return h, errors.Join(r.sessions(b, r.ops).Bind(h), (httpapi.OpsConsole{Browser: b, Run: r.operate}).Bind(h))
}

// Desk calls the snapshot function only after admitting an authenticated
// request. Use a separate pool so a busy order pool never waits on itself.
// The order transaction then locks the precise generation and rechecks book
// age and spending limits. Missing data may still yield a committed receipt.
func (r persistentService) trade(ctx context.Context, req id.Request, rules id.Rules, ticket authn.Ticket, in desk.Input) (desk.Output, error) {
	source := feed()
	app := postgres.Desk{Trading: r.trading, Control: r.control, Snapshot: r.marketInputs(ctx), LeasedFeed: &source}
	return app.Run(ctx, req, rules, ticket, in)
}

const persistentMarket = `SELECT h.generation, trim_scale(i.available)::text,i.observed_us,i.expires_us
 FROM (` + postgres.LeasedMarketHeads + `) h JOIN hedge_inventory i ON i.venue=h.venue
 WHERE h.venue=$1 AND h.pair=$2 AND i.asset=$3
 AND i.entity_id=$4 AND i.venue_account='demo' AND i.ledger_key='inventory'
 AND NOT i.refresh_required
 AND ` + postgres.TestnetTradeAllowed

func (r persistentService) marketInputs(ctx context.Context) func(string) desk.Inputs {
	return func(entity string) desk.Inputs {
		if entity != issuer {
			return desk.Inputs{}
		}
		var generation, observed, expires int64
		var inventory string
		err := pgx.BeginTxFunc(ctx, r.db.ops, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, persistentMarket, feed().Venue, symbol, "USDT", entity).Scan(&generation, &inventory, &observed, &expires)
		})
		if err != nil {
			return desk.Inputs{}
		}
		qty, err := amount.Parse(inventory, amount.MaxScale)
		if err != nil || qty.Sign() < 0 || generation < 1 || observed <= 0 || expires <= observed {
			return desk.Inputs{}
		}
		x := r.localScenario.snapshot(generation)
		m := x.Observations["USDT"]
		m.Inventory, m.At, m.Until = qty, time.UnixMicro(observed).UTC(), time.UnixMicro(expires).UTC()
		x.Observations["USDT"] = m
		return x
	}
}

func (r persistentService) operate(ctx context.Context, req id.Request, rules id.Rules, ticket authn.Ticket, in ops.Request) (any, error) {
	if in.Query.Resource == "health" {
		if err := r.loadSignals(ctx); err != nil {
			return nil, err
		}
	}
	return r.ops.RunOperations(ctx, req, rules, ticket, in)
}
