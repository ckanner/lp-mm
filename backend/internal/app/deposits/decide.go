package deposits

import (
	"slices"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
	"github.com/ckanner/lp-mm/backend/internal/ports"
)

// Status is how far a deposit has come.
type Status string

const (
	Observed   Status = "OBSERVED"
	Confirming Status = "CONFIRMING"
	KYTPending Status = "KYT_PENDING"
	Hold       Status = "COMPLIANCE_HOLD"
	Returning  Status = "RETURNING"
	Available  Status = "AVAILABLE"
	Reversed   Status = "REVERSED"
)

// What the checks have found, and why money is on hold.
const (
	Passed     = "PASSED"
	Matched    = "MATCHED"
	Mismatched = "MISMATCHED"
	HighRisk   = "HIGH_RISK"

	unmatched   = "UNMATCHED"
	notActive   = "ACCOUNT_NOT_ACTIVE"
	riskOpen    = "KYT_CONFLICT"
	reportsOpen = "TRANSFER_CONFLICT"

	receiverFound = "RECEIVER_FOUND"
	findingsAdded = "FINDINGS_ADDED"
)

// Deposit is one on the books, with everything else that decides about it. All of
// it is read under the locks of the deposit and of the account.
type Deposit struct {
	ports.Redacted
	ID             string // Empty if there is none.
	Status         Status
	Asset, Network string
	Amount         amount.Decimal
	Provider       string // Who holds the money, and in which account.
	Pool           string
	// Risk, Name and Reasons are written down already, and are never taken back.
	Risk, Name string
	Reasons    []string

	// Account is the customer who receives money there. Found means that he was
	// not known when the deposit was written down.
	Account string
	Found   bool
	Active  bool // He may use his account, and the virtual account is not closed.
	// Payer is who sent a wire, and Holder the verified name of the customer.
	Payer, Holder ports.Secret
	// Reports about the money, or about its risk, contradict each other.
	ReportsDiffer, RisksDiffer bool
	RiskConfirmed              bool // Two people have settled that on the high risk.
	RiskReported               bool // Some report about this money has called it risky.
}

// Confirmed says why the money counts as final. A wire has no policy.
type Confirmed struct {
	Confirmations, Required uint32
	Policy                  int64
}

// Step is one change of a deposit, with one event. Booked means that the money goes
// into the books with it, together with everything that has been found. Any other step
// brings one thing at most.
type Step struct {
	To         Status
	Reason     string
	Receiver   string
	Confirmed  *Confirmed
	Risk, Name string
	Reasons    []string // All of them.
	Amount     amount.Decimal
	Booked     bool
}

// findings is what can be said today. What is missing stays empty and never counts as
// passed. Every reason is named.
type findings struct {
	risk, name string
	receiver   []string // They count at the moment of the booking.
	reasons    []string // They may also come later.
}

func (d Deposit) findings(risk ports.Risk) (out findings) {
	switch {
	case d.Account == "":
		out.receiver = append(out.receiver, unmatched)
	case !d.Active:
		out.receiver = append(out.receiver, notActive)
	}
	if payer := ports.PlainName(d.Payer.Reveal()); d.Asset == "USD" && payer != "" && d.Holder != (ports.Secret{}) {
		if out.name = Matched; payer != ports.PlainName(d.Holder.Reveal()) {
			out.name = Mismatched
			out.reasons = append(out.reasons, Mismatched)
		}
	}
	switch {
	case d.RiskConfirmed || !d.RisksDiffer && (d.RiskReported || risk == ports.RiskHigh):
		out.risk = HighRisk
		out.reasons = append(out.reasons, HighRisk)
	case risk == ports.RiskClear && !d.RisksDiffer:
		out.risk = Passed
	}
	if d.RisksDiffer {
		out.reasons = append(out.reasons, riskOpen)
	}
	if d.ReportsDiffer {
		out.reasons = append(out.reasons, reportsOpen)
	}
	return out
}

// judge says what happens to a deposit now. The same facts give no step a second time.
// Money is booked only if it is final by the stored fact and by the report at hand, whose
// count is in seen: a chain can take back what was final before.
func judge(d Deposit, final bool, risk ports.Risk, seen *Confirmed) (steps []Step) {
	at := d.Status
	if d.Found {
		steps = append(steps, Step{To: at, Reason: receiverFound, Receiver: d.Account})
	}
	if at == Observed || at == Confirming {
		if !final || seen == nil {
			if at == Observed {
				steps = append(steps, Step{To: Confirming})
			}
			return steps
		}
		steps, at = append(steps, Step{To: KYTPending, Confirmed: seen}), KYTPending
	}
	now := d.findings(risk)
	switch at {
	case KYTPending:
		if !final || seen == nil {
			return steps
		}
		if reasons := append(now.receiver, now.reasons...); len(reasons) > 0 {
			return append(steps, Step{To: Hold, Reason: reasons[0], Risk: now.risk, Name: now.name, Reasons: reasons, Booked: true})
		}
		if now.risk == Passed && (d.Asset != "USD" || now.name == Matched) {
			return append(steps, Step{To: Available, Risk: now.risk, Name: now.name, Booked: true})
		}
	case Hold:
		// It stays on hold whatever comes, and whoever releases it has to know.
		if d.Risk == "" && now.risk != "" {
			steps = append(steps, Step{To: Hold, Reason: findingsAdded, Risk: now.risk})
		}
		if d.Name == "" && now.name != "" {
			steps = append(steps, Step{To: Hold, Reason: findingsAdded, Name: now.name})
		}
		if fresh := slices.DeleteFunc(now.reasons, func(r string) bool { return slices.Contains(d.Reasons, r) }); len(fresh) > 0 {
			steps = append(steps, Step{To: Hold, Reason: findingsAdded, Reasons: slices.Concat(d.Reasons, fresh)})
		}
	}
	return steps
}

// settled says whether nobody has to ask the provider about the deposit any more. On
// hold it is asked about until the money has been screened.
func (d Deposit) settled(steps []Step, screened bool) bool {
	at := d.Status
	for _, s := range steps {
		at = s.To
	}
	switch at {
	case Observed, Confirming, KYTPending:
		return false
	case Hold, Returning:
		return screened || d.Risk != ""
	}
	return true
}
