package bootstrap

import (
	"context"
	"crypto/tls"
	"errors"
	"time"

	"github.com/cloudwego/hertz/pkg/app/server"
	"golang.org/x/sync/errgroup"

	"github.com/ckanner/lp-mm/backend/internal/adapters/httpapi"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

type localSource interface {
	change(context.Context, func(context.Context, localFacts) error) error
	OpenFeed(context.Context, market.Source) (int64, error)
	PublishBook(context.Context, market.Snapshot) error
	DueRisk(context.Context, string, risk.Desk, time.Time, postgres.RiskWake, int32) ([]postgres.RiskWake, error)
	UnsentHedges(context.Context, hedge.Scope, int64, int32) ([]hedge.Unsent, error)
	HasOpenProbes(context.Context, hedge.Scope) (bool, error)
}
type localStore struct{ *postgres.Store }

func (s localStore) change(ctx context.Context, fn func(context.Context, localFacts) error) error {
	return s.WithinFacts(ctx, func(f *postgres.Facts) error { return fn(ctx, f) })
}

type localSites struct {
	enabled features
	simulatedSites
	*localScenario
	trading, control, ops *postgres.Store
	cert                  tls.Certificate
	rules                 id.Rules
	source                localSource
	syncSource            hedge.ControlStore
	inputs                desk.Inputs
}

func (r *localSites) sessions(b httpapi.Browser, s *postgres.Store) httpapi.Sessions {
	auth := authn.Service{Repository: s, Verifier: r.auth, Rules: b.Rules}
	return httpapi.Sessions{Browser: b, Login: auth.Login, Lookup: s.Session}
}

type deskRun func(context.Context, id.Request, id.Rules, authn.Ticket, desk.Input) (desk.Output, error)

// The switch replaces the whole route table, including login. Operations keeps
// serving its own listener and database either way.
func (r *localSites) institution(h *server.Hertz, b httpapi.Browser, run deskRun) error {
	if !r.enabled.desk {
		httpapi.CloseDesk(h)
		return nil
	}
	return errors.Join(r.sessions(b, r.trading).Bind(h), (httpapi.Trading{Browser: b, Run: run}).Bind(h))
}

// The amounts are the harness's own. In a release they are zero until the venue
// account has reported its real ones.
func balances() []postgres.Stock {
	stock := syntheticStock()
	return []postgres.Stock{
		{Entity: issuer, Venue: "alpha", Account: "demo", LedgerKey: "inventory", Asset: "BTC", Available: fixed(stock[0])},
		{Entity: issuer, Venue: "alpha", Account: "demo", LedgerKey: "inventory", Asset: "USDT", Available: fixed(stock[1])},
	}
}

func observeLocal(ctx context.Context, f localFacts, rows []postgres.Stock, at time.Time, revision int64) error {
	for i := range rows {
		rows[i].Observed, rows[i].Expires = at, at.Add(time.Minute)
		if _, e := f.ObserveStock(ctx, rows[i], revision); e != nil {
			return e
		}
	}
	return nil
}

func (r *localSites) readReconciliation(ctx context.Context, now time.Time) (ops.Signal, error) {
	err := r.source.change(ctx, func(ctx context.Context, f localFacts) error {
		_, err := compareCut(ctx, f, scheduledCut(now), nil)
		return err
	})
	return reconSignal(now, err), err
}

// One batch per minute, whoever reads the evidence for it.
func scheduledCut(now time.Time) recon.Capture {
	key := "demo-" + now.UTC().Truncate(time.Minute).Format("20060102T1504Z")
	return recon.Capture{Entity: issuer, Reference: key, Actor: "scheduler", Owner: "finance", Zone: "Asia/Hong_Kong"}
}

func reconSignal(now time.Time, err error) ops.Signal {
	signal := ops.Signal{At: now.UTC(), Until: now.UTC().Add(90 * time.Second), State: "ONLINE"}
	if err != nil {
		signal.State = "DISCONNECTED"
	}
	return signal
}

// compareCut takes the cut and stores its comparison in one transaction. The
// evidence, if there is any, is asked for once the cut exists.
func compareCut(ctx context.Context, f localFacts, meta recon.Capture, evidence func(recon.Cut) (recon.Sheet, error)) (recon.Report, error) {
	cut, err := f.CaptureRecon(ctx, meta)
	if err != nil {
		return recon.Report{}, err
	}
	x := recon.Request{Entity: meta.Entity, Reference: meta.Reference, Actor: meta.Actor, Owner: meta.Owner, CutID: cut.ID}
	if evidence != nil {
		sheet, err := evidence(cut)
		if err != nil {
			return recon.Report{}, err
		}
		x.Sheets = []recon.Sheet{sheet}
	}
	return f.RunRecon(ctx, x)
}

func (r *localSites) readSweep(ctx context.Context, now time.Time) (ops.Signal, error) {
	at := now.UTC().Truncate(time.Microsecond)
	due, e1 := r.source.DueRisk(ctx, issuer, risk.TradingDesk, at, postgres.RiskWake{}, 1)
	queued, e2 := r.source.UnsentHedges(ctx, tradingDesk(), 0, 1)
	// Dispatch removes a plan from the unsent list and enqueues its probe
	// atomically. Check the queue last, including leased, deferred and manual
	// probes. Observing it must never claim a lease or advance recovery.
	open, e3 := r.source.HasOpenProbes(ctx, tradingDesk())
	err := errors.Join(e1, e2, e3)
	signal := ops.Signal{At: at, Until: at.Add(15 * time.Second), State: "ONLINE"}
	if err != nil {
		signal.State = "DISCONNECTED"
	} else if open || len(due)+len(queued) > 0 {
		signal.State, signal.Pending = "UNKNOWN", true
	}
	return signal, err
}

func (r *localSites) schedule(ctx context.Context, jobs []localJob, sites func(context.Context) error) error {
	for _, job := range jobs {
		if job.later {
			continue
		}
		if err := job.work(ctx, time.Now()); err != nil {
			return err
		}
	}
	g, ctx := errgroup.WithContext(ctx)
	for _, job := range jobs {
		g.Go(func() error {
			tick := time.NewTicker(job.period)
			defer tick.Stop()
			return job.periodic(ctx, tick.C)
		})
	}
	if sites != nil {
		g.Go(func() error { return sites(ctx) })
	}
	return g.Wait()
}

type localJob struct {
	wake    <-chan struct{}
	period  time.Duration
	work    func(context.Context, time.Time) error
	monitor bool
	later   bool // not before the sites are ready, begun by wake
}

// All jobs must succeed before opening the sites. Once up, an observation
// failure is visible on the health page. Wait for the next scheduled cut,
// never retry a failed transaction here. The wheel can still query after
// losing write authority. Other scenarios stop on heartbeat or feed errors.
func (job localJob) periodic(ctx context.Context, ticks <-chan time.Time) error {
	for {
		var at time.Time
		var ok bool
		select {
		case <-ctx.Done():
			return nil
		case _, ok = <-job.wake:
			at = time.Now()
		case at, ok = <-ticks:
		}
		if !ok || ctx.Err() != nil {
			return nil
		}
		if err := job.work(ctx, at); err != nil && !job.monitor && ctx.Err() == nil {
			return err
		}
	}
}
