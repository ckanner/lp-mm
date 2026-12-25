package operations

import (
	"strings"
	"sync"
	"testing"
	"time"

	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func TestStaffScope(t *testing.T) {
	s := Operator{Actor: "lead", Role: "operator", Revision: 1, Entity: "desk", Grants: []string{"STAFF_ADMIN", "STAFF_READ", "OPS_CONTEXT"}, AllAccounts: true, AllParties: true}
	p := id.Profile{Organization: "desk", Principal: "clerk", Role: id.Operator, Grants: []string{"RISK_READ"}}
	if !s.ManagesStaff(p) {
		t.Fatal("clerk unavailable")
	}
	for _, g := range []string{"USER_ADMIN", "STAFF_ADMIN", "APPROVAL_GRANT"} {
		x := p
		x.Grants = []string{g}
		if s.ManagesStaff(x) {
			t.Fatal(g)
		}
	}
	for _, mut := range []func(*id.Profile){func(x *id.Profile) { x.TradingLead = true }, func(x *id.Profile) { x.Organization = "other" }, func(x *id.Profile) { x.Principal = "lead" }, func(x *id.Profile) { x.Role = id.Customer }} {
		x := p
		mut(&x)
		if s.ManagesStaff(x) {
			t.Fatal(x)
		}
	}
	a, e := (Request{Command: StaffChange{OperationID: "edit"}}).Access()
	if e != nil || a.Resource != "STAFF_ADMIN" || a.Action != id.Configure || (StaffChange{OperationID: "edit"}).CommandID() != "edit" {
		t.Fatal(a, e)
	}
	s.AllAccounts = false
	if s.ManagesStaff(p) {
		t.Fatal("grant escaped scope")
	}
}

func TestServiceSignals(t *testing.T) {
	var source Signals
	at := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	online := Signal{At: at, Until: at.Add(time.Minute), State: "ONLINE"}
	if source.Observe("bad|desk", "broker", online) || source.Observe("desk", "system", online) || source.Observe("desk", "unknown", online) {
		t.Fatal("untrusted signal")
	}
	for _, bad := range []Signal{{At: at, Until: at, State: "ONLINE"}, {At: at, Until: at.Add(time.Second), State: "ERR:secret"}, {At: at, Until: at.Add(25 * time.Hour), State: "OFFLINE"}, {}} {
		if source.Observe("desk", "broker", bad) {
			t.Fatal(bad)
		}
	}
	before := (*Signals)(nil).Snapshot("desk", at, "1", false)
	if len(before.Items) != 12 || before.Items[1].State != "ONLINE" || before.Items[2].State != "UNKNOWN" || before.Items[2].Diagnostics == nil {
		t.Fatal(before)
	}
	if !source.Observe("desk", "binance-market", online) {
		t.Fatal("ignored")
	}
	down := Signal{At: at.Add(time.Second), Until: at.Add(time.Minute), State: "DISCONNECTED"}
	if !source.Observe("desk", "binance-market", down) || source.Observe("desk", "binance-market", online) || source.Observe("desk", "binance-market", down) {
		t.Fatal("stale")
	}
	read := func(entity string, at time.Time, detail bool) HealthCard {
		return source.Snapshot(entity, at, "2", detail).Items[2]
	}
	if x := read("desk", down.At, true); x.State != "DISCONNECTED" || x.LastHealthyAt != before.AsOf || len(x.Diagnostics) != 2 || x.Diagnostics[0].Value != x.State || x.Diagnostics[1] != (Diagnostic{Label: "ageMs", Value: "0"}) {
		t.Fatal(x)
	}
	if read("desk", at.Add(-time.Second), false).LastHealthyAt != "" || read("other", down.At, true).State != "UNKNOWN" || read("desk", down.Until, false).State != "TIMEOUT" {
		t.Fatal("clock or scope escaped")
	}
	expired := read("desk", down.Until.Add(2300*time.Millisecond), true)
	if expired.State != "TIMEOUT" || len(expired.Diagnostics) != 3 || expired.Diagnostics[0].Value != "DISCONNECTED" ||
		expired.Diagnostics[1] != (Diagnostic{Label: "ageMs", Value: "61300"}) || expired.Diagnostics[2] != (Diagnostic{Label: "lagMs", Value: "2300"}) {
		t.Fatal(expired)
	}
	if early := read("desk", at.Add(-time.Minute), true); len(early.Diagnostics) != 1 || early.Diagnostics[0].Value != "UNKNOWN" {
		t.Fatal(early)
	}
	if v := read("desk", down.Until.Add(time.Hour), false); len(v.Diagnostics) != 0 {
		t.Fatal(v)
	}
	var wg sync.WaitGroup
	for i := 2; i <= 24; i++ {
		wg.Go(func() {
			sample := online
			sample.At = at.Add(time.Duration(i) * time.Second)
			source.Observe("desk", "binance-market", sample)
			read("desk", sample.At, false)
		})
	}
	wg.Wait()
	if got := read("desk", at.Add(25*time.Second), false); got.State != "ONLINE" || got.LastHealthyAt != "2026-12-12T00:00:24.000Z" || len(got.Diagnostics) != 0 {
		t.Fatal(got)
	}
}

func TestPendingSweepSummary(t *testing.T) {
	at := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	var source Signals
	x := Signal{At: at, Until: at.Add(time.Minute), State: "UNKNOWN", Pending: true}
	wrong := x
	wrong.State = "ONLINE"
	if source.Observe("desk", "broker", x) || source.Observe("desk", "sweep", wrong) || !source.Observe("desk", "sweep", x) {
		t.Fatal("invalid pending signal handling")
	}
	read := func(when time.Time) HealthCard {
		for _, item := range source.Snapshot("desk", when, "1", false).Items {
			if item.ID == "sweep" {
				return item
			}
		}
		t.Fatal("no sweep sensor")
		return HealthCard{}
	}
	if v := read(at); v.State != "UNKNOWN" || v.Summary != "发现待处理事项，需人工核查" || len(v.Diagnostics) != 0 || v.LastHealthyAt != "" {
		t.Fatal(v)
	}
	if v := read(x.Until); v.State != "TIMEOUT" || v.Summary != "检测超时" {
		t.Fatal(v)
	}
	x.At, x.Until, x.Pending = x.Until, x.Until.Add(time.Minute), false
	if !source.Observe("desk", "sweep", x) || read(x.At).Summary != "未接入或未取到数据" {
		t.Fatal("unknown status incorrectly claims backlog")
	}
}

// Neither the exchange nor a venue the testnet does not use may appear as
// connected, missing or needed. The names stay unique and complete.
func TestTestnetSensors(t *testing.T) {
	at := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	online := Signal{At: at, Until: at.Add(time.Minute), State: "ONLINE"}
	cards := func(testnet bool, state string) map[string]HealthCard {
		s := Signals{Testnet: testnet}
		online.State = state
		for _, key := range []string{"binance-market", "binance-trade"} {
			if !s.Observe("desk", key, online) {
				t.Fatal(key)
			}
		}
		out := map[string]HealthCard{}
		for _, c := range s.Snapshot("desk", at, "1", false).Items {
			out[c.ID] = c
		}
		return out
	}
	own, plain := cards(true, "ONLINE"), cards(false, "ONLINE")
	if len(own) != 12 || own["binance-market"].Name != "币安现货测试网行情" || own["binance-trade"].Name != "币安现货测试网交易接口" ||
		own["binance-market"].Summary != "已响应" || own["binance-trade"].Summary != "接口已响应，不代表已允许下单" {
		t.Fatal(own)
	}
	for id, c := range own {
		p := plain[id]
		_, replaced := testnetSensors[id]
		if c.State != p.State || c.Kind != p.Kind || replaced != (c.Impact != p.Impact) || replaced && (c.Name == "" || c.Impact == "" || !strings.Contains(c.Impact, "测试网")) {
			t.Fatal(id, c, p)
		}
	}
	for _, id := range []string{"bitstamp-market", "bitstamp-trade", "kraken-market", "kraken-trade"} {
		if own[id].State != "UNKNOWN" || !strings.HasPrefix(own[id].Impact, "测试网不使用") {
			t.Fatal(own[id])
		}
	}
	if plain["binance-market"].Name != "币安行情" || plain["binance-trade"].Summary != "已响应" || cards(true, "DISCONNECTED")["binance-trade"].Summary != "连接已断开" {
		t.Fatal(plain)
	}
}

func TestSignalRestore(t *testing.T) {
	var health Signals
	at := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	signal := Signal{At: at, Until: at.Add(4 * time.Second), State: "DISCONNECTED", LastOnline: at.Add(-time.Second)}
	observe := func() bool { return health.Observe("desk", "kraken-market", signal) }
	read := func() HealthCard { return health.Snapshot("desk", signal.At, "1", true).Items[6] }
	if !observe() || read().LastHealthyAt != "2026-12-11T23:59:59.000Z" || read().State != "DISCONNECTED" {
		t.Fatal(read())
	}
	signal.At = at.Add(time.Second)
	signal.LastOnline = signal.At.Add(time.Microsecond)
	if observe() {
		t.Fatal("accepted future last response")
	}
	signal.State = "ONLINE"
	signal.LastOnline = time.Time{}
	if !observe() {
		t.Fatal("ignored recovery")
	}
	signal.State = "DISCONNECTED"
	if !observe() || read().LastHealthyAt != "2026-12-12T00:00:01.000Z" || read().State != "DISCONNECTED" {
		t.Fatal(read())
	}
	signal.State = "ONLINE"
	if observe() {
		t.Fatal("same timestamp revived disconnected market")
	}
}
