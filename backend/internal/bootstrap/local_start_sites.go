//go:build simulation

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
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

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
	r := &localSites{enabled: v.enabled, localScenario: x, cert: v.cert, trading: trading, control: control, ops: opsStore, halts: postgres.NewHalts(db.halts), source: localStore{trading}, syncSource: control,
		rules: id.Rules{Failures: 3, LoginPerMinute: 20, UserPerSecond: 30, ClientPerSecond: 100, Idle: 10 * time.Minute, Absolute: time.Hour}}
	r.wheel, r.observe = wheel, opsStore.ObserveSystem
	return r.run(ctx, net.Listen)
}

// Exactly two fixed origins match the existing HTTPS preview proxies. A
// request token, Host or forwarded header cannot select another legal entity.
func (r *localSites) view(entity string) desk.Inputs {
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

func (r *localSites) bind(platform, operations net.Listener) (*server.Hertz, *server.Hertz, error) {
	secure := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{r.cert}}
	p := httpapi.Platform(tls.NewListener(platform, secure))
	o := httpapi.Operations(tls.NewListener(operations, secure))
	customer := httpapi.Browser{Site: id.Platform, Organization: issuer, Origin: "https://platform.localhost:5173", Rules: r.rules}
	operator := httpapi.Browser{Site: id.Operations, Organization: issuer, Origin: "https://ops.localhost:5174", Rules: r.rules}
	err := errors.Join(r.institution(p, customer, r.halts.Desk(r.desk().Run)), r.sessions(operator, r.ops).Bind(o),
		(httpapi.OpsConsole{Browser: operator, Run: r.halts.Console(r.ops.RunOperations)}).Bind(o))
	return p, o, err
}

func (r *localSites) desk() postgres.Desk {
	return postgres.Desk{Trading: r.trading, Control: r.control, Snapshot: r.enabled.limit(r.view)}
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

// This demo scans for outstanding work but cannot act on it. Mark the
// scanner unknown if any item requires intervention. Leave real venues
// and notification channels unreported.
func (r *localSites) sweep(ctx context.Context, now time.Time) error {
	signal, err := r.readSweep(ctx, now)
	r.observe(issuer, "sweep", signal)
	return err
}

func (r *localSites) run(ctx context.Context, listen func(string, string) (net.Listener, error)) error {
	if err := r.source.change(ctx, r.seed); err != nil {
		return err
	}
	session, err := r.source.OpenFeed(ctx, feed())
	if err != nil {
		return err
	}
	r.inputs = r.snapshot(session)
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
		g, ctx := errgroup.WithContext(ctx)
		if r.peer != nil {
			g.Go(func() error { return r.peer.serve(ctx, r.acceptMaterial, time.Now) })
		}
		g.Go(func() error {
			return r.halts.Serve(ctx, func(ctx context.Context) error {
				return pair(ctx, Config{Platform: "127.0.0.1:8080", Ops: "127.0.0.1:8081"}, listen, r.bind)
			})
		})
		return g.Wait()
	})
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
