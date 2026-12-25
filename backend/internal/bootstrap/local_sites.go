package bootstrap

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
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
)

type localSource interface {
	change(context.Context, func(context.Context, localFacts) error) error
	OpenFeed(context.Context, market.Source) (int64, error)
	PublishBook(context.Context, market.Snapshot) error
	DueRisk(context.Context, string, time.Time, postgres.RiskWake, int32) ([]postgres.RiskWake, error)
	UnsentHedges(context.Context, string, int64, int32) ([]hedge.Unsent, error)
	HasOpenProbes(context.Context, string) (bool, error)
}
type localStore struct{ *postgres.Store }

func (s localStore) change(ctx context.Context, fn func(context.Context, localFacts) error) error {
	return s.WithinFacts(ctx, func(f *postgres.Facts) error { return fn(ctx, f) })
}

type localSites struct {
	enabled features
	wheel   *localWheel
	*localScenario
	trading, control, ops *postgres.Store
	cert                  tls.Certificate
	rules                 id.Rules
	source                localSource
	observe               func(string, string, ops.Signal) bool
	syncSource            hedge.ControlStore
	inputs                desk.Inputs
	version               int64
}

func startSites(ctx context.Context, v localSetup, db localCluster) error {
	return assemble(ctx, v, db, secret(), secret())
}
func assemble(ctx context.Context, v localSetup, db localCluster, key, bank []byte) error {
	x, err := newScenario(time.Now().UTC().Truncate(time.Microsecond), materials().SyntheticVenue, key, bank)
	if err != nil {
		return err
	}
	wheel, err := configureWheel(x, v.root, localHedge, localMaterials)
	if err != nil {
		return err
	}
	users := profiles()
	if localMaterials != "" {
		x.peer, err = openPeer(localMaterials)
		if err != nil {
			return err
		}
		defer x.peer.release()
		if err = x.materialSetup(ctx, users); err != nil {
			return err
		}
	}
	if err = x.enroll(v.root, users); err != nil {
		return err
	}
	trading, control, opsStore := postgres.NewTrading(db.trading), postgres.New(db.control), postgres.NewProtected(db.ops, x.protector)
	r := &localSites{enabled: v.enabled, wheel: wheel, localScenario: x, cert: v.cert, trading: trading, control: control, ops: opsStore, source: localStore{trading}, observe: opsStore.ObserveSystem, syncSource: control,
		rules: id.Rules{Failures: 3, LoginPerMinute: 20, UserPerSecond: 30, ClientPerSecond: 100, Idle: 10 * time.Minute, Absolute: time.Hour}}
	return r.run(ctx, net.Listen)
}

// Exactly two fixed origins match the existing HTTPS preview proxies. A
// request token, Host or forwarded header cannot select another legal entity.
func (r *localSites) snapshot(entity string) desk.Inputs {
	if entity != issuer {
		return desk.Inputs{}
	}
	if r.wheel != nil {
		return r.wheel.snapshot()
	}
	if r.peer != nil && r.peer.venue != nil {
		return r.peer.venue.stock.desk(r.inputs)
	}
	return r.inputs
}
func (r *localSites) sessions(b httpapi.Browser, s *postgres.Store) httpapi.Sessions {
	auth := authn.Service{Repository: s, Verifier: r.auth, Rules: b.Rules}
	return httpapi.Sessions{Browser: b, Login: auth.Login, Lookup: s.Session}
}

func (r *localSites) bind(platform, operations net.Listener) (*server.Hertz, *server.Hertz, error) {
	secure := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{r.cert}}
	p := httpapi.Platform(tls.NewListener(platform, secure))
	o := httpapi.Operations(tls.NewListener(operations, secure))
	customer := httpapi.Browser{Site: id.Platform, Organization: issuer, Origin: "https://platform.localhost:5173", Rules: r.rules}
	operator := httpapi.Browser{Site: id.Operations, Organization: issuer, Origin: "https://ops.localhost:5174", Rules: r.rules}
	err := errors.Join(r.institution(p, customer, r.desk().Run), r.sessions(operator, r.ops).Bind(o),
		(httpapi.OpsConsole{Browser: operator, Run: r.ops.RunOperations}).Bind(o))
	return p, o, err
}

func (r *localSites) desk() postgres.Desk {
	return postgres.Desk{Trading: r.trading, Control: r.control, Snapshot: r.enabled.limit(r.snapshot)}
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

// The amounts are the harness's own. In every other build they are zero until
// the venue account has reported its real ones.
func balances() []postgres.Stock {
	stock := materials().SyntheticStock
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

// The default publisher and one-shot material rehearsals share this path.
// Continuous hedging owns both the live simulator book and its inventory.
func (r *localSites) publish(ctx context.Context, now time.Time) error {
	at := now.UTC().Truncate(time.Microsecond)
	var err error
	if r.peer != nil && r.peer.venue != nil {
		err = r.peer.venue.observe(ctx, r.source, at)
	} else {
		err = r.source.change(ctx, func(ctx context.Context, f localFacts) error {
			return observeLocal(ctx, f, balances(), at, r.version)
		})
	}
	if err != nil {
		return err
	}
	r.version++
	return r.source.PublishBook(ctx, localBook(r.inputs.Live[feed()], r.version, at))
}

// The main process captures and compares one cut per minute, outside the
// read-only desk. No statement is synthesized from the ledger. Missing
// external observations stay visible even when the scheduler is online.
func (r *localSites) reconcile(ctx context.Context, now time.Time) error {
	signal, err := r.readReconciliation(ctx, now)
	r.observe(issuer, "reconciliation", signal)
	return err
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

// This demo scans for outstanding work but cannot act on it. Mark the
// scanner unknown if any item requires intervention. Leave real venues
// and notification channels unreported.
func (r *localSites) sweep(ctx context.Context, now time.Time) error {
	signal, err := r.readSweep(ctx, now)
	r.observe(issuer, "sweep", signal)
	return err
}
func (r *localSites) readSweep(ctx context.Context, now time.Time) (ops.Signal, error) {
	at := now.UTC().Truncate(time.Microsecond)
	due, e1 := r.source.DueRisk(ctx, issuer, at, postgres.RiskWake{}, 1)
	queued, e2 := r.source.UnsentHedges(ctx, issuer, 0, 1)
	// Dispatch removes a plan from the unsent list and enqueues its probe
	// atomically. Check the queue last, including leased, deferred and manual
	// probes. Observing it must never claim a lease or advance recovery.
	open, e3 := r.source.HasOpenProbes(ctx, issuer)
	err := errors.Join(e1, e2, e3)
	signal := ops.Signal{At: at, Until: at.Add(15 * time.Second), State: "ONLINE"}
	if err != nil {
		signal.State = "DISCONNECTED"
	} else if open || len(due)+len(queued) > 0 {
		signal.State, signal.Pending = "UNKNOWN", true
	}
	return signal, err
}

func (r *localSites) run(ctx context.Context, listen func(string, string) (net.Listener, error)) error {
	if err := r.source.change(ctx, r.seed); err != nil {
		return err
	}
	session, err := r.source.OpenFeed(ctx, feed())
	if err != nil {
		return err
	}
	r.inputs = r.localScenario.snapshot(session)
	gate := hedge.NewGate(issuer, worker, r.writer)
	defer gate.Revoke()
	heartbeat := func(ctx context.Context, _ time.Time) error { return gate.Sync(ctx, r.syncSource) }
	if r.peer != nil && r.peer.policy != nil {
		shift := newPolicyHandoff(r, gate)
		defer shift.next.Revoke()
		heartbeat = shift.sync
	}
	if r.peer != nil && r.peer.venue != nil {
		v := r.peer.venue
		v.gate, v.check, v.acquire = gate, r.control.CheckHedgeWrite, r.trading.AcquireHedge
	}
	if r.wheel != nil {
		r.wheel.bind(gate, r.inputs, localStore{r.trading}, r.control.CheckHedgeWrite, r.observe)
	}
	return r.schedule(ctx, r.jobs(heartbeat), func(ctx context.Context) error {
		return pair(ctx, Config{Platform: "127.0.0.1:8080", Ops: "127.0.0.1:8081"}, listen, r.bind)
	})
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
	if r.peer != nil {
		g.Go(func() error { return r.peer.serve(ctx, r.acceptMaterial, time.Now) })
	}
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

func (r *localSites) jobs(heartbeat func(context.Context, time.Time) error) []localJob {
	reconcile := localJob{period: time.Minute, work: r.reconcile, monitor: true}
	if w := r.wheel; w != nil {
		return []localJob{
			{period: 250 * time.Millisecond, work: func(ctx context.Context, at time.Time) error { return w.heartbeat(ctx, at, heartbeat) }, monitor: true},
			{period: 250 * time.Millisecond, work: w.tick, monitor: true},
			reconcile,
		}
	}
	return []localJob{
		{period: 250 * time.Millisecond, work: heartbeat},
		{period: 5 * time.Second, work: r.publish},
		{period: 5 * time.Second, work: r.sweep, monitor: true},
		reconcile,
	}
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
