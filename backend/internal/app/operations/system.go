package operations

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

// All local calendar displays are derived from the same rule as the day limit.
type DeskContext struct {
	Entity   string `json:"entity"`
	Zone     string `json:"zone"`
	AsOf     string `json:"asOf"`
	Revision string `json:"revision"`
}

type StaffChange struct {
	OperationID     string `json:"operationId"`
	Principal       string `json:"principal"`
	ExpectedVersion string `json:"expectedVersion"`
	Role            string `json:"role"`
	Enabled         bool   `json:"enabled"`
	Unlock          bool   `json:"unlock"`
	Reason          string `json:"reason"`
}

func (x StaffChange) CommandID() string { return x.OperationID }

type StaffPage struct {
	AsOf       string        `json:"asOf"`
	NextCursor string        `json:"nextCursor"`
	Items      []StaffMember `json:"items"`
}
type StaffMember struct {
	Principal   string `json:"principal"`
	Role        string `json:"role"`
	Enabled     bool   `json:"enabled"`
	Locked      bool   `json:"locked"`
	Version     string `json:"version"`
	TradingLead bool   `json:"tradingLead"`
	Editable    bool   `json:"editable"`
}

type AuditLog struct {
	AsOf       string     `json:"asOf"`
	NextCursor string     `json:"nextCursor"`
	Items      []LogEntry `json:"items"`
}
type LogEntry struct {
	OperationID string      `json:"operationId"`
	Actor       string      `json:"actor"`
	At          string      `json:"at"`
	Address     string      `json:"address"`
	Section     string      `json:"section"`
	Kind        string      `json:"kind"`
	ResourceID  string      `json:"resourceId"`
	Result      string      `json:"result"`
	Reason      string      `json:"reason"`
	OldValue    string      `json:"oldValue"`
	NewValue    string      `json:"newValue"`
	Trade       *TradeAudit `json:"trade,omitempty"`
}

// TradeAudit identifies the immutable attempt, not an order or a command.
type TradeAudit struct {
	EventID    string           `json:"eventId"`
	Party      string           `json:"party"`
	Subject    string           `json:"subject"`
	Channel    string           `json:"channel"`
	Adjustment *QuoteAdjustment `json:"adjustment,omitempty"`
}

type QuoteAdjustment struct {
	ParentID   string `json:"parentId"`
	Pair       string `json:"pair"`
	Side       string `json:"side"`
	Quantity   string `json:"quantity"`
	PriorPrice string `json:"priorPrice"`
	Price      string `json:"price"`
}

// A role change accepts neither arbitrary grants nor a new authentication
// surface. Role conversion removes all previous grants. New rights are always
// granted by independent enrollment. Peers with administrative powers are
// protected from takeover by each other.
func (s Operator) ManagesStaff(p id.Profile) bool {
	if !s.CanWrite("STAFF_ADMIN") || !s.Has("STAFF_READ") || !s.EntityWide() || p.Organization != s.Entity || p.Principal == s.Actor || p.TradingLead || !p.Valid() {
		return false
	}
	return (p.Role == id.Operator || p.Role == id.OpsReader || p.Role == id.Trader) && !slices.ContainsFunc(p.Grants, func(g string) bool {
		return strings.HasSuffix(g, "_ADMIN") || g == "APPROVAL_GRANT"
	})
}

type HealthSnapshot struct {
	Entity   string       `json:"entity"`
	AsOf     string       `json:"asOf"`
	Revision string       `json:"revision"`
	Items    []HealthCard `json:"items"`
}
type HealthCard struct {
	ID            string       `json:"id"`
	Name          string       `json:"name"`
	Kind          string       `json:"kind"`
	State         string       `json:"state"`
	Summary       string       `json:"summary"`
	LastHealthyAt string       `json:"lastHealthyAt"`
	Impact        string       `json:"impact"`
	Diagnostics   []Diagnostic `json:"diagnostics"`
}
type Diagnostic struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// Signal comes from a trusted process monitor. There is deliberately no
// arbitrary error, URL, account, header or response text in this structure.
type Signal struct {
	// A durable monitor can restore the previous response after a restart.
	LastOnline time.Time
	At         time.Time
	Until      time.Time
	State      string
	// Pending distinguishes a completed scan with unresolved work from a missing observation.
	Pending bool
}
type sample struct {
	Signal
	last time.Time
}
type Signals struct {
	// Testnet is set once, before the first request.
	Testnet bool
	mu      sync.RWMutex
	samples map[string]sample
}

var sensors = []struct{ key, name, kind, impact string }{
	{"system", "主系统", "PROCESS", "无法办理新的查询和登记"},
	{"database", "主数据库", "DATABASE", "成交、记账和资金查询不可用"},
	{"binance-market", "币安行情", "CEX_MARKET", "报价不能使用币安深度"},
	{"binance-trade", "币安交易接口", "CEX_TRADE", "无法提交或查询币安委托"},
	{"bitstamp-market", "Bitstamp 行情", "CEX_MARKET", "报价不能使用 Bitstamp 深度"},
	{"bitstamp-trade", "Bitstamp 交易接口", "CEX_TRADE", "无法提交或查询 Bitstamp 委托"},
	{"kraken-market", "Kraken 行情", "CEX_MARKET", "报价不能使用 Kraken 深度"},
	{"kraken-trade", "Kraken 交易接口", "CEX_TRADE", "无法提交或查询 Kraken 委托"},
	{"broker", "外汇经纪商会话", "FIX", "外汇腿不能使用该会话报价或对冲"},
	{"reconciliation", "定时对账", "RECONCILIATION", "未取得新批次时不能确认账实一致"},
	{"sweep", "兜底扫描", "SWEEP", "未决委托或超时风险不能自动跟进"},
	{"alert", "告警渠道", "ALERT", "值班人可能无法收到通知"},
}

// On the spot testnet the Binance sensors watch the testnet, and the other
// venues supply nothing but a USDT/USD rate. Do not let any of them read as
// if the exchange itself were connected or missing.
var testnetSensors = map[string]struct{ name, impact, online string }{
	"binance-market":  {"币安现货测试网行情", "测试网没有其他盘口来源，停止报价和成交", ""},
	"binance-trade":   {"币安现货测试网交易接口", "无法读取测试网账户、预检或核查委托，库存过期后停止报价", "接口已响应，不代表已允许下单"},
	"bitstamp-market": {"Bitstamp 行情", "测试网不使用该盘口，不影响报价", ""},
	"bitstamp-trade":  {"Bitstamp 交易接口", "测试网不使用该接口，不影响对冲", ""},
	"kraken-market":   {"Kraken 行情", "测试网不使用该盘口，不影响报价", ""},
	"kraken-trade":    {"Kraken 交易接口", "测试网不使用该接口，不影响对冲", ""},
}
var states = map[string]string{"ONLINE": "已响应", "OFFLINE": "服务离线", "UNKNOWN": "未接入或未取到数据", "TIMEOUT": "检测超时", "DISCONNECTED": "连接已断开"}

// Observe is internal only. A late or duplicate callback cannot replace the
// result of a newer observation, including a disconnect.
func (r *Signals) Observe(entity, key string, x Signal) bool {
	if x.LastOnline.After(x.At) || x.Pending && (key != "sweep" || x.State != "UNKNOWN") || !id.ValidID(entity) || states[x.State] == "" || x.At.IsZero() || !x.Until.After(x.At) || x.Until.Sub(x.At) > 24*time.Hour {
		return false
	}
	for _, def := range sensors[2:] {
		if def.key != key {
			continue
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		index := entity + "/" + key
		if r.samples == nil {
			r.samples = make(map[string]sample)
		}
		old := r.samples[index]
		// At database microsecond precision a disconnect wins a tie.
		winsTie := x.At.Equal(old.At) && x.State == "DISCONNECTED" && old.State == "ONLINE"
		if !x.At.After(old.At) && !winsTie {
			return false
		}
		if x.LastOnline.After(old.last) {
			old.last = x.LastOnline
		}
		if x.State == "ONLINE" {
			old.last = x.At
		}
		r.samples[index] = sample{x, old.last}
		return true
	}
	return false
}

// ChannelCheck is the last look that a process of the wallet has taken at its
// provider. Unlike a Signal it lies in the database. Code is one word. Success is
// zero if there was none. Hidden and Lost count the applications that wait and
// that the provider does not show, or does not know any more.
type ChannelCheck struct {
	Status  string    `json:"-"`
	Code    string    `json:"-"`
	At      time.Time `json:"-"`
	Success time.Time `json:"-"`
	Hidden  int64     `json:"-"`
	Lost    int64     `json:"-"`
}

// kycStale is longer than that process ever waits between two looks, with one
// application in between.
const kycStale = 12 * time.Minute

var kycReasons = map[string]string{
	"NOT_CONFIGURED": "未配置渠道凭据，已停止送审", "CREDENTIALS": "渠道凭据被拒绝，已停止送审", "ACCESS_DENIED": "渠道账号没有权限，已停止送审",
	"CLOCK_SKEW": "本机时钟与渠道相差过大，已停止送审", "LEVEL_MISSING": "渠道账号没有所配置的核验级别，已停止送审", "LEVEL_UNSUITABLE": "核验级别与所需资料不符，已停止送审",
	"DOCUMENT_STORE_DENIED": "附件存储拒绝读取，已暂停送审，结论照常查询", "DOCUMENT_STORE_TIMEOUT": "附件存储没有应答，已暂停送审，结论照常查询",
	"DOCUMENT_STORE_FAILED": "附件存储发生故障，已暂停送审，结论照常查询", "BUSY": "渠道限制了请求频率，稍后自动继续", "TIMEOUT": "渠道没有应答，稍后自动重试", "UNANSWERED": "渠道没有给出有效应答，稍后自动重试",
}

// Kyc adds the card of the identity reviews. A process that has stopped cannot say
// so, therefore an old look counts as a timeout, whatever it had found.
func (p HealthSnapshot) Kyc(at time.Time, x ChannelCheck, detail bool) HealthSnapshot {
	stamp := func(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
	card := HealthCard{ID: "kyc-vendor", Name: "身份核验通道", Kind: "KYC", State: "UNKNOWN", Summary: "送审进程没有运行过", Impact: "初审通过的申请不能送审，客户不能完成开户", Diagnostics: []Diagnostic{}}
	code := card.State
	if !x.At.IsZero() {
		// A look during this very request is not from the future.
		if x.At.After(at) {
			x.At = at
		}
		if x.Success.After(at) {
			x.Success = at
		}
		code = map[string]string{"ONLINE": "ONLINE", "UNKNOWN": "UNKNOWN"}[x.Status]
		if code == "" {
			code = "DISCONNECTED"
		}
		card.State, card.Summary = code, states[code]
		if text := kycReasons[x.Code]; text != "" {
			card.Summary = text
		}
		if !x.Success.IsZero() {
			card.LastHealthyAt = stamp(x.Success)
		}
	}
	late := at.Sub(x.At) - kycStale
	stale := !x.At.IsZero() && late >= 0
	if stale {
		card.State, card.Summary = "TIMEOUT", "送审进程没有按时报告，可能已停止"
	}
	// Two different troubles of single applications. Neither is one of the channel.
	if x.Hidden > 0 {
		card.Summary += "。渠道不显示 " + strconv.FormatInt(x.Hidden, 10) + " 份已送审的申请，只继续查询、不会重送，请核对令牌的查看权限"
	}
	if x.Lost > 0 {
		card.Summary += "。渠道已查无 " + strconv.FormatInt(x.Lost, 10) + " 份已送审的申请，不会重送，须人工核实后终止"
	}
	if detail {
		card.Diagnostics = append(card.Diagnostics, Diagnostic{Label: "code", Value: code})
		if !x.At.IsZero() {
			card.Diagnostics = append(card.Diagnostics, Diagnostic{Label: "ageMs", Value: strconv.FormatInt(at.Sub(x.At).Milliseconds(), 10)})
		}
		if stale {
			card.Diagnostics = append(card.Diagnostics, Diagnostic{Label: "lagMs", Value: strconv.FormatInt(late.Milliseconds(), 10)})
		}
	}
	p.Items = append(p.Items, card)
	return p
}

// Snapshot is called only after a successful authenticated primary read.
// The two self checks refer to that read. A DB outage fails the entire
// request instead of returning an old, misleading green snapshot.
func (r *Signals) Snapshot(entity string, at time.Time, revision string, detail bool) HealthSnapshot {
	stamp := func(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
	page := HealthSnapshot{Entity: entity, AsOf: stamp(at), Revision: revision}
	if r != nil {
		r.mu.RLock()
		defer r.mu.RUnlock()
	}
	for n, def := range sensors {
		state, last := "UNKNOWN", ""
		var observed Signal
		if n < 2 {
			state, last = "ONLINE", page.AsOf
		} else if r != nil {
			v := r.samples[entity+"/"+def.key]
			if !v.last.IsZero() && !v.last.After(at) {
				last = stamp(v.last)
			}
			if !v.At.IsZero() && !v.At.After(at) {
				observed = v.Signal
				state = v.State
				if !at.Before(v.Until) {
					state = "TIMEOUT"
				}
			}
		}
		card := HealthCard{ID: def.key, Name: def.name, Kind: def.kind, Impact: def.impact, State: state, Summary: states[state], LastHealthyAt: last, Diagnostics: []Diagnostic{}}
		if own, ok := testnetSensors[def.key]; ok && r != nil && r.Testnet {
			card.Name, card.Impact = own.name, own.impact
			if state == "ONLINE" && own.online != "" {
				card.Summary = own.online
			}
		}
		if state == "UNKNOWN" && observed.Pending {
			card.Summary = "发现待处理事项，需人工核查"
		}
		if detail {
			// Keep the sample distinct from the computed status. A heartbeat
			// that was ONLINE but expired must not look like a fresh success.
			code := state
			if !observed.At.IsZero() {
				code = observed.State
			}
			card.Diagnostics = append(card.Diagnostics, Diagnostic{Label: "code", Value: code})
			if !observed.At.IsZero() {
				card.Diagnostics = append(card.Diagnostics, Diagnostic{Label: "ageMs", Value: strconv.FormatInt(at.Sub(observed.At).Milliseconds(), 10)})
				if !at.Before(observed.Until) {
					card.Diagnostics = append(card.Diagnostics, Diagnostic{Label: "lagMs", Value: strconv.FormatInt(at.Sub(observed.Until).Milliseconds(), 10)})
				}
			}
		}
		page.Items = append(page.Items, card)
	}
	return page
}
