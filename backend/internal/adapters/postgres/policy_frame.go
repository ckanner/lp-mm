package postgres

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/checkup"
	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/gen/db"
)

type boardProvider struct {
	ID, Provider, Kind        string
	Alias                     string `json:"account_alias"`
	Revision, Latest, Healthy int64
	Enabled                   bool
	Bindings                  []boardBinding
}
type boardBinding struct{ Key, Role, Currency string }
type boardFiat struct {
	Currency string
	Revision int64
	Enabled  bool
}
type boardStop struct {
	Actor             string
	Changed           int64
	Instrument        string
	Revision, Control int64
	Stopped           bool
}
type boardOriginal struct {
	setup           *setupGroup
	MissingAccounts bool
	calendar        *board.Source
	opResource
}

// A rules-only result from the same cut as the actual values. Head belongs
// to the individual source, not to the possibly unrelated board revision.
type boardItemStamp struct {
	Head  int64
	Actor string
	AtUS  int64
}
type boardQuote struct {
	Party, Subject, Pair            string
	Policy, Product, Fiat, Revision int64
}
type boardFrame struct {
	Banks                []setupBank
	Candidates           []setupCandidate
	setupUntil           int64
	invalidBooks         checkup.BookFailures
	RouteBooks           []json.RawMessage
	RuleStamps           map[string]boardItemStamp
	BankCurrencies       []string
	ControlActor         string
	ControlUS            int64
	Entity               string
	Profile              board.Runtime
	Registered, Running  bool
	Control, MaxRevision int64
	Current              checkup.Profile
	Providers            []boardProvider
	Fiat                 []boardFiat
	Stops                []boardStop
	Resources            []boardOriginal
	Quotes               []boardQuote
	at                   int64
	prices               map[string]amount.Decimal
}

func (f *Facts) lockBoardFrame(ctx context.Context, entity, setup string) (boardFrame, error) {
	// Match the trigger order of publishing and the client close path.
	if _, err := f.q.LockBoardQuote(ctx, entity); err != nil {
		return boardFrame{}, err
	}
	if _, err := f.q.LockPolicyRegistry(ctx, entity); err != nil {
		return boardFrame{}, err
	}
	resource := ""
	if setup != "" {
		resource = "setup"
		if setup != "import" {
			if err := f.q.LockSetupBudgets(ctx, db.LockSetupBudgetsParams{Entity: entity, Resource: setup}); err != nil {
				return boardFrame{}, err
			}
		}
	}
	if err := f.q.FreezeBoardLimits(ctx, entity); err != nil {
		return boardFrame{}, err
	}
	if err := f.lockBook(ctx, entity); err != nil {
		return boardFrame{}, err
	}
	return f.readBoardFrame(ctx, entity, resource)
}

// Neither history query runs while holding the risk and account locks.
func (f *Facts) readBoardFrame(ctx context.Context, entity, resource string) (boardFrame, error) {
	row, e := f.q.PolicyBoardFrame(ctx, db.PolicyBoardFrameParams{
		Entity: entity, PairSetups: resource == "setup" || resource == "rules", VenueActivity: resource == "venue-status",
		RuleStamps: resource == "rules", PairDepth: resource != "venue-status",
	})
	if e != nil {
		return boardFrame{}, e
	}
	var b boardFrame
	if json.Unmarshal(row.Snapshot, &b) != nil || b.Entity != entity || row.AtUs <= 0 {
		return boardFrame{}, ErrInvalid
	}
	b.at = row.AtUs
	b.prices = quotePrices(b.RouteBooks, b.at)
	if resource == "active-pairs" {
		b.invalidBooks = checkRouteBooks(b.Current.Routes, b.RouteBooks, b.at)
	}
	return b, nil
}
func (b boardFrame) bound(s board.Source) bool {
	base, quote, _ := strings.Cut(s.Instrument, "/")
	for _, e := range b.Providers {
		if !e.Enabled || e.ID != s.ExternalID || e.Alias != s.Account || e.Provider != s.Venue {
			continue
		}
		role := "VENUE"
		if s.FeeBasis == "PER_BASE" {
			if e.Kind != "BROKER" || !slices.Contains(e.Bindings, boardBinding{s.Collateral, "BROKER_MARGIN", quote}) {
				return false
			}
			role = "BROKER_POSITION"
		} else if e.Kind != "CEX" {
			return false
		}
		return slices.Contains(e.Bindings, boardBinding{s.Inventory, role, base}) && slices.Contains(e.Bindings, boardBinding{s.Inventory, role, quote})
	}
	return false
}
func (b boardFrame) active() bool {
	return b.Registered && b.Profile.Active(b.Entity, b.at)
}
func (b boardFrame) one(kind, party, pair string) boardOriginal {
	for _, o := range b.Resources {
		if o.Kind == kind && o.Party == party && o.Symbol == pair {
			return o
		}
	}
	return boardOriginal{}
}
func (b boardFrame) routeLive(r orders.Route) bool {
	s, ok := b.Profile.Source(r.Venue, r.Pair, r.Account, r.Inventory)
	if !b.active() || r.Disabled || !ok || !b.bound(s) {
		return false
	}
	for _, v := range b.Current.Routes {
		if v.Venue == r.Venue && v.Instrument == r.Pair && v.Available && v.Enabled {
			return true
		}
	}
	return false
}
func (b boardFrame) pair(o boardOriginal) (board.Pair, error) {
	p := b.one("PAIR_ENABLED", o.Party, o.Symbol)
	a := board.Pair{Party: o.Party, Subject: o.Subject, Pair: o.Symbol, Version: opNumber(o.Version), Enabled: p.Enabled, Legs: []board.Leg{}, Section: "pairs"}
	if !a.Enabled {
		return a, nil
	}
	var spec catalog.Product
	var policy orders.Policy
	if json.Unmarshal(p.Policy, &spec) != nil || json.Unmarshal(o.Policy, &policy) != nil {
		return board.Pair{}, ErrInvalid
	}
	var fiat int64
	if spec.Settlement.PermitAnchor {
		_, ccy, _ := strings.Cut(o.Symbol, "/")
		for _, f := range b.Fiat {
			if f.Currency == ccy && f.Enabled {
				fiat = f.Revision
			}
		}
		a.Blocked = fiat == 0 || !slices.Contains(b.Profile.BankCurrencies, ccy) || spec.Settlement.Rate != b.Profile.AnchorRate || spec.Settlement.Lower != b.Profile.DepegLower || spec.Settlement.Upper != b.Profile.DepegUpper
	}
	for _, symbol := range []string{spec.Spot, spec.FX} {
		if symbol == "" {
			continue
		}
		leg := board.Leg{Instrument: symbol, Venues: []string{}}
		for _, r := range policy.Routes {
			if r.Disabled || r.Pair != symbol {
				continue
			}
			if b.invalidBooks.Rejects(checkup.Route(r), symbol == spec.Spot) {
				leg.BookInvalid = true
			} else if b.routeLive(r) {
				leg.Venues = append(leg.Venues, r.Venue)
			}
		}
		slices.Sort(leg.Venues)
		leg.Blocked = leg.BookInvalid || len(leg.Venues) == 0
		a.BookInvalid = a.BookInvalid || leg.BookInvalid
		for _, stop := range b.Stops {
			if stop.Instrument == symbol && stop.Stopped {
				leg.Blocked = true
			}
		}
		a.Legs = append(a.Legs, leg)
		a.Blocked = a.Blocked || leg.Blocked
	}
	// The pricing engine takes the spread from the spot leg, or from
	// the FX leg on FX-only paths. A direct anchor uses just the defaults.
	prices := checkup.Policy{CustomerBPS: policy.CustomerBPS, PairBPS: policy.PairBPS, GlobalBPS: policy.GlobalBPS, Tiers: policy.Tiers}
	bases := []string{""}
	if len(a.Legs) > 0 {
		bases = a.Legs[0].Venues
	}
	a.Blocked = a.Blocked || o.MissingAccounts || !orders.SettlementSupported(o.Symbol, spec.Settlement.Asset) ||
		!slices.ContainsFunc(bases, prices.CanPrice) || !b.Running || !b.active() || !b.ladder(policy, o.Symbol, "") || !spec.Hours.Open(time.UnixMicro(b.at))
	// Preserve an outstanding promise even when its hedge route goes red.
	a.Quoting = slices.Contains(b.Quotes, boardQuote{o.Party, o.Subject, o.Symbol, o.Version, p.Version, fiat, b.Profile.Revision})
	return a, nil
}
func boardTime(us int64) string {
	if us <= 0 {
		return ""
	}
	return time.UnixMicro(us).UTC().Format("2006-01-02T15:04:05.000000Z")
}
func (b boardFrame) observed(us int64) string {
	if us > b.at {
		return ""
	}
	return boardTime(us)
}
func (b boardFrame) venues(id string) []board.Venue {
	out := []board.Venue{}
	for _, v := range b.Providers {
		if id != "" && id != v.ID {
			continue
		}
		out = append(out, board.Venue{ExternalID: v.ID, Venue: v.Provider, Account: v.Alias, Kind: v.Kind, Enabled: v.Enabled,
			LastMarketAt: b.observed(v.Latest), LastHealthyAt: b.observed(v.Healthy), Version: opNumber(v.Revision), Section: "venues"})
	}
	slices.SortFunc(out, func(a, b board.Venue) int {
		if a.LastMarketAt != b.LastMarketAt {
			return strings.Compare(b.LastMarketAt, a.LastMarketAt)
		}
		return strings.Compare(a.ExternalID, b.ExternalID)
	})
	return out
}
func (b boardFrame) rows(s ops.Operator, q ops.Query) (any, error) {
	switch q.Resource {
	case "active-pairs":
		out := []board.Pair{}
		for _, v := range b.Resources {
			if v.Kind != "PAIR_BPS" || q.ID != "" && q.ID != v.ResourceID {
				continue
			}
			a, e := b.pair(v)
			if e != nil {
				return nil, e
			}
			if a.Enabled {
				out = append(out, a)
			}
		}
		return out, nil
	case "venue-status":
		return b.venues(q.ID), nil
	default:
		items := []board.Rule{}
		all, e := b.fields(s)
		if e != nil {
			return nil, e
		}
		for _, f := range all {
			if (q.ID == "" || q.ID == f.ResourceID) && (q.Section == "" || f.Section == q.Section) {
				if q.ID != "" {
					if err := f.describe(b.Entity); err != nil {
						return nil, err
					}
				}
				items = append(items, f.Rule)
			}
		}
		return items, nil
	}
}

const boardByteLimit = 56 << 10

// Each page must fit the browser's byte limit, including HTML escaping.
// Recompute boundaries from this same immutable projection, so changing a
// cursor cannot skip rows within a page or resume halfway through a row.
func boardSlice[T any](rows []T, start, size int64) ([]T, int64, error) {
	if start < 0 || size <= 0 || start > 0 && start >= int64(len(rows)) {
		return nil, 0, opInvalid()
	}
	var begin int64
	used := 0
	for i, x := range rows {
		raw, _ := json.Marshal(x)
		n := len(raw) + 1
		if int64(i)-begin == size || used+n > boardByteLimit {
			if n > boardByteLimit && used == 0 {
				return nil, 0, ErrInvalid
			}
			if begin == start {
				return rows[begin:i:i], int64(i), nil
			}
			begin, used = int64(i), 0
			if begin > start || n > boardByteLimit {
				return nil, 0, opInvalid()
			}
		}
		used += n
	}
	if begin != start {
		return nil, 0, opInvalid()
	}
	return rows[start:], 0, nil
}
func canReadBoard(s ops.Operator) bool {
	return s.Valid() && s.EntityWide() && s.Has("OPS_CONTEXT") && s.Has("CONFIG_READ")
}
func (f *Facts) ReadPolicyBoard(ctx context.Context, s ops.Operator, q ops.Query) (board.Page, error) {
	if !canReadBoard(s) || q.Resource != "rules" && !s.Has("REGISTRY_READ") {
		return board.Page{}, opForbidden()
	}
	if !slices.Contains([]string{"active-pairs", "venue-status", "rules"}, q.Resource) ||
		q.Section != "" && (q.Resource != "rules" || !slices.Contains([]string{"settings", "risk", "venues", "pairs", "prices", "parties"}, q.Section)) ||
		q.ID != "" && !orders.ValidID(q.ID) {
		return board.Page{}, opInvalid()
	}
	c, size, e := pageFor(s, q)
	if e != nil {
		return board.Page{}, e
	}
	b, e := f.readBoardFrame(ctx, s.Entity, q.Resource)
	if e != nil {
		return board.Page{}, e
	}
	rows, e := b.rows(s, q)
	if e != nil {
		return board.Page{}, e
	}
	raw, _ := json.Marshal(rows)
	key := strings.TrimPrefix(cashReference("board", string(raw), opNumber(int64(size)), opNumber(b.Profile.Revision), opNumber(b.Control)), "board:")
	var start, end int64
	if c.Last != "" {
		if c.Last != key {
			return board.Page{}, opError("VERSION_CONFLICT")
		}
		start = c.At
	}
	page := board.Page{Revision: key, AsOf: boardTime(b.at)}
	switch r := rows.(type) {
	case []board.Pair:
		page.Items, end, e = boardSlice(r, start, int64(size))
	case []board.Venue:
		page.Items, end, e = boardSlice(r, start, int64(size))
	case []board.Rule:
		page.Items, end, e = boardSlice(r, start, int64(size))
	}
	if e != nil {
		return board.Page{}, e
	}
	if end > 0 {
		c.Last, c.At = key, end
		page.NextCursor = c.encode()
	}
	return page, nil
}
