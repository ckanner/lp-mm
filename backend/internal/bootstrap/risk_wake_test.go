package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
)

type noticeFixture struct {
	*runtimeTrial
	notifications int
}

func (n *noticeFixture) Close(context.Context) error { n.closed++; return nil }
func (n *noticeFixture) WaitForNotification(context.Context) (*pgconn.Notification, error) {
	n.notifications++
	if n.notifications > 3 {
		return nil, errStep
	}
	return &pgconn.Notification{Channel: "lpmm_testnet_risk"}, nil
}

func localListener(t *testing.T) riskListener {
	t.Helper()
	cfg, err := pgx.ParseConfig("host=" + t.TempDir() + " connect_timeout=1 sslmode=disable")
	checkLocal(t, err)
	return riskListener{config: cfg, fingerprint: "key"}
}

func TestRiskNotices(t *testing.T) {
	l := localListener(t)
	scripts, err := embeddedMigrations()
	checkLocal(t, err)
	for _, stage := range []string{"connect", "identity", "listen", "burst"} {
		n := &noticeFixture{runtimeTrial: &runtimeTrial{installed: true, keyHash: l.fingerprint, invalid: stage == "identity"}}
		for i, m := range scripts {
			n.history = append(n.history, fmt.Sprintf("%d:%s:%s", i+1, m.Name, m.Digest))
		}
		if stage == "listen" {
			n.failExec = "LISTEN lpmm_testnet_risk"
		}
		wake := make(chan struct{}, 1)
		l.watch(t.Context(), wake, func(_ context.Context, c *pgx.ConnConfig) (noticeConn, error) {
			if c == l.config || c.Host != l.config.Host {
				t.Fatal("config")
			}
			if stage == "connect" {
				return nil, errStep
			}
			return n, nil
		})
		if (n.closed == 1) != (stage != "connect") || (len(wake) == 1) != (stage == "burst") || (n.notifications == 4) != (stage == "burst") || (n.writes == 1) != (stage == "listen" || stage == "burst") {
			t.Fatal(stage, n.closed, n.notifications, n.writes)
		}
	}
	// A dead local socket must never impede the independent timer or shutdown.
	if _, err := connectRisk(t.Context(), l.config); err == nil {
		t.Fatal("unexpected server")
	}
	ch, stop := l.start(t.Context())
	stop()
	if len(ch) > 0 {
		t.Fatal("spurious notification")
	}
}

func TestRiskWakeJob(t *testing.T) {
	wake := make(chan struct{}, 1)
	wake <- struct{}{}
	job := localJob{wake: wake, work: func(_ context.Context, at time.Time) error {
		if at.IsZero() {
			t.Fatal("time")
		}
		return errStep
	}}
	if job.periodic(t.Context(), nil) != errStep {
		t.Fatal("did not wake")
	}
	close(wake)
	checkLocal(t, job.periodic(t.Context(), nil))
	r := persistentService{notices: localListener(t), mode: "testnet", sandbox: newFixture(), localSites: testSites(t, &seedTrace{t: t}), db: localCluster{control: &pauseDB{}}}
	r.trading = postgres.New(&fakeDatabase{start: errStep})
	r.wake = make(chan struct{}, 1)
	j := r.inventoryTask(hedge.NewGate(issuer, worker, r.writer))
	if j.period != 250*time.Millisecond || j.wake != r.wake {
		t.Fatal("missing fallback")
	}
	r.wake = nil
	if !errors.Is(r.worker(t.Context(), nil), errStep) {
		t.Fatal("missing recovery guard")
	}
	// A worker started within a pause waits before it does anything else.
	at := time.Now()
	r.sandbox.PauseUntil(at.Add(80 * time.Millisecond))
	if !errors.Is(r.worker(t.Context(), nil), errStep) || time.Since(at) < 80*time.Millisecond {
		t.Fatal("did not wait for the exchange")
	}
	r.db.control = &pauseDB{err: errConfig}
	if !errors.Is(r.worker(t.Context(), nil), errConfig) {
		t.Fatal("ignored an unreadable pause")
	}
}

func TestRiskFastCycle(t *testing.T) {
	for _, stage := range []string{"send", "lost-notice", "idle", "readonly", "revision", "round", "expired", "stopped", "lost-leader", "cut", "open", "pending", "unsent", "reserved", "bad-book", "invalidated", "late-refresh"} {
		t.Run(stage, func(t *testing.T) {
			w, d, v := trialTest(t)
			now := time.Now()
			checkLocal(t, w.cycle(t.Context(), now))
			if len(v.sent) > 0 || w.warmRevision != 18 || w.next.Sub(now) != 5*time.Second {
				t.Fatal("startup")
			}
			d.cut.revision++
			d.cut.at = now.Add(10 * time.Millisecond)
			v.failure = "snapshot"
			at := d.cut.at
			switch stage {
			case "lost-notice":
				at = now.Add(250 * time.Millisecond)
			case "idle":
				d.dueList = nil
			case "readonly":
				v.readonly = true
			case "revision":
				d.cut.revision++
			case "round":
				d.cut.round++
			case "expired":
				d.cut.at = w.next
			case "stopped":
				d.cut.stopped = true
			case "lost-leader":
				d.cut.leader = false
			case "cut", "pending", "unsent":
				d.fail = stage
			case "open":
				d.open = true
			case "reserved":
				d.queue = []hedge.Unsent{{ID: 1}}
			case "bad-book":
				d.fail = "origin"
			case "invalidated":
				v.failure = "validate"
			case "late-refresh":
				at = w.next
			}
			err := w.cycle(t.Context(), at)
			fails := stage == "cut" || stage == "pending" || stage == "unsent" || stage == "bad-book" || stage == "invalidated" || stage == "late-refresh"
			sends := stage == "send" || stage == "lost-notice"
			reserves := sends || stage == "invalidated"
			if d.snapshot.Intent.Valid() != reserves || (len(v.validated) == 1) != reserves {
				t.Fatal("unexpected reservation or order preflight", stage, d.history)
			}
			if (err != nil) != fails || (len(v.sent) == 1) != sends || (sends && !d.open) || len(d.stocks) != 2 {
				t.Fatal(stage, err, d.history, len(v.sent))
			}
			if sends || stage == "invalidated" || stage == "late-refresh" {
				if w.warmRevision != 0 {
					t.Fatal("reused snapshot")
				}
				checkLocal(t, w.cycle(t.Context(), at.Add(time.Millisecond)))
				if len(v.sent) > 1 || len(v.validated) > 1 {
					t.Fatal("duplicate action")
				}
			}
		})
	}
}
