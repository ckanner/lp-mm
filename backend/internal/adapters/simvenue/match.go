package simvenue

import (
	"context"
	"fmt"
	"slices"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

// All external scalars are bounded at entry to 38 digits and 18 places.
// A fill costs at most two such factors times 0.4. Account totals remain
// below the 152-digit, 72-place workspace, even across uint64 event counts.
// A broken fixture must stop the replay rather than turn a failed sum into 0.
func exact(d amount.Decimal, err error) amount.Decimal {
	if err != nil {
		panic(err)
	}
	return d
}

func (s *Simulator) accepts(o venue.Order) bool {
	k := o.Key
	return k.Venue == s.cfg.Venue && k.Account == s.cfg.Account && k.Pair == s.cfg.Book.Pair && k.ClientID != "" &&
		(o.Side == venue.Buy || o.Side == venue.Sell) &&
		o.Quantity.Sign() > 0 && o.Limit.Sign() > 0 && valid(o.Quantity) && valid(o.Limit) && onGrid(o.Quantity, s.cfg.FillStep)
}

// SendOnce counts every invocation separately from the simulated wire writes.
// Even a duplicate with identical data is never sent a second time.
func (s *Simulator) SendOnce(ctx context.Context, o venue.Order) (venue.Evidence, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stats.Sends++
	unknown := venue.Evidence{Order: o}
	if err := s.available(ctx); err != nil {
		return unknown, err
	}
	if !s.accepts(o) {
		return unknown, venue.ErrInvalid
	}
	if old := s.orders[o.Key]; old != nil {
		if old.evidence.Order != o {
			return unknown, venue.ErrConflict
		}
		return unknown, venue.ErrDuplicate
	}

	// A paused script owns the remainder of this book until its outcome is
	// resolved. Reconnection only restores queries, not matching priority.
	if s.paused != nil && !s.paused.evidence.State.Terminal() {
		return unknown, venue.ErrUnavailable
	}
	target := o.Quantity
	if s.cfg.Mode == PartialDisconnect {
		target = exact(target.Mul(exact(amount.Parse("0.4", 1))))
		// Only the simulator creates a scripted split. Never round an
		// exchange-reported fill, the order itself or the remaining hold.
		if step := s.cfg.FillStep; step.Sign() > 0 {
			lots := exact(target.Div(step, 0, amount.Floor))
			if lots.Sign() == 0 {
				return unknown, venue.ErrInvalid
			}
			target = exact(lots.Mul(step))
		}
	}
	if !s.fits(o, target) {
		return unknown, venue.ErrInvalid
	}

	// Recheck after validation, using exactly the time recorded on WRITE.
	// A replay's scripted calendar is unrelated to the context's wall time.
	at := s.nextTime()
	if err := ctx.Err(); err != nil {
		return unknown, err
	}
	if end, ok := ctx.Deadline(); ok && s.cfg.Now != nil && !at.Before(end) {
		return unknown, context.DeadlineExceeded
	}
	s.stats.Writes++
	s.emitAt(event("WRITE", unknown), at)
	s.lastWrite = s.events[len(s.events)-1]
	r := &record{
		evidence: venue.Evidence{Order: o, OrderID: fmt.Sprintf("sim-%d-%d", s.cfg.Seed, s.stats.Writes)},
		hidden:   s.cfg.EmptyLookups,
	}
	s.orders[o.Key] = r
	e := &r.evidence
	wallet, reserve := s.funding(o, o.Quantity)
	if s.cfg.Mode == Reject || wallet.Available.Cmp(reserve) < 0 {
		e.State, e.Reason = venue.Rejected, "INSUFFICIENT_BALANCE"
		if s.cfg.Mode == Reject {
			e.Reason = "FIXTURE_REJECTION"
		}
		e.At = s.emit(event("REJECT", *e))
		return *e, nil
	}
	freeze(wallet, reserve)
	e.State = venue.Accepted
	e.At = s.emit(event("ACCEPT", *e))

	s.match(r, target)
	if !e.State.Terminal() {
		s.paused = r
	}
	if s.cfg.Mode != Match {
		s.online = false
		s.emit(event("DISCONNECT", *e))
		return unknown, venue.ErrUnavailable
	}
	return *e, nil
}

func freeze(wallet *venue.Balance, reserve amount.Decimal) {
	wallet.Available = exact(wallet.Available.Sub(reserve))
	wallet.Frozen = exact(wallet.Frozen.Add(reserve))
}

// Preview the same matching code on isolated depth and wallets. The exact
// arithmetic workspace is wider than our 38-digit, 18-place wire format.
// Check price improvement, multi-level fills and both possible script endings
// before a write can consume an order ID or become visible in the trace.
func (s *Simulator) fits(o venue.Order, target amount.Decimal) bool {
	preview := Simulator{cfg: s.cfg, base: s.base, quote: s.quote}
	preview.cfg.Now = nil // A precision check cannot consume the live event clock.
	wallet, reserve := preview.funding(o, o.Quantity)
	if !valid(target) || !valid(reserve) {
		return false
	}
	if s.cfg.Mode == Reject || wallet.Available.Cmp(reserve) < 0 {
		return true // A known venue refusal changes no financial facts.
	}
	freeze(wallet, reserve)
	if !valid(wallet.Available) || !valid(wallet.Frozen) {
		return false
	}
	preview.cfg.Book.Bids = slices.Clone(s.cfg.Book.Bids)
	preview.cfg.Book.Asks = slices.Clone(s.cfg.Book.Asks)
	r := record{evidence: venue.Evidence{Order: o}}
	preview.match(&r, target)
	if !r.evidence.State.Terminal() {
		// A cancel refunds all frozen funds because this is the only open order.
		if !preview.fitsSnapshot(&r) || !valid(exact(wallet.Available.Add(wallet.Frozen))) {
			return false
		}
		preview.match(&r, o.Quantity)
	}
	return preview.fitsSnapshot(&r)
}

func (s *Simulator) fitsSnapshot(r *record) bool {
	var total amount.Decimal
	for _, fill := range r.fills {
		total = exact(total.Add(fill.Quantity))
		if !valid(total) || !valid(fill.Quantity) || !valid(exact(fill.Quantity.Mul(fill.Price))) {
			return false
		}
	}
	// Only the first surviving level can have been partially consumed.
	for _, side := range [][]venue.Level{s.cfg.Book.Bids, s.cfg.Book.Asks} {
		if len(side) > 0 && !valid(side[0].Quantity) {
			return false
		}
	}
	return valid(s.base.Available) && valid(s.base.Frozen) && valid(s.quote.Available) && valid(s.quote.Frozen)
}

func (s *Simulator) funding(o venue.Order, q amount.Decimal) (*venue.Balance, amount.Decimal) {
	if o.Side == venue.Buy {
		return &s.quote, exact(o.Limit.Mul(q))
	}
	return &s.base, q
}

func (s *Simulator) match(r *record, target amount.Decimal) {
	e := &r.evidence
	o := e.Order
	b := &s.cfg.Book
	rows := &b.Asks
	if o.Side == venue.Sell {
		rows = &b.Bids
	}
	for len(*rows) > 0 && e.Filled.Cmp(target) < 0 {
		level := &(*rows)[0]
		cmp := level.Price.Cmp(o.Limit)
		if (o.Side == venue.Buy && cmp > 0) || (o.Side == venue.Sell && cmp < 0) {
			break
		}
		q := level.Quantity.Min(exact(target.Sub(e.Filled)))
		s.fill(r, q, level.Price)
		level.Quantity = exact(level.Quantity.Sub(q))
		if level.Quantity.Sign() == 0 {
			*rows = (*rows)[1:]
		}
		b.Version++
		b.At = e.At
	}
	// A simulated disconnect pauses matching at the scripted fraction.
	// An IOC without enough protected depth instead expires its remainder.
	if e.Filled.Cmp(target) < 0 {
		s.cancel(r)
	}
}

func (s *Simulator) fill(r *record, q, price amount.Decimal) {
	e := &r.evidence
	wallet, held := s.funding(e.Order, q)
	wallet.Frozen = exact(wallet.Frozen.Sub(held))
	value := exact(q.Mul(price))
	if e.Order.Side == venue.Buy {
		s.base.Available = exact(s.base.Available.Add(q))
		s.quote.Available = exact(s.quote.Available.Add(exact(held.Sub(value))))
	} else {
		s.quote.Available = exact(s.quote.Available.Add(value))
	}
	e.Filled = exact(e.Filled.Add(q))
	e.State = venue.Partial
	if e.Filled == e.Order.Quantity {
		e.State = venue.Filled
	}
	f := venue.Fill{Key: e.Order.Key, OrderID: e.OrderID, TradeID: fmt.Sprintf("%s-%d", e.OrderID, len(r.fills)+1),
		Quantity: q, Price: price, FeeAsset: s.quote.Asset}
	f.At = s.report("FILL", *e, f)
	e.At = f.At
	r.fills = append(r.fills, f)
}

func (s *Simulator) cancel(r *record) {
	e := &r.evidence
	wallet, held := s.funding(e.Order, exact(e.Order.Quantity.Sub(e.Filled)))
	wallet.Frozen = exact(wallet.Frozen.Sub(held))
	wallet.Available = exact(wallet.Available.Add(held))
	e.State = venue.Canceled
	e.At = s.emit(event("CANCEL", *e))
}

func (s *Simulator) Cancel(ctx context.Context, k venue.Key) (venue.Evidence, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stats.Cancels++
	unknown := venue.Evidence{Order: venue.Order{Key: k}}
	if err := s.available(ctx); err != nil {
		return unknown, err
	}
	r := s.orders[k]
	if r == nil || r.hidden > 0 {
		return unknown, venue.ErrUnknown
	}
	if !r.evidence.State.Terminal() {
		s.cancel(r)
	}
	return r.evidence, nil
}

// Complete releases the delayed venue outcome. This is a simulator control,
// not a client command: the venue may finish even while disconnected.
func (s *Simulator) Complete(k venue.Key) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.orders[k]
	if r == nil {
		return venue.ErrUnknown
	}
	if r.evidence.State.Terminal() {
		return ErrTerminal
	}
	s.match(r, r.evidence.Order.Quantity)
	return nil
}
