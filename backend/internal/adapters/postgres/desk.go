package postgres

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/desk"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/operations"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

// Desk uses a separately provisioned primary connection pool for stops and
// progress. The snapshot callback may only supply observations, never identity,
// balances, client limits or an execution decision.
type Desk struct {
	Trading, Control *Store
	Snapshot         func(entity string) desk.Inputs
	// The persistent simulator pins its single source to a live worker.
	LeasedFeed *market.Source
	// The account at that venue from which the institutions are hedged.
	LeasedAccount string
}

// quoteRefusal carries only a server-defined audit code. The error text and
// the public errors.Is chain stay those of the original business rejection.
type quoteRefusal struct {
	error
	code string
}

const (
	quoteBookStale = "QUOTE_BOOK_STALE"
	quoteNoRoute   = "QUOTE_NO_ROUTE"
	quoteDirection = "QUOTE_DIRECTION_LIMIT"
	quoteValuation = "QUOTE_RISK_VALUATION"
)

func (e quoteRefusal) Unwrap() error { return e.error }

func rejectionCode(task desk.Task, err error) string {
	code := desk.Rejection(err)
	if task == desk.Quote {
		if code == "MARKET_CLOSED" {
			return "QUOTE_MARKET_CLOSED"
		}
		var reason quoteRefusal
		if (code == "NO_QUOTE" || code == "LIMIT_EXCEEDED") && errors.As(err, &reason) {
			switch reason.code {
			case quoteBookStale, quoteNoRoute, quoteDirection, quoteValuation:
				return reason.code
			}
		}
	}
	return code
}

func (d Desk) Run(ctx context.Context, req id.Request, rules id.Rules, ticket authn.Ticket, in desk.Input) (desk.Output, error) {
	access, err := in.Access()
	if err != nil || req.Surface != id.Platform {
		return desk.Output{}, id.ErrDenied
	}
	store := d.Trading
	if in.Task == desk.Halt || in.Task == desk.Inspect || in.Task == desk.Control {
		store = d.Control
	}
	if store == nil {
		return desk.Output{}, ErrInvalid
	}
	var out desk.Output
	var scope orders.Scope
	err = store.WithAccess(ctx, req, rules, ticket, access, func(f *Facts, g Grant) error {
		if in.Task == desk.Depth {
			var e error
			out, e = f.depth(ctx, d.LeasedFeed)
			return e
		}
		var x desk.Inputs
		observe := func() desk.Inputs {
			if d.Snapshot != nil {
				x = d.Snapshot(g.Organization)
			}
			return x
		}
		quote := in.Task == desk.Quote || in.Task == desk.Override || in.Task == desk.LadderView
		if quote {
			observe()
		}
		scope = x.Scope(g.Session, g.Target)
		if slices.ContainsFunc(g.Accounts, func(a id.Account) bool { return a.ID == g.Target && a.Internal }) {
			scope.CanAdjust = false
		}
		var e error
		if in.Task == desk.Place {
			out.Receipt, e = f.placeOrder(ctx, scope, in.Intent, observe)
		} else {
			out, e = f.runDesk(ctx, g, scope, in)
		}
		// Committed receipts require neither a fresh feed nor a lease.
		if e == nil && !out.Receipt.Replay && (quote || in.Task == desk.Place) && d.LeasedFeed != nil {
			f.lease = &marketLease{entity: g.Organization, account: d.LeasedAccount, source: *d.LeasedFeed, generation: x.Live[*d.LeasedFeed], band: f.band}
		}
		return e
	})
	if err == nil {
		return out, nil
	}
	if errors.Is(err, ErrCommitUnknown) {
		return desk.Output{}, ErrCommitUnknown
	}
	// Nor does the caller learn of a refusal once the time of the request is up.
	if code := rejectionCode(in.Task, err); ctx.Err() == nil && code != "" && scope.Valid() && (in.Task == desk.Place || in.Task == desk.Override || in.Task == desk.Quote) {
		// The order transaction has rolled back. Append a separate refusal;
		// never record a refusal if PostgreSQL did not confirm the outcome.
		ref := req.RequestID
		if in.Task == desk.Place {
			ref = in.Intent.ClientOrderID
		}
		if in.Task == desk.Override {
			ref = in.Manual.QuoteID
		}
		audit, cancel := settle(ctx, 2*time.Second)
		defer cancel()
		e := store.WithinFacts(audit, func(f *Facts) error { return f.RecordTradeRejection(audit, scope, ref, code) })
		if e != nil {
			return desk.Output{}, e
		}
	}
	return desk.Output{}, err
}

func (f *Facts) runDesk(ctx context.Context, g Grant, s orders.Scope, i desk.Input) (desk.Output, error) {
	var out desk.Output
	var err error
	switch i.Task {
	case desk.Pairs:
		out.Pairs, err = f.deskPairs(ctx, s)
	case desk.Quote:
		out.Quote, err = f.RequestQuote(ctx, s, i.Quote)
	case desk.Revisit:
		out.Quote, err = f.LookupQuote(ctx, s, i.Reference)
	case desk.Lookup:
		out.Receipt, err = f.LookupOrder(ctx, s, i.Reference)
	case desk.Order:
		out.Receipt, err = f.GetOrder(ctx, s, i.Reference)
	case desk.Confirmation:
		out.Receipt, err = f.Confirmation(ctx, s, i.Reference)
	case desk.History:
		out.Page, err = f.ListOrders(ctx, s, i.Filter)
	case desk.Override:
		out.Quote, err = f.AdjustQuote(ctx, s, i.Manual)
	case desk.LadderView:
		out.Ladder, err = f.deskLadder(ctx, s, i.Quote)
	case desk.Positions:
		if !slices.Contains(g.Grants, "RISK_READ") {
			return out, id.ErrDenied
		}
		out.Risk, err = f.TraderRisk(ctx, operations.Operator{Entity: g.Organization, Actor: g.Principal, Revision: g.Revision, Role: string(g.Role), Grants: g.Grants})
	case desk.Halt, desk.Inspect, desk.Control:
		out.Progress, err = f.deskControl(ctx, g, i)
	default:
		return out, id.ErrDenied
	}
	return out, err
}

func (f *Facts) deskControl(ctx context.Context, g Grant, i desk.Input) (hedge.ProgressSnapshot, error) {
	// An explicit ID is always historical. The authority for allowing new
	// work is the separately read latest revision on the primary.
	if (i.Task == desk.Control) != (i.Reference == "") {
		return hedge.ProgressSnapshot{}, ErrInvalid
	}
	if i.Task == desk.Halt {
		_, err := f.ChangeExecution(ctx, hedge.Command{Entity: g.Organization, Actor: g.Principal, ID: i.Reference, Reason: "TRADER_STOP", Halt: true, CanHalt: true})
		if err != nil {
			return hedge.ProgressSnapshot{}, err
		}
	}
	x, err := f.q.DeskControl(ctx, db.DeskControlParams{Entity: g.Organization, Reference: i.Reference})
	if errors.Is(err, pgx.ErrNoRows) {
		if i.Task == desk.Control {
			return hedge.ProgressSnapshot{}, orders.ErrUnavailable
		}
		return hedge.ProgressSnapshot{}, orders.ErrMissing
	}
	if err != nil {
		return hedge.ProgressSnapshot{}, err
	}
	if len(x.Nodes) != len(x.Times) || (i.Reference != "" && (!x.Halted || i.Reference != x.CommandID)) {
		return hedge.ProgressSnapshot{}, ErrInvalid
	}
	out := hedge.ProgressSnapshot{Control: hedge.Control{Entity: g.Organization, ID: x.CommandID, Revision: x.Revision, Halted: x.Halted, Writer: x.Writer, ChangedAt: time.UnixMicro(x.ChangedUs).UTC()}, Required: x.Required}
	for index, node := range x.Nodes {
		out.Acks = append(out.Acks, hedge.NodeAck{ID: node, At: time.UnixMicro(x.Times[index]).UTC()})
	}
	return out, nil
}

func (f *Facts) depth(ctx context.Context, source *market.Source) (desk.Output, error) {
	if source == nil {
		return desk.Output{}, orders.ErrUnavailable
	}
	current := `-- name: CurrentDealerBook :one
    SELECT generation FROM (` + LeasedMarketHeads() + `) h WHERE h.venue=$1 AND h.pair=$2`
	var gen int64
	if err := f.tx.QueryRow(ctx, current, source.Venue, source.Pair).Scan(&gen); err != nil {
		return desk.Output{}, orders.ErrUnavailable
	}
	b, err := f.loadBook(ctx, *source, gen)
	if err != nil {
		return desk.Output{}, orders.ErrUnavailable
	}
	us, err := f.ClockUS(ctx)
	if err != nil || us >= b.ValidUntil.UnixMicro() {
		return desk.Output{}, orders.ErrUnavailable
	}
	f.lease = &marketLease{source: *source, generation: gen}
	return desk.Output{Depth: b, ServerTime: time.UnixMicro(us).UTC()}, nil
}
