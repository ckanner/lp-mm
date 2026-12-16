//go:build integration

package integration

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/password"
	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
	"github.com/jackc/pgx/v5"
)

type authFixture struct {
	*database
	authn.Service
	request identity.Request
	user    identity.Profile
	secret  string
	seed    []byte
	down    string
}

func createAuthFixture(t *testing.T) authFixture {
	t.Helper()
	d := openDatabase(t)
	up, down := extendSchema(t, d, "00011_identity")
	requireOK(t, d.migrate(t.Context(), down))
	requireOK(t, d.migrate(t.Context(), up))
	vault, err := password.New(bytes.Repeat([]byte{10}, 32), 4)
	requireOK(t, err)
	r := identity.Request{Organization: "issuer", Surface: identity.Platform, Address: "127.0.0.1", RequestID: "fixture-1"}
	p := identity.Profile{Organization: "issuer", Principal: "alice", Role: identity.Customer, Account: "AC1", Accounts: []identity.Account{{ID: "AC1", Name: "示例账户"}}}
	f := authFixture{database: d, Service: authn.Service{Repository: postgres.New(d.a), Verifier: vault, Rules: identity.Rules{
		Failures: 3, LoginPerMinute: 60, UserPerSecond: 50, ClientPerSecond: 100, Idle: time.Minute, Absolute: 2 * time.Hour}},
		request: r, user: p, secret: rand.Text(), seed: make([]byte, 32), down: down}
	rand.Read(f.seed)
	c, err := vault.Enroll(p.Organization, p.Principal, f.secret, f.seed)
	requireOK(t, err)
	requireOK(t, f.update(t, postgres.IdentityChange{Profile: p, Enabled: true, Credential: c}))
	return f
}

func (f authFixture) update(t *testing.T, x postgres.IdentityChange) error {
	r := f.request
	r.Surface = identity.Operations
	return postgres.New(f.b).WithinFacts(t.Context(), func(f *postgres.Facts) error {
		_, err := f.PutIdentity(t.Context(), r, "admin", x)
		return err
	})
}

func (f authFixture) login(t *testing.T) authn.Ticket {
	t.Helper()
	ticket, err := f.Login(t.Context(), f.request, f.user.Principal, f.secret, f.code())
	requireOK(t, err)
	return ticket
}
func (f authFixture) code() string {
	// Independent dynamic truncation for the synthetic factor.
	data := hmac.New(sha256.New, f.seed)
	data.Write(binary.BigEndian.AppendUint64(nil, uint64(time.Now().Unix()/30)))
	sum := data.Sum(nil)
	code := binary.BigEndian.Uint32(sum[sum[31]%16:]) & 0x7fffffff
	return fmt.Sprintf("%06d", code%1000000)
}

func TestIdentityLifecycle(t *testing.T) {
	f := createAuthFixture(t)
	ctx := t.Context()
	store := postgres.New(f.a)
	issued := f.login(t)
	if issued.Revision != 1 || issued.Account != "AC1" || !issued.Matches(issued.CSRF()) {
		t.Fatal("invalid initial session")
	}
	next, err := store.Session(ctx, f.request, f.Rules, issued, identity.Renew)
	requireOK(t, err)
	if next.Cookie() == issued.Cookie() || next.Matches(issued.CSRF()) {
		t.Fatal("renewal did not rotate both secrets")
	}
	if _, err = store.Session(ctx, f.request, f.Rules, issued, identity.Current); !errors.Is(err, identity.ErrLogin) {
		t.Fatal("old token", err)
	}
	expect(t, f.b, "(SELECT count(*)=1 AND min(deadline-idle_until)>0 FROM access_sessions)")
	for _, scope := range []identity.Request{{Surface: identity.Operations, Organization: "issuer", Address: "127.0.0.1", RequestID: "wrong-site"}, {Surface: identity.Platform, Organization: "other", Address: "127.0.0.1", RequestID: "wrong-entity"}} {
		if _, err = store.Session(ctx, scope, f.Rules, next, identity.Current); !errors.Is(err, identity.ErrLogin) {
			t.Fatal(err)
		}
	}
	calls := 0
	action := func(_ *postgres.Facts, g postgres.Grant) error {
		calls++
		if g.Target != "AC1" || g.Principal != "alice" {
			t.Fatal("bad context")
		}
		return nil
	}
	for _, denied := range []identity.Access{{Action: identity.Trade, Account: "AC2"}, {Action: identity.Manual}, {Action: identity.CashReverse}, {Action: identity.Halt}} {
		if err = store.WithAccess(ctx, f.request, f.Rules, next, denied, action); !errors.Is(err, identity.ErrDenied) {
			t.Fatal(err)
		}
	}
	requireOK(t, store.WithAccess(ctx, f.request, f.Rules, next, identity.Access{Action: identity.Trade}, action))
	if calls != 1 {
		t.Fatal(calls)
	}
	x := postgres.IdentityChange{Profile: f.user, Expected: 1, Enabled: true}
	x.Profile.Role = identity.CustomerReader
	requireOK(t, f.update(t, x))
	if err = f.update(t, x); !errors.Is(err, postgres.ErrConflict) {
		t.Fatal("stale edit", err)
	}
	if err = store.WithAccess(ctx, f.request, f.Rules, next, identity.Access{Action: identity.Export}, action); !errors.Is(err, identity.ErrLogin) || calls != 1 {
		t.Fatal(err)
	}
	expect(t, f.b, `NOT EXISTS(SELECT FROM access_sessions) AND (SELECT count(*)=2 FROM access_revisions)
 AND (SELECT count(*)=4 FROM access_events WHERE outcome='DENIED') AND
 (SELECT count(*)=1 FROM access_events WHERE principal='alice' AND action='TRADE' AND target='AC1' AND outcome='OK')`)
	var log string
	requireOK(t, f.a.QueryRow(ctx, "SELECT json_agg(a.*)::text FROM access_events a").Scan(&log))
	for _, secret := range []string{issued.Cookie(), issued.CSRF(), next.Cookie(), next.CSRF(), f.secret, "encrypted_factor", "password_hash"} {
		if strings.Contains(log, secret) {
			t.Fatal("secret found in audit")
		}
	}
	for _, cmd := range []string{"DELETE FROM access_revisions", "UPDATE access_events SET action='UNKNOWN'"} {
		_, err = f.a.Exec(ctx, cmd)
		code(t, err, "LP003")
	}
	code(t, f.migrate(ctx, f.down), "LP007")
}

func TestIdentityOneFactorAndLock(t *testing.T) {
	f := createAuthFixture(t)
	ctx := t.Context()
	x, err := f.Repository.Challenge(ctx, f.request, "alice", f.Rules)
	requireOK(t, err)
	if _, err = f.Repository.Establish(ctx, f.request, "alice", f.Rules, authn.Proof{Revision: x.Revision + 1, Step: x.Step, Digest: authn.Issue().Digest()}); !errors.Is(err, identity.ErrLogin) {
		t.Fatal("proof must match the exact grant revision", err)
	}
	// Two workers validated the same factor outside their transactions.
	type result struct {
		ticket authn.Ticket
		err    error
	}
	ready := make(chan result, 2)
	for _, s := range []*postgres.Store{postgres.New(f.a), postgres.New(f.b)} {
		go func() {
			tk := authn.Issue()
			s0, e := s.Establish(ctx, f.request, "alice", f.Rules, authn.Proof{Revision: x.Revision, Step: x.Step, Digest: tk.Digest()})
			tk.Session = s0
			ready <- result{tk, e}
		}()
	}
	one, two := <-ready, <-ready
	if one.err != nil {
		one, two = two, one
	}
	if one.err != nil || !errors.Is(two.err, identity.ErrLogin) {
		t.Fatal(one.err, two.err)
	}
	expect(t, f.b, "(SELECT count(*)=1 FROM access_sessions) AND (SELECT failures=1 FROM access_users)")
	for range 2 {
		if _, err = f.Login(ctx, f.request, "alice", "deliberately-wrong", "123456"); !errors.Is(err, identity.ErrLogin) {
			t.Fatal(err)
		}
	}
	expect(t, f.b, "NOT EXISTS(SELECT FROM access_sessions) AND (SELECT failures=3 AND locked FROM access_users) AND (SELECT count(*)=1 FROM access_events WHERE alert)")
	x2 := postgres.IdentityChange{Profile: f.user, Expected: 1, Unlock: true, Enabled: true}
	requireOK(t, f.update(t, x2))
	expect(t, f.a, "(SELECT failures=0 AND NOT locked AND revision=2 AND last_step=$1 FROM access_users)", x.Step)
	if _, err = f.Repository.Establish(ctx, f.request, "alice", f.Rules, authn.Proof{Revision: 2, Step: x.Step, Digest: one.ticket.Digest()}); !errors.Is(err, identity.ErrLogin) {
		t.Fatal("replay after unlock", err)
	}
	x2.Enabled = false
	x2.Expected = 2
	requireOK(t, f.update(t, x2))
	if _, err = f.Repository.Establish(ctx, f.request, "alice", f.Rules, authn.Proof{Revision: 2, Step: x.Step + 1, Digest: one.ticket.Digest()}); !errors.Is(err, identity.ErrLogin) {
		t.Fatal("stale proof", err)
	}
	expect(t, f.a, "NOT EXISTS(SELECT FROM access_sessions) AND (SELECT NOT enabled FROM access_users)")
}

func TestIdentityMeterAndExpiry(t *testing.T) {
	f := createAuthFixture(t)
	ctx := t.Context()
	t0 := f.login(t)
	s := postgres.New(f.a)
	call := func(_ *postgres.Facts, _ postgres.Grant) error { return postgres.ErrCapacity }
	if err := s.WithAccess(ctx, f.request, f.Rules, t0, identity.Access{Action: identity.Trade}, call); !errors.Is(err, postgres.ErrCapacity) {
		t.Fatal(err)
	}
	expect(t, f.b, `(SELECT count(*)=1 FROM access_events WHERE action='TRADE' AND outcome='REJECTED') AND
 (SELECT count(*)=0 FROM access_events WHERE action='TRADE' AND outcome='OK')`)
	// Blocked admissions must never extend a session. Disable normal sliding
	// by setting the current idle deadline far beyond the configured minute.
	execute(t, f.a, "UPDATE access_sessions SET idle_until=deadline")
	for _, bucket := range []string{"USER", "CLIENT", "LOGIN"} {
		execute(t, f.b, "UPDATE access_limits SET window_no=window_no+1000000 WHERE bucket=$1", bucket)
		var err error
		if bucket == "LOGIN" {
			_, err = f.Repository.Challenge(ctx, f.request, "alice", f.Rules)
		} else {
			_, err = s.Session(ctx, f.request, f.Rules, t0, identity.Current)
		}
		if !errors.Is(err, identity.ErrLimited) {
			t.Fatal(bucket, err)
		}
		execute(t, f.b, "DELETE FROM access_limits WHERE bucket=$1", bucket)
	}
	expect(t, f.a, "(SELECT idle_until=deadline FROM access_sessions)")
	execute(t, f.a, "UPDATE access_sessions SET idle_until=1")
	for _, op := range []identity.Action{identity.Renew, identity.Current, identity.Logout} {
		if _, err := s.Session(ctx, f.request, f.Rules, t0, op); !errors.Is(err, identity.ErrLogin) {
			t.Fatal(op, err)
		}
	}
	expect(t, f.a, "(SELECT count(*)=3 FROM access_events WHERE outcome='LIMITED') AND (SELECT count(*)=3 FROM access_events WHERE outcome='EXPIRED')")
}

func TestIdentityConcurrentBudget(t *testing.T) {
	f := createAuthFixture(t)
	ctx := t.Context()
	// Two processes compete for one last slot in the exact same database
	// window. Validate both scopes and the rollover without wall-clock races.
	for _, x := range []struct{ bucket, subject string }{{"CLIENT", "AC1"}, {"USER", "alice"}, {"LOGIN", "127.0.0.1"}} {
		args := db.TryBudgetParams{EntityID: "issuer", Bucket: x.bucket, Subject: x.subject, Capacity: 2, WindowNo: 700}
		_, err := db.New(f.a).TryBudget(ctx, args)
		requireOK(t, err)
		result := make(chan error, 2)
		for _, conn := range []*pgx.Conn{f.a, f.b} {
			go func() { _, e := db.New(conn).TryBudget(ctx, args); result <- e }()
		}
		a, b := <-result, <-result
		if a != nil {
			a, b = b, a
		}
		if a != nil || !errors.Is(b, pgx.ErrNoRows) {
			t.Fatal(x.bucket, a, b)
		}
		args.WindowNo++
		n, err := db.New(f.a).TryBudget(ctx, args)
		if err != nil || n != 1 {
			t.Fatal(x.bucket, n, err)
		}
	}
	expect(t, f.a, "(SELECT count(*)=3 AND max(used)=1 FROM access_limits)")
	// Exercise the combined statement too. Only one CLIENT slot remains.
	// Both USER charges must persist, even when the second CLIENT is denied.
	m := db.MeterSessionParams{Entity: "issuer", Principal: "alice", WindowNo: 701, UserLimit: 3, Target: "AC1", ClientLimit: 2}
	type result struct {
		row db.MeterSessionRow
		err error
	}
	results := make(chan result, 2)
	for _, conn := range []*pgx.Conn{f.a, f.b} {
		go func() {
			row, err := db.New(conn).MeterSession(ctx, m)
			results <- result{row, err}
		}()
	}
	a, b := <-results, <-results
	if a.err != nil || b.err != nil || a.row.Slid || b.row.Slid || a.row.Admitted == b.row.Admitted {
		t.Fatal("one client slot", a, b)
	}
	expect(t, f.a, `(SELECT used=3 FROM access_limits WHERE bucket='USER' AND subject='alice')
 AND (SELECT used=2 FROM access_limits WHERE bucket='CLIENT' AND subject='AC1')`)
	m.Target = "AC2"
	row, err := db.New(f.a).MeterSession(ctx, m)
	if err != nil || row.Admitted || row.Slid {
		t.Fatal("USER denial", err, row)
	}
	m.WindowNo++
	m.Target = ""
	row, err = db.New(f.a).MeterSession(ctx, m)
	if err != nil || !row.Admitted || row.Slid {
		t.Fatal("role-only renewal", err, row)
	}
	expect(t, f.b, `(SELECT count(*)=1 FROM access_limits WHERE bucket='CLIENT')
 AND (SELECT window_no=702 AND used=1 FROM access_limits WHERE bucket='USER')`)
}

// Confirm both lock modes sample time after a conflicting update has
// committed. A clock projected inside SELECT ... FOR UPDATE can be stale.
func checkSessionClock(t *testing.T, f authFixture, session authn.Ticket, exclusive bool) {
	t.Helper()
	ctx := t.Context()
	tx, err := f.a.Begin(ctx)
	requireOK(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, "SELECT FROM access_sessions FOR UPDATE")
	requireOK(t, err)
	pid := int32(f.b.PgConn().PID())
	wait := make(chan error, 1)
	var row db.ReadSessionRow
	go func() {
		q := db.New(f.b)
		input := db.ReadSessionParams{Digest: session.Digest(), EntityID: "issuer", Site: "platform"}
		if exclusive {
			r, e := q.LockSession(ctx, db.LockSessionParams(input))
			row = db.ReadSessionRow(r)
			wait <- e
		} else {
			var e error
			row, e = q.ReadSession(ctx, input)
			wait <- e
		}
	}()
	for {
		var blocked bool
		requireOK(t, tx.QueryRow(ctx, "SELECT pg_backend_pid()=ANY(pg_blocking_pids($1::int))", pid).Scan(&blocked))
		if blocked {
			break
		}
		select {
		case e := <-wait:
			t.Fatalf("session read did not wait: %v", e)
		default:
		}
	}
	_, err = tx.Exec(ctx, "SELECT pg_sleep(0.005)")
	requireOK(t, err)
	var bound int64
	requireOK(t, tx.QueryRow(ctx, `UPDATE access_sessions
 SET idle_until=floor(extract(epoch FROM clock_timestamp())*1000)::bigint RETURNING idle_until`).Scan(&bound))
	requireOK(t, tx.Commit(ctx))
	requireOK(t, <-wait)
	if row.IdleUntil != bound || row.AtMs < bound {
		t.Fatalf("stale grant after contention, exclusive=%t", exclusive)
	}
}

func TestIdentityTransactionBoundary(t *testing.T) {
	f := createAuthFixture(t)
	ctx := t.Context()
	session := f.login(t)
	checkSessionClock(t, f, session, true)
	checkSessionClock(t, f, session, false)
	s := postgres.New(f.a)
	calls := 0
	run := func() error {
		return s.WithAccess(ctx, f.request, f.Rules, session, identity.Access{Action: identity.Trade}, func(_ *postgres.Facts, g postgres.Grant) error {
			calls++
			// NOWAIT proves administration cannot pass a grant check halfway
			// through a ledger transaction, even on another connection.
			for _, table := range []string{"access_users", "access_sessions"} {
				_, err := f.b.Exec(ctx, "SELECT 1 FROM "+table+" FOR UPDATE NOWAIT")
				code(t, err, "55P03")
			}
			execute(t, f.b, "SELECT pg_sleep_until($1::timestamptz+interval '5 milliseconds')", g.ExpiresAt)
			return nil
		})
	}
	execute(t, f.a, `UPDATE access_sessions SET idle_until=ms,deadline=ms
 FROM (SELECT floor(extract(epoch FROM clock_timestamp())*1000)::bigint+1000 ms) d`)
	if err := run(); !errors.Is(err, identity.ErrLogin) || calls != 1 {
		t.Fatal(err, calls)
	}
	if err := run(); !errors.Is(err, identity.ErrLogin) || calls != 1 {
		t.Fatal(err, calls)
	}
	expect(t, f.a, `(SELECT count(*)=0 FROM access_events WHERE action='TRADE' AND outcome='OK')
 AND (SELECT count(*)=1 FROM access_events WHERE action='TRADE' AND outcome='REJECTED')`)
}
