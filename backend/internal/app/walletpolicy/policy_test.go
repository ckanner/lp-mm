package walletpolicy

import (
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

func read(t *testing.T, raw string) Columns {
	t.Helper()
	var c Columns
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatal(raw, err)
	}
	return c
}

const (
	limitsText  = `{"client_day_limit":"5000","global_day_limit":"50000","global_hour_limit":"10000","review_single_limit":null,"single_limit":"1000.5","target_cooldown_hours":"24"}`
	feesText    = `{"fee_rate":"0.0015","fixed_fee":"1.5","max_amount":"100000","min_amount":"10"}`
	controlText = `{"halted":"false"}`
	reconText   = `{"booked_ahead_seconds":null,"confirming_lag_seconds":"600","cost_listed_seconds":null,"health_seconds":"300","kyt_pending_seconds":"3600","payout_listed_seconds":null,"platform_unclaimed_seconds":null,"return_listed_seconds":null,"statement_seconds":"43200","window_seconds":"7200","zone":"Asia/Hong_Kong"}`
)

func TestPolicyContent(t *testing.T) {
	for name, c := range map[string]struct {
		kind, key, base string
		change          Columns // Nil removes the column.
		drop            string
		want            string // Empty refuses it.
	}{
		"limits":              {kind: Limits, key: "USDT", base: limitsText, want: limitsText},
		"trailing zeros":      {kind: Limits, key: "USD", base: limitsText, change: Columns{"single_limit": text("1000.50")}, want: limitsText},
		"one person":          {kind: Limits, key: "USD", base: limitsText, change: Columns{"review_single_limit": text("0.00")}, want: strings.Replace(limitsText, "null", `"0"`, 1)},
		"all to a person":     {kind: Limits, key: "USD", base: `{"client_day_limit":"0","global_day_limit":"0","global_hour_limit":"0","review_single_limit":null,"single_limit":"0","target_cooldown_hours":"720"}`, want: `{"client_day_limit":"0","global_day_limit":"0","global_hour_limit":"0","review_single_limit":null,"single_limit":"0","target_cooldown_hours":"720"}`},
		"no fifth limit":      {kind: Limits, key: "USD", base: limitsText, drop: "review_single_limit"},
		"no cooldown":         {kind: Limits, key: "USD", base: limitsText, drop: "target_cooldown_hours"},
		"null limit":          {kind: Limits, key: "USD", base: limitsText, change: Columns{"single_limit": nil}},
		"an unknown one":      {kind: Limits, key: "USD", base: limitsText, change: Columns{"weekly": text("1")}},
		"half a cent":         {kind: Limits, key: "USD", base: limitsText, change: Columns{"single_limit": text("1.005")}},
		"half a coin":         {kind: Limits, key: "USDT", base: limitsText, change: Columns{"single_limit": text("1.005")}, want: strings.Replace(limitsText, "1000.5", "1.005", 1)},
		"negative":            {kind: Limits, key: "USD", base: limitsText, change: Columns{"single_limit": text("-1")}},
		"no number":           {kind: Limits, key: "USD", base: limitsText, change: Columns{"review_single_limit": text("much")}},
		"empty":               {kind: Limits, key: "USD", base: limitsText, change: Columns{"review_single_limit": text("")}},
		"single over day":     {kind: Limits, key: "USD", base: limitsText, change: Columns{"single_limit": text("5000.01")}},
		"day over all":        {kind: Limits, key: "USD", base: limitsText, change: Columns{"client_day_limit": text("50000.01")}},
		"single over hour":    {kind: Limits, key: "USD", base: limitsText, change: Columns{"global_hour_limit": text("1000.49")}},
		"hour over all":       {kind: Limits, key: "USD", base: limitsText, change: Columns{"global_hour_limit": text("50000.01")}},
		"all the same":        {kind: Limits, key: "USD", base: limitsText, change: Columns{"client_day_limit": text("1000.5"), "global_hour_limit": text("1000.5"), "global_day_limit": text("1000.5")}, want: `{"client_day_limit":"1000.5","global_day_limit":"1000.5","global_hour_limit":"1000.5","review_single_limit":null,"single_limit":"1000.5","target_cooldown_hours":"24"}`},
		"longer than a month": {kind: Limits, key: "USD", base: limitsText, change: Columns{"target_cooldown_hours": text("721")}},
		"half an hour":        {kind: Limits, key: "USD", base: limitsText, change: Columns{"target_cooldown_hours": text("0.5")}},
		"forever":             {kind: Limits, key: "USD", base: limitsText, change: Columns{"target_cooldown_hours": text(strings.Repeat("9", 30))}},

		"fees":               {kind: Fees, key: "USD_SWIFT/OUR", base: feesText, want: feesText},
		"fees of a chain":    {kind: Fees, key: "TRC20", base: feesText, change: Columns{"fixed_fee": text("1.000001")}, want: strings.Replace(feesText, `"1.5"`, `"1.000001"`, 1)},
		"below a cent":       {kind: Fees, key: "USD_ABA", base: feesText, change: Columns{"fixed_fee": text("1.000001")}},
		"half a cent abroad": {kind: Fees, key: "USD_SWIFT/SHA", base: feesText, change: Columns{"fixed_fee": text("1.005")}},
		"at our charge":      {kind: Fees, key: "USD_SWIFT/OUR", base: feesText, change: Columns{"max_amount": text("100000.001")}},
		"free":               {kind: Fees, key: "USD_ABA", base: `{"fee_rate":"0","fixed_fee":"0","max_amount":"0.01","min_amount":"0.01"}`, want: `{"fee_rate":"0","fixed_fee":"0","max_amount":"0.01","min_amount":"0.01"}`},
		"everything":         {kind: Fees, key: "USD_ABA", base: feesText, change: Columns{"fee_rate": text("1")}},
		"nine places":        {kind: Fees, key: "USD_ABA", base: feesText, change: Columns{"fee_rate": text("0.000000001")}},
		"nothing left":       {kind: Fees, key: "USD_ABA", base: feesText, change: Columns{"min_amount": text("1.5"), "fee_rate": text("0")}},
		"a cent left":        {kind: Fees, key: "USD_ABA", base: feesText, change: Columns{"min_amount": text("1.51"), "fee_rate": text("0")}, want: `{"fee_rate":"0","fixed_fee":"1.5","max_amount":"100000","min_amount":"1.51"}`},
		"eaten by rounding":  {kind: Fees, key: "USD_ABA", base: feesText, change: Columns{"min_amount": text("1.51"), "fee_rate": text("0.00000001")}},
		"no range":           {kind: Fees, key: "USD_ABA", base: feesText, change: Columns{"max_amount": text("9.99")}},
		"no fee":             {kind: Fees, key: "USD_ABA", base: feesText, change: Columns{"fixed_fee": nil}},
		"too long":           {kind: Fees, key: "ERC20", base: feesText, change: Columns{"min_amount": text(strings.Repeat("9", 40)), "max_amount": text(strings.Repeat("9", 40))}},

		"open":                 {kind: Control, key: "PAYOUT", base: controlText, want: controlText},
		"halt":                 {kind: Control, key: "WITHDRAWAL", base: `{"halted":"true"}`, want: `{"halted":"true"}`},
		"neither":              {kind: Control, key: "PAYOUT", base: `{"halted":"yes"}`},
		"unknown switch":       {kind: Control, key: "PAYOUT", base: `{"halted":null}`},
		"no switch":            {kind: Control, key: "PAYOUT", base: `{}`},
		"recon":                {kind: Recon, key: "WALLET", base: reconText, want: reconText},
		"nothing decided":      {kind: Recon, key: "WALLET", base: `{"zone":"UTC","booked_ahead_seconds":null,"confirming_lag_seconds":null,"cost_listed_seconds":null,"health_seconds":null,"kyt_pending_seconds":null,"payout_listed_seconds":null,"platform_unclaimed_seconds":null,"return_listed_seconds":null,"statement_seconds":null,"window_seconds":null}`, want: `{"booked_ahead_seconds":null,"confirming_lag_seconds":null,"cost_listed_seconds":null,"health_seconds":null,"kyt_pending_seconds":null,"payout_listed_seconds":null,"platform_unclaimed_seconds":null,"return_listed_seconds":null,"statement_seconds":null,"window_seconds":null,"zone":"UTC"}`},
		"the longest window":   {kind: Recon, key: "WALLET", base: reconText, change: Columns{"window_seconds": text("82800")}, want: strings.Replace(reconText, `"7200"`, `"82800"`, 1)},
		"two days open":        {kind: Recon, key: "WALLET", base: reconText, change: Columns{"window_seconds": text("82801")}},
		"no time at all":       {kind: Recon, key: "WALLET", base: reconText, change: Columns{"kyt_pending_seconds": text("0")}},
		"half a second":        {kind: Recon, key: "WALLET", base: reconText, change: Columns{"statement_seconds": text("0.5")}},
		"the longest wait":     {kind: Recon, key: "WALLET", base: reconText, change: Columns{"statement_seconds": text("2147483647")}, want: strings.Replace(reconText, `"43200"`, `"2147483647"`, 1)},
		"longer than there is": {kind: Recon, key: "WALLET", base: reconText, change: Columns{"statement_seconds": text("2147483648")}},
		"seconds without end":  {kind: Recon, key: "WALLET", base: reconText, change: Columns{"statement_seconds": text(strings.Repeat("9", 30))}},
		"a wait forgotten":     {kind: Recon, key: "WALLET", base: reconText, drop: "return_listed_seconds"},
		"no zone":              {kind: Recon, key: "WALLET", base: reconText, drop: "zone"},
		"a zone of nowhere":    {kind: Recon, key: "WALLET", base: reconText, change: Columns{"zone": text("Mars/Base")}},
		"a zone by its offset": {kind: Recon, key: "WALLET", base: reconText, change: Columns{"zone": text("Local")}},
		"a zone west":          {kind: Recon, key: "WALLET", base: reconText, change: Columns{"zone": text("Etc/GMT+12")}, want: strings.Replace(reconText, "Asia/Hong_Kong", "Etc/GMT+12", 1)},
		"two switches":         {kind: Control, key: "PAYOUT", base: `{"halted":"true","paused":"true"}`},
	} {
		k, ok := Find(c.kind, c.key)
		in := read(t, c.base)
		maps.Copy(in, c.change)
		delete(in, c.drop)
		got, err := k.Check(c.key, in)
		if !ok || (c.want == "") != errors.Is(err, ErrContent) || c.want != "" && (err != nil || got.Text() != c.want) {
			t.Errorf("%s: %v %s %v", name, ok, got.Text(), err)
		}
	}
	for _, c := range [][2]string{{"", ""}, {Limits, "EUR"}, {Fees, "USD_SWIFT"}, {Control, "USD"}, {Recon, "USD"}, {"CONVERT_TERMS", "USD"}} {
		if _, ok := Find(c[0], c[1]); ok {
			t.Error("found", c)
		}
	}
}

func TestPolicyStopped(t *testing.T) {
	for _, c := range []struct{ kind, key, now, want string }{
		{Limits, "USD", limitsText, `{"client_day_limit":"0","global_day_limit":"0","global_hour_limit":"0","review_single_limit":null,"single_limit":"0","target_cooldown_hours":"24"}`},
		{Control, "PAYOUT", controlText, `{"halted":"true"}`},
	} {
		k, _ := Find(c.kind, c.key)
		now := read(t, c.now)
		got := k.Stopped(now)
		if got.Text() != c.want || now.Text() != c.now || got.Equal(now) || !k.Stopped(got).Equal(got) {
			t.Error(c.kind, got.Text(), now.Text())
		}
		// What one person stops, two people could have proposed.
		if same, err := k.Check(c.key, got); err != nil || !same.Equal(got) {
			t.Error(c.kind, err)
		}
	}
	for _, c := range [][2]string{{Fees, "SOL"}, {Recon, "WALLET"}} {
		if k, _ := Find(c[0], c[1]); k.Stop != nil {
			t.Error(c, "has no stop")
		}
	}
	null, zero := Columns{"a": nil}, Columns{"a": text("0")}
	if null.Equal(zero) || zero.Equal(null) || !null.Equal(Columns{"a": nil}) || !zero.Equal(Columns{"a": text("0")}) || zero.Equal(Columns{"b": text("0")}) || zero.Equal(Columns{"a": text("1")}) {
		t.Error("no value is not zero")
	}
}

func TestPolicyFee(t *testing.T) {
	n := func(raw string) amount.Decimal {
		d, err := amount.ParseSigned(raw, 18)
		if err != nil {
			t.Fatal(raw, err)
		}
		return d
	}
	for _, c := range [][5]string{{"USD", "100", "1.5", "0.0015", "1.65"}, {"USD", "100.01", "1.5", "0.0015", "1.66"}, {"USDT", "0.000001", "0", "0.00000001", "0.000001"}, {"USD", "5", "0", "0", "0"}} {
		if got, err := Fee(c[0], n(c[1]), n(c[2]), n(c[3])); err != nil || got.String() != c[4] {
			t.Error(c, got, err)
		}
	}
}
