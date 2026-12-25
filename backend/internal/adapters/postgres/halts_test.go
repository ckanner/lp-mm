package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/app/halts"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

func haltScript(t *testing.T, steps ...sqlStep) *scriptTx {
	tx := &scriptTx{fakeTx: &fakeTx{t: t}, script: steps}
	for _, s := range steps {
		tx.steps = append(tx.steps, s.step)
	}
	return tx
}

// refusingLine answers nobody.
type refusingLine struct{ err error }

func (l refusingLine) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) { return nil, l.err }

// Both sites send a halt over its own connections, with the moment it arrived.
func TestHaltsOfBothSites(t *testing.T) {
	dealer := id.Profile{Organization: "issuer", Principal: "dealer", Role: id.Trader, Accounts: accessProfile.Accounts}
	lead := id.Profile{Organization: "issuer", Principal: "admin", Role: id.Operator, TradingLead: true, Grants: []string{"OPS_CONTEXT", "CONFIG_READ", "HALT", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"}, Accounts: accessProfile.Accounts}
	note := countOf("AuditHalt", 1)
	synctest.Test(t, func(t *testing.T) {
		stopped := []sqlStep{countOf("EnsureExecutionLock", 1), rowOf("LockExecution", "issuer"), sqlError("ExecutionCommand", pgx.ErrNoRows), rowOf("AppendExecution", int64(1), orderUS)}
		session := haltSQL(dealer, -1, -1, 0)
		tx := haltScript(t, append(append([]sqlStep{session, note, session}, stopped...), rowOf("DeskControl", "stop", int64(1), "", true, orderUS, []string{"n"}, []string{"n"}, []int64{orderUS}), note)...)
		out, err := NewHalts(tx).Desk(func(context.Context, id.Request, id.Rules, authn.Ticket, desk.Input) (desk.Output, error) {
			t.Error("a halt took the common way")
			return desk.Output{}, nil
		})(t.Context(), authReq, authPolicy, authn.Issue(), desk.Input{Task: desk.Halt, Reference: "stop"})
		if err != nil || out.Progress.ID != "stop" || len(tx.script) != 0 {
			t.Fatal(out, err, len(tx.script))
		}
		req := authReq
		req.Surface = id.Operations
		session = haltSQL(lead, -1, -1, 0)
		tx = haltScript(t, append(append([]sqlStep{session, note, session, opClaim()}, stopped...), opSave(), note)...)
		data, err := NewHalts(tx).Console(func(context.Context, id.Request, id.Rules, authn.Ticket, ops.Request) (any, error) {
			t.Error("a halt took the common way")
			return nil, nil
		})(t.Context(), req, authPolicy, authn.Issue(), ops.Request{Command: board.Halt{OperationID: "stop", Reason: "emergency"}})
		if r, _ := data.(ops.Receipt); err != nil || r.OperationID != "stop" || len(tx.script) != 0 {
			t.Fatal(data, err, len(tx.script))
		}
	})
}

// Everything else goes on as before. Whoever a trader's or the staff's page belongs to has
// a place of his own, which no customer gets.
func TestHaltsKnowTheirPeople(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The places of strangers are taken. Only somebody known still finds one, and one only.
		stop := func(send func(authn.Ticket, string) error, tk authn.Ticket) int {
			t.Helper()
			for range halts.Strangers {
				if err := send(authn.Issue(), "n"); errors.Is(err, id.ErrLimited) {
					t.Error("no place for a stranger")
				}
			}
			for n := range 9 {
				if err := send(tk, fmt.Sprint("n", n)); errors.Is(err, id.ErrLimited) {
					return n
				}
			}
			return -1
		}
		staff := authReq
		staff.Surface = id.Operations
		// What was lost is told to a line that does not answer, until the process ends.
		ended := func(h Halts) {
			t.Helper()
			time.Sleep(halts.Limit)
			at := time.Now()
			if err := h.Serve(t.Context(), func(context.Context) error { return nil }); err != nil || time.Since(at) != halts.Grace {
				t.Error("the process does not end", err, time.Since(at))
			}
		}
		brief := func() context.Context {
			ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
			t.Cleanup(cancel)
			return ctx
		}
		for _, c := range []struct {
			task desk.Task
			err  error
			want int
		}{{desk.Control, nil, 1}, {desk.Positions, nil, 1}, {desk.Control, id.ErrLogin, 0}, {desk.Pairs, nil, 0}} {
			h, tk := NewHalts(refusingLine{io.EOF}), authn.Issue()
			run := h.Desk(func(_ context.Context, r id.Request, p id.Rules, k authn.Ticket, in desk.Input) (desk.Output, error) {
				if r != authReq || p != authPolicy || k.Cookie() != tk.Cookie() || in.Task != c.task {
					t.Error("changed the question")
				}
				return desk.Output{ServerTime: time.Unix(7, 0)}, c.err
			})
			in := desk.Input{Task: c.task}
			if c.task == desk.Pairs {
				in.Target = "ac"
			}
			if out, err := run(t.Context(), authReq, authPolicy, tk, in); err != c.err || out.ServerTime != time.Unix(7, 0) {
				t.Error("changed the answer", out, err)
			}
			if n := stop(func(tk authn.Ticket, number string) error {
				_, err := run(brief(), authReq, authPolicy, tk, desk.Input{Task: desk.Halt, Reference: number})
				return err
			}, tk); n != c.want {
				t.Error(c.task, c.err, n)
			}
			ended(h)
		}
		for err, want := range map[error]int{nil: 1, id.ErrLogin: 0} {
			h, tk := NewHalts(refusingLine{io.EOF}), authn.Issue()
			run := h.Console(func(context.Context, id.Request, id.Rules, authn.Ticket, ops.Request) (any, error) {
				return "page", err
			})
			if out, got := run(t.Context(), authReq, authPolicy, tk, ops.Request{}); out != "page" || got != err {
				t.Error("changed the answer", out, got)
			}
			// The reason is part of the halt.
			if n := stop(func(tk authn.Ticket, text string) error {
				_, err := run(brief(), staff, authPolicy, tk, ops.Request{Command: board.Halt{OperationID: "stop", Reason: text}})
				return err
			}, tk); n != want {
				t.Error(err, n)
			}
			ended(h)
		}
	})
}

func TestHaltAnswers(t *testing.T) {
	for _, err := range []error{id.ErrInvalid, id.ErrDenied, id.ErrLogin, id.ErrLimited, ErrInvalid, ErrConflict, opForbidden(), errors.Join(opError("OPERATION_MISMATCH"), io.EOF)} {
		if !haltRefused(err) || haltUnsure(err) {
			t.Error("a rule is not repeated", err)
		}
	}
	for _, err := range []error{io.EOF, context.DeadlineExceeded, orders.ErrMissing, ErrCapacity, net.ErrClosed} {
		if haltRefused(err) || haltUnsure(err) {
			t.Error("a failure is repeated", err)
		}
	}
	if err := errors.Join(ErrCommitUnknown, io.EOF); haltRefused(err) || !haltUnsure(err) {
		t.Error("an unknown commit is neither")
	}
}

// deadlined is a line that remembers its ends.
type deadlined struct {
	net.Conn
	end time.Time
}

func (d *deadlined) SetDeadline(t time.Time) error { d.end = t; return nil }

func TestHaltPool(t *testing.T) {
	cfg, err := pgxpool.ParseConfig("host=127.0.0.1 user=u dbname=d")
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 5
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	cfg.ConnConfig.RuntimeParams = map[string]string{"statement_timeout": "15s", "search_path": "public"}
	line := &deadlined{}
	var fault error
	var until time.Duration
	cfg.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network != "tcp" || addr != "db:1" {
			t.Error("dialed", network, addr)
		}
		end, _ := ctx.Deadline()
		until = time.Until(end)
		return line, fault
	}
	own := HaltPool(cfg)
	c := own.ConnConfig
	if cfg.MaxConns != 5 || cfg.ConnConfig.RuntimeParams["statement_timeout"] != "15s" || cfg.ConnConfig.ConnectTimeout != 5*time.Second {
		t.Error("changed the common pool")
	}
	if own.MaxConns != 4 || own.MinIdleConns != 1 || own.PingTimeout != time.Second || !own.ShouldPing(t.Context(), pgxpool.ShouldPingParams{}) || c.ConnectTimeout != 3*time.Second {
		t.Error("not its own", own.MaxConns, own.MinIdleConns, own.PingTimeout, c.ConnectTimeout)
	}
	for key, want := range map[string]string{"statement_timeout": "4s", "lock_timeout": "3s", "transaction_timeout": "4s", "search_path": "public"} {
		if c.RuntimeParams[key] != want {
			t.Error(key, c.RuntimeParams[key])
		}
	}
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		for _, x := range []struct{ has, end, dial time.Duration }{{0, 0, 3 * time.Second}, {3 * time.Second, 0, 3 * time.Second}, {15 * time.Second, time.Second, 3 * time.Second}, {time.Second, 0, time.Second}} {
			ctx, cancel := t.Context(), func() {}
			if x.has > 0 {
				ctx, cancel = context.WithTimeout(ctx, x.has)
			}
			line.end = now
			conn, err := c.DialFunc(ctx, "tcp", "db:1")
			cancel()
			if err != nil || line.end.Sub(now) != x.end || until != x.dial {
				t.Error("line", x, line.end, until, err)
			}
			for _, end := range []time.Time{{}, now, now.Add(999 * time.Millisecond), now.Add(15 * time.Second)} {
				want := end
				if end.Sub(now) > time.Second {
					want = now.Add(time.Second)
				}
				if err = conn.SetDeadline(end); err != nil || line.end != want {
					t.Error("goodbye", end, line.end, err)
				}
			}
		}
	})
	fault = io.EOF
	if conn, err := c.DialFunc(t.Context(), "tcp", "db:1"); conn != nil || err != io.EOF {
		t.Error("a broken line", conn, err)
	}
}
