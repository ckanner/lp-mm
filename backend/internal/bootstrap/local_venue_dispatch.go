package bootstrap

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/adapters/postgres"
	"github.com/ckanner/lp-mm/backend/internal/adapters/simvenue"
	"github.com/ckanner/lp-mm/backend/internal/app/hedge"
	"github.com/ckanner/lp-mm/backend/internal/app/spot"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

func venueIntentKey() hedge.Intent {
	return hedge.Intent{Key: risk.Key{Entity: issuer, Instrument: symbol}, Trigger: venueIntent}
}

// One approved synthetic lot. Both ReserveHedge and AcquireHedge still read
// the active board, market, pending orders and inventory from the primary.
func (r *localSites) venueRequest() postgres.HedgeRequest {
	c := r.inputs.Controls[symbol]
	i := venueIntentKey()
	rules := spot.Rules{Pair: symbol, Quantity: spot.Grid{Min: fixed("0.05"), Max: fixed("0.05"), Step: fixed("0.00000001")},
		Price: spot.Grid{Min: fixed("70000"), Max: fixed("70000"), Step: fixed("0.01")}, MinNotional: fixed("3500")}
	route := spot.Route{Venue: "alpha", Account: "demo", Rules: rules, Enabled: true, AuthoritativeHistory: true, Starts: c.At, Ends: c.Until, Now: time.Now, MaxAge: time.Minute}
	return postgres.HedgeRequest{Intent: i, Marks: map[string]amount.Decimal{symbol: c.USDPerBase},
		Risk:   risk.Input{Config: c.Config, Bid: fixed("69990"), Ask: fixed("70000"), USDPerBase: c.USDPerBase, USDPerQuote: c.USDPerQuote, VenueAvailable: true},
		Routes: []hedge.Route{{Route: route, Revision: 1, Session: r.inputs.Live[feed()], Trading: "desk", Inventory: "inventory", Expense: "expense", FeeBasis: hedge.QuoteFee, SendInterval: time.Millisecond}}}
}

// The durable wake is only a hint. Tie the receipt to the locked position's
// sole lot and risk event before committing a reservation under its trigger.
func (v *venuePeer) reserve(ctx context.Context, source localSource, req postgres.HedgeRequest, wake postgres.RiskWake, issuedMS int64) error {
	return source.change(ctx, func(ctx context.Context, f localFacts) error {
		scope := orders.Scope{Entity: issuer, Institution: "client", Subject: "client", Actor: venueActor, Channel: orders.Customer, AuthorizationRevision: 1, CanRead: true}
		o, err := f.LookupOrder(ctx, scope, venueIntent)
		if err != nil {
			return err
		}
		p, err := f.LockPosition(ctx, req.Intent.Key)
		if err != nil {
			return err
		}
		if o.ClientOrderID != venueIntent || o.Pair != symbol || o.Side != "BUY" || o.Quantity != "0.05" || o.Price != "70070" || o.Amount != "3503.5" ||
			!o.FilledAt.Equal(wake.At) || o.FilledAt.UnixMilli() > issuedMS || p.Key != wake.Key || p.Revision != 1 ||
			p.Net != fixed("0.05").Neg() || len(p.Lots) != 1 || "F"+strconv.FormatInt(p.Lots[0].EventID, 10) != o.FillID ||
			!p.Lots[0].OpenedAt.Equal(o.FilledAt) || p.Lots[0].Quantity != fixed("0.05") {
			return errVenueScope
		}
		plan, err := f.ReserveHedge(ctx, req)
		if err != nil {
			return err
		}
		if plan.ID <= 0 || plan.Replay || plan.Decision.Sendable != fixed("0.05") {
			return errIsolation
		}
		v.sending = sendingNote{ClientOrderID: o.ClientOrderID, OrderID: o.OrderID, FillID: o.FillID, FilledUS: o.FilledAt.UnixMicro()}
		return nil
	})
}

var errVenueScope = errors.New("local venue scope mismatch")

// Construct the simulator at the actual SendOnce boundary. Starting its
// synthetic clock before the database claim could predate that claim.
type localWire struct {
	cfg simvenue.Config
	sim *simvenue.Simulator
}

func (w *localWire) SendOnce(ctx context.Context, o venue.Order) (venue.Evidence, error) {
	if o.Side != venue.Buy || o.Quantity != fixed("0.05") || o.Limit != fixed("70000") ||
		o.Key != (venue.Key{Venue: "alpha", Account: "demo", Pair: symbol, ClientID: venueIntentKey().ClientID()}) {
		return venue.Evidence{}, venue.ErrInvalid
	}
	if w.sim != nil {
		return venue.Evidence{}, venue.ErrDuplicate
	}
	w.cfg.Start = time.Now().UTC().Truncate(time.Microsecond)
	s, err := simvenue.New(w.cfg)
	if err != nil {
		return venue.Evidence{}, err
	}
	w.sim = s
	return s.SendOnce(ctx, o)
}

func newLocalWire() *localWire {
	b := localBook(1, 1, time.Time{})
	book := venue.Book{Pair: b.Pair}
	for _, l := range b.Bids {
		book.Bids = append(book.Bids, venue.Level(l))
	}
	for _, l := range b.Asks {
		book.Asks = append(book.Asks, venue.Level(l))
	}
	return &localWire{cfg: simvenue.Config{Seed: 39, Venue: b.Venue, Account: "demo", Book: book, BaseBalance: fixed("2"), QuoteBalance: fixed("200000"),
		Mode: simvenue.PartialDisconnect, EmptyLookups: 1}}
}

func venueTrace(events []simvenue.Event, key venue.Key, found bool) bool {
	want := []string{"BOOK", "WRITE", "ACCEPT", "FILL", "DISCONNECT", "RECONNECT", "BOOK", "EMPTY"}
	if found {
		want = append(want, "LOOKUP", "FILLS")
	}
	if len(events) != len(want) {
		return false
	}
	for j, e := range events {
		if e.Kind != want[j] || (e.Kind != "BOOK" && e.Kind != "RECONNECT" && e.Key != key) || j > 0 && !events[j-1].At.Before(e.At) {
			return false
		}
	}
	return true
}

func (v *venuePeer) dispatch(ctx context.Context, r *localSites, now time.Time, issuedMS int64) (string, error) {
	req := r.venueRequest()
	due, err := r.source.DueRisk(ctx, issuer, now, postgres.RiskWake{}, 2)
	if err != nil {
		return "", err
	}
	if len(due) != 1 || due[0].Key != req.Intent.Key || due[0].At.After(now) {
		return "DENIED", nil
	}
	// One inventory revision must span the reservation and the dispatch
	// cut, including a scheduler tick between those two transactions.
	previous := v.stock.freeze()
	if err = v.reserve(ctx, r.source, req, due[0], issuedMS); err == errVenueScope || err == orders.ErrMissing {
		v.stock.restore(previous)
		return "DENIED", nil
	} else if err != nil {
		return "", err
	}
	// A committed plan consumes the only dispatch attempt, even if the
	// subsequent claim or write outcome cannot be established.
	v.next = ""
	wire := newLocalWire()
	var permit hedge.Permit
	claim := func(ctx context.Context, i hedge.Intent) (hedge.Permit, error) {
		req.Intent = i
		p, e := v.acquire(ctx, req)
		permit = p
		return p, e
	}
	worker := v.gate.Bind(v.check, claim, wire, time.Now)
	unknown, err := worker.Dispatch(ctx, req.Intent)
	if !errors.Is(err, venue.ErrUnknown) || !errors.Is(err, venue.ErrUnavailable) || wire.sim == nil || unknown != (venue.Evidence{Order: permit.Order}) {
		return "", errIsolation
	}
	v.order, v.sim, v.route = permit.Order, wire.sim, req.Routes[0].Route
	return v.firstLookup(ctx, r.source, permit)
}

func (v *venuePeer) firstLookup(ctx context.Context, source localSource, permit hedge.Permit) (string, error) {
	v.sim.Reconnect()
	empty, err := v.sim.Lookup(ctx, v.order.Key)
	stats, events := v.sim.Stats(), v.sim.Trace()
	if err != nil || empty != (venue.Evidence{Order: venue.Order{Key: v.order.Key}}) || !venueTrace(events, v.order.Key, false) ||
		events[1].At.Before(permit.Claimed) || stats != (simvenue.Stats{Sends: 1, Writes: 1, Lookups: 1}) {
		return "", errIsolation
	}
	n := &v.sending
	n.ExternalID, n.Version = venueOrderID(permit), 1
	err = source.change(ctx, func(ctx context.Context, f localFacts) error {
		s, err := f.ExternalReview(ctx, issuer, n.ExternalID)
		if err != nil {
			return err
		}
		if !v.unverified(s) {
			return errIsolation
		}
		n.ClientID, n.Venue, n.Account, n.Pair, n.Side = s.ClientID, s.Venue, s.Account, s.Instrument, s.Side
		n.Quantity, n.Limit, n.State, n.Pending = s.Quantity, s.LimitPrice, s.State, s.Pending
		return nil
	})
	if err != nil {
		return "", err
	}
	n.ClaimedUS, n.WriteUS, n.EmptyUS, n.Stats = permit.Claimed.UnixMicro(), events[1].At.UnixMicro(), events[7].At.UnixMicro(), stats
	return v.reply(ctx, events[7].At, "VENUE_LOOKUP", "SENDING", n)
}
