package cex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/ports/venue"
)

const (
	statementRows = 1000
	// Pages with business of this batch, for orders and for fills each.
	statementPages = 5
	// Pages that only hold earlier business. They are read once per process.
	statementEarlier = 20
	// The opening was dated by our clock and an order by theirs. A reading of
	// the account is refused beyond this offset and duration, the opening
	// balance included. So what lies further back is earlier by either clock.
	// The bound is the same in every process, whatever is measured today.
	statementMargin = signedWindow + clockElapsed
)

// ErrTestnetHistory says that this batch has outgrown the bounded reader. It
// does not pass by itself.
var ErrTestnetHistory = errors.New("testnet history exceeds the page limit")

// testnetOpened is how far the numbers of orders and fills are known to end
// before the books were opened. Nothing there can change any more, so later
// readings start behind it.
type testnetOpened struct{ orders, fills testnetMark }

type testnetMark struct {
	recon.Earlier
	next int64
}

func (m *testnetMark) pass(id, ms int64) {
	m.Count++
	m.LastID, m.LastUS, m.next = strconv.FormatInt(id, 10), ms*1000, id+1
}

type statementOrder struct {
	orderReply
	Time int64
}

func (o statementOrder) last() int64 { return max(o.Time, o.UpdateTime) }

// statementEntry is an order as its fills have to describe it.
type statementEntry struct {
	reference     string
	side          venue.Side
	filled, total amount.Decimal
	compared      bool
}

type testnetStatement struct {
	state  *testnetState
	offset time.Duration
	since  time.Time
	sheet  recon.Sheet
	seen   map[recon.Key]bool
	sums   []byte
}

// Statement reads balances, orders and fills from the exchange alone. It takes
// nothing from the local books or from what an earlier send returned. Business
// before the opening of the books is counted, everything else is stated,
// whoever caused it. Only one caller may use it at a time.
func (s *SpotTestnet) Statement(ctx context.Context, opened time.Time) (recon.Sheet, error) {
	offset, err := s.state.clock(ctx)
	if err != nil {
		return recon.Sheet{}, err
	}
	// What could lie on either side of the opening is stated, never passed over.
	since := opened.Add(-statementMargin)
	r := testnetStatement{state: s.state, offset: offset, since: since, seen: map[recon.Key]bool{}}
	r.sheet.Source = recon.Source{Venue: "alpha", Account: "demo"}
	r.sheet.Origin = &recon.Origin{SinceUS: since.UnixMicro(), ClockUS: offset.Microseconds()}
	if err := r.read(ctx); err != nil {
		return recon.Sheet{}, err
	}
	sum := sha256.Sum256(r.sums)
	r.sheet.Cursor = "testnet-" + hex.EncodeToString(sum[:])
	return r.sheet, nil
}

func (r *testnetStatement) early(ms int64) bool { return time.UnixMilli(ms).Before(r.since) }

func (r *testnetStatement) ask(ctx context.Context, path string, args url.Values, dst any) (*recon.Read, error) {
	query := path
	if len(args) > 0 {
		query += "?" + args.Encode() // before the signature and its time
	}
	sent := r.state.now()
	data, err := r.state.fetch(ctx, r.offset, http.MethodGet, path, args, dst)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	r.sums = append(r.sums, sum[:]...)
	reads := append(r.sheet.Origin.Reads, recon.Read{Query: query, SHA256: hex.EncodeToString(sum[:]), SentUS: sent.UnixMicro(), ReceivedUS: r.state.now().UnixMicro()})
	r.sheet.Origin.Reads = reads
	return &reads[len(reads)-1], nil
}

func (r *testnetStatement) record(kind, asset, reference string, fields [][2]string) error {
	for _, f := range fields {
		row, err := recon.Datum{Key: recon.Key{Kind: kind, Asset: asset, Reference: reference, Field: f[0]}, Value: f[1]}.Normalize()
		if err != nil || r.seen[row.Key] {
			return venue.ErrConflict
		}
		r.seen[row.Key] = true
		r.sheet.Rows = append(r.sheet.Rows, row)
	}
	return nil
}

func (r *testnetStatement) read(ctx context.Context) error {
	if err := r.balances(ctx); err != nil {
		return err
	}
	seen := r.state.opened
	kept := seen
	orders, err := r.orders(ctx, &seen.orders, &kept.orders)
	if err != nil {
		return err
	}
	if err := r.fills(ctx, orders, &seen.fills, &kept); err != nil {
		return err
	}
	r.sheet.Origin.Orders, r.sheet.Origin.Fills = seen.orders.Earlier, seen.fills.Earlier
	r.state.opened = kept
	return nil
}

// The books of this batch hold these two assets. The account has many more.
func (r *testnetStatement) balances(ctx context.Context) error {
	var account trialAccount
	read, err := r.ask(ctx, "/api/v3/account", url.Values{}, &account)
	if err != nil {
		return err
	}
	if account.UID != r.state.grant.UID {
		return venue.ErrConflict
	}
	read.Rows = len(account.Balances)
	found := 0
	for _, b := range account.Balances {
		if b.Asset != "BTC" && b.Asset != "USDT" {
			continue
		}
		found++
		if err := r.record("BALANCE", b.Asset, b.Asset, [][2]string{{"AVAILABLE", b.Free}, {"FROZEN", b.Locked}}); err != nil {
			return err
		}
	}
	if found != 2 {
		return venue.ErrUnknown
	}
	return nil
}

// statementList reads rising numbers until the exchange has no more. A full last
// page proves nothing about what follows it.
func statementList[T any](ctx context.Context, r *testnetStatement, path, cursor string, next int64, row func(T) (id *int64, ms int64)) ([]T, error) {
	var all []T
	earlier, current := 0, 0
	for earlier < statementEarlier && current < statementPages {
		var page []T
		read, err := r.ask(ctx, path, url.Values{"symbol": {testnetSymbol}, cursor: {strconv.FormatInt(next, 10)}, "limit": {strconv.Itoa(statementRows)}}, &page)
		if err != nil {
			return nil, err
		}
		if page == nil {
			return nil, venue.ErrUnknown
		}
		read.Rows = len(page)
		old := true
		for _, item := range page {
			id, ms := row(item)
			if id == nil || *id < next || ms <= 0 {
				return nil, venue.ErrConflict
			}
			next = *id + 1
			old = old && r.early(ms)
		}
		all = append(all, page...)
		if len(page) < statementRows {
			return all, nil
		}
		if old {
			earlier++
		} else {
			current++
		}
	}
	return nil, ErrTestnetHistory
}

func (r *testnetStatement) orders(ctx context.Context, seen, kept *testnetMark) (map[int64]*statementEntry, error) {
	list, err := statementList(ctx, r, "/api/v3/allOrders", "orderId", kept.next, func(o statementOrder) (*int64, int64) { return o.OrderID, o.Time })
	if err != nil {
		return nil, err
	}
	entries := map[int64]*statementEntry{}
	names := map[string]bool{}
	leading := true
	for _, o := range list {
		id := *o.OrderID
		number := strconv.FormatInt(id, 10)
		state := orderState(o.Status)
		if o.Symbol != testnetSymbol {
			return nil, venue.ErrConflict
		}
		entry := &statementEntry{reference: "order/" + number, side: o.Side}
		entries[id] = entry
		if r.early(o.last()) {
			seen.pass(id, o.last())
			if leading = leading && state.Terminal(); leading {
				kept.pass(id, o.last())
			}
			continue
		}
		if state == venue.Unknown {
			return nil, venue.ErrUnknown
		}
		leading, entry.compared = false, true
		entry.filled, _ = amount.Parse(o.ExecutedQty, amount.MaxScale) // checked with its row
		// A stranger's name may be unusable here or taken already. The number of
		// the exchange always tells its order apart.
		if recon.ValidRef(o.ClientOrderID) && !names[o.ClientOrderID] {
			entry.reference = o.ClientOrderID
			names[o.ClientOrderID] = true
		}
		fields := [][2]string{{"STATE", string(state)}, {"SIDE", string(o.Side)}, {"FILLED", o.ExecutedQty}, {"REMOTE_ID", number}}
		// An order by value has no quantity of its own.
		if quantity, err := amount.Parse(o.OrigQty, amount.MaxScale); err != nil || quantity.Sign() > 0 {
			fields = append(fields, [2]string{"QUANTITY", o.OrigQty})
		}
		if err := r.record("ORDER", testnetPair, entry.reference, fields); err != nil {
			return nil, err
		}
	}
	return entries, nil
}

// The fills have to add up to the orders. Until they do, one of the two lists
// is behind and neither is evidence.
func (r *testnetStatement) fills(ctx context.Context, orders map[int64]*statementEntry, seen *testnetMark, kept *testnetOpened) error {
	list, err := statementList(ctx, r, "/api/v3/myTrades", "fromId", kept.fills.next, func(f tradeReply) (*int64, int64) { return f.ID, f.Time })
	if err != nil {
		return err
	}
	leading := true
	for _, f := range list {
		if f.OrderID == nil || f.Symbol != testnetSymbol {
			return venue.ErrConflict
		}
		early := r.early(f.Time)
		settled := early && *f.OrderID < kept.orders.next
		if early {
			seen.pass(*f.ID, f.Time)
		}
		if leading = leading && settled; leading {
			kept.fills.pass(*f.ID, f.Time)
		}
		if settled {
			continue
		}
		order := orders[*f.OrderID]
		if order == nil {
			return venue.ErrUnknown
		}
		quantity, err := amount.ParsePositive(f.Qty, amount.MaxScale)
		if err != nil || f.IsBuyer == nil || *f.IsBuyer != (order.side == venue.Buy) {
			return venue.ErrConflict
		}
		order.total, _ = order.total.Add(quantity) // an overflow never equals the order
		if early {
			continue
		}
		charged := f.CommissionAsset
		if fee, err := amount.Parse(f.Commission, amount.MaxScale); err == nil && fee.Sign() == 0 {
			charged = "NONE"
		}
		if err := r.record("FILL", testnetPair, strconv.FormatInt(*f.ID, 10), [][2]string{{"ORDER_ID", order.reference}, {"QUANTITY", f.Qty},
			{"PRICE", f.Price}, {"FEE", f.Commission}, {"FEE_ASSET", charged}, {"EXECUTED_US", strconv.FormatInt(f.Time*1000, 10)}}); err != nil {
			return err
		}
	}
	for _, order := range orders {
		if order.compared && order.total != order.filled {
			return venue.ErrUnknown
		}
	}
	return nil
}
