package checkup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/market"
)

type inspection struct {
	in       Input
	out      Report
	venues   map[string]Venue
	sources  map[market.Source]Source
	limits   map[string]Limit
	checked  map[string]bool
	accounts map[string]External
	banks    map[string]bool
	findings map[string]bool
}

func fingerprint(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// InspectSettings supplies one current revision per fiat. Always derive the
// choices and fingerprint from the real cut, including the disabled switch.
// A preview changes only a private copy of that switch, never a product.
func (in *Input) prepareFiats(out *Report) error {
	out.Candidates = []string{}
	target := -1
	for i, f := range in.Fiats {
		if _, err := amount.FiatScale(f.Currency); err != nil || f.Enabled || f.Revision <= 0 {
			continue
		}
		out.Candidates = append(out.Candidates, f.Currency)
		if f.Currency == in.SimulatedCurrency {
			target = i
		}
	}
	slices.Sort(out.Candidates)
	if in.SimulatedCurrency == "" {
		return nil
	}
	if target < 0 {
		return ErrNotCandidate
	}
	out.SimulatedCurrency = in.SimulatedCurrency
	out.Revision = fingerprint([]string{"preview", out.Revision, in.SimulatedCurrency})
	in.Fiats = slices.Clone(in.Fiats)
	in.Fiats[target].Enabled = true
	return nil
}

func Evaluate(in Input) (Report, error) {
	if !catalog.ValidSubject(in.Entity) || in.AsOf.UnixMicro() <= 0 || in.AsOf.Location() != time.UTC || in.AsOf.Nanosecond()%1000 != 0 {
		return Report{}, ErrInvalid
	}
	report := Report{Revision: in.revision(), SettingsRevision: in.SettingsRevision, AsOf: in.AsOf.Format("2006-01-02T15:04:05.000000Z"), Items: []Finding{}, Guides: guides()}
	if err := in.prepareFiats(&report); err != nil {
		return Report{}, err
	}
	c := inspection{in: in, out: report, venues: map[string]Venue{}, sources: map[market.Source]Source{}, limits: map[string]Limit{}, checked: map[string]bool{},
		accounts: map[string]External{}, banks: map[string]bool{}, findings: map[string]bool{}}
	if !c.index() {
		return Report{}, ErrInvalid
	}
	c.settings()
	c.products()
	for _, f := range in.Fiats {
		if f.Enabled && !c.banks[f.Currency] {
			c.add("FIAT_BANK", "缺少同币种的有效收付款银行户", Location{Section: "externals", Currency: f.Currency})
		}
	}
	for _, p := range in.Customers {
		if _, e := amount.ParsePositive(p.Limit, amount.MaxScale); e != nil {
			c.add("CUSTOMER_LIMIT", "客户未配置有效限额", Location{Section: "parties", Party: p.Party})
		}
		if !p.Recipient {
			c.add("NO_RECIPIENT", "客户没有启用的收款白名单", Location{Section: "recipients", Party: p.Party})
		}
	}
	for _, l := range in.Profile.Limits {
		if l.Enabled {
			c.limit(l.Instrument)
		}
	}
	slices.SortFunc(c.out.Items, func(a, b Finding) int {
		return strings.Compare(a.Severity+a.Code+a.ID, b.Severity+b.Code+b.ID)
	})
	c.out.Complete = c.out.Red == 0
	return c.out, nil
}

func (c *inspection) add(code, description string, loc Location) {
	id := "C-" + fingerprint([]any{c.in.Entity, code, loc})[:32]
	if c.findings[id] {
		return
	}
	c.findings[id] = true
	severity := "RED"
	switch code {
	case "CUSTOMER_LIMIT", "NO_RECIPIENT", "POSITION_BAND", "STALE_SPEC", "DEPEG_THRESHOLD":
		severity = "YELLOW"
		c.out.Yellow++
	default:
		c.out.Red++
	}
	c.out.Items = append(c.out.Items, Finding{ID: id, Severity: severity, Code: code, Description: description, Revision: c.out.Revision, AsOf: c.out.AsOf, Location: loc})
}

func (c *inspection) index() bool {
	for _, v := range c.in.Profile.Venues {
		if _, ok := c.venues[v.Venue]; ok || !catalog.ValidSubject(v.Venue) {
			return false
		}
		c.venues[v.Venue] = v
	}
	for _, r := range c.in.Profile.Routes {
		k := market.Source{Venue: r.Venue, Pair: r.Instrument}
		if _, ok := c.sources[k]; ok || !k.Valid() {
			return false
		}
		c.sources[k] = r
	}
	for _, l := range c.in.Profile.Limits {
		k := market.Source{Venue: "risk", Pair: l.Instrument}
		if _, ok := c.limits[l.Instrument]; ok || !k.Valid() {
			return false
		}
		c.limits[l.Instrument] = l
	}
	for _, x := range c.in.Externals {
		if x.Kind == "BANK" {
			if x.bound() {
				for _, a := range x.Accounts {
					c.banks[a.Currency] = true
				}
			}
		} else {
			if _, ok := c.accounts[x.Provider]; ok {
				return false
			}
			c.accounts[x.Provider] = x
		}
		if !x.bound() {
			c.binding(x, "")
		}
	}
	return true
}

func (c *inspection) binding(x External, pair string) {
	loc := Location{Section: "externals", ResourceID: x.ID, Instrument: pair}
	if x.Kind != "BANK" {
		loc.Venue = x.Provider
	}
	c.add("ACCOUNT_BINDING", "外部账户缺少有效的同主体、同用途账本绑定", loc)
}

func (x External) bound() bool {
	if x.ID == "" || !x.Enabled || len(x.Accounts) == 0 || x.Provider == "" || x.Alias == "" {
		return false
	}
	currencies := map[string]int{}
	for _, a := range x.Accounts {
		if !a.Active || a.Owner != x.Provider || a.Currency == "" || a.Key == "" {
			return false
		}
		var mask int
		switch x.Kind {
		case "BANK":
			if a.Category != "BANK" || a.Role != "BANK" || a.Subaccount != x.Alias {
				return false
			}
			mask = 1
		case "CEX":
			if a.Category != "VENUE" || a.Role != "VENUE" || a.Subaccount != x.Alias {
				return false
			}
			mask = 1
		case "BROKER":
			if a.Category != "BROKER" {
				return false
			}
			switch {
			case a.Role == "BROKER_POSITION" && a.Subaccount == x.Alias+".position":
				mask = 1
			case a.Role == "BROKER_MARGIN" && a.Subaccount == x.Alias+".margin":
				mask = 2
			default:
				return false
			}
		default:
			return false
		}
		if currencies[a.Currency]&mask != 0 {
			return false
		}
		currencies[a.Currency] |= mask
	}
	if x.Kind == "BROKER" {
		for _, m := range currencies {
			if m != 3 {
				return false
			}
		}
	}
	return true
}

func (x External) matches(r Route, spot bool) bool {
	if !x.bound() || x.Alias != r.Account || spot && x.Kind != "CEX" || !spot && x.Kind != "BROKER" {
		return false
	}
	base, quote, _ := strings.Cut(r.Pair, "/")
	var left, right bool
	for _, a := range x.Accounts {
		if a.Role == "BROKER_MARGIN" || a.Key != r.Inventory {
			continue
		}
		left = left || a.Currency == base
		right = right || a.Currency == quote
	}
	return left && right
}

func validRate(value string, bps bool) bool {
	rate, e := amount.Parse(value, amount.MaxScale)
	maxRate := "1"
	if bps {
		maxRate = "10000"
	}
	limit, _ := amount.Parse(maxRate, 0)
	return e == nil && rate.Cmp(limit) < 0
}

func (c *inspection) settings() {
	p := c.in.Profile
	anchor, e := amount.ParsePositive(p.AnchorRate, amount.MaxScale)
	if e != nil || c.in.SettingsRevision == "" {
		c.add("ANCHOR_RATE", "缺少本版经核准的锚定汇率", Location{Section: "settings", Currency: "USDT"})
	}
	low, e1 := amount.ParsePositive(p.DepegLower, amount.MaxScale)
	high, e2 := amount.ParsePositive(p.DepegUpper, amount.MaxScale)
	if e1 != nil || e2 != nil || low.Cmp(high) > 0 || e == nil && (low.Cmp(anchor) > 0 || high.Cmp(anchor) < 0) {
		c.add("DEPEG_THRESHOLD", "USDT 脱锚上下界缺失或无效", Location{Section: "settings", Currency: "USDT"})
	}
	enabled := map[string]bool{}
	for _, v := range p.Venues {
		if v.Enabled {
			enabled[v.Venue] = true
		}
	}
	for venue := range c.accounts {
		enabled[venue] = true
	}
	perVenue := map[string]bool{}
	for _, r := range p.Routes {
		if !r.Enabled {
			continue
		}
		v := c.venues[r.Venue]
		enabled[r.Venue] = true
		perVenue[r.Venue] = true
		loc := Location{Section: "settings", Venue: r.Venue, Instrument: r.Instrument}
		fee := r.FeeRate
		if fee == "" {
			fee = v.FeeRate
		}
		if !validRate(fee, false) {
			c.add("VENUE_FEE", "场所费率缺失或无效", loc)
		}
		at, err := time.Parse(time.RFC3339Nano, r.SpecAt)
		if err != nil || !strings.HasSuffix(r.SpecAt, "Z") || at.After(c.in.AsOf) || c.in.AsOf.Sub(at) > 24*time.Hour {
			c.add("STALE_SPEC", "场所规格超过一天未刷新或核验时点无效", loc)
		}
	}
	for venue := range enabled {
		if !perVenue[venue] && !validRate(c.venues[venue].FeeRate, false) {
			c.add("VENUE_FEE", "场所费率缺失或无效", Location{Section: "settings", Venue: venue})
		}
		if _, ok := c.accounts[venue]; !ok {
			c.binding(External{Provider: venue}, "")
		}
	}
}

func (c *inspection) limit(pair string) {
	if c.checked[pair] {
		return
	}
	c.checked[pair] = true
	l := c.limits[pair]
	loc := Location{Section: "risk", Instrument: pair}
	if l.LongBand == "" || l.ShortBand == "" {
		c.add("POSITION_BAND", "持仓带缺失的方向按 0 核对", loc)
	}
	if !l.Enabled || !within(l.LongBand, l.LongLimit) || !within(l.ShortBand, l.ShortLimit) {
		c.add("POSITION_LIMIT", "双向持仓上限缺失、无效或小于持仓带", loc)
	}
}
func within(band, limit string) bool {
	if band == "" {
		band = "0"
	}
	b, e := amount.Parse(band, amount.MaxScale)
	l, err := amount.ParsePositive(limit, amount.MaxScale)
	return e == nil && err == nil && b.Cmp(l) <= 0
}
