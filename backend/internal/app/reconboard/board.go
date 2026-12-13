package reconboard

import (
	"cmp"
	"github.com/ckanner/lp-mm/backend/internal/app/reportpage"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/recon"
)

const (
	Trial      = "TRIAL"
	Trading    = "TRADING"
	External   = "EXTERNAL"
	Order      = "ORDER"
	Settlement = "SETTLEMENT"
	Match      = "MATCH"
	Difference = "DIFFERENCE"
	Unknown    = "UNKNOWN"
	Empty      = "EMPTY"
	Red        = "RED"
	Yellow     = "YELLOW"
	None       = "NONE"
)

var (
	layers = []string{Trial, Trading, External, Order, Settlement}
	codes  = []string{recon.Movement, recon.Order, recon.Stock, recon.Trial, recon.Trading, recon.Rolling, recon.Price, recon.Broker, Bank, recon.Receive, recon.Deliver, recon.Deposit, recon.Capacity}
)

func layer(code string) string {
	switch code {
	case recon.Trial:
		return Trial
	case recon.Order:
		return Order
	case recon.Stock, recon.Broker, Bank:
		return External
	case recon.Receive, recon.Deliver, recon.Deposit, recon.Capacity:
		return Settlement
	default:
		return Trading
	}
}

type Observation struct {
	Account, Asset, Amount, Actor, Proof, At string
	Revision                                 int64
}
type Account struct {
	ID                                        int64
	Account, Asset, Venue, Reference, Balance string
	Bound                                     bool
}
type Snapshot struct {
	Accounts []Account
	Scope    SignedScope
}
type Trade struct {
	ID   int64
	Pair string
}
type Frame struct {
	OrderSources map[string]OrderSource `json:"-"`
	RunID        int64
	Report       recon.Report
	Metrics      []recon.Metric
	Trades       []Trade
	BankSnapshot *Snapshot
	Observations []Observation
	Versions     map[string]int64
	Verified     map[string]Resolution
}
type stats struct{ count, missing, differences, unexplained int }

// A movement changes the ledger balance. It cannot establish the amount
// frozen by the venue, even when the available and frozen deltas coincide.
func (l Line) IsFrozenBalance() bool {
	return l.Code == recon.Stock && l.Field == "FROZEN"
}

func (s *stats) add(l Line) {
	s.count++
	switch l.Severity {
	case Red:
		s.differences++
		if l.Verification == nil {
			s.unexplained++
		}
	case Yellow:
		s.missing++
	}
}
func (s stats) state() string {
	switch {
	case s.differences > 0:
		return Difference
	case s.missing > 0:
		return Unknown
	case s.count > 0:
		return Match
	default:
		return Empty
	}
}
func (s stats) summary(group, code string) Summary {
	return Summary{Layer: group, Code: code, State: s.state(), Count: strconv.Itoa(s.count), Missing: strconv.Itoa(s.missing), Differences: strconv.Itoa(s.differences), Unexplained: strconv.Itoa(s.unexplained)}
}

type toleranceKey struct{ code, venue, account, asset string }

func (l Line) toleranceKey() toleranceKey { return toleranceKey{l.Code, l.Venue, l.Account, l.Asset} }

// T19 checks available and frozen amounts individually. Do not spend a
// third-party balance tolerance twice when both fields differ in one direction.
func (f *Frame) classify(items []Line) error {
	limits := map[toleranceKey]amount.Decimal{}
	if f.BankSnapshot != nil {
		for _, t := range f.BankSnapshot.Scope.Limits {
			v, e := amount.Parse(t.Amount, amount.MaxScale)
			if e != nil {
				return ErrInvalid
			}
			limits[toleranceKey{t.Code, t.Venue, t.Account, t.Asset}] = v
		}
	}
	totals := map[toleranceKey]amount.Decimal{}
	for i := range items {
		l := &items[i]
		l.Layer = layer(l.Code)
		l.Severity, l.State = None, Match
		key := l.toleranceKey()
		if l.Layer == External {
			l.Tolerance = limits[key].String()
		}
		if l.Reason == "MISSING_EXTERNAL" || l.Reason == "UNMAPPED" || l.Reason == "NO_SNAPSHOT" || l.Reason == "UNCONFIRMED" {
			l.State, l.Severity = Unknown, Yellow
		} else if l.Reason != "" {
			l.State, l.Severity = Difference, Red
			if l.Difference != nil && limits[key].Sign() > 0 {
				a, ae := amount.ParseSigned(l.Expected, amount.MaxScale)
				b, be := amount.ParseSigned(l.Observed, amount.MaxScale)
				delta, _ := b.Sub(a)
				if ae != nil || be != nil || delta.String() != *l.Difference {
					return ErrInvalid
				}
				if l.Code == recon.Stock {
					totals[key], _ = totals[key].Add(delta)
				}
				if delta.Abs().Cmp(limits[key]) <= 0 {
					l.State, l.Severity, l.Reason = Match, None, "TOLERATED"
				}
			}
		}
	}
	for i := range items {
		l := &items[i]
		key := l.toleranceKey()
		if l.Reason == "TOLERATED" && totals[key].Abs().Cmp(limits[key]) > 0 {
			l.State, l.Severity, l.Reason = Difference, Red, "COMBINED_DIFFERENCE"
		}
		if v, ok := f.Verified[l.ID+"/"+l.Version]; ok {
			if l.Severity != Red {
				return ErrInvalid
			}
			// Preserve legacy journal-only explanations in the audit log,
			// but reopen their frozen differences for independent evidence.
			if !l.IsFrozenBalance() || v.JournalID == "" {
				l.Verification = &v
			}
		}
	}
	return nil
}
func (f *Frame) addBank(p *Page) error {
	snapshot := f.BankSnapshot
	switch {
	case snapshot == nil:
		p.BankScope = "NO_SNAPSHOT"
	case len(snapshot.Accounts) > 0:
		p.BankScope = "CAPTURED"
	case snapshot.Scope.NoBanks && snapshot.Scope.Proof != "":
		p.BankScope = "NO_ENABLED_BANKS"
		return nil
	default:
		p.BankScope = "UNCONFIRMED"
	}
	prefix := "K-" + number(f.RunID) + "-"
	if p.BankScope != "CAPTURED" {
		p.Items = append(p.Items, Line{ID: prefix + "0", Code: Bank, Field: "SCOPE", Reason: p.BankScope, Version: "0"})
		return nil
	}
	observations := map[[2]string]Observation{}
	for _, x := range f.Observations {
		key := [2]string{x.Account, x.Asset}
		if x.Revision <= 0 || observations[key].Revision > 0 {
			return ErrInvalid
		}
		observations[key] = x
	}
	for _, a := range snapshot.Accounts {
		l := Line{ID: prefix + number(a.ID), Code: Bank, Asset: a.Asset, Account: a.Account, Venue: a.Venue, Reference: a.Reference, Field: "BALANCE", Expected: a.Balance, Version: "0", Reason: "MISSING_EXTERNAL"}
		key := [2]string{a.Account, a.Asset}
		if !a.Bound {
			l.Field, l.Reason = "MAPPING", "UNMAPPED"
		} else if x, ok := observations[key]; ok {
			delete(observations, key)
			scale, e := amount.FiatScale(a.Asset)
			expected, e1 := amount.ParseSigned(a.Balance, scale)
			observed, e2 := amount.ParseSigned(x.Amount, scale)
			if e != nil || e1 != nil || e2 != nil {
				return ErrInvalid
			}
			delta, _ := observed.Sub(expected)
			value := delta.String()
			l.Version, l.Observed, l.Difference = number(x.Revision), observed.String(), &value
			l.RecordedBy, l.RecordedAt, l.Proof = x.Actor, x.At, x.Proof
			l.Reason = ""
			if delta.Sign() != 0 {
				l.Reason = Difference
			}
		}
		p.Items = append(p.Items, l)
	}
	if len(observations) > 0 {
		return ErrInvalid
	}
	return nil
}

// Build reuses the original comparison. A metric with no finding was equal at
// that cut. The number of components must exactly equal the sealed report.
func (f *Frame) Build(entity string, id int64) (Page, error) {
	r := f.Report
	loc, e := time.LoadLocation(r.Cut.Zone)
	if e != nil || r.Cut.Zone == "" || r.Cut.Zone == "Local" || r.Cut.At.IsZero() || r.Cut.Entity != entity || r.Cut.ID <= 0 || f.RunID != id || id <= 0 || len(r.Checks) != 12 {
		return Page{}, ErrInvalid
	}
	p := Page{Batch: "B-" + number(id), Entity: entity, Owner: r.Owner, AsOf: r.Cut.At.UTC().Format(UTC), Day: r.Cut.At.In(loc).Format(time.DateOnly), Zone: r.Cut.Zone, Items: []Line{}}
	// Consume the exact multiset of original findings. MISSING_INTERNAL is
	// generated by the external sheet and has no corresponding local metric.
	type key struct {
		code, trace, value string
		source             recon.Source
		key                recon.Key
	}
	found := map[key][]recon.Finding{}
	for i, x := range r.Findings {
		if x.ID != int64(i+1) {
			return Page{}, ErrInvalid
		}
		k := key{x.Check, x.Trace, x.Expected, x.Source, x.Key}
		found[k] = append(found[k], x)
	}
	metrics := slices.Clone(f.Metrics)
	for _, t := range f.Trades {
		ref := "O" + number(t.ID)
		metrics = append(metrics, recon.Metric{Check: recon.Price, Trace: ref, Datum: recon.Datum{Key: recon.Key{Kind: "LOCAL", Asset: t.Pair, Reference: ref, Field: "PRICE"}, Value: "EXACT"}})
	}
	for _, x := range r.Findings {
		if x.Reason == "MISSING_INTERNAL" {
			metrics = append(metrics, recon.Metric{Check: x.Check, Trace: x.Trace, Source: x.Source, Datum: recon.Datum{Key: x.Key}})
		}
	}
	for i, m := range metrics {
		l := Line{ID: "M-" + number(id) + "-" + strconv.Itoa(i+1), Code: m.Check, Venue: m.Venue, Account: m.Account, Asset: m.Asset, Field: m.Field, Reference: m.Trace, Expected: m.Value, Observed: m.Value, Version: "1"}
		k := key{m.Check, m.Trace, m.Value, m.Source, m.Key}
		if rows := found[k]; len(rows) != 0 {
			x := rows[0]
			found[k] = rows[1:]
			l.ID = "D-" + number(id) + "-" + number(x.ID)
			l.Version = number(max(1, f.Versions[l.ID]))
			l.Observed, l.Reason = x.Observed, x.Reason
			if x.Difference != "" {
				l.Difference = &x.Difference
				if IsOrderIdentifier(x) {
					l.identityDiff = l.Difference
				}
			}
			if m.Check == recon.Broker && m.Field == "MAPPING" && x.Observed == "UNMAPPED" {
				l.Reason = "UNMAPPED"
			}
		}
		if m.Venue == "" && m.Compare != "" && l.Observed != m.Compare {
			return Page{}, ErrInvalid
		}
		if i < len(f.Metrics) {
			l.OrderKind = f.orderKind(m)
		}
		p.Items = append(p.Items, l)
	}
	for _, rows := range found {
		if len(rows) != 0 {
			return Page{}, ErrInvalid
		}
	}
	if f.addBank(&p) != nil || f.classify(p.Items) != nil {
		return Page{}, ErrInvalid
	}
	var all stats
	parts := map[string]stats{}
	for i := range p.Items {
		l := &p.Items[i]
		if !slices.Contains(codes, l.Code) {
			return Page{}, ErrInvalid
		}
		all.add(*l)
		for _, key := range []string{l.Code, l.Layer} {
			count := parts[key]
			count.add(*l)
			parts[key] = count
		}
	}
	i := 0
	for _, code := range codes {
		if code == Bank {
			continue
		}
		if r.Checks[i].Code != code || r.Checks[i].Count != parts[code].count {
			return Page{}, ErrInvalid
		}
		i++
	}
	p.State = all.state()
	for _, group := range layers {
		p.Layers = append(p.Layers, parts[group].summary(group, ""))
	}
	for _, code := range codes {
		p.Checks = append(p.Checks, parts[code].summary(layer(code), code))
	}
	return p, nil
}

// The cursor binds the complete statement, authorization and filters. A
// concurrent observation or explanation invalidates the next page instead of
// letting the client combine two revisions into one export.
func (p Page) Select(q Query, actor string, revision int64) (Page, error) {
	if q.View == "" {
		q.View = "layer"
	}
	if q.Limit == 0 {
		q.Limit = 50
	}
	if q.Batch != p.Batch || q.View != "layer" && q.View != "currency" && q.View != "issues" || q.Layer != "" && !slices.Contains(layers, q.Layer) || q.Asset != "" && !assetRE.MatchString(q.Asset) || q.Limit < 1 || q.Limit > 100 || len(q.Cursor) > 128 {
		return Page{}, ErrInvalid
	}
	cursor := q.Cursor
	q.Cursor = ""
	binding := digest([]any{p, actor, revision, q})
	marker := func(offset int64) string { return number(offset) + "-" + digest([]any{binding, offset}) }
	offset := int64(0)
	if cursor != "" {
		token, _, _ := strings.Cut(cursor, "-")
		offset = parse(token, "", false)
		if offset < 1 || marker(offset) != cursor {
			return Page{}, ErrInvalid
		}
	}
	rows := make([]Line, 0, len(p.Items))
	for _, l := range p.Items {
		if q.Layer != "" && q.Layer != l.Layer || q.Asset != "" && q.Asset != l.Asset || q.View == "issues" && l.Severity == None {
			continue
		}
		// Mask only the returned copy. Original reports and correction
		// bindings must retain the historical arithmetic, even a zero.
		if l.identityDiff != nil {
			l.Difference = nil
		}
		rows = append(rows, l)
	}
	if cursor != "" && offset >= int64(len(rows)) {
		return Page{}, ErrInvalid
	}
	slices.SortFunc(rows, func(a, b Line) int {
		byLayer, byAsset := cmp.Compare(slices.Index(layers, a.Layer), slices.Index(layers, b.Layer)), strings.Compare(a.Asset, b.Asset)
		if q.View == "currency" {
			byLayer, byAsset = byAsset, byLayer
		}
		priority := 0
		if q.View == "issues" {
			priority = strings.Compare(a.Severity, b.Severity)
		}
		return cmp.Or(priority, byLayer, byAsset, strings.Compare(a.Code, b.Code), strings.Compare(a.ID, b.ID))
	})
	end := min(offset+int64(q.Limit), int64(len(rows)))
	n, ok := reportpage.Fit(rows[offset:end])
	if !ok {
		return Page{}, ErrInvalid
	}
	end = offset + int64(n)
	if end < int64(len(rows)) {
		p.NextCursor = marker(end)
	}
	p.Items = rows[offset:end]
	return p, nil
}
