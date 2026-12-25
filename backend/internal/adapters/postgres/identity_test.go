package postgres

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

var authReq = identity.Request{Organization: "issuer", RequestID: "req", Address: "127.0.0.1", Surface: identity.Platform}
var authPolicy = identity.Rules{Failures: 4, LoginPerMinute: 30, UserPerSecond: 12, ClientPerSecond: 31, Idle: time.Minute, Absolute: time.Hour}
var accessProfile = identity.Profile{Organization: "issuer", Principal: "alice", Role: identity.Customer, Account: "ac", Accounts: []identity.Account{{ID: "ac", Name: "示例"}}}
var auditSQL = countOf("AuditAccess", 1)
var clockSQL = rowOf("IdentityTime", int64(300000))
var meterSQL = rowOf("MeterSession", true, true)
var activeSQL = countOf("AuditActiveAccess", 1)
var expiredSQL = countOf("AuditActiveAccess", 0)
var limitSQL = rowOf("TryBudget", int32(1))

func TestEnrollAndRevoke(t *testing.T) {
	r := authReq
	r.Surface = identity.Operations
	x := IdentityChange{Profile: accessProfile, Enabled: true, Credential: identity.Credential{Salt: make([]byte, 16), Hash: make([]byte, 32), Box: make([]byte, 60)}}
	change := func(f *Facts) error { _, err := f.PutIdentity(t.Context(), r, "admin", x); return err }
	tail := []sqlStep{countOf("SaveIdentityHistory", 1), auditSQL}
	create := append([]sqlStep{rowOf("CreateIdentity", int64(1))}, tail...)
	runSQL(t, create, change, nil)
	interruptSQL(t, create, change)
	x.Expected = 1
	runSQL(t, nil, change, identity.ErrInvalid)
	x.Credential = identity.Credential{}
	edit := append([]sqlStep{rowOf("ChangeIdentity", int64(2)), countOf("DropPrincipalSessions", 1)}, tail...)
	runSQL(t, edit, change, nil)
	interruptSQL(t, edit, change)
	runSQL(t, []sqlStep{sqlError("ChangeIdentity", pgx.ErrNoRows)}, change, ErrConflict)
	x.Profile.Principal = "admin"
	runSQL(t, nil, change, identity.ErrInvalid)
}

type authCase func(*Store) error

func runAccess(t *testing.T, steps []sqlStep, fn authCase, want error, commits int) {
	t.Helper()
	tx := &scriptTx{fakeTx: &fakeTx{t: t}, script: steps}
	for _, k := range steps {
		tx.steps = append(tx.steps, k.step)
	}
	got := fn(New(tx))
	if !errors.Is(got, want) || len(tx.script) > 0 || tx.commit+tx.rollback != tx.begin || tx.commit != commits {
		t.Fatalf("got %v, want %v, remaining %d, commits %d want %d", got, want, len(tx.script), tx.commit, commits)
	}
}
func breakAccess(t *testing.T, steps []sqlStep, fn authCase) {
	t.Helper()
	for i, k := range steps {
		runAccess(t, append(slices.Clone(steps[:i]), sqlError(k.name, io.EOF)), fn, io.EOF, 0)
	}
}

func TestChallengeBeforeDerivation(t *testing.T) {
	fn := func(s *Store) error {
		c, err := s.Challenge(t.Context(), authReq, "alice", authPolicy)
		if err != nil && c.Revision != 0 {
			t.Error("challenge leaked")
		}
		return err
	}
	path := []sqlStep{clockSQL, limitSQL, rowOf("LoginSecret", int64(1), []byte("salt"), []byte("secret"), []byte("factor"), int64(10)), auditSQL}
	runAccess(t, path, fn, nil, 1)
	breakAccess(t, path, fn)
	runAccess(t, []sqlStep{clockSQL, limitSQL, sqlError("LoginSecret", pgx.ErrNoRows), auditSQL}, fn, nil, 1)
	runAccess(t, []sqlStep{clockSQL, sqlError("TryBudget", pgx.ErrNoRows), auditSQL}, fn, identity.ErrLimited, 1)
}

func TestLockedIdentityProof(t *testing.T) {
	ctx := t.Context()
	x := authn.Proof{Revision: 1, Step: 10, Digest: authn.Issue().Digest()}
	f := func(s *Store) error {
		sess, err := s.Establish(ctx, authReq, "alice", authPolicy, x)
		if err != nil && sess.Principal != "" || err == nil && (sess.Principal != "alice" || sess.ExpiresAt.UnixMilli() != 360000) {
			t.Fatal(sess, err)
		}
		return err
	}
	row := func(p identity.Profile, enabled, locked bool, step int64) sqlStep {
		return rowOf("LockIdentity", int64(1), asJSON(p), enabled, locked, step)
	}
	fresh := row(accessProfile, true, false, 8)
	ok := []sqlStep{fresh, clockSQL, countOf("ConfirmFactor", 1), countOf("CreateSession", 1), auditSQL}
	runAccess(t, ok, f, nil, 1)
	breakAccess(t, ok, f)
	x.Step = 9
	runAccess(t, ok, f, nil, 1)
	ops := accessProfile
	ops.Role = identity.Operator
	ops.Account = ""
	for _, step := range []sqlStep{row(accessProfile, false, false, 0), row(accessProfile, true, true, 0), row(ops, true, false, 0), sqlError("LockIdentity", pgx.ErrNoRows)} {
		runAccess(t, []sqlStep{step, auditSQL}, f, identity.ErrLogin, 1)
	}
	malformed := accessProfile
	malformed.Principal = "other"
	runAccess(t, []sqlStep{row(malformed, true, false, 8)}, f, identity.ErrInvalid, 0)
	x.Revision = 2
	runAccess(t, []sqlStep{fresh, auditSQL}, f, identity.ErrLogin, 1)
	x.Revision = 1
	for _, bad := range []int64{11, 8, 0} {
		x.Step = bad
		lock := []sqlStep{fresh, clockSQL, rowOf("LoginFailure", true), countOf("DropPrincipalSessions", 3), auditSQL}
		runAccess(t, lock, f, identity.ErrLogin, 1)
		breakAccess(t, lock, f)
		runAccess(t, []sqlStep{fresh, clockSQL, rowOf("LoginFailure", false), auditSQL}, f, identity.ErrLogin, 1)
	}
	x.Step = 7
	runAccess(t, []sqlStep{row(accessProfile, true, false, 0), clockSQL, rowOf("LoginFailure", false), auditSQL}, f, identity.ErrLogin, 1)
}

func sessionSQL(name string, p identity.Profile, until int64) sqlStep {
	return rowOf(name, p.Principal, int64(1), asJSON(p), until, int64(330000), int64(300000))
}
func TestSessionAdmissionLimits(t *testing.T) {
	tk := authn.Issue()
	action := identity.Current
	q := authReq
	invoke := func(s *Store) error {
		out, err := s.Session(t.Context(), q, authPolicy, tk, action)
		if err != nil && out.Cookie() != "" {
			t.Fatal("disclosed failed ticket")
		}
		if err == nil {
			if action == identity.Logout && out.Cookie() != "" || action == identity.Current && out.Cookie() != tk.Cookie() || action == identity.Renew && out.Cookie() == tk.Cookie() {
				t.Fatal(action)
			}
			if action != identity.Logout && out.ExpiresAt.UnixMilli() != 330000 {
				t.Fatal("slid past absolute deadline")
			}
		}
		return err
	}
	lock := sessionSQL("LockSession", accessProfile, 320000)
	common := []sqlStep{lock, meterSQL}
	cases := []sqlStep{auditSQL}
	runAccess(t, slices.Concat(common, cases), invoke, nil, 1)
	breakAccess(t, slices.Concat(common, cases), invoke)
	runAccess(t, []sqlStep{sqlError("LockSession", pgx.ErrNoRows), auditSQL}, invoke, identity.ErrLogin, 1)
	runAccess(t, []sqlStep{sessionSQL("LockSession", accessProfile, 300000), auditSQL}, invoke, identity.ErrLogin, 1)
	runAccess(t, []sqlStep{sessionSQL("LockSession", identity.Profile{}, 320000)}, invoke, identity.ErrInvalid, 0)
	runAccess(t, []sqlStep{lock, rowOf("MeterSession", false, false), auditSQL}, invoke, identity.ErrLimited, 1)
	for _, bad := range []sqlStep{rowOf("MeterSession", true, false), rowOf("MeterSession", false, true)} {
		runAccess(t, []sqlStep{lock, bad}, invoke, ErrInvalid, 0)
	}
	action = identity.Renew
	runAccess(t, []sqlStep{lock, meterSQL}, invoke, ErrInvalid, 0)
	path := []sqlStep{lock, rowOf("MeterSession", true, false), countOf("DropSession", 1), countOf("CreateSession", 1), auditSQL}
	runAccess(t, path, invoke, nil, 1)
	breakAccess(t, path, invoke)
	action = identity.Logout
	runAccess(t, []sqlStep{lock, countOf("DropSession", 1), auditSQL}, invoke, nil, 1)
	q.RequestID = ""
	runAccess(t, nil, invoke, identity.ErrInvalid, 0)
	action = identity.Read
	runAccess(t, nil, invoke, identity.ErrDenied, 0)
}

func TestBusinessScopeAndRevocation(t *testing.T) {
	ctx := context.Background()
	tk := authn.Issue()
	x := identity.Access{Action: identity.Trade}
	var called int
	var fail error
	run := func(s *Store) error {
		called = 0
		return s.WithAccess(ctx, authReq, authPolicy, tk, x, func(_ *Facts, g Grant) error {
			called++
			if g.Target != "ac" && x.Action != identity.Halt {
				t.Fatal("wrong scope")
			}
			return fail
		})
	}
	a := sessionSQL("LockSession", accessProfile, 320000)
	b := sessionSQL("ReadSession", accessProfile, 320000)
	check := []sqlStep{a, meterSQL, auditSQL}
	use := []sqlStep{b, activeSQL}
	runAccess(t, slices.Concat(check, use), run, nil, 2)
	if called != 1 {
		t.Fatal("did not call")
	}
	for i, k := range use {
		runAccess(t, slices.Concat(check, use[:i], []sqlStep{sqlError(k.name, io.EOF), auditSQL}), run, io.EOF, 2)
	}
	runAccess(t, slices.Concat(check, []sqlStep{sqlError("ReadSession", pgx.ErrNoRows), auditSQL}), run, identity.ErrLogin, 2)
	if called != 0 {
		t.Fatal("revoked session used")
	}
	runAccess(t, slices.Concat(check, []sqlStep{b, expiredSQL, auditSQL}), run, identity.ErrLogin, 2)
	fail = ErrInvalid
	runAccess(t, slices.Concat(check, []sqlStep{b, auditSQL}), run, ErrInvalid, 2)
	runAccess(t, slices.Concat(check, []sqlStep{b, sqlError("AuditAccess", io.EOF)}), run, io.EOF, 1)
	if called != 1 {
		t.Fatal("wrong work count")
	}
	fail = nil
	x.Account = "other"
	runAccess(t, []sqlStep{a, auditSQL}, run, identity.ErrDenied, 1)
	if called != 0 {
		t.Fatal("unauthorized action")
	}
	x = identity.Access{Action: identity.Halt}
	dealer := accessProfile
	dealer.Account = ""
	dealer.Role = identity.Trader
	rd := sessionSQL("ReadSession", dealer, 320000)
	runAccess(t, []sqlStep{rd, auditSQL, rd, activeSQL}, run, nil, 2)
	x.Action = identity.Renew
	runAccess(t, nil, run, identity.ErrDenied, 0)
}

// What the database has rolled back for certain starts again on the operations
// site, with the grant as it is by then. Only the last failure is recorded.
func TestOperationsAfterDeadlock(t *testing.T) {
	staff := accessProfile
	staff.Role, staff.Account, staff.Accounts, staff.Grants = identity.Operator, "", nil, []string{"WALLET_COMPLIANCE"}
	r, tk, calls := authReq, authn.Issue(), 0
	r.Surface = identity.Operations
	lost := func(tries int, how error) authCase {
		return func(s *Store) error {
			calls = 0
			return s.WithAccess(t.Context(), r, authPolicy, tk, identity.Access{Action: identity.Configure, Resource: "WALLET_COMPLIANCE"}, func(*Facts, Grant) error {
				if calls++; calls <= tries {
					return how
				}
				return nil
			})
		}
	}
	admitted := []sqlStep{sessionSQL("LockSession", staff, 320000), meterSQL, auditSQL}
	read := sessionSQL("ReadSession", staff, 320000)
	demoted := staff
	demoted.Grants = nil
	for _, c := range []struct {
		name           string
		after          []sqlStep
		do             authCase
		want           error
		commits, calls int
	}{
		{"twice", []sqlStep{read, read, read, activeSQL}, lost(2, deadlock), nil, 2, 3},
		{"every time", []sqlStep{read, read, read, auditSQL}, lost(9, deadlock), deadlock, 2, 3},
		{"no longer allowed", []sqlStep{read, sessionSQL("ReadSession", demoted, 320000), auditSQL}, lost(9, deadlock), identity.ErrDenied, 2, 1},
		{"nobody knows", []sqlStep{read}, lost(9, errors.Join(ErrCommitUnknown, io.EOF)), ErrCommitUnknown, 1, 1},
		{"refused", []sqlStep{read, auditSQL}, lost(9, ErrConflict), ErrConflict, 2, 1},
	} {
		if runAccess(t, slices.Concat(admitted, c.after), c.do, c.want, c.commits); calls != c.calls {
			t.Fatalf("%s: tried %d times", c.name, calls)
		}
	}
	// A customer may not wait behind his own request.
	x := identity.Access{Action: identity.Trade}
	runAccess(t, []sqlStep{sessionSQL("LockSession", accessProfile, 320000), meterSQL, auditSQL, sessionSQL("ReadSession", accessProfile, 320000), auditSQL}, func(s *Store) error {
		return s.WithAccess(t.Context(), authReq, authPolicy, tk, x, func(*Facts, Grant) error { return deadlock })
	}, deadlock, 2)
}
