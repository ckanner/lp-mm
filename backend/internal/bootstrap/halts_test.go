package bootstrap

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// stuckPool cannot close before its line is given up.
type stuckPool struct {
	localDB
	silence time.Duration
}

func (p stuckPool) Close() { time.Sleep(p.silence) }

func TestProcessLeavesSilentPools(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, c := range []struct{ silence, want time.Duration }{{time.Second, 2 * time.Second}, {20 * time.Second, farewell}} {
			at := time.Now()
			parted([]localDB{stuckPool{silence: c.silence}, stuckPool{silence: c.silence}})
			if time.Since(at) != c.want {
				t.Error(c.silence, time.Since(at))
			}
			time.Sleep(time.Minute)
		}
	})
}

// Only the sites that can stop trading have connections for it. What their requests leave
// behind on a silent line ends in the database.
func TestHaltsHaveTheirPool(t *testing.T) {
	d := &runtimeTrial{}
	r := runtimeFixture(t)
	r.WalletAddr, r.WalletOrigin = "127.0.0.1:8082", "https://wallet.localhost:5175"
	deps := d.dependencies()
	var opened []*pgxpool.Config
	deps.pool = func(_ context.Context, cfg *pgxpool.Config) (localDB, error) {
		opened = append(opened, cfg)
		return stuckPool{localDB: d}, nil
	}
	for _, action := range []string{"migrate", "seed"} {
		r.Action = action
		checkLocal(t, r.start(t.Context(), deps, nil))
	}
	ephemeralCert(t, r.Root)
	for action, halting := range map[string]bool{"platform": true, "ops": true, "serve": true, "wallet": false, "worker": false} {
		opened, r.Action, r.Market = nil, action, ""
		if action == "worker" || action == "serve" {
			r.Market = "multi"
		}
		served := false
		deps.serve = func(_ context.Context, _ persistentConfig, db localCluster) error {
			served = true
			if (db.halts != nil) != halting || db.trading == nil || db.control == nil || db.ops == nil {
				t.Error("pools of", action)
			}
			return nil
		}
		checkLocal(t, r.start(t.Context(), deps, nil))
		idle, count := "", 3
		if halting {
			idle, count = "10s", 4
		}
		if !served || len(opened) != count {
			t.Fatal("started", action, served, len(opened))
		}
		for i, cfg := range opened {
			whole, size := "", int32(5)
			if i == 3 {
				whole, size = "4s", 20
			}
			if p := cfg.ConnConfig.RuntimeParams; cfg.MaxConns != size || p["transaction_timeout"] != whole || p["idle_in_transaction_session_timeout"] != idle || cfg.AfterConnect == nil {
				t.Error("pool", action, i, cfg.MaxConns, p)
			}
		}
	}
}
