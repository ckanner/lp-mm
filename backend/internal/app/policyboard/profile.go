package policyboard

import (
	"slices"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/checkup"
	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
	"github.com/ckanner/lp-mm/backend/internal/domain/risk"
)

// Approval is imported after independent verification. Choices binds each
// editable resource to the complete allow-list under this authority.
// No public command can supply a rate, source or proof on behalf of the signer.
type Approval struct {
	PairSetups                         []PairSetup `json:",omitempty"`
	Entity, Verifier, Proof            string
	Expected, FromUS, UntilUS          int64
	AnchorRate, DepegLower, DepegUpper string
	Sources                            []Source
	Limits                             []Limit
	Marks                              []Mark
	Choices                            map[string][]string
}
type Source struct {
	Venue, Instrument, ExternalID, Account, Inventory, Collateral string
	FeeRate, FeeBasis, FeePerBase, TTLMS, Schedule, Enabled       string
	SpecUS, Revision                                              int64
	Schedules                                                     map[string]market.Policy
}
type Limit struct {
	Instrument                                                         string
	LongBand, ShortBand, LongLimit, ShortLimit, LongUSD, ShortUSD      string
	Minimum, MaxGrossUSD, MaxLossUSD, NormalTolerance, ForcedTolerance string
	MaxExcessMS, LongWaitMS, ShortWaitMS                               string
}

// Mark signs how far above the observed price a quantity tier is valued when it
// is checked against a monetary limit. The price itself is never signed and
// never stored here. It comes from the live book each time.
type Mark struct{ Pair, BufferBPS string }

var fullBPS, _ = amount.Parse("10000", 0)

func (m Mark) valid() bool {
	d, ok := parse(m.BufferBPS)
	return ok && d.Cmp(fullBPS) < 0 && (market.Source{Venue: "mark", Pair: m.Pair}).Valid()
}

type Stamp struct {
	Actor string
	AtUS  int64
	// Bind the effective board clock to the exact changed source version.
	// Earlier profiles, and edits within the profile itself, have no binding.
	SourceAfter int64 `json:",omitempty"`
}
type Runtime struct {
	BankCurrencies []string
	ImportedUS     int64
	Changes        map[string]Stamp
	Approval
	Revision, ChangedUS int64
	Actor               string
	Blocked             bool
}

func (r Runtime) Active(entity string, us int64) bool {
	return r.Entity == entity && !r.Blocked && r.Revision > 0 && r.ChangedUS > 0 && r.ChangedUS <= us &&
		r.FromUS > 0 && us >= r.FromUS && us < r.UntilUS && recon.ValidRef(r.Proof)
}
func parse(x string) (amount.Decimal, bool) {
	d, e := amount.Parse(x, amount.MaxScale)
	return d, e == nil && d.String() == x
}
func positive(x string) bool { d, ok := parse(x); return ok && d.Sign() > 0 }
func Duration(ms string) time.Duration {
	n := version(ms)
	if n < 0 || n > int64((1<<63-1)/time.Millisecond) {
		return -1
	}
	return time.Duration(n) * time.Millisecond
}
func (l Limit) Control(entity string, revision int64) (risk.Config, risk.Window, bool) {
	k := risk.Key{Entity: entity, Instrument: l.Instrument}
	c := risk.Config{Revision: revision, BandsSet: true, MaxExcess: Duration(l.MaxExcessMS)}
	w := risk.Window{Key: k, Revision: revision, LongWait: Duration(l.LongWaitMS), ShortWait: Duration(l.ShortWaitMS)}
	for _, f := range []struct {
		text string
		dest *amount.Decimal
	}{
		{l.LongBand, &c.Long.Band}, {l.ShortBand, &c.Short.Band}, {l.LongLimit, &c.Long.MaxQuantity}, {l.ShortLimit, &c.Short.MaxQuantity},
		{l.LongUSD, &c.Long.MaxUSD}, {l.ShortUSD, &c.Short.MaxUSD}, {l.Minimum, &c.Minimum}, {l.MaxGrossUSD, &c.MaxGrossUSD}, {l.MaxLossUSD, &c.MaxLossUSD},
		{l.NormalTolerance, &c.NormalTolerance}, {l.ForcedTolerance, &c.ForcedTolerance},
	} {
		d, ok := parse(f.text)
		if !ok {
			return risk.Config{}, risk.Window{}, false
		}
		*f.dest = d
	}
	return c, w, k.Valid() && w.ValidFor(k) && c.Approved()
}
func (r Runtime) Control(pair string) (risk.Config, risk.Window, bool) {
	for _, l := range r.Limits {
		if l.Instrument == pair {
			return l.Control(r.Entity, r.Revision)
		}
	}
	return risk.Config{}, risk.Window{}, false
}
func (s Source) Market() market.Policy {
	p := s.Schedules[s.Schedule]
	p.TTL = Duration(s.TTLMS)
	return p
}
func (s Source) valid(at int64) bool {
	fee, ok := parse(s.FeeRate)
	one, _ := amount.Parse("1", 0)
	if !ok || fee.Cmp(one) >= 0 || s.SpecUS <= 0 || s.SpecUS > at || s.Revision < 1 || !orders.ValidID(s.ExternalID) || !catalog.ValidSubject(s.Account) ||
		!orders.ValidID(s.Inventory) || !(market.Source{Venue: s.Venue, Pair: s.Instrument}).Valid() || s.Enabled != "true" && s.Enabled != "false" ||
		!s.Market().Valid() || !s.Market().Enabled {
		return false
	}
	for id, p := range s.Schedules {
		if !orders.ValidID(id) || !p.Enabled || !p.Valid() {
			return false
		}
	}
	base, _, _ := strings.Cut(s.Instrument, "/")
	if _, err := amount.FiatScale(base); err == nil {
		_, ok = parse(s.FeePerBase)
		return ok && fee.Sign() == 0 && s.FeeBasis == "PER_BASE" && orders.ValidID(s.Collateral) && s.Collateral != s.Inventory
	}
	return s.FeePerBase == "" && s.Collateral == "" && (s.FeeBasis == "QUOTE" || s.FeeBasis == "RECEIVED")
}
func (r Runtime) Source(venue, pair, account, inventory string) (Source, bool) {
	for _, s := range r.Sources {
		if s.Venue == venue && s.Instrument == pair && s.Enabled == "true" && s.Account == account && s.Inventory == inventory {
			return s, true
		}
	}
	return Source{}, false
}
func (r Runtime) Valid(at int64) bool {
	a, ok := parse(r.AnchorRate)
	lo, low := parse(r.DepegLower)
	hi, high := parse(r.DepegUpper)
	if !r.Active(r.Entity, at) || r.Expected < 0 || r.Expected >= r.Revision || !catalog.ValidSubject(r.Entity) || !catalog.ValidSubject(r.Verifier) ||
		!catalog.ValidSubject(r.Actor) || !ok || !low || !high || lo.Sign() <= 0 || lo.Cmp(a) > 0 || a.Cmp(hi) > 0 || len(r.Sources) == 0 || len(r.Limits) == 0 {
		return false
	}
	keys := map[string]bool{}
	for _, l := range r.Limits {
		if _, _, v := l.Control(r.Entity, r.Revision); !v || keys[l.Instrument] {
			return false
		}
		keys[l.Instrument] = true
	}
	for _, s := range r.Sources {
		k := s.Venue + "@" + s.Instrument
		if keys[k] || !keys[s.Instrument] || !s.valid(at) {
			return false
		}
		keys[k] = true
	}
	for _, m := range r.Marks {
		k := "mark:" + m.Pair
		if keys[k] || !m.valid() {
			return false
		}
		keys[k] = true
	}
	for id, options := range r.Choices {
		if !orders.ValidID(id) || len(options) == 0 || len(options) > 128 {
			return false
		}
		for i, o := range options {
			if !text(o) || slices.Contains(options[:i], o) {
				return false
			}
		}
	}
	return true
}

// WithinSingle tests every proposed ladder, even if a blocked venue would
// currently make the largest tier unreachable. The price is the observed one.
func (r Runtime) WithinSingle(p orders.Policy, pair string, price amount.Decimal, single, currency string) bool {
	for _, m := range r.Marks {
		if m.Pair == pair {
			return p.WithinSingle(price, m.BufferBPS, single, currency)
		}
	}
	return false
}

// Wider reports whether one side holds a larger band than an earlier approval.
func (l Limit) Wider(was Limit, long bool) bool {
	next, last := l.ShortBand, was.ShortBand
	if long {
		next, last = l.LongBand, was.LongBand
	}
	a, _ := parse(next)
	b, _ := parse(last)
	return a.Cmp(b) > 0
}

// BandTightened tells the operator that the dollar limit just saved can be
// worth less than the approved band, which every decision then tightens.
const BandTightened = "BAND_TIGHTENED"

// WithinBand tests one side's band against its dollar limit, at the observed
// price raised by the approved buffer. A pair without quantity tiers, such as
// an FX leg, has no buffer and is tested at the price itself. Without a price
// only a band of zero holds.
func (r Runtime) WithinBand(pair string, price amount.Decimal, long bool) bool {
	c, _, ok := r.Control(pair)
	i := slices.IndexFunc(r.Marks, func(m Mark) bool { return m.Pair == pair })
	side := c.Short
	if long {
		side = c.Long
	}
	if !ok || price.Sign() <= 0 {
		return ok && side.Band.Sign() == 0
	}
	var extra amount.Decimal
	if i >= 0 {
		extra, _ = parse(r.Marks[i].BufferBPS)
	}
	unit, _ := amount.Parse("10000", 0)
	factor, _ := unit.Add(extra)
	value, _ := side.Band.Mul(price)
	raised, _ := value.Mul(factor)
	allowed, _ := side.MaxUSD.Mul(unit)
	return raised.Cmp(allowed) <= 0
}

// Snapshot is the public, non-authorizing projection for the checkup view.
// Availability is replaced with the primary market head at read time.
func (r Runtime) Snapshot() checkup.Profile {
	p := checkup.Profile{Buffers: map[string]string{}, AnchorRate: r.AnchorRate, DepegLower: r.DepegLower, DepegUpper: r.DepegUpper}
	for _, m := range r.Marks {
		p.Buffers[m.Pair] = m.BufferBPS
	}
	used := map[string]bool{}
	for _, s := range r.Sources {
		if !used[s.Venue] {
			p.Venues = append(p.Venues, checkup.Venue{Venue: s.Venue, Enabled: true, FeeRate: s.FeeRate})
			used[s.Venue] = true
		}
		p.Routes = append(p.Routes, checkup.Source{Venue: s.Venue, Instrument: s.Instrument, Enabled: s.Enabled == "true", FeeRate: s.FeeRate, SpecAt: time.UnixMicro(s.SpecUS).UTC().Format(time.RFC3339Nano)})
	}
	for _, l := range r.Limits {
		p.Limits = append(p.Limits, checkup.Limit{Instrument: l.Instrument, Enabled: true, LongBand: l.LongBand, ShortBand: l.ShortBand, LongLimit: l.LongLimit, ShortLimit: l.ShortLimit})
	}
	return p
}

// Fence applies the intersection of the feed's live validity, account
// authorization, and this entity's schedule. It never extends a market TTL.
func (r Runtime) Fence(s Source, b *market.Snapshot, us int64) bool {
	p := s.Market()
	now := time.UnixMicro(us).UTC()
	if !s.valid(us) || s.Enabled != "true" || s.Venue != b.Venue || s.Instrument != b.Pair || !p.Open(b.At, now) || !b.Complete(p.MaxLevels) {
		return false
	}
	for _, end := range []time.Time{p.Deadline(b.At), time.UnixMicro(r.UntilUS).UTC()} {
		if end.Before(b.ValidUntil) {
			b.ValidUntil = end
		}
	}
	return now.Before(b.ValidUntil)
}

// Charge prices a quote using net executable prices. Quantities are
// conservatively reduced when venue fees are withheld from the received base.
func (s Source) Charge(b *market.Snapshot) bool {
	rate, _ := parse(s.FeeRate)
	absolute, _ := parse(s.FeePerBase)
	one, _ := amount.Parse("1", 0)
	factor, _ := one.Sub(rate)
	b.Bids = slices.Clone(b.Bids)
	b.Asks = slices.Clone(b.Asks)
	for i, l := range b.Bids {
		fee, _ := l.Price.Mul(rate)
		if s.FeeBasis == "PER_BASE" {
			fee = absolute
		}
		net, _ := l.Price.Sub(fee)
		b.Bids[i].Price, _ = net.Round(amount.MaxScale, amount.Floor)
	}
	for i, l := range b.Asks {
		fee, _ := l.Price.Mul(rate)
		if s.FeeBasis == "PER_BASE" {
			fee = absolute
		}
		net, _ := l.Price.Add(fee)
		if s.FeeBasis == "RECEIVED" {
			net, _ = l.Price.Div(factor, amount.MaxScale, amount.Ceiling)
			qty, _ := l.Quantity.Mul(factor)
			b.Asks[i].Quantity, _ = qty.Round(amount.MaxScale, amount.Floor)
		}
		b.Asks[i].Price, _ = net.Round(amount.MaxScale, amount.Ceiling)
	}
	return b.Complete(s.Market().MaxLevels)
}
