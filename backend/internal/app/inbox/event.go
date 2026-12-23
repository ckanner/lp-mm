package inbox

import (
	"fmt"

	"github.com/ckanner/lp-mm/backend/internal/ports"
	"github.com/ckanner/lp-mm/backend/internal/ports/custody"
	"github.com/ckanner/lp-mm/backend/internal/ports/fiatrail"
	"github.com/ckanner/lp-mm/backend/internal/ports/kyc"
)

func base(p ports.SignedPayload, d ports.Delivery, kind ports.EventKind) Event {
	return Event{Key: Key{d.Provider, d.EventID}, Digest: d.Digest, Kind: kind, OccurredAt: d.OccurredAt, Raw: p.RawBody}
}

func stage(known, final bool) Stage {
	if final {
		return Final
	}
	if known {
		return Open
	}
	return None
}

// FromKYC binds a decision to one application version. A late reply about an
// older version has another subject and cannot touch the newer one.
func FromKYC(p ports.SignedPayload, in kyc.WebhookEvent) Event {
	e, d := base(p, in.Delivery, in.Kind), in.Decision
	e.Fact = Fact{Subject: fmt.Sprintf("kyc:%s:%d", d.ApplicationID, d.Version), Stage: stage(d.State != kyc.Unknown, d.State.Final()), Outcome: string(d.State)}
	e.Detail = map[string]string{"vendor_ref": d.VendorRef, "application_id": d.ApplicationID, "version": fmt.Sprint(d.Version), "reason": d.Reason}
	return e
}

func FromRail(p ports.SignedPayload, in fiatrail.WebhookEvent) Event {
	e := base(p, in.Delivery, in.Kind)
	switch in.Kind {
	case ports.EventAccount:
		a := in.Account
		e.Fact = Fact{Subject: "account:" + a.VendorRef, Stage: stage(a.State != fiatrail.AccountUnknown, a.State.Final()), Outcome: string(a.State)}
		e.Detail = map[string]string{"vendor_ref": a.VendorRef, "customer_ref": a.CustomerRef, "currency": a.Currency, "reason": a.Reason}
	case ports.EventPayout:
		payout(&e, in.Payout)
	default:
		transfer(&e, in.Transfer)
	}
	return e
}

func FromCustody(p ports.SignedPayload, in custody.WebhookEvent) Event {
	e := base(p, in.Delivery, in.Kind)
	if in.Kind == ports.EventPayout {
		payout(&e, in.Payout)
	} else {
		transfer(&e, in.Transfer)
	}
	return e
}

func payout(e *Event, o ports.PayoutObservation) {
	e.Fact = Fact{Subject: "payout:" + e.Key.Provider + ":" + o.PayoutID, Stage: stage(o.Outcome != ports.Unknown, o.Final()), Outcome: string(o.Outcome), Progress: o.Settled}
	e.Detail = map[string]string{"payout_id": o.PayoutID, "outcome": string(o.Outcome), "network": o.Network, "asset": o.Requested.Asset,
		"requested": o.Requested.Value.String(), "settled": o.Settled.String(), "failed": o.Failed.String(),
		"cost_asset": o.Cost.Asset, "cost": o.Cost.Value.String(), "external_ref": o.ExternalRef, "reason": o.Reason}
}

// A bank return is a transfer with its own identity, so it can never reopen the
// payout it refers to. Screening is a separate subject for the same reason:
// it may arrive before the transfer.
func transfer(e *Event, t ports.Transfer) {
	id := t.ID.Key()
	if e.Kind == ports.EventScreening {
		e.Fact = Fact{Subject: "screening:" + id, Stage: stage(t.Risk != ports.Unscreened, t.Risk != ports.Unscreened), Outcome: string(t.Risk)}
	} else {
		e.Fact = Fact{Subject: "transfer:" + id, Stage: stage(t.Status != "", t.Status == ports.Booked), Outcome: string(t.Status)}
	}
	e.Detail = map[string]string{"env": t.ID.Env, "provider_account": t.ID.ProviderAccount, "asset": t.ID.Asset, "network": t.ID.Network,
		"external_tx_id": t.ID.ExternalTxID, "line_index": fmt.Sprint(t.ID.LineIndex), "kind": string(t.Kind), "status": string(t.Status),
		"amount": t.Amount.String(), "deducted": t.Deducted.String(), "payout_id": t.PayoutID, "counterparty": t.Counterparty,
		"destination": t.Destination, "contract": t.Contract, "risk": string(t.Risk)}
}
