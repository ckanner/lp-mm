//go:build integration && pgrestart

package integration

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestBandCrashAndExpiry(t *testing.T) {
	// Each case has its own schema. Only this disposable Unix-socket cluster
	// is ever stopped, even if the calling environment provided a test DSN.
	dsn, ctl := crashCluster(t)
	t.Setenv("LPMM_TEST_DSN", dsn)
	runBandPending(t, func(t *testing.T, d *database) *pgx.Conn {
		ctx := t.Context()
		var cluster string
		var started time.Time
		requireOK(t, d.a.QueryRow(ctx, `SELECT system_identifier::text, pg_postmaster_start_time()
 FROM pg_control_system() WHERE current_setting('fsync')='on' AND current_setting('synchronous_commit')='on'`).Scan(&cluster, &started))

		// Leave both sessions live so a reconnect alone cannot pass this test.
		requireOK(t, ctl("stop", "-m", "immediate"))
		requireOK(t, ctl("start"))
		if d.a.Ping(ctx) == nil || d.b.Ping(ctx) == nil {
			t.Fatal("pre-crash session survived immediate shutdown")
		}
		after := connect(t, d.cfg)
		expect(t, after, `(SELECT system_identifier::text=$1 FROM pg_control_system())
 AND pg_postmaster_start_time()>$2 AND NOT pg_is_in_recovery()`, cluster, started)
		return after
	})
}
