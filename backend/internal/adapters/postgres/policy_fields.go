package postgres

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"

	ops "github.com/ckanner/lp-mm/backend/internal/app/operations"
	board "github.com/ckanner/lp-mm/backend/internal/app/policyboard"
	"github.com/ckanner/lp-mm/backend/internal/domain/catalog"
	"github.com/ckanner/lp-mm/backend/internal/domain/orders"
)

type boardField struct {
	board.Rule
	original boardOriginal
	target   *string
}
type boardAttribute struct {
	kind, name, unit string
	target           *string
}

var privateStampDigits = regexp.MustCompile(`[0-9]{8}`)

// Import writers accept wider identifiers than the browser. Give these, as
// well as account-like IDs, an opaque reference to the public change only.
// Never hash a guessable private ID. The prefix is reserved even for ordinary
// users; the reference is neither an identity nor an authorization input.
func (b *boardFrame) ruleStamp(id string, head int64, stamp boardItemStamp) (string, string) {
	if head > 0 && stamp.Head == head && stamp.AtUS > 0 && stamp.AtUS <= b.at && identifier.MatchString(stamp.Actor) {
		at := boardTime(stamp.AtUS)
		if !catalog.ValidSubject(stamp.Actor) || privateStampDigits.MatchString(stamp.Actor) || strings.HasPrefix(strings.ToUpper(stamp.Actor), "ACTOR-REF-") {
			return ops.ResourceID(b.Entity, "ACTOR-REF", id, "", at), at
		}
		return stamp.Actor, at
	}
	return "", ""
}

func (b *boardFrame) fields(s ops.Operator) ([]boardField, error) {
	out := b.setupFields(s)
	allowed := b.active() && s.TradingLead && s.CanWrite("RULE_MANAGE")
	add := func(o boardOriginal, r board.Rule, ptr *string, editable bool) {
		if r.ResourceID == "" {
			key := r.Pair
			if key == "" {
				key = r.Instrument
			}
			if r.Venue != "" {
				key += "@" + r.Venue + "@" + r.Account
			}
			r.ResourceID = ops.ResourceID(b.Entity, r.Kind, r.Party, r.Subject, key)
		}
		choices := []string{}
		for _, v := range b.Profile.Choices[r.ResourceID] {
			// A signed name alone cannot introduce an unapproved template.
			// Only schedules resolve the current selection and its same-name
			// candidate from exactly the same immutable map. Keep the full
			// calendar once in Current, including for read-only operators.
			if o.calendar != nil && (v == o.calendar.Schedule || !o.calendar.Schedules[v].Enabled) {
				continue
			}
			if len(r.Options) == 0 && !namedChoice(r.Kind) || slices.Contains(r.Options, v) {
				choices = append(choices, v)
			}
		}
		r.Options = choices
		r.Editable = allowed && editable && s.CanWrite(r.ResourceID) && len(choices) > 0
		r.Sensitive = true
		r.Version = opNumber(b.Profile.Revision)
		head := o.Version
		if ptr != nil {
			r.Value = *ptr
			head = b.Profile.Revision
		}
		// Never attribute a field to the most recent whole-document editor.
		// With no verifiable origin keep the value visible and the stamp blank.
		r.Actor, r.UpdatedAt = b.ruleStamp(r.ResourceID, head, b.RuleStamps[r.ResourceID])
		if r.Name == "" {
			r.Name = r.Kind
		}
		r.Description = r.Name + "。保存前核对原值、新值和单位，提交后重新读取生效版本。"
		out = append(out, boardField{r, o, ptr})
	}
	for _, o := range b.Resources {
		v := o.view(s)
		name := map[string]string{"CREDIT_LIMIT": "客户信用额度", "DEPOSIT_LIMIT": "预存上限", "NEAR_LIMIT": "临近限额", "SINGLE_LIMIT": "单笔上限", "DAILY_LIMIT": "单日上限",
			"LONG_LIMIT": "客户多头上限", "SHORT_LIMIT": "客户空头上限", "QUANTITY_THRESHOLD": "风控数量阈值", "RATING": "客户评级", "PAIR_BPS": "币对点差", "QUOTE_TEMPLATE": "报价数量档模板", "PAIR_ENABLED": "客户币对开关", "VENUE_ENABLED": "客户场所开关"}[o.Kind]
		add(o, board.Rule{Section: o.Section, ResourceID: o.ResourceID, Kind: o.Kind, Name: name, Value: o.Raw, Unit: o.Unit, Source: "ops_resources", Options: v.Options, Party: o.Party, Subject: o.Subject, Pair: o.Symbol, Venue: o.Route.Venue, Instrument: o.Route.Pair, Account: o.Account}, nil, v.Editable && o.visible(s))
		if o.Kind != "PAIR_BPS" {
			continue
		}
		var p orders.Policy
		if json.Unmarshal(o.Policy, &p) != nil {
			return nil, ErrInvalid
		}
		// The legacy directory projects the fallback value. The rules editor
		// compares the stored value and names the fallback independently.
		pair := &out[len(out)-1]
		pair.Value = p.PairBPS
		if p.PairBPS == "" && p.GlobalBPS != "" {
			pair.Description = "本币对未单设点差，默认沿用基准点差 " + p.GlobalBPS + " bps。客户场所点差优先。"
		}
		price := func(kind, name, value, unit, venue, account string) {
			add(o, board.Rule{Section: "prices", Kind: kind, Name: name, Value: value, Unit: unit, Source: "trading_policies", Party: o.Party, Subject: o.Subject, Pair: o.Symbol, Venue: venue, Account: account}, nil, true)
		}
		price("GLOBAL_BPS", "基准点差", p.GlobalBPS, "bps", "", "")
		price("MANUAL_BPS", "改价偏离上限", p.ManualBPS, "bps", "", "")
		price("QUOTE_TTL", "报价有效期", opNumber(p.TTL.Milliseconds()), "ms", "", "")
		price("USD_LONG", "美元多头敞口上限", p.LongUSD, "USD", "", "")
		price("USD_SHORT", "美元空头敞口上限", p.ShortUSD, "USD", "", "")
		used := map[string]bool{}
		for _, r := range p.Routes {
			if !used[r.Venue] {
				price("CUSTOMER_BPS", "客户场所点差", p.CustomerBPS[r.Venue], "bps", r.Venue, r.Account)
				used[r.Venue] = true
			}
		}
		for i, l := range p.Tiers {
			rank := strconv.Itoa(i + 1)
			add(o, board.Rule{Section: "prices", Kind: "TIER_" + rank, Name: "第" + rank + "档数量与加点", Value: l.Through + " / " + l.ExtraBPS, Unit: "数量 / bps", Source: "trading_policies", Party: o.Party, Subject: o.Subject, Pair: o.Symbol}, nil, false)
		}
	}
	for _, x := range b.Fiat {
		add(boardOriginal{opResource: opResource{Version: x.Revision}}, board.Rule{Section: "settings", Kind: "FIAT_ENABLED", Name: "法币开关", Instrument: x.Currency, Value: strconv.FormatBool(x.Enabled), Options: []string{"true", "false"}, Source: "fiat_versions"}, nil, true)
	}
	group := func(section, symbol, venue, account string, fields ...boardAttribute) {
		for _, a := range fields {
			add(boardOriginal{}, board.Rule{Section: section, Kind: a.kind, Name: a.name, Instrument: symbol, Venue: venue, Account: account, Unit: a.unit, Source: "ops_policy_versions"}, a.target, true)
		}
	}
	p := &b.Profile
	group("settings", "", "", "", boardAttribute{"ANCHOR_RATE", "锚定汇率", "USD", &p.AnchorRate}, boardAttribute{"DEPEG_LOWER", "脱锚下界", "USD", &p.DepegLower}, boardAttribute{"DEPEG_UPPER", "脱锚上界", "USD", &p.DepegUpper})
	for i := range p.Limits {
		l := &p.Limits[i]
		asset, _, _ := strings.Cut(l.Instrument, "/")
		group("risk", l.Instrument, "", "",
			boardAttribute{"LONG_BAND", "多头持仓带", asset, &l.LongBand}, boardAttribute{"SHORT_BAND", "空头持仓带", asset, &l.ShortBand},
			boardAttribute{"LONG_CAP", "多头数量上限", asset, &l.LongLimit}, boardAttribute{"SHORT_CAP", "空头数量上限", asset, &l.ShortLimit},
			boardAttribute{"LONG_USD", "多头金额上限", "USD", &l.LongUSD}, boardAttribute{"SHORT_USD", "空头金额上限", "USD", &l.ShortUSD},
			boardAttribute{"MINIMUM", "最小对冲量", asset, &l.Minimum}, boardAttribute{"GROSS_USD", "组合合计上限", "USD", &l.MaxGrossUSD},
			boardAttribute{"LOSS_USD", "浮动亏损上限", "USD", &l.MaxLossUSD}, boardAttribute{"NORMAL_TOLERANCE", "常规容忍度", "ratio", &l.NormalTolerance},
			boardAttribute{"FORCED_TOLERANCE", "强制容忍度", "ratio", &l.ForcedTolerance}, boardAttribute{"MAX_EXCESS", "超带时长上限", "ms", &l.MaxExcessMS},
			boardAttribute{"LONG_WAIT", "多头等待时长", "ms", &l.LongWaitMS}, boardAttribute{"SHORT_WAIT", "空头等待时长", "ms", &l.ShortWaitMS})
	}
	for i := range p.Sources {
		x := &p.Sources[i]
		group("venues", x.Instrument, x.Venue, x.Account, boardAttribute{"SOURCE_ENABLED", "场所开关", "", &x.Enabled},
			boardAttribute{"MARKET_TTL", "行情有效期", "ms", &x.TTLMS})
		add(boardOriginal{calendar: x}, board.Rule{Section: "venues", Kind: "SCHEDULE", Name: "场所开放与暂停时段", Instrument: x.Instrument, Venue: x.Venue, Account: x.Account, Unit: "模板", Source: "ops_policy_versions"}, &x.Schedule, true)
		if x.FeeBasis == "PER_BASE" {
			group("venues", x.Instrument, x.Venue, x.Account, boardAttribute{"FX_FEE", "每单位外汇手续费", "报价币", &x.FeePerBase})
		} else {
			group("venues", x.Instrument, x.Venue, x.Account, boardAttribute{"FEE_RATE", "场所手续费率", "ratio", &x.FeeRate})
		}
	}
	actor, at := b.ruleStamp("HALT", b.Control, boardItemStamp{Head: b.Control, Actor: b.ControlActor, AtUS: b.ControlUS})
	out = append(out, boardField{Rule: board.Rule{Section: "settings", Kind: "HALT", Name: "紧急停发", Value: strconv.FormatBool(!b.Running), Source: "execution_controls", Sensitive: true,
		ResourceID: "HALT", Version: opNumber(b.Control), Options: []string{}, Description: "停发与恢复发送分别授权，恢复须核对全部执行节点。", Actor: actor, UpdatedAt: at}})
	for _, v := range b.Stops {
		id := ops.ResourceID(s.Entity, "RESUME_RISK", "", "", v.Instrument)
		actor, at := b.ruleStamp(id, v.Control, boardItemStamp{Head: v.Control, Actor: v.Actor, AtUS: v.Changed})
		out = append(out, boardField{Rule: board.Rule{Section: "risk", Kind: "RESUME_RISK", Name: "止损状态", Instrument: v.Instrument, Value: strconv.FormatBool(v.Stopped), Source: "positions", Sensitive: true,
			Actor: actor, UpdatedAt: at, ResourceID: id, Version: opNumber(v.Control), PositionVersion: opNumber(v.Revision), Options: []string{}, Description: "恢复持仓带需要当前止损与仓位两个版本。"}})
	}
	slices.SortFunc(out, func(a, b boardField) int {
		if a.UpdatedAt != b.UpdatedAt {
			return strings.Compare(b.UpdatedAt, a.UpdatedAt)
		}
		return strings.Compare(a.ResourceID, b.ResourceID)
	})
	return out, nil
}
