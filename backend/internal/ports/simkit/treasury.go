package simkit

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Operation names for FailNext and Calls.
const (
	OpPayout    = "payout"
	OpQuery     = "query"
	OpStatement = "statement"
	OpTransfer  = "transfer"
)

// Pool is one separately reconciled balance. An empty network is a bank pool.
type Pool struct{ Asset, Network, Vault string }

type Opening struct {
	Pool   Pool
	Posted amount.Decimal
}

// Intent is the complete content of a payout request. Two requests under one
// payout_id are the same only if their intents are equal.
type Intent struct {
	PayoutID, Network string
	Counterparty      ports.Secret
	Target            ports.Secret
	Pool, Cost        Pool
	Amount            amount.Decimal
	Content           any  // The comparable port request.
	Malformed         bool // The request does not pass its own Valid.
}

type payout struct {
	intent   Intent
	seen     ports.PayoutObservation
	returned amount.Decimal
}

type cut struct {
	end      int
	balances []ports.Balance
	at       time.Time
}

// Treasury keeps pools, payouts and a statement whose lines keep their place.
type Treasury struct {
	*Hooks
	account  string
	page     int
	order    []Pool
	pools    map[Pool]*ports.Balance
	payouts  map[string]*payout
	pending  map[ports.TransferID]ports.Transfer
	booked   []ports.Transfer
	occupied map[ports.TransferID]bool
	cuts     []cut
}

func NewTreasury(hooks *Hooks, account string, page int, opening ...Opening) (*Treasury, error) {
	t := &Treasury{Hooks: hooks, account: account, page: page, pools: make(map[Pool]*ports.Balance), payouts: make(map[string]*payout),
		pending: make(map[ports.TransferID]ports.Transfer), occupied: make(map[ports.TransferID]bool)}
	for _, o := range opening {
		if t.pools[o.Pool] != nil || !(ports.Money{Asset: o.Pool.Asset, Value: o.Posted}).Valid() {
			return nil, ports.ErrInvalid
		}
		t.order = append(t.order, o.Pool)
		t.pools[o.Pool] = &ports.Balance{ProviderAccount: account, Asset: o.Pool.Asset, Network: o.Pool.Network, Vault: o.Pool.Vault, Posted: o.Posted}
	}
	if account == "" || page < 1 || len(opening) == 0 {
		return nil, ports.ErrInvalid
	}
	return t, nil
}

// Initiate accepts a payout once. Repeating it returns the current state of the
// original and moves nothing. The number is looked up before the content is
// judged: a malformed retry of a payout that exists is a conflict, because
// ports.ErrInvalid would read as if nothing had been sent.
func (t *Treasury) Initiate(ctx context.Context, in Intent) (ports.PayoutObservation, error) {
	seen := ports.UnknownPayout(in.PayoutID)
	if in.Malformed {
		return seen, t.Script(func() error {
			if t.payouts[in.PayoutID] != nil {
				return ports.ErrConflict
			}
			return ports.ErrInvalid
		})
	}
	err := t.Call(ctx, OpPayout, func() error {
		if old := t.payouts[in.PayoutID]; old != nil {
			if old.intent != in {
				return ports.ErrConflict
			}
			seen = old.seen
			return nil
		}
		pool := t.pools[in.Pool]
		if pool == nil || t.pools[in.Cost] == nil {
			return ports.ErrInvalid
		}
		p := &payout{intent: in, seen: ports.PayoutObservation{PayoutID: in.PayoutID, Outcome: ports.Accepted, Network: in.Network, Target: in.Target,
			Requested: ports.Money{Asset: in.Pool.Asset, Value: in.Amount}, At: t.Now()}}
		if free(pool).Cmp(in.Amount) < 0 {
			p.seen.Outcome, p.seen.Failed, p.seen.Reason = ports.FailedUnpaid, in.Amount, "INSUFFICIENT_FUNDS"
		} else {
			pool.InTransit = exact(pool.InTransit.Add(in.Amount))
		}
		t.payouts[in.PayoutID] = p
		t.Emit(ports.EventPayout, framePayout(p.seen))
		seen = p.seen
		return nil
	})
	if err != nil {
		return ports.UnknownPayout(in.PayoutID), err
	}
	return seen, nil
}

// Freeze sets the part of a pool that the provider holds back, for example
// during its own compliance review. Zero releases it.
func (t *Treasury) Freeze(p Pool, value amount.Decimal) error {
	return t.Script(func() error {
		pool := t.pools[p]
		if pool == nil {
			return ports.ErrNotFound
		}
		next := *pool
		next.Frozen = value
		if !(ports.Money{Asset: p.Asset, Value: value}).Valid() || free(&next).Sign() < 0 {
			return ports.ErrInvalid
		}
		*pool = next
		return nil
	})
}

func free(b *ports.Balance) amount.Decimal {
	return exact(exact(b.Posted.Sub(b.InTransit)).Sub(b.Frozen))
}

// QueryPayout never turns an empty result into a failure.
func (t *Treasury) QueryPayout(ctx context.Context, id string) (ports.PayoutObservation, error) {
	seen := ports.UnknownPayout(id)
	err := t.Call(ctx, OpQuery, func() error {
		p := t.payouts[id]
		if p == nil {
			return ports.ErrNotFound
		}
		seen = p.seen
		return nil
	})
	if err != nil {
		return ports.UnknownPayout(id), err
	}
	return seen, nil
}

// Pay moves part or all of the open amount to the receiver. The channel cost
// leaves its own pool in its own asset.
func (t *Treasury) Pay(id string, value, cost amount.Decimal) error {
	return t.Script(func() error { return t.pay(id, value, cost) })
}

// Settle pays everything that is still open.
func (t *Treasury) Settle(id string, cost amount.Decimal) error {
	return t.Script(func() error {
		p := t.payouts[id]
		if p == nil {
			return ports.ErrNotFound
		}
		return t.pay(id, open(p.seen), cost)
	})
}

func open(o ports.PayoutObservation) amount.Decimal {
	return exact(exact(o.Requested.Value.Sub(o.Settled)).Sub(o.Failed))
}

func (t *Treasury) pay(id string, value, cost amount.Decimal) error {
	p := t.payouts[id]
	if p == nil {
		return ports.ErrNotFound
	}
	in, o := p.intent, &p.seen
	from, fees := t.pools[in.Pool], t.pools[in.Cost]
	if !(ports.Money{Asset: in.Pool.Asset, Value: value}).Valid() || value.Sign() == 0 || value.Cmp(open(*o)) > 0 ||
		!(ports.Money{Asset: in.Cost.Asset, Value: cost}).Valid() || free(fees).Cmp(cost) < 0 {
		return ports.ErrInvalid
	}
	from.Posted = exact(from.Posted.Sub(value))
	from.InTransit = exact(from.InTransit.Sub(value))
	fees.Posted = exact(fees.Posted.Sub(cost))
	o.Settled = exact(o.Settled.Add(value))
	o.Cost = ports.Money{Asset: in.Cost.Asset, Value: exact(o.Cost.Value.Add(cost))}
	o.ExternalRef, o.At, o.Outcome = t.NextID("tx"), t.Now(), ports.Partial
	if open(*o).Sign() == 0 {
		o.Outcome = ports.Succeeded
	}
	line := ports.Transfer{ID: t.id(in.Pool, in.Network, o.ExternalRef, 0), Kind: ports.Payout, Status: ports.Booked, Amount: value,
		PayoutID: id, Counterparty: in.Counterparty, At: o.At}
	t.booked = append(t.booked, line)
	if cost.Sign() > 0 {
		line.ID, line.Kind, line.Amount = t.id(in.Cost, in.Network, o.ExternalRef, 1), ports.ChannelCost, cost
		t.booked = append(t.booked, line)
	}
	t.Emit(ports.EventPayout, framePayout(*o))
	return nil
}

func (t *Treasury) id(p Pool, network, tx string, line uint32) ports.TransferID {
	return ports.TransferID{Env: Env, ProviderAccount: t.account, Asset: p.Asset, Network: network, ExternalTxID: tx, LineIndex: line}
}

// Fail ends the open part with proof that it was not paid. An earlier partial
// payment stays settled.
func (t *Treasury) Fail(id, reason string) error {
	return t.Script(func() error {
		p := t.payouts[id]
		if p == nil {
			return ports.ErrNotFound
		}
		rest := open(p.seen)
		if rest.Sign() == 0 {
			return ports.ErrConflict
		}
		pool := t.pools[p.intent.Pool]
		pool.InTransit = exact(pool.InTransit.Sub(rest))
		p.seen.Failed, p.seen.Reason, p.seen.At = rest, reason, t.Now()
		if p.seen.Settled.Sign() == 0 {
			p.seen.Outcome = ports.FailedUnpaid
		}
		t.Emit(ports.EventPayout, framePayout(p.seen))
		return nil
	})
}

// Return sends a paid amount back after the event, less what the banks kept.
// It books a new line. The payout observation stays as it was.
func (t *Treasury) Return(id string, gross, deducted amount.Decimal) (ports.TransferID, error) {
	var out ports.TransferID
	err := t.Script(func() error {
		p := t.payouts[id]
		if p == nil {
			return ports.ErrNotFound
		}
		total, net := exact(p.returned.Add(gross)), exact(gross.Sub(deducted))
		asset := p.intent.Pool.Asset
		if !(ports.Money{Asset: asset, Value: gross}).Valid() || !(ports.Money{Asset: asset, Value: deducted}).Valid() || net.Sign() <= 0 || total.Cmp(p.seen.Settled) > 0 {
			return ports.ErrInvalid
		}
		p.returned = total
		out = t.id(p.intent.Pool, p.intent.Network, t.NextID("tx"), 0)
		t.book(p.intent.Pool, ports.Transfer{ID: out, Kind: ports.PayoutReturn, Status: ports.Booked, Amount: net, Deducted: deducted,
			PayoutID: id, Counterparty: p.intent.Counterparty, At: t.Now()})
		return nil
	})
	return out, err
}

func (t *Treasury) book(p Pool, line ports.Transfer) {
	pool := t.pools[p]
	pool.Posted = exact(pool.Posted.Add(line.Amount))
	t.booked = append(t.booked, line)
	t.announce(line)
}

// announce reports the movement alone. The screening result has its own event.
func (t *Treasury) announce(line ports.Transfer) {
	line.Risk = ports.Unscreened
	t.Emit(ports.EventTransfer, frameTransfer(line))
}

// Arrival is one incoming detail. TxID and Line may repeat a transaction with
// several details. An empty TxID gets a new number.
type Arrival struct {
	Pool                                 Pool
	Network, TxID, Destination, Contract string
	Counterparty                         ports.Secret
	Line, Confirmations                  uint32
	Amount                               amount.Decimal
	Risk                                 ports.Risk
	Confirming                           bool // Wait for Confirm before the funds count.
}

// Receive must run inside Script. It announces the transfer unscreened and
// sends the screening result, if any, as a separate event.
func (t *Treasury) Receive(a Arrival) (ports.TransferID, error) {
	if a.TxID == "" {
		a.TxID = t.NextID("tx")
	}
	line := ports.Transfer{ID: t.id(a.Pool, a.Network, a.TxID, a.Line), Kind: ports.Deposit, Status: ports.Booked, Amount: a.Amount,
		Counterparty: a.Counterparty, Destination: a.Destination, Contract: a.Contract, Risk: a.Risk, Confirmations: a.Confirmations, At: t.Now()}
	if t.pools[a.Pool] == nil || !line.Valid() {
		return ports.TransferID{}, ports.ErrInvalid
	}
	if t.occupied[line.ID] {
		return ports.TransferID{}, ports.ErrConflict
	}
	t.occupied[line.ID] = true
	if a.Confirming {
		line.Status = ports.Confirming
		t.pending[line.ID] = line
		t.announce(line)
	} else {
		t.book(a.Pool, line)
	}
	if a.Risk != ports.Unscreened {
		t.Emit(ports.EventScreening, frameTransfer(line))
	}
	return line.ID, nil
}

// Confirm books a transfer once it has enough confirmations.
func (t *Treasury) Confirm(id ports.TransferID, pool Pool) error {
	return t.Script(func() error {
		line, ok := t.pending[id]
		if !ok || t.pools[pool] == nil || pool.Asset != id.Asset {
			return ports.ErrNotFound
		}
		delete(t.pending, id)
		line.Status, line.At = ports.Booked, t.Now()
		t.book(pool, line)
		return nil
	})
}

// QueryTransfer answers with the current state of one line, whichever way its number
// is spelled.
func (t *Treasury) QueryTransfer(ctx context.Context, id ports.TransferID) (ports.Transfer, error) {
	var seen ports.Transfer
	err := t.Call(ctx, OpTransfer, func() error {
		line, _ := t.line(id)
		if line == nil {
			return ports.ErrNotFound
		}
		seen = *line
		return nil
	})
	if err != nil {
		return ports.Transfer{}, err
	}
	return seen, nil
}

// line returns a line to change and how to keep the change.
func (t *Treasury) line(id ports.TransferID) (*ports.Transfer, func()) {
	for key, line := range t.pending {
		if key.Key() == id.Key() {
			return &line, func() { t.pending[key] = line }
		}
	}
	for i := range t.booked {
		if t.booked[i].ID.Key() == id.Key() {
			return &t.booked[i], func() {}
		}
	}
	return nil, nil
}

// Restate changes what the provider says about a movement from now on, as a real one
// does when it completes, corrects or contradicts itself. The balances stay.
func (t *Treasury) Restate(id ports.TransferID, change func(*ports.Transfer)) error {
	return t.Script(func() error { return t.restate(id, change) })
}

func (t *Treasury) restate(id ports.TransferID, change func(*ports.Transfer)) error {
	line, keep := t.line(id)
	if line == nil {
		return ports.ErrNotFound
	}
	next := *line
	change(&next)
	if !next.Valid() || next.ID != line.ID || next.Status != line.Status {
		return ports.ErrInvalid
	}
	*line = next
	keep()
	return nil
}

// Screen reports a screening result, also a late one or one that contradicts the
// first.
func (t *Treasury) Screen(id ports.TransferID, risk ports.Risk) error {
	return t.Script(func() error {
		if risk == ports.Unscreened {
			return ports.ErrInvalid
		}
		if err := t.restate(id, func(line *ports.Transfer) { line.Risk = risk }); err != nil {
			return err
		}
		line, _ := t.line(id)
		t.Emit(ports.EventScreening, frameTransfer(*line))
		return nil
	})
}

// ListBalancesAndTransfers reads one page of a cut. A finished cursor opens the
// next cut where the previous one ended.
func (t *Treasury) ListBalancesAndTransfers(ctx context.Context, c ports.Cursor) (ports.StatementPage, error) {
	var page ports.StatementPage
	err := t.Call(ctx, OpStatement, func() error {
		n, from := len(t.cuts), 0
		if c != "" {
			a, b, _ := strings.Cut(string(c), ".")
			i, bad := strconv.Atoi(a)
			at, worse := strconv.Atoi(b)
			if bad != nil || worse != nil || i < 0 || i >= n || at < 0 || at > t.cuts[i].end {
				return ports.ErrInvalid
			}
			from = at
			if at < t.cuts[i].end {
				n = i
			}
		}
		if n == len(t.cuts) {
			t.cuts = append(t.cuts, cut{end: len(t.booked), balances: t.balances(), at: t.Now()})
		}
		now := t.cuts[n]
		end := min(from+t.page, now.end)
		page = ports.StatementPage{Balances: slices.Clone(now.balances), Transfers: slices.Clone(t.booked[from:end]),
			Next: ports.Cursor(fmt.Sprintf("%d.%d", n, end)), More: end < now.end, AsOf: now.at}
		return nil
	})
	if err != nil {
		return ports.StatementPage{}, err
	}
	return page, nil
}

func (t *Treasury) balances() []ports.Balance {
	out := make([]ports.Balance, 0, len(t.order))
	for _, p := range t.order {
		out = append(out, *t.pools[p])
	}
	return out
}
