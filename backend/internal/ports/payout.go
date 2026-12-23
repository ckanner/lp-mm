package ports

import (
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/amount"
)

type Outcome string

// The zero value is Unknown, so a lost or empty reply can never read as a
// failure that would release frozen funds.
const (
	Unknown      Outcome = ""
	Accepted     Outcome = "ACCEPTED"
	Partial      Outcome = "PARTIAL"
	Succeeded    Outcome = "SUCCEEDED"
	FailedUnpaid Outcome = "FAILED_UNPAID" // Authoritative, and nothing left the account.
)

// PayoutObservation is what the provider reports about one payout_id.
// Requested = Settled + Failed + the part that is still open. A bank return
// after success is a separate Transfer and never rewrites this observation.
type PayoutObservation struct {
	PayoutID string
	Outcome  Outcome
	Network  string
	// Target is the receiver in the form of Target() of the request. A webhook may
	// leave it empty, which means unchecked and never checked: query the
	// payout_id. The answer to a request or a query always has it.
	Target Secret
	// Requested is the amount for the receiver, without any fee.
	Requested Money
	Settled   amount.Decimal
	Failed    amount.Decimal
	// Cost is the total the channel has charged the platform so far, possibly in
	// another asset. The zero Money was not reported. A free payout has an asset
	// and the value zero.
	Cost        Money
	ExternalRef string
	Reason      string
	At          time.Time
}

func UnknownPayout(id string) PayoutObservation { return PayoutObservation{PayoutID: id} }

func (o PayoutObservation) open() (amount.Decimal, error) {
	rest, err := o.Requested.Value.Sub(o.Settled)
	if err != nil {
		return rest, err
	}
	return rest.Sub(o.Failed)
}

// Final reports that no part of the amount can still be paid.
func (o PayoutObservation) Final() bool {
	rest, err := o.open()
	return err == nil && o.Valid() && o.Outcome != Unknown && rest.Sign() == 0
}

// Valid rejects an observation whose amounts contradict its outcome.
func (o PayoutObservation) Valid() bool {
	if o.Outcome == Unknown {
		return o == UnknownPayout(o.PayoutID)
	}
	settled, failed := Money{o.Requested.Asset, o.Settled}, Money{o.Requested.Asset, o.Failed}
	rest, err := o.open()
	if err != nil || o.PayoutID == "" || o.At.IsZero() || !o.Requested.Valid() || o.Requested.Value.Sign() == 0 ||
		!settled.Valid() || !failed.Valid() || o.Cost != (Money{}) && !o.Cost.Valid() {
		return false
	}
	switch o.Outcome {
	case Accepted:
		return o.Settled.Sign() == 0 && o.Failed.Sign() == 0
	case Partial:
		return o.Settled.Sign() > 0 && o.Settled.Cmp(o.Requested.Value) < 0 && (o.Failed.Sign() == 0 || rest.Sign() == 0)
	case Succeeded:
		return o.Settled == o.Requested.Value && o.Failed.Sign() == 0
	case FailedUnpaid:
		return o.Settled.Sign() == 0 && o.Failed == o.Requested.Value
	}
	return false
}
