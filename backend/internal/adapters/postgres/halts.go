package postgres

import (
	"context"
	"errors"
	"net"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/app/halts"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	"github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

const (
	haltConnect = 3 * time.Second
	haltGoodbye = time.Second
	// Halts take turns, as each needs a connection for a moment only. Strangers cannot hold
	// more than half of them, apart from the second in which a broken one goes away. A site
	// has its share of what the database allows in all.
	haltConnections = 2 * halts.Strangers
)

// brisk is a line to the database that says goodbye within a second. pgx allows 15, and
// counts the connection against its pool for as long.
type brisk struct{ net.Conn }

func (c brisk) SetDeadline(t time.Time) error {
	if end := time.Now().Add(haltGoodbye); t.After(end) {
		t = end
	}
	return c.Conn.SetDeadline(t)
}

// HaltPool is a pool that no ordinary request can use up. A halt does not spend its time on
// a connection that has fallen silent while it was idle, and what a halt has begun ends in
// the database when the halt has given up on it.
func HaltPool(cfg *pgxpool.Config) *pgxpool.Config {
	cfg = cfg.Copy()
	cfg.MaxConns, cfg.MinIdleConns = haltConnections, 1
	cfg.PingTimeout = haltGoodbye
	cfg.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return true }
	c := cfg.ConnConfig
	c.ConnectTimeout = haltConnect
	c.RuntimeParams["statement_timeout"] = halts.Expiry.String()
	c.RuntimeParams["lock_timeout"] = haltConnect.String()
	c.RuntimeParams["transaction_timeout"] = halts.Expiry.String()
	c.DialFunc = briskly(c.DialFunc)
	return cfg
}

// pgx sends a cancellation on a line of its own and waits 15 seconds for its answer. A line
// that is to stay has less than that to be opened.
func briskly(dial pgconn.DialFunc) pgconn.DialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		end, ok := ctx.Deadline()
		cancellation := ok && time.Until(end) > haltConnect
		ctx, cancel := context.WithTimeout(ctx, haltConnect)
		defer cancel()
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		if cancellation {
			_ = conn.SetDeadline(time.Now().Add(haltGoodbye))
		}
		return brisk{conn}, nil
	}
}

func haltRefused(err error) bool {
	var rule *ops.Failure
	return errors.As(err, &rule) || slices.ContainsFunc([]error{id.ErrInvalid, id.ErrDenied, id.ErrLogin, id.ErrLimited, ErrInvalid, ErrConflict},
		func(target error) bool { return errors.Is(err, target) })
}

func haltUnsure(err error) bool { return errors.Is(err, ErrCommitUnknown) }

// Halts are the emergency stops of both sites. The store belongs to them alone.
type Halts struct {
	*halts.Runner
	store *Store
}

func NewHalts(source Beginner) Halts {
	s := New(source)
	return Halts{store: s, Runner: &halts.Runner{Refused: haltRefused, Unsure: haltUnsure, Record: func(ctx context.Context, o halts.Order) error {
		return s.lostHalt(ctx, o)
	}}}
}

type (
	DeskRun    func(context.Context, id.Request, id.Rules, authn.Ticket, desk.Input) (desk.Output, error)
	ConsoleRun func(context.Context, id.Request, id.Rules, authn.Ticket, ops.Request) (any, error)
)

// Desk sends a halt its own way. What only a trader may read shows whose ticket it is.
func (h Halts) Desk(run DeskRun) DeskRun {
	return func(ctx context.Context, req id.Request, rules id.Rules, ticket authn.Ticket, in desk.Input) (desk.Output, error) {
		if in.Task != desk.Halt {
			out, err := run(ctx, req, rules, ticket, in)
			if access, _ := in.Access(); err == nil && access.Action == id.Desk {
				h.Trust(ticket)
			}
			return out, err
		}
		answer, err := h.Do(ctx, halts.Order{Request: req, Ticket: ticket, Number: in.Reference}, func(ctx context.Context, req id.Request) (any, error) {
			return Desk{Control: h.store}.Run(ctx, req, rules, ticket, in)
		})
		out, _ := answer.(desk.Output)
		return out, err
	}
}

// Console does the same for operations, whose tickets are all of the staff.
func (h Halts) Console(run ConsoleRun) ConsoleRun {
	return func(ctx context.Context, req id.Request, rules id.Rules, ticket authn.Ticket, in ops.Request) (any, error) {
		halt, ok := in.Command.(policyboard.Halt)
		if !ok {
			out, err := run(ctx, req, rules, ticket, in)
			if err == nil {
				h.Trust(ticket)
			}
			return out, err
		}
		return h.Do(ctx, halts.Order{Request: req, Ticket: ticket, Number: halt.OperationID, Text: halt.Reason}, func(ctx context.Context, req id.Request) (any, error) {
			return h.store.RunOperations(ctx, req, rules, ticket, in)
		})
	}
}
