package operations

import (
	"slices"
	"testing"
	"time"
)

// The desk sees why nothing leaves for the provider, and also that the process
// which would know has stopped.
func TestKycHealth(t *testing.T) {
	at := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	read := func(x ChannelCheck, detail bool) HealthCard {
		page := (*Signals)(nil).Snapshot("desk", at, "1", detail).Kyc(at, x, detail)
		if len(page.Items) != 13 {
			t.Fatal(page.Items)
		}
		return page.Items[12]
	}
	const now, before = "2026-12-12T12:00:00.000Z", "2026-12-12T11:59:00.000Z"
	minute := at.Add(-time.Minute)
	said := func(code string, rest ...Diagnostic) []Diagnostic {
		return append([]Diagnostic{{"code", code}}, rest...)
	}
	age := Diagnostic{"ageMs", "60000"}
	for name, c := range map[string]struct {
		in             ChannelCheck
		state, summary string
		last           string
		said           []Diagnostic
	}{
		"never ran":      {ChannelCheck{}, "UNKNOWN", "送审进程没有运行过", "", said("UNKNOWN")},
		"no credentials": {ChannelCheck{"UNKNOWN", "NOT_CONFIGURED", minute, time.Time{}, 0, 0}, "UNKNOWN", "未配置渠道凭据，已停止送审", "", said("UNKNOWN", age)},
		"online":         {ChannelCheck{"ONLINE", "", minute, minute, 0, 0}, "ONLINE", "已响应", before, said("ONLINE", age)},
		"at this moment": {ChannelCheck{"ONLINE", "", at.Add(time.Second), at.Add(time.Second), 0, 0}, "ONLINE", "已响应", now, said("ONLINE", Diagnostic{"ageMs", "0"})},
		"busy":           {ChannelCheck{"DEGRADED", "BUSY", minute, minute, 0, 0}, "DISCONNECTED", "渠道限制了请求频率，稍后自动继续", before, said("DISCONNECTED", age)},
		"not shown":      {ChannelCheck{"ONLINE", "", minute, minute, 2, 0}, "ONLINE", "已响应。渠道不显示 2 份已送审的申请，只继续查询、不会重送，请核对令牌的查看权限", before, said("ONLINE", age)},
		"lost":           {ChannelCheck{"ONLINE", "", minute, minute, 0, 3}, "ONLINE", "已响应。渠道已查无 3 份已送审的申请，不会重送，须人工核实后终止", before, said("ONLINE", age)},
		"both, and busy": {ChannelCheck{"DEGRADED", "BUSY", minute, minute, 1, 1}, "DISCONNECTED", "渠道限制了请求频率，稍后自动继续。渠道不显示 1 份已送审的申请，只继续查询、不会重送，请核对令牌的查看权限。渠道已查无 1 份已送审的申请，不会重送，须人工核实后终止", before, said("DISCONNECTED", age)},
		"store denies":   {ChannelCheck{"DEGRADED", "DOCUMENT_STORE_DENIED", minute, time.Time{}, 0, 0}, "DISCONNECTED", "附件存储拒绝读取，已暂停送审，结论照常查询", "", said("DISCONNECTED", age)},
		"store is slow":  {ChannelCheck{"DEGRADED", "DOCUMENT_STORE_TIMEOUT", minute, time.Time{}, 0, 0}, "DISCONNECTED", "附件存储没有应答，已暂停送审，结论照常查询", "", said("DISCONNECTED", age)},
		"store fails":    {ChannelCheck{"DEGRADED", "DOCUMENT_STORE_FAILED", minute, time.Time{}, 0, 0}, "DISCONNECTED", "附件存储发生故障，已暂停送审，结论照常查询", "", said("DISCONNECTED", age)},
		"refused":        {ChannelCheck{"DISCONNECTED", "CREDENTIALS", minute, time.Time{}, 0, 0}, "DISCONNECTED", "渠道凭据被拒绝，已停止送审", "", said("DISCONNECTED", age)},
		"something else": {ChannelCheck{"DISCONNECTED", "HTTP_500", minute, time.Time{}, 0, 0}, "DISCONNECTED", "连接已断开", "", said("DISCONNECTED", age)},
		"nearly late":    {ChannelCheck{"ONLINE", "", at.Add(1 - kycStale), minute, 0, 0}, "ONLINE", "已响应", before, said("ONLINE", Diagnostic{"ageMs", "719999"})},
		"late":           {ChannelCheck{"UNKNOWN", "NOT_CONFIGURED", at.Add(-kycStale - time.Second), time.Time{}, 0, 0}, "TIMEOUT", "送审进程没有按时报告，可能已停止", "", said("UNKNOWN", Diagnostic{"ageMs", "721000"}, Diagnostic{"lagMs", "1000"})},
	} {
		got := read(c.in, true)
		if got.ID != "kyc-vendor" || got.Kind != "KYC" || got.Impact == "" || got.State != c.state || got.Summary != c.summary || got.LastHealthyAt != c.last || !slices.Equal(got.Diagnostics, c.said) {
			t.Error(name, got)
		}
		if plain := read(c.in, false); plain.Diagnostics == nil || len(plain.Diagnostics) != 0 || plain.State != c.state {
			t.Error("details without the right to them", name, plain)
		}
	}
}
