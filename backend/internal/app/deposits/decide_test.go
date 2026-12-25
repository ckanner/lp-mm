package deposits

import (
	"slices"
	"testing"

	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Every reason counts, nothing that is missing counts as passed, and the same facts
// give no step a second time.
func TestJudge(t *testing.T) {
	ada, eve := ports.NewSecret("Ada Example"), ports.NewSecret("Eve")
	usd := Deposit{Status: KYTPending, Asset: "USD", Account: "w1", Active: true, Payer: ports.NewSecret("ADA  example"), Holder: ada}
	usdt := Deposit{Status: KYTPending, Asset: "USDT", Account: "w1", Active: true, Payer: eve}
	with := func(d Deposit, change func(*Deposit)) Deposit { change(&d); return d }
	seen := &Confirmed{4, 3, 1}
	for name, c := range map[string]struct {
		d       Deposit
		pending bool // The stored fact is not final.
		early   bool // This report is not.
		risk    ports.Risk
		seen    *Confirmed
		want    []string
		settled bool
	}{
		"wire":                {d: usd, risk: ports.RiskClear, want: []string{"AVAILABLE PASSED MATCHED booked"}, settled: true},
		"coin":                {d: usdt, risk: ports.RiskClear, want: []string{"AVAILABLE PASSED booked"}, settled: true},
		"not screened":        {d: usd},
		"no payer":            {d: with(usd, func(d *Deposit) { d.Payer = ports.Secret{} }), risk: ports.RiskClear},
		"no holder":           {d: with(usd, func(d *Deposit) { d.Holder = ports.Secret{} }), risk: ports.RiskClear},
		"somebody else":       {d: with(usd, func(d *Deposit) { d.Payer = eve }), want: []string{"COMPLIANCE_HOLD MISMATCHED MISMATCHED MISMATCHED booked"}},
		"high risk":           {d: usdt, risk: ports.RiskHigh, want: []string{"COMPLIANCE_HOLD HIGH_RISK HIGH_RISK HIGH_RISK booked"}, settled: true},
		"settled on the risk": {d: with(usdt, func(d *Deposit) { d.RiskConfirmed = true }), risk: ports.RiskClear, want: []string{"COMPLIANCE_HOLD HIGH_RISK HIGH_RISK HIGH_RISK booked"}, settled: true},
		"risky by another":    {d: with(usdt, func(d *Deposit) { d.RiskReported = true }), risk: ports.RiskClear, want: []string{"COMPLIANCE_HOLD HIGH_RISK HIGH_RISK HIGH_RISK booked"}, settled: true},
		"risky, not screened": {d: with(usdt, func(d *Deposit) { d.RiskReported = true }), want: []string{"COMPLIANCE_HOLD HIGH_RISK HIGH_RISK HIGH_RISK booked"}},
		"final no more":       {d: usdt, risk: ports.RiskClear, early: true},
		"nobody":              {d: with(usdt, func(d *Deposit) { d.Account, d.Active = "", false }), risk: ports.RiskClear, want: []string{"COMPLIANCE_HOLD UNMATCHED PASSED UNMATCHED booked"}, settled: true},
		"not active":          {d: with(usdt, func(d *Deposit) { d.Active = false }), want: []string{"COMPLIANCE_HOLD ACCOUNT_NOT_ACTIVE ACCOUNT_NOT_ACTIVE booked"}},
		"clear, then high":    {d: with(usdt, func(d *Deposit) { d.RisksDiffer = true }), risk: ports.RiskClear, want: []string{"COMPLIANCE_HOLD KYT_CONFLICT KYT_CONFLICT booked"}, settled: true},
		"high, then clear":    {d: with(usdt, func(d *Deposit) { d.RisksDiffer = true }), risk: ports.RiskHigh, want: []string{"COMPLIANCE_HOLD KYT_CONFLICT KYT_CONFLICT booked"}, settled: true},
		"adopted, not final":  {d: usdt, pending: true, risk: ports.RiskHigh},
		"other money":         {d: with(usdt, func(d *Deposit) { d.ReportsDiffer = true }), risk: ports.RiskClear, want: []string{"COMPLIANCE_HOLD TRANSFER_CONFLICT PASSED TRANSFER_CONFLICT booked"}, settled: true},
		"everything": {d: with(usd, func(d *Deposit) {
			d.Active, d.Payer, d.RiskConfirmed, d.RisksDiffer, d.ReportsDiffer = false, eve, true, true, true
		}), risk: ports.RiskClear, settled: true,
			want: []string{"COMPLIANCE_HOLD ACCOUNT_NOT_ACTIVE HIGH_RISK MISMATCHED ACCOUNT_NOT_ACTIVE+MISMATCHED+HIGH_RISK+KYT_CONFLICT+TRANSFER_CONFLICT booked"}},

		"observed":                           {d: with(usdt, func(d *Deposit) { d.Status = Observed }), pending: true, risk: ports.RiskClear, want: []string{"CONFIRMING"}},
		"observed as final":                  {d: with(usdt, func(d *Deposit) { d.Status = Observed }), risk: ports.RiskClear, seen: seen, want: []string{"KYT_PENDING 4/3/v1", "AVAILABLE PASSED booked"}, settled: true},
		"confirming":                         {d: with(usdt, func(d *Deposit) { d.Status = Confirming }), pending: true, risk: ports.RiskHigh},
		"final by a report that contradicts": {d: with(usdt, func(d *Deposit) { d.Status = Confirming }), pending: true, seen: seen},
		"final without a count":              {d: with(usdt, func(d *Deposit) { d.Status = Confirming })},
		"confirmed":                          {d: with(usdt, func(d *Deposit) { d.Status = Confirming }), seen: seen, want: []string{"KYT_PENDING 4/3/v1"}},
		"receiver found":                     {d: with(usdt, func(d *Deposit) { d.Status, d.Found = Confirming, true }), pending: true, want: []string{"CONFIRMING RECEIVER_FOUND w1"}},
		"found and final": {d: with(usdt, func(d *Deposit) { d.Status, d.Found = Confirming, true }), risk: ports.RiskClear, seen: seen, settled: true,
			want: []string{"CONFIRMING RECEIVER_FOUND w1", "KYT_PENDING 4/3/v1", "AVAILABLE PASSED booked"}},

		"on hold":            {d: with(usdt, func(d *Deposit) { d.Status, d.Reasons = Hold, []string{notActive} })},
		"active since":       {d: with(usdt, func(d *Deposit) { d.Status, d.Reasons, d.Risk = Hold, []string{notActive}, Passed }), risk: ports.RiskClear, settled: true},
		"screened later":     {d: with(usdt, func(d *Deposit) { d.Status, d.Reasons = Hold, []string{unmatched} }), risk: ports.RiskHigh, settled: true, want: []string{"COMPLIANCE_HOLD FINDINGS_ADDED HIGH_RISK", "COMPLIANCE_HOLD FINDINGS_ADDED UNMATCHED+HIGH_RISK"}},
		"named later":        {d: with(usd, func(d *Deposit) { d.Status, d.Reasons, d.Risk = Hold, []string{HighRisk}, HighRisk }), risk: ports.RiskHigh, settled: true, want: []string{"COMPLIANCE_HOLD FINDINGS_ADDED MATCHED"}},
		"known already":      {d: with(usd, func(d *Deposit) { d.Status, d.Reasons, d.Risk, d.Name = Hold, []string{HighRisk}, HighRisk, Matched }), risk: ports.RiskHigh, settled: true},
		"contradicted later": {d: with(usdt, func(d *Deposit) { d.Status, d.Reasons, d.Risk, d.RisksDiffer = Hold, []string{unmatched}, Passed, true }), risk: ports.RiskClear, settled: true, want: []string{"COMPLIANCE_HOLD FINDINGS_ADDED UNMATCHED+KYT_CONFLICT"}},
		"on its way back":    {d: with(usdt, func(d *Deposit) { d.Status = Returning }), risk: ports.RiskHigh, settled: true},
		"back, not screened": {d: with(usdt, func(d *Deposit) { d.Status = Returning })},
		"credited":           {d: with(usdt, func(d *Deposit) { d.Status, d.Risk = Available, Passed }), risk: ports.RiskHigh, settled: true},
		"reversed":           {d: with(usdt, func(d *Deposit) { d.Status = Reversed }), risk: ports.RiskClear, seen: seen, settled: true},
	} {
		if c.d.Status == KYTPending && !c.early {
			c.seen = seen
		}
		steps := judge(c.d, !c.pending, c.risk, c.seen)
		var got []string
		for _, s := range steps {
			got = append(got, shown(s))
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s\n got %q\nwant %q", name, got, c.want)
		}
		if settled := c.d.settled(steps, c.risk != ports.Unscreened); settled != c.settled {
			t.Error(name, "settled", settled)
		}
	}
}
